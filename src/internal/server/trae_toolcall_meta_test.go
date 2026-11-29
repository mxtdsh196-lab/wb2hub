package server

// trae_toolcall_meta_test.go 锁定 3.09 修的两个出站格式缺陷。
//
// ── 实测证据（2026-10-24，trae:seed-code-pro-0430 + get_weather）─────
//
// 上游把一次工具调用拆成多帧，元数据只在首帧给：
//
//	帧1: {"function_call":{"arguments":"","name":"get_weather","namespace":null},
//	      "id":"call_gjeqod2johqpprstchr245e9","index":0,"type":"function"}
//	帧2: {"function_call":{"arguments":"{\"city\": \"Tokyo\"}","name":""},
//	      "id":"","index":0,"type":""}
//
// 修复前网关的两种表现：
//   - 流式：原样透传每帧 → 客户端第 2 帧收到空 name/空 id，丢掉累积状态
//   - 非流式：`toolCalls = ev.ToolCalls`（取最后一帧）→ 只剩 arguments，
//     name/id/type 全为空串
//
// 修复前实测返回（非流式）：
//
//	"tool_calls":[{"function_call":{"arguments":"{\"city\": \"Beijing\"}",
//	                "name":"","namespace":null,"partial_arguments":null},
//	                "id":"","index":0,"type":""}]
//
// 三个问题：字段名是 function_call（应为 function）、name 空、id 空、type 空。
//
// 修复后必须满足：
//   1. 字段名是 function（OpenAI 标准）
//   2. name 从首帧继承（不是空）
//   3. id 从首帧继承（不是空）
//   4. type 为 "function"
//   5. arguments 用最新帧的值

import (
	"encoding/json"
	"testing"
)

// frame1 首帧：元数据齐全，arguments 空。
const frame1 = `[{"function_call":{"arguments":"","name":"get_weather","namespace":null,"partial_arguments":null},"id":"call_gjeqod2johqpprstchr245e9","index":0,"type":"function"}]`

// frame2 后续帧：只有 arguments，元数据全空。
const frame2 = `[{"function_call":{"arguments":"{\"city\": \"Tokyo\"}","name":"","namespace":null,"partial_arguments":null},"id":"","index":0,"type":""}]`

// decodeTC 把 mergeTraeToolCallMeta 的输出解成可断言的 map。
func decodeTC(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var arr []map[string]any
	if err := json.Unmarshal(raw, &arr); err != nil {
		t.Fatalf("解析失败: %v (raw=%s)", err, raw)
	}
	if len(arr) != 1 {
		t.Fatalf("应只有 1 个 tool_call，实际 %d", len(arr))
	}
	return arr[0]
}

// TestMergeTraeToolCallFrame1 首帧：字段名要从 function_call 改成 function，
// 且元数据要被记住。
func TestMergeTraeToolCallFrame1(t *testing.T) {
	out, name, id, typ := mergeTraeToolCallMeta(json.RawMessage(frame1), "", "", "")
	tc := decodeTC(t, out)

	// ① 字段名规范化
	if _, has := tc["function_call"]; has {
		t.Error("不该再有 function_call 字段（OpenAI 标准是 function）")
	}
	fn, ok := tc["function"].(map[string]any)
	if !ok {
		t.Fatalf("应存在 function 字段，实际 keys=%v", keysOf(tc))
	}
	// ② name 保留
	if got, _ := fn["name"].(string); got != "get_weather" {
		t.Errorf("function.name 应为 get_weather，实际 %q", got)
	}
	// ③ type
	if got, _ := tc["type"].(string); got != "function" {
		t.Errorf("type 应为 function，实际 %q", got)
	}
	// ④ 记忆应被更新
	if name != "get_weather" || id != "call_gjeqod2johqpprstchr245e9" || typ != "function" {
		t.Errorf("记忆未更新：name=%q id=%q type=%q", name, id, typ)
	}
}

