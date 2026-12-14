// minimax_models.go MiniMax域的模型名单：**探测优先，静态表兜底**。
//
// ── 3.68 为什么从「纯静态」改成「探测+缓存」────────────────────────────
//
// 旧注释的两条理由，一条已经失效：
//
//	① 「目前只有 2 个模型，变化频率远低于探测代码的维护成本」
//	   → **失效**。2026-12-11 实测上游 /config 返回 3 个：
//	     MiniMax-M4 / MiniMax-M3.1-Flash / MiniMax-M3
//	     静态表里没有 M4，于是模型广场根本看不到它。
//	② 「/v1/models 是免鉴权高频接口，挂上游往返会拖慢首屏」
//	   → 仍然成立。但解法不是「写死」，而是**缓存**：
//	     命中缓存零往返，过期时先返回旧值再后台刷新。
//
// 所以改成与 global_models.go 完全同构的策略（那个模块已经跑了很久）：
//
//	成功缓存 1h / 失败负缓存 5min / 失败**保留旧值**不清空
//
// 静态表降级为「冷启动兜底」：网关刚起来还没探测过、或者池里根本没有
// minimax 账号时，用这份实测值顶上，保证模型广场不是空的。
//
// ── 能力字段为什么只标这两个 ─────────────────────────────────────────
//
// 只标**实测确认**的：
//
//	· context_length：M3.1-Flash实测 context_window_tokens=1000000
//	  （注意：config里 context_limit=512000，但 context_window_options含
//	  1000000，实测按1000000生效）；M3为400000；M4 的上游 context_limit=400000。
//	· supports_tool_call / supports_reasoning：**不标**。上游消息体是单条
//	  content字符串、没有 tools字段，网关这一侧也还没有工具通道，
//	  标了就是骗客户端（同 trae4模型不声明思考档位的理由）。
//
// ──能力字段为什么只标这两个 ─────────────────────────────────────────
//
// 只标**实测确认**的：
//
//	· context_length：M3.1-Flash实测 context_window_tokens=1000000
//	  （注意：config里 context_limit=512000，但 context_window_options含
//	  1000000，实测按1000000生效）；M3为400000。
//	· supports_tool_call / supports_reasoning：**不标**。上游消息体是单条
//	  content字符串、没有 tools字段，网关这一侧也还没有工具通道，
//	  标了就是骗客户端（同 trae4模型不声明思考档位的理由）。
package server

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	"workbuddy2api/internal/logfmt"
	"workbuddy2api/internal/minimax"
)

// minimaxStaticModels MiniMax Code域静态模型名单（实测值）。
var minimaxStaticModels = []struct {
	// ID上游 model_id原文（建会话时进 `model.model_id`，也是模型名前缀后的部分）。
	ID string
	// ContextLength上下文窗口（token）。
	ContextLength int64
	// EffortOptions上游声明的思考档位（仅展示用，当前未接线到请求）。
	EffortOptions []string
}{
	{
		//主力模型：agent默认跑的就是它（实测 effort_options最全）。
		ID:            "MiniMax-M3.1-Flash",
		ContextLength: 1000000,
		EffortOptions: []string{"default", "low", "medium", "high", "xhigh", "max"},
	},
	{
		ID:            "MiniMax-M3",
		ContextLength: 400000,
	},
	{
		// 3.68 补：M4 在 2026-12-11 的 /config 里已存在（context_limit=400000，
		// context_window_options 含 1000000，effort_options 六档）。
		// 静态表是**兜底**，正常路径由探测覆盖 —— 但兜底也得跟得上，
		// 否则「网关刚启动那几秒」看到的还是旧名单。
		ID:            "MiniMax-M4",
		ContextLength: 400000,
		EffortOptions: []string{"default", "low", "medium", "high", "xhigh", "max"},
	},
}

// minimaxModelByID按 model_id找静态条目（找不到返回 nil）。
//
// 用途：把 `minimax:<model>`解析成真实 model_id时校验；未知模型名不该
// 静默透传给上游（上游会回 base_resp400「服务器繁忙」，那种错误看不出是
// "模型名错了"，排障成本高）。
func minimaxModelByID(id string) *struct {
	ID            string
	ContextLength int64
	EffortOptions []string
} {
	for i := range minimaxStaticModels {
		if minimaxStaticModels[i].ID == id {
			return &minimaxStaticModels[i]
		}
	}
	return nil
}

