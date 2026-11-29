// login.go Qoder 设备码 PKCE 登录（poll 轨道）。
//
// ── 流程（逐字对照参考实现 auth.py）─────────────────────────────────
//
//  1. 本地生成 PKCE verifier/challenge(S256) 与 nonce，拼授权 URL
//     {website}/device/selectAccounts?challenge=&challenge_method=S256&nonce=[&client_id=&machine_id=]
//     让用户在浏览器打开；
//  2. 后端轮询 GET {openapi}/api/v1/deviceToken/poll?nonce=&verifier=&challenge_method=S256
//     —— **HTTP 404/202 表示"用户还没完成授权"，不是错误**（实测）；
//  3. 拿到 token 后尽力 GET /api/v1/userinfo 补 uid/昵称，归一成凭据。
//
// ── 与 cn/global 的 OAuth 登录的差别 ────────────────────────────────
//
//   - cn/global 是"浏览器回调 + state 反查"；这里是**设备码轮询**，无回调服务器。
//   - 因此不需要监听端口（trae 要 18080，这里不要）。
package qoder

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// PendingStatus 设备授权"还没完成"的 HTTP 码（实测 404 与 202 都出现）。
var PendingStatus = map[int]bool{http.StatusNotFound: true, http.StatusAccepted: true}

// ChallengeMethod PKCE 方法（固定 S256）。
const ChallengeMethod = "S256"

// pkceAlphabet RFC 7636 规定的 verifier 字符集。
const pkceAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~"

