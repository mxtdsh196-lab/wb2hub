// client.go Qoder 推理客户端：COSY 签名 + **信封式 SSE** 解包 + 网关故障切换。
//
// ── 与其它四域最大的不同：SSE 是"信封套内层" ──────────────────────────
//
// 上游不是把 OpenAI chunk 直接放进 `data:`，而是套一层信封：
//
//	data:{"headers":…,"body":"<内层 OpenAI chunk>","statusCodeValue":200}
//
// 且：
//   - `body=="[DONE]"` 结束；
//   - **`statusCodeValue != 200` 是流内错误**（HTTP 可能仍是 200！）——
//     只看 HTTP 码会把它当成功（同 trae 9074 的教训：谎报成功比报错更糟）；
//   - `body` 不是字符串且 status==200 → 是心跳/占位帧，**跳过不是错误**。
//
// ── 空噪声 delta ──────────────────────────────────────────────────────
//
// 上游会给 delta 塞 `extra_fields` / `refusal` / 空 `reasoning_content` /
// 空 `tool_calls` 等占位，统一剔除，避免把"什么都没说"的帧当内容转发。
// 注意：`reasoning_content` 是**真实思考内容**（多轮一致性依赖它），只有为空才删。
package qoder

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"workbuddy2api/internal/upstream"
)

// EventKind 中立事件类型。
type EventKind int

const (
	EventContent EventKind = iota
	EventReasoning
	EventToolCalls
	EventUsage
	EventFinish
	EventError
)

// Event 归一化后的事件（供 realm handler 转成 OpenAI chunk）。
type Event struct {
	Kind         EventKind
	Content      string
	ToolCalls    []map[string]any
	FinishReason string
	Usage        *Usage
	ErrKind      ErrKind
	ErrCode      int
	ErrMessage   string
}

// Usage token 用量。
type Usage struct {
	PromptTokens     int64
	CompletionTokens int64
	TotalTokens      int64
	CachedTokens     int64
}

// noiseKeys delta 里的占位噪声键（只在**为空**时剔除）。
var noiseKeys = []string{"extra_fields", "refusal", "reasoning_content"}

// ── 请求体构造 ────────────────────────────────────────────────────────

