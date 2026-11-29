package minimax

// auth.go OAuth认证：设备码授权（RFC8628）+ refresh续期。
//
//★这里走的是**官方 OAuth**，不是抓浏览器 cookie。两条路都能用，但：
//
//	OAuth：access_token12h过期，refresh_token可自动续期 →全自动
//	JWT（_token cookie）：40天过期，无刷新机制 →需人工重抓
//
//2026-11-25实测四变体：只要 Authorization: Bearer正确，query里放不放
// token、放哪一种，四个组合全部200。所以本包只用 Bearer，URL不带 token。
//
//★refresh_token **会轮换**：每次刷新返回新的 mmort_，旧的立即作废。
//并发刷新（两个请求同时拿着同一个 RT）会让后到的那次失败并把账号推进
//「access过期 + RT已废」的死局 ——与 qoder同构，**必须串行化**。
//本包只提供纯函数，串行化由调用方（server层 per-UID锁）负责。

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Credential一个 MiniMax Code账号的持久化形态。
//
// JSON字段名与 wb2hub其它域保持 snake_case，便于统一存取。
type Credential struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	// ExpiresAt access_token到期时刻（unix秒）。0表示未知（每次都尝试用，
	//由401触发刷新）。
	ExpiresAt int64 `json:"expires_at"`
	// UUID浏览器会话标识（同账号固定）。
	UUID string `json:"uuid"`
	// DeviceID**纯数字**。上游对非数字形态只在 /minimax-cloud/端点上失败，
	//签到却正常，所以脏数据会表现为「签到好、聊天全挂」。
	DeviceID string `json:"device_id"`
	// RealUserID上游真实用户 id（18位数字），**不等于** JWT里的 user.id，
	//且无法从任何令牌推导，必须通过 /v1/api/user/info?user_id=0问回来。
	RealUserID string `json:"real_user_id"`
	// Realm "cn"或"intl"，决定主机域名。
	Realm string `json:"realm"`
	// AgentID发消息用的 agent（建会话时既进 path也进 body）。
	//
	// 一个账号下有多个 agent（实测 cn：mavis/general/coder/verifier/chat 五个）。
	// 默认取 role=mavis 的那个——它是 Code 界面的默认助手，也是官方 CLI 的默认入口。
	// 为空时无法发消息（CreateSession 会明确报错，不会静默打到错的 agent 上）。
	AgentID string `json:"agent_id,omitempty"`
	// Nickname仅供面板显示。
	Nickname string `json:"nickname,omitempty"`
}

// IsIntl是否国际站。
func (c Credential) IsIntl() bool { return c.Realm == "intl" }

// Marshal序列化为持久化形态（auth 文件的 minimax 段）。
func (c Credential) Marshal() ([]byte, error) { return json.Marshal(c) }

// AgentHost返回本账号可用的 agent主机（不带尾斜杠）。
func (c Credential) AgentHost() string {
	if c.IsIntl() {
		return HostAgentIntl
	}
	return HostAgentCN
}

// StreamHost返回发消息用的 stream主机。
func (c Credential) StreamHost() string {
	if c.IsIntl() {
		return HostStreamIntl
	}
	return HostStreamCN
}

// AccountHost返回 OAuth端点所在主机。
func (c Credential) AccountHost() string {
	if c.IsIntl() {
		return HostAccountIntl
	}
	return HostAccountCN
}

// QueryOpts把凭证转成 query参数集。
//
// Token**恒为空**：2026-11-25用本包直打上游实测，聊天、签到 status、签到
// claim三条路径在「query里不带 token参数」的形态下全部200（claim_result=2
// 幂等）。所以 access_token只走 Authorization头，不进 URL——少一处泄漏面
// （URL会进日志/指标/上游网关访问记录）。
func (c Credential) QueryOpts(signin bool) QueryOpts {
	return QueryOpts{UUID: c.UUID, DeviceID: c.DeviceID, UserID: c.RealUserID, Signin: signin}
}

// ParseCredential解析并校验凭证。
//
// 要求 AccessToken与 RefreshToken**都要有**：只有 access没有 refresh的凭证
// 在12小时后必然失效且无法自愈，属于「看起来能登录、实际上一次性」的坏数据，
// 不如在导入时就直接拒掉。
func ParseCredential(raw []byte) (Credential, bool) {
	if len(raw) == 0 {
		return Credential{}, false
	}
	var c Credential
	if err := json.Unmarshal(raw, &c); err != nil {
		return Credential{}, false
	}
	if strings.TrimSpace(c.AccessToken) == "" || strings.TrimSpace(c.RefreshToken) == "" {
		return Credential{}, false
	}
	if c.Realm == "" {
		c.Realm = "cn"
	}
	return c, true
}

// NeedsRefresh access_token是否需要在 skew窗口内刷新。
//
// ExpiresAt==0视为「未知」→返回 true（尽早刷一次，把到期时间补上）。
func (c Credential) NeedsRefresh(skew time.Duration) bool {
	if c.AccessToken == "" || c.RefreshToken == "" {
		return true
	}
	if c.ExpiresAt <= 0 {
		return true
	}
	return time.Now().Add(skew).Unix() >= c.ExpiresAt
}

// TokenGrant一次 OAuth换取的产物。
type TokenGrant struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
	TokenType    string `json:"token_type"`

	// ErrCode/Kind仅刷新失败时填充。
	ErrCode string `json:"error"`
	ErrDesc string `json:"error_description"`
}

