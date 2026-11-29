package trae

import (
	"encoding/json"
	"net/http"
	"testing"
)

// ── PrepareBody：六条改写规则 ─────────────────────────────────────────

// TestPrepareBodyForcesStreamAndFunction 锁住规则 2/4。
//
// 这两条是**无条件**的：客户端显式传 stream:false 也会被改成 true。
// 若哪天"顺手优化"成尊重客户端 stream，上游会因缺 function 或非流式契约拒绝。
func TestPrepareBodyForcesStreamAndFunction(t *testing.T) {
	out := PrepareBody([]byte(`{"model":"glm-5.2","stream":false,"messages":[]}`))
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("输出不是合法 JSON: %v\n%s", err, out)
	}
	if m["stream"] != true {
		t.Errorf("stream=%v，必须被强制为 true", m["stream"])
	}
	if m["function"] != Function {
		t.Errorf("function=%v，必须是 %q", m["function"], Function)
	}
}

// TestPrepareBodyAddsConfigNameAndModel 锁住规则 3。
//
// 上游同时要 config_name 与 model 两个字段（不是重复，是两个不同用途）。
func TestPrepareBodyAddsConfigNameAndModel(t *testing.T) {
	out := PrepareBody([]byte(`{"model":"Doubao-Seed-2.1-Pro","messages":[]}`))
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	if m["config_name"] != "Doubao-Seed-2.1-Pro" || m["model"] != "Doubao-Seed-2.1-Pro" {
		t.Fatalf("config_name=%v model=%v，都应为 Doubao-Seed-2.1-Pro", m["config_name"], m["model"])
	}
}

// TestPrepareBodyDefaultsModelWhenEmpty 模型为空时回落默认。
func TestPrepareBodyDefaultsModelWhenEmpty(t *testing.T) {
	out := PrepareBody([]byte(`{"messages":[]}`))
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	if m["model"] != DefaultModel {
		t.Fatalf("model=%v，空时应回落 %q", m["model"], DefaultModel)
	}
}

// TestPrepareBodyContentStringToArray 锁住规则 1：content 字符串 → 数组。
//
// 上游 content 类型是 `[]ContentPart{type,text}`，直接给字符串会反序列化失败。
func TestPrepareBodyContentStringToArray(t *testing.T) {
	out := PrepareBody([]byte(`{"model":"m","messages":[{"role":"user","content":"你好"}]}`))
	var m struct {
		Messages []struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("解析失败: %v\n%s", err, out)
	}
	if len(m.Messages) != 1 || len(m.Messages[0].Content) != 1 {
		t.Fatalf("content 未转成数组: %s", out)
	}
	if m.Messages[0].Content[0].Type != "text" || m.Messages[0].Content[0].Text != "你好" {
		t.Errorf("转换结果错误: %+v", m.Messages[0].Content[0])
	}
}

// TestPrepareBodyContentArrayPassthrough 已是数组则**原样透传**（多模态消息绝不改写）。
func TestPrepareBodyContentArrayPassthrough(t *testing.T) {
	src := `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"x"}}]}]}`
	out := PrepareBody([]byte(src))
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	msgs := m["messages"].([]any)
	content := msgs[0].(map[string]any)["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("数组 content 应逐字透传，实际 %s", out)
	}
	part := content[0].(map[string]any)
	if part["type"] != "image_url" {
		t.Errorf("多模态 part 被改写了: %v", part)
	}
}

// TestPrepareBodyNilContentSkipped 纯 tool_calls 的 assistant（content=nil）不能被塞东西。
//
// 这正是主网关 2.26 修过的坑：OpenAI 规范里带 tool_calls 的 assistant 消息
// content 本就该是 null，把它当成"异常"改写会制造假信号。
func TestPrepareBodyNilContentSkipped(t *testing.T) {
	src := `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"1","type":"function","function":{"name":"f","arguments":"{}"}}]}]}`
	out := PrepareBody([]byte(src))
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	msg := m["messages"].([]any)[0].(map[string]any)
	if msg["content"] != nil {
		t.Errorf("content 本为 null，不应被改写: %v", msg["content"])
	}
}