// BuildChatBody 下游 chat 请求体 → Qoder `agent_chat_generation` 请求体。
//
// ★ 只做**结构映射**，不注入/不虚构上游模板字段：逆向记录里的
// `baseprompt.json` 模板与 `chat_context`/`business` 卡片只在桌面端上下文里
// 被验证过，凭空补一套没验证过的默认值会把"上游改版"伪装成"我们发对了"。
func BuildChatBody(payload map[string]any, model string) map[string]any {
	body := map[string]any{
		"stream":   true, // 上游只支持流式
		"model":    model,
		"agent_id": "agent_common",
	}
	if msgs, ok := payload["messages"]; ok && msgs != nil {
		body["messages"] = deepCopyJSON(msgs)
	} else {
		body["messages"] = []any{}
	}
	// ★ 3.12：给带 tool_calls 的 assistant 消息补 `content: ""`。
	//
	// ── 这是那个 400 的真正根因 ──────────────────────────────────────
	//
	// 用户报的错误是：
	//
	//	Messages with role 'tool' must be a response to a preceding message
	//	with 'tool_calls'
	//
	// 文案把人引向「tool 配对有问题」，但实测（2026-10-24，逐形态探测）证明
	// **配对完全正确**，问题在 assistant 消息**缺 content 字段**：
	//
	//	{role:assistant, content:"", tool_calls:[...]}  → ✅ 通过
	//	{role:assistant, tool_calls:[...]}              → ❌ 400
	//
	// 唯一差别就是 content。OpenAI 客户端发 assistant tool_calls 时 content
	// 常为 null 或省略，qoder 上游解析不到 content 就认为这条 assistant 消息
	// 结构不完整 → 不把它登记为「可配对的 tool_calls」→ 后面那条 role:tool
	// 自然就"找不到前置 tool_calls"。
	//
	// 所以错误文案是**误导性**的：它说 tool 没有前置调用，实际是前置调用的
	// 宿主消息缺字段。这也是为什么之前按"配对"方向修了 3.11/3.12 两轮都没
	// 修好 —— 方向错了。
	//
	// 为什么在网关修而不是让客户端改：客户端是标准 OpenAI 行为（content 可省），
	// qoder 是私有协议更严格。网关是适配层，该由它补。
	//
	// 只补 content，不动 tool_calls 本身 —— 已验证 content:"" 不影响语义
	// （asst_empty_content 变体正常返回工具执行结果）。
	if list, ok := body["messages"].([]any); ok {
		for _, m := range list {
			msg, ok := m.(map[string]any)
			if !ok {
				continue
			}
			if role, _ := msg["role"].(string); role != "assistant" {
				continue
			}
			if _, hasCalls := msg["tool_calls"].([]any); !hasCalls {
				continue
			}
			if _, has := msg["content"]; has {
				continue // 已有 content（哪怕是 null）→ 不覆盖
			}
			msg["content"] = ""
		}
	}

	// ★ 3.11：出站前清理「孤儿 tool_call ↔ tool 结果」配对。
	//
	// 此前 qoder 域**完全没有**这层保护（upstream.PrepareBody 里那套
	// repack+cleanup 只在 cn/global 路径生效）。
	//
	// 注意：这层清理**不是**那个 400 的修复（根因见上：缺 content 字段）。
	// 它解决的是另一类问题 —— 客户端把失败的 tool_calls 写进历史却写不回
	// 结果消息，这条坏历史被每次请求重放。留着它当安全网。
	if list, ok := body["messages"].([]any); ok {
		body["messages"] = upstream.RepairToolPairing(list)
	}
	for _, k := range []string{"tools", "tool_choice", "temperature", "top_p", "stop",
		"presence_penalty", "frequency_penalty", "response_format"} {
		if v, ok := payload[k]; ok && v != nil {
			body[k] = v
		}
	}
	params := map[string]any{}
	// max_tokens 两个键名都认（客户端可能用任一）。
	for _, k := range []string{"max_tokens", "max_completion_tokens"} {
		if n, ok := asPositiveInt(payload[k]); ok {
			params["max_tokens"] = n
			break
		}
	}
	effort := ""
	if s, ok := payload["reasoning_effort"].(string); ok {
		effort = s
	}
	if effort == "" {
		if r, ok := payload["reasoning"].(map[string]any); ok {
			if s, ok := r["effort"].(string); ok {
				effort = s
			}
		}
	}
	if effort != "" {
		params["reasoning_effort"] = ClampEffort(effort)
	}
	if len(params) > 0 {
		body["parameters"] = params
	}
	return body
}

// BuildOpenAPIHeaders openapi 业务端点的请求头（**纯 Bearer，无 COSY 签名**）。
//
// X-Machine-ID / X-Session-ID 同样由 uid **稳定派生**：openapi 侧也按设备维度
// 做风控，随机值会与 COSY 推理侧的机器码不一致（同一账号两个设备身份 → 风控）。
func BuildOpenAPIHeaders(c Credential) map[string]string {
	cfg := GetRealmConfig(c.Realm)
	return map[string]string{
		"Content-Type":  "application/json",
		"Accept":        "application/json, text/plain, */*",
		"User-Agent":    ClientUA,
		"Authorization": "Bearer " + c.AccessToken,
		"X-Request-ID":  DeriveRequestID(c.UID),
		"X-Machine-ID":  deriveID(c.UID, "machine"),
		"X-Session-ID":  deriveID(c.UID, "session"),
		"Origin":        cfg.Website,
		"Referer":       cfg.Website + "/",
	}
}

// ── 推理流 ────────────────────────────────────────────────────────────

