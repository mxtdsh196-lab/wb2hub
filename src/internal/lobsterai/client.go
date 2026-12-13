// Package lobsterai 有道龙虾（LobsterAI）域实现（3.77）。
//
// ── 与 openaicompat 通用通道的关系 ─────────────────────────────────
//
// LobsterAI 的对话接口就是标准 OpenAI 协议，本来配一条 openaicompat 实例
// 就能用。但它比通用通道多出四块能力，值得单独成域：
//
//	· 续期要回传 5 个归因字段（refreshToken/firstKeyfrom/latestKeyfrom/uuid/userId）
//	· 每日签到是**三步链**（slot → context → check_in），不是打一次完事
//	· 积分余额 + 套餐信息（/api/user/profile-summary）
//	· 专用风控：固定 UA → 40302 TEMP_RESTRICTED（"勿通过第三方反向代理"）
//
// 通用通道的定位是「零平台知识、只读配置」，把这些塞进去会破坏那个定位。
//
// ── 五条上游硬约束（每条都踩过）──────────────────────────────────
//
//  1. **UA 必须带动态客户端版本**。固定 UA 会回 40302 TEMP_RESTRICTED，
//     原文「勿通过第三方反向代理或插件转接」。官方客户端形态是
//     `LobsterAI/<version>`，版本号从客户端状态文件读，读不到用兜底值。
//
//  2. **必须带两个能力头**：
//     X-LobsterAI-Client-Capabilities: virtual-models-v1,kimi-k3-agentic-v1,thinking-level-control-v1
//     X-LobsterAI-Client-Version: <version>
//     缺 kimi-k3-agentic-v1 → 模型列表少一个；缺 thinking-level-control-v1
//     → reasoning_effort:"off" 直接 500。
//
//  3. **续期要 5 个归因字段**，缺一个就失败。参考实现把它列为"最容易
//     漏掉的地方"——漏了表现为"用了几天突然登不上"。
//
//  4. **签到必须带 configRevision**。三步链里 context 返回的 revision 是
//     check_in 的必填参数，缺了上游直接拒（看起来像"活动不存在"）。
//
//  5. **响应是 {code, message, data} 信封**。HTTP 200 + code!=0 也是失败；
//     40100 / 40101 / 41602 是**终态**（RefreshToken 死 / 账号没了 / 套餐不含），
//     重试无意义，必须让用户重新登录。
package lobsterai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"workbuddy2api/internal/androidtls"
)

const (
	// ServerBase 官方服务端。
	ServerBase = "https://lobsterai-server.youdao.com"
	// ProxyBase OpenAI 兼容代理（对话走这里）。
	ProxyBase = ServerBase + "/api/proxy/v1"
	// PathChat 对话端点（完整路径）。
	PathChat = ProxyBase + "/chat/completions"
	// PathModels 模型目录。
	PathModels = ServerBase + "/api/models/available"
	// PathProfile 账号/套餐/积分。
	PathProfile = ServerBase + "/api/user/profile-summary"
	// PathRefresh 续期。
	PathRefresh = ServerBase + "/api/auth/refresh"
	// PathActivitySlot 签到活动槽（第一步）。
	PathActivitySlot = ServerBase + "/api/client-activities/slot"
	// PathActivityContext 活动版本号（第二步），后面拼 activityCode。
	PathActivityContext = ServerBase + "/api/client-activities/"
	// PathCheckin 领奖（第三步），前面拼 activityCode。
	PathCheckin = PathServerBaseCheckin

	// HeaderCapabilities 能力头名。
	HeaderCapabilities = "X-LobsterAI-Client-Capabilities"
	// HeaderClientVersion 客户端版本头名。
	HeaderClientVersion = "X-LobsterAI-Client-Version"
	// ClientCapabilities 能力头值。
	//
	// ★三个都要：virtual-models-v1 是虚拟模型列表，kimi-k3-agentic-v1 少一个
	// 模型，thinking-level-control-v1 不管会 500。
	ClientCapabilities = "virtual-models-v1,kimi-k3-agentic-v1,thinking-level-control-v1"
	// FallbackClientVersion 读不到真实版本时的兜底。
	FallbackClientVersion = "2026.11.20"
	// CheckinPlacement 签到槽的 placement 参数。
	CheckinPlacement = "desktop_sidebar"
	// FallbackCheckinActivity 读不到槽时的兜底活动码。
	FallbackCheckinActivity = "daily-check-in-evergreen-prod-20260814"
)

