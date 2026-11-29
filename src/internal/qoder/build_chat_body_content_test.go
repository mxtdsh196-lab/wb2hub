package qoder

// build_chat_body_content_test.go 锁定 3.12 的根因修复：
// **带 tool_calls 的 assistant 消息必须补 content:""**。
//
// ── 用户报的现象 ──────────────────────────────────────────────────────
//
// Qbot 里用 qoder:dfmodel 调工具，稳定 400：
//
//	{"code":"provider_error","message":"Error in upstream response",
//	 "details":"{\"error\":{\"message\":\"Messages with role 'tool' must be a
//	 response to a preceding message with 'tool_calls'\"}}"}
//
// ── 错误文案是误导性的 ────────────────────────────────────────────────
//
// 文案说「tool 消息前面没有 tool_calls」，但配对完全正确。实测（逐形态探测）
// 发现真正的差异在 assistant 消息**有没有 content 字段**：
//
//	{role:assistant, content:"", tool_calls:[...]}  → ✅ 通过
//	{role:assistant, tool_calls:[...]}              → ❌ 400
//
// 唯一差别就是 content。qoder 上游解析不到 content 就认为这条 assistant
// 消息结构不完整 → 不登记它的 tool_calls → 后面那条 role:tool 自然"找不到
// 前置调用"。
//
// ── 为什么客户端不该背这个锅 ──────────────────────────────────────────
//
// OpenAI 协议里 assistant 带 tool_calls 时 content 可以省略（很多 SDK 直接
// 不发）。qoder 是私有协议更严格。网关是适配层，该由它补。
//
// ── 为什么之前两轮修错了方向 ──────────────────────────────────────────
//
// 3.11 加了「孤儿 tool 配对清理」，3.12 又把它从集合判据改成序列判据 ——
// 都朝着"配对"方向修。但配对本来是对的，所以怎么修都没用。
// 这两层清理保留（它们解决另一类真实问题：坏历史重放），但不是这个 400 的解。

import (
	"encoding/json"
	"testing"
)

// TestBuildChatBodyAddsContentToToolCallAssistant 缺 content 的 assistant 要补空串。
//
// 这是用户实际撞到的形态，也是修复的最小单元。
func TestBuildChatBodyAddsContentToToolCallAssistant(t *testing.T) {
	payload := map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": "ls"},
			map[string]any{
				"role": "assistant",
				// ★ 故意不给 content —— 这就是客户端真实发来的形态
				"tool_calls": []any{
					map[string]any{
						"id": "c1", "type": "function",
						"function": map[string]any{"name": "run", "arguments": `{"command":"ls"}`},
					},
				},
			},
			map[string]any{"role": "tool", "tool_call_id": "c1", "content": "file1 file2"},
		},
	}

	body := BuildChatBody(payload, "dfmodel")
	msgs, ok := body["messages"].([]any)
	if !ok {
		t.Fatalf("messages 类型不对: %T", body["messages"])
	}
	if len(msgs) != 3 {
		t.Fatalf("消息数应仍为 3（补字段不增删消息），实际 %d", len(msgs))
	}

	asst := msgs[1].(map[string]any)
	content, has := asst["content"]
	if !has {
		t.Fatal("assistant 消息缺 content —— qoder 上游会 400 " +
			"(Messages with role 'tool' must be a response to a preceding message with 'tool_calls')")
	}
	if content != "" {
		t.Errorf("补的 content 应为空串，实际 %v", content)
	}
	// tool_calls 必须原样保留
	if _, ok := asst["tool_calls"].([]any); !ok {
		t.Error("tool_calls 被破坏了")
	}
}

// TestBuildChatBodyKeepsExistingContent 已有 content 时不覆盖。
//
// 反向保护：模型真的说了话（content 非空）不能被清掉。
func TestBuildChatBodyKeepsExistingContent(t *testing.T) {
	payload := map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": "ls"},
			map[string]any{
				"role":    "assistant",
				"content": "我来查一下。",
				"tool_calls": []any{
					map[string]any{"id": "c1", "type": "function",
						"function": map[string]any{"name": "run", "arguments": "{}"}},
				},
			},
			map[string]any{"role": "tool", "tool_call_id": "c1", "content": "ok"},
		},
	}
	body := BuildChatBody(payload, "dfmodel")
	asst := body["messages"].([]any)[1].(map[string]any)
	if asst["content"] != "我来查一下。" {
		t.Errorf("已有 content 被覆盖了: %v", asst["content"])
	}
}

// TestBuildChatBodyDoesNotTouchPlainAssistant 不带 tool_calls 的 assistant 不动。
func TestBuildChatBodyDoesNotTouchPlainAssistant(t *testing.T) {
	payload := map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
			map[string]any{"role": "assistant", "content": "hello"},
		},
	}
	body := BuildChatBody(payload, "dfmodel")
	msgs := body["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("消息数应保持 2，实际 %d", len(msgs))
	}
	asst := msgs[1].(map[string]any)
	if asst["content"] != "hello" {
		t.Errorf("普通 assistant 的 content 被改了: %v", asst["content"])
	}
}

// TestBuildChatBodyContentSurvivesJSON 补的 content 要能序列化出来。
//
// 这是真正的判据：BuildChatBody 的输出最终被 json.Marshal 后发给上游，
// 只有序列化结果里含 "content":"" 才算修好（Go map 里加了键但被 omitempty
// 吞掉的情况必须防）。
func TestBuildChatBodyContentSurvivesJSON(t *testing.T) {
	payload := map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": "ls"},
			map[string]any{
				"role": "assistant",
				"tool_calls": []any{
					map[string]any{"id": "c1", "type": "function",
						"function": map[string]any{"name": "run", "arguments": "{}"}},
				},
			},
			map[string]any{"role": "tool", "tool_call_id": "c1", "content": "ok"},
		},
	}
	body := BuildChatBody(payload, "dfmodel")
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	// 反解回来检查 assistant 那条
	var probe struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(probe.Messages) < 2 {
		t.Fatalf("消息数不对: %d", len(probe.Messages))
	}
	asst := probe.Messages[1]
	if _, has := asst["content"]; !has {
		t.Errorf("序列化后 assistant 缺 content，上游仍会 400。出站 JSON: %s", raw)
	}
}

// TestBuildChatBodyNilMessagesSafe 空/缺失 messages 不 panic。
func TestBuildChatBodyNilMessagesSafe(t *testing.T) {
	body := BuildChatBody(map[string]any{}, "dfmodel")
	msgs, ok := body["messages"].([]any)
	if !ok || len(msgs) != 0 {
		t.Errorf("空 payload 应产出空 messages，实际 %v", body["messages"])
	}
}
