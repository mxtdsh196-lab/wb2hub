package qoder

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testOpenAPI = "https://openapi.test"

// ── 请求体映射 ────────────────────────────────────────────────────────

// TestBuildChatBodyMapsFields 只做结构映射：白名单字段透传 + parameters 归拢。
func TestBuildChatBodyMapsFields(t *testing.T) {
	in := map[string]any{
		"model":       "ignored-by-us",
		"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
		"temperature": 0.5,
		"tools":       []any{map[string]any{"type": "function"}},
		"max_tokens":  100,
		"stream":      false, // 上游只支持流式，必须被覆盖
	}
	got := BuildChatBody(in, "qmodel_x")
	if got["stream"] != true {
		t.Error("stream 必须强制 true（上游只支持流式）")
	}
	if got["model"] != "qmodel_x" {
		t.Errorf("model=%v", got["model"])
	}
	if got["agent_id"] != "agent_common" {
		t.Errorf("agent_id=%v", got["agent_id"])
	}
	if got["temperature"] != 0.5 {
		t.Errorf("temperature 未透传: %v", got["temperature"])
	}
	if _, ok := got["tools"]; !ok {
		t.Error("tools 未透传")
	}
	p, _ := got["parameters"].(map[string]any)
	if p == nil || asInt64(p["max_tokens"]) != 100 {
		t.Errorf("max_tokens 应归入 parameters: %v", got["parameters"])
	}
}

// TestBuildChatBodyNoFabrication 不凭空补未验证字段，也不改动入参。
func TestBuildChatBodyNoFabrication(t *testing.T) {
	in := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "x"}}}
	got := BuildChatBody(in, "m")
	for _, forbidden := range []string{"chat_context", "business", "baseprompt"} {
		if _, ok := got[forbidden]; ok {
			t.Errorf("不应虚构未验证字段 %q", forbidden)
		}
	}
	if len(in) != 1 {
		t.Error("入参被改动（应深拷贝）")
	}
}

// TestBuildChatBodyReasoningEffort 两种 effort 写法都认。
func TestBuildChatBodyReasoningEffort(t *testing.T) {
	a := BuildChatBody(map[string]any{"reasoning_effort": "high"}, "m")
	if p, _ := a["parameters"].(map[string]any); p == nil || p["reasoning_effort"] != "high" {
		t.Errorf("reasoning_effort 未透传: %v", a["parameters"])
	}
	b := BuildChatBody(map[string]any{"reasoning": map[string]any{"effort": "low"}}, "m")
	if p, _ := b["parameters"].(map[string]any); p == nil || p["reasoning_effort"] != "low" {
		t.Errorf("reasoning.effort 未提取: %v", b["parameters"])
	}
	// 非正 max_tokens 不写入（避免发 0/-1 给上游）。
	c := BuildChatBody(map[string]any{"max_tokens": 0}, "m")
	if _, ok := c["parameters"]; ok {
		t.Errorf("max_tokens=0 不应写入 parameters: %v", c["parameters"])
	}
}

// TestBuildOpenAPIHeadersStableDeviceIDs 设备标识必须**稳定派生**且同 uid 一致。
func TestBuildOpenAPIHeadersStableDeviceIDs(t *testing.T) {
	c := Credential{UID: "u1", AccessToken: "t", Realm: "cn"}
	h1 := BuildOpenAPIHeaders(c)
	h2 := BuildOpenAPIHeaders(c)
	if h1["X-Machine-ID"] != h2["X-Machine-ID"] || h1["X-Session-ID"] != h2["X-Session-ID"] {
		t.Error("设备标识应稳定（随机值会与 COSY 侧机器码不一致 → 风控）")
	}
	if h1["X-Machine-ID"] != deriveID("u1", "machine") {
		t.Error("X-Machine-ID 应与 COSY 侧同源派生")
	}
	if h1["X-Session-ID"] == h1["X-Machine-ID"] {
		t.Error("session 与 machine 应是不同 salt 的派生")
	}
	if h1["Authorization"] != "Bearer t" {
		t.Errorf("Authorization=%q（openapi 是纯 Bearer）", h1["Authorization"])
	}
}

// ── 信封 SSE（最容易静默错的部分）────────────────────────────────────