// PathServerBaseCheckin 单独抽出来是因为它要拼活动码，写成常量表达式更清楚。
const PathServerBaseCheckin = ServerBase + "/api/client-activities/"

// terminalRefreshCodes 续期失败的**终态**码：重试无意义。
//
//	40100 refresh token 无效/过期
//	40101 账号不存在
//	41602 套餐不包含该能力
var terminalRefreshCodes = map[int]bool{40100: true, 40101: true, 41602: true}

// Client 上游客户端。零值可用。
type Client struct {
	HTTP *http.Client
	// UA 覆盖默认 User-Agent（测试用）。
	UA string
	// Now 测试注入时钟。
	Now func() time.Time
	// ClientVersion 客户端版本（动态读，为空则用兜底）。
	ClientVersion string
}

func (c *Client) now() time.Time {
	if c != nil && c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) version() string {
	if c != nil && strings.TrimSpace(c.ClientVersion) != "" {
		return strings.TrimSpace(c.ClientVersion)
	}
	return FallbackClientVersion
}

// hc 底层客户端。★必须走 androidtls（Android 根证书池为空）。
func (c *Client) hc() *http.Client {
	if c != nil && c.HTTP != nil {
		return c.HTTP
	}
	return androidtls.NewClient(0, nil)
}

// userAgent 构造官方客户端形态的 UA。
//
// ★固定 UA 会触发 40302 TEMP_RESTRICTED（"勿通过第三方反向代理或插件转接"）。
// 必须带**动态版本号**，让它看起来和本机安装的客户端同版本。
func (c *Client) userAgent() string {
	if c != nil && strings.TrimSpace(c.UA) != "" {
		return strings.TrimSpace(c.UA)
	}
	return "LobsterAI/" + c.version()
}

// headers 构造请求头。
//
// token 为空则不写 Authorization（续期与活动槽都不需要）。
func (c *Client) headers(token string) http.Header {
	h := http.Header{}
	h.Set("User-Agent", c.userAgent())
	h.Set("Accept", "application/json")
	h.Set("Content-Type", "application/json")
	h.Set("Accept-Language", "zh-CN,zh;q=0.9")
	h.Set("Origin", "https://lobsterai.youdao.com")
	h.Set("Referer", "https://lobsterai.youdao.com/portal")
	h.Set(HeaderCapabilities, ClientCapabilities)
	h.Set(HeaderClientVersion, c.version())
	token = strings.TrimSpace(token)
	// ★3.85：两种鉴权形态。
	//
	//	ck:lobsterai_web_session=xxx → Cookie鉴权（网页版/网页抓包得到）
	//	其它非空 → Bearer鉴权（桌面客户端token）
	//
	//为什么要支持Cookie：桌面客户端的 accessToken存在于客户端 SQLite
	// （%APPDATA%\LobsterAI\lobsterai.sqlite的 kv.auth_tokens），没有电脑
	//就拿不到。而网页版 portal登录后浏览器持有 lobsterai_web_session
	//这个 cookie，它同样能调 /api/user/profile-summary、
	// /api/models/available、/api/proxy/v1/chat/completions ——实测全部200。
	//
	//前缀用 ck:而不是猜字符串形状：web session是 base64-ish，和 JWT
	//形态可能撞车，显式前缀比"长得像不像"可靠。
	if strings.HasPrefix(token, "ck:") {
		ck := strings.TrimSpace(strings.TrimPrefix(token, "ck:"))
		if ck != "" {
			h.Set("Cookie", ck)
		}
		return h
	}
	if token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	return h
}

