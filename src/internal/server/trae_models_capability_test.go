package server

import (
	"encoding/json"
	"testing"

	"workbuddy2api/internal/upstream"
)

// 本文件锁定「trae 静态模型的能力字段必须透出到 /v1/models」。
//
// 背景（3.03 之前）：traeStaticModels 是 []string，模型条目只有
// id/object/created/owned_by/context_length/trae_source 六个键，
// 一个能力字段都没有 → 面板把这四个模型全显示成"不支持工具/推理/图片"。
// 这是**100% 错误**的信息（3.04 已逐个实测，四个全部支持工具调用）。
//
// 这些测试的价值不在"证明现在对"，而在"以后谁改回 string 数组、
// 或谁把 SupportsImages 抄成 whole-batch true 时会失败"。

// TestModelListTraeCarriesCapabilityFields trae 每个静态条目必须带
// supports_tool_call / supports_reasoning，且与 traeStaticModels 声明一致。
func TestModelListTraeCarriesCapabilityFields(t *testing.T) {
	resetModelsCache()
	h := NewHandler(Config{Pool: testPoolWith(), Upstream: upstream.New(), TraeEnabled: true})

	want := map[string]struct {
		tools, reasoning, images bool
	}{
		"trae:Doubao-Seed-2.1-Pro":        {true, true, true},
		"trae:Doubao-Seed-2.1-Turbo":      {true, true, true},
		"trae:seed-code-pro-0430":         {true, true, true},
		"trae:DeepSeek-V4-Flash-Official": {true, true, false},
	}

	got := map[string]map[string]any{}
	for _, m := range h.modelList() {
		if id, ok := m["id"].(string); ok && len(id) > 5 && id[:5] == "trae:" {
			got[id] = m
		}
	}
	if len(got) != len(want) {
		t.Fatalf("trae 条目数=%d want %d（got=%v）", len(got), len(want), got)
	}

	for id, w := range want {
		m, ok := got[id]
		if !ok {
			t.Errorf("%s 缺失", id)
			continue
		}
		// tools / reasoning：标记必须为 true（实测全部支持）。
		if b, _ := m["supports_tool_call"].(bool); b != w.tools {
			t.Errorf("%s supports_tool_call=%v want %v", id, m["supports_tool_call"], w.tools)
		}
		if b, _ := m["supports_reasoning"].(bool); b != w.reasoning {
			t.Errorf("%s supports_reasoning=%v want %v", id, m["supports_reasoning"], w.reasoning)
		}
		// images：不支持时**必须省略该键**（不输出 false），保持与其它域一致
		// ——全项目约定是"缺失即不支持"，不写 null/false。
		b, present := m["supports_images"].(bool)
		if w.images {
			if !present || !b {
				t.Errorf("%s supports_images 应存在且为 true，实际 %v", id, m["supports_images"])
			}
		} else if _, has := m["supports_images"]; has {
			t.Errorf("%s 不支持图片，supports_images 必须省略，实际键存在=%v", id, m["supports_images"])
		}
	}
}

// TestTraeStaticModelsImageExceptionDeepSeek 钉住那个唯一的例外。
//
// 单独一条测试，因为它是"同族不等于同能力"的唯一证据点：
// DeepSeek-V4-Flash-Official 与其它三个同批实测，只有它读不到图
// （实测把 base64 当纯文本，自称"图片数据不完整"）。
// 若有人图省事把三个 true 一起抄给它，这条会失败。
func TestTraeStaticModelsImageExceptionDeepSeek(t *testing.T) {
	var found bool
	for _, sm := range traeStaticModels {
		if sm.ID != "DeepSeek-V4-Flash-Official" {
			continue
		}
		found = true
		if sm.SupportsImages {
			t.Fatal("DeepSeek-V4-Flash-Official 实测不支持图片，SupportsImages 不能为 true")
		}
		// 但工具与推理是支持的，别顺手一起关掉。
		if !sm.SupportsToolCall {
			t.Error("该模型实测支持 tool_calls，SupportsToolCall 不应为 false")
		}
		if !sm.SupportsReasoning {
			t.Error("该模型实测返回 reasoning_content，SupportsReasoning 不应为 false")
		}
	}
	if !found {
		t.Fatal("DeepSeek-V4-Flash-Official 不在 traeStaticModels 里，名单被改过？")
	}
}

// TestModelListTraeCapabilityIsJSONBool 锁住类型：字段是 JSON true，
// 不是字符串 "true"。面板走 Json.bool(m, ...) 读，字符串会静默为 false。
func TestModelListTraeCapabilityIsJSONBool(t *testing.T) {
	resetModelsCache()
	h := NewHandler(Config{Pool: testPoolWith(), Upstream: upstream.New(), TraeEnabled: true})

	var entry map[string]any
	for _, m := range h.modelList() {
		if id, _ := m["id"].(string); id == "trae:Doubao-Seed-2.1-Pro" {
			entry = m
			break
		}
	}
	if entry == nil {
		t.Fatal("trae:Doubao-Seed-2.1-Pro 不在 modelList 输出里")
	}

	// 走一遍真实序列化，确保面板那边拿到的就是 bool。
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back map[string]any
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, k := range []string{"supports_tool_call", "supports_reasoning", "supports_images"} {
		if _, ok := back[k].(bool); !ok {
			t.Errorf("%s 经 JSON 往返后类型=%T，面板 Json.bool 会读成 false（raw=%s）", k, back[k], raw)
		}
	}
}
