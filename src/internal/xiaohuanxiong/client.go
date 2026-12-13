// Package xiaohuanxiong 商汤小浣熊（xiaohuanxiong.com）域实现（3.77）。
//
// ── 为什么单独成包而不是塞进 openaicompat ───────────────────────────
//
// 小浣熊的对话接口**是**标准 OpenAI 协议，看起来可以直接用 openaicompat
// 通用通道。但除此之外它还有：
//
//	· 独立续期链（/auth/v1/refresh → /auth/v1/iam/confirm 换业务会话）
//	· 每日签到（/office/v3/setting_info 按天幂等触发，+300 积分）
//	· 双首登奖励（desktop / mobile 各一次）
//	· 积分余额 + 任务 + 账单（/points/v1/{balance,tasks,bills}）
//	· 模型目录（/llm/v2/model_catalog，结构与 OpenAI 的 /v1/models 不同）
//	· 五个语义完全不同的错误（200003 / 200108 / 200109 / 积分不足 / 模型不存在）
//
// 通用通道按设计只做对话透传（见 openaicompat 包注释：不做登录流程，refresh
// 可选）。把这些硬塞进去会破坏它「零平台知识」的简洁性，所以照
// trae / minimax / monkeycode 的既有模式单独成域。
//
// ── 上游协议三条硬约束（不满足会得到看似"账号有问题"的报错）────────
//
//  1. **必须带客户端三头**，否则服务端把请求当成非官方客户端，模型白名单为
//     空 —— 任何 model 都回 `param model unsupport`，看起来像模型名拼错。
//     这三个头是本包最重要的知识，丢了会浪费一整天。
//
//  2. **业务信封**：HTTP 200 不代表成功，要再看 body 的 code/biz_code
//     （web 接口成功码是数字 0，iam 接口是字符串 "OK"）。只看 HTTP 状态会把
//     「积分不足」当成正常返回。
//
//  3. **签到是 GET 的副作用**：/office/v3/setting_info 本身就是签到入口
//     （按 business_date 幂等）。它不是 POST。
package xiaohuanxiong

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"workbuddy2api/internal/androidtls"
)

const (
	// MainSite 站点根。
	MainSite = "https://xiaohuanxiong.com"
	// APIAuth 账号 / 续期 / 会话接口前缀。
	APIAuth = MainSite + "/api/web/auth/v1"
	// APIPoints 积分接口前缀。
	APIPoints = MainSite + "/api/web/points/v1"
	// PathCatalog 模型目录。
	PathCatalog = MainSite + "/api/web/llm/v2/model_catalog"
	// PathChatV2 对话（支持 SSE 流式与 tools）。
	PathChatV2 = MainSite + "/api/web/llm/v2/chat/completions"
	// PathDaily 每日积分发放：GET 即签到，按 business_date 幂等。
	PathDaily = MainSite + "/api/web/office/v3/setting_info"
	// PathDesktopGrant 桌面端首登奖励（一次性）。
	PathDesktopGrant = MainSite + "/api/web/desktop/v1/login/points/grant"
	// PathMobileGrant 移动端首登奖励（一次性）。
	PathMobileGrant = MainSite + "/api/web/mobile/v1/login/points/grant"
)

// isOKCode 报告业务信封里的 code 是否表示成功。
//
// web 接口回数字 0，iam 接口回字符串 "OK" —— 两者都必须认，否则
// /auth/v1/iam/confirm 会被自己的判定当成失败。nil 也认（部分接口不带 code）。
func isOKCode(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case float64:
		return x == 0
	case int:
		return x == 0
	case string:
		return x == "OK" || x == "ok" || x == ""
	}
	return false
}

// Client 上游客户端。零值可用。
type Client struct {
	// HTTP 底层客户端；nil 时用 androidtls 的默认客户端。
	HTTP *http.Client
	// UA 覆盖默认 User-Agent（测试用）。
	UA string
	// Now 测试注入时钟；nil 取 time.Now。
	Now func() time.Time
}