// PKCEPair 生成 (verifier, challenge)。verifier 空则随机生成。
func PKCEPair(verifier string) (string, string, error) {
	if verifier == "" {
		b := make([]byte, 64)
		if _, err := rand.Read(b); err != nil {
			return "", "", err
		}
		out := make([]byte, len(b))
		for i, v := range b {
			out[i] = pkceAlphabet[int(v)%len(pkceAlphabet)]
		}
		verifier = string(out)
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge, nil
}

// BuildAuthURL 按区域拼授权 URL。
//
// 参数集差异由 RealmConfig 的 SendClientID/SendRedirectURI 开关控制：
// 当前两区域都是 send_redirect_uri=false（官方客户端的授权链接不带它，
// 带上会被授权页拒绝 —— 参考实现 issue #3 取证）。
func BuildAuthURL(realm, challenge, nonce, machineID string) string {
	c := GetRealmConfig(realm)
	v := url.Values{}
	v.Set("challenge", challenge)
	v.Set("challenge_method", ChallengeMethod)
	v.Set("nonce", nonce)
	if c.SendRedirectURI {
		v.Set("redirect_uri", "") // 区域未启用时恒不传（保留开关语义）
	}
	if c.SendClientID {
		v.Set("client_id", c.ClientID)
		v.Set("machine_id", machineID)
	}
	return c.Website + "/device/selectAccounts?" + v.Encode()
}

// NewNonce 按区域生成 nonce（cn 带横线、intl 无横线 —— 参考实现 nonce_dashed）。
func NewNonce(realm string) string {
	if GetRealmConfig(realm).NonceDashed {
		return newUUID()
	}
	return hexUUID()
}

// MachineID 本机在官方客户端里的 machine_id。
//
// 与官方客户端共用同一个设备标识能**显著降低风控概率**；但服务端（手机网关）
// 读不到桌面端的落盘文件，故这里用**进程级稳定**的派生值（不是每次登录换一个
// 随机值 —— 随机机器码本身就是风控信号）。
//
// 官方客户端的 machine_id 是**带横线 UUID 形态**：无横线的 32 位 hex 会被授权页
// 判"参数无效"（参考实现 issue #3）。
var MachineID = syncOnceString(func() string {
	seed := fmt.Sprintf("%s:%s:qoder-machine", hostnameOr("unknown"), processTag())
	sum := sha256.Sum256([]byte(seed))
	h := fmt.Sprintf("%x", sum[:16])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
})

// ── 登录会话 ──────────────────────────────────────────────────────────

// LoginSession 一次登录流程的本地状态（进程内，单飞）。
type LoginSession struct {
	Realm     string
	Verifier  string
	Nonce     string
	MachineID string
	AuthURL   string
	Created   time.Time
}

// NewLoginSession 生成一次登录会话（纯本地构造，不触达上游）。
func NewLoginSession(realm string) (*LoginSession, error) {
	if realm == "" {
		realm = DefaultRealm
	}
	verifier, challenge, err := PKCEPair("")
	if err != nil {
		return nil, err
	}
	mid := MachineID()
	nonce := NewNonce(realm)
	return &LoginSession{
		Realm:     realm,
		Verifier:  verifier,
		Nonce:     nonce,
		MachineID: mid,
		AuthURL:   BuildAuthURL(realm, challenge, nonce, mid),
		Created:   time.Now(),
	}, nil
}

// PollResult 一次轮询的结果。
type PollResult struct {
	// Pending 用户还没完成授权（HTTP 202/404）—— **不是错误**。
	Pending bool
	// Credential 授权完成且拿到 token 时非 nil。
	Credential *Credential
}

// Poll 轮询一次设备授权。HTTP 202/404 → Pending（不是错误）。
//
// 参考实现语义：DTO 有但 token 为空也视为 Pending（"授权完成但 token 未就绪"）。
func Poll(ctx context.Context, hc *http.Client, s *LoginSession) (PollResult, error) {
	c := GetRealmConfig(s.Realm)
	q := url.Values{}
	q.Set("nonce", s.Nonce)
	q.Set("verifier", s.Verifier)
	q.Set("challenge_method", ChallengeMethod)
	endpoint := c.OpenAPI + EpDevicePoll + "?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return PollResult{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", ClientUA)

	resp, err := hc.Do(req)
	if err != nil {
		return PollResult{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	if PendingStatus[resp.StatusCode] {
		return PollResult{Pending: true}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return PollResult{}, &Error{
			Kind:    classifyStatus(resp.StatusCode),
			Status:  resp.StatusCode,
			Message: "device poll failed: " + clipText(string(body), 200),
		}
	}
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return PollResult{}, &Error{Kind: ErrServer, Message: "device poll 响应非 JSON: " + clipText(string(body), 160)}
	}
	token := firstString(doc, "token", "device_token")
	if token == "" {
		return PollResult{Pending: true}, nil
	}

	cred := &Credential{
		AccessToken:  token,
		RefreshToken: firstString(doc, "refresh_token", "refreshToken"),
		UID:          firstString(doc, "uid", "user_id", "userId"),
		Realm:        s.Realm,
		Nickname:     firstString(doc, "nickname", "name", "screen_name"),
	}
	// ★ 3.00：过期时间统一走 resolveExpiry（与 Refresh 路径同一份实现）。
	//
	// 原来的写法是 `NormalizeExpire(firstInt(doc,"expires_at","expire_at","expires_in"))`
	// 加一段事后换算。两个问题：
	//  ① NormalizeExpire 只处理毫秒→秒，对 `2026` 这种"相对秒被当绝对值"原样返回；
	//  ② 换算散落在调用点，Refresh 路径抄漏了 —— 于是签到前那次刷新会把
	//     `expires_at: 2026` 写回盘上，覆盖登录时算对的值（实测 6 个账号全是 2026）。
	cred.ExpiresAt = resolveExpiry(doc, 0)
	// 尽力补身份（失败只降级，不阻断登录）。
	if info := fetchUserInfo(ctx, hc, cred); info != nil {
		applyUserInfo(cred, info)
	}
	// ★ uid 拿不到时用 device token 前 16 位占位（参考实现同款）：
	// 随机值会让同一账号每次登录变成不同设备（COSY 机器码漂移 → 风控），
	// 用 token 前缀至少对同一 token 稳定。
	if cred.UID == "" {
		cred.UID = clipText(cred.AccessToken, 16)
	}
	return PollResult{Credential: cred}, nil
}

// fetchUserInfo 尽力拉用户信息；失败返回 nil（不阻断登录）。
func fetchUserInfo(ctx context.Context, hc *http.Client, cred *Credential) map[string]any {
	c := GetRealmConfig(cred.Realm)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.OpenAPI+EpUserInfo, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", ClientUA)
	req.Header.Set("Authorization", "Bearer "+cred.AccessToken)
	resp, err := hc.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil
	}
	// 部分响应把用户信息包在 data/Result 里。
	for _, k := range []string{"data", "Result", "result"} {
		if inner, ok := doc[k].(map[string]any); ok {
			return inner
		}
	}
	return doc
}

// applyUserInfo 用 userinfo 补凭据字段（只补空位，不覆盖已有值）。
func applyUserInfo(c *Credential, info map[string]any) {
	if c.UID == "" {
		c.UID = firstString(info, "uid", "user_id", "userId", "aid")
	}
	if c.Nickname == "" {
		c.Nickname = firstString(info, "nickname", "name", "screen_name", "userName")
	}
	if c.UserType == "" {
		c.UserType = firstString(info, "user_type", "userType")
	}
	if c.OrgID == "" {
		c.OrgID = firstString(info, "organization_id", "orgId", "org_id")
	}
	if c.OrgName == "" {
		c.OrgName = firstString(info, "organization_name", "orgName", "org_name")
	}
}

