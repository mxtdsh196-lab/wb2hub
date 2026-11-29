package pool

import (
	"testing"

	"workbuddy2api/internal/auth"
)

// mkTrae 造一个 trae 域账号。realm 是 auth 的私有字段，
// 只能通过 SetRealmForLogin 设置（跨包不暴露 setter，这是有意的封装）。
func mkTrae(uid, nick string) *auth.Auth {
	a := &auth.Auth{UID: uid, Nickname: nick, AccessToken: "at"}
	a.SetRealmForLogin("trae")
	return a
}

// TestSetCreditsWithLimitStoresBoth 余额与总额必须成对写入。
//
// 为什么重要（3.34）：trae 的额度条一直画不出百分比，根因是只存了余额、
// 把 credits_limit 丢了。如果这个函数只写一半，面板就还是空白。
func TestSetCreditsWithLimitStoresBoth(t *testing.T) {
	p := New("")
	a := mkTrae("u1", "n1")
	p.Add(a)

	p.SetCreditsWithLimit("u1", 1899, 4000)

	st, ok := p.Status("u1")
	if !ok {
		t.Fatal("账号应存在")
	}
	if st.Credits != 1899 {
		t.Fatalf("credits = %d，应为 1899", st.Credits)
	}
	if st.CreditsLimit != 4000 {
		t.Fatalf("credits_limit = %d，应为 4000", st.CreditsLimit)
	}
}

// TestSetCreditsWithLimitClamps 越界必须钳住。
//
// 上游活动赠送/分桶异常时可能 credits > limit，此时若原样保留，
// 面板会画出 >100% 的进度条（用户看到"用了 130%"会以为出 bug）。
func TestSetCreditsWithLimitClamps(t *testing.T) {
	p := New("")
	p.Add(mkTrae("u2", ""))

	p.SetCreditsWithLimit("u2", 5000, 4000)

	st, _ := p.Status("u2")
	if st.CreditsLimit < st.Credits {
		t.Fatalf("limit(%d) 小于 credits(%d)，应被抬平", st.CreditsLimit, st.Credits)
	}
}

// TestSetCreditsWithLimitZeroClears 上游不给 limit 时必须清空旧值。
//
// 场景：一个号从付费降到免费。若保留旧 limit，面板会拿陈旧分母画百分比，
// 显示一个永远填不满的条 —— 比不显示更误导。
func TestSetCreditsWithLimitZeroClears(t *testing.T) {
	p := New("")
	p.Add(mkTrae("u3", ""))

	p.SetCreditsWithLimit("u3", 100, 4000)
	p.SetCreditsWithLimit("u3", 0, 0)

	st, _ := p.Status("u3")
	if st.CreditsLimit != 0 {
		t.Fatalf("credits_limit = %d，上游不给时应清零", st.CreditsLimit)
	}
}

// TestTraeUnitIsCredit trae 的计量单位必须是 credit。
//
// 回归锚：曾经是 UnitRequest，而 DefaultLimitForRealm 对 UnitRequest
// 返回 0 → 额度条永远空白，把"能显示的真实积分"丢了。
func TestTraeUnitIsCredit(t *testing.T) {
	if got := UnitForRealm("trae"); got != UnitCredit {
		t.Fatalf("trae unit = %v，应为 UnitCredit", got)
	}
	// qoder 仍是 UnitNone：上游不给积分余额，不能编。
	if got := UnitForRealm("qoder"); got != UnitNone {
		t.Fatalf("qoder unit = %v，应为 UnitNone", got)
	}
}