func (c *Client) now() time.Time {
	if c != nil && c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// hc 返回底层客户端。
//
// ★必须走 androidtls：Android 进程的根证书池为空，裸 http.Client 打 https
// 会报 `certificate signed by unknown authority`（项目有
// TestNoBareHTTPClientInProduction 强制这条）。
//
// 不设总超时：本包既有 SSE 长连接又有小 JSON 请求，短请求靠各自 ctx 的
// 截止时间约束，而不是靠 Client.Timeout —— 设了总超时会把长对话切断。
func (c *Client) hc() *http.Client {
	if c != nil && c.HTTP != nil {
		return c.HTTP
	}
	return androidtls.NewClient(0, nil)
}

const defaultUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36"

// 客户端平台标识。
//
// ★这两个是「能不能用 API」的开关，不是可选的埋点字段：实测不带它们时
// 模型目录里每个模型都回 `param model unsupport`。
const (
	ClientPlatformDesktop = "desktop-windows"
	ClientVersionDesktop  = "v1.0.0"
	// ClientPlatformMobile 移动端标识：首登奖励按平台归属，移动端奖励**只认**
	// app-android（app-ios / h5 都返回 granted:false）。
	ClientPlatformMobile = "app-android"
	ClientVersionMobile  = "1.0.0"
)

// headers 构造请求头。
//
// platform 为空时用桌面端（绝大多数接口都要桌面端身份）。
// token 为空则不写 Authorization（续期端点不需要）。
func (c *Client) headers(token, platform, version string) http.Header {
	h := http.Header{}
	ua := defaultUA
	if c != nil && c.UA != "" {
		ua = c.UA
	}
	if platform == "" {
		platform, version = ClientPlatformDesktop, ClientVersionDesktop
	}
	h.Set("User-Agent", ua)
	h.Set("Accept", "application/json")
	h.Set("Content-Type", "application/json")
	h.Set("Accept-Language", "zh-CN,zh;q=0.9")
	h.Set("Origin", MainSite)
	h.Set("Referer", MainSite+"/")
	h.Set("X-Client-Platform", platform)
	h.Set("X-Client-Version", version)
	h.Set("X-Raccoon-Language", "zh")
	if token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	return h
}

// envelope 解业务信封 {code, biz_code, message, data}。
func envelope(raw []byte) (code any, data json.RawMessage, msg string) {
	var w struct {
		Code    any             `json:"code"`
		BizCode any             `json:"biz_code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, nil, ""
	}
	// biz_code 优先：web 接口有时 code=0 但 biz_code 是 "OK"，
	// 也有反过来的（auth 保持 code=0 / biz_code=OK 双写）。
	code = w.Code
	if w.Code == nil {
		code = w.BizCode
	}
	return code, w.Data, w.Message
}

// doJSON 发一个请求并返回 (HTTP 状态, 原始 body)。
//
// 不在这里判业务码 —— 有的调用方需要看原始信封（如续期要读 set-cookie），
// 统一在调用点判更清楚。
func (c *Client) doJSON(ctx context.Context, method, url string,
	h http.Header, body any) (int, []byte, http.Header, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, nil, fmt.Errorf("marshal body: %w", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rdr)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("new request: %w", err)
	}
	for k, vs := range h {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := c.hc().Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return resp.StatusCode, nil, resp.Header, err
	}
	return resp.StatusCode, raw, resp.Header, nil
}

// call 调一个业务信封接口，成功返回 data。
//
// 失败返回的错误带 HTTP 状态与上游原文 —— 面板直接显示给用户，
// 所以不能只说 "request failed"。
func (c *Client) call(ctx context.Context, method, url, token, platform, version string,
	body any) (json.RawMessage, error) {
	st, raw, _, err := c.doJSON(ctx, method, url, c.headers(token, platform, version), body)
	if err != nil {
		return nil, err
	}
	code, data, msg := envelope(raw)
	if st != 200 || !isOKCode(code) {
		return nil, &Error{Status: st, Code: code, Message: msg, Raw: string(raw)}
	}
	return data, nil
}

// Error 上游返回的业务失败。
//
// 单独一个类型是为了让调用方能用 errors.As 取到状态与业务码做分级
// （见 Classify），而不是在字符串里猜。
type Error struct {
	Status  int
	Code    any
	Message string
	Raw     string
}

func (e *Error) Error() string {
	parts := make([]string, 0, 3)
	if e.Status > 0 {
		parts = append(parts, fmt.Sprintf("HTTP %d", e.Status))
	}
	if e.Code != nil {
		parts = append(parts, fmt.Sprintf("code=%v", e.Code))
	}
	if e.Message != "" {
		parts = append(parts, e.Message)
	}
	if len(parts) == 0 {
		return "xiaohuanxiong request failed"
	}
	return strings.Join(parts, " / ")
}

// UserInfo 账号身份（/auth/v1/user_info）。
type UserInfo struct {
	ID     string `json:"id"`
	UUID   string `json:"uuid"`
	Name   string `json:"name"`
	Phone  string `json:"phone"`
	Email  string `json:"email"`
	Nation string `json:"nation_code"`
}

// FetchUserInfo 读账号信息，同时作为「这个 token 还有效吗」的探针。
func (c *Client) FetchUserInfo(ctx context.Context, token string) (*UserInfo, error) {
	data, err := c.call(ctx, http.MethodGet, APIAuth+"/user_info", token, "", "", nil)
	if err != nil {
		return nil, err
	}
	var u UserInfo
	if err := json.Unmarshal(data, &u); err != nil {
		return nil, fmt.Errorf("parse user_info: %w", err)
	}
	return &u, nil
}

// Refreshed 续期结果。
type Refreshed struct {
	AccessToken string
	// RefreshToken 上游轮换后的新值；空表示没轮换，沿用旧的。
	RefreshToken string
}

// Refresh 用 refresh_token 换新的 access_token。
//
// ★传进来的必须是**真的 refresh_token**。
//
// 小浣熊的 access / refresh 通常是同一个 JWT，所以拿 access 去刷也能成功
// ——但那样会让上游真的轮换，可能把官方客户端正在用的凭据顶掉。这个坑参考
// 实现里明确写了（"同一账号若在别处也在续期，会互相把对方顶掉"）。
//
// 返回值 RefreshToken 为空时，调用方**必须沿用旧值**，不能当成"清空"。
func (c *Client) Refresh(ctx context.Context, refreshToken string) (*Refreshed, error) {
	data, err := c.call(ctx, http.MethodPost, APIAuth+"/refresh", "", "", "",
		map[string]string{"refresh_token": refreshToken})
	if err != nil {
		return nil, err
	}
	var w struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, fmt.Errorf("parse refresh: %w", err)
	}
	if w.AccessToken == "" {
		return nil, fmt.Errorf("续期成功但上游没返回 access_token")
	}
	return &Refreshed{AccessToken: w.AccessToken, RefreshToken: w.RefreshToken}, nil
}

// ConfirmSession 用 access_token 换业务会话（Set-Cookie: xhx_token）。
//
// ── 为什么续期后必须调它 ─────────────────────────────────────────
//
// 续期只换到 "access_token"，而部分业务接口（积分/账单）认的是**会话
// cookie**。不换会得到 401，看起来像"token 又失效了"，从而误判账号已死。
//
// 失败不致命：换不到就沿用 access_token（对话接口认 Bearer），
// 只是积分类接口可能不可用。所以这里返回 (token, ok) 而不是 error。
func (c *Client) ConfirmSession(ctx context.Context, accessToken string) (string, bool) {
	st, _, hdr, err := c.doJSON(ctx, http.MethodPost, APIAuth+"/iam/confirm",
		c.headers(accessToken, "", ""), map[string]any{})
	if err != nil || st != 200 {
		return accessToken, false
	}
	for _, ck := range hdr.Values("Set-Cookie") {
		pair := strings.SplitN(ck, ";", 2)[0]
		k, v, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if ok && strings.TrimSpace(k) == "xhx_token" {
			if vv := strings.TrimSpace(v); vv != "" {
				return vv, true
			}
		}
	}
	return accessToken, false
}
