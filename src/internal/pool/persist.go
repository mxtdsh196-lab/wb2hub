// 持久化：本地 state.json 落盘/加载、Redis 快照镜像（StoreSnapshotter）、
// 后台 flusher、择新恢复（RestoreFromSnapshot）。
package pool

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"workbuddy2api/internal/auth"
)

var flushInterval = 5 * time.Second

// persistLogEvery 连续落盘失败每 N 次打一条提醒（flusher 5s 一把 ≈ 1 分钟一次），
// 避免磁盘持续满/权限丢失时日志刷屏。
const persistLogEvery = 100

// snapshot 池状态快照（Redis 镜像用）。与本地 state.json 同源（stateFile），
// 额外带 savedAt 时间戳供"择新恢复"（比较本地与 Redis 快照的新旧）。
type snapshot struct {
	stateFile
	SavedAt time.Time `json:"saved_at"`
}

// StoreSnapshotter 池状态快照镜像的最小接口（redisstore.Store 满足；Noop 空实现安全）。
// 与本地 state.json 并存，作启动恢复备份：快照比本地新才采用，否则本地优先。
type StoreSnapshotter interface {
	SaveState(data []byte)
	LoadState() ([]byte, bool)
}

// RestoreFromSnapshot 择新恢复：比较本地 state.json 与 Redis 快照，采用较新者。
//
// 本地**可用**时按新旧择一（快照不早于本地 → 采用快照，否则本地优先）；本地**不可用**
// （state.json 缺失或不可读，典型为首次在新卷/新节点启动）时**采用快照**——此时本地根本
// 没有可"优先"的状态，快照是本轮唯一的运行态来源，这正是快照作为「启动恢复备份」的核心
// 场景。分支情形：无快照 / 快照无 savedAt → 本地优先（无判据可比）。
//
// 每种情形都打一条对应的恢复来源日志，便于对账。必须在 SyncToDir 之前调用
// （SyncToDir 只增删不入值：值只能来自本地 load 或本函数采用快照）。
func (p *Pool) RestoreFromSnapshot() {
	store := p.store
	if store == nil || p.stateFp == "" {
		return
	}
	localInfo, localErr := os.Stat(p.stateFp)
	raw, ok := store.LoadState()
	if !ok {
		if localErr == nil {
			log.Printf("[pool] 恢复来源=本地 state.json（无 Redis 快照）")
		}
		return
	}
	var snap snapshot
	if json.Unmarshal(raw, &snap) != nil || snap.SavedAt.IsZero() {
		// 快照无 savedAt：无法比较新旧，本地优先。
		log.Printf("[pool] 恢复来源=本地 state.json（Redis 快照无 saved_at）")
		return
	}
	if localErr != nil {
		// 本地不可用 → 采用快照（本地没有可"优先"的状态）。
		//
		// 旧实现把该情形与「本地较新」合并成同一个 fall-through：既不改内存、不置 dirty
		//（有效快照被静默丢弃），又打出"本地 state.json（较新于 Redis 快照 …）"——一次
		// 从未发生过的比较，把排障引向根本不存在的本地文件；随后 SyncToDir 只增删不入值，
		// 全池运行态（credits/冷却/熔断计数/usedSeq/lastUsed）被清零。
		p.adoptSnapshot(snap)
		log.Printf("[pool] 恢复来源=Redis 快照 (saved_at=%s)（本地 state.json 不可用: %v）",
			snap.SavedAt.Format(time.RFC3339), localErr)
		return
	}
	if !localInfo.ModTime().After(snap.SavedAt) {
		// 快照不早于本地 → 采用快照。
		p.adoptSnapshot(snap)
		log.Printf("[pool] 恢复来源=Redis 快照 (saved_at=%s)", snap.SavedAt.Format(time.RFC3339))
		return
	}
	// 走到这里必然是「本地存在且严格新于快照」，日志结论属实。
	log.Printf("[pool] 恢复来源=本地 state.json（较新于 Redis 快照 %s）", snap.SavedAt.Format(time.RFC3339))
}

