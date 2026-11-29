package pool

import (
	"testing"
	"time"

	"workbuddy2api/internal/auth"
)

// TestClearCoolingAndDegradeClearsDegrade 是本次新增功能的**主锚点**。
//
// 背景（用户实测）：面板上 4 个号显示"冷却类型 degrade / 原因 consecutive failures /
// 冷却 9 分 42 秒"，而既有的 ClearCooldown **清不掉它** —— 降权（degradeUntil）
// 不属冷却域，entry 里它是与 until/breakerUntil 并列的独立截止。
// 用户唯一的选项是干等 10 分钟，而降权成因常是一次性网络故障（切网 → DNS 全超时）。
func TestClearCoolingAndDegradeClearsDegrade(t *testing.T) {
	p := New("")
	p.SetDegrade(2, 10*time.Minute, time.Hour) // 连败 2 次即降权
	p.Add(&auth.Auth{UID: "u1"})

	// 喂满连败 → 触发降权。
	p.NoteFailures("u1")
	p.NoteFailures("u1")

	st, _ := p.Status("u1")
	if !st.Cooling {
		t.Fatalf("前置条件不成立：喂满连败后应处于降权冷却，实际 cooling=false")
	}

	// ★ 关键断言：旧的 ClearCooldown **不能**清掉它（这是缺陷的形态）。
	p.ClearCooldown("u1")
	if st2, _ := p.Status("u1"); !st2.Cooling {
		t.Skip("ClearCooldown 现在能清降权了？——若如此，本用例的前提已变，需复核设计意图")
	}

	// 新入口必须能清掉。
	if !p.ClearCoolingAndDegrade("u1") {
		t.Fatal("ClearCoolingAndDegrade 应返回 true（账号存在）")
	}
	st3, _ := p.Status("u1")
	if st3.Cooling {
		t.Fatalf("清除后仍在冷却：kind=%s reason=%s —— 降权域未被清掉",
			st3.CoolKind, st3.Reason)
	}
	// 连败计数也要归零，否则下一次失败立刻又降权。
	if st3.ConsecutiveFails != 0 {
		t.Fatalf("consecutive_fails=%d，期望 0（否则下次失败立刻再降权）", st3.ConsecutiveFails)
	}
}

// TestClearCoolingAndDegradeKeepsRealFaults 是**反向保护**：
// 清理只能覆盖"可自愈的临时不可用"，绝不能顺手洗掉真实故障的观测。
//
// 这条纪律在 ClearCooldown 的头注里写得很清楚（"少一个维度被顺手清掉，
// 就少一处自愈把真实故障藏起来"），新增的清理入口必须守同一条线。
func TestClearCoolingAndDegradeKeepsRealFaults(t *testing.T) {
	p := New("")
	// 熔断阈值拉高到 10：喂 3 次失败时计数不会达阈清零，breaker_fails 能稳定读到非零值。
	// （默认阈值 3 会让第 3 次达阈即清零并转成 breaker_until，拿它当前置条件不稳。）
	p.SetBreaker(10, 10*time.Minute, time.Hour)
	p.Add(&auth.Auth{UID: "u1"})

	// 真实故障观测：熔断计数 + 系统禁用 + sessionDead 计数。
	p.NoteError("u1")
	p.NoteError("u1")
	p.NoteError("u1")
	p.Disable("u1", "test disable")
	p.NoteSessionDead("u1")

	before, _ := p.Status("u1")
	if before.BreakerFails == 0 {
		t.Fatalf("前置条件不成立：应有熔断计数，实际 %d", before.BreakerFails)
	}
	if before.ErrTotal == 0 {
		t.Fatalf("前置条件不成立：应有累计错误，实际 %d", before.ErrTotal)
	}

	p.ClearCoolingAndDegrade("u1")

	after, _ := p.Status("u1")
	// ★ 这一条是反向注入 B 逼出来的：最初只断言了 err_total，于是"顺手把
	// breakerFails 清零"的注入照样绿 —— 测试实际上没覆盖到熔断器。
	if after.BreakerFails != before.BreakerFails {
		t.Errorf("熔断计数被清掉了：%d → %d —— 清理不得洗掉真实故障观测",
			before.BreakerFails, after.BreakerFails)
	}
	if after.ErrTotal != before.ErrTotal {
		t.Errorf("累计错误被清掉了：%d → %d —— 清理不得洗掉真实故障观测",
			before.ErrTotal, after.ErrTotal)
	}
	if !after.Disabled {
		t.Error("disabled 被清掉了 —— 禁用是比冷却更强的终态，只能由 revive 清")
	}
}

// TestClearCooldownAllClearsEveryAccount 锁住"一键清全部"：
// 切网/断网会让多个号同时中招，逐个点太慢。
func TestClearCooldownAllClearsEveryAccount(t *testing.T) {
	p := New("")
	p.SetDegrade(1, 10*time.Minute, time.Hour) // 1 次失败即降权，便于构造
	for _, uid := range []string{"a", "b", "c"} {
		p.Add(&auth.Auth{UID: uid})
		p.NoteFailures(uid)
	}
	for _, uid := range []string{"a", "b", "c"} {
		if st, _ := p.Status(uid); !st.Cooling {
			t.Fatalf("前置条件不成立：%s 应在降权中", uid)
		}
	}

	if n := p.ClearCooldownAll(); n != 3 {
		t.Fatalf("ClearCooldownAll 返回 %d，期望 3（全部账号数）", n)
	}
	for _, uid := range []string{"a", "b", "c"} {
		if st, _ := p.Status(uid); st.Cooling {
			t.Errorf("%s 清除后仍在冷却（kind=%s）", uid, st.CoolKind)
		}
	}
}

// TestClearCoolingAndDegradeUnknownUID 未知 uid 返回 false（与 ClearCooldown 同口径）。
func TestClearCoolingAndDegradeUnknownUID(t *testing.T) {
	p := New("")
	if p.ClearCoolingAndDegrade("nope") {
		t.Fatal("未知 uid 应返回 false")
	}
	if n := p.ClearCooldownAll(); n != 0 {
		t.Fatalf("空池 ClearCooldownAll=%d，期望 0", n)
	}
}