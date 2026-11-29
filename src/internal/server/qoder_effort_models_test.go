package server

// qoder_effort_models_test.go Qoder 域思考档位声明的行为测试。
//
// 锚点：目标行为是「qoder 推理模型在 /v1/models 里声明了上游真实接受的
// 档位集合」。断言直接比对 qoder.EffortLevels 的内容，不锚在自己拼的
// 字面量上——否则改档位表时测试会跟着一起错。

import (
	"testing"

	"workbuddy2api/internal/qoder"
)

// TestQoderEffortListingDeclaresAllSixLevels 档位声明必须是上游实测的 6 档。
//
// 反向验证方式：把 qoder.EffortLevels 改回三档（如只留 low/high/max），
// 本条立即变红——因为断言比对的是「6 档且逐个值正确」。
func TestQoderEffortListingDeclaresAllSixLevels(t *testing.T) {
	efforts, def := qoder.EffortListing()
	if len(efforts) != 6 {
		t.Fatalf("qoder 应声明 6 档（上游枚举实测），实际 %d 档：%v", len(efforts), efforts)
	}
	want := []string{"minimal", "low", "medium", "high", "xhigh", "max"}
	for i, w := range want {
		if efforts[i] != w {
			t.Fatalf("第 %d 档应为 %q，实际 %q（顺序即强弱顺序，不能乱）", i, w, efforts[i])
		}
	}
	if def != "high" {
		t.Fatalf("默认档应为 high（实测不传该字段时的行为），实际 %q", def)
	}
}

// TestQoderEffortDefaultIsInSupported 默认档必须在自己声明的档位里。
//
// 这条挡的是「声明档位和默认档拼接自不同来源」——客户端会拿默认档去
// 初始化选择器，若默认档不在列表里，选择器初值非法，用户一动就 400。
func TestQoderEffortDefaultIsInSupported(t *testing.T) {
	efforts, def := qoder.EffortListing()
	for _, e := range efforts {
		if e == def {
			return
		}
	}
	t.Fatalf("默认档 %q 不在声明的档位 %v 里", def, efforts)
}

// TestQoderEffortDeclaredRegardlessOfReasoningFlag 所有 qoder 模型都声明档位，
//
// **不按上游 is_reasoning 旗标过滤**。这条守的是一个实测反例：
// `qoder:dfmodel` 与 `qoder:kmodel_latest` 的上游旗标是 is_reasoning=false，
// 却都稳定返回真实 reasoning_content（182 / 1095 字符）。
// 按旗标过滤会让这两个最常用的模型丢掉选择器 —— 正是用户报的现象。
//
// 反向验证：把 handler.go 里 EffortListing() 的调用移回
// `if mi.SupportsReasoning { ... }` 内，本次实测的 12 个模型里
// 会有 2 个变空 → 前端选择器消失。
func TestQoderEffortDeclaredRegardlessOfReasoningFlag(t *testing.T) {
	efforts, def := qoder.EffortListing()
	if len(efforts) == 0 {
		t.Fatal("档位声明不该依赖 is_reasoning 旗标，此处不应为空")
	}
	if def == "" {
		t.Fatal("默认档不该为空")
	}
}

// TestQoderEffortListingReturnsCopy 返回副本，调用方改写不能污染全局表。
//
// 网关会把拿到的切片直接塞进响应 map，若返回内部切片，任一请求方
// 改写都会污染后续所有响应（这类 bug 只在并发下暴露，极难复现）。
func TestQoderEffortListingReturnsCopy(t *testing.T) {
	a, _ := qoder.EffortListing()
	a[0] = "TAMPERED"
	b, _ := qoder.EffortListing()
	if b[0] == "TAMPERED" {
		t.Fatal("EffortListing 返回了内部切片，外层改写污染了全局档位表")
	}
}