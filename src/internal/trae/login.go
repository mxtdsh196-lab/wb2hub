// login.go Trae 登录：登录 URL 构造 + 回调解析 + token 交换。
//
// ── 登录形态（与 cn/global 的浏览器 OAuth 同模式）────────────────────
//
//	POST /admin/login/start        → 我们返回 login_url + pending_id
//	用户浏览器打开 login_url        → Trae 自己的登录页
//	Trae 回调 http://127.0.0.1:18080/authorize?...
//	我们解析回调 → ExchangeToken 换 access → GetUserInfo 补全 → 落盘
//
// ── 契约来源 ──────────────────────────────────────────────────────
//
// BuildLoginURL / ParseCallback 逐字移植自 MIT 许可的 trae2api-web
// （internal/server/callback.go，原作者注明"复刻 login.sh"）。那些参数名
// （login_version / auth_from=solo / login_channel=native_ide / plugin_version…）
// 是**实测拼出来的**，少一个或改一个值都可能让登录页拒绝。
package trae

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// loginAppVersion 与上游登录页期望的插件版本一致。
const loginAppVersion = IdeVersion

// loginTraceIDHexLen login_trace_id 的 hex 长度（16 字符）。
const loginTraceIDHexLen = 16

// BuildLoginURL 构造 Trae 登录 URL。
//
// machineID/deviceID 必须与最终落盘的凭证共用同一对 —— 登录态与后续请求的
// 设备指纹必须一致，否则上游可能判定设备变更。
func BuildLoginURL(machineID, deviceID, callbackURL string) string {
	v := url.Values{}
	v.Set("login_version", "1")
	v.Set("auth_from", "solo")
	v.Set("login_channel", "native_ide")
	v.Set("plugin_version", "2.3.62834")
	v.Set("auth_type", "local")
	v.Set("client_id", ClientID)
	v.Set("redirect", "0")
	return ConsoleHost + "/authorization?" + v.Encode() +
		"&login_trace_id=" + url.QueryEscape(machineTraceID(machineID, deviceID)) +
		"&auth_callback_url=" + url.QueryEscape(callbackURL) +
		"&machine_id=" + url.QueryEscape(machineID) +
		"&device_id=" + url.QueryEscape(deviceID) +
		"&x_device_id=" + url.QueryEscape(deviceID) +
		"&x_machine_id=" + url.QueryEscape(machineID) +
		"&x_device_brand=PC" +
		"&x_device_type=PC" +
		"&x_os_version=1.0" +
		"&x_app_version=" + url.QueryEscape(loginAppVersion) +
		"&x_app_type=stable"
}

// machineTraceID 由 machineID+deviceID 派生稳定的 login_trace_id（hex16）。
//
// ★ 与原实现的差异（刻意改进）：原仓库取「拼接收尾 16 字符」，会**丢掉前半部分
// 的差异** —— 两个账号若 deviceID 相同、machineID 只有前缀不同，会派生出同一个
// trace。而 trace 是回调反查 pending 的唯一线索，撞车意味着登录结果可能挂到错的
// pending 上。原实现注释说"时间源不可用"（login.sh 的 Python 侧限制），我们有
// 标准库哈希，没必要继承这个弱点。
//
// 用 FNV-1a：确定性、无依赖、分布够好（trace 只需在**同一进程的 pending 集合**内
// 不碰撞，那个集合至多几条）。长度恒 16 字符，与上游 login_trace_id 的形态一致。
func machineTraceID(machineID, deviceID string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(machineID))
	_, _ = h.Write([]byte{0}) // 分隔符：防止 ("ab","c") 与 ("a","bc") 撞车
	_, _ = h.Write([]byte(deviceID))
	return fmt.Sprintf("%016x", h.Sum64())
}

// CallbackInfo 回调解析结果（仅服务端内部使用，含明文凭证）。
type CallbackInfo struct {
	RefreshToken string
	AccessToken  string
	UID          string
	Nickname     string
	EnterpriseID string
	ExpiresAt    int64
}

