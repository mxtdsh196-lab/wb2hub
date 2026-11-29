package server

// trae_context_render_test.go Trae context_length的**输出层**测试。
//
//为什么要单独一条：trae_context_test.go只验证「数据表里有各自的值」，
//但渲染处若退回硬编码131072，数据表测试依然全绿 ——反向注入抓不到这个盲区。
//本条直接比对 modelList()产出的 JSON，锚在客户端真正读到的东西上。

import (
	"testing"

	"workbuddy2api/internal/upstream"
)

// TestTraeModelListEmitsPerModelContext /v1/models里每个 trae模型的
// context_length必须等于数据表里的值（不是统一值、不是131072）。
func TestTraeModelListEmitsPerModelContext(t *testing.T) {
	resetModelsCache()
	h := NewHandler(Config{
		Pool: testPoolWith(),
		Upstream: upstream.New(),
		TraeEnabled: true,
		GlobalEnabled: false,
	})
	list := h.modelList()

	want := map[string]int64{}
	for _, m := range traeStaticModels {
		want["trae:"+m.ID] = m.ContextLength
	}

	got := map[string]int64{}
	for _, e := range list {
		id, _ := e["id"].(string)
		if len(id) <5 || id[:5] != "trae:" {
			continue
		}
		raw := e["context_length"]
		v, ok := raw.(int64)
		if !ok {
			switch n := raw.(type) {
			case int:
				v, ok = int64(n), true
			case float64:
				v, ok = int64(n), true
			}
		}
		if !ok {
			t.Fatalf("模型 %s的 context_length缺失或类型异常: %v", id, raw)
		}
		got[id] = v
	}

	if len(got) ==0 {
		t.Fatal("modelList没有输出任何 trae模型（TraeEnabled未生效？）")
	}
	for id, w := range want {
		g, ok := got[id]
		if !ok {
			t.Fatalf("模型 %s未出现在 /v1/models输出里", id)
		}
		if g != w {
			t.Fatalf("模型 %s输出 context_length=%d，但数据表是%d（渲染处没用 sm.ContextLength？）",
				id, g, w)
		}
		if g ==131072 {
			t.Fatalf("模型 %s仍输出旧的131072（来路不明的值）", id)
		}
	}
}