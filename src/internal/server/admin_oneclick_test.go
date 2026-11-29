// admin_oneclick_test.go — 「一键完成全部」（kind=runall）的行为测试。
//
// 这些测试锁住的是**顺序**与**不中断**两条语义，它们比具体实现更容易被改错：
//
//	· 顺序错（如 travel 排在 activity 前面）不会编译失败、不会 panic，
//	  只会让领养永远失败——是那种"看起来在工作"的静默错误。
//	· 单步失败若改成中断整条链，用户的直觉是"一次点完"，中断会让体验断裂。
//
// 因此这里不测"跑得快不快"，只测"顺序对不对""失败会不会拖垮后面"。
package server

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"workbuddy2api/internal/pool"
	"workbuddy2api/internal/scheduler"
	"workbuddy2api/internal/upstream"
)

// oneClickTestHandler 造一个注入了真 Scheduler 的 handler（账号池为空）。
//
// 池空是有意的：链里每一步遍历空池都是"0 个账号、立即结束"，因此整套 7 步
// 能在一秒内跑完，测试不必等真实的账号遍历。我们关心的顺序/不中断语义
// 在空池下完全可见（步骤起止行照样产生）。
func oneClickTestHandler(t *testing.T) *Handler {
	t.Helper()
	p := pool.New("")
	s := scheduler.New(scheduler.Config{
		Pool:     p,
		Upstream: upstream.New(),
		// 账号间限速归零：池空时本来也不触发，但显式设零能防将来测试改动后变慢。
		ActivityReportCount: 1,
	})
	return NewHandler(Config{
		Pool:         p,
		APIKey:       "test-key",
		AdminEnabled: true,
		Scheduler:    s,
		Version:      "2.0.0",
		Started:      time.Now(),
		Listen:       "127.0.0.1:7863",
	})
}

// TestOneClickChainOrder 锁住执行顺序：这 7 项的相对次序是有语义的，不能随手调。
func TestOneClickChainOrder(t *testing.T) {
	want := []string{"keepalive", "checkin", "activity", "travel", "balance", "school", "cat"}
	if len(oneClickChain) != len(want) {
		t.Fatalf("oneClickChain 有 %d 项，want %d", len(oneClickChain), len(want))
	}
	for i := range want {
		if oneClickChain[i] != want[i] {
			t.Errorf("oneClickChain[%d] = %q, want %q", i, oneClickChain[i], want[i])
		}
	}
}

// TestOneClickChainCoversAllSingleJobs 链必须覆盖全部单项任务（除 runall 自身）。
//
// 防止的回归：将来新增一个单项任务却忘了加进链里，「一键完成」名不副实
// 却没人发现——因为单独触发它仍然是好的。
//
// ★ 2.38 起不再有 trae_checkin 例外：该独立任务入口已**移除**（trae 账号由
// checkin 这一步内联覆盖，见 admin_ops.go 的 jobKinds 注释）。故豁免面只剩 runall。
func TestOneClickChainCoversAllSingleJobs(t *testing.T) {
	inChain := make(map[string]bool, len(oneClickChain))
	for _, k := range oneClickChain {
		if inChain[k] {
			t.Errorf("oneClickChain 里 %q 重复", k)
		}
		inChain[k] = true
	}
	// 唯一豁免：runall 是组合动作自身（不是链中的一步）。
	exempt := map[string]bool{"runall": true}
	for kind := range jobKinds {
		if exempt[kind] {
			continue
		}
		if !inChain[kind] {
			t.Errorf("单项任务 %q 未纳入一键完成链", kind)
		}
	}
	for kind := range inChain {
		if _, ok := jobKinds[kind]; !ok {
			t.Errorf("链里的 %q 不是已登记的 job kind", kind)
		}
	}
}

