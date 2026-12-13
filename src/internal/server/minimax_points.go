package server

// minimax_points.go MiniMax「今日签到积分」的进程内缓存。
//
// ──为什么需要它 ────────────────────────────────────────────────────
//
//面板账号卡片要显示的是「今日签到积分」，而这个数只在**签到面板**里
//（GET /signin/status）。如果卡片必须等余额轮询刷到才显示，就会出现用户
//看到的那个现象：MiniMax的号排在列表最后，16个号串行刷一轮要好几分钟，
//期间卡片一直是「—」——看起来像"刷新没用"。
//
//所以：签到/余额任一动作读到面板后**顺手存一份**，/status直接从缓存带出
//`signin_points`。卡片首屏就有数字，点刷新只是一个额外确认。
//
// ──为什么不做"永久缓存"────────────────────────────────────────────
//
//积分按天重置，缓存必须有过期时间；但过期后**不能**把数字清成0或"—"
//（那会让人以为积分没了）。过期只表示"这个数可能旧了"，卡片照旧显示，
//下一次签到/余额会刷新它。30分钟的 TTL远大于每日一次的变化频率。

import (
	"encoding/json"
	"sync"
	"time"
)

// minimaxPointsEntry一次签到面板读数 +积分余额。
type minimaxPointsEntry struct {
	// Points今日那格的积分（当天领到多少）。
	Points int
	// Earned本周已领合计（7天面板里 status==3的那几天之和）。
	// **不是余额**：用掉的积分不在里面。
	Earned int
	// Balance积分总余额（op_credit_summary.total_remaining_amount）。
	// HasBalance=false时不能用0兜底——0意味着"额度用完了"，那是个很重的结论。
	Balance    float64
	HasBalance bool
	DayNo      int
	Claimed    bool
	At         time.Time
}

var minimaxPointsCache = struct {
	mu sync.Mutex
	m  map[string]minimaxPointsEntry
}{m: make(map[string]minimaxPointsEntry)}

// minimaxPointsStore记录某账号的最新签到积分。
func minimaxPointsStore(uid string, points, earned, dayNo int, claimed bool) {
	if uid == "" {
		return
	}
	minimaxPointsCache.mu.Lock()
	minimaxPointsCache.m[uid] = minimaxPointsEntry{
		Points: points, Earned: earned, DayNo: dayNo, Claimed: claimed, At: time.Now(),
	}
	minimaxPointsCache.mu.Unlock()
}

// minimaxPointsLoad取某账号的签到积分快照。
//
// ttl只用于判断"是否足够新"（调用方决定要不要因此跳过上游请求）；
// **过期不清零**：过期条目仍然返回，只是 ok=false。
func minimaxPointsLoad(uid string, ttl time.Duration) (minimaxPointsEntry, bool, bool) {
	minimaxPointsCache.mu.Lock()
	e, has := minimaxPointsCache.m[uid]
	minimaxPointsCache.mu.Unlock()
	if !has {
		return minimaxPointsEntry{}, false, false
	}
	fresh := ttl <= 0 || time.Since(e.At) <= ttl
	return e, true, fresh
}

// accountsWithSigninPoints把池快照转成 map列表，并给 minimax账号补上
// signin_points / signin_day_no / signin_claimed_today（来自上面的缓存）。
//
// 为什么走一次 JSON往返而不是改 pool.Status加字段：这两个字段只服务
// 面板展示、且只有 minimax一个域用得上；加到 pool的核心状态结构里会让
// 持久化/导出/测试都得跟着改，收益不匹配。16个账号的序列化开销可忽略。
//
// 缓存缺失（从没签到/刷过余额）时不写任何字段 ——面板显示「—」，
// 而不是编一个0（0会被读成"额度用完了"）。
func (h *Handler) accountsWithSigninPoints() any {
	list := h.cfg.Pool.List()
	raw, err := json.Marshal(list)
	if err != nil {
		return list
	}
	var out []map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return list
	}
	for _, m := range out {
		uid, _ := m["uid"].(string)
		if uid == "" {
			continue
		}
		realm, _ := m["realm"].(string)
		switch realm {
		case "minimax":
			e, has, _ := minimaxPointsLoad(uid, 30*time.Minute)
			if !has {
				continue
			}
			m["signin_points"] = e.Points
			if e.HasBalance {
				m["signin_balance"] = e.Balance
			}
			m["signin_day_no"] = e.DayNo
			m["signin_claimed_today"] = e.Claimed
		case "xiaohuanxiong":
			// ★3.81：小浣熊是积分制（对话按 token 扣分），余额是用户唯一
			// 能判断「这个号还能不能用」的依据，必须透出。
			// daily/reward 分开给 —— 每日那部分会过期，用户最关心它。
			if e, has := xhxPointsLoad(uid, pointsTTL); has {
				if e.HasBalance {
					m["signin_balance"] = e.Available
					m["signin_daily"] = e.Daily
					m["signin_reward"] = e.Reward
				}
				if e.HasClaimed {
					m["signin_claimed_today"] = e.Claimed
				}
			}
		case "lobsterai":
			if e, has := lobPointsLoad(uid, pointsTTL); has {
				if e.HasBalance {
					m["signin_balance"] = e.Credits
				}
				if e.HasClaimed {
					m["signin_claimed_today"] = e.Claimed
				}
			}
		case "monkeycode", "monkeycode-intl":
			// 3.45：本域没有“今日签到积分”这一说 —— 卡片要的是**积分余额**（/wallet）。
			// 缓存由余额接口 / 签到动作写入；从没读过的号不写字段，面板显示「—」，
			// 而不是编一个 0（0 会被读成“额度用完了”）。
			e, has, _ := monkeycodeBalanceLoad(uid, 30*time.Minute)
			if !has {
				continue
			}
			if e.HasBalance {
				m["signin_balance"] = e.Balance
			}
			if e.HasClaimed {
				m["signin_claimed_today"] = e.Claimed
			}
		}
	}
	return out
}

// minimaxBalanceStore 记录账号积分总余额（与签到面板读数合并到同一条）。
func minimaxBalanceStore(uid string, balance float64) {
	if uid == "" {
		return
	}
	minimaxPointsCache.mu.Lock()
	e := minimaxPointsCache.m[uid]
	e.Balance = balance
	e.HasBalance = true
	e.At = time.Now()
	minimaxPointsCache.m[uid] = e
	minimaxPointsCache.mu.Unlock()
}
