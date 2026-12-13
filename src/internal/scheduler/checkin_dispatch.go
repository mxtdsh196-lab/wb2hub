package scheduler

// checkin_dispatch.go签到分派的**守卫**（3.80）。
//
// ──它防的是什么 ────────────────────────────────────────────────────
//
// CheckinAll里每个非 WorkBuddy域都要有自己的分派分支（minimax /
// monkeycode / xiaohuanxiong / lobsterai / trae / qoder）。**加域时忘了加分派**
//的后果非常隐蔽：
//
//新域账号带着 refreshToken通过「no credentials」判据 →继续往下走到
// WorkBuddy那条链 →打 daily-checkin到错误的上游 →必然401 →
//喂连败计数 →几次之后账号被判死。
//
//也就是说「漏加分派」不会报错，只会让新域账号**慢慢消失**。这比面板少显示
//一个域严重得多。
//
// ──两道防线 ────────────────────────────────────────────────────────
//
//1. **运行期兜底**：CheckinAll在进入 WorkBuddy链之前问 CheckinDispatchKnown，
//不认识的域直接 skip + WARN，绝不把请求打到错误的上游。
//2. **测试期强制**：checkin_dispatch_test.go遍历 realm.All()，断言每个内置域
//都被本文件认知 ——加域忘了改这里，go test立刻红。
//
//两道一起用：测试保证不会忘，兜底保证即使忘了也不会误伤账号。

import "workbuddy2api/internal/realm"

// checkinKind一个域该走哪条签到链。
//
//返回 "workbuddy"表示走主链（只有 cn / global是这样）。
//返回空串表示**这个域没有签到实现** ——调用方必须 skip。
func checkinKind(r string) string {
	switch r {
	case "cn", "global":
		return "workbuddy"
	case "minimax":
		return "minimax"
	case "monkeycode", "monkeycode-intl":
		return "monkeycode"
	case "xiaohuanxiong":
		return "xiaohuanxiong"
	case "lobsterai":
		return "lobsterai"
	case "trae":
		return "trae"
	case "qoder", "qoder-intl":
		return "qoder"
	case "codearts":
		return "codearts-external"
	}
	return ""
}

// CheckinDispatchKnown报告该域是否已被签到分派认知。
func CheckinDispatchKnown(r string) bool {
	return checkinKind(r) != ""
}

// AllCheckinRealmsCovered报告「realm包里每个内置域都被签到分派认知」。
//
//返回未覆盖的域名列表（空 =全覆盖）。测试用它做穷举。
func AllCheckinRealmsCovered() []string {
	var missing []string
	for _, r := range realm.All() {
		if !CheckinDispatchKnown(r) {
			missing = append(missing, r)
		}
	}
	return missing
}