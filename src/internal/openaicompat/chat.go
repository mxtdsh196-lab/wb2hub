package openaicompat

// chat.go 对话转发 + 续期。
//
// ── 为什么对话是「透传」而不是「解析重写」────────────────────────────
//
// 本包处理的都是标准 OpenAI 协议，客户端发什么就转发什么，**只在必要处改**：
//
//	· model 去掉 `<prefix>:` 前缀（上游不认识我们的命名空间）
//	· ForceStream 时强制 stream=true
//	· Authorization 换成账号的 key
//
// 不做请求体重写（不像 minimax/monkeycode 那样要「把 messages 拍平成纯文本」），
// 因为上游本来就懂 OpenAI 格式。**少一层转换 = 少一类 bug**，尤其 tools /
// tool_calls / 多模态这些结构，转一次就可能丢字段。
//
// ── 为什么不解析响应 ──────────────────────────────────────────────────
//
// 直接把上游的 SSE / JSON 原样转给客户端。理由同上：OpenAI 格式是契约，
// 我们不比上游更懂它。唯一例外是「透传前先看一眼状态码」，用于错误分类
// 和换号决策。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ChatResult 一次对话转发的结果。
type ChatResult struct {
	// Status 上游 HTTP 状态码（0 = 传输层失败）。
	Status int
	// Body 上游响应体（流式时是 ReadCloser，由调用方 Close）。
	Body io.ReadCloser
	// Raw 非流式时的完整响应体；流式时为 nil。
	Raw []byte
	// Err 传输层错误（Status==0 时才有意义）。
	Err error
}

// Chat 把请求转发到上游。
//
// body 是**客户端原始请求体**，本函数只做三件事：改 model、可选强制流式、
// 换鉴权头。返回的 Body 由调用方负责 Close。
func (c *Client) Chat(ctx context.Context, in *Instance, cred Credential,
	body []byte, ua string, stream bool) (*ChatResult, error) {

	// 改 model：去掉我们的前缀，上游不认识 `lobsterai:xxx` 这种命名。
	patched, err := stripModelPrefix(body, in.Name)
	if err != nil {
		return nil, fmt.Errorf("patch request body: %w", err)
	}
	// 强制流式：有些上游对 stream:false 行为未定义（LobsterAI 就是）。
	if in.ForceStream && !stream {
		patched, err = forceStreamTrue(patched)
		if err != nil {
			return nil, fmt.Errorf("force stream: %w", err)
		}
	}

	headers := c.buildHeaders(in, cred, ua)
	if stream || in.ForceStream {
		// 流式必须声明接受 SSE，否则部分上游会回 JSON。
		headers["Accept"] = "text/event-stream"
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, in.BaseURL,
		bytes.NewReader(patched))
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.hc().Do(req)
	if err != nil {
		// 传输层失败：Status=0，交调用方走「换号」分支（不罚号）。
		return &ChatResult{Status: 0, Err: err}, nil
	}
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		return &ChatResult{Status: resp.StatusCode, Raw: raw}, nil
	}
	return &ChatResult{Status: resp.StatusCode, Body: resp.Body}, nil
}

// stripModelPrefix 把请求体里的 `model` 去掉 `<prefix>:` 前缀。
//
// 只动 model 一个字段，其余字节原样保留（用 json.RawMessage 逐字段拷贝会
// 丢掉未知字段，而 OpenAI 请求体里有大量可选字段 —— 丢掉就是静默降级）。
func stripModelPrefix(body []byte, prefix string) ([]byte, error) {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(body, &probe); err != nil {
		return nil, fmt.Errorf("request body is not a JSON object: %w", err)
	}
	raw, ok := probe["model"]
	if !ok {
		return body, nil // 没 model 字段：原样转发，让上游报错
	}
	var model string
	if err := json.Unmarshal(raw, &model); err != nil {
		return body, nil // model 不是字符串：原样转发
	}
	want := prefix + ":"
	if !strings.HasPrefix(model, want) {
		return body, nil // 没前缀：原样转发（可能是别的域的模型名）
	}
	stripped := strings.TrimPrefix(model, want)
	enc, err := json.Marshal(stripped)
	if err != nil {
		return nil, err
	}
	probe["model"] = enc
	return json.Marshal(probe)
}

// forceStreamTrue 把 stream 强制改成 true。
func forceStreamTrue(body []byte) ([]byte, error) {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(body, &probe); err != nil {
		return nil, err
	}
	probe["stream"] = json.RawMessage("true")
	return json.Marshal(probe)
}

