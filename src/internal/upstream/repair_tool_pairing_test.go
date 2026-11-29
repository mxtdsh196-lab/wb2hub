package upstream

// repair_tool_pairing_test.go 锁定 3.11 新增的跨域入口 RepairToolPairing。
//
// ── 为什么需要这个导出入口 ──────────────────────────────────────────
//
// tool_pairing.go 里的 repackToolResultBlocks / cleanupOrphanToolCalls 原本是
// 包内私有，只有 upstream.PrepareBody（cn/global 路径）能用。qoder 与 trae
// 两个域的出站请求**完全没有这层保护**。
//
// 实测证据（2026-10-24，qoder:dfmodel）：
//
//	{"role":"user","content":"hi"},
//	{"role":"tool","tool_call_id":"call_orphan","content":"orphan result"}
//
// → 上游 400：
//   Messages with role 'tool' must be a response to a preceding message with
//   'tool_calls'
//   包成 provider_error 回给客户端。
//
// 同一条消息走 cn 域却能正常通过 —— 换个域就通/不通，说明是网关侧缺失。
//
// 实际撞上的路径：工具执行失败（参数非法/超时/工具不存在）时，客户端把
// assistant 的 tool_calls 写进会话历史却写不回结果消息；这条坏历史被每次
// 请求原样重放 → 上游对之后每条消息都返 400 → 整条会话报废。

import (
	"os"
	"strings"
	"testing"
)

// TestRepairToolPairingDropsOrphanToolMessage 孤儿 tool 消息必须被剔除。
//
// 这是用户实际撞到的那个 400 的最小复现输入。
func TestRepairToolPairingDropsOrphanToolMessage(t *testing.T) {
	msgs := []any{
		map[string]any{"role": "user", "content": "hi"},
		map[string]any{"role": "tool", "tool_call_id": "call_orphan", "content": "orphan result"},
	}
	out := RepairToolPairing(msgs)

	if len(out) != 1 {
		t.Fatalf("孤儿 tool 消息应被剔除，剩 1 条，实际 %d 条: %v", len(out), out)
	}
	if m, ok := out[0].(map[string]any); !ok || m["role"] != "user" {
		t.Errorf("应只剩 user 消息，实际 %v", out[0])
	}
}

// TestRepairToolPairingDropsOrphanToolCall 无结果的 tool_calls 必须被剔除。
func TestRepairToolPairingDropsOrphanToolCall(t *testing.T) {
	msgs := []any{
		map[string]any{"role": "user", "content": "hi"},
		map[string]any{
			"role": "assistant",
			"tool_calls": []any{
				map[string]any{"id": "call_no_result", "type": "function",
					"function": map[string]any{"name": "f", "arguments": "{}"}},
			},
		},
		map[string]any{"role": "user", "content": "next"},
	}
	out := RepairToolPairing(msgs)

	for _, m := range out {
		if mm, ok := m.(map[string]any); ok && mm["role"] == "assistant" {
			if _, has := mm["tool_calls"]; has {
				t.Error("无结果的 tool_calls 应被剔除，否则上游 400")
			}
		}
	}
}

// TestRepairToolPairingKeepsValidPair 合法配对必须原样保留。
//
// 反向保护：清理不能把正常的多轮工具调用吞掉。
func TestRepairToolPairingKeepsValidPair(t *testing.T) {
	msgs := []any{
		map[string]any{"role": "user", "content": "weather?"},
		map[string]any{
			"role": "assistant",
			"tool_calls": []any{
				map[string]any{"id": "call_ok", "type": "function",
					"function": map[string]any{"name": "get_weather", "arguments": `{"city":"Tokyo"}`}},
			},
		},
		map[string]any{"role": "tool", "tool_call_id": "call_ok", "content": "sunny"},
		map[string]any{"role": "assistant", "content": "It is sunny."},
	}
	out := RepairToolPairing(msgs)

	if len(out) != 4 {
		t.Fatalf("合法配对不该被删，应保留 4 条，实际 %d 条", len(out))
	}
	var found bool
	for _, m := range out {
		if mm, ok := m.(map[string]any); ok && mm["role"] == "assistant" {
			if _, has := mm["tool_calls"]; has {
				found = true
			}
		}
	}
	if !found {
		t.Error("合法配对的 tool_calls 被误删了")
	}
}

