package scheduler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/pool"
	"workbuddy2api/internal/upstream"
)

// traeAcct 构造一个判为 realm="trae" 的账号（trae 凭据段非空 → realmLocked 返回 trae）。
//
// 用真实凭据段而非伪造 realm 字段：realmLocked 对 trae 的判定正是"段非空"，
// 这样构造出的账号与登录落盘产出的账号形态一致（realm 字段本身还留着，
// 但 trae 判定先于 domain/逃生门分支命中）。
func traeAcct(uid string, expires int64) *auth.Auth {
	a := &auth.Auth{UID: uid, AccessToken: "jwt", RefreshToken: "rt", ExpiresAt: expires}
	a.SetTraeRaw([]byte(`{"jwt":"jwt","uid":"` + uid + `","machine_id":"m","device_id":"d"}`))
	return a
}

// TestNextWakeTraeCheckinDefault8 默认 8 点时点应被排入，且 kind 正确。
func TestNextWakeTraeCheckinDefault8(t *testing.T) {
	s := New(Config{
		CheckinDisabled:   true,
		TravelDisabled:    true,
		ActivityDisabled:  true,
		KeepaliveDisabled: true,
		SchoolDisabled:    true,
		CatDisabled:       true,
		TraeCheckinHours:  []int{8},
	})
	at, kinds := s.nextWake(time.Date(2026, 9, 11, 6, 0, 0, 0, time.Local))
	if want := time.Date(2026, 9, 11, 8, 0, 0, 0, time.Local); !at.Equal(want) {
		t.Errorf("next=%v want %v", at, want)
	}
	if len(kinds) != 1 || kinds[0] != taskTraeCheckin {
		t.Errorf("kinds=%v want [trae_checkin]", kinds)
	}
}

// TestTraeCheckinHoursIndependentFromCN Trae 时点与 CN 签到时点互不牵制。
//
// 这是把 Trae 单列一类 taskKind 的**核心理由**：CN 配 0 点、Trae 配 8 点，
// 两者必须各自独立生效（合并进 taskCheckin 就做不到）。
func TestTraeCheckinHoursIndependentFromCN(t *testing.T) {
	s := New(Config{
		CheckinHours:      []int{0},
		TraeCheckinHours:  []int{8},
		TravelDisabled:    true,
		ActivityDisabled:  true,
		KeepaliveDisabled: true,
		SchoolDisabled:    true,
		CatDisabled:       true,
	})
	// 0 点刚过（00:30）→ 下一次应是 8:00 的 Trae 签到（不是次日 0 点的 CN 签到）。
	at, kinds := s.nextWake(time.Date(2026, 9, 11, 0, 30, 0, 0, time.Local))
	if want := time.Date(2026, 9, 11, 8, 0, 0, 0, time.Local); !at.Equal(want) {
		t.Fatalf("next=%v want %v（Trae 8 点独立于 CN 0 点）", at, want)
	}
	if len(kinds) != 1 || kinds[0] != taskTraeCheckin {
		t.Errorf("kinds=%v want [trae_checkin]", kinds)
	}
}

// TestDispatchTraeCheckinInvokesInjected 派发 trae_checkin 会调用注入的执行器，
// 并把返回计数折进台账口径（total = ok+already+fail+skipped）。
func TestDispatchTraeCheckinInvokesInjected(t *testing.T) {
	var calls atomic.Int32
	s := New(Config{
		LedgerFile: t.TempDir() + "/ledger.json",
		TraeCheckin: func(ctx context.Context) (int, int, int, int) {
			calls.Add(1)
			return 2, 1, 1, 3 // ok=2 already=1 fail=1 skipped=3
		},
	})
	s.dispatch(context.Background(), taskTraeCheckin)

	if calls.Load() != 1 {
		t.Fatalf("注入的执行器调用次数=%d want 1", calls.Load())
	}
	run, ok := s.Runs()["trae_checkin"]
	if !ok {
		t.Fatal("台账里应有 trae_checkin 记录")
	}
	if run.OK != 2 || run.Already != 1 || run.Fail != 1 || run.Skipped != 3 || run.Total != 7 {
		t.Errorf("台账计数错误: %+v", run)
	}
}