// Apply把 grant合并进凭证并回填到期时刻。
func (c *Credential) Apply(g *TokenGrant) {
	if g == nil {
		return
	}
	if g.AccessToken != "" {
		c.AccessToken = g.AccessToken
	}
	if g.RefreshToken != "" {
		//轮换：新 RT覆盖旧 RT。若上游没返回新 RT，保留旧的。
		c.RefreshToken = g.RefreshToken
	}
	if g.ExpiresIn > 0 {
		c.ExpiresAt = time.Now().Unix() + g.ExpiresIn
	}
}

// PKCE一次授权的 code_verifier / code_challenge。
type PKCE struct {
	Verifier  string
	Challenge string
}

// NewPKCE生成 S256 PKCE（43字节 verifier / base64url无填充）。
//
// 上游对该参数**严格校验**：缺失或非 S256时 /oauth2/device/code直接
// 400 "valid S256 PKCE is required"。
func NewPKCE() (PKCE, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return PKCE{}, err
	}
	v := base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(v))
	return PKCE{Verifier: v, Challenge: base64.RawURLEncoding.EncodeToString(sum[:])}, nil
}

// DeviceAuth设备码授权的第一步响应。
type DeviceAuth struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int64  `json:"expires_in"`
	Interval                int64  `json:"interval"`
}

// StartDeviceAuth发起设备码授权，返回需要用户打开的那个链接。
//
// 实测：account.minimax.cn/oauth2/device/code →200，expires_in=300、interval=3，
// verification_uri_complete形如 https://account.minimax.cn/oauth-authorize?user_code=XXXX-XXXX
func StartDeviceAuth(ctx context.Context, hc *http.Client, realm string, pk PKCE) (*DeviceAuth, error) {
	host := HostAccountCN
	if realm == "intl" {
		host = HostAccountIntl
	}
	form := url.Values{}
	form.Set("client_id", OAuthClientID)
	form.Set("scope", OAuthScope)
	form.Set("audience", OAuthAudience)
	form.Set("code_challenge", pk.Challenge)
	form.Set("code_challenge_method", "S256")
	var out DeviceAuth
	if err := postForm(ctx, hc, host+PathDeviceCode, form, &out); err != nil {
		return nil, err
	}
	if out.DeviceCode == "" {
		return nil, errors.New("minimax: device/code返回无 device_code")
	}
	return &out, nil
}

// PollDeviceToken轮询换取 access_token。
//
// 未授权时上游返回 error=authorization_pending（HTTP400），此时应继续轮询；
// 本函数把它包装成 ErrAuthorizationPending供调用方判断。
var ErrAuthorizationPending = errors.New("minimax: authorization pending")

// ExchangeDeviceCode用设备码换 token（一次调用）。
func ExchangeDeviceCode(ctx context.Context, hc *http.Client, realm, deviceCode, verifier string) (*TokenGrant, error) {
	host := HostAccountCN
	if realm == "intl" {
		host = HostAccountIntl
	}
	form := url.Values{}
	form.Set("grant_type", GrantTypeDeviceCode)
	form.Set("device_code", deviceCode)
	form.Set("client_id", OAuthClientID)
	form.Set("code_verifier", verifier)
	var g TokenGrant
	if err := postForm(ctx, hc, host+PathToken, form, &g); err != nil {
		return nil, err
	}
	if g.ErrCode != "" {
		if g.ErrCode == "authorization_pending" {
			return nil, ErrAuthorizationPending
		}
		return nil, fmt.Errorf("minimax: oauth %s: %s", g.ErrCode, g.ErrDesc)
	}
	if g.AccessToken == "" {
		return nil, errors.New("minimax: token返回无 access_token")
	}
	return &g, nil
}

// RefreshToken用 refresh_token换新 token。
//
// ★调用方**必须**串行化同一账号的刷新（见文件头注释）。
func RefreshToken(ctx context.Context, hc *http.Client, realm, refreshToken string) (*TokenGrant, error) {
	host := HostAccountCN
	if realm == "intl" {
		host = HostAccountIntl
	}
	form := url.Values{}
	form.Set("grant_type", GrantTypeRefresh)
	form.Set("refresh_token", refreshToken)
	form.Set("client_id", OAuthClientID)
	form.Set("scope", OAuthScope)
	form.Set("audience", OAuthAudience)
	var g TokenGrant
	if err := postForm(ctx, hc, host+PathToken, form, &g); err != nil {
		return nil, err
	}
	if g.ErrCode != "" {
		return nil, fmt.Errorf("minimax: refresh %s: %s", g.ErrCode, g.ErrDesc)
	}
	if g.AccessToken == "" {
		return nil, errors.New("minimax: refresh返回无 access_token")
	}
	return &g, nil
}

// postForm POST form-urlencoded并解 JSON响应。
//
// 非2xx也尝试解 JSON（OAuth错误体里的 error/error_description比状态码有用），
// 解不出来才按状态码报错。
func postForm(ctx context.Context, hc *http.Client, urlStr string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, urlStr, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if len(raw) == 0 {
		return fmt.Errorf("minimax: oauth HTTP %d（空响应体）", resp.StatusCode)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("minimax: oauth响应非 JSON (HTTP %d): %s", resp.StatusCode, truncate(string(raw), 160))
	}
	return nil
}

// truncate截断用于日志/错误串。
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// RandomDeviceID生成一个18位纯数字 device_id。
//
// ★必须是纯数字（见 Credential.DeviceID注释）。范围取 [1e17,1e18)保证
// 恰好18位且首位非0。
func RandomDeviceID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	var v uint64
	for _, x := range b {
		v = v<<8 | uint64(x)
	}
	const lo, span = uint64(100000000000000000), uint64(900000000000000000)
	return fmt.Sprintf("%d", lo+v%span), nil
}

// RandomUUID生成 v4 UUID（用于 query里的 uuid）。
func RandomUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