// StreamChat 发起一次推理并把事件逐个交给 onEvent。
//
// 网关故障切换：非最后一台主机遇**传输层**故障时换官方备用主机
// （api1 → api2 → api3）；最后一台原样上抛（避免"最后一台失败"被误判为可切换）。
// 注意：签名只覆盖 path、不含 host，故换主机**签名依然有效**（见 SignPath）。
func StreamChat(ctx context.Context, hc *http.Client, cred Credential,
	payload map[string]any, model string, onEvent func(Event) error) error {

	sess, err := NewCosySession(cred.Identity())
	if err != nil {
		return err
	}
	body := BuildChatBody(payload, model)
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	// ★ 请求体必须是 Qoder 自定义 Base64 变体，不是 JSON。
	encoded := QoderEncode(raw)

	hosts := GatewayHosts(cred.Realm)
	var lastErr error
	for i, host := range hosts {
		last := i == len(hosts)-1
		err := streamHost(ctx, hc, sess, host, encoded, model, onEvent)
		if err == nil {
			return nil
		}
		lastErr = err
		// 只对**传输层**故障切换主机；已拿到 HTTP 响应的错误（如 401/配额）
		// 换主机也一样，直接上抛。
		if last || !isTransportErr(err) {
			return err
		}
	}
	return lastErr
}

// isTransportErr 判定是否为传输层错误（可换主机重试）。
func isTransportErr(err error) bool {
	if err == nil {
		return false
	}
	var he *Error
	if ok := asError(err, &he); ok {
		return false // 已分类的上游错误：非传输层
	}
	return true
}

// streamHost 对单台主机建流并解包。
func streamHost(ctx context.Context, hc *http.Client, sess *CosySession,
	host, encoded, model string, onEvent func(Event) error) error {

	url := host + EpChat
	headers := sess.Headers(encoded, url, model, true, "", "")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(encoded))
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err // 传输层错误：可换主机
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		body := string(raw)
		return &Error{Kind: ClassifyBody(resp.StatusCode, body),
			Status: resp.StatusCode, Message: "chat failed: " + clipText(body, 200)}
	}
	return readEnvelopeStream(resp.Body, onEvent)
}

// readEnvelopeStream 逐帧读 SSE，解信封 → 内层 chunk → 事件。
func readEnvelopeStream(r io.Reader, onEvent func(Event) error) error {
	sc := bufio.NewScanner(r)
	// SSE 单帧可能很长（内层 chunk 含大段 content）；给足缓冲。
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || !strings.HasPrefix(line, "data:") {
			continue // 空行/注释/事件名行：跳过
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			return nil
		}
		events, done, err := decodeEnvelope(data)
		if err != nil {
			return err
		}
		for _, ev := range events {
			if err := onEvent(ev); err != nil {
				return err
			}
		}
		if done {
			return nil
		}
	}
	return sc.Err()
}

// decodeEnvelope 单帧 → 事件列表。(done=true 表示 [DONE])。
//
// 三种情况（逐字对照参考实现 decode_envelope）：
//   - 空/无 body 且 status==200 → 心跳/占位，返回空（**不是错误**）；
//   - status != 200 → 流内错误事件（HTTP 可能仍是 200！）；
//   - 正常 → 解内层 chunk。
func decodeEnvelope(data string) ([]Event, bool, error) {
	var outer map[string]any
	if err := json.Unmarshal([]byte(data), &outer); err != nil {
		return nil, false, &Error{Kind: ErrServer,
			Message: "unparsable Qoder SSE envelope: " + clipText(data, 160)}
	}
	status := toStatus(outer["statusCodeValue"])
	bodyRaw, isStr := outer["body"].(string)
	if !isStr {
		if status == 200 {
			return nil, false, nil // 心跳/占位帧
		}
		// 非 200 且无 body：把整个外层 JSON 当错误正文（信息量更大）。
		b, _ := json.Marshal(outer)
		return []Event{{Kind: EventError, ErrKind: ClassifyBody(status, string(b)),
			ErrCode: status, ErrMessage: clipText(string(b), 200)}}, false, nil
	}
	if bodyRaw == "[DONE]" {
		return nil, true, nil
	}
	if status != 200 {
		return []Event{{Kind: EventError, ErrKind: ClassifyBody(status, bodyRaw),
			ErrCode: status, ErrMessage: clipText(bodyRaw, 200)}}, false, nil
	}
	events, err := parseInnerChunk(bodyRaw)
	if err != nil {
		return nil, false, err
	}
	return events, false, nil
}