// TestTraeCheckinNotWiredIsNoop 未接线时是 no-op，且**不计失败**（不触发无意义重试）。
func TestTraeCheckinNotWiredIsNoop(t *testing.T) {
	s := New(Config{}) // TraeCheckin == nil
	tally := s.runTraeCheckin(context.Background())
	if tally.fail != 0 || tally.total != 0 {
		t.Errorf("未接线应零计数零失败: %+v", tally)
	}
	if tally.note == "" {
		t.Error("应记一条未接线 note 便于排查")
	}
}

// TestCheckinAllRoutesTraeInlined 主「签到」（CheckinAll）对 trae 账号走 TraeCheckinOne，
// **不再**记 "non-workbuddy realm" 跳过。
//
// ★ 锁 2.31 用户反馈：点手动「签到」时 trae 账号被当 non-workbuddy 跳过（截图），
// 用户以为签到坏了。修法：CheckinAll 内联 trae 账号到 TraeCheckinOne。
func TestCheckinAllRoutesTraeInlined(t *testing.T) {
	called := 0
	s := New(Config{
		TraeCheckinOne: func(ctx context.Context, a *auth.Auth) CheckinOutcome {
			called++
			return CheckinOutcome{UID: a.UID, Status: CheckinOK}
		},
	})
	p := s.cfg.Pool
	if p == nil {
		p = pool.New("")
		s.cfg.Pool = p
	}
	p.Add(traeAcct("tr-inline", 9999999999))

	out, err := s.CheckinAll()
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if called != 1 {
		t.Fatalf("TraeCheckinOne 调用次数=%d want 1（trae 账号应被内联签到，而非跳过）", called)
	}
	var got *CheckinOutcome
	for i := range out {
		if out[i].UID == "tr-inline" {
			got = &out[i]
		}
	}
	if got == nil {
		t.Fatal("回执里应有 trae 账号")
	}
	if got.Status != CheckinOK {
		t.Errorf("status=%q want ok（不再是 skipped/non-workbuddy realm）", got.Status)
	}
}

// TestCheckinAllTraeSkippedWhenNotWired 未接 TraeCheckinOne 时，trae 账号记 skipped（零回归）。
func TestCheckinAllTraeSkippedWhenNotWired(t *testing.T) {
	s := New(Config{}) // TraeCheckinOne == nil
	s.cfg.Pool = pool.New("")
	s.cfg.Pool.Add(traeAcct("tr-nw", 9999999999))
	out, _ := s.CheckinAll()
	var got *CheckinOutcome
	for i := range out {
		if out[i].UID == "tr-nw" {
			got = &out[i]
		}
	}
	if got == nil || got.Status != CheckinSkipped {
		t.Fatalf("未接线时 trae 账号应记 skipped: %+v", got)
	}
}

// TestTraeCheckinDisabledNoSlot 显式禁用后排程里不再有 Trae 时点。
//
// ★ 2.39 起 qoder 域签到（默认 10 点）也进候选，故这里一并禁用 qoder ——
// 本测的意图是"全部任务都关掉后没有唤醒时点"。
func TestTraeCheckinDisabledNoSlot(t *testing.T) {
	s := New(Config{
		CheckinDisabled:      true,
		TravelDisabled:       true,
		ActivityDisabled:     true,
		KeepaliveDisabled:    true,
		SchoolDisabled:       true,
		CatDisabled:          true,
		TraeCheckinDisabled:  true,
		TraeCheckinHours:     []int{8},
		QoderCheckinDisabled: true,
		QoderCheckinHours:    []int{10},
	})
	at, kinds := s.nextWake(time.Date(2026, 9, 11, 6, 0, 0, 0, time.Local))
	if !at.IsZero() || len(kinds) != 0 {
		t.Errorf("全禁用时不该有唤醒时点: at=%v kinds=%v", at, kinds)
	}
}

