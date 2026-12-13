// Package scheduler 定时任务：签到 / 活跃上报 / 猫猫旅行 / token keepalive / 开学季 / 夜猫子 六类独立排程。
// 签到成功后重新查余额，余额 > 0 的冷却账号自动解冻。
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"sync"
	"sync/atomic"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/logfmt"
	"workbuddy2api/internal/pool"
	"workbuddy2api/internal/taskledger"
	"workbuddy2api/internal/upstream"
)

// Config 调度器依赖。
//
// 任务开关用「禁用」命名而非「启用」：零值 Config 即六类任务都启用（hours 回落默认），
// 与引入开关前的行为逐字一致（老调用方/老测试无需改动）。
type Config struct {
	Pool           *pool.Pool
	Upstream       *upstream.Client
	CheckinHours   []int // 默认 [9, 21]
	TravelHours    []int // 默认 [9,21]：一趟派出 + 一趟领奖闭环
	ActivityHours  []int // 默认 [10]
	KeepaliveHours []int // 默认 [22]
	SchoolHours    []int // 默认 [12]：开学季任务（迁移自系统 crontab）
	CatHours       []int // 默认 [1]：夜猫子任务（迁移自系统 crontab）
	// ActivityReportCount 每号每次活跃上报的条数：领猫前置需 5 次对话，
	// 默认 5 条同一 conversationId 内多轮上报把 chat_5 刷满；0/缺省=1 兼容旧行为。
	ActivityReportCount int

	// ExpiringSoonWindow 快过期积分窗口：签到查余额时，把到期时间 <= now+window 的
	// 套餐余额标记为"快过期"（pool 据此优先消耗，见 entry.creditsExpiring）。
	// <=0 时禁用分桶（全部归长期，行为与引入前一致）。默认建议 7*24h。
	ExpiringSoonWindow time.Duration

	// CheckinDisabled 显式关闭签到排程（对应 config 的 schedule.checkin_enabled=false）。
	// 禁用后不再有任何签到时点。旅行不再搭签到便车（已剥离为独立排程）。
	CheckinDisabled bool
	// TravelDisabled 显式关闭猫猫旅行排程（schedule.travel_enabled=false）。
	TravelDisabled bool
	// ActivityDisabled 显式关闭活跃上报排程（schedule.activity_enabled=false）。
	ActivityDisabled bool
	// KeepaliveDisabled 显式关闭 token 保活排程（schedule.keepalive_enabled=false）。
	KeepaliveDisabled bool
	// SchoolDisabled 显式关闭开学季任务排程（schedule.school_enabled=false）。
	SchoolDisabled bool
	// CatDisabled 显式关闭夜猫子任务排程（schedule.cat_enabled=false）。
	CatDisabled bool

	// RetryDelayMinutes 当日失败重试的延迟（分钟）；0 = 关闭重试（缺省）。
	// 语义：某类任务一轮**全灭**（有失败且无人做成）时，延迟这么久补跑一次。
	RetryDelayMinutes int
	// RetryMaxPerDay 每类任务当日最多重试次数（缺省 1）。
	RetryMaxPerDay int
	// LedgerFile 任务台账落盘路径；空 = 不落盘（仅内存，重启即失）。
	LedgerFile string

	// TraeCheckinHours Trae 域签到排程小时（默认 [8]：Trae 每日 8 点刷新签到）。
	//
	// 与 CheckinHours 分开：CN/global 的签到小时由 config.schedule.checkin_hours
	// 控制，Trae 是另一套上游、另一个时间点，共用会让两者互相牵制。
	TraeCheckinHours []int
	// TraeCheckinDisabled 显式关闭 Trae 签到排程。
	// 缺省 false（启用）—— 无 Trae 账号时该任务遍历 0 账号即返回，不产生上游调用。
	TraeCheckinDisabled bool

	// TraeCheckin 执行一次 Trae 全量签到（逐账号 status→claim→积分）。
	//
	// 用函数注入而非直接 import internal/trae：调度器已有 Pool/Upstream 两组依赖，
	// 直接再依赖 trae 包会把"Trae 上游怎么打"的细节耦合进调度器；而注入让
	// **测试可以给一个假签到函数**，断言"派发到了 / 计数正确"而无需起 Trae 假上游。
	// nil = 未接线（Trae 签到退化为 no-op，不报错）。
	TraeCheckin func(ctx context.Context) (ok, already, fail, skipped int)

	// TraeCheckinOne 对**单个** trae 账号执行签到，返回该账号的 CheckinOutcome。
	//
	// ★ 用途（2.31）：让主「签到」动作（手动按钮 + 定时 checkin）**一并覆盖 trae 账号**，
	// 结果并入同一份逐账号回执。此前 CheckinAll 把非 WorkBuddy 域一律记 skipped
	// （"non-workbuddy realm"），用户点「签到」看到 trae 账号被跳过、以为签到坏了。
	//
	// 与 TraeCheckin（批量）分离：批量版给独立的 8 点排程用，单账号版给 CheckinAll
	// 内联用（CheckinAll 按账号遍历，天然是逐账号语境）。
	// nil = 未接线：trae 账号在 CheckinAll 里仍记 skipped（零回归）。
	TraeCheckinOne func(ctx context.Context, a *auth.Auth) CheckinOutcome

	// QoderCheckinHours Qoder 域（第 5 上游）签到排程小时（默认 [10]：Qoder 每日
	// 10:00(UTC+8) 轮换签到 campaign）。
	//
	// 与 CheckinHours / TraeCheckinHours 分开：Qoder 是另一套上游、另一个时间点，
	// 共用会让三者互相牵制。
	QoderCheckinHours []int
	// QoderCheckinDisabled 显式关闭 Qoder 签到排程。
	// 缺省 false（启用）—— 无 Qoder 账号时该任务遍历 0 账号即返回，不产生上游调用。
	QoderCheckinDisabled bool

	// QoderCheckin 执行一次 Qoder 全量签到（逐账号 campaigns→claim→积分）。
	// 用函数注入而非直接 import internal/qoder（同 TraeCheckin 的理由）。
	// nil = 未接线（Qoder 签到退化为 no-op，不报错）。
	QoderCheckin func(ctx context.Context) (ok, already, fail, skipped int)

	// QoderCheckinOne对**单个** qoder账号执行签到（供 CheckinAll内联）。
	// nil =未接线：qoder账号在 CheckinAll里仍记 skipped（零回归）。
	QoderCheckinOne func(ctx context.Context, a *auth.Auth) CheckinOutcome

	// MinimaxCheckinOne对**单个** minimax账号执行签到（供 CheckinAll内联）。
	//
	// ★它必须在 CheckinAll里**早于「顶层 refreshToken非空」判据**分派：
	// MiniMax的 token全在 minimax凭据段里，顶层 accessToken/refreshToken
	//恒为空 ——走那条判据会被当成 "no credentials"而永远签不到
	// （qoder因为把 token同时写到了顶层字段，所以没撞上这个坑）。
	//
	// nil =未接线：minimax账号在 CheckinAll里仍记 skipped（零回归）。
	MinimaxCheckinOne func(ctx context.Context, a *auth.Auth) CheckinOutcome

	// MonkeycodeCheckinOne 对**单个** monkeycode 账号执行签到（供 CheckinAll 内联）。
	//
	// 与 MinimaxCheckinOne 同因：本域 cookie/token 全在 monkeycode 凭据段里，
	// 顶层 accessToken/refreshToken 恒为空 —— 必须写在「顶层 refreshToken 非空」
	// 判据之前，否则永远被当成 no credentials 跳过。
	MonkeycodeCheckinOne func(ctx context.Context, a *auth.Auth) CheckinOutcome

	// XiaohuanxiongCheckinOne 对**单个**小浣熊账号执行签到（3.77）。
	//
	// ★与 minimax/monkeycode 同因：本域的 token 全在 xiaohuanxiong 凭据段里，
	// 顶层 accessToken/refreshToken 恒为空 —— 不在「顶层 refreshToken 非空」
	// 判据之前分派，会被当成 "no credentials" 而永远签不到。
	//
	// 本域签到是「GET setting_info + 双首登奖励」三步链（见 xiaohuanxiong.CheckinAll）。
	//
	// nil = 未接线：小浣熊账号在 CheckinAll 里仍记 skipped（零回归）。
	XiaohuanxiongCheckinOne func(ctx context.Context, a *auth.Auth) CheckinOutcome

	// LobsteraiCheckinOne 对**单个** LobsterAI 账号执行签到（3.77）。
	//
	// 同因：凭据在 lobsterai 段里，顶层恒空。
	// 本域签到是**三步链**（slot → context → check_in），见 lobsterai.Checkin。
	//
	// nil = 未接线：LobsterAI 账号在 CheckinAll 里仍记 skipped。
	LobsteraiCheckinOne func(ctx context.Context, a *auth.Auth) CheckinOutcome

	// NowFn 注入"当前时刻"（**仅测试用**，生产留 nil 走 time.Now）。
	//
	// ★ 为什么需要它（2.31 修的真实缺陷）★
	//
	// recordRun 原先直接调 time.Now()，于是「全灭 → 排重试」这条链路的
	// 时间基准不可控，测试在**每天 CST 23:55~00:00 这 5 分钟窗口内必然红**：
	// PlanRetry 的 RetryDelayMinutes=5 会把重试时刻推到次日，触发
	// taskledger 的 ReasonNextDay（跨日不排期）。这不是被测代码错，是
	// **时间不可注入**导致的 flaky —— 而 flaky 测试会训练人忽略红色。
	//
	// 注入点放在 Config 而不是包级变量：包级 var 在并行测试间会互相污染
	// （t.Parallel 下 race），而 Config 是每个 Scheduler 实例自己的。
	//
	// ⚠️ 只影响 recordRun 的完成时刻判定（重试排期基准）。主循环的
	// nextWake 等仍走 time.Now —— 那是真实调度语义，不该被测试时钟改写。
	NowFn func() time.Time
}

// Scheduler 调度器。
type Scheduler struct {
	cfg Config

	// mu/adoptTried 领养当日失败记录：uid → 自然日（CST）。门槛未达的账号当日不再重试，
	// 避免同日多趟对上游重试轰炸；进程重启即清零（无需持久化）。
	mu         sync.Mutex
	adoptTried map[string]string

	// rewardClaimed 连登奖励按自然日（CST）领取标记：uid → 当日日期。已领/已尝试的账号
	// 当日不再重打 redeem（领取类写操作按天幂等，避免对上游重复写请求）；自然日 00:00
	// CST 重置（上游增长体系按 CST 自然日刷新，见 travelDay/cstZone）。进程重启即清零
	// （服务端幂等兜底：重启后当日重复 redeem 会拿 409 正常态，无副作用）。
	rewardClaimed map[string]string

	// checkinMu 串行化签到：定时入口与手动触发互斥，避免同一时刻重复打上游签到接口。
	checkinMu sync.Mutex

	// ledger 任务执行台账（2.28 从上游移植）：每类任务「最近一轮」的结构化结果
	// + 当日失败重试排期。nil 表示未启用（零值 Scheduler / 测试），
	// 此时 recordRun 只返回记录不落账、takeRetryTrigger 恒 false。
	ledger *taskledger.Store
}