// parseInnerChunk 内层 OpenAI chunk → 事件（一帧可同时含正文/思考/工具/用量/结束）。
func parseInnerChunk(body string) ([]Event, error) {
	var payload map[string]any
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		return nil, &Error{Kind: ErrServer,
			Message: "unparsable Qoder inner chunk: " + clipText(body, 160)}
	}
	var out []Event
	var delta map[string]any
	finish := ""
	if choices, ok := payload["choices"].([]any); ok && len(choices) > 0 {
		if ch, ok := choices[0].(map[string]any); ok {
			if d, ok := ch["delta"].(map[string]any); ok {
				delta = cleanDelta(d)
			}
			if fr, ok := ch["finish_reason"].(string); ok && fr != "" {
				finish = fr
			}
		}
	}
	if delta != nil {
		if calls := toolCalls(delta); len(calls) > 0 {
			out = append(out, Event{Kind: EventToolCalls, ToolCalls: calls})
		}
		if c, ok := delta["content"].(string); ok && c != "" {
			out = append(out, Event{Kind: EventContent, Content: c})
		}
		if r, ok := delta["reasoning_content"].(string); ok && r != "" {
			out = append(out, Event{Kind: EventReasoning, Content: r})
		}
	}
	if u, ok := payload["usage"].(map[string]any); ok {
		out = append(out, Event{Kind: EventUsage, Usage: parseUsage(u)})
	}
	if finish != "" {
		out = append(out, Event{Kind: EventFinish, FinishReason: finish})
	}
	return out, nil
}

// cleanDelta 剔除 delta 里的空噪声字段（只删假值，非空一律保留）。
func cleanDelta(d map[string]any) map[string]any {
	out := make(map[string]any, len(d))
	for k, v := range d {
		out[k] = v
	}
	for _, k := range noiseKeys {
		if v, ok := out[k]; ok && isEmptyJSON(v) {
			delete(out, k)
		}
	}
	if calls, ok := out["tool_calls"].([]any); ok && len(calls) == 0 {
		delete(out, "tool_calls")
	}
	if fc, ok := out["function_call"]; ok && isBlankFunctionCall(fc) {
		delete(out, "function_call")
	}
	return out
}

// toolCalls delta 里的工具调用：OpenAI `tool_calls` 数组 + 旧式单数 `function_call`。
func toolCalls(d map[string]any) []map[string]any {
	var out []map[string]any
	if raw, ok := d["tool_calls"].([]any); ok {
		for _, c := range raw {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			if isBlankFunctionCall(cm["function"]) {
				continue
			}
			out = append(out, cm)
		}
	}
	if fc, ok := d["function_call"].(map[string]any); ok && !isBlankFunctionCall(fc) {
		out = append(out, map[string]any{"type": "function", "function": fc})
	}
	return out
}

// isBlankFunctionCall 无 name 且 arguments 为空 —— 纯占位，应剔除。
//
// ★ 有 name 的一律保留（首片），有 arguments 的一律保留（续片）——
// 只有"两样都没有"才是噪声。
func isBlankFunctionCall(v any) bool {
	fc, ok := v.(map[string]any)
	if !ok {
		return v == nil
	}
	if s, ok := fc["name"].(string); ok && strings.TrimSpace(s) != "" {
		return false
	}
	args, ok := fc["arguments"]
	if !ok || args == nil {
		return true
	}
	switch a := args.(type) {
	case string:
		return strings.TrimSpace(a) == ""
	case map[string]any:
		return len(a) == 0
	}
	return false
}

// parseUsage 解析用量（cached_tokens 可能在顶层或 details 里）。
func parseUsage(raw map[string]any) *Usage {
	u := &Usage{
		PromptTokens:     asInt64(raw["prompt_tokens"]),
		CompletionTokens: asInt64(raw["completion_tokens"]),
		TotalTokens:      asInt64(raw["total_tokens"]),
		CachedTokens:     asInt64(raw["cached_tokens"]),
	}
	if d, ok := raw["prompt_tokens_details"].(map[string]any); ok {
		if c := asInt64(d["cached_tokens"]); c > 0 {
			u.CachedTokens = c
		}
	}
	return u
}

// ── 模型列表 ──────────────────────────────────────────────────────────

// ModelInfo 模型条目（上游给了才透传，缺失留零值 —— 不编造）。
type ModelInfo struct {
	ID                string
	Name              string
	CreditRate        float64
	MaxInputTokens    int64
	SupportsImages    bool
	SupportsToolCall  bool
	SupportsReasoning bool
	HasCreditRate     bool
}

