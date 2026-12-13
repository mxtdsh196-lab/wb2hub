package server

// checkin_dispatch_guard_test.go 单号签到分派的穷举守卫（3.81）。
//
// ──它防的是什么 ────────────────────────────────────────────────────
//
// 面板每个账号卡片里有个「签到」按钮，走 adminAccountCheckin，里面是一串
// realm 分派。**加域时忘了加分派**的后果：点那个域的签到按钮只会得到
// 一句「该账号属于 xxx 域，单号签到请用对应的域入口」——而那个「域入口」
// 根本不存在，等于按钮是死的。
//
// 3.80 加小浣熊/LobsterAI 时就是这样漏的（第 7 次）。3.80 的守卫测试只覆盖了
// resolveModel / realmTotals / servable / 调度器签到，**没覆盖单号签到分派**，
// 所以漏了也没红。本文件补上这一格。

import (
	"testing"

	"workbuddy2api/internal/realm"
)

// TestCheckinDispatchCoversAllRealms 每个非 WorkBuddy 内置域都必须有单号签到分派。
//
// cn/global 走 WorkBuddy 主链（checkinDispatchFor 返回 false 是**正确**行为），
// 其余域必须有实现。
//
// TestCheckinDispatchCoversAllRealms 每个内置域都必须被单号签到分派认知。
//
// cn/global 走 WorkBuddy 主链（checkinDispatchFor 返回 false 是**正确**行为），
// 其余域必须有实现 —— 包括 codearts，它的"实现"是**显式拒绝**
// （返回 400 而不是掉进主链）。
func TestCheckinDispatchCoversAllRealms(t *testing.T) {
	// 只有这两个域允许"返回 false 落到主链"，因为主链就是给它们用的。
	workbuddyRealms := map[string]string{
		"cn":     "WorkBuddy 国内站，走主链",
		"global": "WorkBuddy 国际站，走主链",
	}
	for _, r := range realm.All() {
		if reason, ok := workbuddyRealms[r]; ok {
			if CheckinDispatchRealmKnown(r) {
				t.Errorf("域 %q 在 WorkBuddy 主链清单里（%s），但它同时出现在特殊分派中", r, reason)
			}
			continue
		}
		if !CheckinDispatchRealmKnown(r) {
			t.Errorf("域 %q 没有单号签到分派 —— "+
				"面板上点它的「签到」按钮会得到「该域不支持」，而账号其实是好的。\n"+
				"修法：在 admin_ops.go 的 checkinDispatchFor 里加一个 case"+
				"（若该域不该签到，也要加一个**显式拒绝**的 case，不能靠落到主链），"+
				"并同步更新 CheckinDispatchRealmKnown", r)
		}
	}
}

// TestCheckinDispatchRejectsUnknown 未知域必须不被认知。
//
// 守住「分派表真的是白名单」：若它对任意字符串都返回 true，
// checkinDispatchFor 的行为就成了黑盒，测试也就失去意义。
func TestCheckinDispatchRejectsUnknown(t *testing.T) {
	for _, r := range []string{"", "my-gateway", "cn2", "openai", "unknown"} {
		if CheckinDispatchRealmKnown(r) {
			t.Errorf("CheckinDispatchRealmKnown(%q)=true —— 未知域被当成有签到实现", r)
		}
	}
}

// TestCheckinDispatchIncludesNewRealms 两个 3.77 新增域必须在内。
//
// 这条是「点名」的回归锁：3.80/3.81 这两轮修的就是它们，
// 任何人以后重构分派时不该再把它们漏掉。
func TestCheckinDispatchIncludesNewRealms(t *testing.T) {
	for _, r := range []string{"xiaohuanxiong", "lobsterai"} {
		if !CheckinDispatchRealmKnown(r) {
			t.Errorf("域 %q 缺少单号签到分派 —— 这是 3.77 新增域的回归", r)
		}
	}
}