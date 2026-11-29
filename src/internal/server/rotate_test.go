// rotate_test.go 模型轮转 / 跨域聚合（2.31 / 2.63）回归。
package server

import (
	"encoding/json"
	"testing"
)

// TestRotateRoundRobinCycle round_robin 按序循环：0,1,2,0,1,2…
func TestRotateRoundRobinCycle(t *testing.T) {
	c := RotateConfig{Enabled: true, Name: "rotate",
		Models: []string{"cn:a", "cn:b", "cn:c"}, Strategy: "round_robin"}
	var r rotor
	want := []string{"cn:a", "cn:b", "cn:c", "cn:a", "cn:b", "cn:c"}
	for i, w := range want {
		if got := r.pick(c, nil); got != w {
			t.Fatalf("第 %d 次 pick=%q want %q", i, got, w)
		}
	}
}

// TestRotateSingleModel 只有一个候选时恒返回它。
func TestRotateSingleModel(t *testing.T) {
	c := RotateConfig{Enabled: true, Name: "rotate", Models: []string{"cn:only"}}
	var r rotor
	for i := 0; i < 5; i++ {
		if got := r.pick(c, nil); got != "cn:only" {
			t.Fatalf("pick=%q want cn:only", got)
		}
	}
}

// TestRotateRandomCoversAll random 策略终归会覆盖到每个候选（分布检查，非精确序）。
func TestRotateRandomCoversAll(t *testing.T) {
	c := RotateConfig{Enabled: true, Name: "rotate",
		Models: []string{"cn:a", "cn:b", "cn:c"}, Strategy: "random"}
	var r rotor
	seen := map[string]int{}
	for i := 0; i < 300; i++ {
		seen[r.pick(c, nil)]++
	}
	if len(seen) != 3 {
		t.Fatalf("random 300 次未覆盖全部 3 个候选: %v", seen)
	}
	// 每个候选至少出现 20 次（分居大致均匀，放宽阈值只防"退化到 1 个"）。
	for _, m := range c.Models {
		if seen[m] < 20 {
			t.Errorf("候选 %q 仅命中 %d 次（分布退化）", m, seen[m])
		}
	}
}

// TestRotateUnknownStrategyFallsBackToRR 未知策略按 round_robin（配置写错不该让请求失败）。
func TestRotateUnknownStrategyFallsBackToRR(t *testing.T) {
	c := RotateConfig{Enabled: true, Name: "rotate",
		Models: []string{"cn:a", "cn:b"}, Strategy: "bogus"}
	var r rotor
	if r.pick(c, nil) != "cn:a" || r.pick(c, nil) != "cn:b" {
		t.Fatal("未知策略未回落 round_robin")
	}
}

// TestRotateHealthPrefersAvailableRealm health 策略取声明顺序中第一个域可服务的候选
// （跨域故障转移的核心：cn 不可用时自动用 global）。
func TestRotateHealthPrefersAvailableRealm(t *testing.T) {
	c := RotateConfig{Enabled: true, Name: "auto",
		Models: []string{"cn:glm", "global:glm"}, Strategy: "health"}
	var r rotor
	// cn 可服务 → 选 cn:glm。
	got := r.pick(c, func(realm string) bool { return realm == "cn" })
	if got != "cn:glm" {
		t.Fatalf("cn 可服务时应选 cn:glm，得到 %q", got)
	}
	// cn 不可服务、global 可服务 → 自动切到 global:glm。
	got = r.pick(c, func(realm string) bool { return realm == "global" })
	if got != "global:glm" {
		t.Fatalf("cn 不可服务时应切 global:glm，得到 %q", got)
	}
}

// TestRotateHealthAllDownFallsBackToRR 全不可服务时回落轮询（不失败）。
func TestRotateHealthAllDownFallsBackToRR(t *testing.T) {
	c := RotateConfig{Enabled: true, Name: "auto",
		Models: []string{"cn:a", "global:b"}, Strategy: "health"}
	var r rotor
	down := func(string) bool { return false }
	seen := map[string]bool{}
	for i := 0; i < 4; i++ {
		seen[r.pick(c, down)] = true
	}
	if !seen["cn:a"] || !seen["global:b"] {
		t.Fatalf("全不可服务应回落轮询覆盖两候选，实际 %v", seen)
	}
}

// TestRotateHealthNilProbeFallsBackToRR probe 为 nil（未接线）时 health 不 panic、退化为轮询。
func TestRotateHealthNilProbeFallsBackToRR(t *testing.T) {
	c := RotateConfig{Enabled: true, Name: "auto",
		Models: []string{"cn:a", "cn:b"}, Strategy: "health"}
	var r rotor
	if r.pick(c, nil) != "cn:a" || r.pick(c, nil) != "cn:b" {
		t.Fatal("nil probe 应退化为 round_robin")
	}
}

