// fallback_test.go 模型降级链回归（2.67）。
package server

import "testing"

func fbCfg() FallbackConfig {
	return FallbackConfig{
		Enabled: true,
		Chains: map[string][]string{
			"cn:gpt-5.4": {"global:gpt-5.4", "cn:fast-model"},
			"cn:a":       {"cn:b"},
		},
	}
}

// TestFallbackNoopWhenDisabled 禁用时候选只有主模型（零回归）。
func TestFallbackNoopWhenDisabled(t *testing.T) {
	c := fbCfg()
	c.Enabled = false
	got := c.candidates("cn:gpt-5.4")
	if len(got) != 1 || got[0] != "cn:gpt-5.4" {
		t.Fatalf("禁用时应只有主模型，得到 %v", got)
	}
}

// TestFallbackNoChainConfigured 未配链的模型候选只有自己（不影响无关模型）。
func TestFallbackNoChainConfigured(t *testing.T) {
	c := fbCfg()
	got := c.candidates("cn:unrelated")
	if len(got) != 1 || got[0] != "cn:unrelated" {
		t.Fatalf("无配置时应只有主模型，得到 %v", got)
	}
}

// TestFallbackCandidatesOrder 候选顺序 = 主模型 + 备选按声明顺序。
func TestFallbackCandidatesOrder(t *testing.T) {
	c := fbCfg()
	got := c.candidates("cn:gpt-5.4")
	want := []string{"cn:gpt-5.4", "global:gpt-5.4", "cn:fast-model"}
	if len(got) != len(want) {
		t.Fatalf("长度 %d want %d（%v）", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 位=%q want %q", i, got[i], want[i])
		}
	}
}

// TestFallbackPickFirstAvailable 主模型可用 → 保持主模型（不降级）。
func TestFallbackPickFirstAvailable(t *testing.T) {
	c := fbCfg()
	got := c.pickAvailable("cn:gpt-5.4", func(m string) bool { return m == "cn:gpt-5.4" })
	if got != "cn:gpt-5.4" {
		t.Fatalf("主模型可用时应保持，得到 %q", got)
	}
}

// TestFallbackPickSkipsUnavailable 主模型不可用 → 取第一个可用备选。
func TestFallbackPickSkipsUnavailable(t *testing.T) {
	c := fbCfg()
	// 只有最后一个备选可用。
	got := c.pickAvailable("cn:gpt-5.4", func(m string) bool { return m == "cn:fast-model" })
	if got != "cn:fast-model" {
		t.Fatalf("应取可用备选，得到 %q", got)
	}
	// 中间那个可用 → 取它（按顺序优先）。
	got = c.pickAvailable("cn:gpt-5.4", func(m string) bool { return m == "global:gpt-5.4" })
	if got != "global:gpt-5.4" {
		t.Fatalf("应按顺序取第一个可用备选，得到 %q", got)
	}
}

// TestFallbackAllUnavailableReturnsEmpty 全部不可用 → 返回空串
// （调用方保持原模型、交给既有链路报错，不在此编造错误）。
func TestFallbackAllUnavailableReturnsEmpty(t *testing.T) {
	c := fbCfg()
	got := c.pickAvailable("cn:gpt-5.4", func(string) bool { return false })
	if got != "" {
		t.Fatalf("全不可用应返回空串，得到 %q", got)
	}
}

// TestFallbackNilProbeKeepsModel probe 为 nil 时保持主模型（不 panic）。
func TestFallbackNilProbeKeepsModel(t *testing.T) {
	c := fbCfg()
	if got := c.pickAvailable("cn:gpt-5.4", nil); got != "cn:gpt-5.4" {
		t.Fatalf("nil probe 应保持主模型，得到 %q", got)
	}
}
