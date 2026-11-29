package upstream

// tool_pairing_seq_test.go 锁定 3.12 的**序列配对**判据。
//
// ── 为什么需要这些测试 ────────────────────────────────────────────────
//
// 3.11 的 cleanupOrphanToolCalls 用「集合判据」：收集全局 callIDs/resultIDs，
// keepCalls = 交集。它只判「id 在两边都出现过」，**完全不看顺序**。
//
// 而上游校验的是**序列语义**：每条 role:tool 必须能向前回溯到最近的
// assistant.tool_calls。集合判据能过、序列判据过不了的输入照样 400。
//
// 实测漏网（2026-10-24，qoder:dfmodel，带 tools）：
//
//	{"role":"user","content":"hi"},
//	{"role":"tool","tool_call_id":"c1","content":"r1"},      ← 结果在前
//	{"role":"assistant","tool_calls":[{"id":"c1",...}]}      ← 调用在后
//
// 集合判据：c1 双侧齐全 → 放行
// 上游：400 "Messages with role 'tool' must be a response to a preceding
//       message with 'tool_calls'"
//
// 这批测试就是锁住「序列」这个维度，防止有人把它简化回集合。

import "testing"

// TestSeqToolResultBeforeCallIsDropped 结果出现在调用之前 → 必须删掉。
//
// 这是用户实际撞到的那个 400 的最小复现（顺序颠倒版）。
func TestSeqToolResultBeforeCallIsDropped(t *testing.T) {
	msgs := []any{
		map[string]any{"role": "user", "content": "hi"},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "r1"},
		map[string]any{"role": "assistant", "content": "", "tool_calls": []any{
			map[string]any{"id": "c1", "type": "function",
				"function": map[string]any{"name": "run", "arguments": "{}"}},
		}},
	}
	out := RepairToolPairing(msgs)

	// 前置的 tool 结果必须被删（它在任何 tool_calls 之前）
	for i, m := range out {
		if mm, ok := m.(map[string]any); ok && mm["role"] == "tool" {
			t.Errorf("位置 %d 的孤儿 tool 结果（在调用之前）应被删除，实际保留: %v", i, mm)
		}
	}
	// 没有结果的 tool_call 也必须删（否则上游要求它后面跟 tool）
	for _, m := range out {
		if mm, ok := m.(map[string]any); ok && mm["role"] == "assistant" {
			if _, has := mm["tool_calls"]; has {
				t.Error("无结果的 tool_calls 应被剔除，否则上游 400")
			}
		}
	}
	if len(out) != 2 {
		t.Errorf("应只剩 user + assistant 两条，实际 %d 条: %v", len(out), out)
	}
}

// TestSeqDuplicateToolResultDropped 同一 call 的第二条结果 → 必须删掉。
//
// 集合判据下重复 id 无害（resultIDs[id]=true 幂等），但上游会认为
// 第二条 tool 消息没有对应的 pending call。
func TestSeqDuplicateToolResultDropped(t *testing.T) {
	msgs := []any{
		map[string]any{"role": "user", "content": "go"},
		map[string]any{"role": "assistant", "tool_calls": []any{
			map[string]any{"id": "c1", "type": "function",
				"function": map[string]any{"name": "run", "arguments": "{}"}},
		}},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "first"},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "duplicate"},
	}
	out := RepairToolPairing(msgs)

	count := 0
	for _, m := range out {
		if mm, ok := m.(map[string]any); ok && mm["role"] == "tool" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("同一 call 只应保留 1 条结果，实际 %d 条", count)
	}
	// tool_calls 必须还在（它确实有结果）
	var hasCalls bool
	for _, m := range out {
		if mm, ok := m.(map[string]any); ok && mm["role"] == "assistant" {
			if _, has := mm["tool_calls"]; has {
				hasCalls = true
			}
		}
	}
	if !hasCalls {
		t.Error("有结果的 tool_calls 被误删了")
	}
}

// TestSeqInterleavedBatchByPosition 并行批：结果必须按各自 id 归位。
//
// 批 [c1,c2]，只回了 c2 —— c1 必须从 tool_calls 里裁掉，c2 的结果保留。
// 集合判据下这也是对的（对称裁剪），但换成序列扫描后要确保没退化。
func TestSeqInterleavedBatchByPosition(t *testing.T) {
	msgs := []any{
		map[string]any{"role": "user", "content": "go"},
		map[string]any{"role": "assistant", "tool_calls": []any{
			map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "a"}},
			map[string]any{"id": "c2", "type": "function", "function": map[string]any{"name": "b"}},
		}},
		map[string]any{"role": "tool", "tool_call_id": "c2", "content": "r2"},
	}
	out := RepairToolPairing(msgs)

	for _, m := range out {
		mm, ok := m.(map[string]any)
		if !ok || mm["role"] != "assistant" {
			continue
		}
		tcs, ok := mm["tool_calls"].([]any)
		if !ok {
			t.Fatal("tool_calls 整批被删了，应该只裁掉 c1")
		}
		if len(tcs) != 1 {
			t.Fatalf("应只保留 c2 一条 call，实际 %d 条", len(tcs))
		}
		if id, _ := tcs[0].(map[string]any)["id"].(string); id != "c2" {
			t.Errorf("应保留 c2，实际 %s", id)
		}
	}
}