// TestPrepareBodyToolCallsFunctionToFunctionCall 锁住 assistant tool_calls 的键名转换。
func TestPrepareBodyToolCallsFunctionToFunctionCall(t *testing.T) {
	src := `{"model":"m","messages":[{"role":"assistant","tool_calls":[{"id":"1","type":"function","function":{"name":"get_weather","arguments":"{\"c\":\"bj\"}"}}]}]}`
	out := PrepareBody([]byte(src))
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	tcs := m["messages"].([]any)[0].(map[string]any)["tool_calls"].([]any)
	tc := tcs[0].(map[string]any)
	if _, stillHasFunction := tc["function"]; stillHasFunction {
		t.Error("`function` 键应被删除（上游要 function_call）")
	}
	fc, ok := tc["function_call"].(map[string]any)
	if !ok {
		t.Fatalf("缺 function_call: %v", tc)
	}
	if fc["name"] != "get_weather" {
		t.Errorf("function_call.name=%v", fc["name"])
	}
}

// TestPrepareBodyDropsToolCallWithoutName 无 name 的 tool_call 必须剔除（上游必填校验）。
func TestPrepareBodyDropsToolCallWithoutName(t *testing.T) {
	src := `{"model":"m","messages":[{"role":"assistant","tool_calls":[{"id":"1","type":"function","function":{"arguments":"{}"}}]}]}`
	out := PrepareBody([]byte(src))
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	msg := m["messages"].([]any)[0].(map[string]any)
	if _, ok := msg["tool_calls"]; ok {
		t.Errorf("无 name 的 tool_call 应被剔除，且全空时删 key: %v", msg["tool_calls"])
	}
}

// TestPrepareBodyToolsParametersToJSONString 锁住规则 5（最容易漏的一条）。
//
// 上游 FunctionDefinition.parameters 是 **string**，OpenAI 是 **object**。
// 不序列化成字符串，上游反序列化直接失败。
func TestPrepareBodyToolsParametersToJSONString(t *testing.T) {
	src := `{"model":"m","messages":[],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object","properties":{"a":{"type":"string"}}}}}]}`
	out := PrepareBody([]byte(src))
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	tools := m["tools"].([]any)
	fn := tools[0].(map[string]any)["function"].(map[string]any)
	params, ok := fn["parameters"].(string)
	if !ok {
		t.Fatalf("parameters 必须是字符串（上游类型），实际 %T", fn["parameters"])
	}
	if params == "" || params[0] != '{' {
		t.Errorf("parameters 应是 JSON 字符串，实际 %q", params)
	}
}

// TestPrepareBodyToolChoiceNoneSuppressesTools tool_choice=none 要连 tools 一起删。
func TestPrepareBodyToolChoiceNoneSuppressesTools(t *testing.T) {
	src := `{"model":"m","messages":[],"tool_choice":"none","tools":[{"type":"function","function":{"name":"f"}}]}`
	out := PrepareBody([]byte(src))
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	if _, ok := m["tool_choice"]; ok {
		t.Error("tool_choice=none 应被删除")
	}
	if _, ok := m["tools"]; ok {
		t.Error("tool_choice=none 应连带删除 tools")
	}
}

// TestPrepareBodyToolChoiceFunctionToName {type:function,name:x} → 字符串 "x"。
func TestPrepareBodyToolChoiceFunctionToName(t *testing.T) {
	src := `{"model":"m","messages":[],"tool_choice":{"type":"function","function":{"name":"my_tool"}}}`
	out := PrepareBody([]byte(src))
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	if m["tool_choice"] != "my_tool" {
		t.Errorf("tool_choice=%v，应为字符串 \"my_tool\"", m["tool_choice"])
	}
}

// TestPrepareBodyBadJSONPassthrough 坏 body 原样返回（不二次错误化）。
func TestPrepareBodyBadJSONPassthrough(t *testing.T) {
	src := []byte(`{not json`)
	out := PrepareBody(src)
	if string(out) != string(src) {
		t.Errorf("坏 JSON 应原样返回，实际 %s", out)
	}
}

// TestPrepareBodyEmptyPassthrough 空 body 原样返回。
func TestPrepareBodyEmptyPassthrough(t *testing.T) {
	if out := PrepareBody(nil); len(out) != 0 {
		t.Errorf("nil 应返回 nil，实际 %q", out)
	}
}

// ── Classify：错误分类 ────────────────────────────────────────────────

// TestClassifyPlanLimitBeforeStatus 1005 判定必须先于状态码。
//
// 上游可能用 200/400 携带 1005。若先看状态码，200 会被判成 ErrNone（当成功处理、
// 不罚号），400 会被判成 ErrClient（罚错号）。两条都错。
func TestClassifyPlanLimitBeforeStatus(t *testing.T) {
	cases := []struct {
		status int
		body   string
	}{
		{200, `{"code":1005,"message":"plan limit"}`},
		{400, `{"code":1005,"message":"plan limit"}`},
		{403, `{"code":1005}`},
	}
	for _, c := range cases {
		if got := Classify(c.status, c.body); got != ErrPlanLimit {
			t.Errorf("status=%d body=%s → %v，应为 plan_limit", c.status, c.body, got)
		}
	}
}