// envelope 解 {code, message, data} 信封。
func envelope(raw []byte) (code int, message string, data json.RawMessage, ok bool) {
	var w struct {
		Code    *int            `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
		// 有的接口把 data 平铺在顶层，没有 code 字段。
		AccessToken string `json:"accessToken"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return 0, "", nil, false
	}
	if w.Code == nil {
		// 没有 code 字段：视为成功（如 profile-summary 直接回数据）
		return 0, w.Message, json.RawMessage(raw), true
	}
	if *w.Code != 0 {
		return *w.Code, w.Message, w.Data, false
	}
	if len(w.Data) == 0 {
		return 0, w.Message, json.RawMessage(raw), true
	}
	return 0, w.Message, w.Data, true
}

// Error 上游业务失败。
type Error struct {
	Status  int
	Code    int
	Message string
	Raw     string
}

func (e *Error) Error() string {
	parts := make([]string, 0, 3)
	if e.Status > 0 {
		parts = append(parts, fmt.Sprintf("HTTP %d", e.Status))
	}
	if e.Code != 0 {
		parts = append(parts, fmt.Sprintf("code=%d", e.Code))
	}
	if e.Message != "" {
		parts = append(parts, e.Message)
	}
	if len(parts) == 0 {
		return "lobsterai request failed"
	}
	return strings.Join(parts, " / ")
}

// Terminal 报告这个错误是终态（重试无意义，必须重新登录）。
func (e *Error) Terminal() bool {
	return e != nil && terminalRefreshCodes[e.Code]
}

// doJSON 发请求，返回 (HTTP 状态, 原始 body)。
func (c *Client) doJSON(ctx context.Context, method, rawURL string,
	h http.Header, body any) (int, []byte, http.Header, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, nil, fmt.Errorf("marshal body: %w", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rdr)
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

// call 调一个信封接口，成功返回 data。
func (c *Client) call(ctx context.Context, method, rawURL, token string, body any) (json.RawMessage, error) {
	st, raw, _, err := c.doJSON(ctx, method, rawURL, c.headers(token), body)
	if err != nil {
		return nil, err
	}
	code, msg, data, ok := envelope(raw)
	if st != 200 || !ok {
		return nil, &Error{Status: st, Code: code, Message: msg, Raw: string(raw)}
	}
	return data, nil
}

// withQuery 拼查询串（跳过空值）。
func withQuery(base string, kv ...string) string {
	if len(kv)%2 != 0 {
		return base
	}
	q := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		if v := strings.TrimSpace(kv[i+1]); v != "" {
			q.Set(kv[i], v)
		}
	}
	if len(q) == 0 {
		return base
	}
	return base + "?" + q.Encode()
}

// RefreshInput 续期需要的五个归因字段。
//
// ★这五个字段是续期的硬要求，缺一个就失败。它们都由**登录时的客户端**
// 生成，属于客户端指纹，服务端用来判断"是不是同一个安装"。
type RefreshInput struct {
	RefreshToken  string
	FirstKeyfrom  string
	LatestKeyfrom string
	UUID          string
	UserID        int
}

// Refreshed 续期结果。
type Refreshed struct {
	AccessToken string
	// RefreshToken 轮换后的新值；空表示没轮换，沿用旧的。
	RefreshToken string
}

// Refresh 续期。
//
// 注意：这里**不带 Authorization** —— 官方客户端的续期只用 refreshToken
// 加归因字段。带了反而可能被判成"两个身份同时操作"。
func (c *Client) Refresh(ctx context.Context, in RefreshInput) (*Refreshed, error) {
	body := map[string]any{
		"refreshToken":  in.RefreshToken,
		"firstKeyfrom":  in.FirstKeyfrom,
		"latestKeyfrom": in.LatestKeyfrom,
		"uuid":          in.UUID,
		"userId":        in.UserID,
		"version":       c.version(),
	}
	data, err := c.call(ctx, http.MethodPost, PathRefresh, "", body)
	if err != nil {
		return nil, err
	}
	var w struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
	}
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, fmt.Errorf("parse refresh: %w", err)
	}
	if w.AccessToken == "" {
		return nil, fmt.Errorf("续期成功但上游没返回 accessToken")
	}
	return &Refreshed{AccessToken: w.AccessToken, RefreshToken: w.RefreshToken}, nil
}