// ParseCallback 解析 Trae 登录回调链接，提取凭证字段。
//
// 回调形如：
//
//	http://127.0.0.1:18080/authorize?refreshToken=...&userInfo={...}&userJwt={...}
//
// 优先级：query.refreshToken → userJwt.RefreshToken → 用 userJwt.Token 当 access。
// 仅解析不换 token（换 token 是 ExchangeToken 的事，见 Exchange）。
func ParseCallback(rawURL string) (*CallbackInfo, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, fmt.Errorf("empty callback url")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse callback url: %w", err)
	}
	q := u.Query()
	info := &CallbackInfo{RefreshToken: q.Get("refreshToken")}

	userInfo := parseJSONParam(q.Get("userInfo"))
	info.UID = jsonString(userInfo, "UserID")
	info.Nickname = jsonString(userInfo, "ScreenName")
	info.EnterpriseID = jsonString(userInfo, "TenantID")

	userJwt := parseJSONParam(q.Get("userJwt"))
	jwtToken := jsonString(userJwt, "Token")
	jwtRefresh := jsonString(userJwt, "RefreshToken")

	if info.RefreshToken == "" {
		info.RefreshToken = jwtRefresh
	}
	if info.RefreshToken == "" {
		info.AccessToken = jwtToken
		if jwtToken == "" {
			return nil, fmt.Errorf("callback missing refreshToken and userJwt.Token")
		}
		if exp := jsonInt64(userJwt, "TokenExpireAt"); exp > 0 {
			info.ExpiresAt = normalizeExpire(exp)
		}
	}
	return info, nil
}

// parseJSONParam 解回调里 URL 编码的 JSON 参数。
//
// 容错解两层 percent-encoding：parse_qs 已解一层，个别客户端会再编一层。
func parseJSONParam(raw string) map[string]any {
	if raw == "" {
		return nil
	}
	candidates := []string{raw}
	if uq, err := url.QueryUnescape(raw); err == nil && uq != raw {
		candidates = append(candidates, uq)
	}
	for _, c := range candidates {
		var obj map[string]any
		if json.Unmarshal([]byte(c), &obj) == nil && obj != nil {
			return obj
		}
	}
	return nil
}

func jsonString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return x.String()
	}
	return fmt.Sprintf("%v", v)
}

func jsonInt64(m map[string]any, key string) int64 {
	if m == nil {
		return 0
	}
	v, ok := m[key]
	if !ok || v == nil {
		return 0
	}
	switch x := v.(type) {
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	}
	return 0
}

// normalizeExpire 毫秒 → Unix 秒（>1e12 视为毫秒）。
func normalizeExpire(v int64) int64 {
	if v > 1e12 {
		return v / 1000
	}
	return v
}

// ExpireAtFromExchange 归一化 ExchangeToken 的过期时刻。
//
// 优先 TokenExpireAt（已过期则用 TokenExpireDuration 重算），都没有则 0
// （调用方按"未知过期"处理，不编造一个假时刻）。
func ExpireAtFromExchange(tokenExpireAt, tokenExpireDuration int64, now time.Time) int64 {
	if tokenExpireAt > 0 {
		if exp := normalizeExpire(tokenExpireAt); exp > now.Unix() {
			return exp
		}
	}
	if tokenExpireDuration > 0 {
		return now.Add(time.Duration(tokenExpireDuration) * time.Second).Unix()
	}
	return 0
}

// ── 换 token / 取用户信息 ─────────────────────────────────────────────

// ExchangeResult ExchangeToken 的归一化结果。
type ExchangeResult struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    int64
}