// TestMergeTraeToolCallFrame2InheritsMeta 第二帧：元数据全空，必须从记忆回填。
//
// 这是本次修复的核心 —— 原实现直接丢掉首帧信息。
func TestMergeTraeToolCallFrame2InheritsMeta(t *testing.T) {
	// 先过首帧建立记忆，再过第二帧。
	_, name, id, typ := mergeTraeToolCallMeta(json.RawMessage(frame1), "", "", "")
	out, name2, id2, typ2 := mergeTraeToolCallMeta(json.RawMessage(frame2), name, id, typ)
	tc := decodeTC(t, out)

	fn, ok := tc["function"].(map[string]any)
	if !ok {
		t.Fatalf("应存在 function 字段，实际 keys=%v", keysOf(tc))
	}
	// name 必须回填
	if got, _ := fn["name"].(string); got != "get_weather" {
		t.Errorf("第二帧 name 应从首帧继承 get_weather，实际 %q —— "+
			"空 name 会让客户端拿不到函数名", got)
	}
	// id 必须回填
	if got, _ := tc["id"].(string); got != "call_gjeqod2johqpprstchr245e9" {
		t.Errorf("第二帧 id 应从首帧继承，实际 %q", got)
	}
	// type 必须回填
	if got, _ := tc["type"].(string); got != "function" {
		t.Errorf("第二帧 type 应为 function，实际 %q", got)
	}
	// arguments 必须用本帧（最新）的值
	if got, _ := fn["arguments"].(string); got != `{"city": "Tokyo"}` {
		t.Errorf("arguments 应取本帧值，实际 %q", got)
	}
	// 记忆不应被空值覆盖
	if name2 != "get_weather" || id2 == "" || typ2 != "function" {
		t.Errorf("记忆被空值覆盖：name=%q id=%q type=%q", name2, id2, typ2)
	}
}

// TestMergeTraeToolCallTypeFallback 上游从未给 type 时补 "function"。
//
// 这不是编造：本网关只转发 function 类型工具
// （trae.PrepareBody 的 normalizeTools 会剔除缺 function 的项）。
func TestMergeTraeToolCallTypeFallback(t *testing.T) {
	raw := `[{"function":{"arguments":"{}","name":"do_it"},"id":"call_x","index":0}]`
	out, _, _, _ := mergeTraeToolCallMeta(json.RawMessage(raw), "", "", "")
	tc := decodeTC(t, out)

	if got, _ := tc["type"].(string); got != "function" {
		t.Errorf("缺 type 时应补 function，实际 %q", got)
	}
}

// TestMergeTraeToolCallNoFabricatedName 上游从没给过 name 时**不编造**。
//
// 反向保护：修复不能变成"猜一个名字"。宁可留空让客户端报错，
// 也不能给一个错的函数名（那会调错工具）。
func TestMergeTraeToolCallNoFabricatedName(t *testing.T) {
	raw := `[{"function_call":{"arguments":"{\"a\":1}","name":""},"id":"","index":0,"type":""}]`
	out, name, _, _ := mergeTraeToolCallMeta(json.RawMessage(raw), "", "", "")
	tc := decodeTC(t, out)

	fn, _ := tc["function"].(map[string]any)
	if got, _ := fn["name"].(string); got != "" {
		t.Errorf("从未给过 name 时不该编造，实际 %q", got)
	}
	if name != "" {
		t.Errorf("记忆不该被编造为 %q", name)
	}
}

// TestMergeTraeToolCallIdempotent 已规范化的输入再跑一遍应保持稳定。
//
// 防止"多次合并把字段改坏"（流式每帧都调一次，非流式也调）。
func TestMergeTraeToolCallIdempotent(t *testing.T) {
	out1, n, i, ty := mergeTraeToolCallMeta(json.RawMessage(frame1), "", "", "")
	out2, _, _, _ := mergeTraeToolCallMeta(out1, n, i, ty)

	tc1 := decodeTC(t, out1)
	tc2 := decodeTC(t, out2)
	if keysOf(tc1)[0] == "" || len(keysOf(tc1)) != len(keysOf(tc2)) {
		t.Errorf("二次合并不该改变结构：%v → %v", keysOf(tc1), keysOf(tc2))
	}
	fn, _ := tc2["function"].(map[string]any)
	if got, _ := fn["name"].(string); got != "get_weather" {
		t.Errorf("二次合并后 name 应仍是 get_weather，实际 %q", got)
	}
}

// TestMergeTraeToolCallBadJSONPassthrough 坏 JSON 原样返回（不二次错误化）。
func TestMergeTraeToolCallBadJSONPassthrough(t *testing.T) {
	bad := json.RawMessage(`not-json`)
	out, _, _, _ := mergeTraeToolCallMeta(bad, "n", "i", "t")
	if string(out) != "not-json" {
		t.Errorf("坏 JSON 应原样返回，实际 %s", out)
	}
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
