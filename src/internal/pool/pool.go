// Pool 账号池核心：结构定义、构造（New/Set* 注入）、在途租约（Acquire/Release）
// 与账号增删（Add/SyncToDir/upsertLocked）。选号/冷却/状态/持久化见同包其他文件。
package pool

import (
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"workbuddy2api/internal/auth"
)

type Pool struct {
	mu sync.RWMutex
	// quotaPolicy额度上限的三层策略（fixed/dynamic/manual，3.27）。
	//
	//为什么挂在 Pool上而不是全局变量：一个进程只有一个 Pool，但测试会
	//建多个实例；全局变量会让测试互相污染（额度策略是行为参数，不是常量）。
	quotaPolicy *QuotaLimitConfig
	byUID       map[string]*entry
	stateFp     string
	dirty       atomic.Bool // 内存有变更待落盘
	// store 池状态快照镜像（redisstore.Store）；nil = 无需镜像（未配置 Redis / Noop 之外也可能 nil）。
	// SaveState/LoadState 经它接线，与本地 state.json 并存作启动恢复备份。
	store StoreSnapshotter
	// 熔断器调优（SetBreaker 注入；默认值见 defaultBreaker*）。
	breakerThreshold   int
	breakerCooldown    time.Duration
	breakerCooldownMax time.Duration
	// softRateMax 软冷却指数退避的封顶（SetSoftRateMax 注入；默认 defaultSoftRateMax）。
	softRateMax time.Duration
	// costExploreInterval costTier 条件探索窗口（issue #136 方案 a′，SetCostExploreInterval
	// 注入；默认 defaultCostExploreInterval 30m）。tier 0 垄断 + tier 1 存在且距上次
	// 探索 ≥ 窗口时，本次 pick 生效层切 tier 1-only（探索=搭车改道，零新增上游请求）。
	// 0 = 关停（完全回到现状行为）。
	costExploreInterval time.Duration
	// exploreLast 各 (realm, 模型) 的上次探索时刻，键 = realm + "\x1f" + model。
	// 运行态（不持久化，同 lastUsed/usedSeq 口径）：重启归零 → 每个仍冻结的
	// (域, 模型) 多至 1 次即时重探；已毕业号经 ModelCosts 恢复 tier，学费不重付。
	// 只在探索事件时写入（tier 1 枯竭期间停走，陈旧无害）；不做对称清理。
	exploreLast map[string]time.Time
	// costExploreEvents 累计探索事件数（/status 透出；pick 写锁内 ++，无需 atomic）。
	costExploreEvents int64
	// degradeThreshold / degradeCooldown / degradeCooldownMax 连败降权参数
	// （SetDegrade 注入；默认值见 defaultDegrade*，issue #114）。
	degradeThreshold   int
	degradeCooldown    time.Duration
	degradeCooldownMax time.Duration
	// 三因子加权调优（SetWeights 注入；默认值见 defaultIdle*）。
	idleWeightPerHour float64
	idleWeightMax     float64
	// maxInFlight 单账号最大在途请求数；0 = 不限（租约关闭）。
	maxInFlight int
	// maxInFlightGlobal global 域单账号在途上限分档（WAF 403 修复 P1-1：global 域
	// WAF 风控更紧，压低并发）；0 = 未设置，回落 maxInFlight（不分档，零回归）。
	maxInFlightGlobal int
	// randInt64N 仅供测试注入确定性随机源；nil 时用 math/rand/v2 全局源。
	// 生产代码不应设置此字段。
	randInt64N func(n int64) int64
	// persistFails 本地 state.json 连续落盘失败计数（仅 saveLocked 在持锁下读写，无需 atomic）。
	// 用于落盘失败的日志节流：首败/每 N 次提醒/恢复各打一条，避免磁盘满时刷屏。
	persistFails int
	// weightOfHook / weightOfMaxHook 仅供测试观测（DeptestOnly）：分别统计 weightOf
	// 被调次数与收到的 maxCredits 口径，验证「单次 pick 只算一次 + 全集口径」的重构
	// 契约（TestWeightOfCalledOncePerPick / TestWeightOfMaxCreditsPassedVerbatim）。
	// 生产恒 nil，零开销（nil 函数调用分支预测友好）。
	weightOfHook    func()
	weightOfMaxHook func(maxCredits int64)
	// pickSeq 选号单调序号源：仅 pick 在持 p.mu 写锁时自增并赋给 entry.usedSeq，
	// 无需 atomic。见 entry.usedSeq 注释（解决 Windows 时钟精度导致的 LRU 失效）。
	pickSeq uint64
	// stopCh 关闭信号：Close 关闭它使在途的落盘定时器自我放弃。
	// nil = 未启动落盘机制（stateFp 为空时 New 不启动）。
	stopCh chan struct{}
	// closeOnce 保证 Close 幂等（多次调用不重复 close channel）。
	closeOnce sync.Once
	// flushArm 「已上表一次延迟落盘」的 CAS 门闩（2.29 省电改动）。
	//
	// 落盘从「Ticker 轮询」改为「脏数据驱动的延迟写」：markDirty 时若门闩为空则
	// 上一张 flushInterval 的一次性定时器，定时器触发时先释放门闩再落盘。
	// 这样稳态（无变更）下**一次唤醒都没有**，而连续写入期间最多只有一张在途表。
	flushArm atomic.Bool
}