// TestClassifyStatusMapping 常规状态码映射。
func TestClassifyStatusMapping(t *testing.T) {
	cases := []struct {
		status int
		want   ErrKind
	}{
		{200, ErrNone},
		{401, ErrSessionDead},
		{429, ErrSoftRate},
		{404, ErrNotFound},
		{500, ErrServer},
		{503, ErrServer},
		{400, ErrClient},
		{422, ErrClient},
	}
	for _, c := range cases {
		if got := Classify(c.status, ""); got != c.want {
			t.Errorf("status=%d → %v，应为 %v", c.status, got, c.want)
		}
	}
}

// ── ParseEvent：SSE 解析 ──────────────────────────────────────────────

// TestParseEventOutput 解析 output 事件的正文与思考链增量。
func TestParseEventOutput(t *testing.T) {
	ev, err := ParseEvent("output", `{"response":"你好","reasoning_content":"思考中","tool_calls":null}`)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Event != "output" || ev.Response != "你好" || ev.Reasoning != "思考中" {
		t.Fatalf("解析错误: %+v", ev)
	}
}

// TestParseEventUsageAndDone usage 与 done 各自解析到对应字段。
func TestParseEventUsageAndDone(t *testing.T) {
	ev, _ := ParseEvent("token_usage", `{"prompt_tokens":21,"completion_tokens":142}`)
	if ev.Usage == nil || ev.Usage["prompt_tokens"] != float64(21) {
		t.Errorf("usage 未解析: %+v", ev.Usage)
	}
	ev2, _ := ParseEvent("done", `{"finish_reason":"stop"}`)
	if ev2.FinishReason != "stop" {
		t.Errorf("finish_reason=%q", ev2.FinishReason)
	}
}

// TestParseEventError 流内 error 事件带 code/message。
func TestParseEventError(t *testing.T) {
	ev, _ := ParseEvent("error", `{"code":1005,"message":"plan limit"}`)
	if ev.ErrorCode != 1005 || ev.ErrorMsg != "plan limit" {
		t.Fatalf("解析错误: %+v", ev)
	}
	se := &StreamError{Code: ev.ErrorCode, Msg: ev.ErrorMsg}
	if se.Kind() != ErrPlanLimit {
		t.Errorf("1005 应归 plan_limit，实际 %v", se.Kind())
	}
}

// TestParseEventEmptyData 无 data 的控制事件不报错。
func TestParseEventEmptyData(t *testing.T) {
	ev, err := ParseEvent("metadata", "")
	if err != nil {
		t.Fatalf("空 data 不应报错: %v", err)
	}
	if ev.Event != "metadata" {
		t.Errorf("event=%q", ev.Event)
	}
}

// TestParseEventBadJSON 坏 JSON 返回 err（由调用方决定跳过还是中断）。
func TestParseEventBadJSON(t *testing.T) {
	if _, err := ParseEvent("output", "{bad"); err == nil {
		t.Error("坏 JSON 应返回 error")
	}
}

// ── 请求头 ────────────────────────────────────────────────────────────

// TestSOLOHeadersTripleToken 三条 token 头必须并存且同值。
//
// 上游要求 Authorization / X-Cloudide-Token / X-Ide-Token 都带同一 JWT。
// 看着冗余，但少任何一条都可能被拒 —— 这是"照着实测契约来"的典型。
func TestSOLOHeadersTripleToken(t *testing.T) {
	req, _ := http.NewRequest("POST", "https://x/y", nil)
	SOLOHeaders(req, Cred{JWT: "JWT123", UID: "u1", MachineID: "m1", DeviceID: "d1"}, true)

	if got := req.Header.Get("Authorization"); got != "Cloud-IDE-JWT JWT123" {
		t.Errorf("Authorization=%q，前缀必须是 Cloud-IDE-JWT（不是 Bearer）", got)
	}
	if req.Header.Get("X-Cloudide-Token") != "JWT123" {
		t.Error("X-Cloudide-Token 缺失或不等")
	}
	if req.Header.Get("X-Ide-Token") != "JWT123" {
		t.Error("X-Ide-Token 缺失或不等")
	}
	if req.Header.Get("Accept") != "text/event-stream" {
		t.Errorf("stream=true 时 Accept 应为 text/event-stream，实际 %q", req.Header.Get("Accept"))
	}
	if req.Header.Get("X-App-Id") != AppID {
		t.Error("X-App-Id 应为实测常量")
	}
}

