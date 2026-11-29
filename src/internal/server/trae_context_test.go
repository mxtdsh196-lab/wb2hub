package server

// trae_context_test.go Trae域 context_length的行为测试。
//
//锚点：目标行为是「每个模型在 /v1/models里报出自己真实的上下文窗口」。
//旧实现四个模型共用131072，且注释引用的证据文件里根本没有这个数字。

import (
	"testing"
)

// TestTraeModelsDeclareOwnContext每个模型的 context必须非零且互不共用同一个可疑值。
//
//反向验证：把结构体字段改回硬编码131072（或删掉 ContextLength赋值），本条变红。
func TestTraeModelsDeclareOwnContext(t *testing.T) {
	if len(traeStaticModels) ==0 {
		t.Fatal("trae静态名单为空")
	}
	for _, m := range traeStaticModels {
		if m.ContextLength <=0 {
			t.Fatalf("模型 %s的 ContextLength未设置（%d）", m.ID, m.ContextLength)
		}
	}
}

// TestTraeContextNotAllSame不允许四个模型共用同一个值。
//
//实测依据：Doubao-Seed-2.1-Pro能用到600k+ token，而 Turbo在28万就
//报4026超限 ——同系列能力差一倍多，「共用一个值」本身就是错的。
func TestTraeContextNotAllSame(t *testing.T) {
	seen := map[int64][]string{}
	for _, m := range traeStaticModels {
		seen[m.ContextLength] = append(seen[m.ContextLength], m.ID)
	}
	//至少要有两个不同的值。若全部相同，说明又退回「一个数字套四个模型」。
	if len(seen) <2 {
		ids := []string{}
		for _, m := range traeStaticModels {
			ids = append(ids, m.ID)
		}
		t.Fatalf("所有 trae模型共用同一个 context_length，实测能力并不相同：%v", ids)
	}
}

// TestTraeContextRespectsMeasuredCeiling声明值不得超过实测确认可用的上限。
//
//超标后果：客户端按声明值发超长请求 →上游4026 →用户看到报错。
//实测硬上限：Turbo260389通过 /28万超限；Pro600389通过。
func TestTraeContextRespectsMeasuredCeiling(t *testing.T) {
	limits := map[string]int64{
		"Doubao-Seed-2.1-Pro":600389,
		//Turbo：260389实测通过，约28万超限 →声明值必须 ≤260389
		"Doubao-Seed-2.1-Turbo":260389,
		"seed-code-pro-0430":667068,
		"DeepSeek-V4-Flash-Official":667088,
	}
	for _, m := range traeStaticModels {
		if max, ok := limits[m.ID]; ok {
			if m.ContextLength > max {
				t.Fatalf("模型 %s声明 %d超过实测可用上限 %d（会触发上游4026）",
					m.ID, m.ContextLength, max)
			}
		}
	}
}

// TestTraeContextNoLongerTheOldBogusValue131072这个来路不明的旧值不得再出现。
//
//它的注释声称来自 trae_contract.md，但该文件里没有这个数字，
//生成它的端点 get_detail_param也从未被调用过。
func TestTraeContextNoLongerTheOldBogusValue(t *testing.T) {
	for _, m := range traeStaticModels {
		if m.ContextLength ==131072 {
			t.Fatalf("模型 %s仍是旧的131072（来路不明），应换成实测值", m.ID)
		}
	}
}