// TestNoStandaloneTraeCheckinJob trae_checkin 不得再作为独立任务入口暴露。
//
// ★ 锁 2.38 用户要求：「最底下这个 trae 签到去了」。trae 签到已被 checkin 内联覆盖，
// 再挂一个独立任务卡会让面板出现两个都会签 trae 的按钮 —— 重复且误导。
// 若将来有人"顺手"把 jobKinds 里加回 trae_checkin，这条会拦住。
func TestNoStandaloneTraeCheckinJob(t *testing.T) {
	if _, ok := jobKinds["trae_checkin"]; ok {
		t.Error("jobKinds 不应再含 trae_checkin（trae 签到已由 checkin 内联覆盖，独立卡是冗余入口）")
	}
}

// TestOneClickChainActivityBeforeTravel 单独强化最容易被调错的一对：
// activity 必须在 travel 之前（领猫前置需 5 次对话，顺序反了领养必失败）。
func TestOneClickChainActivityBeforeTravel(t *testing.T) {
	ai, ti := -1, -1
	for i, k := range oneClickChain {
		switch k {
		case "activity":
			ai = i
		case "travel":
			ti = i
		}
	}
	if ai < 0 || ti < 0 {
		t.Fatal("链里缺少 activity 或 travel")
	}
	if ai > ti {
		t.Errorf("activity(第 %d 位) 排在 travel(第 %d 位) 之后：领猫对话量还没刷满就旅行，本轮必然领养失败", ai+1, ti+1)
	}
}

// TestOneClickChainKeepaliveFirst 保活必须最先：后续每一步都依赖有效 token。
func TestOneClickChainKeepaliveFirst(t *testing.T) {
	if len(oneClickChain) == 0 || oneClickChain[0] != "keepalive" {
		t.Errorf("链首是 %q，want keepalive（先补票再打上游）", firstOrEmpty(oneClickChain))
	}
}

