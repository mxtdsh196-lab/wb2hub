package server

// monkeycode_tools_test.go prompt 级工具适配层的回归锚。
//
// 向量全部取自 2026-11-28 对 monkeycode-basic/qwen3.8-flash 的**实测原文**，
// 不是编的：模型确实会在正确的时候输出工具调用、在不需要时输出空数组。
// 这里锁两件事：
//   ① 解析器必须能吃下模型"真实会写出来"的各种包装（代码围栏、前置解释）；
//   ② 写出的 SSE 帧必须是 OpenAI 客户端能直接解析的形状
//      （arguments 是 JSON 字符串、finish_reason=tool_calls、结尾有 [DONE]）。

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestParseMCToolCallsRealOutputs 用实测原文验证解析。
func TestParseMCToolCallsRealOutputs(t *testing.T) {
	cases := []struct {
		name     string
		text     string
		wantN    int
		wantName string
		wantArgs string
	}{
		{
			name:     "该用工具（实测原文）",
			text:     `{"tool_calls":[{"name":"get_weather","arguments":{"city":"北京"}}]}`,
			wantN:    1,
			wantName: "get_weather",
			wantArgs: `{"city":"北京"}`,
		},
		{
			name:  "不该用工具（实测原文）",
			text:  `{"tool_calls":[]}`,
			wantN: 0,
		},
		{
			name:     "包了代码围栏",
			text:     "```json\n{\"tool_calls\":[{\"name\":\"f\",\"arguments\":{\"a\":1}}]}\n```",
			wantN:    1,
			wantName: "f",
			wantArgs: `{"a":1}`,
		},
		{
			name:     "JSON 前有一句解释",
			text:     "好的，我来调用：{\"tool_calls\":[{\"name\":\"f\",\"arguments\":{}}]}",
			wantN:    1,
			wantName: "f",
			wantArgs: `{}`,
		},
		{
			name:     "OpenAI 原生形态（arguments 已是字符串）",
			text:     `{"tool_calls":[{"id":"call_abc","type":"function","function":{"name":"f","arguments":"{\"a\":2}"}}]}`,
			wantN:    1,
			wantName: "f",
			wantArgs: `{"a":2}`,
		},
		{
			name:  "纯自然语言（不是 JSON）",
			text:  "北京今天晴，气温 25 度。",
			wantN: 0,
		},
	}
	for _, c := range cases {
		calls, ok := parseMCToolCalls(c.text)
		if c.wantN == 0 {
			if len(calls) != 0 {
				t.Errorf("%s：不该解析出调用，得到 %v", c.name, calls)
			}
			continue
		}
		if !ok {
			t.Fatalf("%s：解析失败（模型输出被当成纯文本，工具调用会丢）", c.name)
		}
		if len(calls) != c.wantN {
			t.Fatalf("%s：调用数 %d，want %d", c.name, len(calls), c.wantN)
		}
		fn, _ := calls[0]["function"].(map[string]any)
		if fn["name"] != c.wantName {
			t.Errorf("%s：name=%v，want %s", c.name, fn["name"], c.wantName)
		}
		// ★ 关键：arguments 必须是**字符串**（OpenAI 规范），不是对象。
		args, isStr := fn["arguments"].(string)
		if !isStr {
			t.Fatalf("%s：arguments 不是字符串（客户端会解析失败）：%T", c.name, fn["arguments"])
		}
		if args != c.wantArgs {
			t.Errorf("%s：arguments=%q，want %q", c.name, args, c.wantArgs)
		}
	}
}

// TestParseMCToolCallsRejectsGarbage 名字取不出来时必须判失败（不能编一个假调用）。
func TestParseMCToolCallsRejectsGarbage(t *testing.T) {
	if _, ok := parseMCToolCalls(`{"tool_calls":[{"arguments":{"a":1}}]}`); ok {
		t.Fatal("没有 name 的调用应判失败：编造调用会让客户端去执行不存在的工具")
	}
}