// TestDecodeEnvelopeInnerChunk 正常信封 → 解出内层 chunk 事件。
func TestDecodeEnvelopeInnerChunk(t *testing.T) {
	frame := `{"statusCodeValue":200,"body":"{\"choices\":[{\"delta\":{\"content\":\"你好\"}}]}"}`
	evs, done, err := decodeEnvelope(frame)
	if err != nil || done {
		t.Fatalf("err=%v done=%v", err, done)
	}
	if len(evs) != 1 || evs[0].Kind != EventContent || evs[0].Content != "你好" {
		t.Fatalf("events=%+v", evs)
	}
}

// TestDecodeEnvelopeDoneInner [DONE] 在内层 → done=true（结束，不是错误）。
func TestDecodeEnvelopeDoneInner(t *testing.T) {
	_, done, err := decodeEnvelope(`{"statusCodeValue":200,"body":"[DONE]"}`)
	if err != nil || !done {
		t.Fatalf("err=%v done=%v（[DONE] 应结束而非报错）", err, done)
	}
}

// TestDecodeEnvelopeHeartbeat 无 body 且 status=200 → 心跳，返回空（**不是错误**）。
func TestDecodeEnvelopeHeartbeat(t *testing.T) {
	evs, done, err := decodeEnvelope(`{"statusCodeValue":200,"headers":{}}`)
	if err != nil || done || len(evs) != 0 {
		t.Fatalf("心跳帧应静默跳过: evs=%v done=%v err=%v", evs, done, err)
	}
}

// ★ TestDecodeEnvelopeInStreamError 流内错误：**HTTP 200 但 statusCodeValue != 200**。
//
// 这条是本模块最重要的断言：只看 HTTP 码会把它当成功（谎报成功比报错更糟，
// 同 trae 9074 的教训）。必须产出带分类的 ERROR 事件。
func TestDecodeEnvelopeInStreamError(t *testing.T) {
	evs, done, err := decodeEnvelope(`{"statusCodeValue":500,"body":"upstream boom"}`)
	if err != nil || done {
		t.Fatalf("err=%v done=%v", err, done)
	}
	if len(evs) != 1 || evs[0].Kind != EventError {
		t.Fatalf("应产出 ERROR 事件: %+v", evs)
	}
	if evs[0].ErrKind != ErrServer {
		t.Errorf("500 应归 ErrServer，实际 %v", evs[0].ErrKind)
	}
	if evs[0].ErrCode != 500 {
		t.Errorf("ErrCode=%d want 500", evs[0].ErrCode)
	}
}