// New 构建池；stateFp 非空时尝试加载旧状态，并启动后台周期性落盘 goroutine。
func New(stateFp string) *Pool {
	p := &Pool{
		byUID:              map[string]*entry{},
		stateFp:            stateFp,
		breakerThreshold:   defaultBreakerThreshold,
		breakerCooldown:    defaultBreakerCooldown,
		breakerCooldownMax: defaultBreakerCooldownMax,
		idleWeightPerHour:  defaultIdleWeightPerHour,
		idleWeightMax:      defaultIdleWeightMax,
		degradeThreshold:   defaultDegradeThreshold,
		degradeCooldown:    defaultDegradeCooldown,
		degradeCooldownMax: defaultDegradeCooldownMax,
		// 探索缺省 30m：tier 0 垄断下的 tier 1 探索窗口（issue #136）。用户经
		// config 显式 "0" 关停（SetCostExploreInterval(0)）。
		costExploreInterval: defaultCostExploreInterval,
		exploreLast:         map[string]time.Time{},
		quotaPolicy:         NewQuotaLimitConfig(),
	}
	if stateFp != "" {
		// ★ 顺序：先建 stopCh 再 load（2.29 省电改动）。
		//
		// load 内部会 markDirty（把旧格式/脏状态物化干净），而 markDirty 要靠
		// stopCh 非 nil 才敢上表。反过来的话 load 的置脏会落在一张永远不触发的
		// 表上 —— 症状是「启动后 state.json 直到下一次真实变更才被写」，比原
		// ticker 版的"最迟 5s 内写"更晚，属于会悄悄退化的顺序坑。
		p.startFlusher()
		p.load()
		if p.dirty.Load() {
			p.armFlushTimer() // 兜底：load 置脏但那一刻门闩已被别的路径占用时补上表
		}
	}
	return p
}

// SetBreaker 注入熔断器参数（main 从 config 解析后调用）。非正值保留原值（用默认）。
func (p *Pool) SetBreaker(threshold int, cooldown, cooldownMax time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if threshold > 0 {
		p.breakerThreshold = threshold
	}
	if cooldown > 0 {
		p.breakerCooldown = cooldown
	}
	if cooldownMax > 0 {
		p.breakerCooldownMax = cooldownMax
	}
}

// SetSoftRateMax 注入软冷却指数退避的封顶时长（main 从 config 解析后调用）。
// 非正值保留原值（用默认 2h），风格同 SetBreaker。
func (p *Pool) SetSoftRateMax(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if d > 0 {
		p.softRateMax = d
	}
}

// SetCostExploreInterval 注入 costTier 条件探索窗口（main 从 config 解析后调用，
// issue #136）。0 = 关停（完全回到现状行为）；正值覆盖默认 30m。
// 注意：与 SetSoftRateMax「非正值保留默认」不同，0 在这里是**合法值**（关停开关，
// 与 config 的 "0" 关停语义对齐）——不设 0 语义就无法关停探索。
func (p *Pool) SetCostExploreInterval(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if d < 0 {
		return // 负值非法，保留现值
	}
	p.costExploreInterval = d
}