// TestSeqToolCallWithoutIDDropped 没有 id 的 tool_call → 必须删。
//
// 上游无法配对，留着就是 400。
func TestSeqToolCallWithoutIDDropped(t *testing.T) {
	msgs := []any{
		map[string]any{"role": "user", "content": "go"},
		map[string]any{"role": "assistant", "tool_calls": []any{
			map[string]any{"type": "function", "function": map[string]any{"name": "no_id"}},
		}},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "r"},
	}
	out := RepairToolPairing(msgs)

	for _, m := range out {
		if mm, ok := m.(map[string]any); ok && mm["role"] == "assistant" {
			if _, has := mm["tool_calls"]; has {
				t.Error("无 id 的 tool_calls 应被剔除")
			}
		}
	}
}

// TestSeqMultiTurnKeepsAllValidPairs 多轮完整配对 → 一条都不能少。
//
// 反向保护：序列扫描不能把正常的多轮工具历史吞掉。
func TestSeqMultiTurnKeepsAllValidPairs(t *testing.T) {
	msgs := []any{
		map[string]any{"role": "user", "content": "查端口"},
		map[string]any{"role": "assistant", "tool_calls": []any{
			map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "run"}},
		}},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "8080 in use"},
		map[string]any{"role": "assistant", "content": "8080 被占"},
		map[string]any{"role": "user", "content": "再查一次"},
		map[string]any{"role": "assistant", "tool_calls": []any{
			map[string]any{"id": "c2", "type": "function", "function": map[string]any{"name": "run"}},
			map[string]any{"id": "c3", "type": "function", "function": map[string]any{"name": "ps"}},
		}},
		map[string]any{"role": "tool", "tool_call_id": "c2", "content": "r2"},
		map[string]any{"role": "tool", "tool_call_id": "c3", "content": "r3"},
	}
	out := RepairToolPairing(msgs)

	if len(out) != len(msgs) {
		t.Fatalf("完整配对不该有任何删减：输入 %d 条，输出 %d 条", len(msgs), len(out))
	}
}

// TestSeqInterleavedNonToolBetweenResults 非 tool 消息插在结果中间 → 挪后，不删。
//
// repack 的职责。序列扫描只看 role=="tool"，不该因此误删。
func TestSeqInterleavedNonToolBetweenResults(t *testing.T) {
	msgs := []any{
		map[string]any{"role": "user", "content": "go"},
		map[string]any{"role": "assistant", "tool_calls": []any{
			map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "a"}},
			map[string]any{"id": "c2", "type": "function", "function": map[string]any{"name": "b"}},
		}},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "r1"},
		map[string]any{"role": "developer", "content": "notice"},
		map[string]any{"role": "tool", "tool_call_id": "c2", "content": "r2"},
	}
	out := RepairToolPairing(msgs)

	if len(out) != len(msgs) {
		t.Fatalf("repack 只调顺序不改条数：输入 %d，输出 %d", len(msgs), len(out))
	}
	// developer 必须在两条 tool 之后
	lastTool, devIdx := -1, -1
	for i, m := range out {
		mm, ok := m.(map[string]any)
		if !ok {
			continue
		}
		if mm["role"] == "tool" {
			lastTool = i
		}
		if mm["role"] == "developer" {
			devIdx = i
		}
	}
	if devIdx >= 0 && devIdx < lastTool {
		t.Errorf("developer 应被挪到所有 tool 结果之后：dev@%d lastTool@%d", devIdx, lastTool)
	}
}

// TestSeqNoToolTrafficZeroChange 无工具流量 → 原 slice 原样返回（零改动契约）。
func TestSeqNoToolTrafficZeroChange(t *testing.T) {
	msgs := []any{
		map[string]any{"role": "user", "content": "hi"},
		map[string]any{"role": "assistant", "content": "hello"},
	}
	out := RepairToolPairing(msgs)
	if len(out) != 2 {
		t.Errorf("无工具流量不该改动，实际 %d 条", len(out))
	}
}