// markDirty 标记「内存有变更待落盘」。
//
// ★ 为什么不是直接 p.dirty.Store(true)（2.29 省电改动）★
//
// 落盘从「固定 ticker 轮询 dirty」改成「脏数据驱动的延迟写」：写完一次就
// 停表，直到下次 markDirty 才重新上表。因此**每一处置脏都必须顺带上表**，
// 漏一处就是「改了但永不落盘」——那正是 2.23 要修的原始病（一退就丢绑定）。
//
// 实现上刻意不用「时间窗」（比如"最早 flushInterval 后写"）：单靠时间窗，
// 在"写入持续不断、但每次落盘后立刻又变脏"的极端场景下会退化成几乎每
// flushInterval 一次写盘，省电效果归零。用「静默 flushInterval 后才写」则
// 连续写入期间零落盘，只在停手后写一次 —— 对本工程的口径（粘性绑定是
// 会话级、容忍秒级抖动；池状态重启可重建）完全够用，且是真正的零空转。
//
// 调用方可以在持 p.mu 写锁下调用，也可以不持锁（幂等置位，只置不读）。
func (p *Pool) markDirty() {
	p.dirty.Store(true)
	p.armFlushTimer()
}

// armFlushTimer 确保「flushInterval 后落盘」的定时器在跑（幂等）。
//
// 为什么要它：Ticker 每 interval 无条件唤醒一次，即使毫无变更 —— 手机端这是
// 纯粹的待机唤醒开销。改成一次性 Timer 后，稳态（无变更）下网关**完全不唤醒**。
//
// 并发安全：flushArm 用 CAS 保证同一时刻只有一条 goroutine 能上表；定时器触发
// 后先把 arm 置回 false 再落盘，于是落盘期间新到的变更会重新上表（不会丢）。
func (p *Pool) armFlushTimer() {
	if p.stateFp == "" {
		return // 未启用落盘（纯内存池），无表可上
	}
	if p.stopCh == nil {
		return // flusher 未启动
	}
	if !p.flushArm.CompareAndSwap(false, true) {
		return // 已有在途定时器，等它触发即可
	}
	interval := flushInterval // 同步读取：测试会改写它，避免与恢复写竞争
	time.AfterFunc(interval, p.flushTimerFire)
}

// flushTimerFire 定时器到点：落盘 + 清 arm。顺序不能反。
//
// 若先落盘再清 arm：落盘持锁期间新变更会因 arm==true 而上表失败，而落盘读到的
// 又是旧 dirty —— 那一笔变更要等到下一次 markDirty 才可能落盘，可能无限延后。
// 先清 arm 再落盘则相反方向也是安全的：落盘期间的新变更会自己再上一次表。
func (p *Pool) flushTimerFire() {
	if p.stopCh == nil {
		return
	}
	select {
	case <-p.stopCh:
		p.flushArm.Store(false)
		return
	default:
	}
	p.flushArm.Store(false)
	p.mu.Lock()
	if p.dirty.Swap(false) {
		p.saveLocked()
	}
	p.mu.Unlock()
}

// startFlusher 登记停止通道（**不再起周期 goroutine**，2.29 省电改动）。
//
// 原实现是一个每 flushInterval 唤醒一次的 Ticker 循环。手机端实测这是网关侧
// 最主要的固定唤醒源之一：无变更时它照样每秒/每几秒唤醒 CPU 一次。
// 现在改为「落盘由 markDirty 驱动的一次性 Timer」（见 armFlushTimer），
// 稳态下零唤醒。stopCh 仍保留：Close 关它让在途定时器自我放弃。
//
// 为什么仍然保留这个函数名：New 的调用点与语义（"启动落盘机制"）不变，
// 只是机制从轮询换成事件驱动，避免在 pool.go 里散落第二处状态初始化。
func (p *Pool) startFlusher() {
	p.stopCh = make(chan struct{})
}

// Close 停止后台落盘机制并做最后一次落盘（幂等）。
// 进程退出前应调用（main 的优雅停机路径），替代裸 Flush——既停在途定时器又补落盘。
// stateFp 为空（未启用落盘）时仅做一次 Flush。
func (p *Pool) Close() {
	p.closeOnce.Do(func() {
		if p.stopCh != nil {
			close(p.stopCh)
		}
	})
	p.Flush()
}

