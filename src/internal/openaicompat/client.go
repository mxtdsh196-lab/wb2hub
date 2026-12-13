// Package openaicompat 通用 OpenAI 兼容上游（3.73）。
//
// ── 为什么需要它 ──────────────────────────────────────────────────────
//
// 项目已有的 9 个 realm 都是「一家一写」：每家 2500-4900 行，各自一套登录、
// 签名、刷新、签到、余额、错误分类。而市面上大量平台（LobsterAI / Loomy /
// TokenRouter / OpenRouter / 各类 one-api 兼容站）**都是标准 OpenAI 协议**：
//
//	POST {base}/chat/completions   Authorization: Bearer {key}
//	GET  {base}/models
//
// 为它们每家写一套是纯浪费。更关键的是：**minimax 域拿不到 tool_calls**
// （它是 agent 黑盒，工具在它自己容器里跑，协议帧不外发），而 OpenAI 兼容
// 上游天然支持 tools —— 这条通道正好补上那个缺口。
//
// ── 设计边界（改之前先读）────────────────────────────────────────────
//
//  1. **不做登录流程**：用户自己在该平台登录，把 API Key / Token 粘进来。
//     各平台登录方式千差万别（网页回调、设备码、短信、扫码…），做成通用的
//     成本远超收益，而且每家都可能变。导入 Key 是唯一稳定接口。
//
//  2. **refresh 可选**：有的平台给 refresh_token，有的只给长期 Key。
//     配置里写了 refresh_url 才启用续期，否则 Key 过期就如实报错让用户重导。
//
//  3. **不猜测协议差异**：forceStream / 额外头 / UA 模板全部走配置。
//     平台之间总有些「必须带某个头否则 403」的坑（LobsterAI 的
//     X-LobsterAI-Client-Capabilities 就是），硬编码进代码等于给未来埋雷。
//
//  4. **错误分类复用主网关**：不自己造一套 Kind，直接用 upstream.Classify。
//     否则「429 该不该罚号」这种判断会出现两个版本。
package openaicompat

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

// Instance 一个 OpenAI 兼容上游实例的配置。
//
// 每个实例在模型列表里表现为一个前缀（`<prefix>:<model>`），
// 在账号池里表现为一个 realm（`<prefix>`）。
type Instance struct {
	// Name 实例标识，同时用作 realm 名与模型前缀。
	//
	// 必须是合法标识符（小写字母/数字/连字符），因为它会进：
	//   · config.json 的键
	//   · /v1/models 的 `name:model` 前缀
	//   · 账号的 realm 字段
	//
	// 例：lobsterai / loomy / tokenrouter
	Name string `json:"name"`

	// BaseURL 对话端点**完整 URL**（含 /chat/completions）。
	//
	// 为什么给完整 URL 而不是 base：各家路径不一样（LobsterAI 是
	// /api/proxy/v1/chat/completions，标准是 /v1/chat/completions）。
	// 让用户填完整路径，省掉一堆「拼路径规则」的猜测。
	BaseURL string `json:"base_url"`

	// ModelsURL 模型列表端点（可选）。空 = 用静态 Models 表。
	ModelsURL string `json:"models_url,omitempty"`

	// RefreshURL 续期端点（可选）。空 = 不支持自动续期。
	RefreshURL string `json:"refresh_url,omitempty"`

	// RefreshExtra 续期时必须回传的额外字段名（可选）。
	//
	// 有些平台的 refresh 不是「只带 refresh_token」就够 —— LobsterAI 必须
	// 同时带 uuid / firstKeyfrom / latestKeyfrom（登录时客户端生成）。
	// 这些字段存在凭据的 Extra 里，续期时按此列表原样带上。
	RefreshExtra []string `json:"refresh_extra,omitempty"`

	// ExtraHeaders 每次请求都要带的头（可选）。
	//
	// LobsterAI 必须带 X-LobsterAI-Client-Capabilities，否则：
	//   · 不带 kimi-k3-agentic-v1 → 模型列表只回 25 个（少 kimi-k3）
	//   · 不带 thinking-level-control-v1 → reasoning_effort:"off" 直接 500
	ExtraHeaders map[string]string `json:"extra_headers,omitempty"`

	// UATemplate UA 模板（可选），`{version}` 会被 ClientVersion 替换。
	//
	// 为什么要模板：LobsterAI 用固定 UA 会触发 40302 TEMP_RESTRICTED
	// （「勿通过第三方反向代理或插件转接」），必须伪装成动态版本的官方客户端。
	UATemplate string `json:"ua_template,omitempty"`

	// ClientVersionURL 拉客户端版本号的端点（可选，配合 UATemplate）。
	ClientVersionURL string `json:"client_version_url,omitempty"`
	// FallbackClientVersion 拉不到版本号时的兜底值。
	FallbackClientVersion string `json:"fallback_client_version,omitempty"`

	// ForceStream 强制 stream=true（有些上游对 stream:false 行为未定义）。
	ForceStream bool `json:"force_stream,omitempty"`

	// StaticModels 静态模型名单（ModelsURL 为空或探测失败时兜底）。
	StaticModels []string `json:"static_models,omitempty"`

	// TimeoutSec 控制面请求超时（秒），默认 30。对话流不适用。
	TimeoutSec int `json:"timeout_sec,omitempty"`
}

