package server

// monkeycode_points.go MonkeyCode 余额的进程内缓存。
//
// ──为什么需要（与 minimax_points.go 同因）──────────────────────────
//
// 面板账号卡片要显示「还剩多少积分」，而这个数只在 /wallet（打上游）。
// 若卡片必须等余额轮询刷到才显示，会出现：monkeycode 的号排在列表末尾，
// 一轮串行要几分钟，期间卡片一直是「—」—— 看起来像「余额没做」。
//
// 所以：余额/签到任一动作读到钱包就顺手存一份，/status 直接从缓存带出
// `signin_balance`，卡片首屏就有数字。
//
// ──为什么不永久缓存 ───────────────────────────────────────────────
//
// 余额会随使用变化，缓存要有 TTL；但**过期不清零** —— 过期只表示"这个数
// 可能旧了"，仍然显示（清成 0 会被读成"额度用完了"，那是个很重的结论）。

import (
	"sync"
	"time"
)

type mcBalanceEntry struct {
	// Balance 积分余额（已从上游的 0.001 单位换算成积分）。
	Balance float64
	// Claimed 今天是否已签到（来自 checkin/status，读不到时不改）。
	Claimed    bool
	HasClaimed bool
	HasBalance bool
	At         time.Time
}

var mcBalanceCache = struct {
	mu sync.Mutex
	m  map[string]mcBalanceEntry
}{m: make(map[string]mcBalanceEntry)}

// monkeycodeBalanceStore 记录某账号的余额（积分）。
func monkeycodeBalanceStore(uid string, balance float64) {
	if uid == "" {
		return
	}
	mcBalanceCache.mu.Lock()
	e := mcBalanceCache.m[uid]
	e.Balance = balance
	e.HasBalance = true
	e.At = time.Now()
	mcBalanceCache.m[uid] = e
	mcBalanceCache.mu.Unlock()
}

// monkeycodeClaimedStore 记录某账号今天是否已签到。
func monkeycodeClaimedStore(uid string, claimed bool) {
	if uid == "" {
		return
	}
	mcBalanceCache.mu.Lock()
	e := mcBalanceCache.m[uid]
	e.Claimed = claimed
	e.HasClaimed = true
	e.At = time.Now()
	mcBalanceCache.m[uid] = e
	mcBalanceCache.mu.Unlock()
}

// monkeycodeBalanceLoad 取快照；过期仍返回（只是 fresh=false）。
func monkeycodeBalanceLoad(uid string, ttl time.Duration) (mcBalanceEntry, bool, bool) {
	mcBalanceCache.mu.Lock()
	e, has := mcBalanceCache.m[uid]
	mcBalanceCache.mu.Unlock()
	if !has {
		return mcBalanceEntry{}, false, false
	}
	fresh := ttl <= 0 || time.Since(e.At) <= ttl
	return e, true, fresh
}