// Flush 同步把内存状态落盘（幂等：无变更不写盘）。供进程退出前调用。
func (p *Pool) Flush() {
	p.mu.Lock()
	if p.dirty.Swap(false) {
		p.saveLocked()
	}
	p.mu.Unlock()
}

// load 从本地 state.json 读回持久化状态（无文件/解析失败静默跳过，零状态启动）。
// New 构造时调用；恢复用 placeholder 凭证，Add/SyncToDir 时换全。
func (p *Pool) load() {
	raw, err := os.ReadFile(p.stateFp)
	if err != nil {
		return
	}
	var sf stateFile
	if json.Unmarshal(raw, &sf) != nil {
		return
	}
	// 旧文件（≤2.17）里每个"没发生过"的时间字段都写着 "0001-01-01T00:00:00Z"——
	// 那是 time.Time 的 omitempty 无效导致的协议缺陷留痕（详见 entry.go 的
	// omitempty 说明块）。加载侧已按 isUnsetTime 把它们当"无记录"处理，功能上没问题；
	// 但文件本身会一直带着这堆鬼时刻不动（Flush 是"无变更不写盘"），于是：
	//   · 用户回退到旧版 / 换用第三方工具读该文件 → 鬼时刻原样复活；
	//   · 文件里躺着永不生效的垃圾字段，误导手工排查的人。
	// 所以加载时顺手判定"这个文件需不需要洗一次"，置 dirty 让下一次落盘把它物化干净。
	// 只在**确实存在**鬼时刻时置位，正常文件零开销、不多写一次盘。
	if legacyTimeNeedsCleanup(sf.Accounts) {
		p.markDirty()
		log.Printf("[pool] state.json 含旧版遗留的零值时间字段，已按'无记录'处理并将在下次落盘清洗")
	}
	p.applyAccountsLocked(sf.Accounts)
}

// legacyTimeNeedsCleanup 报告 accounts 里是否存在需要清洗的"鬼时刻"时间字段。
//
// 判定口径与加载侧（isUnsetTime）**刻意不同**：这里用更严的 IsZero——只认
// "恰好是 Go 零值"的那种。近零值（0001-01-01T00:00:01Z）虽然同样被按"无记录"加载，
// 但它不是 omitempty 缺陷的产物（那个缺陷只会写出精确的零值），而更可能是别处的问题，
// 不该被本函数悄悄抹平（那会掩盖真实故障信号）。
func legacyTimeNeedsCleanup(accounts map[string]stateAccount) bool {
	ghost := func(t *time.Time) bool { return t != nil && t.IsZero() }
	for _, s := range accounts {
		if ghost(s.Until) || ghost(s.LastSuccess) || ghost(s.LastErr) ||
			ghost(s.DegradeUntil) || ghost(s.BreakerUntil) {
			return true
		}
		for _, smc := range s.ModelCooldowns {
			if ghost(smc.Until) || ghost(smc.ResetAt) {
				return true
			}
		}
	}
	return false
}

