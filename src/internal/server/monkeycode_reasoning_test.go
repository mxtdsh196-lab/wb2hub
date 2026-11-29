package server

// monkeycode_reasoning_test.go 思考链（reasoning_content）透出的回归锚。
//
// 背景（2026-11-28 实测）：MonkeyCode 上游确实有思考链，事件是
// `agent_thought_chunk`（一次提问实测 6 个 chunk，内容非空）。原实现只取
// `agent_message_chunk`，推理被整个丢掉 —— 客户端看不到"模型在想什么"，
// 能力白丢。这里锁两件事：
//   ① 流式：delta.reasoning_content 必须是文本、且不污染正文；
//   ② 非流式：message.reasoning_content 只在真有思考时才出现（不能凭空多个空字段）。

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestReasoningStreamsAsDelta 流式下思考链要单独成帧。
func TestReasoningStreamsAsDelta(t *testing.T) {
	w := httptest.NewRecorder()
	s := newMinimaxSink(w, "monkeycode-basic/qwen3.8-flash", true)

	if err := s.emitReasoningDelta("Two"); err != nil {
		t.Fatalf("emitReasoningDelta: %v", err)
	}
	if err := s.emitReasoningDelta(" numbers"); err != nil {
		t.Fatalf("emitReasoningDelta: %v", err)
	}
	if err := s.emitDelta("结果是 1591"); err != nil {
		t.Fatalf("emitDelta: %v", err)
	}
	s.finish()

	var sawReasoning, sawContent bool
	for _, line := range strings.Split(w.Body.String(), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") || line == "data: [DONE]" {
			continue
		}
		var frame map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &frame); err != nil {
			t.Fatalf("坏帧：%v", err)
		}
		choices, _ := frame["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		ch, _ := choices[0].(map[string]any)
		d, _ := ch["delta"].(map[string]any)
		if rc, ok := d["reasoning_content"]; ok {
			txt, isStr := rc.(string)
			if !isStr {
				t.Fatalf("reasoning_content 不是字符串：%T", rc)
			}
			if strings.Contains(txt, "1591") {
				t.Errorf("正文混进了 reasoning_content：%q", txt)
			}
			sawReasoning = true
		}
		if c, ok := d["content"]; ok {
			if txt, _ := c.(string); strings.Contains(txt, "Two") {
				t.Errorf("思考内容混进了正文 content：%q", txt)
			}
			sawContent = true
		}
	}
	if !sawReasoning {
		t.Error("没有发出 reasoning_content 帧（思考链被吞掉了）")
	}
	if !sawContent {
		t.Error("正文没有输出")
	}
}

// TestReasoningInNonStreamMessage 非流式下思考链塞进 message.reasoning_content。
func TestReasoningInNonStreamMessage(t *testing.T) {
	w := httptest.NewRecorder()
	s := newMinimaxSink(w, "monkeycode-basic/qwen3.8-flash", false)
	_ = s.emitReasoningDelta("先算 37*40")
	_ = s.emitReasoningDelta("，再补 37*3")
	_ = s.emitDelta("1591")
	s.finish()

	var resp struct {
		Choices []struct {
			Message struct {
				Content          *string `json:"content"`
				ReasoningContent *string `json:"reasoning_content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("非流式响应不是合法 JSON：%v (body=%s)", err, w.Body.String())
	}
	if len(resp.Choices) == 0 {
		t.Fatal("没有 choices")
	}
	m := resp.Choices[0].Message
	if m.Content == nil || *m.Content != "1591" {
		t.Errorf("content = %v，want 1591", m.Content)
	}
	if m.ReasoningContent == nil {
		t.Fatal("非流式响应缺 reasoning_content（思考链没透出）")
	}
	if !strings.Contains(*m.ReasoningContent, "37*40") {
		t.Errorf("reasoning_content 内容不对：%q", *m.ReasoningContent)
	}
}

// TestNoReasoningFieldWhenAbsent 没有思考时不能凭空多出 reasoning_content 键。
//
// 为什么单独测：minimax 等其它域共用这个 sink，凭空多一个空字段会改变
// 它们的响应形状（客户端可能把空字符串当成"有思考但内容为空"来渲染）。
func TestNoReasoningFieldWhenAbsent(t *testing.T) {
	w := httptest.NewRecorder()
	s := newMinimaxSink(w, "MiniMax-M3", false)
	_ = s.emitDelta("你好")
	s.finish()

	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatalf("响应不是 JSON：%v", err)
	}
	choices := raw["choices"].([]any)
	msg := choices[0].(map[string]any)["message"].(map[string]any)
	if _, ok := msg["reasoning_content"]; ok {
		t.Error("无思考时不应出现 reasoning_content 键（会污染其它域的响应形状）")
	}
}