// TestQoderCheckinDisabledNoSlot 显式禁用 qoder 后其签到时点消失（独立开关生效）。
func TestQoderCheckinDisabledNoSlot(t *testing.T) {
	s := New(Config{
		CheckinDisabled:      true,
		TravelDisabled:       true,
		ActivityDisabled:     true,
		KeepaliveDisabled:    true,
		SchoolDisabled:       true,
		CatDisabled:          true,
		TraeCheckinDisabled:  true,
		QoderCheckinDisabled: true,
		QoderCheckinHours:    []int{10},
	})
	at, kinds := s.nextWake(time.Date(2026, 9, 11, 6, 0, 0, 0, time.Local))
	if !at.IsZero() || len(kinds) != 0 {
		t.Errorf("全禁用时不该有唤醒时点: at=%v kinds=%v", at, kinds)
	}
	// 反向：启用 qoder 后应有 10 点独立时点。
	s2 := New(Config{
		CheckinDisabled:     true,
		TravelDisabled:      true,
		ActivityDisabled:    true,
		KeepaliveDisabled:   true,
		SchoolDisabled:      true,
		CatDisabled:         true,
		TraeCheckinDisabled: true,
		QoderCheckinHours:   []int{10},
	})
	at2, kinds2 := s2.nextWake(time.Date(2026, 9, 11, 6, 0, 0, 0, time.Local))
	if want := time.Date(2026, 9, 11, 10, 0, 0, 0, time.Local); !at2.Equal(want) {
		t.Errorf("next=%v want %v（qoder 10:00 独立时点）", at2, want)
	}
	if len(kinds2) != 1 || kinds2[0] != taskQoderCheckin {
		t.Errorf("kinds=%v want [qoder_checkin]", kinds2)
	}
}

// ── WorkBuddy 域门控：CN 任务不得误打非 WorkBuddy 账号 ────────────────

// TestCNCheckinRoutesTraeNotToWorkBuddy trae 账号在 CN 签到循环里**绝不打 WorkBuddy 上游**，
// 而是走 Trae 自己的签到链。
//
// ★ 这是 2.31 修的**真实缺陷**回归锚：trae 账号带顶层 refreshToken，会通过
// "token 非空"判据；若不按 realm 分流，就会拿 Trae JWT 去打 WorkBuddy /daily-checkin，
// 必然 401 并污染该号连败计数。修法 = realm 分派：trae → TraeCheckinOne。
// （此前本用例断言 trae 记 "non-workbuddy realm" skipped；后改为内联签到，
//
//	故状态断言随之更新，但"零 WorkBuddy 调用"这条**始终不变**。）
func TestCNCheckinRoutesTraeNotToWorkBuddy(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "trae must not reach WorkBuddy upstream", 404)
	}))
	defer srv.Close()

	p := pool.New("")
	// trae 账号：带 refreshToken（正是会通过旧判据的形态）。
	p.Add(traeAcct("t1", 9999999999))
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	var routed int
	s := New(Config{Pool: p, Upstream: up,
		TraeCheckinOne: func(ctx context.Context, a *auth.Auth) CheckinOutcome {
			routed++
			return CheckinOutcome{UID: a.UID, Status: CheckinOK}
		}})

	out, err := s.CheckinAll()
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if calls.Load() != 0 {
		t.Errorf("trae 账号不该被 CN 签到打到 WorkBuddy 上游: calls=%d", calls.Load())
	}
	if routed != 1 {
		t.Errorf("trae 账号应走 TraeCheckinOne（routed=%d want 1）", routed)
	}
	if len(out) != 1 || out[0].Status != CheckinOK {
		t.Fatalf("trae 账号应记 ok（走 Trae 链）: %+v", out)
	}
}

// TestCNKeepaliveSkipsNonWorkBuddy trae 账号不得进 CN token 保活。
func TestCNKeepaliveSkipsNonWorkBuddy(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "non-workbuddy must not reach here", 404)
	}))
	defer srv.Close()

	p := pool.New("")
	p.Add(traeAcct("t1", 1))
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	s := New(Config{Pool: p, Upstream: up})

	s.RunKeepaliveNow()
	if calls.Load() != 0 {
		t.Errorf("trae 账号不该被 CN keepalive 打到上游: calls=%d", calls.Load())
	}
}