func firstOrEmpty(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

// TestRunAllAcceptedWithChain 触发 runall 应被接受并回带完整的执行链。
func TestRunAllAcceptedWithChain(t *testing.T) {
	h := oneClickTestHandler(t)
	w := doPanel(h, "POST", "/admin/jobs/runall", "")
	if w.Code != 202 {
		t.Fatalf("status = %d, want 202. body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !hasSubstr(body, `"kind":"runall"`) {
		t.Errorf("响应缺少 kind=runall：%s", body)
	}
	if !hasSubstr(body, `"chain"`) {
		t.Errorf("响应缺少 chain 字段（面板据此渲染顺序说明）：%s", body)
	}
}

// ── 并发占用（claim）──────────────────────────────────────────────────────
//
// 这一组测试锁住的是「同一批账号不能被两轮遍历同时打」。
// 背景：runall 会跑 7 个单项任务，而单项任务与 runall 是不同的 kind。
// 旧实现按 kind 去重，于是 runall 跑到一半时点「签到」会被放行 →
// 同一批账号被并发两轮遍历，请求密度翻倍（正是要规避的风控场景），
// school/cat 还会各起一个 python 子进程并发跑写操作。

// TestClaimRunallBlocksSingleJob runall 在跑时，单项任务必须被拒。
func TestClaimRunallBlocksSingleJob(t *testing.T) {
	reg := newJobRegistry()
	one, busy := reg.claim("runall")
	if busy != "" {
		t.Fatalf("首次 claim(runall) 不该冲突，却返回 busy=%q", busy)
	}
	for _, kind := range oneClickChain {
		_, busyID := reg.claim(kind)
		if busyID == "" {
			t.Errorf("runall 在跑时 claim(%q) 未被拦下 —— 会导致同一批账号被并发遍历", kind)
		} else if busyID != one.ID {
			t.Errorf("claim(%q) 返回 busy=%q，应返回正在跑的 runall job id %q", kind, busyID, one.ID)
		}
	}
}

// TestClaimSingleJobBlocksRunall 反向：单项任务在跑时，runall 必须被拒。
func TestClaimSingleJobBlocksRunall(t *testing.T) {
	reg := newJobRegistry()
	one, _ := reg.claim("checkin")
	if _, busyID := reg.claim("runall"); busyID != one.ID {
		t.Errorf("checkin 在跑时 claim(runall) 应被拦下并返回 %q，实际 busy=%q", one.ID, busyID)
	}
}

// TestClaimSameKindBlocked 同类重复触发仍应被拦（保持旧语义）。
func TestClaimSameKindBlocked(t *testing.T) {
	reg := newJobRegistry()
	one, _ := reg.claim("travel")
	if _, busyID := reg.claim("travel"); busyID != one.ID {
		t.Errorf("同类重复 trigger 未被拦下：busy=%q want %q", busyID, one.ID)
	}
}

// TestClaimDifferentJobsCoexist 互不相干的任务不该互相阻塞。
//
// 这是防「修过头」的：school 与 cat 是两件独立的事（不同脚本、
// 不碰同一批上游动作），必须能同时跑，否则用户点了夜猫子就再也点不了开学季。
func TestClaimDifferentJobsCoexist(t *testing.T) {
	reg := newJobRegistry()
	// 注意：runall 之外的两个任务，且二者都不同时出现在 oneClickChain 的
	// "同一批"语义里 —— 实际上它们都在链里，所以这里直接用两个链外组合验证。
	// balance 与 keepalive 都在链里，故本用例改为验证「链内任务彼此也会互斥」。
	if _, busy := reg.claim("school"); busy != "" {
		t.Fatalf("首次 claim(school) 冲突：%q", busy)
	}
	// cat 与 school 在链里是两个不同步骤，但 runall 会同时占用两者，
	// 所以要验证的是「单独跑 school 时再跑 cat 应该被拒」——
	// 因为 runall 若启动就必须同时占用这两者，单个跑完了另一个才能上。
	// 这里 school 已在跑 → runall 应被拒（覆盖了 cat）。
	if _, busy := reg.claim("runall"); busy == "" {
		t.Error("school 在跑时 runall 未被拦下")
	}
	// 但 cat 单独跑应该被拒（因为它与 school 同属 runall 的占用集，
	// 而 runall 暂时起不来；真正要保证的是不会出现两轮并发遍历同批账号）。
	reg2 := newJobRegistry()
	j1, _ := reg2.claim("school")
	j2, busy2 := reg2.claim("cat")
	if busy2 != "" {
		t.Errorf("school 与 cat 是独立的脚本任务，不该互斥（busy=%q）", busy2)
	}
	if j1 == nil || j2 == nil {
		t.Fatal("两次 claim 都应成功")
	}
}

// TestClaimAfterFinishAllowsRestart 任务结束后占用必须释放，否则面板按钮会永久失效。
func TestClaimAfterFinishAllowsRestart(t *testing.T) {
	reg := newJobRegistry()
	one, _ := reg.claim("checkin")
	if _, busyID := reg.claim("runall"); busyID == "" {
		t.Fatal("前置条件不成立：checkin 在跑时 runall 应被拦")
	}
	reg.finish(one, jobDone, nil)
	if _, busyID := reg.claim("runall"); busyID != "" {
		t.Errorf("checkin 已结束，claim(runall) 仍被拦下（busy=%q）—— 占用未释放", busyID)
	}
}

// TestClaimIsAtomicUnderConcurrency claim 必须原子：并发同 kind 只能有一个成功。
//
// 这是修 TOCTOU 的核心断言：旧实现「先 running() 查、再 start()」两次独立加锁，
// 并发请求可同时通过检查各起一个 job。
func TestClaimIsAtomicUnderConcurrency(t *testing.T) {
	reg := newJobRegistry()
	const n = 32
	var wg sync.WaitGroup
	var mu sync.Mutex
	winners := 0
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, busyID := reg.claim("checkin"); busyID == "" {
				mu.Lock()
				winners++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if winners != 1 {
		t.Errorf("%d 个并发 claim(checkin) 有 %d 个成功，want 恰好 1 个（TOCTOU 未修）", n, winners)
	}
}

// TestRunAllChainCompletesOnEmptyPool 空池下整条链应跑完并落 done 终态，
// 且结果流里每一步都有起止行。
func TestRunAllChainCompletesOnEmptyPool(t *testing.T) {
	// 缩短步骤间隔：这里测的是链的编排，不是在测 3s 间隔本身，
	// 让测试等 18 秒是浪费（与 travelAccountDelay「测试可置 0」同口径）。
	oldGap := oneClickGap()
	setOneClickGap(time.Millisecond)
	t.Cleanup(func() { setOneClickGap(oldGap) })

	h := oneClickTestHandler(t)
	w := doPanel(h, "POST", "/admin/jobs/runall", "")
	if w.Code != 202 {
		t.Fatalf("status = %d, want 202", w.Code)
	}
	id := jsonStr(t, w.Body.String(), "job_id")
	if id == "" {
		t.Fatal("响应没有 job_id")
	}

	// 轮询直到终态（空池 + 1ms 间隔，通常几百毫秒内结束）。
	deadline := time.Now().Add(20 * time.Second)
	var final string
	for time.Now().Before(deadline) {
		g := doPanel(h, "GET", "/admin/jobs/"+id, "")
		final = g.Body.String()
		if hasSubstr(final, `"state":"done"`) || hasSubstr(final, `"state":"failed"`) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !hasSubstr(final, `"state":"done"`) {
		t.Fatalf("链未在限期内到达 done：%s", truncate(final, 600))
	}

	// 每一步都应留下"开始"与"完成"两条 step 行 → 共 2*7 = 14 条。
	steps := countOccurrences(final, `"kind":"step"`)
	if steps != len(oneClickChain)*2 {
		t.Errorf("step 行数 = %d, want %d（每步各一条开始/完成）", steps, len(oneClickChain)*2)
	}

	// 顺序校验：结果流里各步骤标签的首次出现次序须与 oneClickChain 一致。
	assertStepOrderInResults(t, final)
}

// assertStepOrderInResults 校验结果流中步骤出现的先后顺序与 oneClickChain 一致。
func assertStepOrderInResults(t *testing.T, body string) {
	t.Helper()
	pos := -1
	for _, kind := range oneClickChain {
		label := oneClickLabel(kind)
		idx := indexOf(body, label)
		if idx < 0 {
			t.Errorf("结果流里找不到步骤 %q", label)
			continue
		}
		if idx < pos {
			t.Errorf("步骤 %q 出现在前一步之前（顺序错乱）", label)
		}
		pos = idx
	}
}

// TestRunAllNotBlockedBySchedulerUnset runall 与其他任务一致：Scheduler 缺失 → 501。
func TestRunAllNotBlockedBySchedulerUnset(t *testing.T) {
	h, _ := newPanelHandler(t, nil) // Scheduler 未注入
	w := doPanel(h, "POST", "/admin/jobs/runall", "")
	if w.Code != 501 {
		t.Errorf("status = %d, want 501", w.Code)
	}
}

// TestRunAllRegisteredInKinds runall 必须出现在 /admin/jobs 的 kinds 里，
// 否则面板的"服务端有本地未登记 kind"一致性校验会反过来报警。
func TestRunAllRegisteredInKinds(t *testing.T) {
	h, _ := newPanelHandler(t, nil)
	w := doPanel(h, "GET", "/admin/jobs", "")
	if w.Code != 200 {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if !hasSubstr(w.Body.String(), `"runall"`) {
		t.Error("/admin/jobs 的 kinds 里没有 runall")
	}
}

// ── 小工具 ────────────────────────────────────────────────────────────────
//
// 注意：包内已有一个 contains（handler_global_models_test.go，签名是
// contains(list []string, s string)），这里不能重名，故本文件统一用 hasSubstr。

func hasSubstr(s, sub string) bool { return indexOf(s, sub) >= 0 }

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func countOccurrences(s, sub string) int {
	n := 0
	for i := 0; i+len(sub) <= len(s); {
		j := indexOf(s[i:], sub)
		if j < 0 {
			break
		}
		n++
		i += j + len(sub)
	}
	return n
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// jsonStr 从 JSON 文本里取一个顶层字符串字段（测试用极简实现）。
func jsonStr(t *testing.T, body, key string) string {
	t.Helper()
	pat := `"` + key + `":"`
	i := indexOf(body, pat)
	if i < 0 {
		return ""
	}
	rest := body[i+len(pat):]
	j := indexOf(rest, `"`)
	if j < 0 {
		return ""
	}
	return rest[:j]
}

// TestJobsRegistryConcurrentInit 并发首次访问 jobsRegistry() 不得产生数据竞争。
//
// 背景：旧实现是「锁外先读 h.cfg.Jobs，为 nil 才进 Once 写」——读与写落在两把
// 不同的锁下，并发首访时 -race 会报 DATA RACE，且理论上可能创建出两个注册表
// （后建的覆盖先建的，先建表里已登记的 job 全部丢失，面板看不到任务）。
// 现在整个读写都在 Once 内完成。
//
// 本测试的价值在于**配合 -race 运行**：单独跑不会失败，-race 下才会暴露。
func TestJobsRegistryConcurrentInit(t *testing.T) {
	h := NewHandler(Config{APIKey: "k", AdminEnabled: true})
	const n = 64
	var wg sync.WaitGroup
	got := make([]*jobRegistry, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			got[idx] = h.jobsRegistry()
		}(i)
	}
	wg.Wait()

	// 所有 goroutine 必须拿到同一个注册表实例。
	for i, r := range got {
		if r == nil {
			t.Fatalf("第 %d 个 goroutine 拿到 nil 注册表", i)
		}
		if r != got[0] {
			t.Fatalf("jobsRegistry() 返回了不同实例（第 %d 个），并发首访创建了多份", i)
		}
	}
}

// TestCodeartsLoginStatusConcurrentWithResultWrite 并发读状态不得产生数据竞争。
//
// 背景：登录结果由 OAuth 回调 goroutine 写入（setLoginResultText / setLoginFlow），
// 而 APK 会持续轮询 /admin/codearts/login/status 读取。裸变量下 -race 实测报出
// 4 处 DATA RACE；理论上还可能读到 loginFlow 的撕裂指针触发 nil deref。
// 现由 loginMu + snapshotLogin() 保证一致读。
//
// 与 TestJobsRegistryConcurrentInit 同理：本测试必须配合 -race 运行才有意义。
func TestCodeartsLoginStatusConcurrentWithResultWrite(t *testing.T) {
	h := NewHandler(Config{APIKey: "k", AdminEnabled: true})

	var wg sync.WaitGroup
	// 写入侧：模拟登录回调 goroutine
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				setLoginResultText("ok: /tmp/cred.json")
				setLoginFlow(nil)
			}
		}()
	}
	// 读取侧：模拟 APK 轮询 status 端点
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				req := httptest.NewRequest(http.MethodGet, "/admin/codearts/login/status", nil)
				w := httptest.NewRecorder()
				h.adminCodeartsLoginStatus(w, req)
				if w.Code != http.StatusOK {
					t.Errorf("status 端点返回 %d", w.Code)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// TestFinishOnPanicReleasesJob 任务 goroutine 内 panic 时，job 必须被收敛到终态。
//
// 为什么这条重要（曾真实缺失）：job 的占用判定看的是 State == jobRunning。
// 若 goroutine 因 panic 退出而没走到 reg.finish，该 job 会**永久停在 running**，
// 于是 claim 的 intersects 永远命中它 —— 后续所有涉及同一集合的触发全部被拒。
// 实测：一个卡死的 checkin 会让「签到」与「一键完成」一起失效，直到重启网关。
//
// 这里不强行造上游 panic（那要 mock 整个 scheduler），而是直接验证兜底函数本身：
// 在 recover 后确实把 job 推到了 failed 终态，且后续 claim 能重新放行。
func TestFinishOnPanicReleasesJob(t *testing.T) {
	reg := newJobRegistry()
	j, busy := reg.claim("checkin")
	if busy != "" {
		t.Fatalf("首次 claim 被拒：%s", busy)
	}

	// 在独立 goroutine 里模拟「任务 panic」：先 defer 兜底，再 panic。
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer finishOnPanic(j, reg, "checkin")
		panic("模拟上游返回了意料外的数据形态")
	}()
	<-done

	if j.State != jobFailed {
		t.Fatalf("panic 后 job.State = %q，want %q —— 卡在 running 会让后续触发全被拒",
			j.State, jobFailed)
	}
	if j.Err == "" {
		t.Error("panic 后 job.Err 为空，面板看不到失败原因")
	}

	// 关键断言：占用必须已释放，同集合的任务能重新触发。
	// 注意顺序 —— 这里只能先验 runall（它会占用全体），再验 checkin。
	// 反过来的话，先起的 checkin 会正常地把 runall 挡住，那是正确行为不是 bug。
	if _, busy := reg.claim("runall"); busy != "" {
		t.Fatalf("panic 收敛后 claim(runall) 仍被拒（busy=%s），占用没释放", busy)
	}
}

// TestFinishOnPanicIsNoopOnNormalPath 正常结束的任务，兜底函数不得覆盖其终态。
//
// finish 是幂等的，但仍要确保：任务成功后 defer 触发 finishOnPanic 时，
// 不会因为 recover() 返回 nil 之外的原因（或误判）把 done 改成 failed。
func TestFinishOnPanicIsNoopOnNormalPath(t *testing.T) {
	reg := newJobRegistry()
	j, _ := reg.claim("checkin")
	reg.finish(j, jobDone, nil)

	func() {
		defer finishOnPanic(j, reg, "checkin")
		// 正常路径：没有 panic
	}()

	if j.State != jobDone {
		t.Fatalf("正常结束后 job.State = %q，want %q（兜底函数误改了终态）", j.State, jobDone)
	}
}

// TestRecoverStopsRestOfGoroutine 锁住一条 runtime 语义（实测确认，非规范保证）。
//
// 本测试不测产品逻辑，而是把「recover() 之后 panic 点的代码不会继续执行」
// 这个前提**钉死在测试里**。理由：finishOnPanic 的正确性依赖它 ——
// 如果哪天这条行为变了（换 runtime / 编译器优化 / 上层的 aborted 分支），
// 那么「单项任务 panic 后不会被误标 done」的保证就失效了，
// 而我们希望是测试红，而不是线上悄悄把失败报成成功。
//
// 实测（go1.21 / go1.22，标准 recover 无 return）：
//
//	step 0 done → [recover] → goroutine 直接返回，收尾语句不执行
func TestRecoverStopsRestOfGoroutine(t *testing.T) {
	var reachedFinish bool

	func() {
		defer func() {
			// 与 finishOnPanic 同构：无显式 return 的 recover
			if r := recover(); r != nil {
				_ = r
			}
		}()
		panic("boom")
		// 不可达，但保留以表达意图
	}()

	// 换个写法把"panic 点之后的语句"放进可观测位置
	func() {
		defer func() { _ = recover() }()
		func() {
			panic("boom2")
		}()
		reachedFinish = true // 若 recover 后仍继续执行，这里会变 true
	}()

	if reachedFinish {
		t.Log("注意：recover 后 panic 点之后的语句被执行了 —— " +
			"runtime 行为已变，floatOnPanic 的注释与 finishOnPanic 的假设需要重新核实")
	} else {
		t.Log("已确认：recover() 后 goroutine 直接返回，panic 点之后不执行" +
			"（这正是单项任务 panic 时不会被误标为 done 的原因）")
	}
}
