package main

// config_openai_compat_test.go ——预置 openai-compat实例的行为锚点（3.76）。
//
//为什么不只测「预置内容对不对」：那只是抄一遍常量。真正会出错的是
// **三态判定** ——「没写这个键」与「显式写了空数组」必须走不同分支，
//否则用户想关掉预置时会被"粘"回来。

import (
	"os"
	"path/filepath"
	"testing"
)

// writeCfg写一份临时 config并返回路径。
func writeCfg(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return p
}

// TestPresetInstalledWhenKeyAbsent配置里**没有** openai_compat键 →装预置实例。
//
// 这是升级路径：老用户的 config.json里当然没有这个键，他们应该
// 在升级后直接看到 lobsterai域（导入 Key即可用）。
func TestPresetInstalledWhenKeyAbsent(t *testing.T) {
	p := writeCfg(t, `{"listen":":7863","api_key":"k"}`)
	c, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(c.OpenAICompat.Instances) == 0 {
		t.Fatal("没装预置实例 ——老配置升级后应该能看到 lobsterai域")
	}
	if !c.OpenAICompat.Enabled {
		t.Error("预置实例装了但 Enabled=false，等于没生效")
	}
	found := false
	for _, in := range c.OpenAICompat.Instances {
		if in.Name == "lobsterai" {
			found = true
			//预置必须自带续期能力，否则「可自动续期」这个承诺是空的
			if in.RefreshURL == "" {
				t.Error("lobsterai预置缺 refresh_url ——那就不是「可自动续期」的域")
			}
			//这三个字段是 LobsterAI续期的硬要求
			if len(in.RefreshExtra) != 3 {
				t.Errorf("RefreshExtra=%v want3个（uuid/firstKeyfrom/latestKeyfrom）", in.RefreshExtra)
			}
			//没有动态 UA会触发40302风控
			if in.UATemplate == "" || in.ClientVersionURL == "" {
				t.Error("缺 UA模板或版本接口 ——固定 UA会被上游40302拒")
			}
			// chat端点只支持 SSE
			if !in.ForceStream {
				t.Error("ForceStream应为 true（上游 stream:false未验证）")
			}
		}
	}
	if !found {
		t.Error("预置实例里没有 lobsterai")
	}
}

// TestPresetSkippedWhenExplicitEmpty显式写 `"instances": []` → **不装**预置。
//
// 这是「尊重用户意图」的判据。若这里失败，用户将无法彻底关掉预置域。
func TestPresetSkippedWhenExplicitEmpty(t *testing.T) {
	p := writeCfg(t, `{"listen":":7863","openai_compat":{"enabled":false,"instances":[]}}`)
	c, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(c.OpenAICompat.Instances) != 0 {
		t.Errorf("显式空数组应被尊重，实际装了 %d个", len(c.OpenAICompat.Instances))
	}
	if c.OpenAICompat.Enabled {
		t.Error("显式 enabled=false应被尊重")
	}
}

// TestPresetRespectsUserInstances用户自己配了实例 →不追加预置。
func TestPresetRespectsUserInstances(t *testing.T) {
	p := writeCfg(t, `{"listen":":7863","openai_compat":{"enabled":true,"instances":[
		{"name":"mine","base_url":"https://x/v1/chat/completions","static_models":["m1"]}]}}`)
	c, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(c.OpenAICompat.Instances) != 1 {
		t.Fatalf("实例数=%d want1（不该追加预置）", len(c.OpenAICompat.Instances))
	}
	if c.OpenAICompat.Instances[0].Name != "mine" {
		t.Errorf("实例名=%q want mine", c.OpenAICompat.Instances[0].Name)
	}
}

// TestPresetValidates预置配置自身必须通过校验。
//
// 这条防的是「预置了一个启动就会 fatal的配置」——那会让网关起不来，
// 而用户完全不知道是自己没配还是内置配置坏了。
func TestPresetValidates(t *testing.T) {
	p := writeCfg(t, `{"listen":":7863"}`)
	c, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for i := range c.OpenAICompat.Instances {
		in := &c.OpenAICompat.Instances[i]
		if err := in.Validate(); err != nil {
			t.Errorf("预置实例 %q自身校验失败: %v（内置配置不该让网关起不来）", in.Name, err)
		}
	}
}
