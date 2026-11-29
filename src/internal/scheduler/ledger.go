// ledger.go 调度器侧的台账接线与当日失败重试策略（2.28 从上游移植）。
//
// 分工：internal/taskledger 只管「数据结构 + 存储 + 排期机械动作」，
// 本文件管**策略** —— 什么算全灭、什么轮次才允许排重试、重试怎么进主循环。
//
// ★ 与上游的差异（移植时收敛，勿当成 bug）：
// 上游让**每个任务函数**在自己的遍历里累加 runTally 再交给 recordRun；
// 那种接法要把 CheckinAll / runTravel / runActivity / RunKeepaliveNow / school / cat
// 六个函数的内部计数路径全部改一遍（每个都是上百行、且各自有"单账号失败不阻断
// 遍历"的既有语义），改动面大且在手机端收益有限。
//
// 本移植改用**低成本近似**：各任务函数的既有返回值/日志已经带了逐账号结果，
// dispatch 在任务结束后按可得的汇总信息填 tally。代价是个别任务（school/cat
// 这类纯脚本）只能记"跑过/失败"，拿不到逐号计数——台账里体现为 total 为 0。
// 这足以支撑台账的核心用途（"昨晚 21 点跑了吗、全灭没有"）与失败重试判据。
package scheduler

import (
	"log"
	"time"

	"workbuddy2api/internal/taskledger"
)

// 轮次触发来源（值是稳定字符串，会落盘并出现在 /status 里）。
//
// 直接复用 taskledger 的常量而非另定义：这些值要落进台账文件，
// 两处各写一份字面量是"改了一头漏另一头"的经典成因。
const (
	triggerSchedule = taskledger.TriggerSchedule
	triggerRetry    = taskledger.TriggerRetry
	triggerManual   = taskledger.TriggerManual
)

// runTally 一轮执行的计数收集器：台账的唯一数据来源。
type runTally struct {
	total, ok, already, fail, skipped int
	note                              string
	// interrupted 本轮被 ctx 取消打断（优雅停机），计数是**部分**的。
	// 此时不判全灭、不排重试：一轮只跑了 3 个号就停机，不代表上游全挂。
	interrupted bool
}

// recordRun 结束一轮执行：写台账，必要时排定当日失败重试，并返回这条记录。
//
// 全灭判据（AllFailed）：**有失败，且没有任何一个账号真正做成**（ok+already==0）。
//
// 为什么不是「失败率超阈值」：只要还有账号成功，就证明上游是通的，失败是账号级
// 的（token 过期、单号被限流），重试只会对同一批注定失败的账号再打一遍上游 ——
// 既无收益，又正好撞在本仓库一直避免的风控雷区上。反过来「一个都没成」几乎只
// 有一个解释：网络/DNS 未就绪、上游整体抖动、WAF 拦截 —— 这正是重试能救的场景。
// 这条判据同时保证了「成功路径零新增上游请求」。
//
// 人工触发（triggerManual）**不排重试**：运维刚点过一次，自己会判断要不要再点；
// 自动重跑会让一次人工操作静默变成两次上游写。
func (s *Scheduler) recordRun(kind taskKind, trigger string, started time.Time, t runTally) taskledger.Run {
	// 完成时刻走可注入时钟（见 Config.NowFn 注释）：重试排期依赖"现在几号几点"，
	// 硬编码 time.Now 会让测试在每日 23:55~00:00 的跨日窗口内必然失败。
	finished := time.Now()
	if s.cfg.NowFn != nil {
		finished = s.cfg.NowFn()
	}
	r := taskledger.Run{
		Kind:    kind.String(),
		Trigger: trigger,
		Started: started, Finished: finished,
		Elapsed: finished.Sub(started).Round(time.Millisecond).String(),
		Total:   t.total, OK: t.ok, Already: t.already, Fail: t.fail, Skipped: t.skipped,
		Note: t.note,
	}
	r.AllFailed = !t.interrupted && r.Fail > 0 && r.OK+r.Already == 0
	if t.interrupted {
		r.Note = joinDetail(r.Note, "interrupted")
	}
	if s.ledger == nil {
		return r // 手搓的零值 Scheduler（测试）：无台账，也排不了重试
	}
	s.ledger.Record(r)
	if trigger == triggerManual || !r.AllFailed {
		return r
	}
	delay := time.Duration(s.cfg.RetryDelayMinutes) * time.Minute
	d := s.ledger.PlanRetry(kind.String(), finished, delay, s.cfg.RetryMaxPerDay)
	if d.Reason == "" {
		log.Printf("WARN: %s 本轮全灭（fail=%d ok=%d already=%d）—— %s 自动重试（当日第 %d 次，schedule.retry_delay_minutes）",
			kind, r.Fail, r.OK, r.Already, d.At.Format("15:04"), d.Used)
		return r
	}
	// 全灭但没排上：必须说清是哪一种，否则运维只会看到「全灭」然后困惑为什么没补跑。
	log.Printf("WARN: %s 本轮全灭（fail=%d）但未安排重试：%s（schedule.retry_delay_minutes / schedule.retry_max_per_day）",
		kind, r.Fail, d.Reason)
	return r
}