// RunTaskNow 执行一类任务**并记台账**（手动/一键入口用）。
//
// ── 为什么需要这个公开入口（2.28 移植时补）──────────────────────
// dispatch 是**定时轮**的记账点，而手动触发走的是另一条路：
// job 子系统（/admin/jobs/{kind}）直接调 RunXxxNow()，**绕过 dispatch**。
// 于是"我点了一键签到"在台账里查不到 —— 而这恰恰是运维最想对账的场景
// （"刚点的那次到底成没成"）。
//
// 本方法把 runTask + recordRun 暴露给 server 层，触发源固定为 manual：
//   - 人工触发**不排重试**（运维自己会判断要不要再点，见 recordRun 注释）；
//   - 但仍然**写台账**，让 /status 的 task_ledger 与 /metrics 的任务指标
//     能反映手动轮次。
//
// kind 用字符串（与 job 子系统的 kind 命名一致），未知 kind 返回 false。
// 互斥责任仍在新调用方：本方法不做并发保护（与 runSchedulerJob 的既有约定一致，
// 见 server/admin_ops.go 的注释）。
func (s *Scheduler) RunTaskNow(name string) bool {
	k, ok := kindByName(name)
	if !ok {
		return false
	}
	started := time.Now()
	t := s.runTask(context.Background(), k)
	s.recordRun(k, triggerManual, started, t)
	return true
}

// RecordManualCheckin 为**手动触发的签到轮**补记一次台账。
//
// 存在的理由：job 子系统（/admin/jobs/checkin）与一键完成里的签到段都要
// CheckinAll 的**逐号返回值**去填面板结果行，因此不能改用 RunTaskNow
// （那会丢掉返回值）。于是这里把"已经跑完的那一轮"按同一套 tally 口径补记账，
// 让手动轮也出现在 /status 的 task_ledger 与 /metrics 的任务指标里。
//
// 触发源固定 manual → 不排重试（与 RunTaskNow 同语义）。
// outs/err 就是 CheckinAll 的原始返回值，本方法**不再跑任何任务**、只记账。
func (s *Scheduler) RecordManualCheckin(outs []CheckinOutcome, err error) {
	if s == nil {
		return
	}
	// 与 dispatch 里的 checkin 分支同口径：err==nil 才算正常轮，
	// ErrBusy 走 tallyFromCheckin 的 note 分支（不计失败、不进全灭判据）。
	s.recordRun(taskCheckin, triggerManual, time.Now(), tallyFromCheckin(outs, err, false))
}

// Runs 返回任务台账的只读快照（供 /status 与 /metrics 渲染）。
// 未启用台账时返回 nil —— 调用方据此省略该段（零回归）。
//
// 方法名与签名对齐 server.TaskLedgerReader：*Scheduler 因此**结构上直接满足**
// 那个窄接口，main 里不必写适配器（少一层间接，也少一处会漂移的字段映射）。
func (s *Scheduler) Runs() map[string]taskledger.Run {
	if s == nil || s.ledger == nil {
		return nil
	}
	return s.ledger.Runs()
}

// RetryStates 返回当日重试状态快照（供 /status 观测）。未启用时 nil。
func (s *Scheduler) RetryStates() map[string]taskledger.RetryState {
	if s == nil || s.ledger == nil {
		return nil
	}
	return s.ledger.RetryStates()
}

// LastSlots 各类任务最近一次被标记的槽位（3.61）。nil 台账返回 nil。
//
// 方法名与签名对齐 server.TaskLedgerReader：*Scheduler 结构上直接满足该接口，
// main 里不必写适配器。
func (s *Scheduler) LastSlots() map[string]string {
	if s == nil || s.ledger == nil {
		return nil
	}
	return s.ledger.LastSlots()
}

// New 构建。
func New(cfg Config) *Scheduler {
	if len(cfg.CheckinHours) == 0 {
		cfg.CheckinHours = []int{9, 21}
	}
	if len(cfg.TravelHours) == 0 {
		cfg.TravelHours = []int{9, 21}
	}
	if len(cfg.ActivityHours) == 0 {
		cfg.ActivityHours = []int{10}
	}
	if len(cfg.KeepaliveHours) == 0 {
		cfg.KeepaliveHours = []int{22}
	}
	if len(cfg.SchoolHours) == 0 {
		cfg.SchoolHours = []int{12}
	}
	if len(cfg.CatHours) == 0 {
		cfg.CatHours = []int{1}
	}
	// Trae 签到默认 8 点（Trae 每日 8 点刷新签到额度）。无 trae 账号时该任务
	// 遍历 0 账号即返回，不产生上游调用 —— 故"默认开"对纯 CN 部署零影响。
	if len(cfg.TraeCheckinHours) == 0 {
		cfg.TraeCheckinHours = []int{8}
	}
	// Qoder 签到默认 10 点（Qoder 每日 10:00(UTC+8) 轮换签到 campaign）。
	// 无 qoder 账号时该任务遍历 0 账号即返回，对纯 CN 部署零影响。
	if len(cfg.QoderCheckinHours) == 0 {
		cfg.QoderCheckinHours = []int{10}
	}
	// 0/缺省 = 1 条（兼容旧行为：每号每天 1 条上报点亮连登）。
	if cfg.ActivityReportCount <= 0 {
		cfg.ActivityReportCount = 1
	}
	// 当日失败重试缺省值：RetryMaxPerDay 缺省 1；RetryDelayMinutes **保持 0**
	// （0 = 关闭重试，与上游一致：重试是可选能力，缺省不开）。
	if cfg.RetryMaxPerDay <= 0 {
		cfg.RetryMaxPerDay = 1
	}
	s := &Scheduler{cfg: cfg, adoptTried: make(map[string]string), rewardClaimed: make(map[string]string)}
	// 台账（可选落盘）：LedgerFile 非空才建 Store —— 空则 s.ledger 为 nil，
	// 全部台账路径退化为 no-op（零行为变化）。
	if cfg.LedgerFile != "" {
		s.ledger = taskledger.New(cfg.LedgerFile)
	}
	return s
}

// checkinRefreshSkew 签到前判定"token 是否临近过期"的时间窗口（10 分钟）。
// 长时间停机/容器长期停跑后 access token 往往已过期，不先刷新则签到必然 401 白跑。
const checkinRefreshSkew = 10 * time.Minute

// CheckinStatus 单账号签到结果状态。
type CheckinStatus string

const (
	CheckinOK      CheckinStatus = "ok"      // 签到成功
	CheckinAlready CheckinStatus = "already" // 上游判定今天已签到（幂等重复，视为正常）
	CheckinFail    CheckinStatus = "fail"    // 刷新 token / 签到 / 余额查询失败
	CheckinSkipped CheckinStatus = "skipped" // 禁用账号或无有效凭证，未参与
)

// CheckinOutcome 单账号签到结果（供手动签到回执与日志汇总）。
type CheckinOutcome struct {
	UID      string        `json:"uid"`
	Nickname string        `json:"nickname,omitempty"`
	Status   CheckinStatus `json:"status"`
	Credits  *int64        `json:"credits,omitempty"` // 签到后余额（余额查询成功才有值）
	Detail   string        `json:"detail,omitempty"`  // 失败/跳过原因（"已签到"不填）
}

// ErrBusy 已有一次签到正在执行（手动入口与定时撞车）。
var ErrBusy = errors.New("checkin already running")

// nextFire 返回 now 之后最近的一个整点触发时间；hours 为本地小时（0-23）。
func nextFire(now time.Time, hours []int) time.Time {
	var earliest time.Time
	for _, h := range hours {
		t := time.Date(now.Year(), now.Month(), now.Day(), h, 0, 0, 0, now.Location())
		if !t.After(now) {
			t = t.Add(24 * time.Hour)
		}
		if earliest.IsZero() || t.Before(earliest) {
			earliest = t
		}
	}
	return earliest
}

// taskKind 调度任务类型。
type taskKind int

const (
	taskCheckin taskKind = iota
	taskTravel
	taskActivity
	taskKeepalive
	taskSchool
	taskCat
	// taskTraeCheckin Trae（第 4 域）签到：与 CN 签到（taskCheckin）**分开排程**，
	// 因为 Trae 签到时间（默认 8 点）与 CN/global 的 CheckinHours（[0] 或 [9,21]）
	// 不同，且打的是另一套上游（api.trae.cn）。合并进 taskCheckin 会让"CN 签到 0 点、
	// Trae 签到 8 点"这件事无法表达。
	//
	// 单列一类还顺带让它能吃到既有全部机制：补跑（runCatchUp 按类查 lastSlot）、
	// 当日失败重试（recordRun 全灭判据）、/status 的 task_ledger 与 /metrics 指标。
	taskTraeCheckin
	// taskQoderCheckin Qoder（第 5 域）签到：同 trae 的理由单列——打的是
	// openapi.qoder.com.cn/.sh，签到窗口在每日 10:00(UTC+8) 轮换，与其它域不同。
	taskQoderCheckin
)

// String 返回任务类的稳定名字（2.28 移植台账时补齐）。
//
// 这些字符串会**落进台账文件**并出现在 /status 里，所以必须是稳定字面量、
// 且与 config 的 schedule.*_enabled 键名、kindByName 的反查表严格一致 ——
// 三处任何一处对不上，就会表现为「台账里有个谁也不认识的 kind」。
//
// 上游注释提到它还兼作抖动散列的种子（本项目未移植 jitter，见 README-源码包）。
// 不要用 iota 数值：数值会随枚举顺序调整而变，名字不会，且日志里可读。
func (k taskKind) String() string {
	switch k {
	case taskCheckin:
		return "checkin"
	case taskTravel:
		return "travel"
	case taskActivity:
		return "activity"
	case taskKeepalive:
		return "keepalive"
	case taskSchool:
		return "school"
	case taskCat:
		return "cat"
	case taskTraeCheckin:
		return "trae_checkin"
	case taskQoderCheckin:
		return "qoder_checkin"
	}
	return "unknown"
}