// Validate 校验实例配置。返回的错误会直接显示给用户（面板导入时），
// 所以措辞要指明「哪个字段错了」，不能只说 invalid config。
func (in *Instance) Validate() error {
	if strings.TrimSpace(in.Name) == "" {
		return fmt.Errorf("name 不能为空（它同时是 realm 名与模型前缀）")
	}
	if !isValidIdent(in.Name) {
		return fmt.Errorf("name=%q 只能用小写字母/数字/连字符（它要进模型前缀与 realm）", in.Name)
	}
	if strings.TrimSpace(in.BaseURL) == "" {
		return fmt.Errorf("base_url 不能为空（要给完整的 chat/completions 地址）")
	}
	if !strings.HasPrefix(in.BaseURL, "http://") && !strings.HasPrefix(in.BaseURL, "https://") {
		return fmt.Errorf("base_url 必须以 http:// 或 https:// 开头，收到 %q", in.BaseURL)
	}
	if in.RefreshURL != "" && !strings.HasPrefix(in.RefreshURL, "http") {
		return fmt.Errorf("refresh_url 必须以 http:// 或 https:// 开头")
	}
	if in.ModelsURL != "" && !strings.HasPrefix(in.ModelsURL, "http") {
		return fmt.Errorf("models_url 必须以 http:// 或 https:// 开头")
	}
	if in.ModelsURL == "" && len(in.StaticModels) == 0 {
		return fmt.Errorf("models_url 与 static_models 至少要有一个（否则模型广场看不到任何模型）")
	}
	return nil
}

// isValidIdent 报告标识符是否合法（小写字母、数字、连字符）。
//
// 限制严格是因为它会进 `prefix:model` 这种会被解析的字符串 ——
// 允许冒号或大写会让 resolveModel 的分段逻辑出错。
func isValidIdent(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '-':
		default:
			return false
		}
	}
	return true
}

// Credential 一个账号的凭据。
type Credential struct {
	// APIKey 主凭证（Bearer token）。
	APIKey string `json:"api_key"`
	// RefreshToken 续期用（可选）。
	RefreshToken string `json:"refresh_token,omitempty"`
	// ExpiresAt access token 到期时刻（Unix 秒）。0 = 未知/永不过期。
	ExpiresAt int64 `json:"expires_at,omitempty"`
	// Extra 续期时要回传的额外字段（见 Instance.RefreshExtra）。
	Extra map[string]string `json:"extra,omitempty"`
}

// NeedsRefresh 报告是否该续期（within 是提前量）。
func (c Credential) NeedsRefresh(within time.Duration) bool {
	if c.RefreshToken == "" {
		return false // 没有 RT 就刷不了，不误报
	}
	if c.ExpiresAt <= 0 {
		return false // 到期时间未知：等上游真 401 再处理
	}
	return time.Now().Add(within).Unix() >= c.ExpiresAt
}

// Client 一个实例的上游客户端。零值可用（用默认 HTTP client）。
type Client struct {
	HTTP *http.Client
	// Now 测试注入用；nil 取 time.Now。
	Now func() time.Time
}