// applyAccountsLocked 用持久化账号状态覆盖/插入 byUID（placeholder 凭证，Add 时换全）。
// 本地 load() 与 Redis 快照恢复共用；调用方必须已持有 p.mu。
func (p *Pool) applyAccountsLocked(accounts map[string]stateAccount) {
	now := time.Now()
	for uid, s := range accounts {
		// err_total 优先；旧文件的 err_count（连续错误）作一次性迁移源映射进来（二者取较大者，
		// 尽最大可能保留历史观测信号——旧语义下 err_count 也真实发生过错误，不应丢）。
		errTotal := s.ErrTotal
		if int64(s.ErrCount) > errTotal {
			errTotal = int64(s.ErrCount)
		}
		// creditsExpiring 恢复时钳到 [0, credits]（与 SetCreditsDetailed 的写入钳制
		// 对称）：state.json 手工脏数据/旧版本 bug 数据不得让 expiring/credits > 1
		// 放大 ×8 权重项。
		expiring := s.CreditsExpiring
		if expiring < 0 {
			expiring = 0
		}
		if expiring > s.Credits {
			expiring = s.Credits
		}
		// （旧文件的 success_ema/error_ema 字段在 stateAccount 已删除，读取时被
		// JSON 解码自然忽略——无害遗留，不反推不迁移；成功率 EMA 因子已删。）
		e := &entry{
			a:                &auth.Auth{UID: uid}, // placeholder，Add 时会换成完整凭证
			credits:          s.Credits,
 creditsLimit:     s.CreditsLimit,
			disabled:         s.Disabled,
			reason:           s.Reason,
			manualDisabled:   s.ManualDisabled,
			manualReason:     s.ManualReason,
			coolKind:         s.CoolKind,
			successCount:     s.SuccessCount,
			errTotal:         errTotal,
			softStreak:       s.SoftStreak,
			sessionDeadFails: s.SessionDeadFails,
			consecutiveFails: s.ConsecutiveFails,
			creditsExpiring:  expiring,
		}
		// 时间字段（指针形态，见 entry.go 的 omitempty 说明块）：nil / "无记录" → 保持
		// entry 的零值 time.Time（等价于"没有记录"）。判据用 isUnsetTime 而非裸
		// !IsZero()：旧版 state.json 里的零值反序列化成**非 nil 指针且 IsZero()**，
		// 而损坏数据可能产出 0001-01-01T00:00:01Z 这类近零值（IsZero=false）——
		// 两者都不是真实事件，都必须按"无记录"处理。
		// 与输出侧（state.go 的 timePtr）共用同一谓词，避免两边口径漂移。
		if s.Until != nil && !isUnsetTime(*s.Until) {
			e.until = *s.Until
		}
		if s.LastErr != nil && !isUnsetTime(*s.LastErr) {
			e.lastErr = *s.LastErr
		}
		if s.LastSuccess != nil && !isUnsetTime(*s.LastSuccess) {
			e.lastSuccess = *s.LastSuccess
		}
		// 恢复判死时刻（3.05）：判死是历史事实，跨重启保留，不做"过期过滤"。
		// 判据用 isUnsetTime（同 LastSuccess/LastErr），滤掉旧文件的零值指针
		// 与损坏数据产出的近零值（0001-01-01T00:00:01Z 这类 IsZero=false 的假事件）。
		if s.DisabledAt != nil && !isUnsetTime(*s.DisabledAt) {
			e.disabledAt = *s.DisabledAt
		}
		// 恢复熔断器：breakerUntil 在未来才恢复（惰性过滤过期/零值，与落盘同口径）。
		// retryCount 仅在 breakerUntil 未过期时恢复——已过期则归零（不保留无用退避指数）。
		if s.BreakerUntil != nil && !s.BreakerUntil.IsZero() && now.Before(*s.BreakerUntil) {
			e.breakerUntil = *s.BreakerUntil
			e.retryCount = s.RetryCount
		}
		// 恢复连败降权（issue #114）：degradeUntil 在未来才恢复（惰性过滤，与
		// breakerUntil 同口径）——降权期重启不失忆。consecutiveFails 恒恢复
		// （半开进度：重启归零会让「持续故障 + 频繁重启」组合重新学满阈值）。
		if s.DegradeUntil != nil && !s.DegradeUntil.IsZero() && now.Before(*s.DegradeUntil) {
			e.degradeUntil = *s.DegradeUntil
		}
		// 恢复 modelCooldowns，惰性过滤已过期条目（Until 在未来才恢复）。
		// 防止重启后残留已过期的模型级冷却条目（与 pick 路径的 pruneExpiredModelCooldowns 同口径）。
		if len(s.ModelCooldowns) > 0 {
			e.modelCooldowns = make(map[string]modelCooldown, len(s.ModelCooldowns))
			for m, smc := range s.ModelCooldowns {
				if smc.Until == nil || isUnsetTime(*smc.Until) || !now.Before(*smc.Until) {
					continue // 过期/"无记录"/nil 丢弃
				}
				mc := modelCooldown{
					Until:  *smc.Until,
					Reason: smc.Reason,
				}
				// ResetAt 可缺席（6004 无重置文案 / 旧数据 / 11102 无重置文案）：
				// 缺席或"无记录"即保持零值，不让鬼时刻进门。
				if smc.ResetAt != nil && !isUnsetTime(*smc.ResetAt) {
					mc.ResetAt = *smc.ResetAt
				}
				e.modelCooldowns[m] = mc
			}
			if len(e.modelCooldowns) == 0 {
				e.modelCooldowns = nil
			}
		}
		// 恢复 modelCosts（P1-anti-monopoly）：按 modelCostTTL 惰性过滤（超 6h 的
		// 按过期处理，回 tier 1 不复活陈旧知识）+ 非法值剔除（负 per1k / 零
		// LastSeen 的结构破损条目不污染账本；state.json 手工脏数据防御）。
		// 损坏更重的形态（整个文件非法 JSON）已在 load() 静默跳过，不崩溃。
		if len(s.ModelCosts) > 0 {
			e.modelCost = make(map[string]modelCostEntry, len(s.ModelCosts))
			for m, smc := range s.ModelCosts {
				if smc.LastSeen.IsZero() || smc.CostPer1k < 0 {
					continue // 结构破损/非法值：剔除条目
				}
				if now.Sub(smc.LastSeen) > modelCostTTL {
					continue // 过期：陈旧价格不复活（同落盘侧口径）
				}
				e.modelCost[m] = modelCostEntry{
					CostPer1k: smc.CostPer1k,
					LastSeen:  smc.LastSeen,
					Samples:   smc.Samples,
				}
			}
			if len(e.modelCost) == 0 {
				e.modelCost = nil
			}
		}
		// 用量账本恢复（3.21）：与 modelCosts 同口径剔除破损/陈旧条目。
		restoreQuotaLocked(e, s.QuotaUsage)
		p.byUID[uid] = e
	}
}

