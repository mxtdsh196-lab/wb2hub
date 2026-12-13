package scheduler

// checkin_dispatch_test.go 签到分派的穷举守卫（3.80）。
//
// ──它防的是什么 ────────────────────────────────────────────────────
//
// CheckinAll 里每个非 WorkBuddy 域都要有自己的分派分支。**加域时忘加分派**
// 的后果比面板少一格严重得多：新域账号带着 refreshToken 通过「no credentials」
// 判据 → 落进 WorkBuddy 那条链 → 打 daily-checkin 到错误上游 → 401 →
// 喂连败计数 → 几次之后账号被判死。
//
// 也就是说「漏加分派」不报错，只会让新域账号**慢慢消失**。
//
// 本用例遍历 realm.All()，断言每个内置域都被 checkinKind 认知。

import (
	"testing"

	"workbuddy2api/internal/realm"
)

// TestAllRealmsHaveCheckinDispatch 每个内置域都必须有签到分派（或显式声明没有）。
//
// 「显式声明没有」也算通过 —— 比如 codearts 返回 "codearts-external"，
// 表示它有自己的签到入口、CheckinAll 不代跑。关键是**不能返回空**，
// 因为空会被 CheckinAll 当成「未知域」跳过并打 WARN。
func TestAllRealmsHaveCheckinDispatch(t *testing.T) {
	missing := AllCheckinRealmsCovered()
	if len(missing) > 0 {
		t.Errorf("这些域没有签到分派：%v\n"+
			"加域时请在 scheduler.checkin_dispatch.go 的 checkinKind 里补一条；"+
			"否则它们的账号会落进 WorkBuddy 链、被 401 喂成连败后判死", missing)
	}
}

// TestUnknownRealmNotDispatched 未知域必须返回「不认识」。
func TestUnknownRealmNotDispatched(t *testing.T) {
	for _, r := range []string{"", "my-gateway", "cn2", "unknown"} {
		if CheckinDispatchKnown(r) {
			t.Errorf("CheckinDispatchKnown(%q)=true —— 未知域会被放进 WorkBuddy 链", r)
		}
	}
}

// TestWorkbuddyKindOnlyForCnGlobal 只有 cn/global 走 WorkBuddy 主链。
//
// ★这是最关键的断言：万一某个非 WorkBuddy 域被误标成 "workbuddy"，
// CheckinAll 就会真的把它的凭据打到 workbuddy 上游 —— 一次 401，
// 而且会喂连败。
func TestWorkbuddyKindOnlyForCnGlobal(t *testing.T) {
	for _, r := range realm.All() {
		k := checkinKind(r)
		if k == "workbuddy" && r != "cn" && r != "global" {
			t.Errorf("域 %q 被标成走 WorkBuddy 主链 —— 它的凭据会被打到 workbuddy 上游并 401", r)
		}
	}
	for _, r := range []string{"cn", "global"} {
		if checkinKind(r) != "workbuddy" {
			t.Errorf("域 %q 的 kind=%q，期望 workbuddy（它是 WorkBuddy 双域）",
				r, checkinKind(r))
		}
	}
}

// TestEachKindDistinct 除同产品双站外，每个 kind 只对应一个域。
//
// 若两个不相关的域共享同一个 kind，说明有人复制粘贴时忘了改名 ——
// 那会让 A 域走 B 域的签到实现。
func TestEachKindDistinct(t *testing.T) {
	allowedPairs := map[string]string{
		"monkeycode-intl": "monkeycode",
		"qoder-intl":      "qoder",
		"global":          "cn",
	}
	seen := map[string]string{}
	for _, r := range realm.All() {
		k := checkinKind(r)
		if k == "" {
			continue
		}
		prev, ok := seen[k]
		if !ok {
			seen[k] = r
			continue
		}
		if allowedPairs[r] == prev || allowedPairs[prev] == r {
			continue
		}
		t.Errorf("域 %q 与 %q 共用 kind=%q —— 检查是不是复制粘贴忘了改名",
			r, prev, k)
	}
}