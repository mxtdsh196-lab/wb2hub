package scheduler

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"workbuddy2api/internal/taskledger"
)

// TestTallyFromCheckinCounts 锁住 checkin 的逐账号折算口径。
//
// checkin 是六类任务里**唯一**有结构化返回值的（[]CheckinOutcome），
// 所以它也是台账里唯一能填出逐号计数的任务。折算必须严格对齐状态枚举：
// ok/already/skipped 各归各位，其余一律算 fail（宁可多报失败，不可漏报）。
func TestTallyFromCheckinCounts(t *testing.T) {
	outs := []CheckinOutcome{
		{Status: CheckinOK},
		{Status: CheckinOK},
		{Status: CheckinAlready},
		{Status: CheckinSkipped},
		{Status: CheckinFail},
		{Status: "weird-unknown-status"}, // 未知状态必须算失败
	}
	got := tallyFromCheckin(outs, nil, false)
	if got.total != 6 || got.ok != 2 || got.already != 1 || got.skipped != 1 || got.fail != 2 {
		t.Fatalf("折算错误: total=%d ok=%d already=%d skipped=%d fail=%d（期望 6/2/1/1/2）",
			got.total, got.ok, got.already, got.skipped, got.fail)
	}
}

// TestTallyFromCheckinBusyIsNotFailure 锁住 ErrBusy 的语义：与手动触发撞车时
// 本轮**压根没跑**，绝不能进全灭判据（否则会平白触发一次自动重试去撞上游）。
func TestTallyFromCheckinBusyIsNotFailure(t *testing.T) {
	got := tallyFromCheckin(nil, ErrBusy, false)
	if got.fail != 0 {
		t.Fatalf("ErrBusy 不应计失败，实际 fail=%d", got.fail)
	}
	if got.total != 0 {
		t.Fatalf("ErrBusy 不应有 total，实际 %d", got.total)
	}
	if got.note == "" {
		t.Fatal("应记下 note（否则台账里看不出这轮为什么是空的）")
	}
}

// TestRecordRunAllFailedSemantics 是台账的**核心判据锚点**。
//
// 全灭 = 有失败 且 无人做成（ok+already == 0）。只要有一个号做成，就证明上游是通的，
// 失败是账号级的 —— 重试只会对注定失败的号再打一遍上游（既无收益又撞风控）。
func TestRecordRunAllFailedSemantics(t *testing.T) {
	cases := []struct {
		name        string
		tally       runTally
		wantAllFail bool
	}{
		{"全败", runTally{total: 3, fail: 3}, true},
		{"一成一败", runTally{total: 3, ok: 1, fail: 2}, false},
		{"只有 already 也算做成", runTally{total: 3, already: 1, fail: 2}, false},
		{"全成功", runTally{total: 3, ok: 3}, false},
		{"全跳过（禁用号）不算全灭", runTally{total: 3, skipped: 3}, false},
		{"中断（ctx 取消）不算全灭", runTally{total: 1, fail: 1, interrupted: true}, false},
		{"空轮不算全灭", runTally{}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := &Scheduler{} // 无 ledger：只验判据，不落盘
			r := s.recordRun(taskCheckin, triggerSchedule, time.Now(), c.tally)
			if r.AllFailed != c.wantAllFail {
				t.Fatalf("all_failed=%v，期望 %v（tally=%+v）", r.AllFailed, c.wantAllFail, c.tally)
			}
		})
	}
}

// TestRecordRunManualNeverSchedulesRetry 锁住"人工触发不排重试"：
// 运维刚点过一次，自己会判断要不要再点；自动重跑会让一次人工操作静默变成两次上游写。
func TestRecordRunManualNeverSchedulesRetry(t *testing.T) {
	dir := t.TempDir()
	s := New(Config{LedgerFile: filepath.Join(dir, "ledger.json")})
	s.cfg.RetryDelayMinutes = 1

	r := s.recordRun(taskCheckin, triggerManual, time.Now(), runTally{total: 2, fail: 2})
	if !r.AllFailed {
		t.Fatal("前置条件：应判全灭")
	}
	if got := s.ledger.RetryStates(); len(got) != 0 {
		t.Fatalf("人工触发不该排重试，实际 %+v", got)
	}
}