// applySnapshotLocked 用 Redis 快照覆盖内存状态（已在择新判定后采用）。调用方必须已持有 p.mu。
// adoptSnapshot 采用 Redis 快照为当前池状态，并置 dirty 让下一次落盘把它物化回本地
// state.json（否则快照只在内存生效，下次崩溃恢复又回到旧本地文件）。
func (p *Pool) adoptSnapshot(s snapshot) {
	p.mu.Lock()
	p.applySnapshotLocked(s)
	p.mu.Unlock()
	p.markDirty()
}

func (p *Pool) applySnapshotLocked(s snapshot) {
	p.byUID = map[string]*entry{}
	p.applyAccountsLocked(s.Accounts)
}

// saveLocked 把内存状态原子落盘（tmp + rename），并 fire-and-forget 镜像一份快照
// 到 Redis（择新恢复备份）。失败走 notePersistFail 节流日志。调用方必须已持 p.mu。
func (p *Pool) saveLocked() {
	if p.stateFp == "" {
		return
	}
	sf := p.stateOverviewLocked()
	raw, err := json.MarshalIndent(sf, "", "  ")
	if err != nil {
		p.notePersistFail(err)
		return
	}
	if dir := filepath.Dir(p.stateFp); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}
	tmp := p.stateFp + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		p.notePersistFail(err)
		return
	}
	if err := os.Rename(tmp, p.stateFp); err != nil {
		p.notePersistFail(err)
		return
	}
	if p.persistFails > 0 {
		// 从连续失败中恢复：打一条恢复日志，避免"错误打完却无人知道已恢复"。
		log.Printf("[pool] state.json 落盘恢复（此前连续失败 %d 次）", p.persistFails)
		p.persistFails = 0
	}
	// 同步镜像一份快照到 Redis（fire-and-forget），与本地 state.json 并存作恢复备份。
	if p.store != nil {
		snapRaw, err := json.Marshal(snapshot{stateFile: sf, SavedAt: time.Now()})
		if err == nil {
			p.store.SaveState(snapRaw)
		}
	}
}

