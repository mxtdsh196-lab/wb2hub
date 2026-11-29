package server

// qoder_checkin_unfreeze_test.go 锁定 3.07 修的一处**跨域不一致**：
//
//	qoder 签到成功后只 SetCredits（写积分），不 ReenableIfCredits（解冻）。
//	而 WorkBuddy（scheduler.go:898）与 trae（trae_checkin.go:114）两者都调。
//
// 后果：qoder 账号因「余额耗尽 → CoolHard 冷却」出池后，签到把积分补上了，
// 冷却却不解除 → 该号继续被跳过，直到冷却自然到期（最长数小时），
// 而它此刻已经完全可用。这正是「明明签到了却还是不能用」那类体感。
//
// 本文件不去 mock qoder 上游（那需要整套 COSY 签名），而是锚在
// **Pool 层的行为契约**上：ReenableIfCredits 确实会解冻，SetCredits 不会。
// 这样即使将来有人删掉 qoder_checkin 里那行调用，只要补一条"接线断言"
// 也能发现（见 TestQoderCheckinCallsReenable 的静态检查）。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/pool"
)

// TestReenableIfCreditsUnfreezes 核心契约：积分恢复 → 冷却被解除。
//
// 这是 qoder_checkin 那行调用存在的全部理由。若它不成立，
// 加那行调用也没意义；若它成立而没被调用，账号就白等冷却。
func TestReenableIfCreditsUnfreezes(t *testing.T) {
	p := pool.New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt"})

	// 造一个「余额耗尽 + 硬冷却」的状态。
	p.Cooldown("u1", pool.CoolHard, 2*time.Hour, "credits exhausted")
	st, _ := p.Status("u1")
	if !st.Cooling {
		t.Fatal("前置条件失败：账号应处于冷却")
	}

	p.ReenableIfCredits("u1", 1000) // 积分恢复
	st, _ = p.Status("u1")
	if st.Cooling {
		t.Error("ReenableIfCredits 应解除冷却（余额耗尽号的经典自愈路径）")
	}
	if st.Credits != 1000 {
		t.Errorf("积分应写回 1000，实际 %d", st.Credits)
	}
}

// TestSetCreditsAloneDoesNotUnfreeze 反向锚点：只 SetCredits 不会解冻。
//
// 这条证明「少调 ReenableIfCredits」是真的有后果，而不是无所谓的重复调用。
// 没有它，上面那条测试可能因为「冷却本来就会自己过期」而失去意义。
func TestSetCreditsAloneDoesNotUnfreeze(t *testing.T) {
	p := pool.New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt"})
	p.Cooldown("u1", pool.CoolHard, 2*time.Hour, "credits exhausted")

	p.SetCredits("u1", 1000) // 只写积分，与修复前的 qoder_checkin 一致
	st, _ := p.Status("u1")
	if !st.Cooling {
		t.Fatal("SetCredits 不该解除冷却——若这里通过了，说明两条路径等价，" +
			"那 qoder 那处修复就没有必要，需重新确认")
	}
	if st.Credits != 1000 {
		t.Errorf("积分仍应写回，实际 %d", st.Credits)
	}
}

// TestReenableIfCreditsSkipsDisabled 未恢复积分（remain<=0）时不碰冷却。
func TestReenableIfCreditsSkipsDisabled(t *testing.T) {
	p := pool.New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt"})
	p.Cooldown("u1", pool.CoolHard, 2*time.Hour, "credits exhausted")

	p.ReenableIfCredits("u1", 0) // 没积分恢复
	st, _ := p.Status("u1")
	if !st.Cooling {
		t.Error("remain=0 时不该解冻（没有恢复依据）")
	}
}

// TestQoderCheckinCallsReenable 接线断言：qoder_checkin.go 必须调用 ReenableIfCredits。
//
// ★ 为什么用静态检查而不是跑一遍签到：完整跑 QoderCheckinOne 需要
// 真实 COSY 签名头与上游响应，代价远大于收益。而这里要防的回归非常具体——
// 「有人把那一行删了」或「有人加了新的积分回写路径忘了解冻」。
// 静态断言能精准抓住这两种。
func TestQoderCheckinCallsReenable(t *testing.T) {
	const fp = "qoder_checkin.go"
	raw, err := os.ReadFile(fp)
	if err != nil {
		// 测试工作目录是包目录，正常情况能读到。
		t.Fatalf("读取 %s 失败: %v", fp, err)
	}
	src := string(raw)

	if !strings.Contains(src, "ReenableIfCredits") {
		t.Fatal("qoder_checkin.go 未调用 ReenableIfCredits —— 积分恢复后账号不会解冻，" +
			"与 WorkBuddy/trae 不一致（这正是 3.07 修的那个缺陷）")
	}

	// 每一处 SetCredits 附近都应同时有 ReenableIfCredits（同一"积分回写"语义）。
	// queryBalance（只读观测）是例外：它不该改冷却，所以排除。
	lines := strings.Split(src, "\n")
	for i, ln := range lines {
		if !strings.Contains(ln, "SetCredentials") && !strings.Contains(ln, "SetCredits(") {
			continue
		}
		// 取上下文 ±6 行判断是否属于"只读观测"或"有解冻"。
		lo, hi := i-6, i+6
		if lo < 0 {
			lo = 0
		}
		if hi > len(lines) {
			hi = len(lines)
		}
		ctx := strings.Join(lines[lo:hi], "\n")
		if strings.Contains(ctx, "ReenableIfCredits") {
			continue // 有解冻，OK
		}
		// 只读观测（查余额）允许只写积分：它以 balance/额度 语义出现。
		if strings.Contains(ctx, "balance") || strings.Contains(ctx, "Remaining") ||
			strings.Contains(ctx, "HasQuota") {
			continue
		}
		t.Errorf("第 %d 行 SetCredits 附近没有 ReenableIfCredits（也不是只读余额查询）：\n\t%s",
			i+1, strings.TrimSpace(ln))
	}
	_ = filepath.Join // 保留 import 以便后续扩展路径断言
}