// ── 3.68：探测 + 缓存 ─────────────────────────────────────────────────
//
// 与 global_models.go 同构（那个模块的成功/负缓存策略已经跑了很久）。
// 关键不变量：
//
//  1. 缓存命中 → **零上游往返**。/v1/models 是高频免鉴权接口，首屏不能等。
//  2. 缓存过期 → 本次仍返回**旧值**，后台异步刷新（stale-while-revalidate）。
//     用户永远看不到「因为正在刷新所以列表空了」。
//  3. 刷新失败 → **保留旧值**，只更新 lastFail。3.65 踩过「失败把 names 清空
//     导致整域消失 5 分钟」的坑（global 那次就是这么自愈的）。
//  4. 池里没有 minimax 账号 → 回静态表且**不记负缓存**：没号不是失败，
//     等有号了立刻能探到。

const (
	// minimaxModelsTTL 成功缓存的存活时长。
	// 1h 与 global 一致：模型上下线是低频事件，1h 足够跟上。
	minimaxModelsTTL = time.Hour
	// minimaxModelsFailCooldown 探测失败后的冷却，期间不再打上游。
	// 5min 与 global 一致：既不让上游被刷，也不会长时间错过恢复。
	minimaxModelsFailCooldown = 5 * time.Minute
	// minimaxModelsProbeTimeout 单次探测的上限。签名请求通常 1s 内返回，
	// 5s 是「上游卡住时别把后台 goroutine 拖死」的兜底。
	minimaxModelsProbeTimeout = 5 * time.Second
)

// minimaxModelEntry 探测到的单条模型能力（上游 /config 的子集）。
type minimaxModelEntry struct {
	ID            string
	ContextLength int64
	EffortOptions []string
	// AccessState 该模型的可用状态（3.89）。
	//
	// 取自余额接口 get_membership_info 的 model_display，值域：
	//
	//	available  可用
	//	upgrade    需要订阅才能用 ← 选了会直接 50110 insufficient balance
	//	空         未知（余额没探到时不编造）
	//
	// 为什么要透出：用户选 MiniMax-M4 报「积分不足」，而账号有 10489 分，
	// 真实原因是该模型 access_state=upgrade。不显示这个，用户只能干猜。
	AccessState string
}

// minimaxModelCacheState 探测缓存。用独立 struct + mutex 而不是 sync.Map：
// 只有一份数据，读写都在同一处，互斥锁最简单也最难写错。
type minimaxModelCacheState struct {
	mu       sync.Mutex
	models   []minimaxModelEntry
	fetched  time.Time
	lastFail time.Time
	// refreshing 防止并发请求各自起一个后台刷新（缓存过期瞬间会有多个
	// /v1/models 同时进来，没这个闸门就会打出一串重复探测）。
	refreshing bool
}

var minimaxModelCache minimaxModelCacheState

// minimaxCachedModels 返回当前应展示的模型名单 + 数据来源标记。
//
// 来源三种，直接透出给面板便于排障（对应 minimax_source 字段）：
//
//	"probe"  探测来的（最新）
//	"cache"  探测缓存（未过期）
//	"static" 静态兜底（从没探到过，或池里没号）
func (h *Handler) minimaxCachedModels() ([]minimaxModelEntry, string) {
	minimaxModelCache.mu.Lock()
	models := minimaxModelCache.models
	fetched := minimaxModelCache.fetched
	lastFail := minimaxModelCache.lastFail
	refreshing := minimaxModelCache.refreshing
	minimaxModelCache.mu.Unlock()

	now := time.Now()

	// 有缓存：先看要不要后台刷新，但**无论刷不刷都返回旧值**。
	if len(models) > 0 {
		expired := now.Sub(fetched) >= minimaxModelsTTL
		cooling := !lastFail.IsZero() && now.Sub(lastFail) < minimaxModelsFailCooldown
		if expired && !cooling && !refreshing {
			h.startMinimaxModelRefresh()
		}
		// 已过期但仍在用：这是 stale-while-revalidate 的常态，不是错误。
		// 来源仍标 cache（数据确实是探测来的），面板据此知道「有过探测」。
		return models, "cache"
	}

	// 无缓存：尝试起一次后台刷新，本次先回静态表。
	cooling := !lastFail.IsZero() && now.Sub(lastFail) < minimaxModelsFailCooldown
	if !cooling && !refreshing {
		h.startMinimaxModelRefresh()
	}
	return minimaxStaticToEntries(), "static"
}

// minimaxStaticToEntries 把静态表转成同构结构（兜底用）。
func minimaxStaticToEntries() []minimaxModelEntry {
	out := make([]minimaxModelEntry, 0, len(minimaxStaticModels))
	for _, sm := range minimaxStaticModels {
		out = append(out, minimaxModelEntry{
			ID:            sm.ID,
			ContextLength: sm.ContextLength,
			EffortOptions: sm.EffortOptions,
		})
	}
	return out
}