// notePersistFail 记录一次本地 state.json 落盘失败，并按节流规则决定是否打日志：
// 首败（状态成功→失败）打一条详细 WARN：包含路径、err、目录权限/属主、当前 uid/gid、
// 修复建议（chown 或改用 named volume）；随后每 persistLogEvery 次再复报一条，避免刷屏。
// 恢复成功的日志由 saveLocked 在成功路径统一打。与 redisstore 三处异步写的
// "失败仅打日志、不向上抛"范式对齐，但落盘失败对运维是盲区，故多一层节流（notification）。
func (p *Pool) notePersistFail(err error) {
	if p.persistFails == 0 {
		log.Printf("WARN: [pool] state.json 落盘失败（首次详报）: path=%s err=%v %s",
			p.stateFp, err, persistFailDiag(p.stateFp))
	} else if p.persistFails%persistLogEvery == 0 {
		log.Printf("ERR: [pool] state.json 连续落盘失败 %d 次: path=%s err=%v",
			p.persistFails, p.stateFp, err)
	}
	p.persistFails++
}

// persistFailDiag 收集落盘失败时的环境诊断信息：目录是否存在、权限/属主、
// 当前进程 uid/gid，并给出对齐修复建议。供首错详报，定位 issue #52 这类
// bind mount 目录属主不匹配导致不可写的场景。
func persistFailDiag(stateFp string) string {
	dir := filepath.Dir(stateFp)
	var b strings.Builder
	info, statErr := os.Stat(dir)
	switch {
	case statErr != nil:
		fmt.Fprintf(&b, "stat_dir=%s err=%v（目录不存在或不可访问）", dir, statErr)
	case info == nil:
		fmt.Fprintf(&b, "stat_dir=%s info=nil", dir)
	default:
		mode := info.Mode().Perm()
		fmt.Fprintf(&b, "dir=%s mode=%o owner_uid=%d owner_gid=%d",
			dir, mode, statUID(info), statGID(info))
	}
	if uid, gid := os.Getuid(), os.Getgid(); uid >= 0 && gid >= 0 {
		fmt.Fprintf(&b, " proc_uid=%d proc_gid=%d", uid, gid)
	}
	b.WriteString(" fix=chown -R 10001:10001 ./data 或改用 named volume（见 docker-compose.yml）")
	return b.String()
}

// cooledReasonLocked 对非 disabled 账号，若 until 已过期/零值，清空 coolKind/reason
// （惰性清理僵尸 reason）。disabled 账号的 reason 是禁用原因，照常保留。落盘（stateOverviewLocked）
// 与 status（statusOf）共用本判断，避免两条路径口径不一致导致 reason 残留（最多 5s 落盘窗口）。
func cooledReasonLocked(e *entry, now time.Time) (coolKind CoolKind, reason string) {
	if e.disabled || (!e.until.IsZero() && now.Before(e.until)) {
		return e.coolKind, e.reason
	}
	return 0, ""
}