// TestDecodeEnvelopeNodeFailureIsServer 上游节点故障包成 400 → 归 ErrServer（可重试不罚号）。
func TestDecodeEnvelopeNodeFailureIsServer(t *testing.T) {
	evs, _, err := decodeEnvelope(`{"statusCodeValue":400,"body":"[FAIL]node:x msg:Execution failed"}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].ErrKind != ErrServer {
		t.Errorf("节点故障应归 ErrServer（瞬时故障），实际 %+v", evs)
	}
}

// TestDecodeEnvelopeNonObjectIsError 非 JSON 信封 → 明确报错（不静默吞）。
func TestDecodeEnvelopeNonObjectIsError(t *testing.T) {
	if _, _, err := decodeEnvelope(`not json`); err == nil {
		t.Error("非 JSON 信封应报错")
	}
}

// TestDecodeEnvelopeStatusCoercion statusCodeValue 是字符串/布尔时的处理。
func TestDecodeEnvelopeStatusCoercion(t *testing.T) {
	// 数字字符串 → 按数字处理。
	evs, _, err := decodeEnvelope(`{"statusCodeValue":"500","body":"x"}`)
	if err != nil || len(evs) != 1 || evs[0].Kind != EventError {
		t.Errorf("字符串状态码应可解析: evs=%v err=%v", evs, err)
	}
	// 布尔 → 非法，归 502（不 panic、不误判成功）。
	evs2, _, _ := decodeEnvelope(`{"statusCodeValue":true,"body":"x"}`)
	if len(evs2) != 1 || evs2[0].ErrCode != 502 {
		t.Errorf("布尔状态码应归 502: %+v", evs2)
	}
}

// ── 内层 chunk 解析 ───────────────────────────────────────────────────

// TestParseInnerChunkMultiEvents 一帧同时给正文/思考/工具/用量/结束。
func TestParseInnerChunkMultiEvents(t *testing.T) {
	body := `{"choices":[{"delta":{"content":"c","reasoning_content":"r",` +
		`"tool_calls":[{"function":{"name":"f","arguments":"{}"}}]},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`
	evs, err := parseInnerChunk(body)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[EventKind]bool{}
	for _, e := range evs {
		kinds[e.Kind] = true
	}
	for _, want := range []EventKind{EventContent, EventReasoning, EventToolCalls, EventUsage, EventFinish} {
		if !kinds[want] {
			t.Errorf("缺事件类型 %v（events=%+v）", want, evs)
		}
	}
}

// ★ TestParseInnerChunkDropsNoise 空噪声字段必须被剔除（非空的 reasoning_content 保留）。
func TestParseInnerChunkDropsNoise(t *testing.T) {
	body := `{"choices":[{"delta":{"extra_fields":{},"refusal":"","reasoning_content":"",` +
		`"tool_calls":[],"function_call":{"arguments":""},"content":"keep"}}]}`
	evs, err := parseInnerChunk(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Kind != EventContent || evs[0].Content != "keep" {
		t.Fatalf("噪声未被剔除，events=%+v", evs)
	}
}

// TestParseInnerChunkKeepsNonEmptyReasoning reasoning_content 非空时是真实思考，必须保留。
func TestParseInnerChunkKeepsNonEmptyReasoning(t *testing.T) {
	body := `{"choices":[{"delta":{"reasoning_content":"真实的思考"}}]}`
	evs, _ := parseInnerChunk(body)
	if len(evs) != 1 || evs[0].Kind != EventReasoning || evs[0].Content != "真实的思考" {
		t.Fatalf("非空 reasoning 应保留: %+v", evs)
	}
}

// TestToolCallsBlankRules 工具调用的"空"判定：有 name 或 arguments 就保留。
func TestToolCallsBlankRules(t *testing.T) {
	// 首片：有 name 无 arguments → 保留。
	d1 := map[string]any{"tool_calls": []any{map[string]any{"function": map[string]any{"name": "f"}}}}
	if len(toolCalls(d1)) != 1 {
		t.Error("有 name 的首片应保留")
	}
	// 续片：无 name 有 arguments → 保留。
	d2 := map[string]any{"tool_calls": []any{map[string]any{"function": map[string]any{"arguments": "{\"a\":1}"}}}}
	if len(toolCalls(d2)) != 1 {
		t.Error("有 arguments 的续片应保留")
	}
	// 两样都空 → 剔除。
	d3 := map[string]any{"tool_calls": []any{map[string]any{"function": map[string]any{}}}}
	if len(toolCalls(d3)) != 0 {
		t.Error("无 name 无 arguments 的占位应剔除")
	}
	// 旧式单数 function_call 也要认。
	d4 := map[string]any{"function_call": map[string]any{"name": "f", "arguments": "{}"}}
	got := toolCalls(d4)
	if len(got) != 1 || got[0]["type"] != "function" {
		t.Errorf("旧式 function_call 应转成 tool_calls 形态: %v", got)
	}
}

// TestCleanDeltaRemovesNoiseDirectly 直接断言 cleanDelta 的返回值。
//
// ★ 为什么必须单独「直测」（反向注入实测的教训）：parseInnerChunk 自身还有
// `!= ""` 守卫，空 content/reasoning 即使不被 cleanDelta 剔除也不会产出事件 ——
// 也就是说**只靠 parseInnerChunk 根本测不出 cleanDelta 失效**。反向注入实测：
// 去掉 cleanDelta 的剔除循环后，TestParseInnerChunkDropsNoise 仍然全绿（断言没牙）。
// 这里直接检查返回的 map，让该函数的行为可观测。
func TestCleanDeltaRemovesNoiseDirectly(t *testing.T) {
	in := map[string]any{
		"extra_fields":      map[string]any{},
		"refusal":           "",
		"reasoning_content": "",
		"tool_calls":        []any{},
		"content":           "keep",
	}
	out := cleanDelta(in)
	for _, k := range []string{"extra_fields", "refusal", "reasoning_content", "tool_calls"} {
		if _, ok := out[k]; ok {
			t.Errorf("噪声键 %q 未被剔除: %v", k, out)
		}
	}
	if out["content"] != "keep" {
		t.Errorf("非噪声内容不应被删: %v", out)
	}
	// 非空的 reasoning_content 是真实思考内容，必须保留。
	if out2 := cleanDelta(map[string]any{"reasoning_content": "thinking"}); out2["reasoning_content"] != "thinking" {
		t.Error("非空 reasoning_content 应保留（多轮一致性依赖它）")
	}
	// 空 function_call 也应剔除；有 name 的保留。
	if _, ok := cleanDelta(map[string]any{"function_call": map[string]any{}})["function_call"]; ok {
		t.Error("空 function_call 应剔除")
	}
	if _, ok := cleanDelta(map[string]any{"function_call": map[string]any{"name": "f"}})["function_call"]; !ok {
		t.Error("有 name 的 function_call 应保留")
	}
	// 返回副本：不得改动入参。
	src := map[string]any{"refusal": ""}
	_ = cleanDelta(src)
	if _, ok := src["refusal"]; !ok {
		t.Error("cleanDelta 不应改动入参（应返回副本）")
	}
}

// ── 端到端：打一个假 Qoder 上游 ──────────────────────────────────────

// TestStreamChatEnvelopeE2E 端到端：假上游发信封 SSE，客户端应产出正确事件序列。
//
// ★ 这条同时验证：请求体是自定义 Base64（不是 JSON）、COSY 头齐备、
// 信封解包、[DONE] 收尾。
func TestStreamChatEnvelopeE2E(t *testing.T) {
	var gotBody string
	var gotHeaders http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = r.Header.Clone()
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data:{"statusCodeValue":200,"body":"{\"choices\":[{\"delta\":{\"content\":\"你\"}}]}"}`+"\n\n")
		io.WriteString(w, `data:{"statusCodeValue":200,"body":"{\"choices\":[{\"delta\":{\"content\":\"好\"}}]}"}`+"\n\n")
		io.WriteString(w, `data:{"statusCodeValue":200,"body":"[DONE]"}`+"\n\n")
	}))
	defer srv.Close()

	sess, err := NewCosySession(Credential{UID: "u1", AccessToken: "tok", Realm: "cn"}.Identity())
	if err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	err = streamHost(context.Background(), srv.Client(), sess, srv.URL,
		QoderEncode([]byte(`{"model":"m"}`)), "m", func(e Event) error {
			if e.Kind == EventContent {
				buf.WriteString(e.Content)
			}
			return nil
		})
	if err != nil {
		t.Fatalf("streamHost: %v", err)
	}
	if buf.String() != "你好" {
		t.Errorf("内容=%q want 你好", buf.String())
	}
	// 请求体必须是自定义 Base64 变体（不含标准 base64 的 +/=，且含 $ 或纯自定义字符）。
	if strings.ContainsAny(gotBody, `{["`) {
		t.Errorf("请求体不应是 JSON 明文: %q", clipText(gotBody, 80))
	}
	if _, err := QoderDecode(gotBody); err != nil {
		t.Errorf("请求体应是合法 Qoder 编码: %v", err)
	}
	// COSY 头齐备。
	for _, h := range []string{"Authorization", "Cosy-Key", "Cosy-User", "Cosy-Machineid", "Cosy-Date"} {
		if gotHeaders.Get(h) == "" {
			t.Errorf("缺 COSY 头 %s", h)
		}
	}
	if !strings.HasPrefix(gotHeaders.Get("Authorization"), "Bearer COSY.") {
		t.Errorf("Authorization 形态错: %q", clipText(gotHeaders.Get("Authorization"), 60))
	}
}