// TestSOLOHeadersNonStream 非流式 Accept 为 application/json。
func TestSOLOHeadersNonStream(t *testing.T) {
	req, _ := http.NewRequest("POST", "https://x/y", nil)
	SOLOHeaders(req, Cred{JWT: "j"}, false)
	if got := req.Header.Get("Accept"); got != "application/json" {
		t.Errorf("Accept=%q", got)
	}
}

// TestUgHeadersDiffersFromSOLO 签到头与对话头**不能混用**。
//
// 关键差异：UG 只有一条 Authorization、多一个 X-User-Region: CN、
// 且**不带** X-Cloudide-Token / X-Ide-Token / X-App-Id 那一堆。
func TestUgHeadersDiffersFromSOLO(t *testing.T) {
	req, _ := http.NewRequest("POST", "https://x/y", nil)
	UgHeaders(req, Cred{JWT: "J1", DeviceID: "d1", MachineID: "m1"})

	if req.Header.Get("Authorization") != "Cloud-IDE-JWT J1" {
		t.Error("UG Authorization 错误")
	}
	if req.Header.Get("X-User-Region") != "CN" {
		t.Error("UG 必须带 X-User-Region: CN")
	}
	if req.Header.Get("X-Cloudide-Token") != "" {
		t.Error("UG 不该带 X-Cloudide-Token（那是 SOLO 专有）")
	}
	if req.Header.Get("X-Ide-Token") != "" {
		t.Error("UG 不该带 X-Ide-Token")
	}
}

// TestUgHeadersSendsMachineID 签到头带 X-Machine-Id，且 device_id 走归一化。
//
// ★ 2.37 校正了这条测试的**结论**（原注释里 2.31 的解读是错的）：
//   - X-Machine-Id 并非必需：真实客户端（TraeWeb lib/trae.js 的 bizHeaders）只发
//     x-device-id；实测该头有/无对 claim 结果无影响。这里保留发送（无害）。
//   - 9004 的真实含义是"**没带 device 号**"（缺参数），不是"缺 X-Machine-Id"；
//     9074 的真实含义是"**device 号格式被判风控**"（hex/uuid 形态），
//     不是"参与用户太多"。详见 contract.go 的 NewDeviceID / normalizeDeviceID。
//   - 因此 fixture 必须用**合法形态**的 device_id（16 位十进制），
//     否则会被归一化（那正是我们要的行为，见下一条断言）。
func TestUgHeadersSendsMachineID(t *testing.T) {
	req, _ := http.NewRequest("POST", "https://x/y", nil)
	UgHeaders(req, Cred{JWT: "J1", DeviceID: "1234567890123456", MachineID: "m1"})
	if got := req.Header.Get("X-Device-Id"); got != "1234567890123456" {
		t.Errorf("X-Device-Id=%q want 1234567890123456", got)
	}
	if got := req.Header.Get("X-Machine-Id"); got != "m1" {
		t.Errorf("X-Machine-Id=%q want m1", got)
	}
	// 空值时不设（与 DeviceID 同款：避免把空串当指纹发出去）。
	req2, _ := http.NewRequest("POST", "https://x/y", nil)
	UgHeaders(req2, Cred{JWT: "J1"})
	if req2.Header.Get("X-Machine-Id") != "" {
		t.Error("MachineID 为空时不该设 X-Machine-Id")
	}
}

// TestOAuthHeadersBare OAuth 头不带任何令牌。
func TestOAuthHeadersBare(t *testing.T) {
	req, _ := http.NewRequest("POST", "https://x/y", nil)
	OAuthHeaders(req)
	if req.Header.Get("Authorization") != "" {
		t.Error("OAuth 换 token 阶段不该带 Authorization")
	}
	if req.Header.Get("User-Agent") != ClientUA {
		t.Errorf("UA=%q，应为 %q", req.Header.Get("User-Agent"), ClientUA)
	}
}

// TestEpURL 拼接。
func TestEpURL(t *testing.T) {
	if got := EpURL(AgentHost, EpChat); got != AgentHost+EpChat {
		t.Errorf("EpURL=%q", got)
	}
}