// CostExploreStatus 透出探索台账（/status 用）：累计探索事件数 + 各 (域, 模型)
// 的最近探索时刻（键内 \x1f 分隔符输出为 "|"，与 model_costs 行对照即可读出
// 「探索→毕业」全链路）。RLock 只读遍历；map 大小受「服务过的 (域, 模型)」集合
// 约束（与 modelCost 同界，天然有界）。
func (p *Pool) CostExploreStatus() (events int64, last map[string]time.Time) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	last = make(map[string]time.Time, len(p.exploreLast))
	for k, ts := range p.exploreLast {
		// 键 realm+"\x1f"+model → 输出 "|"（JSON 安全可读；\x1f 不可打印）。
		last[strings.ReplaceAll(k, "\x1f", "|")] = ts
	}
	return p.costExploreEvents, last
}

// SetDegrade 注入连败降权参数（main 从 config 解析后调用，issue #114）。
// 非正值保留原值（用默认，见 defaultDegrade*），风格同 SetBreaker/SetSoftRateMax。
func (p *Pool) SetDegrade(threshold int, cooldown, cooldownMax time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if threshold > 0 {
		p.degradeThreshold = threshold
	}
	if cooldown > 0 {
		p.degradeCooldown = cooldown
	}
	if cooldownMax > 0 {
		p.degradeCooldownMax = cooldownMax
	}
}

// SetWeights 注入三因子加权的闲置补偿参数。非正值保留原值（用默认）。
func (p *Pool) SetWeights(idlePerHour, idleMax float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if idlePerHour > 0 {
		p.idleWeightPerHour = idlePerHour
	}
	if idleMax > 0 {
		p.idleWeightMax = idleMax
	}
}

// SetMaxInFlight 注入单账号最大在途请求数；0 = 不限。负值保留原值。
func (p *Pool) SetMaxInFlight(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if n >= 0 {
		p.maxInFlight = n
	}
}

// SetMaxInFlightGlobal 注入 global 域单账号在途上限（WAF 403 修复 P1-1 分档）；
// 0 = 未设置，global 账号回落 maxInFlight（不分档）。负值保留原值。
func (p *Pool) SetMaxInFlightGlobal(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if n >= 0 {
		p.maxInFlightGlobal = n
	}
}

// inFlightLimit报告账号的生效在途上限（global分档优先，回落 maxInFlight）；
// 0 =不限。调用方需已持 p.mu（或快照过 limit，见 Acquire注释）。
func (p *Pool) inFlightLimit(e *entry) int {
	//monkeycode（3.44）：上游**一次只能跑一个任务**——已有 processing任务时
	//再建任务返回 code=10811。所以该域的并发上限固定为1，由 Acquire/Release
	//在网关侧当租约用：一个号在跑就轮到别的号，全满则503。
	//这是协议约束，不受 config的 max_in_flight影响（配大了只会撞10811）。
	if r := e.a.Realm(); r == "monkeycode" || r == "monkeycode-intl" {
		return 1
	}
	if p.maxInFlightGlobal > 0 && e.a.Realm() == "global" {
		return p.maxInFlightGlobal
	}
	return p.maxInFlight
}

// SetStore 注入池状态快照镜像（redisstore.Store）。nil 表示不镜像（纯本地恢复）。
// 必须在 SyncToDir 之前调用，使"择新恢复"发生在账号对齐之前。
// SetQuotaPolicy替换额度上限策略（3.27，面板保存 quota段时调）。
//
// 它只换内部字段（策略对象自带锁），不需要重启，也不影响选号热路径。
//
// 失效方式：改完之后下一个 /status就会按新口径算百分比 ——因为
// quotaRowsLocked每次都现算，不缓存结果。
func (p *Pool) SetQuotaPolicy(mode QuotaMode, base, tolerance, manual int64, samples int) {
	if p == nil {
		return
	}
	if p.quotaPolicy == nil {
		p.quotaPolicy = NewQuotaLimitConfig()
	}
	p.quotaPolicy.Set(mode, base, tolerance, manual, samples)
}