// TestCNTravelSkipsNonWorkBuddy trae 账号不得进猫猫旅行。
func TestCNTravelSkipsNonWorkBuddy(t *testing.T) {
	fastTravel(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "non-workbuddy must not reach here", 404)
	}))
	defer srv.Close()

	p := pool.New("")
	p.Add(traeAcct("t1", 9999999999))
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	s := New(Config{Pool: p, Upstream: up})

	s.RunTravelNow()
	if calls.Load() != 0 {
		t.Errorf("trae 账号不该被旅行打到上游: calls=%d", calls.Load())
	}
}

// TestCNActivitySkipsNonWorkBuddy trae 账号不得进活跃上报。
func TestCNActivitySkipsNonWorkBuddy(t *testing.T) {
	fastActivity(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "non-workbuddy must not reach here", 404)
	}))
	defer srv.Close()

	p := pool.New("")
	p.Add(traeAcct("t1", 9999999999))
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL, GlobalEnabled: true}
	s := New(Config{Pool: p, Upstream: up, ActivityReportCount: 1})

	s.RunActivityNow()
	if calls.Load() != 0 {
		t.Errorf("trae 账号不该被活跃上报打到上游: calls=%d", calls.Load())
	}
}

// TestClaimGrowthRewardsSkipsNonWorkBuddy 导出方法自身的防御门控。
func TestClaimGrowthRewardsSkipsNonWorkBuddy(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "non-workbuddy must not reach here", 404)
	}))
	defer srv.Close()

	p := pool.New("")
	p.Add(traeAcct("t1", 9999999999))
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	s := New(Config{Pool: p, Upstream: up})

	s.claimGrowthRewards(p.AuthByUID("t1"))
	if calls.Load() != 0 {
		t.Errorf("trae 账号不该进连登奖励链: calls=%d", calls.Load())
	}
}

// ── Qoder 域（第 5 上游）────────────────────────────────────────────

// qoderAcct 构造一个判为 realm="qoder" 的账号（qoder 凭据段非空 → realmLocked 返回 qoder）。
func qoderAcct(uid string) *auth.Auth {
	a := &auth.Auth{UID: uid, AccessToken: "at-" + uid, RefreshToken: "rt"}
	a.SetQoderRaw([]byte(`{"access_token":"at-` + uid + `","refresh_token":"rt","uid":"` + uid + `","realm":"cn"}`))
	return a
}

// TestNextWakeQoderCheckinDefault10 默认 10 点时点应被排入，且 kind 正确。
func TestNextWakeQoderCheckinDefault10(t *testing.T) {
	s := New(Config{
		CheckinDisabled:     true,
		TravelDisabled:      true,
		ActivityDisabled:    true,
		KeepaliveDisabled:   true,
		SchoolDisabled:      true,
		CatDisabled:         true,
		TraeCheckinDisabled: true,
		QoderCheckinHours:   []int{10},
	})
	at, kinds := s.nextWake(time.Date(2026, 9, 11, 6, 0, 0, 0, time.Local))
	if want := time.Date(2026, 9, 11, 10, 0, 0, 0, time.Local); !at.Equal(want) {
		t.Errorf("next=%v want %v", at, want)
	}
	if len(kinds) != 1 || kinds[0] != taskQoderCheckin {
		t.Errorf("kinds=%v want [qoder_checkin]", kinds)
	}
}

// TestDispatchQoderCheckinInvokesInjected 派发 qoder_checkin 会调用注入的执行器，
// 并把返回计数折进台账口径。
func TestDispatchQoderCheckinInvokesInjected(t *testing.T) {
	var calls atomic.Int32
	s := New(Config{
		LedgerFile: t.TempDir() + "/ledger.json",
		QoderCheckin: func(ctx context.Context) (int, int, int, int) {
			calls.Add(1)
			return 2, 1, 1, 3
		},
	})
	s.dispatch(context.Background(), taskQoderCheckin)

	if calls.Load() != 1 {
		t.Fatalf("注入的执行器调用次数=%d want 1", calls.Load())
	}
	run, ok := s.Runs()["qoder_checkin"]
	if !ok {
		t.Fatal("台账里应有 qoder_checkin 记录")
	}
	if run.OK != 2 || run.Already != 1 || run.Fail != 1 || run.Skipped != 3 || run.Total != 7 {
		t.Errorf("台账计数错误: %+v", run)
	}
}

