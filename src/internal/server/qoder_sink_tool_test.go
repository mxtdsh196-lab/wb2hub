// qoder_sink_tool_test.go 锚定「qoder 非流式必须输出 tool_calls」（3.02）
//
// ── 这个 bug 的实际表现 ────────────────────────────────────
//
// 修之前实测（qoder:dfmodel，带 tools 请求）：
//
//	{"choices":[{"finish_reason":"tool_calls","message":{
//	    "content":"I'll check the weather for Beijing.",
//	    "reasoning_content":"...I have a get_weather tool. Let me call it..."
//	}}]}
//
// `finish_reason` 是 `tool_calls`，但 `message` 里**没有 tool_calls 字段**。
// 客户端据此判断"模型要调工具"，却拿不到调用参数 → 工具能力等于失效。
//
// 根因：emitAggregate 的 switch 没有 `case qoder.EventToolCalls`，
// 工具调用事件被静默丢弃；而 finish_reason 来自 EventFinish，照常透出。
//
// 这是 2026-10-19 那次「网关吞 tool_calls」事故的同一形态（当时是 trae 域）。
//
// ── 测试为什么锚在 "上游收到的帧序列" 上 ────────────────────
//
// 真实上游把一次工具调用**拆成多个 delta 帧**下发（arguments 分片）。
// 所以关键不只是"有没有 tool_calls"，还有"分片有没有被正确拼成完整 JSON"。
// 本测试直接喂分片帧，断言最终聚合出的 arguments 是完整可解析的 JSON。
package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"workbuddy2api/internal/qoder"
)