// TestRecordRunAllFailedSchedulesRetry 锁住正向路径：定时轮全灭 → 排定重试。
//
// ★ 时间必须注入（2.31 修）★
//
// 原用例直接跑在真实时钟上：RetryDelayMinutes=5 时，如果运行时刻落在
// CST 23:55~00:00 之间，重试时刻会被推到次日，`taskledger.PlanRetry`
// 按 ReasonNextDay 拒绝排期（跨日重试会与次日正常排程撞车）——于是本用例
// **每天固定红 5 分钟**。这不是被测逻辑错，是"时间不可控"造成的 flaky。
//
// 固定到当日 10:00（离 0 点足够远）+ delay 5 分钟 → 重试落在当天，稳定可排。
func TestRecordRunAllFailedSchedulesRetry(t *testing.T) {
	dir := t.TempDir()
	// 固定基准：CST 当日 10:00（不受运行时真实时刻影响）
	base := time.Date(2026, 10, 6, 10, 0, 0, 0, cstZone)
	s := New(Config{
		LedgerFile: filepath.Join(dir, "ledger.json"),
		NowFn:      func() time.Time { return base },
	})
	s.cfg.RetryDelayMinutes = 5
	s.cfg.RetryMaxPerDay = 1
	s.recordRun(taskCheckin, triggerSchedule, base, runTally{total: 2, fail: 2})
	st, ok := s.ledger.RetryStates()["checkin"]
	if !ok || st.Next == nil {
		t.Fatalf("全灭应排定重试，实际 %+v", s.ledger.RetryStates())
	}
	if st.Used != 1 {
		t.Fatalf("当日已用次数=%d，期望 1", st.Used)
	}
}

// TestRecordRunRetryDisabledByZeroDelay 锁住"RetryDelayMinutes=0 即关闭重试"
// （缺省值）：缺省部署不该有任何自动重试行为。
func TestRecordRunRetryDisabledByZeroDelay(t *testing.T) {
	dir := t.TempDir()
	s := New(Config{LedgerFile: filepath.Join(dir, "ledger.json")}) // RetryDelayMinutes 保持 0
	if s.cfg.RetryDelayMinutes != 0 {
		t.Fatalf("前置条件：缺省 RetryDelayMinutes 应为 0，实际 %d", s.cfg.RetryDelayMinutes)
	}
	s.recordRun(taskCheckin, triggerSchedule, time.Now(), runTally{total: 2, fail: 2})
	// 注意断言口径：PlanRetry 会先 slotLocked(kind) 建出该 kind 的槽位，
	// 所以 RetryStates() 里**会有** checkin 条目 —— 但它必须是"未排期"（Next=nil）。
	// 早期的写法是断言 len(states)==0，那测的是实现细节而非契约，已按语义改正。
	if st, ok := s.ledger.RetryStates()["checkin"]; ok && st.Next != nil {
		t.Fatalf("retry_delay_minutes=0 时应关闭重试（Next 必须为 nil），实际 %+v", st)
	}
}

// TestNextWakeSeesArmedRetry 是本次接线的**关键锚点**。
//
// 没有这段接线，重试永远不会执行：重试时刻 = 失败时刻 + delay，与任何整点槽位
// 都不重合，主循环会睡到下一个整点才醒，那时重试早已过期。
func TestNextWakeSeesArmedRetry(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.Local)
	s := New(Config{
		LedgerFile:        filepath.Join(dir, "ledger.json"),
		CheckinHours:      []int{9, 21},
		TravelHours:       []int{9, 21},
		ActivityHours:     []int{10},
		KeepaliveHours:    []int{22},
		SchoolHours:       []int{12},
		CatHours:          []int{1},
		RetryDelayMinutes: 5,
	})

	// 排一个 3 分钟后到点的重试 —— 比所有整点槽位都近。
	s.ledger.Record(taskledger.Run{Kind: "checkin", Started: now, Finished: now})
	d := s.ledger.PlanRetry("checkin", now, 3*time.Minute, 1)
	if d.Reason != "" {
		t.Fatalf("前置条件：应排期成功，实际 reason=%s", d.Reason)
	}

	wake, kinds := s.nextWake(now)
	if !wake.Equal(d.At) {
		t.Fatalf("nextWake=%v，期望看见重试时刻 %v —— 重试将永远不被执行", wake, d.At)
	}
	found := false
	for _, k := range kinds {
		if k == taskCheckin {
			found = true
		}
	}
	if !found {
		t.Fatalf("到点的重试任务未进执行列表：%v", kinds)
	}
}

// TestNextWakeSkipsRetryOfDisabledTask 锁住"被禁用的任务不因重试而复活"。
func TestNextWakeSkipsRetryOfDisabledTask(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.Local)
	s := New(Config{
		LedgerFile:        filepath.Join(dir, "ledger.json"),
		CheckinDisabled:   true, // 运维明确关掉签到
		ActivityHours:     []int{10},
		RetryDelayMinutes: 5,
	})
	s.ledger.Record(taskledger.Run{Kind: "checkin", Started: now, Finished: now})
	s.ledger.PlanRetry("checkin", now, 3*time.Minute, 1)

	wake, kinds := s.nextWake(now)
	for _, k := range kinds {
		if k == taskCheckin {
			t.Fatalf("已禁用的任务不该因重试复活（wake=%v kinds=%v）", wake, kinds)
		}
	}
}