// FetchModels 拉模型清单。**必须带整套 COSY 签名头**，且签名 body 为
// `qoderEncode(b"")`（服务端校验签名与请求体一致）；方法必须是 GET
// （带头 POST/PUT 会 400，不带头裸 GET 会 403）。
func FetchModels(ctx context.Context, hc *http.Client, cred Credential) ([]ModelInfo, error) {
	sess, err := NewCosySession(cred.Identity())
	if err != nil {
		return nil, err
	}
	cfg := GetRealmConfig(cred.Realm)
	url := cfg.Gateway + EpModels
	// ★ 签名用的 body 与真实发送的 body 必须一致：GET 的 body 是空串编码。
	signBody := QoderEncode(nil)
	headers := sess.Headers(signBody, url, "", false, "", "")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, strings.NewReader(signBody))
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, &Error{Kind: ClassifyBody(resp.StatusCode, string(raw)),
			Status: resp.StatusCode, Message: "models failed: " + clipText(string(raw), 200)}
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, &Error{Kind: ErrServer, Message: "models 响应非 JSON"}
	}
	// 兼容信封包装（部分网关会包一层 body）。
	if body, ok := doc["body"].(string); ok && body != "" {
		var inner map[string]any
		if json.Unmarshal([]byte(body), &inner) == nil {
			if _, hasChat := inner["chat"]; hasChat {
				doc = inner
			}
		}
	}
	chat, ok := doc["chat"].([]any)
	if !ok {
		return nil, &Error{Kind: ErrServer, Message: "models 响应缺 chat 列表"}
	}
	out := make([]ModelInfo, 0, len(chat))
	for _, it := range chat {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		key, _ := m["key"].(string)
		if key == "" {
			continue
		}
		mi := ModelInfo{ID: key}
		if n, ok := m["display_name"].(string); ok {
			mi.Name = n
		}
		if f, ok := asFloat(m["price_factor"]); ok {
			mi.CreditRate, mi.HasCreditRate = f, true
		}
		mi.MaxInputTokens = asInt64(m["max_input_tokens"])
		mi.SupportsImages = asBool(m["is_vl"])
		mi.SupportsToolCall = asBool(m["supportsToolCall"])
		mi.SupportsReasoning = asBool(m["is_reasoning"])
		out = append(out, mi)
	}
	if len(out) == 0 {
		return nil, &Error{Kind: ErrServer, Message: "models 未返回可用模型"}
	}
	return out, nil
}

// ── 工具 ──────────────────────────────────────────────────────────────

// toStatus 信封 statusCodeValue → int（int/数字字符串；异常回 502）。
func toStatus(v any) int {
	switch t := v.(type) {
	case nil:
		return 200
	case bool:
		return 502 // 布尔不是合法状态码
	case float64:
		return int(t)
	case int:
		return t
	case int64:
		return int(t)
	case string:
		var n int
		if _, err := fmt.Sscanf(strings.TrimSpace(t), "%d", &n); err == nil {
			return n
		}
		return 502
	}
	return 502
}

func isEmptyJSON(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return t == ""
	case bool:
		return !t
	case map[string]any:
		return len(t) == 0
	case []any:
		return len(t) == 0
	case float64:
		return t == 0
	}
	return false
}

func asInt64(v any) int64 {
	switch t := v.(type) {
	case float64:
		return int64(t)
	case int64:
		return t
	case int:
		return int64(t)
	}
	return 0
}

func asFloat(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case int64:
		return float64(t), true
	case int:
		return float64(t), true
	}
	return 0, false
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func asPositiveInt(v any) (int64, bool) {
	n := asInt64(v)
	if n <= 0 {
		return 0, false
	}
	return n, true
}

// asError errors.As 的轻量替身（避免为一个判定引入 errors 包与泛型样板）。
func asError(err error, target **Error) bool {
	if e, ok := err.(*Error); ok {
		*target = e
		return true
	}
	return false
}

// deepCopyJSON 深拷贝 JSON 值（避免改动下游传入的 payload 结构）。
func deepCopyJSON(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, vv := range t {
			out[k] = deepCopyJSON(vv)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, vv := range t {
			out[i] = deepCopyJSON(vv)
		}
		return out
	}
	return v
}