// nextWake 返回 now 之后最近的唤醒时刻，以及该时刻需要执行的全部任务。
// 多类任务若配到同一小时（如签到与旅行都含 9），该时刻多类任务需一并执行。
// 已显式禁用的任务不进候选（nextFire 对其零值返回零时间，nextWake 再跳过零时点）。
func (s *Scheduler) nextWake(now time.Time) (time.Time, []taskKind) {
	type slot struct {
		at   time.Time
		kind taskKind
	}
	var slots []slot
	if !s.cfg.CheckinDisabled {
		slots = append(slots, slot{nextFire(now, s.cfg.CheckinHours), taskCheckin})
	}
	if !s.cfg.TravelDisabled {
		slots = append(slots, slot{nextFire(now, s.cfg.TravelHours), taskTravel})
	}
	if !s.cfg.ActivityDisabled {
		slots = append(slots, slot{nextFire(now, s.cfg.ActivityHours), taskActivity})
	}
	if !s.cfg.KeepaliveDisabled {
		slots = append(slots, slot{nextFire(now, s.cfg.KeepaliveHours), taskKeepalive})
	}
	if !s.cfg.SchoolDisabled {
		slots = append(slots, slot{nextFire(now, s.cfg.SchoolHours), taskSchool})
	}
	if !s.cfg.CatDisabled {
		slots = append(slots, slot{nextFire(now, s.cfg.CatHours), taskCat})
	}
	if !s.cfg.TraeCheckinDisabled {
		slots = append(slots, slot{nextFire(now, s.cfg.TraeCheckinHours), taskTraeCheckin})
	}
	if !s.cfg.QoderCheckinDisabled {
		slots = append(slots, slot{nextFire(now, s.cfg.QoderCheckinHours), taskQoderCheckin})
	}
	var earliest time.Time
	for _, sl := range slots {
		if sl.at.IsZero() {
			continue
		}
		if earliest.IsZero() || sl.at.Before(earliest) {
			earliest = sl.at
		}
	}
	// 已排定的当日失败重试也要能唤醒主循环（2.28 移植）：
	//
	// 没有这一段，重试就永远不会执行 —— 重试时刻是「失败后 +RetryDelayMinutes」，
	// 与任何正常整点槽位都不重合，主循环睡到下一个整点才醒，那时重试早已过期。
	// 用 ArmedRetries（而非 ConsumeRetry）取计划时刻：唤醒计算必须**看见未来**，
	// 消费才只吃到现在（两者分工见 ledger.go 的 takeRetryTrigger 注释）。
	//
	// 已禁用任务的重试不进候选：任务被关掉了就不该被自动重跑。
	if s.ledger != nil {
		for kind, at := range s.ledger.ArmedRetries(now) {
			if k, ok := kindByName(kind); !ok || s.kindDisabled(k) {
				continue
			}
			if earliest.IsZero() || at.Before(earliest) {
				earliest = at
			}
		}
	}
	if earliest.IsZero() {
		return time.Time{}, nil
	}
	var kinds []taskKind
	for _, sl := range slots {
		if !sl.at.IsZero() && sl.at.Equal(earliest) {
			kinds = append(kinds, sl.kind)
		}
	}
	// 到点的重试加入本轮执行列表（与正常槽位重合时一并跑，不重复添加）。
	if s.ledger != nil {
		for kind, at := range s.ledger.ArmedRetries(now) {
			k, ok := kindByName(kind)
			if !ok || s.kindDisabled(k) || !at.Equal(earliest) {
				continue
			}
			dup := false
			for _, existing := range kinds {
				if existing == k {
					dup = true
					break
				}
			}
			if !dup {
				kinds = append(kinds, k)
			}
		}
	}
	return earliest, kinds
}

// wakeupGraceDelay 迟到唤醒补跑的派发前网络宽限：Windows Modern Standby exit 后
// 网络栈/DNS 1-2s 才恢复（issue #152 实测 dial tcp lookup no such host 与
// Kernel-Power 507 standby exit ≤1s 重合），宽限 5s 覆盖 90%+ 唤醒场景。
// 只对迟到补跑生效（准点触发零延迟），零配置（分析报告裁定全套配置不成比例）。
// 测试可缩短（与 travelAccountDelay「测试可置 0」同口径）。
//
// 与三个限速旋钮同理，用 atomic 存取：本值被调度循环 goroutine 读，
// 测试在别的 goroutine 写，裸 var 会被 -race 判成数据竞争。
var wakeupGraceDelayNanos atomic.Int64

func init() { wakeupGraceDelayNanos.Store(int64(5 * time.Second)) }

// wakeupGrace 读取宽限期。
func wakeupGrace() time.Duration { return time.Duration(wakeupGraceDelayNanos.Load()) }

// setWakeupGrace 供测试缩短宽限期。
func setWakeupGrace(d time.Duration) { wakeupGraceDelayNanos.Store(int64(d)) }

// wakeupLateThreshold 迟到判定阈值：now 晚于槽位计划时刻超过 1s 才算迟到补跑。
// 毫秒级抖动（timer 正常触发的偏移量级）不算，避免准点触发被误宽限。
const wakeupLateThreshold = 1 * time.Second

// awaitWakeupGrace 迟到唤醒补跑派发前的网络宽限：槽位时刻已过点超过阈值
// （机器刚从睡眠唤醒）时先等满 wakeupGraceDelay 让网络栈/DNS 就绪再派发。
// 准点/阈值内抖动零延迟直接放行。ctx 取消立即返回 false（优雅停机不等宽限睡满，
// 本批放弃，下轮 nextWake 照旧从"现在"起算）。返回是否继续派发。
func awaitWakeupGrace(ctx context.Context, planned time.Time) bool {
	if late := time.Since(planned); late <= wakeupLateThreshold {
		return ctx.Err() == nil // 准点触发：零延迟放行
	}
	log.Printf("wakeup grace %s: late catch-up for slot %s", wakeupGrace(), planned.Format("15:04"))
	return sleepCtx(ctx, wakeupGrace())
}

// runCatchUp 启动补跑：补齐"进程不在线期间错过的整点槽位"。
//
// ── 为什么需要它（2.30）──────────────────────────────────────────────
//
// 原实现的 nextFire 只取**现在之后**的最近槽位：
//
//	t := time.Date(..., h, 0, 0, 0, ...)
//	if !t.After(now) { t = t.Add(24 * time.Hour) }   // 错过就跳明天
//
// 于是手机没开机 / 网关没跑时，当天那个整点就被永久跳过 —— 用户视角是
// 「错过 8 点，今天就不签到了」。手机端进程本来就时开时关，这个洞必须补。
//
// ── 判定与去重 ───────────────────────────────────────────────────────
//
// 靠 ledger 的 lastSlot（上次触发记录）判断，而不是内存标志：重启后仍有效。
// 判据见 taskledger.SlotMissed —— 只有「记录是更早的自然日且今天该小时已过」
// 才补，首次部署不补（避免升级后突然补一堆历史任务）。
//
// ── 为什么只补每一类的**最后一个**已过槽位 ───────────────────────────
//
// 一天可能有多个槽位（如签到 [0,21]）。若进程关机两天，理论上缺 4 个槽位 ——
// 但补跑全部会导致同一任务被连打多次（上游看着像刷量，且无意义：签到本来就
// 幂等，多补几次也只有第一次有效果）。故只补「最近一个已过的槽位」。
func (s *Scheduler) runCatchUp(ctx context.Context) {
	if s.ledger == nil {
		return // 台账未启用：无从判断"今天跑没跑"，不补（避免重复触发）
	}
	now := time.Now()
	type pair struct {
		kind  taskKind
		hours []int
		dsp   bool
	}
	groups := []pair{
		{taskCheckin, s.cfg.CheckinHours, s.cfg.CheckinDisabled},
		{taskTravel, s.cfg.TravelHours, s.cfg.TravelDisabled},
		{taskActivity, s.cfg.ActivityHours, s.cfg.ActivityDisabled},
		{taskKeepalive, s.cfg.KeepaliveHours, s.cfg.KeepaliveDisabled},
		{taskSchool, s.cfg.SchoolHours, s.cfg.SchoolDisabled},
		{taskCat, s.cfg.CatHours, s.cfg.CatDisabled},
		{taskTraeCheckin, s.cfg.TraeCheckinHours, s.cfg.TraeCheckinDisabled},
		{taskQoderCheckin, s.cfg.QoderCheckinHours, s.cfg.QoderCheckinDisabled},
	}
	var due []taskKind
	var marks []catchUpMark // 补跑完成后要回填的「昨天槽位」（3.61b）
	for _, g := range groups {
		if g.dsp || len(g.hours) == 0 {
			continue
		}
		// 取"今天已过的最大小时"作为要补的槽位（未来槽位交给正常排程）。
		best := -1
		for _, h := range g.hours {
			if h < 0 || h > 23 {
				continue
			}
			slot := time.Date(now.Year(), now.Month(), now.Day(), h, 0, 0, 0, now.Location())
			if !slot.After(now) && h > best {
				best = h
			}
		}
		if best < 0 {
			// ★ 3.36：今天槽位都还没到（典型：凌晨 0~9 点开机）。此时要回头看
			//**昨天最后一个槽位**有没有漏 —— 否则「21:00 关机、次日凌晨开机」
			// 这个每天都在发生的场景会让昨晚那档永久丢失（3.35 只修了同一天内）。
			//
			// 只补昨天最后一个槽位，不补更早：签到类任务是幂等的，但往上追多日
			// 只会连打上游（看着像刷量），且补签历史日的收益本来就不存在。
			yday := now.AddDate(0, 0, -1)
			ybest := -1
			for _, h := range g.hours {
				if h >= 0 && h <= 23 && h > ybest {
					ybest = h
				}
			}
			if ybest >= 0 && s.ledger.SlotMissedOn(kindName(g.kind), yday, now, ybest) {
				log.Printf("[scheduler] 补跑：%s 昨日 %02d:00 槽位错过（进程当时不在线），立即执行",
					kindName(g.kind), ybest)
				due = append(due, g.kind)
				// ★ 补跑也要在跑完后**标记昨天的槽位**（3.61b）。
				//
				// 不标的话每次启动都会重复补同一档：实测 last_slots.keepalive
				// 一直停在 2026-11-29|22，而 3.59 的启动日志已经出现过
				// "补跑：keepalive 昨日 22:00" —— 说明跑了但没记，下次开机又跑一遍，
				// 每次都白打一轮上游。
				//
				// 为什么不能靠 dispatch 里的 MarkSlot：它按 `started`（=现在）取
				// lastDueHour，14:10 启动时 22 点还没到 → 返回 -1 → 不标记。
				// 所以这里显式记到 yday 上，用 ybest作为小时。
				marks = append(marks, catchUpMark{kind: g.kind, day: yday, hour: ybest})
			}
			continue // 今天的槽位还没到，交给正常排程
		}
		if s.ledger.SlotMissed(kindName(g.kind), now, best) {
			log.Printf("[scheduler] 补跑：%s 今日 %02d:00 槽位错过（进程当时不在线），立即执行", kindName(g.kind), best)
			due = append(due, g.kind)
		}
	}
	if len(due) == 0 {
		return
	}
	// 复用 runBatch（并行派发 + 等收尾）：补跑与正常触发走同一条执行路径，
	// 台账/重试/日志口径天然一致，不另写一套。
	s.runBatch(ctx, due)
	// 补跑收尾后再标记「昨天那档已补」，避免下次启动重复补跑（3.61b）。
	for _, m := range marks {
		s.ledger.MarkSlot(kindName(m.kind), m.day, m.hour)
	}
}