// Refresh 续期。成功时更新 cred 并返回。
//
// ── 为什么请求体要带 Extra ─────────────────────────────────────────────
//
// 有些平台的 refresh 不是「只带 refresh_token」就够。LobsterAI 必须同时带
// uuid / firstKeyfrom / latestKeyfrom —— 这三个字段是登录时客户端生成的，
// 服务端要求续期时原样回传。丢了就续期失败，用户只能重新登录。
//
// 这个坑参考实现专门标注为「最容易漏掉的地方」，与本项目踩过的 qoder RT
// 轮换、minimax device_id 同型：**协议里没写但你少一个字段就不工作**。
func (c *Client) Refresh(ctx context.Context, in *Instance, cred Credential, ua string) (Credential, error) {
	if in.RefreshURL == "" {
		return cred, fmt.Errorf("该实例未配置 refresh_url，无法自动续期（请重新导入 Key）")
	}
	if strings.TrimSpace(cred.RefreshToken) == "" {
		return cred, fmt.Errorf("凭据里没有 refresh_token，无法续期（请重新导入 Key）")
	}

	body := map[string]any{"refresh_token": cred.RefreshToken}
	// 按配置的字段名从 Extra 原样回传。
	for _, k := range in.RefreshExtra {
		if v, ok := cred.Extra[k]; ok && v != "" {
			body[k] = v
		}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return cred, err
	}

	timeout := time.Duration(in.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	status, raw, err := c.doJSON(cctx, http.MethodPost, in.RefreshURL,
		c.buildHeaders(in, cred, ua), payload)
	if err != nil {
		return cred, fmt.Errorf("refresh request: %w", err)
	}
	if status >= 400 {
		return cred, fmt.Errorf("refresh http %d: %s", status, truncate(string(raw), 200))
	}

	// 各家响应字段名不完全一致，把常见形态都认一遍。
	var resp struct {
		// 标准 OAuth
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		// 驼峰变体
		AccessTokenCamel  string `json:"accessToken"`
		RefreshTokenCamel string `json:"refreshToken"`
		ExpiresInCamel    int64  `json:"expiresIn"`
		// 套一层 data 的
		Data *struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			ExpiresIn    int64  `json:"expires_in"`
			Token        string `json:"token"`
		} `json:"data"`
		// 有的平台直接回 token
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return cred, fmt.Errorf("refresh 响应非 JSON: %s", truncate(string(raw), 160))
	}

	at := firstNonEmpty(resp.AccessToken, resp.AccessTokenCamel, resp.Token)
	rt := firstNonEmpty(resp.RefreshToken, resp.RefreshTokenCamel)
	exp := firstNonZero(resp.ExpiresIn, resp.ExpiresInCamel)
	if resp.Data != nil {
		at = firstNonEmpty(at, resp.Data.AccessToken, resp.Data.Token)
		rt = firstNonEmpty(rt, resp.Data.RefreshToken)
		exp = firstNonZero(exp, resp.Data.ExpiresIn)
	}
	if at == "" {
		return cred, fmt.Errorf("refresh 响应里没有 access token: %s", truncate(string(raw), 200))
	}

	out := cred
	out.APIKey = at
	if rt != "" {
		// 没给新 RT 就保留旧的（有些平台 RT 长期不变）。
		out.RefreshToken = rt
	}
	if exp > 0 {
		// 量级上限 10 年：防止上游脏值把 ExpiresAt 推到荒谬未来，
		// 导致 NeedsRefresh 永假、token 永不刷新反而真过期。
		const maxExpiresIn = int64(10 * 365 * 24 * 3600)
		if exp < maxExpiresIn {
			out.ExpiresAt = c.now().Add(time.Duration(exp) * time.Second).Unix()
		}
	}
	return out, nil
}

// ResolveUA 计算本次请求的 User-Agent。
//
// 为什么要动态版本：LobsterAI 用固定 UA 会触发 40302 TEMP_RESTRICTED
// （「勿通过第三方反向代理或插件转接」）。参考实现实测：固定 UA +
// 时间戳 keyfrom 必被拒，官方客户端与 opencode-lobster-auth 都用
// `LobsterAI/<动态版本号>`。
//
// 拉不到就回落 FallbackClientVersion —— 宁可发个旧版本号，也不要发固定串。
func (c *Client) ResolveUA(ctx context.Context, in *Instance, cred Credential) string {
	if in.UATemplate == "" {
		return "" // 没配就交给 Go 默认 UA
	}
	ver := in.FallbackClientVersion
	if in.ClientVersionURL != "" {
		if v := c.fetchClientVersion(ctx, in, cred); v != "" {
			ver = v
		}
	}
	if ver == "" {
		return "" // 模板有 {version} 但拿不到版本号：返回空，避免发出 "LobsterAI/{version}"
	}
	return strings.ReplaceAll(in.UATemplate, "{version}", ver)
}

// fetchClientVersion 拉客户端版本号。
//
// 失败返回空串（不报错）：版本号拿不到只是 UA 退化，不该让整个请求失败。
func (c *Client) fetchClientVersion(ctx context.Context, in *Instance, cred Credential) string {
	timeout := time.Duration(in.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// 注意：版本接口通常**不需要鉴权**，且响应**不是**统一信封。
	status, raw, err := c.doJSON(cctx, http.MethodGet, in.ClientVersionURL, map[string]string{
		"Accept":     "application/json",
		"User-Agent": strings.ReplaceAll(in.UATemplate, "{version}", in.FallbackClientVersion),
	}, nil)
	if err != nil || status >= 400 {
		return ""
	}
	// 只认字符串型版本号，字段名各家不同，逐个试。
	var probe map[string]any
	if json.Unmarshal(raw, &probe) != nil {
		return ""
	}
	for _, key := range []string{"version", "latest", "latestVersion", "versionName", "date"} {
		if v, ok := probe[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	// 嵌套一层 data 的形态
	if data, ok := probe["data"].(map[string]any); ok {
		for _, key := range []string{"version", "latest", "latestVersion", "versionName", "date"} {
			if v, ok := data[key].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func firstNonZero(vals ...int64) int64 {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}