// startMinimaxModelRefresh 起一个后台 goroutine 刷新缓存。
//
// 为什么必须异步：/v1/models 是客户端首屏接口，一次签名往返（含 DNS/TLS）
// 可能几百毫秒，挂在这条路径上就是肉眼可见的卡顿。异步刷新的代价是
// 「这一轮拿到的是旧值」—— 而旧值本来就是我们要的行为（stale-while-revalidate）。
func (h *Handler) startMinimaxModelRefresh() {
	minimaxModelCache.mu.Lock()
	if minimaxModelCache.refreshing {
		minimaxModelCache.mu.Unlock()
		return
	}
	minimaxModelCache.refreshing = true
	minimaxModelCache.mu.Unlock()

	go func() {
		defer func() {
			minimaxModelCache.mu.Lock()
			minimaxModelCache.refreshing = false
			minimaxModelCache.mu.Unlock()
		}()

		// 挑一个可用账号：探测要签名 + token，没号就探不了。
		acct := h.cfg.Pool.PickExcludingForRealm(nil, "", "minimax")
		if acct == nil {
			// ★ 关键：没号**不记负缓存**。这不是失败，是「现在没材料」。
			// 记了会让「刚导入账号」也要等 5min 才能探到，体验很差。
			log.Printf("[minimax] models probe skipped: 池里没有可用账号（回静态表，不记负缓存）")
			return
		}
		cred, ok := minimaxCredOf(acct)
		if !ok {
			// 凭据段坏 → 算「材料不可用」，同样不记负缓存（用户重登后应立刻能探）。
			log.Printf("WARN: [minimax] models probe skipped acct=%s: 凭据段不可用",
				logfmt.Label(acct.UID, acct.Nickname))
			return
		}

		ctx, cancel := context.WithTimeout(context.Background(), minimaxModelsProbeTimeout)
		defer cancel()

		cli := &minimax.Client{}
		cfgs, err := cli.FetchConfig(ctx, cred)
// 顺带拉一次余额：model_display.access_state 只在这个端点里。
// 失败不影响模型列表（退回「未知」，不编造）。
var modelAccess map[string]string
if cb, cerr := cli.FetchCredit(ctx, cred); cerr == nil && cb != nil {
modelAccess = cb.ModelAccess
// ★3.89：余额一并写回池 —— 之前 minimax 只写面板缓存，池里 credits 恒 0。
h.cfg.Pool.SetCredits(acct.UID, int64(cb.Remaining))
}
		now := time.Now()

		if err != nil {
			// ★ 失败**保留旧值**，只更新 lastFail。这是 3.65 的教训：
			// global 那次探测失败直接 return nil，把缓存清空 → 整域消失 5 分钟，
			// 而且因为静默不打日志，排查时完全看不出上游挂了。
			minimaxModelCache.mu.Lock()
			old := len(minimaxModelCache.models)
			minimaxModelCache.lastFail = now
			minimaxModelCache.mu.Unlock()
			log.Printf("WARN: [minimax] models probe failed acct=%s: %v（保留旧值 %d 条）",
				logfmt.Label(acct.UID, acct.Nickname), err, old)
			return
		}

		entries := make([]minimaxModelEntry, 0, len(cfgs))
		for _, c := range cfgs {
			id := strings.TrimSpace(c.ModelID)
			if id == "" {
				continue
			}
			// context_limit 优先取 max(context_window_options)：实测 M3.1-Flash
			// 的 context_limit=512000 但 options 含 1000000，实际按 1000000 生效。
			// 这与静态表注释里记录的口径一致，不能只用 context_limit。
			ctxLen := c.ContextLimit
			for _, opt := range c.ContextWindowOptions {
				if opt > ctxLen {
					ctxLen = opt
				}
			}
			entries = append(entries, minimaxModelEntry{
				ID:            id,
				ContextLength: ctxLen,
				EffortOptions: c.EffortOptions,
				AccessState:   modelAccess[id],
			})
		}
		if len(entries) == 0 {
			minimaxModelCache.mu.Lock()
			old := len(minimaxModelCache.models)
			minimaxModelCache.lastFail = now
			minimaxModelCache.mu.Unlock()
			log.Printf("WARN: [minimax] models probe returned 0 models acct=%s（保留旧值 %d 条）",
				logfmt.Label(acct.UID, acct.Nickname), old)
			return
		}

		minimaxModelCache.mu.Lock()
		old := len(minimaxModelCache.models)
		minimaxModelCache.models = entries
		minimaxModelCache.fetched = now
		minimaxModelCache.lastFail = time.Time{}
		minimaxModelCache.mu.Unlock()

		log.Printf("[minimax] models probe ok acct=%s: %d 个（原 %d）",
			logfmt.Label(acct.UID, acct.Nickname), len(entries), old)
	}()
}