// catchUpMark 记一笔「补跑完成后要回填的槽位」：目标是**昨天**那一天。
type catchUpMark struct {
	kind taskKind
	day  time.Time
	hour int
}

// Run 主循环，阻塞直到 ctx 取消。
func (s *Scheduler) Run(ctx context.Context) {
	// ★ 启动补跑（2.30）：必须放在主循环之前、且与 ctx 绑定 —— 关机跨过槽位
	// 是手机端的常态，不补的话"今天"就白过了。
	s.runCatchUp(ctx)
	for {
		next, kinds := s.nextWake(time.Now())
		if next.IsZero() {
			// 六类任务全部禁用：不空转，只等退出信号。
			<-ctx.Done()
			return
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			// 到点任务在排程时确定（不依赖唤醒时刻的小时数），迟到唤醒也不会漏跑。
			// 迟到唤醒（睡眠跨过槽位时刻，timer 在唤醒瞬间才到期）先等网络宽限：
			// 唤醒瞬间 DNS 未就绪，零宽限派发等于把唯一一次补跑机会打在注定失败
			// 的窗口里（issue #152）；准点触发零延迟不受影响。
			if !awaitWakeupGrace(ctx, next) {
				return // ctx 取消：放弃本批，优雅退出
			}
			// 唤醒时全部并行派发：每类一个 goroutine，慢任务族（如活跃上报
			// 54 号 × 5 条 ≈ 7-8 分钟睡眠）不再阻塞同槽其他任务族；返回前
			// 等全部任务收尾（下一轮 nextWake 照旧从"现在"起算，多轮重叠
			// 的风险与串行版相同——nextWake 只挑现在之后的时点）。
			s.runBatch(ctx, kinds)
		}
	}
}

// runBatch 并行派发一批任务（同一唤醒时刻的多类任务），等全部完成返回。
// 供 Run 主循环与测试使用；ctx 取消时由各任务内部的 sleepCtx 快速收尾。
func (s *Scheduler) runBatch(ctx context.Context, kinds []taskKind) {
	var wg sync.WaitGroup
	for _, k := range kinds {
		wg.Add(1)
		go func(k taskKind) {
			defer wg.Done()
			s.dispatch(ctx, k)
		}(k)
	}
	wg.Wait()
}

// dispatch 按任务类型分发到对应执行函数。脚本类（school/cat）失败只记 WARN、
// 不影响其余任务继续执行（与现有各任务"单账号失败不阻断遍历"同口径）。
// ctx 传导给带账号间限速的遍历（取消时立即放弃剩余账号），纯脚本类任务不感知。
//
// 2.28 起本函数同时负责**任务台账记账**：开始时刻记下，跑完按可得的汇总信息
// 填 runTally 交给 recordRun（写台账 + 必要时排当日重试）。
// 记账失败绝不能影响任务本身 —— 台账是观测，任务才是本体，
// 所以 runTask 里任何 panic 都不吞、但记账路径保持只读/幂等。
func (s *Scheduler) dispatch(ctx context.Context, k taskKind) {
	started := time.Now()
	trigger := triggerSchedule
	if s.takeRetryTrigger(k, started) {
		trigger = triggerRetry
	}
	// ★ 槽位标记必须放在**任务真正跑完之后**（3.61 修，事故复盘见下）。
	//
	// 原设计（2.30）把它放在 runTask **之前**，理由是「补跑的语义是『这个时刻的
	// 任务没跑过』而非『跑成功了』，放之后会让跑挂的槽位被重复补跑，与 PlanRetry
	// 叠成双重触发」。
	//
	// 这个理由在服务器上成立，在**手机上是错的**：dispatch 由 timer 触发，
	// MarkSlot 是一次立刻落盘的小 IO；紧随其后的 runTask 要打上游、耗时几秒到
	// 几十秒。而手机在息屏/后台时会被系统冻结（本机实测 App Standby
	// bucket=5 NEVER，前台服务也会被冻）。于是常见的真实序列是：
	//
	//   MarkSlot 落盘成功 → runTask 开始 → 进程被冻结 → 任务永远做不完
	//   → recordRun 没执行 → 但槽位已标记"跑过" → 补跑判定认为已签
	//   → **当天永久漏签，台账看起来还一切正常**
	//
	// 实测证据：12-03 00:00 槽位就是这么丢的 —— lastSlot 已是 12-03|0
	// （所以启动补跑不补），而 runs.checkin 仍停在 12-01（根本没跑完）。
	//
	// 权衡：后标记的代价是「跑成功但落盘失败」时会重复补跑一次。签到类任务本身
	// 幂等（already 分支无害），重复一次的损失远小于整天不签。
	// panic 也一并兜住：否则 goroutine 直接崩，recordRun 与标记全部丢失。
	// 只有**没 panic 地跑完**才标记槽位。
	//
	// panic = 任务在中途崩了（含 nil 指针、越界这类真故障），这一轮显然没完成，
	// 必须让下次启动/下次判定能补跑。若此时也 MarkSlot，就又回到"跑挂了却
	// 当成跑过"的老毛病。反之，正常返回但结果全 fail 时**仍然标记** ——
	// 失败重试由 PlanRetry 负责，这里再叠加一次补跑就是双重触发。
	var t runTally
	finished := true
	func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[scheduler] %s 执行 panic（已兜住，按失败记账，不标记槽位）: %v", kindName(k), r)
				t = runTally{}
				finished = false
			}
		}()
		t = s.runTask(ctx, k)
	}()
	s.recordRun(k, trigger, started, t)
	if s.ledger != nil && finished {
		if h := lastDueHour(started, s.hoursFor(k)); h >= 0 {
			s.ledger.MarkSlot(kindName(k), started, h)
		}
	}
}

// lastDueHour 返回 hours 中"不晚于 t 的最大小时"；没有（全在未来）返回 -1。
//
// 与 runCatchUp 里的 best 取法同源：两处必须一致，否则正常触发记的槽位键
// 与补跑查询的键对不上，重启后会重复补跑。
func lastDueHour(t time.Time, hours []int) int {
	best := -1
	for _, h := range hours {
		if h < 0 || h > 23 {
			continue
		}
		slot := time.Date(t.Year(), t.Month(), t.Day(), h, 0, 0, 0, t.Location())
		if !slot.After(t) && h > best {
			best = h
		}
	}
	return best
}

// hoursFor 取某类任务配置的排程小时（dispatch 记槽位用）。
func (s *Scheduler) hoursFor(k taskKind) []int {
	switch k {
	case taskCheckin:
		return s.cfg.CheckinHours
	case taskTravel:
		return s.cfg.TravelHours
	case taskActivity:
		return s.cfg.ActivityHours
	case taskKeepalive:
		return s.cfg.KeepaliveHours
	case taskSchool:
		return s.cfg.SchoolHours
	case taskCat:
		return s.cfg.CatHours
	case taskTraeCheckin:
		return s.cfg.TraeCheckinHours
	case taskQoderCheckin:
		return s.cfg.QoderCheckinHours
	}
	return nil
}

// runTask 执行一类任务并返回其计数（台账数据源）。
//
// 各任务的**计数来源分两档**（见 ledger.go 头注的"低成本近似"说明）：
//   - checkin：CheckinAll 有结构化返回值（[]CheckinOutcome），逐账号精确折算；
//   - 其余：既有实现没有结构化返回值，只能记「跑过了 / 整体失败」。
//     它们各自的逐账号结果仍照旧打在日志里（本次移植不改那条链路）。
func (s *Scheduler) runTask(ctx context.Context, k taskKind) runTally {
	interrupted := ctx.Err() != nil
	switch k {
	case taskCheckin:
		outs, err := s.CheckinAll()
		return tallyFromCheckin(outs, err, err == nil && ctx.Err() != nil)
	case taskTravel:
		s.runTravel(ctx)
		return tallyFromCounts(0, 0, 0, 0, nil, interrupted)
	case taskActivity:
		s.runActivity(ctx)
		return tallyFromCounts(0, 0, 0, 0, nil, interrupted)
	case taskKeepalive:
		s.RunKeepaliveNow()
		return tallyFromCounts(0, 0, 0, 0, nil, interrupted)
	case taskSchool:
		s.RunSchoolNow()
		return tallyFromCounts(0, 0, 0, 0, nil, interrupted)
	case taskCat:
		s.RunCatNow()
		return tallyFromCounts(0, 0, 0, 0, nil, interrupted)
	case taskTraeCheckin:
		return s.runTraeCheckin(ctx)
	case taskQoderCheckin:
		return s.runQoderCheckin(ctx)
	}
	return runTally{interrupted: interrupted}
}

// RunCheckinNow 定时触发的立即签到：逐账号结果由 CheckinAll 记日志，此处只兜住"撞车跳过"。
func (s *Scheduler) RunCheckinNow() {
	if _, err := s.CheckinAll(); err != nil {
		log.Printf("scheduled checkin skipped: %v", err)
	}
}

// runTraeCheckin 执行 Trae 域签到并把逐账号计数折成台账口径。
//
// Trae 上游（api.trae.cn）与 WorkBuddy 完全不同，故不在 CheckinAll 内处理——
// 那会把两套上游揉进一个函数。这里只调注入的 TraeCheckin 回调，由 main 侧
// 接线真正的 Trae 实现（保持 scheduler 不依赖 internal/trae）。
//
// 未接线（TraeCheckin==nil）时记一条"未接线"note 并返回。**不计失败**：
// 无 Trae 账号时的常态是"什么都没发生"，不该进全灭判据触发无意义的当日重试。
func (s *Scheduler) runTraeCheckin(ctx context.Context) runTally {
	if s.cfg.TraeCheckin == nil {
		return runTally{note: "trae checkin not wired"}
	}
	ok, already, fail, skipped := s.cfg.TraeCheckin(ctx)
	return tallyFromCounts(ok, already, fail, skipped, nil, ctx.Err() != nil)
}

