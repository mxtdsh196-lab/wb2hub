package qoder

// effort_test.go Qoder 档位收敛的行为测试。
//
// 锚点：目标行为是「无论客户端传什么，出站到上游的 reasoning_effort
// 必然落在上游接受的 6 个枚举值里」。上游对非法值是硬拒（serde 枚举
// 反序列化失败 → 400），所以任何漏网值都等于把一个必失败的请求打出去。

import "testing"

// TestClampEffortNeverEmitsIllegalValue 任何输入都不得产出非法枚举值。
//
// 这是本文件的核心断言：直接拿上游实测的合法集合做白名单比对，
// 而不是逐个 case 断言具体输出——后者只能覆盖到我想得到的输入。
func TestClampEffortNeverEmitsIllegalValue(t *testing.T) {
	legal := map[string]bool{}
	for _, e := range EffortLevels {
		legal[e] = true
	}
	inputs := []string{
		// 上游合法值
		"minimal", "low", "medium", "high", "xhigh", "max",
		// 上游实测**拒绝**的值（cn 域能接受，qoder 不接受）
		"off", "none", "disabled",
		// 上游实测拒绝的其它形态
		"extreme", "foo", "bogusvalue",
		// 大小写/空白变体
		"HIGH", " High ", "MINIMAL",
		// 空与怪值
		"", "0", "false", "  ", "\t",
	}
	for _, in := range inputs {
		got := ClampEffort(in)
		if !legal[got] {
			t.Fatalf("输入 %q 被转成 %q，不在上游合法枚举 %v 里", in, got, EffortLevels)
		}
	}
}

// TestClampEffortKeepsLegalValue 合法值原样保留（不做无谓改写）。
//
// 若这里失败说明归一化把合法档改了，用户选的档会被静默改掉——
// 属于「看起来没报错但行为不是用户要的」，比报错更难查。
func TestClampEffortKeepsLegalValue(t *testing.T) {
	for _, e := range EffortLevels {
		if got := ClampEffort(e); got != e {
			t.Fatalf("合法档 %q 被改写成了 %q", e, got)
		}
	}
}

// TestClampEffortDisableIntentFallsToMinimal 「要关思考」的意图落到最低档。
//
// cn 域 off/none 是真能关（实测思考 token=0），qoder 关不掉。
// 用户的意图是少思考而不是报错，所以落到 minimal 而不是 maximal 或默认档。
func TestClampEffortDisableIntentFallsToMinimal(t *testing.T) {
	for _, in := range []string{"off", "none", "disabled", "OFF", " None "} {
		if got := ClampEffort(in); got != "minimal" {
			t.Fatalf("关闭意图 %q 应落到 minimal（该域最少思考），实际 %q", in, got)
		}
	}
}

// TestClampEffortUnknownFallsToDefault 未知值保守回到默认档。
//
// 注意 `0` / `false` **不在**这里：它们与 off/none 同属「关闭意图」
// （见 TestClampEffortDisableIntentFallsToMinimal）。这两个值到底算
// 「关」还是「怪」，必须只在一处定义——两处各写一份就会互相打架。
func TestClampEffortUnknownFallsToDefault(t *testing.T) {
	for _, in := range []string{"foo", "extreme", "bogusvalue", "true", "1"} {
		if got := ClampEffort(in); got != DefaultEffort {
			t.Fatalf("未知值 %q 应回落到默认档 %q，实际 %q", in, DefaultEffort, got)
		}
	}
}

// TestClampEffortEmptyFallsToDefault 空串回落到默认档（不向上游发空值）。
func TestClampEffortEmptyFallsToDefault(t *testing.T) {
	for _, in := range []string{"", "   ", "\t"} {
		if got := ClampEffort(in); got != DefaultEffort {
			t.Fatalf("空值 %q 应回落到默认档 %q，实际 %q", in, DefaultEffort, got)
		}
	}
}

// TestBuildChatBodyClampsEffort 端到端：BuildChatBody 出站体里不得有非法档位。
//
// 这条锚在**真正的出站结构**上——ClampEffort 单独测对，不代表调用点接上了。
// 反向验证：把 client.go 里 ClampEffort(effort) 改回 effort，本条变红。
func TestBuildChatBodyClampsEffort(t *testing.T) {
	legal := map[string]bool{}
	for _, e := range EffortLevels {
		legal[e] = true
	}
	for _, in := range []string{"off", "none", "disabled", "foo", "extreme", "HIGH", "max"} {
		payload := map[string]any{
			"messages":         []any{map[string]any{"role": "user", "content": "hi"}},
			"reasoning_effort": in,
		}
		body := BuildChatBody(payload, "dfmodel")
		params, ok := body["parameters"].(map[string]any)
		if !ok {
			t.Fatalf("输入 %q：出站体没有 parameters，档位丢了", in)
		}
		got, _ := params["reasoning_effort"].(string)
		if !legal[got] {
			t.Fatalf("输入 %q → 出站 reasoning_effort=%q，不在上游合法枚举里（会被 400 拒）", in, got)
		}
	}
}

// TestBuildChatBodyNoEffortWhenAbsent 客户端没传档位时不凭空造一个。
//
// 不传 = 走上游默认行为。凭空补一个值会改变上游实际行为，
// 属于「网关擅自替用户做决定」。
func TestBuildChatBodyNoEffortWhenAbsent(t *testing.T) {
	body := BuildChatBody(map[string]any{
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, "dfmodel")
	if params, ok := body["parameters"].(map[string]any); ok {
		if _, present := params["reasoning_effort"]; present {
			t.Fatal("客户端未传档位，出站却带了 reasoning_effort（凭空造值）")
		}
	}
}

// TestBuildChatBodyReadsNestedReasoningEffort 兼容 reasoning:{effort:...} 形态。
func TestBuildChatBodyReadsNestedReasoningEffort(t *testing.T) {
	body := BuildChatBody(map[string]any{
		"messages":  []any{map[string]any{"role": "user", "content": "hi"}},
		"reasoning": map[string]any{"effort": "off"},
	}, "dfmodel")
	params, ok := body["parameters"].(map[string]any)
	if !ok {
		t.Fatal("嵌套 reasoning.effort 没被读到")
	}
	if got, _ := params["reasoning_effort"].(string); got != "minimal" {
		t.Fatalf("嵌套 reasoning.effort=off 应收敛为 minimal，实际 %q", got)
	}
}