// kindByName 把任务名映射回 taskKind（台账以字符串为键，主循环需要枚举值）。
func kindByName(name string) (taskKind, bool) {
	switch name {
	case "checkin":
		return taskCheckin, true
	case "travel":
		return taskTravel, true
	case "activity":
		return taskActivity, true
	case "keepalive":
		return taskKeepalive, true
	case "school":
		return taskSchool, true
	case "cat":
		return taskCat, true
	case "trae_checkin":
		return taskTraeCheckin, true
	case "qoder_checkin":
		return taskQoderCheckin, true
	}
	return 0, false
}

// kindName 把 taskKind 映射回台账用的字符串键（kindByName 的逆）。
//
// 补跑判定要拿它去查 ledger.lastSlot；两边必须字面一致，否则查不到记录 →
// 每次启动都判定"没跑过"，补跑会重复触发。故与 kindByName 成对维护。
func kindName(k taskKind) string {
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
	return ""
}

// kindDisabled 该类任务是否已被显式禁用。
//
// 抽出来供主循环统一判断：重试补跑必须尊重禁用位 —— 一个被运维关掉的任务
// 不该因为上一轮全灭就被自动重跑。
func (s *Scheduler) kindDisabled(k taskKind) bool {
	switch k {
	case taskCheckin:
		return s.cfg.CheckinDisabled
	case taskTravel:
		return s.cfg.TravelDisabled
	case taskActivity:
		return s.cfg.ActivityDisabled
	case taskKeepalive:
		return s.cfg.KeepaliveDisabled
	case taskSchool:
		return s.cfg.SchoolDisabled
	case taskCat:
		return s.cfg.CatDisabled
	case taskTraeCheckin:
		return s.cfg.TraeCheckinDisabled
	case taskQoderCheckin:
		return s.cfg.QoderCheckinDisabled
	}
	return true
}

// takeRetryTrigger 判定本轮 dispatch 是不是一次已到点的当日重试，并消费掉它。
//
// 消费判据（ConsumeRetry：Next 非零且不晚于 now）刻意比 nextWake 用的
// ArmedRetries 严：唤醒计算要看见未来（否则未到点的重试没有唤醒源），而消费只能
// 吃到现在 —— 否则某个正常槽位先到时，会把一次尚未到点的重试误当成已执行。
// 反过来，若本轮确实是重试时刻（或与正常槽位重合），这里必然消费成功。
func (s *Scheduler) takeRetryTrigger(k taskKind, now time.Time) bool {
	if s.ledger == nil || !s.ledger.ConsumeRetry(k.String(), now) {
		return false
	}
	log.Printf("retry %s: 当日失败重试补跑（schedule.retry_delay_minutes）", k)
	return true
}

// tallyFromCheckin 把 CheckinAll 的逐账号结果折成台账计数。
//
// 为什么用返回值而不是在 CheckinAll 内部累加：CheckinAll 的既有契约是
// 「返回逐账号结果 + 在内部打日志」，调用方（手动入口 /status 回执）已经依赖它。
// 在 dispatch 层从返回值折算，**不改动 CheckinAll 一行**，风险最小。
func tallyFromCheckin(outs []CheckinOutcome, err error, interrupted bool) runTally {
	t := runTally{interrupted: interrupted}
	if err != nil {
		// ErrBusy（与手动触发撞车）不算失败：本轮压根没跑，不该进全灭判据。
		t.note = err.Error()
		return t
	}
	for _, o := range outs {
		t.total++
		switch o.Status {
		case CheckinOK:
			t.ok++
		case CheckinAlready:
			t.already++
		case CheckinSkipped:
			t.skipped++
		default:
			t.fail++
		}
	}
	return t
}

// tallyFromCounts 给"只能拿到汇总计数"的任务用（travel / activity / keepalive / 脚本类）。
//
// 这类任务的既有实现是「逐账号打日志、单账号失败不阻断遍历」，没有结构化返回值。
// 为了不改它们的内部路径，dispatch 层只能记到"跑过了 / 整体失败"这个粒度。
// 宁可少记也不要为了记全而改六个任务的计数路径 —— 那正是上游那种高耦合接法。
func tallyFromCounts(ok, already, fail, skipped int, err error, interrupted bool) runTally {
	t := runTally{ok: ok, already: already, fail: fail, skipped: skipped, interrupted: interrupted}
	t.total = ok + already + fail + skipped
	if err != nil {
		t.note = err.Error()
		t.fail++ // 整体失败：至少记一次失败，供全灭判据使用
		if t.total == 0 {
			t.total = 1
		}
	}
	return t
}