// runQoderCheckin 执行 Qoder 域签到并把逐账号计数折成台账口径。
//
// 与 runTraeCheckin 同构：Qoder 上游（openapi.qoder.com.cn/.sh）与 WorkBuddy
// 完全不同，故只调注入的 QoderCheckin 回调，由 main 侧接线真正的实现
// （保持 scheduler 不依赖 internal/qoder）。
//
// 未接线（QoderCheckin==nil）时记一条"未接线"note 并返回，**不计失败**。
func (s *Scheduler) runQoderCheckin(ctx context.Context) runTally {
	if s.cfg.QoderCheckin == nil {
		return runTally{note: "qoder checkin not wired"}
	}
	ok, already, fail, skipped := s.cfg.QoderCheckin(ctx)
	return tallyFromCounts(ok, already, fail, skipped, nil, ctx.Err() != nil)
}

// CheckinAll 全量签到：按需刷新 token → daily-checkin → 查余额 → 解冻冷却账号。
// 冷却中的账号也参与（签到就是为了解冻它们）；禁用的跳过。
// 同一时刻只允许一次签到在跑，重复调用返回 ErrBusy（防止手动触发与定时撞车重复打上游）。
//
// session dead 走 Pool.NoteSessionDead 的**连续计数**语义（与 keepalive 一致）：
// 一次刷新失败不再立即杀号，连续 sessionDeadThreshold 次才禁用，刷新成功清计数。
func (s *Scheduler) CheckinAll() ([]CheckinOutcome, error) {
	if !s.checkinMu.TryLock() {
		return nil, ErrBusy
	}
	defer s.checkinMu.Unlock()

	statuses := s.cfg.Pool.List()
	out := make([]CheckinOutcome, 0, len(statuses))
	var okN, alreadyN, failN, skipN int
	for _, st := range statuses {
		oc := CheckinOutcome{UID: st.UID, Nickname: st.Nickname}
		if st.Disabled {
			oc.Status, oc.Detail = CheckinSkipped, "disabled"
			skipN++
			out = append(out, oc)
			continue
		}
		a := s.cfg.Pool.AuthByUID(st.UID)
		// ★ minimax必须在「顶层 refreshToken非空」判据**之前**分派。
		//
		//它的 token全在 minimax凭据段里，顶层 accessToken/refreshToken恒为空
		// ——走下面那关会被当成 "no credentials"而永远签不到（qoder因为把 token
		//同时写到了顶层字段，所以没撞上这个坑；minimax刻意不复制 token，避免两处
		//真相源漂移）。
		if a != nil && a.Realm() == "minimax" {
			if s.cfg.MinimaxCheckinOne == nil {
				oc.Status, oc.Detail = CheckinSkipped, "minimax未接线"
				skipN++
			} else {
				oc = s.cfg.MinimaxCheckinOne(context.Background(), a)
				switch oc.Status {
				case CheckinOK:
					okN++
				case CheckinAlready:
					alreadyN++
				case CheckinSkipped:
					skipN++
				default:
					failN++
				}
			}
			out = append(out, oc)
			continue
		}
		// monkeycode 同理（3.45）：cookie 在段里，顶层恒空。
		// 两个站是两个域（.com / .net），但签到逻辑一样：各用各的 cookie 打各自的站。
		if a != nil && (a.Realm() == "monkeycode" || a.Realm() == "monkeycode-intl") {
			if s.cfg.MonkeycodeCheckinOne == nil {
				oc.Status, oc.Detail = CheckinSkipped, "monkeycode 未接线"
				skipN++
			} else {
				oc = s.cfg.MonkeycodeCheckinOne(context.Background(), a)
				switch oc.Status {
				case CheckinOK:
					okN++
				case CheckinAlready:
					alreadyN++
				case CheckinSkipped:
					skipN++
				default:
					failN++
				}
			}
			out = append(out, oc)
			continue
		}
		// xiaohuanxiong / lobsterai（3.77）：同一族 —— 凭据在段里，顶层恒空。
		//
		// 这两个域的签到语义与 WorkBuddy 完全不同：
		//   · 小浣熊是「GET setting_info 触发每日 300 积分」+ 双首登奖励
		//   · LobsterAI 是「slot → context → check_in」三步链
		// 所以必须各自走自己的 CheckinOne，不能落到下面 WorkBuddy 那条链。
		if a != nil && (a.Realm() == "xiaohuanxiong" || a.Realm() == "lobsterai") {
			var fn func(context.Context, *auth.Auth) CheckinOutcome
			var name string
			if a.Realm() == "xiaohuanxiong" {
				fn, name = s.cfg.XiaohuanxiongCheckinOne, "xiaohuanxiong"
			} else {
				fn, name = s.cfg.LobsteraiCheckinOne, "lobsterai"
			}
			if fn == nil {
				oc.Status, oc.Detail = CheckinSkipped, name+" 未接线"
				skipN++
			} else {
				oc = fn(context.Background(), a)
				switch oc.Status {
				case CheckinOK:
					okN++
				case CheckinAlready:
					alreadyN++
				case CheckinSkipped:
					skipN++
				default:
					failN++
				}
			}
			out = append(out, oc)
			continue
		}
		// ★3.80：未知域拦截（运行期兜底）。
		//
		//上面各域的分派是逐个 if写的，加域时忘记补分支的后果极隐蔽：
		//新域账号带着 refreshToken通过下面那关 →走到 WorkBuddy链 →
		//打 daily-checkin到错误的上游 →401 →喂连败 →账号慢慢被判死。
		//
		//所以这里先问一句「这个域认识吗」，不认识就直接 skip并打 WARN，
		//绝不让请求打到错误的上游。（配套穷举测试见 checkin_dispatch_test.go）
		if a != nil && !CheckinDispatchKnown(a.Realm()) {
			oc.Status, oc.Detail = CheckinSkipped, "未知域，未接签到（跳过以免打错上游）"
			skipN++
			log.Printf("WARN: [checkin]域 %q没有签到实现，已跳过 acct=%s ——加域时请补 scheduler.checkinKind",
				a.Realm(), a.UID)
			out = append(out, oc)
			continue
		}
		// ★3.80：未知域拦截（运行期兜底）。
		//
		//上面各域的分派是逐个 if写的，加域时忘记补分支的后果极隐蔽：
		//新域账号带着 refreshToken通过下面那关 →走到 WorkBuddy链 →
		//打 daily-checkin到错误的上游 →401 →喂连败 →账号慢慢被判死。
		//
		//所以这里先问一句「这个域认识吗」，不认识就直接 skip并打 WARN，
		//绝不让请求打到错误的上游。（配套穷举测试见 checkin_dispatch_test.go）
		if a != nil && !CheckinDispatchKnown(a.Realm()) {
			oc.Status, oc.Detail = CheckinSkipped, "未知域，未接签到（跳过以免打错上游）"
			skipN++
			log.Printf("WARN: [checkin]域 %q没有签到实现，已跳过 acct=%s ——加域时请补 scheduler.checkinKind",
				a.Realm(), a.UID)
			out = append(out, oc)
			continue
		}
		if a == nil || a.RefreshTokenValue() == "" {
			oc.Status, oc.Detail = CheckinSkipped, "no credentials"
			skipN++
			out = append(out, oc)
			continue
		}
		// ★ realm分派（2.31）：本遍历打的是 WorkBuddy上游（daily-checkin /
		// get-user-resource），非 WorkBuddy 账号到那儿必然 401、且会把好账号喂进
		// 连败/冷却。故：
		//   - trae 账号 → 走 Trae 自己的签到链（状态/认领/积分），结果并入本回执，
		//     用户点「签到」时 trae 账号**真的被签到**，不再是被跳过；
		//   - 其余非 WorkBuddy 域（codearts）→ 跳过（它们有各自的签到入口）。
		// 必须放在 RefreshToken 判据**之前**判定其 realm —— trae 账号带 refreshToken，
		// 会通过上面那关（这正是本门控存在的理由）。
		if a.Realm() == "trae" {
			if s.cfg.TraeCheckinOne == nil {
				oc.Status, oc.Detail = CheckinSkipped, "trae 未接线"
				skipN++
			} else {
				oc = s.cfg.TraeCheckinOne(context.Background(), a)
				// 计数口径与 WorkBuddy 分支一致。
				switch oc.Status {
				case CheckinOK:
					okN++
				case CheckinAlready:
					alreadyN++
				case CheckinSkipped:
					skipN++
				default:
					failN++
				}
			}
			out = append(out, oc)
			continue
		}
		// Qoder 账号同理（2.39+ 扩展）：走 Qoder 自己的签到链（campaigns→claim→积分），
		// 结果并入本回执。必须放在 RefreshToken 判据**之前**判定其 realm —— qoder 账号
		// 带 refreshToken，会通过上面那关（同 trae 的理由）。
		if a.Realm() == "qoder" || a.Realm() == "qoder-intl" {
			if s.cfg.QoderCheckinOne == nil {
				oc.Status, oc.Detail = CheckinSkipped, "qoder 未接线"
				skipN++
			} else {
				oc = s.cfg.QoderCheckinOne(context.Background(), a)
				switch oc.Status {
				case CheckinOK:
					okN++
				case CheckinAlready:
					alreadyN++
				case CheckinSkipped:
					skipN++
				default:
					failN++
				}
			}
			out = append(out, oc)
			continue
		}
		if !a.IsWorkBuddyRealm() {
			// ★3.80：这里是一道**兜底闸** ——非 WorkBuddy域不能打 WorkBuddy的
			// daily-checkin（必然401且会把好号喂进连败冷却）。
			//
			//但它同时是个「静默漏签」点：新增一个域、忘了在上面加签到分派时，
			//该域的账号每天都会被记成 skipped，而用户只看到「签到跳过」，
			//不会想到是代码没接。
			//
			//所以这里打 WARN，并在 realm_guard_test里锁住「每个内置域都必须
			//显式分派」——两者一起，漏改会立刻可见。
			log.Printf("WARN: [scheduler]域 %q没有签到分派（落到兜底闸，已跳过）—— "+
				"若是新加的内置域，请到 CheckinAll补一段分派并给 Config加 *CheckinOne",
				a.Realm())
			oc.Status, oc.Detail = CheckinSkipped, "non-workbuddy realm"
			skipN++
			out = append(out, oc)
			continue
		}
		// ★ 3.67：global 门控已解除 —— 上游 daily-checkin 对国际版**已开放**。
		//
		// 历史：D4 定这条门控时 global 确实没有签到体系（注释原文「无签到体系/
		// 任务中心」），跳过是为了不发无意义的请求。但上游后来放开了，门控没跟着
		// 撤，结果 4 个 global 号每天白漏签。
		//
		// 实测证据（2026-12-11 22:22，手打真实上游）：
		//
		//	POST https://www.workbuddy.ai/billing/meter/daily-checkin
		//	→ 200 {"code":0,"msg":"OK","data":{"credit":25,"daily_credit":25,
		//	       "streak_days":1,"cumulative_days":1}}
		//
		//	其余 3 个 global 号 → 400 {"code":10001,"msg":"今天已签到"}（幂等拒绝）
		//
		// 两条都证明「这个域有签到」。upstream 层的 checkinMeterPaths() 对 global
		// 早就返回 [无/v2, /v2] 双候选（国际版首选无 /v2），说明上游层一直准备着，
		// 只是被这行门控挡住。
		//
		// ★ 为什么保留 travel 的 global 门控不动（travel.go:110）：
		// 猫猫旅行是 CN 专属运营活动，global 确实没有这个玩法。两个门控当初一起
		// 加的，但现在只有 checkin 这一半过期了 —— 一起删会让 global 去打不存在的
		// 端点、白吃 404 并拉高失败率。
		// 停机跨过 token 有效期（关机过夜/容器长期停跑）时先补一次刷新，否则签到必然 401 白跑。
		if a.NeedsRefresh(checkinRefreshSkew) {
			if err := s.cfg.Upstream.RefreshToken(a); err != nil {
				// ★ 3.66：与保活同一分级入口（唯一真源）——只有「上游明确吊销」
				// 才累计判死计数，网络抖动/闪断/HTML 401 不记账。
				s.noteRefreshFailure("checkin", st, err)
				// 刷新只是"提前补票"：token 若仍有效，继续照常签到（否则刷新接口抖动
				// 会让本可成功的签到被白白跳过）；真正过期才判定失败。
				if a.NeedsRefresh(0) {
					oc.Status, oc.Detail = CheckinFail, "refresh: "+err.Error()
					failN++
					out = append(out, oc)
					continue
				}
			}
			// ★ 3.00：成功分支不需要额外动作 —— 落盘（含 BackfillRealm）已在
			// upstream.RefreshToken 内部完成。原先这里再写一次 SaveAtomic，
			// 既多余，又会在"刷新成功但落盘失败"时让调用方误以为已经存好了。
		}
		// 签到返回错误（含"今天已签到"）也继续查余额：余额恢复即可解冻账号。
		if err := s.cfg.Upstream.DailyCheckin(a); err != nil {
			if upstream.IsAlreadyCheckin(err) {
				// "今天已签到"是幂等成功，不是错误：不填 detail，免得回执里
				// 出现一整段 400 报文、被误读成签到失败。
				oc.Status = CheckinAlready
			} else {
				oc.Status = CheckinFail
				oc.Detail = err.Error()
				log.Printf("checkin %s: %v", logfmt.Label(st.UID, st.Nickname), err)
			}
		} else {
			oc.Status = CheckinOK
		}
		// 分桶查余额：快过期窗口内的积分单独标记，pool 优先消耗（issue:积分过期）。
		// ExpiringSoonWindow<=0 时退化为纯总量（与引入前一致）。
		remain, buckets, err := s.cfg.Upstream.UserResourceDetailed(a, s.cfg.ExpiringSoonWindow)
		if err != nil {
			log.Printf("user-resource %s: %v", logfmt.Label(st.UID, st.Nickname), err)
			oc.Status = CheckinFail
			oc.Detail = joinDetail(oc.Detail, "resource: "+err.Error())
			failN++
			out = append(out, oc)
			continue
		}
		s.cfg.Pool.ReenableIfCredits(st.UID, remain)
		s.cfg.Pool.SetCreditsDetailed(st.UID, remain, buckets.Expiring)
		oc.Credits = &remain
		switch oc.Status {
		case CheckinOK:
			okN++
		case CheckinAlready:
			alreadyN++
		default:
			failN++
		}
		out = append(out, oc)
	}
	log.Printf("checkin done: total=%d ok=%d already=%d fail=%d skipped=%d",
		len(statuses), okN, alreadyN, failN, skipN)
	return out, nil
}