// TestParseOpenAITools 只认 function 形态，且抽出 parameters 供 prompt 使用。
func TestParseOpenAITools(t *testing.T) {
	body := []byte(`{
		"model":"monkeycode-basic/qwen3.8-flash",
		"messages":[{"role":"user","content":"hi"}],
		"tools":[
			{"type":"function","function":{"name":"get_weather","description":"查天气",
			 "parameters":{"type":"object","properties":{"city":{"type":"string"}}}}},
			{"type":"function","function":{"name":""}}
		]
	}`)
	tools := parseOpenAITools(body)
	if len(tools) != 1 {
		t.Fatalf("tools 数 %d，want 1（空名那条应被丢掉）", len(tools))
	}
	if tools[0].Name != "get_weather" || tools[0].Description != "查天气" {
		t.Errorf("解析结果不符：%+v", tools[0])
	}
	if !strings.Contains(string(tools[0].Parameters), "city") {
		t.Errorf("parameters 没抽出来：%s", string(tools[0].Parameters))
	}
	// 没有 tools 字段 → nil（不能凭空造工具）
	if got := parseOpenAITools([]byte(`{"messages":[]}`)); got != nil {
		t.Errorf("无 tools 应返回 nil，得到 %v", got)
	}
}

// TestMCToolsSystemPromptCarriesEveryTool prompt 里必须列出每个工具与参数 schema，
// 否则模型看不到能力（等于没传工具）。
func TestMCToolsSystemPromptCarriesEveryTool(t *testing.T) {
	sys := mcToolsSystemPrompt([]mcToolSpec{
		{Name: "get_weather", Description: "查天气", Parameters: json.RawMessage(`{"type":"object"}`)},
		{Name: "send_mail"},
	})
	for _, want := range []string{"get_weather", "send_mail", "查天气", `{"type":"object"}`, "tool_calls"} {
		if !strings.Contains(sys, want) {
			t.Errorf("系统提示里缺 %q：\n%s", want, sys)
		}
	}
}

// TestEmitToolCallsFramesAreClientParseable 写出的流式帧必须能被客户端直接解析。
//
// 锚在"客户端能消费"上，不是锚在"我们写了字节"上：每一行 data: 都要能
// json.Unmarshal，delta 里要有 tool_calls，结尾 finish_reason=tool_calls + [DONE]。
func TestEmitToolCallsFramesAreClientParseable(t *testing.T) {
	w := httptest.NewRecorder()
	s := newMinimaxSink(w, "monkeycode-basic/qwen3.8-flash", true)
	calls := []map[string]any{{
		"id":   "call_mc_1",
		"type": "function",
		"function": map[string]any{
			"name":      "get_weather",
			"arguments": `{"city":"北京"}`,
		},
	}}
	if err := s.emitToolCalls(calls); err != nil {
		t.Fatalf("emitToolCalls: %v", err)
	}
	s.finishToolCalls(1234)

	body := w.Body.String()
	if !strings.Contains(w.Header().Get("Content-Type"), "text/event-stream") {
		t.Errorf("Content-Type=%q，want text/event-stream", w.Header().Get("Content-Type"))
	}
	if !strings.HasSuffix(strings.TrimSpace(body), "data: [DONE]") {
		t.Errorf("结尾缺 [DONE]：%q", body[len(body)-40:])
	}
	var sawToolDelta, sawFinish bool
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		payload := strings.TrimPrefix(line, "data: ")
		if payload == "[DONE]" {
			continue
		}
		var frame map[string]any
		if err := json.Unmarshal([]byte(payload), &frame); err != nil {
			t.Fatalf("帧不是合法 JSON：%q (%v)", payload, err)
		}
		choices, _ := frame["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		ch, _ := choices[0].(map[string]any)
		if ch["finish_reason"] == "tool_calls" {
			sawFinish = true
		}
		if d, ok := ch["delta"].(map[string]any); ok {
			if tc, ok := d["tool_calls"].([]any); ok && len(tc) > 0 {
				first, _ := tc[0].(map[string]any)
				fn, _ := first["function"].(map[string]any)
				if fn["name"] != "get_weather" {
					t.Errorf("delta 里工具名不对：%v", fn)
				}
				if _, isStr := fn["arguments"].(string); !isStr {
					t.Errorf("delta 里 arguments 不是字符串：%T", fn["arguments"])
				}
				sawToolDelta = true
			}
		}
	}
	if !sawToolDelta {
		t.Error("没有发出带 tool_calls 的 delta 帧（客户端会看不到工具调用）")
	}
	if !sawFinish {
		t.Error("没有 finish_reason=tool_calls 的收尾帧")
	}
}