// Refresh 用 refresh token 换取新 access token。
//
// 注意：刷新后 **COSY 会话必须重建**（旧 info 里嵌的是旧 token）—— 见
// CosySessionCache 的键含 token 设计。
func Refresh(ctx context.Context, hc *http.Client, cred Credential) (*Credential, error) {
	if strings.TrimSpace(cred.RefreshToken) == "" {
		return nil, &Error{Kind: ErrSessionDead, Message: "qoder: 无 refresh token，需重新登录"}
	}
	c := GetRealmConfig(cred.Realm)
	payload, _ := json.Marshal(map[string]any{
		"refresh_token": cred.RefreshToken,
		"grant_type":    "refresh_token",
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.OpenAPI+EpDeviceRefresh,
		strings.NewReader(string(payload)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", ClientUA)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, &Error{Kind: classifyStatus(resp.StatusCode), Status: resp.StatusCode,
			Message: "device refresh failed: " + clipText(string(body), 200)}
	}
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, &Error{Kind: ErrServer, Message: "refresh 响应非 JSON"}
	}
	token := firstString(doc, "token", "device_token", "access_token")
	if token == "" {
		return nil, &Error{Kind: ErrSessionDead, Message: "refresh 未返回新 token（需重新登录）"}
	}
	out := cred
	out.AccessToken = token
	if rt := firstString(doc, "refresh_token", "refreshToken"); rt != "" {
		out.RefreshToken = rt // 上游轮换 refresh token 时必须跟随
	}
	// ★ 3.00：与登录路径共用同一个换算函数。
	//
	// 这里原来的写法是 `NormalizeExpire(firstInt(doc,"expires_at","expire_at"))` ——
	// **只认绝对值、不做相对秒换算，而且字段列表里连 expires_in 都没有**。
	// 后果：签到前会调 Refresh（qoder_checkin.go:50/185），一旦上游回的是
	// expires_in 形态，这里读不到 → 保留旧值；若读到了小整数则原样落盘。
	// 实测现有 6 个账号段内 `expires_at: 2026`（年份数字），正是这条路径写坏的。
	//
	// 修法不是"在 Refresh 里再抄一遍换算"——那正是本仓库反复踩的
	// 「同一逻辑两份实现」坑。改成两处共用 resolveExpiry。
	out.ExpiresAt = resolveExpiry(doc, cred.ExpiresAt)
	return &out, nil
}

// resolveExpiry 从上游响应里解析过期时间并**统一归一化成绝对 Unix 秒**。
//
// 上游两种形态都出现过，必须都能处理：
//
//	expires_at / expire_at  → 绝对 Unix 秒（如 1792158056）
//	expires_in              → 相对秒（实测值 2026，即约 33 分钟）
//
// 返回 0 表示"这次响应没给可用值"，调用方应**保留旧值**（不能把 0 写进去，
// 那会让 NeedsRefresh 恒真、每个请求都去刷新）。
//
// fallback 是调用方手上的旧值。设计成"两处共用"而不是各写一遍，是因为
// 本仓库已有教训：同一逻辑两份实现，改一头漏另一头（见 2.99 删掉的
// internal/cmd 全套副本、以及 12153 三套判罚口径）。
func resolveExpiry(doc map[string]any, fallback int64) int64 {
	// 优先绝对值：> 1e9 才可能是 Unix 秒（2020 年以后）。
	// 小于该量级的 expires_at 几乎必然是把相对秒错标成了绝对值——下面按相对秒处理，
	// 不能像 NormalizeExpire 那样原样返回（那正是 `2026` 被落盘的机制）。
	if v := firstInt(doc, "expires_at", "expire_at"); v > 1_000_000_000 {
		return NormalizeExpire(v)
	}
	if v := firstInt(doc, "expires_in"); v > 0 && v < 1_000_000_000 {
		return time.Now().Unix() + v
	}
	// 极端兜底：expires_at 给了个大于 0 但小于 1e9 的怪值（上游字段错用），
	// 也按相对秒处理而不是原样保留。原样保留就是那个 `2026` bug。
	if v := firstInt(doc, "expires_at", "expire_at"); v > 0 {
		return time.Now().Unix() + v
	}
	return fallback
}

// ── 小工具 ────────────────────────────────────────────────────────────

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func firstInt(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		switch v := m[k].(type) {
		case float64:
			return int64(v)
		case int64:
			return v
		case string:
			var n int64
			if _, err := fmt.Sscanf(v, "%d", &n); err == nil {
				return n
			}
		}
	}
	return 0
}

func clipText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

// syncOnceString 惰性求值 + 缓存（避免为一次机器码派生引入 sync.Once 字段）。
func syncOnceString(fn func() string) func() string {
	var once sync.Once
	var v string
	return func() string {
		once.Do(func() { v = fn() })
		return v
	}
}

// hostnameOr 取主机名；失败回落 fallback。
func hostnameOr(fallback string) string {
	if h, err := os.Hostname(); err == nil && h != "" {
		return h
	}
	return fallback
}

// processTag 进程级 tag（pid 派生）。**刻意不含时间**：机器码必须跨重启稳定，
// 否则每次重启换一个 machine_id —— 那正是风控信号（参考实现强调 machine_id
// 要"进程级常量"而非每次随机）。
func processTag() string {
	return fmt.Sprintf("pid-%d", os.Getpid())
}