// joinDetail 拼接多段原因，避免后一段覆盖前一段的失败信息。
func joinDetail(existing, add string) string {
	if existing == "" {
		return add
	}
	return existing + "; " + add
}

// RunActivityNow 立即对池内所有可用账号执行对话活跃上报。
// 禁用账号跳过；无 AccessToken 的跳过；账号间限速 activityAccountDelay。
// CN 与 global 账号**都上报**（PR #45 实测国际版 /v2/report 可用）；单账号失败
// 只记 WARN 不影响遍历。
//
// 每号上报 N 条（ActivityReportCount，默认 5）：N 条共用同一 conversationId
// （wb2api-<ms>），模拟同一会话内 N 轮对话——这是领养猫（buddy/first）对话量
// 门槛的实测刷法（chat_5 前置需 5 次对话）。requestId 各条独立（同会话多轮）。
// 账号内 N 条之间间隔 activityReportGap（1.5s）避免秒发触发风控。
//
// 0/缺省 ActivityReportCount = 1 条，兼容旧行为（仅点亮连登 + 解锁 first_buddy）。
//
// 上报成功后：① streak 自检（回读连登，发现「200 但静默丢弃」）；
// ② 无猫账号立即重试领养（travelAdoptForce）——对话量刚补满的新状态，不算重试，
// 豁免 adoptTriedToday 当日防抖（旅行排程 09 点已领养过且 skip，10 点上报补满后
// 不能依赖下一轮旅行领养，就地闭环）。
// RunActivityNow 立即对池内所有可用账号执行对话活跃上报（无 ctx 的外部入口：
// cmd/activity 一次性触发、测试）。内部走 runActivity，取背景 ctx（不可取消，
// 语义与引入前 time.Sleep 版一致）。
func (s *Scheduler) RunActivityNow() {
	s.runActivity(context.Background())
}

// runActivity 活跃上报遍历，随 ctx 取消立即退出。
func (s *Scheduler) runActivity(ctx context.Context) {
	count := s.cfg.ActivityReportCount
	first := true
	for _, st := range s.cfg.Pool.List() {
		if st.Disabled {
			continue
		}
		a := s.cfg.Pool.AuthByUID(st.UID)
		if a == nil || a.AccessTokenValue() == "" {
			continue
		}
		// ★ 非 WorkBuddy 域（codearts/trae）不上报：/v2/report 与连登体系是
		// WorkBuddy 的（billingBase 按 realm 只区分 cn/global）。它们的 token
		// 打到 WorkBuddy 必然失败（见 auth.IsWorkBuddyRealm 注释）。
		if !a.IsWorkBuddyRealm() {
			continue
		}
		// global 账号同样上报（PR #45 实测国际版 /v2/report 在 workbuddy.ai 上 code=0 OK，
		// 点亮连登）；realmBase 路由/头由 upstream.billingJSON/BillingHeaders 按 realm 切。
		// 单账号失败只记 WARN 不影响遍历（下方 report err → break 该号 → continue 下号）。
		if !first {
			if !sleepCtx(ctx, activityAccountDelay()) {
				return // 优雅停机：不等限速睡满，剩余账号下轮再报
			}
		}
		first = false
		// N 条共用同一 conversationId（同会话），requestId 各自独立（每条一个）。
		cid := fmt.Sprintf("wb2api-%d", time.Now().UnixMilli())
		ok := 0
		for i := 1; i <= count; i++ {
			rid := fmt.Sprintf("%s-r%d", cid, i)
			if err := s.cfg.Upstream.ReportChatActivity(a, cid, rid); err != nil {
				log.Printf("activity %s: report %d/%d: %v", logfmt.Label(a.UID, a.Nickname), i, count, err)
				break // 本号上报失败：不再续发，streak 自检无意义
			}
			log.Printf("activity %s: report %d/%d ok", logfmt.Label(a.UID, a.Nickname), i, count)
			ok++
			if i < count {
				// 账号内 5 条之间间隔，避免秒发风控；取消时立即放弃本号剩余条数。
				if !sleepCtx(ctx, activityReportGap()) {
					return
				}
			}
		}
		if ok < count {
			continue // N 条未发满：streak 自检与领养均无意义，下个账号
		}
		s.checkActivityStreak(a) // N 条全发满 → 回读 streak 自检（只留结论行）
		s.travelAdoptForce(a)    // 无猫账号对话量刚补满 → 立即重试领养（豁免防抖）
		s.claimGrowthRewards(a)  // 连登奖励 + 抽奖：点亮连登后按天领取（finally 语义：失败不拖累上报）
	}
}

// checkActivityStreak 上报成功后回读连登天数（只读 oracle，发现静默失败）。
// 背景：REPORT-active-map.md §2 实测「上报 200 但静默丢弃」（缺 userId 时 progress 不动），
// 上报 200 ≠ streak 计分——需要回读验证闭环。
// 异常检测口径：days==0 → warn（report OK but streak.days=0 (silent drop?)）；
// GET 失败 → warn 但不影响主流程（上报本身已成功，按天幂等，不做重试）。
// 日志每号一行、一眼可 grep：`activity %s: streak days=%d`（成功也打，方便对账）。
// 返回 true 表示「上报 OK 但 streak 可疑」（days==0 或回读失败），供测试断言。
func (s *Scheduler) checkActivityStreak(a *auth.Auth) bool {
	days, err := s.cfg.Upstream.GrowthStreak(a)
	if err != nil {
		log.Printf("WARN: activity %s: streak check failed (report OK): %v", logfmt.Label(a.UID, a.Nickname), err)
		return true
	}
	if days == 0 {
		log.Printf("WARN: activity %s: report OK but streak.days=0 (silent drop?)", logfmt.Label(a.UID, a.Nickname))
		return true
	}
	log.Printf("activity %s: streak days=%d", logfmt.Label(a.UID, a.Nickname), days)
	return false
}

