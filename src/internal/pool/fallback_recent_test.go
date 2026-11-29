package pool

import (
	"testing"
	"time"

	"workbuddy2api/internal/auth"
)

// TestFallbackPrefersRecentSuccess 全冷却兜底应优先选「最近成功过」的号，
// 而不是「冷却最早到期」的号。
//
// 动机（线上问题）：原实现 pickEarliestExpiryLocked 按 expiry 升序取最早到期的
// 账号。软冷却时长一致时，最早到期的恰恰就是**最早被冷却的那个**——也就是刚失败
// 的那个。于是兜底每轮都把它选回来，再失败、再冷却、到期又被选回，形成
// 「反复选中失败号 → 反复 401」的恶性循环，同时持续加剧上游风控。
//
// 新口径：expiry 只作为「是否可用」的门槛（已到期的不选），排序改为
// lastSuccess 降序——最近成功过的号优先。从未成功过的号（零值）排最后。
func TestFallbackPrefersRecentSuccess(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "stale"})
	p.Add(&auth.Auth{UID: "fresh"})

	// stale 最近成功在很久以前；fresh 刚刚成功过。
	p.NoteSuccess("stale")
	p.NoteSuccess("fresh")
	// 把 stale 的 lastSuccess 人为推早（模拟「很久没成功」）。
	p.mu.Lock()
	p.byUID["stale"].lastSuccess = time.Now().Add(-6 * time.Hour)
	p.mu.Unlock()

	// 两者都软冷却。stale 冷却更早到期（expiry 更早），fresh 更晚——
	// 旧实现会选 stale，新实现必须选 fresh。
	p.Cooldown("stale", CoolSoft, 30*time.Minute, "x")
	p.Cooldown("fresh", CoolSoft, 2*time.Hour, "x")

	got := p.Pick("")
	if got == nil || got.UID != "fresh" {
		t.Fatalf("fallback should prefer most-recent-success (fresh), got %+v", got)
	}
}

// TestFallbackNeverSucceededGoesLast 从未成功过的号应排在成功过的号之后。
//
// 场景：一个刚加进来就 401 的新号（lastSuccess 为零值）与一个曾经成功、
// 现已冷却的号并存。后者已被证明可用，应优先兜底。
func TestFallbackNeverSucceededGoesLast(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "never"})
	p.Add(&auth.Auth{UID: "proven"})
	p.NoteSuccess("proven")
	// never 从未 NoteSuccess，lastSuccess 保持零值。

	// never 冷却更早到期（旧实现会选它）。
	p.Cooldown("never", CoolSoft, 10*time.Minute, "x")
	p.Cooldown("proven", CoolSoft, 3*time.Hour, "x")

	got := p.Pick("")
	if got == nil || got.UID != "proven" {
		t.Fatalf("fallback should prefer proven account over never-succeeded, got %+v", got)
	}
}

// TestFallbackStillRequiresCooldownExpiry 兜底不得选入「尚未到期」的 hard 冷却号——
// 排序口径的改动不能放松可用性门槛（余额耗尽号调了必 402）。
//
// 这里构造：唯一的 recentSuccess 号处于未到期的 CoolHard，
// 另一个成功更早的号处于已到期的 CoolSoft。应选后者，绝不能选 hard 号。
func TestFallbackStillRequiresCooldownExpiry(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "hardRecent"})
	p.Add(&auth.Auth{UID: "softOlder"})

	p.NoteSuccess("hardRecent")
	p.NoteSuccess("softOlder")
	p.mu.Lock()
	// softOlder 成功更早 → 按新排序它在 hardRecent 之后，
	// 但 hardRecent 不可用，故仍须选 softOlder。
	p.byUID["softOlder"].lastSuccess = time.Now().Add(-2 * time.Hour)
	p.mu.Unlock()

	p.Cooldown("hardRecent", CoolHard, time.Hour, "余额不足")
	p.Cooldown("softOlder", CoolSoft, time.Hour, "x")

	got := p.Pick("")
	if got == nil || got.UID != "softOlder" {
		t.Fatalf("fallback must skip unexpired hard cooldown even if recently successful, got %+v", got)
	}
}