// TestDispatchRecordsLedger 端到端：dispatch 跑一轮后台账里必须有记录。
func TestDispatchRecordsLedger(t *testing.T) {
	dir := t.TempDir()
	s := New(Config{LedgerFile: filepath.Join(dir, "ledger.json")})
	s.cfg.CatDisabled = true

	// cat 是纯脚本类、不需要 pool/upstream —— 用它跑一轮最安全。
	s.dispatch(context.Background(), taskCat)

	runs := s.Runs()
	if _, ok := runs["cat"]; !ok {
		t.Fatalf("dispatch 后台账里应有 cat 记录，实际 %+v", runs)
	}
}

// TestRunTaskNowRecordsManualTrigger 锁住手动入口的记账语义（2.28 补）。
//
// 缺口背景：job 子系统（/admin/jobs/{kind}）原先直接调 RunXxxNow()，
// **绕过 dispatch**，于是手动轮不写台账 —— 运维"刚点的那次到底成没成"
// 在 /status 的 task_ledger 里查不到，而那恰恰是最想对账的场景。
func TestRunTaskNowRecordsManualTrigger(t *testing.T) {
	dir := t.TempDir()
	s := New(Config{LedgerFile: filepath.Join(dir, "ledger.json")})
	s.cfg.RetryDelayMinutes = 5 // 开着重试，用来验证"手动不排重试"

	if !s.RunTaskNow("cat") {
		t.Fatal("RunTaskNow(cat) 应返回 true")
	}
	r, ok := s.Runs()["cat"]
	if !ok {
		t.Fatalf("手动轮应写台账，实际 %+v", s.Runs())
	}
	if r.Trigger != taskledger.TriggerManual {
		t.Fatalf("trigger=%q，期望 %q", r.Trigger, taskledger.TriggerManual)
	}
	if st, ok := s.RetryStates()["cat"]; ok && st.Next != nil {
		t.Fatalf("人工触发不该排重试，实际 %+v", st)
	}

	// 未知 kind 必须返回 false 且不写台账。
	if s.RunTaskNow("nope") {
		t.Fatal("未知 kind 应返回 false")
	}
}

// TestRecordManualCheckin 锁住签到的手动记账口径（2.28 补）。
//
// 签到走不了 RunTaskNow（要 CheckinAll 的逐号返回值填面板结果行），
// 因此单开一个"只记账、不跑任务"的入口。判据必须与 dispatch 的 checkin 分支一致。
func TestRecordManualCheckin(t *testing.T) {
	dir := t.TempDir()
	s := New(Config{LedgerFile: filepath.Join(dir, "ledger.json")})
	s.cfg.RetryDelayMinutes = 5

	outs := []CheckinOutcome{{Status: CheckinOK}, {Status: CheckinFail}}
	s.RecordManualCheckin(outs, nil)

	r, ok := s.Runs()["checkin"]
	if !ok {
		t.Fatalf("应写台账，实际 %+v", s.Runs())
	}
	if r.Total != 2 || r.OK != 1 || r.Fail != 1 {
		t.Fatalf("计数不对：total=%d ok=%d fail=%d", r.Total, r.OK, r.Fail)
	}
	if r.Trigger != taskledger.TriggerManual {
		t.Fatalf("trigger=%q 期望 manual", r.Trigger)
	}
	// 人工触发即使全灭也不排重试。
	s.RecordManualCheckin([]CheckinOutcome{{Status: CheckinFail}}, nil)
	if st, ok := s.RetryStates()["checkin"]; ok && st.Next != nil {
		t.Fatalf("人工触发不该排重试，实际 %+v", st)
	}

	// nil Scheduler 不应 panic（防御：调用方可能没接线）。
	var nilS *Scheduler
	nilS.RecordManualCheckin(nil, nil)
}

// TestKindByNameRoundTrip 锁住 String() ↔ kindByName 的双向一致。
//
// 这两张表一旦对不上，台账就会写入"谁也不认识的 kind"，而 takeRetryTrigger
// 也永远反查不到 —— 症状是"重试排了但从不执行"，且没有任何报错。
func TestKindByNameRoundTrip(t *testing.T) {
	all := []taskKind{taskCheckin, taskTravel, taskActivity, taskKeepalive, taskSchool, taskCat, taskTraeCheckin}
	for _, k := range all {
		name := k.String()
		if name == "unknown" {
			t.Fatalf("%v 缺少 String() 映射", k)
		}
		back, ok := kindByName(name)
		if !ok || back != k {
			t.Fatalf("round-trip 失败：%v → %q → (%v, %v)", k, name, back, ok)
		}
	}
}