// stateOverviewLocked 收集当前内存状态为 stateFile（供落盘 + 快照镜像复用）。调用方必须已持 p.mu。
func (p *Pool) stateOverviewLocked() stateFile {
	now := time.Now()
	sf := stateFile{Accounts: map[string]stateAccount{}}
	for uid, e := range p.byUID {
		// 模型级冷却落盘（复用既有落盘循环，不新增遍历）。只写 Until 在未来的条目，
		// 与恢复时过期过滤同口径——落盘即清理，避免 state.json 残留已过期条目。
		var mcs map[string]stateModelCooldown
		if len(e.modelCooldowns) > 0 {
			mcs = make(map[string]stateModelCooldown, len(e.modelCooldowns))
			for m, mc := range e.modelCooldowns {
				if mc.Until.IsZero() || !now.Before(mc.Until) {
					continue // 已过期：不落盘（惰性清理）
				}
				// Until 必在（上面已判非零未过期）；ResetAt 可缺席（11102 无重置文案 /
				// 6004 未带解析时间），缺席时留 nil 让 omitempty 省略——不透出零值时间。
				mcUntil := mc.Until
				var mcResetAt *time.Time
				if !mc.ResetAt.IsZero() {
					ra := mc.ResetAt
					mcResetAt = &ra
				}
				mcs[m] = stateModelCooldown{
					Until:   &mcUntil,
					ResetAt: mcResetAt,
					Reason:  mc.Reason,
				}
			}
			if len(mcs) == 0 {
				mcs = nil
			}
		}
		// 模型成本账本落盘（P1-anti-monopoly，复用既有落盘循环）：只写 LastSeen
		// 在 modelCostTTL 内的条目（过期不写——落盘即清理，与恢复侧同口径），
		// 避免陈旧价格跨重启复活。字段与运行态 modelCostEntry 一一对应。
		var mcosts map[string]stateModelCost
		if len(e.modelCost) > 0 {
			mcosts = make(map[string]stateModelCost, len(e.modelCost))
			for m, mc := range e.modelCost {
				if mc.LastSeen.IsZero() || now.Sub(mc.LastSeen) > modelCostTTL {
					continue // 已过期/零值：不落盘（惰性清理）
				}
				mcosts[m] = stateModelCost{
					CostPer1k: mc.CostPer1k,
					LastSeen:  mc.LastSeen,
					Samples:   mc.Samples,
				}
			}
			if len(mcosts) == 0 {
				mcosts = nil
			}
		}
		// 用量账本（3.21）：与 modelCosts 同口径惰性过滤（陈旧条目不落盘）。
		quota := p.quotaStateLocked(e, now)
		// 熔断器 breakerUntil + retryCount 落盘（惰性过滤：仅未过期才写出）。
		// breakerUntil 已过期/零值时不写 breaker_until + retry_count——过期时退避
		// 已无意义，保留 retryCount 是无用退避指数。与恢复侧过期过滤同口径。
		// BreakerUntil 用指针：未过期时取地址写出，过期/零值留 nil（omitempty 省略）。
		var breakerUntil *time.Time
		var retryCount int
		if !e.breakerUntil.IsZero() && now.Before(e.breakerUntil) {
			bu := e.breakerUntil
			breakerUntil = &bu
			retryCount = e.retryCount
		}
		// 连败降权 degradeUntil 落盘（同惰性过滤口径，issue #114）：仅未过期才写出。
		var degradeUntil *time.Time
		if !e.degradeUntil.IsZero() && now.Before(e.degradeUntil) {
			du := e.degradeUntil
			degradeUntil = &du
		}
		// 惰性清理僵尸 reason：until 为零值或已过期时不写出 cool_kind/reason，
		// 避免 state.json 残留「until=0001 零值 + reason=6004 model rate limit」
		// 的不一致快照（模型级冷却不该污染账号级 coolKind/reason 域）。disabled
		// 账号的 reason 是禁用原因，不在冷却语义内，照常保留。
		// 与 statusOf（state.go）共用 cooledReasonLocked，保证落盘与查询同口径。
		coolKind, reason := cooledReasonLocked(e, now)
		// 账号级 until 落盘（惰性过滤，同熔断/降权口径）：仅未过期才写出。这是
		// 上一版遗漏的一处——Until 带 omitempty 但为值类型，零值/过期条目照样把
		// "until":"0001-01-01T00:00:00Z" 写进 state.json。改为 timePtr 后与
		// cooledReasonLocked 的清理口径（零值/过期不写 reason）终于一致。
		sf.Accounts[uid] = stateAccount{
			Credits:          e.credits,
			CreditsLimit:     e.creditsLimit,
			Disabled:         e.disabled,
			Reason:           reason,
			ManualDisabled:   e.manualDisabled,
			ManualReason:     e.manualReason,
			Until:            timePtr(e.until),
			CoolKind:         coolKind,
			SuccessCount:     e.successCount,
			ErrTotal:         e.errTotal,
			LastSuccess:      timePtr(e.lastSuccess),
			LastErr:          timePtr(e.lastErr),
			SoftStreak:       e.softStreak,
			SessionDeadFails: e.sessionDeadFails,
			DisabledAt:       timePtr(e.disabledAt),
			ConsecutiveFails: e.consecutiveFails,
			DegradeUntil:     degradeUntil,
			BreakerUntil:     breakerUntil,
			RetryCount:       retryCount,
			CreditsExpiring:  e.creditsExpiring,
			ModelCooldowns:   mcs,
			ModelCosts:       mcosts,
			QuotaUsage:       quota,
		}
	}
	return sf
}