func (c *Client) hc() *http.Client {
	if c != nil && c.HTTP != nil {
		return c.HTTP
	}
	// ★ 必须走 androidtls，不能用裸 http.Client。
	//
	// 本项目有硬约束（internal/androidtls 的 TestNoBareHTTPClientInProduction
	// 会自动拦）：Android 上裸 http.Client 的根证书池是**空的**，任何 https
	// 请求都会报 `certificate signed by unknown authority`。而且 androidtls
	// 的 Transport 还带代理支持（出站代理可配），裸 client 完全没有。
	//
	// 300s 覆盖大多数长回复；流式由调用方 ctx 控制。
	return androidtls.NewClient(300*time.Second, nil)
}

func (c *Client) now() time.Time {
	if c != nil && c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// buildHeaders 组装出站请求头。
//
// 顺序有意义：先默认值，再 ExtraHeaders（配置覆盖默认），最后 Authorization
// （凭证永远最后，不允许被配置覆盖 —— 否则配错了会静默用错的 key）。
func (c *Client) buildHeaders(in *Instance, cred Credential, ua string) map[string]string {
	h := map[string]string{
		"Content-Type": "application/json",
		"Accept":       "application/json",
	}
	if ua != "" {
		h["User-Agent"] = ua
	}
	for k, v := range in.ExtraHeaders {
		h[k] = v
	}
	if cred.APIKey != "" {
		h["Authorization"] = "Bearer " + cred.APIKey
	}
	return h
}

// doJSON 发一次 JSON 请求并返回原始响应体。
//
// 不做业务分类：状态码与 body 原样交回调用方，由它决定怎么处理。
// 理由：控制面（models/refresh）和对话面（chat）对同一个 401 的处置不同
// （前者该刷新，后者该换号），分类逻辑放调用方更清楚。
func (c *Client) doJSON(ctx context.Context, method, url string, headers map[string]string,
	body []byte) (status int, raw []byte, err error) {

	var rd io.Reader
	if len(body) > 0 {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return 0, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.hc().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	// 4MB 上限：模型列表可能很大（几百个），但对话流不走这里。
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if rerr != nil {
		return resp.StatusCode, nil, fmt.Errorf("read body: %w", rerr)
	}
	return resp.StatusCode, raw, nil
}

// FetchModels 拉模型列表。
//
// 兼容两种响应形态（实测各家不一）：
//
//	{"data":[{"id":"gpt-4"},...]}          OpenAI 标准
//	{"models":["gpt-4",...]}               简化形态
//	["gpt-4",...]                          裸数组
//
// 拉不到就返回静态表兜底，绝不返回空 —— 空列表会让模型广场整域消失，
// 而用户看不出是「上游挂了」还是「这平台没模型」。
func (c *Client) FetchModels(ctx context.Context, in *Instance, cred Credential, ua string) ([]string, error) {
	if in.ModelsURL == "" {
		return append([]string(nil), in.StaticModels...), nil
	}
	timeout := time.Duration(in.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	status, raw, err := c.doJSON(cctx, http.MethodGet, in.ModelsURL,
		c.buildHeaders(in, cred, ua), nil)
	if err != nil {
		return append([]string(nil), in.StaticModels...), err
	}
	if status >= 400 {
		return append([]string(nil), in.StaticModels...),
			fmt.Errorf("models endpoint http %d: %s", status, truncate(string(raw), 160))
	}
	ids := parseModelIDs(raw)
	if len(ids) == 0 {
		return append([]string(nil), in.StaticModels...),
			fmt.Errorf("models 响应里没解析出任何 id（body 前 160 字：%s）", truncate(string(raw), 160))
	}
	return ids, nil
}

// parseModelIDs 从三种已知形态里抽模型 id。
func parseModelIDs(raw []byte) []string {
	// 形态 1：{"data":[{"id":...}]}
	var std struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &std) == nil && len(std.Data) > 0 {
		out := make([]string, 0, len(std.Data))
		for _, m := range std.Data {
			if id := strings.TrimSpace(m.ID); id != "" {
				out = append(out, id)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	// 形态 2：{"models":["a","b"]}
	var alt struct {
		Models []string `json:"models"`
	}
	if json.Unmarshal(raw, &alt) == nil && len(alt.Models) > 0 {
		out := make([]string, 0, len(alt.Models))
		for _, id := range alt.Models {
			if s := strings.TrimSpace(id); s != "" {
				out = append(out, s)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	// 形态 3：裸数组
	var arr []string
	if json.Unmarshal(raw, &arr) == nil {
		out := make([]string, 0, len(arr))
		for _, id := range arr {
			if s := strings.TrimSpace(id); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
