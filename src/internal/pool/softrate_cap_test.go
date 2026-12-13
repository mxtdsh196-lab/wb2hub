package pool

import (
	"testing"
	"time"
	"workbuddy2api/internal/auth"
)

// TestSoftRateCapUsesInjectedMax验证注入的 softRateMax 真正生效。
//
// 这是 3.87 的核心回归点：3.78 改了常量但 config 默认值还是 2h，
// 运行时注入覆盖常量 → 24h 改造静默失效。
func TestSoftRateCapUsesInjectedMax(t *testing.T) {
	p := New("")
	p.SetSoftRateMax(24 * time.Hour)
	a := &auth.Auth{UID: "u1"}
	p.Add(a)

	now := time.Now()
	// 构造一个「明日 00:00」量级的重置时间（约 10 小时后）
	resetAt := now.Add(10 * time.Hour)
	p.CooldownSoftRate("u1", 600*time.Second, resetAt, "test")

	e := p.byUID["u1"]
	got := time.Until(e.until)
	if got < 9*time.Hour {
		t.Errorf("10h 的重置被截成 %v —— 说明封顶还是 2h", got)
	}
}

// TestSoftRateCapStillCapsAt24h超过 24h 的重置仍要截断。
func TestSoftRateCapStillCapsAt24h(t *testing.T) {
	p := New("")
	p.SetSoftRateMax(24 * time.Hour)
	p.Add(&auth.Auth{UID: "u2"})

	now := time.Now()
	p.CooldownSoftRate("u2", 600*time.Second, now.Add(72*time.Hour), "test")

	e := p.byUID["u2"]
	got := time.Until(e.until)
	if got > 25*time.Hour {
		t.Errorf("72h 的重置应被截到 24h，实际 %v", got)
	}
	if got < 23*time.Hour {
		t.Errorf("截断后应接近 24h，实际 %v", got)
	}
}
