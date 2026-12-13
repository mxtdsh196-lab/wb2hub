package realm

// realm_test.go 域清单的守卫测试（3.80）。
//
// ──这些测试防的是什么 ──────────────────────────────────────────────
//
// 「加域时漏改某处」这个错误在 2.41 / 3.75 / 3.77 / 3.79 / 3.80 出现了五次，
// 每次都靠人工补。本文件把「域清单」的一致性变成**编译+测试可强制**的东西：
// 只要哪个位置漏了，go test立刻红，而不是等用户发现面板少一格。
//
// 配合各包里的穷举测试（server / scheduler / auth），形成三重防护：
//
//	本文件               →清单自身形状（无重复、无空、顺序稳定）
//	server.realm_guard   →每个域都能被 resolveModel / realmTotals / healthz认到
//	scheduler.checkin    →每个域都有签到分派（或显式声明没有）

import (
	"strings"
	"testing"
)

// TestNoDuplicates清单里不能有重复项。
//
// 重复的后果：面板会渲染两张同名卡（3.79 的重复卡事故就是这类），
// 而 map 型统计只会保留一份，两边对不上。
func TestNoDuplicates(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range builtin {
		if seen[r] {
			t.Errorf("域 %q 在 builtin 里出现了两次 —— 面板会渲染两张同名卡", r)
		}
		seen[r] = true
	}
}

// TestNoEmpty没有空串。
//
// 空串会进 map 键，表现为「面板上多一个没有名字的域」。
func TestNoEmpty(t *testing.T) {
	for i, r := range builtin {
		if strings.TrimSpace(r) == "" {
			t.Errorf("builtin[%d] 是空串", i)
		}
		if r != strings.TrimSpace(r) {
			t.Errorf("builtin[%d]=%q 带首尾空白", i, r)
		}
	}
}

// TestAllReturnsCopyAll() 必须返回副本。
//
// 若返回内部 slice，任何调用方 append/改写都会污染全局清单 ——
// 而且这种污染只在特定调用顺序下出现，极难排查。
func TestAllReturnsCopy(t *testing.T) {
	a := All()
	if len(a) ==0 {
		t.Fatal("All() 返回空")
	}
	a[0] = "tampered"
	if All()[0] == "tampered" {
		t.Error("All() 返回的是内部 slice，调用方可污染全局清单")
	}
}

// TestCoreRealmsPresent 核心域必须在清单里。
//
// 这条防的是「手滑删掉一行」。它不是穷举（穷举在各包的守卫测试里），
// 只锁住「绝对不能少」的那几个。
func TestCoreRealmsPresent(t *testing.T) {
	must := []string{"cn", "global", "codearts", "trae", "qoder", "minimax", "monkeycode"}
	for _, r := range must {
		if !IsBuiltin(r) {
			t.Errorf("核心域 %q 不在清单里 —— 面板与选号都会失效", r)
		}
	}
}

// TestIsBuiltinRejectsGarbage 非域值必须被判 false。
//
// 尤其是 openai-compat 的动态实例名（如 "my-gateway"）不能算内置域，
// 否则 realmLocked 会走错分支。
func TestIsBuiltinRejectsGarbage(t *testing.T) {
	for _, r := range []string{"", "cn2", "my-gateway", "openai", "CN", "cn "} {
		if IsBuiltin(r) {
			t.Errorf("IsBuiltin(%q)=true，但它不是内置域", r)
		}
	}
}

// TestLoginSettableIsSubsetOfBuiltin 登录白名单必须是内置域的子集。
//
// 若白名单里出现一个不在 builtin 里的名字，说明有人加域只改了一半 ——
// 那个域能登录却不会被面板/选号认识，是最难查的形态。
func TestLoginSettableIsSubsetOfBuiltin(t *testing.T) {
	for _, r := range loginSettable {
		if !IsBuiltin(r) {
			t.Errorf("loginSettable 含 %q，但它不在 builtin 里 —— 加域只改了一半", r)
		}
	}
}

// TestLoginSettableExcludesCodearts 锁住「codearts 不在登录白名单」这个既有设计。
//
// codearts 走 AK/SK 导入、自己设 realm，不经 SetRealmForLogin。
// 历史上有测试锁这条（TestSetRealmForLoginStillRejectsGarbage 同族），
// 这里在清单层再锁一次 —— 防止有人「顺手统一」两份清单时把它一起放开。
func TestLoginSettableExcludesCodearts(t *testing.T) {
	if IsLoginSettable("codearts") {
		t.Error("codearts 不该在登录白名单里（它走 AK/SK 导入），" +
			"放开会让 SetRealmForLogin 接受一个本该走别的路径的域")
	}
}

// TestAllWithOpenAICompatAppends 动态实例名必须被追加，且不与内置域重复。
func TestAllWithOpenAICompatAppends(t *testing.T) {
	base := len(All())
	got := AllWithOpenAICompat([]string{"my-gateway", "cn", "", "another"})
	// "cn" 已内置、" " 为空 —— 只应新增 2 个
	if len(got) != base+2 {
		t.Errorf("AllWithOpenAICompat 长度=%d，期望 %d（应追加 2 个新实例名）",
			len(got), base+2)
	}
	if !Contains(got, "my-gateway") || !Contains(got, "another") {
		t.Errorf("动态实例名未被追加: %v", got)
	}
	// 内置域不能被重复追加
	n := 0
	for _, r := range got {
		if r == "cn" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("cn 出现了 %d 次，期望 1（动态名单与内置撞名时不该重复）", n)
	}
}