// claimGrowthRewards 领取连登奖励（里程碑兑换）+ 执行连登抽奖。
// 在 runActivity 上报成功 + streak 自检之后调用：连登达标（days>=某档）才能领奖，
// 领奖送的 chances 才是抽奖次数来源，故先领奖后抽奖。
//
// 全链（panel 连登管家吸收版）：礼包/补偿领取 → 读 reward-state → 补签保连登
// （补签成功重读 state 吃恢复后的天数）→ 挑档 redeem → chances → draw。
//
// 幂等/风控语义（与现有 travel/travel 同口径：单号失败只该号 WARN，不影响其他账号）：
//   - 按天幂等：每日每号最多领一轮（rewardClaimedToday 闸；自然日 CST 重置，进程重启清零——
//     重启后当日重复 redeem 由上游 409 duplicate 正常态兜底，不刷 WARN）。
//   - 服务端正常态识别为静默跳过：redeem 409 duplicate/403 天数不足；lottery 400 无次数/未开启——
//     这些不是失败，不刷 WARN（见 upstream.IsRedeemAlreadyClaimed 等）。
//   - 领奖只领「本次新达标」的档位：状态非 claimed 且 days>=档位天数。跨档连领（14d 未领而
//     days 已到 28）是官方正常态（spa 按 byTier 逐档可兑），但每日一轮限一档，避免同日多写。
//   - 礼包/补偿是「有则领」的幂等写，业务错误静默；补签只在「昨日漏签且有卡」时触发，
//     无卡/无漏签不写。
//
// 日志每号一行可 grep：`activity %s: redeem tier=%s ...` / `activity %s: lottery ...`。
func (s *Scheduler) claimGrowthRewards(a *auth.Auth) {
	if a == nil || a.AccessTokenValue() == "" {
		return
	}
	// 非 WorkBuddy 域（codearts/trae）无连登体系：这里打 /activity/growth/* 是
	// WorkBuddy 端点（见 auth.IsWorkBuddyRealm 注释）。runActivity 已按域跳过，
	// 本判据是**独立的防御**：claimGrowthRewards 是导出方法，未来若被别处直接
	// 调用（不受 runActivity 门控保护），此处仍不会拿非 WorkBuddy token 打错上游。
	if !a.IsWorkBuddyRealm() {
		return
	}
	// global 门控：连登奖励/抽奖链只服务 CN。国际版 /activity/growth/* 端点虽同构存在
	// （/tmp/analysis-global-credit.md §1.1：lottery/streak/redeem 在国际版上线），但真实
	// global 新账号 GET /activity/growth/streak 返回 500（实测 sliverkiss）——链上第一步就
	// 拿不到 days，无法挑档；且 streak 500 会每趟刷 WARN 污染日志。结论：证据不足，跳过
	// global（不发起任何领取类调用）。CN 账号无此问题（CN streak 200 days=N）。
	if a.IsGlobal() {
		return
	}
	if s.rewardClaimedToday(a.UID) {
		return // 当日已领过一轮，跳过（按天幂等）
	}
	// 0. 礼包/补偿领取（panel 连登管家口径）：每号一次 / 有则领的幂等写，
	// 业务错误静默跳过（不刷 WARN），先于 redeem——到账积分不依赖连登状态。
	s.claimGrowthBonus(a)
	state, err := s.cfg.Upstream.GrowthRewardState(a)
	if err != nil {
		log.Printf("WARN: activity %s: reward-state: %v", logfmt.Label(a.UID, a.Nickname), err)
		return
	}
	// 0.5 补签保连登（panel makeupYesterday 口径）：昨日漏签（heatmap score==0）且
	// 有补签卡 → 补昨日。放在 reward-state 之后：若补签把 streak 恢复到新档位，
	// 重读 state 让本日 redeem 直接吃到恢复后的天数（补签是保 7d/14d/28d 里程碑的关键）。
	if s.makeupYesterday(a) {
		if st2, err2 := s.cfg.Upstream.GrowthRewardState(a); err2 == nil {
			state = st2 // 补签成功 → 用恢复后的天数挑档
		}
	}
	days := state.Days()
	tier := growthEligibleTier(days, &state.Redemption)
	if tier == "" {
		// 无新达标档位：不动写接口（不刷 WARN，这是正常态——很多天没到 7d）。
		return
	}
	res, err := s.cfg.Upstream.GrowthRedeem(a, tier, "")
	switch {
	case err == nil:
		log.Printf("activity %s: redeem tier=%s ok (+%d credit, +%d energy, +%d chances)",
			logfmt.Label(a.UID, a.Nickname), tier, res.CreditGranted, res.EnergyGranted, res.ChancesGranted)
	case upstream.IsRedeemAlreadyClaimed(err) || upstream.IsRedeemNotEnoughDays(err):
		log.Printf("activity %s: redeem tier=%s skip (already claimed or days not enough)", logfmt.Label(a.UID, a.Nickname), tier)
	default:
		log.Printf("activity %s: redeem tier=%s: %v", logfmt.Label(a.UID, a.Nickname), tier, err)
	}
	// 标记当日已处理（无论 redeem 是否成功都记一次：领取类各状态当日不再重试，
	// 避免对上游重复写；成功→无需再领，失败→当日不轰炸，次日自然日重置/上游幂等兜底）。
	s.markRewardClaimed(a.UID)
	s.claimGrowthLottery(a)
}

// growthEligibleTier 按当前连登天数挑选「尚未领取且达标」的最高档位。
// 返回 "" 表示无可领档（未达标或全部已领），调用方据此跳过 redeem（正常态）。
func growthEligibleTier(days int, rs *upstream.GrowthRedemptionStatus) string {
	if rs == nil {
		return ""
	}
	// 档位按 days 升序，从高到低挑最高的已达标未领档（一次领一份，每日一轮）。
	for i := len(rs.Tiers) - 1; i >= 0; i-- {
		sp := rs.Tiers[i]
		if days >= sp.Days && !rs.Claimed(sp.Tier) {
			return sp.Tier
		}
	}
	return ""
}

// claimGrowthBonus 新手礼包 + 活动补偿领取（panel 连登管家口径）。
// 两者都是幂等写：礼包每号一次（已领业务错误静默）、补偿有则领（无则业务错误静默）。
// 只在成功到账时打日志（每号一生一次的事件，不值得每日刷行）；失败静默——
// 业务错误是常态（绝大多数号早已领过），无法与真错误可靠区分，不刷 WARN。
func (s *Scheduler) claimGrowthBonus(a *auth.Auth) {
	if credit, err := s.cfg.Upstream.ClaimGift(a); err == nil && credit > 0 {
		log.Printf("activity %s: gift ok (+%d credit)", logfmt.Label(a.UID, a.Nickname), credit)
	}
	if credit, err := s.cfg.Upstream.ClaimCompensation(a); err == nil && credit > 0 {
		log.Printf("activity %s: compensation ok (+%d credit)", logfmt.Label(a.UID, a.Nickname), credit)
	}
}

// makeupYesterday 昨日漏签且有补签卡时自动补签（保住连登连续天数，panel 口径）。
// 连续天数一断就要重攒 7 天，一张卡代价远小——有漏签 + 有卡即补。
// 判据链：heatmap 昨日格 score==0（漏签）→ streak.makeup_cards.balance>0（有卡）
// → POST makeup-cards/use {"target_date":昨日}。
// 无卡 / 无漏签 / 无该日格 / 查询失败均静默返回 false（不影响主流程）；
// 补签成功打一行日志并返回 true（调用方重读 streak 天数挑档）。
func (s *Scheduler) makeupYesterday(a *auth.Auth) bool {
	cells, err := s.cfg.Upstream.GrowthHeatmap(a)
	if err != nil {
		return false // 只读判据失败：静默（每日重试，无写风险）
	}
	yesterday := upstream.GrowthYesterdayDate(time.Now())
	score, ok := upstream.HeatmapDayScore(cells, yesterday)
	if !ok || score != 0 {
		return false // 昨日有分或无判据：无需补签
	}
	// 有漏签 → 查补签卡余额（streak 端点同一响应体）。
	st, err := s.cfg.Upstream.GrowthStreakWithCards(a)
	if err != nil || st.MakeupCards.Balance <= 0 {
		return false // 无卡或查询失败：静默（次日再判）
	}
	if err := s.cfg.Upstream.UseMakeupCard(a, yesterday); err != nil {
		log.Printf("activity %s: makeup %s: %v", logfmt.Label(a.UID, a.Nickname), yesterday, err)
		return false
	}
	log.Printf("activity %s: makeup ok %s (+streak kept)", logfmt.Label(a.UID, a.Nickname), yesterday)
	return true
}

// claimGrowthLottery 消耗连登奖励赠与的抽奖次数。仅抽 balance>0 的次数；无次数跳过
// （400 insufficient 正常态静默）；抽奖未开启（400 lottery disabled）静默。
// client_token 每次 draw 必须新键（security-relevant，见 upstream.GrowthLotteryDraw）。
func (s *Scheduler) claimGrowthLottery(a *auth.Auth) {
	chances, err := s.cfg.Upstream.GrowthLotteryChances(a)
	if err != nil {
		log.Printf("WARN: activity %s: lottery-chances: %v", logfmt.Label(a.UID, a.Nickname), err)
		return
	}
	if chances <= 0 {
		log.Printf("activity %s: lottery skip (no chances)", logfmt.Label(a.UID, a.Nickname))
		return
	}
	res, err := s.cfg.Upstream.GrowthLotteryDraw(a, "") // 每次自动新 client_token
	switch {
	case err == nil:
		log.Printf("activity %s: lottery drawn prize=%s (%s)", logfmt.Label(a.UID, a.Nickname), res.PrizeName, res.PrizeType)
	case upstream.IsLotteryNoChance(err) || upstream.IsLotteryDisabled(err):
		log.Printf("activity %s: lottery skip (no chances or disabled)", logfmt.Label(a.UID, a.Nickname))
	default:
		log.Printf("activity %s: lottery draw: %v", logfmt.Label(a.UID, a.Nickname), err)
	}
}

// rewardClaimedToday 该账号当日是否已处理过连登奖励领取（自然日 CST）。
func (s *Scheduler) rewardClaimedToday(uid string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rewardClaimed[uid] == travelDay(time.Now())
}

// markRewardClaimed 记录该账号当日已处理连登奖励领取。
func (s *Scheduler) markRewardClaimed(uid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rewardClaimed[uid] = travelDay(time.Now())
}

// disabledRetryInterval 对已判死账号做复查的最小间隔（3.05）。
//
// 为什么需要限频：keepalive 的调度时点由 KeepaliveHours 决定（默认 [22]，
// 即每天一次）。但该配置可被改成每小时，那时对真死的账号就会变成每小时
// 打一次上游——纯浪费，且增加被上游风控注意的可能。
//
// 6h 的取值理由：判死是「连续 3 次 12153」，误判通常来自一段时间的网络/
// 上游抖动，6h 足以让抖动过去；而真死的号 6h 一次的成本也可忽略。
const disabledRetryInterval = 6 * time.Hour