// QuotaPolicy返回当前策略快照（供 /status与面板回显）。
func (p *Pool) QuotaPolicy() QuotaPolicyView {
	if p == nil {
		return QuotaPolicyView{}
	}
	p.mu.RLock()
	pol := p.quotaPolicy
	p.mu.RUnlock()
	if pol == nil {
		return NewQuotaLimitConfig().View()
	}
	return pol.View()
}

func (p *Pool) SetStore(s StoreSnapshotter) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.store = s
}

// Acquire 为 uid 占一个在途名额（会话粘性命中后调用）；池上限内返回 true。
// 名额用 entry.inFlight 原子自增，满额返回 false。上限按账号 realm 分档
// （global 档 maxInFlightGlobal，P1-1；未设置回落 maxInFlight）。
func (p *Pool) Acquire(uid string) bool {
	p.mu.RLock()
	e, ok := p.byUID[uid]
	if !ok {
		p.mu.RUnlock()
		return false
	}
	limit := p.inFlightLimit(e)
	p.mu.RUnlock()
	if limit <= 0 {
		// 不限：计数仍累加（供状态观测），但永不拒绝。
		e.inFlight.Add(1)
		return true
	}
	for {
		cur := e.inFlight.Load()
		if cur >= int64(limit) {
			return false
		}
		if e.inFlight.CompareAndSwap(cur, cur+1) {
			return true
		}
	}
}

// Release 释放一个在途名额。幂等减到 0 为止（防重复释放扣成负数）。
func (p *Pool) Release(uid string) {
	p.mu.RLock()
	e, ok := p.byUID[uid]
	p.mu.RUnlock()
	if !ok {
		return
	}
	for {
		cur := e.inFlight.Load()
		if cur <= 0 {
			return
		}
		if e.inFlight.CompareAndSwap(cur, cur-1) {
			return
		}
	}
}

// SetRandomSource 仅供测试注入确定性随机源；生产代码不应调用。
// 注入源取 n∈[0,n) 后，pickWeighted 的抽签结果完全可预测。
func (p *Pool) SetRandomSource(fn func(n int64) int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.randInt64N = fn
}

// Add 加入账号；已存在则保留原状态、更新凭证（upsert 单账号）。
func (p *Pool) Add(a *auth.Auth) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.upsertLocked(a)
}

// Remove 把账号移出池并立即落盘，返回被移除的凭证（未找到返回 nil）。
//
// 与 SyncToDir 的剔除是两条独立路径：SyncToDir 由 auths 目录扫描驱动（文件已消失），
// 本方法由运维端点驱动（先出池，调用方随后删文件）。两者都写 state.json——
// 否则被移除的账号会在下次启动时被 load() 从陈旧状态里复活。
//
// 返回凭证而非 bool：调用方需要 FilePath 才能删对应的 auth 文件，也要靠 UID
// 打运维日志（与 adminAccountDisable 等端点的日志口径一致）。
func (p *Pool) Remove(uid string) *auth.Auth {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return nil
	}
	delete(p.byUID, uid)
	p.markDirty()
	p.saveLocked()
	return e.a
}

// SyncToDir 用最新扫描结果对齐池：新账号加入、消失的账号剔除（状态保留）。
// 剔除结果持久化回 state.json，避免已删账号在下次启动时被 load() 复活。
func (p *Pool) SyncToDir(auths []*auth.Auth) {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := make(map[string]bool, len(auths))
	for _, a := range auths {
		seen[a.UID] = true
		p.upsertLocked(a)
	}
	changed := false
	for uid := range p.byUID {
		if !seen[uid] {
			delete(p.byUID, uid)
			changed = true
		}
	}
	if changed {
		p.saveLocked()
	}
}