// TestQoderCheckinNotWiredIsNoop 未接线时是 no-op，且**不计失败**。
func TestQoderCheckinNotWiredIsNoop(t *testing.T) {
	s := New(Config{}) // QoderCheckin == nil
	tally := s.runQoderCheckin(context.Background())
	if tally.fail != 0 || tally.total != 0 {
		t.Errorf("未接线应零计数零失败: %+v", tally)
	}
	if tally.note == "" {
		t.Error("应记一条未接线 note 便于排查")
	}
}

// TestCheckinAllRoutesQoderInlined 主「签到」（CheckinAll）对 qoder 账号走 QoderCheckinOne，
// **不再**记 "non-workbuddy realm" 跳过。
func TestCheckinAllRoutesQoderInlined(t *testing.T) {
	called := 0
	s := New(Config{
		QoderCheckinOne: func(ctx context.Context, a *auth.Auth) CheckinOutcome {
			called++
			return CheckinOutcome{UID: a.UID, Status: CheckinOK}
		},
	})
	p := s.cfg.Pool
	if p == nil {
		p = pool.New("")
		s.cfg.Pool = p
	}
	p.Add(qoderAcct("qd-inline"))

	out, err := s.CheckinAll()
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if called != 1 {
		t.Fatalf("QoderCheckinOne 调用次数=%d want 1（qoder 账号应被内联签到，而非跳过）", called)
	}
	var got *CheckinOutcome
	for i := range out {
		if out[i].UID == "qd-inline" {
			got = &out[i]
		}
	}
	if got == nil {
		t.Fatal("回执里应有 qoder 账号")
	}
	if got.Status != CheckinOK {
		t.Errorf("status=%q want ok（不再是 skipped/non-workbuddy realm）", got.Status)
	}
}

// TestCheckinAllQoderSkippedWhenNotWired 未接线时 qoder 账号记 skipped（零回归）。
func TestCheckinAllQoderSkippedWhenNotWired(t *testing.T) {
	s := New(Config{}) // QoderCheckinOne == nil
	s.cfg.Pool = pool.New("")
	s.cfg.Pool.Add(qoderAcct("qd-nw"))
	out, _ := s.CheckinAll()
	var got *CheckinOutcome
	for i := range out {
		if out[i].UID == "qd-nw" {
			got = &out[i]
		}
	}
	if got == nil || got.Status != CheckinSkipped {
		t.Fatalf("未接线时 qoder 账号应记 skipped: %+v", got)
	}
}

// TestCNCheckinRoutesQoderNotToWorkBuddy qoder 账号在 CN 签到循环里**绝不打 WorkBuddy 上游**。
//
// ★ 与 trae 同类回归锚：qoder 账号带顶层 refreshToken，会通过 "token 非空"判据；
// 若不按 realm 分流，就会拿 Qoder 凭据去打 WorkBuddy /daily-checkin，必然 401 并误罚号。
func TestCNCheckinRoutesQoderNotToWorkBuddy(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "qoder account must not reach WorkBuddy upstream", 401)
	}))
	defer srv.Close()

	p := pool.New("")
	p.Add(qoderAcct("qd-route"))
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	s := New(Config{
		Pool:     p,
		Upstream: up,
		QoderCheckinOne: func(ctx context.Context, a *auth.Auth) CheckinOutcome {
			return CheckinOutcome{UID: a.UID, Status: CheckinOK}
		},
	})
	if _, err := s.CheckinAll(); err != nil {
		t.Fatalf("CheckinAll err=%v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("qoder 账号签到打到了 WorkBuddy 上游（calls=%d）", calls.Load())
	}
}