// keepaliveAccountGapMin / Max 保活批量刷新时**账号之间**的随机间隔。
//
// ★ 3.66：RunKeepaliveNow 此前是零延迟背靠背刷全池 —— 24 个账号在毫秒级间隔内
// 连续 POST /v2/plugin/auth/token/refresh。上游同源项目 workbuddy2api-hub #92
// 用实测数据钉死了这个形态的危害：
//
//	保活刷新相邻间隔  最小 2.0s / 中位 5.0s / 43% 在 5s 内
//	→ 25 个账号里 15 个被上游停用，失效 100% 集中在 22:00 保活批次
//
// 同一个仓库的签到分支有 30–600s 错峰（#94），保活分支一行 sleep 都没有，
// 这就是差异所在。我们这台机器账号少（WorkBuddy 域 14 个），不需要签到那种
// 分钟级错峰，但**必须**打散同一秒内的密度：
//
//	1.5s 下界：足够让上游看到的是「分散的几次刷新」而不是「一次批量操作」；
//	3.0s 上界：14 个号最多多花 42s，定时任务无人感知。
//
// 取随机而非固定：固定间隔本身就是一种可识别的机器特征。
const (
	keepaliveAccountGapMin = 1500 * time.Millisecond
	keepaliveAccountGapMax = 3000 * time.Millisecond
)

// disabledRetryDue 判断一个已判死账号是否到了复查时间。
//
// 判据只有一个源：disabledAt（3.05 引入，随 state.json 持久化）。
//
//	disabledAt 为零值 → true（旧状态文件没有该字段，无法判断上次复查时间，
//	                        宁可放行一次让它有机会自愈）
//	距 disabledAt ≥ 6h → true
//	否则              → false
//
// ★ 为什么不额外记「上次复查时间」：那样会多一份状态、多一处要持久化的东西，
// 且重启后丢失。用 disabledAt 做基准的语义是「判死后每 6h 复查一次」，
// 足够且零新增状态。
//
// ★ 不用 lastSuccess/lastErr 做基准：它们是**账户活动**时间，不是判死时间。
// 实测 139 的 last_success=10-22、last_err=10-16，都远早于判死时刻——
// 拿它们做基准会把间隔算成「少于 6h」从而该复查的号被跳过。
func disabledRetryDue(st pool.Status) bool {
	if st.DisabledAt == nil || st.DisabledAt.IsZero() {
		return true
	}
	return time.Since(*st.DisabledAt) >= disabledRetryInterval
}

// keepaliveAccountGap 返回本次账号间应等待的随机时长。
//
// 用 math/rand 而不是固定值：固定间隔本身就是机器特征。Go 1.20+ 的全局
// rand 已自动播种，无需手动 Seed（本项目 go.mod 是 1.22.5）。
// 区间非法（上下界倒置）时回落为下界，绝不返回负时长。
func keepaliveAccountGap() time.Duration {
	if keepaliveAccountGapMax <= keepaliveAccountGapMin {
		return keepaliveAccountGapMin
	}
	span := int64(keepaliveAccountGapMax - keepaliveAccountGapMin)
	return keepaliveAccountGapMin + time.Duration(rand.Int63n(span+1))
}

// noteRefreshFailure 把一次 refresh 失败按「终态吊销 / 暂时失败」分流。
//
// ★ 3.66：这是本次修复的核心。此前所有 ErrSessionDead 一律喂 NoteSessionDead，
// 于是网络抖动、上游闪断、APISIX 层临时 401 都会累计判死计数 —— 连续 3 次就把
// 健康账号摘出池子。上游 workbuddy2api-hub 的 _refresh_locked() 分三级：
//
//	invalid_grant / revoked → refreshRevoked=True（终态，跳过后续保活）
//	含 401                  → token_expired=True（需重登）
//	其它（断网/超时/5xx）    → **什么都不置**，只记诊断
//
// 我们照抄第二、三级的边界，但保留「连续计数」这一层缓冲（误判时能自己回来）：
//
//	revoked / invalid_grant → NoteSessionDeadReason(原文) 累计，达阈禁用
//	其余 ErrSessionDead     → 只打 WARN，**不计数**（本次不算它的账）
//	ErrLocalFault           → 只打 WARN（本地磁盘问题，不是账号的问题）
//	其它（网络/传输）        → 只打 WARN
//
// 返回 true 表示本次调用让账号达到阈值并被禁用（供调用方决定要不要额外记日志）。
func (s *Scheduler) noteRefreshFailure(task string, st pool.Status, err error) bool {
	label := logfmt.Label(st.UID, st.Nickname)
	if upstream.IsRefreshRevoked(err) {
		// 终态：上游明确撤销了整条 RT 链，只有人工重登能恢复。
		// reason 带上游原文，面板据此能一眼分清「被吊销」与「自然过期」。
		reason := upstream.RefreshFailReason(err)
		if s.cfg.Pool.NoteSessionDeadReason(st.UID, reason) {
			log.Printf("WARN: %s %s: 连续 %d 次 refresh 被上游吊销 — 禁用（reason=%s）",
				task, label, pool.SessionDeadThreshold(), reason)
			return true
		}
		log.Printf("WARN: %s %s: refresh token 已被上游吊销（终态，需重新登录）: %v",
			task, label, err)
		return false
	}
	// 暂时失败：不计判死计数。区分「本地故障」只为日志可读性，
	// 两者对账号的处置相同（都不罚）。
	var ue *upstream.Error
	switch {
	case errors.As(err, &ue) && ue.Kind == upstream.ErrLocalFault:
		log.Printf("WARN: %s %s: refresh 成功但落盘失败（本地故障，不罚号，继续用内存 token）: %v",
			task, label, err)
	default:
		log.Printf("WARN: %s %s: refresh 暂时失败（不累计判死计数）: %v", task, label, err)
	}
	return false
}

// RunKeepaliveNow 立即对所有账号刷新 token；session 死亡的自动禁用。
// 12153 禁用走 Pool.NoteSessionDead 的**连续计数**语义：一次刷新失败不再立即杀号，
// 连续 sessionDeadThreshold 次（3 次）才禁用（P0-1：13 个 disabled 号全是历史误判）。
// 刷新成功 → ClearSessionDead 清计数（错误判定的账号有复活路径）。
func (s *Scheduler) RunKeepaliveNow() {
	// first 标记是否还没发过请求：只在**第二个账号起**才等待，
	// 避免整轮的第一个账号白白多花 1.5–3s。
	first := true
	for _, st := range s.cfg.Pool.List() {
		// ★ 3.05：disabled 号**不再跳过**，但要限频。
		//
		// 原来这里第一行就是 `if st.Disabled { continue }`，导致一个致命的死结：
		//
		//	判死(disabled=true) → keepalive 跳过 → 永不刷新
		//	→ ClearSessionDead 永不调用 → 永久禁用，只能人工 revive
		//
		// 而同文件 1199 行的注释还写着「刷新成功 → ClearSessionDead 清计数
		// （错误判定的账号有复活路径）」——那条路径从来没实现过（state.go:25
		// 也承认「12153 会被临时性触发…一次失败就永久杀号会误杀健康账号，
		// P0-1 侦察：13 个 disabled 号全部 refresh 成功」）。
		//
		// 判死是「连续 3 次 12153」的结论，但那 3 次可能是临时的（网络抖动/
		// 上游闪断/refresh 竞态）。所以必须给它们一个低频复查的机会：
		//
		//   - 真的死了（RT 被上游作废）→ 复查失败，记日志，继续保持 disabled
		//     （成本 = 每天一次无效请求，可接受）
		//   - 误判 → 复查成功 → ReviveDisabled 自动复活（收益 = 账号自己回来了）
		//
		// 限频用 disabledRetryInterval（6h）：KeepaliveHours 默认每天一次，
		// 若某天配成每小时一次，6h 的门槛能避免对死号高频打上游。
		if st.Disabled {
			if !disabledRetryDue(st) {
				continue
			}
		}
		a := s.cfg.Pool.AuthByUID(st.UID)
		if a == nil || a.RefreshTokenValue() == "" {
			continue
		}
		// ★ 非 WorkBuddy 域（codearts/trae）不走 WorkBuddy token 刷新：codearts 的
		// refresh 是 AK/SK+DPoP 那套（由 codearts.Manager 管），trae 的 JWT 靠重新
		// 登录、无 refresh 端点。拿它们的 token 去 WorkBuddy /token/refresh 必然
		// 401/12153，连续失败会把账号误禁用（见 auth.IsWorkBuddyRealm 注释）。
		if !a.IsWorkBuddyRealm() {
			continue
		}
		// ★ 3.66：账号间随机抖动 —— 掐掉「同一秒内连续刷十几个账号」这个形态。
		//
		// 放在 RefreshToken 之前而不是之后：第一个账号不该白等；之后每个账号
		// 都先等一段再打上游。最坏情况（本轮全员失败）也只多花几秒。
		if !first {
			time.Sleep(keepaliveAccountGap())
		}
		first = false

		if err := s.cfg.Upstream.RefreshToken(a); err != nil {
			// ★ 3.66：失败分级。只有「上游明确吊销」才累计判死计数；
			// 网络抖动 / 上游闪断 / HTML 401 / 5xx 一律不记 —— 否则一次抖动
			// 连续 3 次就能把健康账号摘出池子（上游 #92/#94 的同型事故）。
			s.noteRefreshFailure("keepalive", st, err)
			continue
		}
		s.cfg.Pool.ClearSessionDead(st.UID) // 刷新成功清误判计数，失败不该累计
		// ★ 3.05：disabled 号复查成功 → 自动复活。
		//
		// 这是上面「限频复查」的兑现点。能走到这里说明 refresh_token 仍有效、
		// 上游认这个账号 → 当初的 disabled 是误判（或上游已恢复），应当回池。
		//
		// 用手动 revive 同一个入口（ReviveDisabled）而不是直接改字段：
		//   - 语义单一真源：清 disabled/reason/sessionDeadFails/disabledAt 全在一处
		//   - 它刻意**不碰** manualDisabled —— 运维明确摘掉的号不会被自动放回
		//     （这条边界必须保持，否则一次复查会悄悄推翻人工决定）
		// 只对本次复查前就是 disabled 的号调用（healthy 号走这条路是空转，
		// ReviveDisabled 内部 `!e.disabled` 会直接返回 false）。
		if st.Disabled {
			if s.cfg.Pool.ReviveDisabled(st.UID) {
				log.Printf("keepalive %s: 复查刷新成功 → 解除误判禁用，账号回池",
					logfmt.Label(st.UID, st.Nickname))
			}
		}
		// ★ 3.00：落盘（含 BackfillRealm）已在 upstream.RefreshToken 内部完成。
		// 原先这里再写一次，且失败只打日志 —— 那会让"内存有新 RT、磁盘是已作废旧 RT"
		// 的状态残留到重启，重启后拿旧 RT 去换直接撞反重放。现在落盘失败会作为
		// error 走上面的失败分支，不会被忽略。
	}
}