// upsertLocked 更新或插入单个账号；已存在则只换凭证、保留 credits/cooling 状态。
// 调用方必须已持有 p.mu；Add 与 SyncToDir 共用此 upsert 逻辑。
func (p *Pool) upsertLocked(a *auth.Auth) {
	if e, ok := p.byUID[a.UID]; ok {
		// ★ 3.05：先判断「这真的是换了新凭证吗」再决定要不要复活。
		//
		// 这里有一个必须避开的陷阱：upsertLocked 有**两个**调用方，语义不同——
		//
		//	Pool.Add(cred)      登录/导入 → 真的换凭证
		//	SyncToDir(auths)    启动扫描 auths 目录 → 同一份凭证重新加载
		//
		// 若只按「有 auth 进来就复活」处理，那么**每次启动都会把全部
		// disabled 账号复活一遍**（SyncToDir 扫目录 → upsertLocked → 清 disabled），
		// 判死逻辑彻底失效。这是我第一版实现踩到的真回归：
		// TestDisabledAtPersistsAcrossReload 直接失败（重启后 disabled=false）。
		//
		// credentialChanged 判断 a 是否与 e.a 是**不同的真实凭证**。
		//
		// ★ 为什么不能简单地比两张卡是否相同：load() 恢复出来的 e.a 是
		// **placeholder**（&auth.Auth{UID: uid}，token 全空，见 persist.go:257），
		// 真正的凭证要等 SyncToDir 扫目录时才补上。于是启动后的第一次
		// SyncToDir 必然「与 placeholder 不同」——若按「不同即重登」处理，
		// 每次启动都会把全部 disabled 复活，判死逻辑彻底失效。
		// （这是 3.05 第一版和第二版都踩到的同一个坑，两次都被
		// TestDisabledAtPersistsAcrossReload / TestSameCredentialReloadKeepsDisabled
		// 当场抓住。）
		//
		// 所以判据是「**旧指纹非空** 且 新指纹与之不同」：
		//	旧 refreshToken 非空 → 用 refreshToken 比（最权威：它才是续期凭据）
		//	旧 refreshToken 空但 accessToken 非空 → 用 accessToken 比
		//	两者都空（placeholder / 刚建号）→ 无法判断「变化」，视为未变
		//
		// 「两者都空视为未变」是这里最关键的取舍：启动加载时宁可**不复活**
		// （保守），因为还有 keepalive 的 6h 复查兜底 —— 误判自有另一条路救。
		// 反过来（空即视为变化）会让判死永久失效，那是不可接受的。
		credentialChanged := func(e *entry, a *auth.Auth) bool {
			if e.a == nil {
				return false
			}
			oldRT, oldAT := e.a.RefreshToken, e.a.AccessToken
			if oldRT != "" {
				return a.RefreshToken != "" && a.RefreshToken != oldRT
			}
			if oldAT != "" {
				return a.AccessToken != "" && a.AccessToken != oldAT
			}
			return false // placeholder：没有可比对的旧指纹
		}

		changed := credentialChanged(e, a)
		e.a = a // 保留 credits/cooling 状态
		if changed && e.disabled {
			// 换上不同凭证 = 用户表达了「之前那个不要了」→ 解除系统自动禁用。
			//
			// 背景：原来这里只有 `e.a = a` 就 return，disabled 位原样保留。于是
			// 「重新登录」这条路是**断的**：
			//
			//	账号被判 session dead → disabled=true（落盘）
			//	→ 用户重新登录 → SaveAtomic + Pool.Add
			//	→ upsertLocked：只换 a，disabled 仍是 true
			//	→ 新凭证健康，但账号不参与选号，面板还显示红字
			//
			// 而清 disabled 的入口 ReviveDisabled 只被 admin.go:118 的手动
			// revive 端点调用 —— 登录路径根本没接上。
			//
			// 语义与 ReviveDisabled 一致（清 disabled/reason/计数/时间），但
			// **刻意不碰 manualDisabled**：换凭证不代表要撤销运维的主动摘除，
			// 那需要单独 SetManualDisabled(uid,false)。理由与 ReviveDisabled
			// 相同：自动判定可以自动解，人工意图不能被自动推翻。
			//
			// ★ 为什么不在「验证新凭证有效后」才清：此处拿不到上游验证结果
			// （Pool 不做 I/O）。新凭证若也是坏的，下次请求会重新累计 12153
			// 并再次判死，代价只多一轮失败，不会有「永远卡死」的风险。
			e.disabled = false
			e.reason = ""
			e.sessionDeadFails = 0
			e.disabledAt = time.Time{}
			p.markDirty()
		}
		return
	}
	p.byUID[a.UID] = &entry{a: a}
}