// TestRepairToolPairingRepacksInterleaved 插在结果中间的非 tool 消息要被挪后。
func TestRepairToolPairingRepacksInterleaved(t *testing.T) {
	msgs := []any{
		map[string]any{"role": "user", "content": "go"},
		map[string]any{
			"role": "assistant",
			"tool_calls": []any{
				map[string]any{"id": "c00", "type": "function", "function": map[string]any{"name": "a"}},
				map[string]any{"id": "c01", "type": "function", "function": map[string]any{"name": "b"}},
			},
		},
		map[string]any{"role": "tool", "tool_call_id": "c00", "content": "r0"},
		map[string]any{"role": "developer", "content": "<image_resize_notice>"},
		map[string]any{"role": "tool", "tool_call_id": "c01", "content": "r1"},
	}
	out := RepairToolPairing(msgs)

	idxTool1, idxDev := -1, -1
	for i, m := range out {
		mm, ok := m.(map[string]any)
		if !ok {
			continue
		}
		if mm["role"] == "tool" && mm["tool_call_id"] == "c01" {
			idxTool1 = i
		}
		if mm["role"] == "developer" {
			idxDev = i
		}
	}
	if idxTool1 < 0 || idxDev < 0 {
		t.Fatalf("前置失败：找不到 tool(c01)=%d developer=%d", idxTool1, idxDev)
	}
	if idxDev < idxTool1 {
		t.Errorf("developer 消息应被挪到 tool 结果之后（repack），实际 dev@%d tool@%d", idxDev, idxTool1)
	}
	if len(out) != 5 {
		t.Errorf("repack 只调顺序不改条数，应仍 5 条，实际 %d", len(out))
	}
}

// TestRepairToolPairingEmptyAndNil 空输入安全（不 panic、原样返回）。
func TestRepairToolPairingEmptyAndNil(t *testing.T) {
	if got := RepairToolPairing(nil); len(got) != 0 {
		t.Errorf("nil 应返回空，实际 %v", got)
	}
	if got := RepairToolPairing([]any{}); len(got) != 0 {
		t.Errorf("空 slice 应返回空，实际 %v", got)
	}
}

// TestRepairToolPairingNoToolTrafficUnchanged 无工具流量时零改动。
func TestRepairToolPairingNoToolTrafficUnchanged(t *testing.T) {
	msgs := []any{
		map[string]any{"role": "user", "content": "hi"},
		map[string]any{"role": "assistant", "content": "hello"},
	}
	out := RepairToolPairing(msgs)
	if len(out) != 2 {
		t.Errorf("无工具流量不该改动，实际 %d 条", len(out))
	}
}

// TestQoderCallsRepairToolPairing 接线断言：qoder 必须调它。
//
// 为什么用静态检查：完整跑 qoder.BuildChatBody 需要构造上游响应，而这里要防
// 的回归非常具体 —— 「有人把这行删了」。
func TestQoderCallsRepairToolPairing(t *testing.T) {
	raw, err := os.ReadFile("../qoder/client.go")
	if err != nil {
		t.Fatalf("读取 qoder/client.go 失败: %v", err)
	}
	if !strings.Contains(string(raw), "RepairToolPairing") {
		t.Error("qoder/client.go 未调用 upstream.RepairToolPairing —— " +
			"孤儿 tool 消息会让上游 400 且坏历史被每次请求重放，整条会话报废")
	}
}

// TestTraeDoesNotCallRepairToolPairing trae **不该**调它（反向保护）。
//
// ★ 这条是"我加错了然后改回来"的记录，值得留着：
//
// 我一开始顺手把清理也接进了 trae.PrepareBody，全量测试立刻变红 ——
// TestPrepareBodyToolCallsFunctionToFunctionCall 的测试数据是「assistant 带
// tool_calls、无对应 tool 结果」，被 cleanup 当孤儿删掉后断言 panic。
//
// 那条测试的失败不是测试写错了，而是暴露了加清理是错的。实测三个域对同一条
// 孤儿 tool 消息的反应：
//
//	trae   → 上游正常返回（"Hi! I'm ready to help…"）
//	cn     → 被 upstream.PrepareBody 剔除后正常
//	qoder  → 上游 400 "Messages with role 'tool' must be a response to a
//	          preceding message with 'tool_calls'"
//
// 只有 qoder 严格校验。trae 容忍不完整配对，强行清理反而会删掉客户端合法持有
// 的上下文（tool 结果还没回来的中间态、或刻意保留待补结果的 tool_call）。
//
// 所以这条断言的方向是"不许加"：将来若有人又"顺手统一"，这里会拦下来，
// 逼他先去实测上游行为。
func TestTraeDoesNotCallRepairToolPairing(t *testing.T) {
	raw, err := os.ReadFile("../trae/chat.go")
	if err != nil {
		t.Fatalf("读取 trae/chat.go 失败: %v", err)
	}
	// 只检查**调用**，不检查注释（注释里会提到这个名字，那是解释为什么不用）。
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//") {
			continue // 跳过注释
		}
		if strings.Contains(trimmed, "RepairToolPairing(") {
			t.Errorf("trae/chat.go 不该调用 RepairToolPairing —— "+
				"实测 trae 上游容忍不完整配对，清理会误删客户端合法上下文："+
				"\n\t%s", trimmed)
		}
	}
}