// Exchange 用 refreshToken 换新的 accessToken（会轮换 refreshToken）。
//
// 失败路径**不改写调用方的任何数据** —— 由调用方决定是否保留旧凭证重试。
//
// ★ 响应结构（2.31 修的真实缺陷）：上游把 token 放在 **`Result` 嵌套对象**里，
// 不是顶层。早期本函数读顶层 `Token` → 恒空 → 报 "empty Token in response"
// （实测真机第一次登录成功走到这一步才暴露）。逐字对齐 trae2api-web
// internal/upstream/client.go 的 refreshLocked：
//
//	{"Result":{"Token":..., "TokenExpireAt":<毫秒>, "TokenExpireDuration":..., "RefreshToken":...}}
func Exchange(ctx context.Context, refreshToken string) (*ExchangeResult, error) {
	if strings.TrimSpace(refreshToken) == "" {
		return nil, fmt.Errorf("trae exchange: no refreshToken")
	}
	// body 结构移植自原仓库 refreshLocked：ClientSecret 固定 "-"、UserID 空。
	body, _ := json.Marshal(map[string]any{
		"ClientID":     ClientID,
		"RefreshToken": refreshToken,
		"ClientSecret": "-",
		"UserID":       "",
	})
	req, err := NewJSONRequest(ctx, http.MethodPost, oauthBase(), EpExchange, body,
		func(r *http.Request) { OAuthHeaders(r) })
	if err != nil {
		return nil, err
	}
	resp, err := ShortHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, &Error{Kind: classifyStatus(resp.StatusCode), Status: resp.StatusCode,
			Msg: "trae exchange failed: " + clipText(string(raw), 300)}
	}
	// 上游信封：{"Result":{...}}。取内层；缺失则回落顶层（容错，但以 Result 为准）。
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("trae exchange decode: %w（body=%s）", err, clipText(string(raw), 300))
	}
	inner := doc
	if r, ok := doc["Result"].(map[string]any); ok {
		inner = r
	}
	out := &ExchangeResult{
		AccessToken:  jsonString(inner, "Token"),
		RefreshToken: jsonString(inner, "RefreshToken"),
	}
	if out.AccessToken == "" {
		// 把原始响应带进错误：空 token 的成因很多（refreshToken 过期 / 上游改版 /
		// 风控拦截），不带 body 时用户在设备上只能看到一句无从下手的报错。
		return nil, fmt.Errorf("trae exchange: empty Token in response（body=%s）",
			clipText(string(raw), 300))
	}
	if out.RefreshToken == "" {
		out.RefreshToken = refreshToken // 未轮换：沿用旧值
	}
	out.ExpiresAt = ExpireAtFromExchange(
		jsonInt64(inner, "TokenExpireAt"), jsonInt64(inner, "TokenExpireDuration"), time.Now())
	return out, nil
}

// UserInfo 用户信息（GetUserInfo 结果）。
type UserInfo struct {
	UID          string
	Nickname     string
	EnterpriseID string
}

// GetUserInfo 取用户信息（补全 uid/nickname）。
//
// ★ 两处与早期实现的差异（2.31 修，逐字对齐 trae2api-web client.go 的 GetUserInfo）：
//
//  1. **请求头**：上游这一步认 `X-Cloudide-Token`（不是我先前发的 `Authorization`），
//     另加 `X-Uid` 无意义。body 也非空：`{"ReqSource":"IDE","IDEVersion":<ver>}`。
//  2. **响应**：字段在 `Result` 嵌套对象里（`Result.UserID/ScreenName/EnterpriseID`），
//     不是顶层、也不是 `userInfo`（早期按 userInfo 猜是错的）。
//
// 注：失败**不阻断**登录 —— 调用方以回调里的 uid/nickname 兜底（见 trae_login.go）。
func GetUserInfo(ctx context.Context, cred Cred) (*UserInfo, error) {
	body, _ := json.Marshal(map[string]any{"ReqSource": "IDE", "IDEVersion": IdeVersion})
	req, err := NewJSONRequest(ctx, http.MethodPost, oauthBase(), EpUserInfo, body,
		func(r *http.Request) { OAuthHeaders(r) })
	if err != nil {
		return nil, err
	}
	// 上游这一步用 X-Cloudide-Token 携带访问令牌（非 Authorization）。
	req.Header.Set("X-Cloudide-Token", cred.JWT)

	resp, err := ShortHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, &Error{Kind: classifyStatus(resp.StatusCode), Status: resp.StatusCode,
			Msg: "trae userinfo failed: " + clipText(string(raw), 300)}
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("trae userinfo decode: %w（body=%s）", err, clipText(string(raw), 300))
	}
	// 上游信封：{"Result":{UserID,ScreenName,EnterpriseID}}。取内层；缺失则回落顶层。
	inner := doc
	if r, ok := doc["Result"].(map[string]any); ok {
		inner = r
	}
	return &UserInfo{
		UID:          jsonString(inner, "UserID"),
		Nickname:     jsonString(inner, "ScreenName"),
		EnterpriseID: jsonString(inner, "EnterpriseID"),
	}, nil
}

// classifyStatus Classify 的状态码版（无 body 时的简化分类）。
func classifyStatus(status int) ErrKind {
	switch {
	case status == http.StatusUnauthorized:
		return ErrSessionDead
	case status == http.StatusTooManyRequests:
		return ErrSoftRate
	case status == http.StatusNotFound:
		return ErrNotFound
	case status >= 500:
		return ErrServer
	case status >= 400:
		return ErrClient
	}
	return ErrNone
}