// Model 模型目录一项（归一化后）。
type Model struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Context   int    `json:"context,omitempty"`
	MaxTokens int    `json:"max_tokens,omitempty"`
	Reasoning bool   `json:"reasoning,omitempty"`
	Images    bool   `json:"images,omitempty"`
	// Busy 上游标记该模型当前繁忙。
	Busy bool `json:"busy,omitempty"`
	// CostMultiplier 计费倍率（1 = 标价）。
	CostMultiplier float64 `json:"cost_multiplier,omitempty"`
}

// FetchModels 拉模型目录。
//
// 响应可能把列表包在 models / list / items / rows / data 任一个键下 ——
// 这是上游不同版本的差异，用 pickList 全试一遍。
func (c *Client) FetchModels(ctx context.Context, token string) ([]Model, error) {
	data, err := c.call(ctx, http.MethodGet, PathModels, token, nil)
	if err != nil {
		return nil, err
	}
	items := pickList(data)
	out := make([]Model, 0, len(items))
	for _, it := range items {
		var m map[string]any
		if err := json.Unmarshal(it, &m); err != nil {
			continue
		}
		id := firstString(m, "id", "modelId")
		if id == "" {
			continue
		}
		name := firstString(m, "modelName", "name")
		if name == "" {
			name = id
		}
		out = append(out, Model{
			ID:             id,
			Name:           name,
			Context:        firstInt(m, "contextWindow", "contextLength", "context_window"),
			MaxTokens:      firstInt(m, "maxTokens", "maxOutputTokens", "max_tokens"),
			Reasoning:      firstBool(m, "reasoning", "supportsReasoning", "supportsThinking", "thinking"),
			Images:         firstBool(m, "multimodal", "supportsImage"),
			Busy:           firstBool(m, "busy"),
			CostMultiplier: firstFloat(m, "costMultiplier"),
		})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("models 响应里没解析出任何模型（body 前 200 字：%s）", truncate(string(data), 200))
	}
	return out, nil
}

// pickList 从几种包装形态里抽出列表。
func pickList(data json.RawMessage) []json.RawMessage {
	// 裸数组
	var arr []json.RawMessage
	if err := json.Unmarshal(data, &arr); err == nil {
		return arr
	}
	// 对象里找已知键
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return nil
	}
	for _, k := range []string{"models", "list", "items", "rows", "data"} {
		if v, ok := m[k]; ok {
			var arr2 []json.RawMessage
			if err := json.Unmarshal(v, &arr2); err == nil && len(arr2) > 0 {
				return arr2
			}
		}
	}
	return nil
}

// firstString / firstInt / firstBool / firstFloat 容错取字段。
//
// 上游同一字段在不同版本里可能叫不同名字（驼峰/下划线），也可能把数字
// 写成字符串。这四个函数把它们统一掉，调用方不用关心形态。
func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func firstInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		switch v := m[k].(type) {
		case float64:
			if v > 0 {
				return int(v)
			}
		case string:
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				return n
			}
		}
	}
	return 0
}

func firstFloat(m map[string]any, keys ...string) float64 {
	for _, k := range keys {
		switch v := m[k].(type) {
		case float64:
			return v
		case string:
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				return f
			}
		}
	}
	return 0
}

func firstBool(m map[string]any, keys ...string) bool {
	for _, k := range keys {
		switch v := m[k].(type) {
		case bool:
			return v
		case string:
			if v == "true" {
				return true
			}
		}
	}
	return false
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}