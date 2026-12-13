package server

// openai_domains_points.go 小浣熊 / LobsterAI 的积分缓存与面板读数（3.81）。
//
// ──为什么需要缓存而不是每次现查 ────────────────────────────────────
//
// 账号页每 1.5 秒刷新一次 /admin/accounts。小浣熊的余额要一次 HTTPS 往返
// （还得换业务会话），LobsterAI 的 profile-summary 同理 —— 每 1.5 秒查一遍
// 会把上游打成筛子，而且账号页会明显卡顿。
//
// 所以照 minimax/monkeycode 的既有模式：**签到动作或余额轮询写入缓存，
// 面板读缓存**。TTL 30 分钟，过期就当"没数据"（面板显示「—」而不是编一个 0）。
//
// ──为什么"没数据"必须与"0"区分 ────────────────────────────────────
//
// 0 会被用户读成「额度用完了」。所以用 HasBalance 位区分：
//
//	HasBalance=false → 面板不写字段 → 显示「—」（从未读到）
//	HasBalance=true, Balance=0 → 真的 0（确实用完了）

import "time"

// xhxPointsEntry 小浣熊的积分读数。
//
// 三个数字都来自上游 /points/v1/balance，语义各不相同：
//
//	Available 可用总额（对话就扣这个）
//	Daily     每日签到那部分（**会过期**，所以单列 —— 用户最关心它会不会作废）
//	Reward    奖励/邀请那部分（不易过期）
type xhxPointsEntry struct {
	Available  int
	Daily      int
	Reward     int
	HasBalance bool
	// Claimed 今天是否已签到（来自 setting_info 的 daily_point_claim.status）
	Claimed    bool
	HasClaimed bool
	At         time.Time
}

// lobPointsEntry LobsterAI 的积分读数。
type lobPointsEntry struct {
	Credits    int
	HasBalance bool
	// Claimed 今天是否已签到
	Claimed    bool
	HasClaimed bool
	At         time.Time
}

var (
	// ★3.83：改用 pointsCache 泛型底座。
	// 原先这里有两份逐字相同的 struct{mu, map} + 4 个几乎一样的 Store/Load。
	xhxPointsCache = newPointsCache[xhxPointsEntry]()
	lobPointsCache = newPointsCache[lobPointsEntry]()
)

// xhxPointsStore 写入小浣熊积分读数。
func xhxPointsStore(uid string, avail, daily, reward int) {
	xhxPointsCache.Update(uid, func(e *xhxPointsEntry) bool {
		e.Available, e.Daily, e.Reward = avail, daily, reward
		e.HasBalance = true
		e.At = time.Now()
		return true
	})
}

// xhxClaimedStore 写入「今天是否已签到」。
func xhxClaimedStore(uid string, claimed bool) {
	xhxPointsCache.Update(uid, func(e *xhxPointsEntry) bool {
		e.Claimed = claimed
		e.HasClaimed = true
		e.At = time.Now()
		return true
	})
}

// xhxPointsLoad 读缓存（超过 ttl 视为无数据）。
func xhxPointsLoad(uid string, ttl time.Duration) (xhxPointsEntry, bool) {
	e, ok := xhxPointsCache.Get(uid)
	// 语义保持：过期当无数据（与 minimax/monkeycode 的"过期仍返回"不同，见底座注释）。
	if !ok || !Fresh(e.At, ttl, time.Now()) {
		return xhxPointsEntry{}, false
	}
	return e, true
}

// lobPointsStore 写入 LobsterAI 积分读数。
func lobPointsStore(uid string, credits int) {
	lobPointsCache.Update(uid, func(e *lobPointsEntry) bool {
		e.Credits = credits
		e.HasBalance = true
		e.At = time.Now()
		return true
	})
}

// lobClaimedStore 写入 LobsterAI「今天是否已签到」。
func lobClaimedStore(uid string, claimed bool) {
	lobPointsCache.Update(uid, func(e *lobPointsEntry) bool {
		e.Claimed = claimed
		e.HasClaimed = true
		e.At = time.Now()
		return true
	})
}

// lobPointsLoad 读缓存。
func lobPointsLoad(uid string, ttl time.Duration) (lobPointsEntry, bool) {
	e, ok := lobPointsCache.Get(uid)
	if !ok || !Fresh(e.At, ttl, time.Now()) {
		return lobPointsEntry{}, false
	}
	return e, true
}

// xhxPointsTTL 缓存有效期。
//
// 30 分钟：签到是每天一次的事件，余额变化主要由对话消耗驱动 ——
// 用户手动点「刷新余额」或「签到」时会重写，所以 TTL 不需要太短。
const pointsTTL = 30 * time.Minute