// TestQoderAggregateEmitsToolCalls 非流式必须把 tool_calls 输出到 message 里。
//
// 反向注入可验：删掉 emitAggregate 里的 `case qoder.EventToolCalls`，
// 本用例精确变红（message["tool_calls"] 缺失）。
func TestQoderAggregateEmitsToolCalls(t *testing.T) {
	rec := httptest.NewRecorder()
	sink := newQoderSink(rec, "dfmodel", false, nil) // stream=false → 走聚合

	// 上游真实形态：arguments 分三片下发（这是 OpenAI 流式协议的标准形态）
	frames := []qoder.Event{
		{Kind: qoder.EventContent, Content: "I'll check the weather."},
		{Kind: qoder.EventToolCalls, ToolCalls: []map[string]any{{
			"index": float64(0),
			"id":    "call_abc123",
			"type":  "function",
			"function": map[string]any{
				"name":      "get_weather",
				"arguments": "",
			},
		}}},
		{Kind: qoder.EventToolCalls, ToolCalls: []map[string]any{{
			"index":    float64(0),
			"function": map[string]any{"arguments": `{"city":"`},
		}}},
		{Kind: qoder.EventToolCalls, ToolCalls: []map[string]any{{
			"index":    float64(0),
			"function": map[string]any{"arguments": `Beijing"}`},
		}}},
		{Kind: qoder.EventFinish, FinishReason: "tool_calls"},
	}

	for _, ev := range frames {
		if err := sink.emit(ev); err != nil {
			t.Fatalf("emit %v: %v", ev.Kind, err)
		}
	}
	sink.finish()

	// 解析写出的 JSON
	var resp struct {
		Choices []struct {
			Message      map[string]any `json:"message"`
			FinishReason string         `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应不是合法 JSON: %v\n%s", err, rec.Body.String())
	}
	if len(resp.Choices) == 0 {
		t.Fatalf("无 choices: %s", rec.Body.String())
	}
	msg := resp.Choices[0].Message

	raw, ok := msg["tool_calls"]
	if !ok {
		t.Fatalf("message 里缺 tool_calls —— 这正是修复前的 bug：\n"+
			"finish_reason=%q 但客户端拿不到调用参数，工具能力等于失效。\n响应: %s",
			resp.Choices[0].FinishReason, rec.Body.String())
	}

	calls, ok := raw.([]any)
	if !ok || len(calls) != 1 {
		t.Fatalf("tool_calls 应为长度 1 的数组，实际 %T %v", raw, raw)
	}
	call, _ := calls[0].(map[string]any)
	fn, _ := call["function"].(map[string]any)
	if fn == nil {
		t.Fatalf("tool_call 缺 function: %v", call)
	}

	// 关键断言 1：name 正确
	if got := fn["name"]; got != "get_weather" {
		t.Errorf("function.name = %v, want get_weather", got)
	}
	// 关键断言 2：arguments 分片必须被拼成完整可解析的 JSON
	argsStr, _ := fn["arguments"].(string)
	var args map[string]any
	if err := json.Unmarshal([]byte(argsStr), &args); err != nil {
		t.Fatalf("arguments 未能拼成合法 JSON: %q (err=%v)\n"+
			"—— 说明分片拼接逻辑错了（可能被覆盖而非拼接）", argsStr, err)
	}
	if args["city"] != "Beijing" {
		t.Errorf("arguments.city = %v, want Beijing（原始拼接: %q）", args["city"], argsStr)
	}
	// index 不该出现在最终输出（OpenAI 非流式响应不含它）
	if _, has := call["index"]; has {
		t.Errorf("最终 tool_call 不该含 index 字段: %v", call)
	}
}

// TestQoderAggregateNoToolCallsWhenAbsent 没有工具调用时不该凭空造 tool_calls。
//
// 防止把修复写成"无条件塞一个空数组"——那会让客户端以为有工具调用。
func TestQoderAggregateNoToolCallsWhenAbsent(t *testing.T) {
	rec := httptest.NewRecorder()
	sink := newQoderSink(rec, "dfmodel", false, nil)

	for _, ev := range []qoder.Event{
		{Kind: qoder.EventContent, Content: "hello"},
		{Kind: qoder.EventFinish, FinishReason: "stop"},
	} {
		if err := sink.emit(ev); err != nil {
			t.Fatalf("emit: %v", err)
		}
	}
	sink.finish()

	body := rec.Body.String()
	if strings.Contains(body, `"tool_calls"`) {
		t.Fatalf("无工具调用时不该输出 tool_calls 字段: %s", body)
	}
}

// TestQoderAggregateMultipleToolCalls 一次返回多个工具调用（并行调用）也要正确处理。
func TestQoderAggregateMultipleToolCalls(t *testing.T) {
	rec := httptest.NewRecorder()
	sink := newQoderSink(rec, "dfmodel", false, nil)

	frames := []qoder.Event{
		{Kind: qoder.EventToolCalls, ToolCalls: []map[string]any{
			{"index": float64(0), "id": "call_1", "type": "function",
				"function": map[string]any{"name": "get_weather", "arguments": `{"city":"A"}`}},
			{"index": float64(1), "id": "call_2", "type": "function",
				"function": map[string]any{"name": "get_time", "arguments": `{"tz":"UTC"}`}},
		}},
		{Kind: qoder.EventFinish, FinishReason: "tool_calls"},
	}
	for _, ev := range frames {
		if err := sink.emit(ev); err != nil {
			t.Fatalf("emit: %v", err)
		}
	}
	sink.finish()

	var resp struct {
		Choices []struct {
			Message map[string]any `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("JSON: %v", err)
	}
	calls, _ := resp.Choices[0].Message["tool_calls"].([]any)
	if len(calls) != 2 {
		t.Fatalf("应有 2 个 tool_call，实际 %d: %s", len(calls), rec.Body.String())
	}
	// 两个的名字都要对
	names := map[string]bool{}
	for _, c := range calls {
		m, _ := c.(map[string]any)
		fn, _ := m["function"].(map[string]any)
		if n, ok := fn["name"].(string); ok {
			names[n] = true
		}
	}
	if !names["get_weather"] || !names["get_time"] {
		t.Errorf("两个工具名应都在，实际: %v", names)
	}
}