// TestStreamChatHTTPError 假上游返回 401 → 分类为 ErrSessionDead。
func TestStreamChatHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"message":"unauthorized"}`)
	}))
	defer srv.Close()
	sess, _ := NewCosySession(Credential{UID: "u1", AccessToken: "tok"}.Identity())
	err := streamHost(context.Background(), srv.Client(), sess, srv.URL, "x", "m", func(Event) error { return nil })
	if err == nil {
		t.Fatal("401 应报错")
	}
	e, ok := err.(*Error)
	if !ok || e.Kind != ErrSessionDead {
		t.Errorf("应归 ErrSessionDead，实际 %v", err)
	}
}

// TestStreamChatInStreamErrorReported 流内错误必须以 ERROR 事件产生（不静默当成功）。
func TestStreamChatInStreamErrorReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data:{"statusCodeValue":429,"body":"rate limited"}`+"\n\n")
	}))
	defer srv.Close()
	sess, _ := NewCosySession(Credential{UID: "u1", AccessToken: "tok"}.Identity())
	var errEv *Event
	err := streamHost(context.Background(), srv.Client(), sess, srv.URL, "x", "m", func(e Event) error {
		if e.Kind == EventError {
			ee := e
			errEv = &ee
		}
		return nil
	})
	if err != nil {
		t.Fatalf("流内错误不应作为 Go error 上抛（应产出事件）: %v", err)
	}
	if errEv == nil {
		t.Fatal("流内 429 必须产出 ERROR 事件（否则谎报成功）")
	}
	if errEv.ErrKind != ErrSoftRate {
		t.Errorf("429 应归 ErrSoftRate，实际 %v", errEv.ErrKind)
	}
}

