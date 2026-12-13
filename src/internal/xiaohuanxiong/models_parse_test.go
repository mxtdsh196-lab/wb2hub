package xiaohuanxiong

// models_parse_test.go model_catalog 解析的回归钉（3.83）。
//
// ──它防的是什么 ────────────────────────────────────────────────────
//
// 3.83 之前 parseCatalog 一直解析出 **0 个模型**，日志里只有一句
// 「model_catalog 里没解析出任何模型」，模型广场静默退回静态兜底表。
// 根因是层级搞错：c.call 已经用 envelope() 剥掉了 {"code","message","data"}
// 外壳，parseCatalog 拿到的就是 data 内部（{"categories":[...]}），
// 但结构体还多包了一层 Data。
//
// 这个错误**不会报错、不会崩**，只是「模型变少了」——所以必须用测试钉住。

import (
	"testing"
)

// realCatalogData 实测响应（2026-12-12）中 data 内部的样子，剪到最小可用集。
//
// 注意：这里**不含**外层 {"code":..,"data":..} —— 因为 parseCatalog 收到的
// 就是这个形态。这正是当初出错的地方，所以测试样本必须按真实输入构造。
const realCatalogData = `{
  "categories": [
    {
      "type": "chat",
      "default_models": {"chat": "raccoon-090dd3"},
      "models": [
        {
          "model_name": "sn-minimax-m4",
          "description": "MiniMax-M4",
          "display_description": "适合复杂办公、代码开发、分析和推理任务",
          "visible": true,
          "api_protocol": "chat",
          "billing_category": "normal",
          "tags": ["general", "office", "code", "reasoning", "vision"],
          "billing_multiplier": 1,
          "billing_effective_multiplier": 0.8,
          "billing_status": "discount",
          "billing_status_note": "限时优惠",
          "params": {"raccoon_thinking": {"supported": true}}
        },
        {
          "model_name": "sn-glm-5-3-flash",
          "description": "GLM-5.3-Flash",
          "visible": true,
          "api_protocol": "chat",
          "billing_category": "lite",
          "tags": ["general", "chat", "fast"],
          "billing_multiplier": 0.5,
          "billing_effective_multiplier": 0.5,
          "billing_status": "normal",
          "params": {"raccoon_thinking": {"supported": false}}
        },
        {
          "model_name": "hidden-one",
          "visible": false,
          "api_protocol": "chat"
        }
      ]
    }
  ]
}`

// TestParseCatalogFromRealShape 真实形态必须能解出模型（回归 3.83 的 0 模型 bug）。
func TestParseCatalogFromRealShape(t *testing.T) {
	models, err := parseCatalog([]byte(realCatalogData), false)
	if err != nil {
		t.Fatalf("parseCatalog 报错：%v", err)
	}
	if len(models) == 0 {
		t.Fatal("parseCatalog 解出 0 个模型 —— 这正是 3.83 之前的 bug（层级多包了一层 Data）。" +
			"注意 c.call 已经用 envelope() 剥过壳，parseCatalog 收到的是 data 内部")
	}
	if len(models) != 2 {
		t.Errorf("visible=true 的模型应 2 个，实际 %d 个：%+v", len(models), models)
	}
}

// TestParseCatalogFields 各字段必须真正落到位（倍率/工具/标签/视觉）。
func TestParseCatalogFields(t *testing.T) {
	models, err := parseCatalog([]byte(realCatalogData), false)
	if err != nil {
		t.Fatal(err)
	}
	var m4 *Model
	for i := range models {
		if models[i].ID == "sn-minimax-m4" {
			m4 = &models[i]
		}
	}
	if m4 == nil {
		t.Fatal("没找到 sn-minimax-m4")
	}

	if !m4.Tools {
		t.Error("Tools 应为 true —— 实测该域 tool_calls 能穿透（get_weather 已验证）")
	}
	if m4.BillingMultiplier != 1 {
		t.Errorf("BillingMultiplier=%v want 1", m4.BillingMultiplier)
	}
	if m4.BillingEffectiveMultiplier != 0.8 {
		t.Errorf("BillingEffectiveMultiplier=%v want 0.8（限时优惠）", m4.BillingEffectiveMultiplier)
	}
	if m4.BillingNote != "限时优惠" {
		t.Errorf("BillingNote=%q want 限时优惠", m4.BillingNote)
	}
	if m4.BillingCategory != "normal" {
		t.Errorf("BillingCategory=%q want normal", m4.BillingCategory)
	}
	if !m4.Images {
		t.Error("Images 应为 true —— tags 里有 vision")
	}
	if !m4.Reasoning {
		t.Error("Reasoning 应为 true —— params.raccoon_thinking.supported=true")
	}
	if len(m4.Tags) == 0 {
		t.Error("Tags 为空，应保留上游标签")
	}
}

// TestParseCatalogHiddenExcluded visible=false 默认必须排除。
func TestParseCatalogHiddenExcluded(t *testing.T) {
	models, err := parseCatalog([]byte(realCatalogData), false)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range models {
		if m.ID == "hidden-one" {
			t.Error("visible=false 的模型被包含了")
		}
	}
	all, err := parseCatalog([]byte(realCatalogData), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Errorf("includeHidden=true 应 3 个，实际 %d", len(all))
	}
}

// TestParseCatalogEmptyFails 解析不到模型必须报错，不能静默返回空。
func TestParseCatalogEmptyFails(t *testing.T) {
	_, err := parseCatalog([]byte(`{"categories":[]}`), false)
	if err == nil {
		t.Error("空目录应返回 error（否则会静默退回静态表，看起来像「模型变少了」）")
	}
}

// TestCatalogWireNotDoubleWrapped 防止有人把 Data 那层加回来。
//
// 用带外层 code/data 的完整响应喂进去，应该解析不出模型 —— 因为
// parseCatalog 的契约是「收 data 内部」。这条锁住契约。
func TestCatalogWireNotDoubleWrapped(t *testing.T) {
	wrapped := `{"code":0,"message":"ok","data":` + realCatalogData + `}`
	models, err := parseCatalog([]byte(wrapped), false)
	if err == nil && len(models) > 0 {
		t.Error("parseCatalog 接受了带外层 data 的完整响应 —— " +
			"说明 catalogWire 又被包了一层 Data，真实调用会解析出 0 个模型")
	}
}