// TestRotateHealthBareNameIsCN 裸名按 cn 域判可服务性（与 resolveModel 同口径）。
func TestRotateHealthBareNameIsCN(t *testing.T) {
	c := RotateConfig{Enabled: true, Name: "auto",
		Models: []string{"bare-model", "global:g"}, Strategy: "health"}
	var r rotor
	got := r.pick(c, func(realm string) bool { return realm == "cn" })
	if got != "bare-model" {
		t.Fatalf("裸名应算 cn 域，得到 %q", got)
	}
}

// TestApplyRotateReplacesModel 命中虚拟名时替换 body 的 model 字段。
func TestApplyRotateReplacesModel(t *testing.T) {
	c := RotateConfig{Enabled: true, Name: "rotate", Models: []string{"cn:real-1"}}
	var r rotor
	body := []byte(`{"model":"rotate","messages":[{"role":"user","content":"hi"}]}`)
	nb, ok := applyRotate(body, "rotate", c, &r, nil)
	if !ok {
		t.Fatal("命中虚拟名应发生替换")
	}
	var m map[string]any
	if err := json.Unmarshal(nb, &m); err != nil {
		t.Fatal(err)
	}
	if m["model"] != "cn:real-1" {
		t.Fatalf("model=%v want cn:real-1", m["model"])
	}
	// messages 必须原样保留（只改 model，不动其他字段）。
	if _, has := m["messages"]; !has {
		t.Error("messages 不应被改写掉")
	}
}

// TestApplyRotateNoOpWhenDisabled 禁用时不动 body。
func TestApplyRotateNoOpWhenDisabled(t *testing.T) {
	c := RotateConfig{Enabled: false, Name: "rotate", Models: []string{"cn:x"}}
	var r rotor
	body := []byte(`{"model":"rotate"}`)
	nb, ok := applyRotate(body, "rotate", c, &r, nil)
	if ok || string(nb) != string(body) {
		t.Fatal("禁用时不应替换")
	}
}

// TestApplyRotateNoOpWhenNameMismatch 非虚拟名不动 body。
func TestApplyRotateNoOpWhenNameMismatch(t *testing.T) {
	c := RotateConfig{Enabled: true, Name: "rotate", Models: []string{"cn:x"}}
	var r rotor
	body := []byte(`{"model":"cn:glm-4.6"}`)
	nb, ok := applyRotate(body, "cn:glm-4.6", c, &r, nil)
	if ok || string(nb) != string(body) {
		t.Fatal("非虚拟名不应替换")
	}
}

// TestApplyRotateNoOpWhenNoModels 无候选时不动 body（active 为 false）。
func TestApplyRotateNoOpWhenNoModels(t *testing.T) {
	c := RotateConfig{Enabled: true, Name: "rotate", Models: nil}
	var r rotor
	body := []byte(`{"model":"rotate"}`)
	nb, ok := applyRotate(body, "rotate", c, &r, nil)
	if ok || string(nb) != string(body) {
		t.Fatal("无候选不应替换")
	}
}

// TestRotateModelEntries 启用时列出虚拟模型条目，禁用时不列。
func TestRotateModelEntries(t *testing.T) {
	on := rotateModelEntries(RotateConfig{Enabled: true, Name: "rotate",
		Models: []string{"cn:a", "cn:b"}, Strategy: "random"})
	if len(on) != 1 {
		t.Fatalf("启用应列 1 条，实际 %d", len(on))
	}
	if on[0]["id"] != "rotate" || on[0]["owned_by"] != "rotate" {
		t.Errorf("条目内容不对: %+v", on[0])
	}
	if on[0]["rotate_count"] != 2 {
		t.Errorf("rotate_count=%v want 2", on[0]["rotate_count"])
	}
	if off := rotateModelEntries(RotateConfig{Enabled: false, Name: "rotate", Models: []string{"cn:a"}}); off != nil {
		t.Error("禁用时不应列出")
	}
}

// TestRealmOfModel 前缀解析：五域识别，未知/裸名返回空。
func TestRealmOfModel(t *testing.T) {
	cases := map[string]string{
		"cn:a": "cn", "global:a": "global", "trae:a": "trae",
		"qoder:a": "qoder", "codearts:a": "codearts",
		"bare": "", "unknown:a": "", ":a": "",
	}
	for in, want := range cases {
		if got := realmOfModel(in); got != want {
			t.Errorf("realmOfModel(%q)=%q want %q", in, got, want)
		}
	}
}