// ── 模型列表 ──────────────────────────────────────────────────────────

// TestFetchModelsParsesChatList 解析 chat 列表；元数据缺失留零值（不编造）。
func TestFetchModelsParsesChatList(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		io.WriteString(w, `{"chat":[{"key":"qmodel_a","display_name":"A","price_factor":0.5,`+
			`"max_input_tokens":128000,"is_vl":true,"supportsToolCall":true,"is_reasoning":false},`+
			`{"key":"qmodel_b"}]}`)
	}))
	defer srv.Close()

	// 用自定义区域指向假上游。
	old := realmConfigs["cn"]
	realmConfigs["cn"] = RealmConfig{OpenAPI: srv.URL, Gateway: srv.URL, Website: "https://w",
		ClientID: "c", UserAgent: "ua"}
	defer func() { realmConfigs["cn"] = old }()

	models, err := FetchModels(context.Background(), srv.Client(), Credential{UID: "u", AccessToken: "t", Realm: "cn"})
	if err != nil {
		t.Fatalf("FetchModels: %v", err)
	}
	if len(models) != 2 {
		t.Fatalf("models=%d want 2", len(models))
	}
	a := models[0]
	if a.ID != "qmodel_a" || a.Name != "A" || a.CreditRate != 0.5 || !a.HasCreditRate {
		t.Errorf("model a 解析错: %+v", a)
	}
	if a.MaxInputTokens != 128000 || !a.SupportsImages || !a.SupportsToolCall || a.SupportsReasoning {
		t.Errorf("model a 能力位错: %+v", a)
	}
	// 第二个模型缺元数据：留零值，不编造。
	b := models[1]
	if b.ID != "qmodel_b" || b.HasCreditRate || b.SupportsImages {
		t.Errorf("缺失元数据应留零值: %+v", b)
	}
	// ★ 签名 body 必须是 QoderEncode("")（服务端校验签名与请求体一致）。
	if gotBody != QoderEncode(nil) {
		t.Errorf("models 签名 body=%q want %q", gotBody, QoderEncode(nil))
	}
}

// TestFetchModelsEmptyIsError 无可用模型 → 报错（不返回空列表假装成功）。
func TestFetchModelsEmptyIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"chat":[]}`)
	}))
	defer srv.Close()
	old := realmConfigs["cn"]
	realmConfigs["cn"] = RealmConfig{OpenAPI: srv.URL, Gateway: srv.URL, Website: "https://w", ClientID: "c"}
	defer func() { realmConfigs["cn"] = old }()
	if _, err := FetchModels(context.Background(), srv.Client(), Credential{UID: "u", AccessToken: "t", Realm: "cn"}); err == nil {
		t.Error("空模型列表应报错")
	}
}

// TestGatewayHostsIncludesFallbacks intl 含 api2/api3 故障切换。
func TestGatewayHostsIncludesFallbacks(t *testing.T) {
	cn := GatewayHosts("cn")
	if len(cn) != 1 {
		t.Errorf("cn 应只有 1 台主选: %v", cn)
	}
	intl := GatewayHosts("intl")
	if len(intl) != 3 {
		t.Errorf("intl 应有 3 台（主选 + api2/api3）: %v", intl)
	}
}

// TestBuildChatBodyJSONRoundTrip 构造出的 body 可被 JSON 序列化（无不可序列化类型）。
func TestBuildChatBodyJSONRoundTrip(t *testing.T) {
	in := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "x"}},
		"tools": []any{map[string]any{"type": "function"}}}
	if _, err := json.Marshal(BuildChatBody(in, "m")); err != nil {
		t.Fatalf("body 不可序列化: %v", err)
	}
}
