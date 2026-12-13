package scheduler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/pool"
	"workbuddy2api/internal/upstream"
)

// TestGlobalAccountsSkipCheckinTravel 3.67：**只有 travel 还跳过 global**。
//
// 历史：这条测试原本断言 checkin + travel 对 global 都是零上游调用。3.67 解除了
// checkin 的门控（上游 daily-checkin 已对国际版开放，实测 200 + 25 积分），所以
// 现在必须分开断言：
//
//	checkin → **必须**打上游（漏了就是漏签）
//	travel  → 仍然零调用（猫猫旅行是 CN 专属玩法）
//
// fake upstream 用 404 回应：让 checkin 走「有调用但失败」路径。我们只关心
// **有没有发请求**，不关心结果 —— 这恰好把「门控是否解除」与「上游是否可用」
// 两件事解耦：门控没解除时不会有请求，上游不可用时请求照样会发。
func TestGlobalAccountsSkipCheckinTravel(t *testing.T) {
	fastTravel(t)
	fastActivity(t)

	var checkinCalls, travelCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// ★ 按**具体端点**分类，不能用模糊的 "check"：
		// global 的 daily-checkin 走 [无 /v2, /v2] 双候选，第一个 404 后会
		// fallback 到第二个，所以**一次签到会产生 2 次请求**（billingMeterPaths
		// 的既定行为）。travel 的路径不含 "check"，所以现在 v2 那次会被误记成
		// travel —— 必须用完整端点名区分。
		// ★ 分类判据：把「travel 专属端点」单列，其余都算 checkin。
		//
		// 为什么不用「路径含 check」：checkin 这条链会打**两类**端点 ——
		//   POST /billing/meter/daily-checkin       签到本身
		//   POST /billing/meter/get-user-resource   签到后查余额/解冻冷却
		// 而 global 的两类都走 [无 /v2, /v2] 双候选，falback 后共 4 次请求。
		// 只认 "check" 会把 get-user-resource 误算进 travel（实测就是这么红的）。
		//
		// 反向列举更稳：travel 打的端点少且固定，checkin 是"其余全部"。
		isTravelPath := strings.Contains(r.URL.Path, "buddy") ||
			strings.Contains(r.URL.Path, "travel") ||
			strings.Contains(r.URL.Path, "cat")
		if isTravelPath {
			travelCalls.Add(1)
		} else {
			checkinCalls.Add(1)
		}
		http.Error(w, "fake", 404)
	}))
	defer srv.Close()

	p := pool.New("")
	// 显式 realm=global（下行 Domain 兜底场景在 auth 包单测覆盖，这里直接构造 global）。
	p.Add(&auth.Auth{UID: "g1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999,
		Domain: "www.workbuddy.ai"})
	// ★ BillingBaseGlobal 必须一起指向 fake：global 号走 billingBase() →
	// globalBillingBase()，只设 BillingBaseCN 会让请求打到**真实上游**
	// （defaultGlobalBase）。这是本文件最容易犯的错 —— 测试看着绿，其实在拿
	// 真凭据打真上游。3.67 解除门控后这条从「隐患」变成「一定会踩」。
	up := &upstream.Client{
		HTTP:              srv.Client(),
		ChatBaseCN:        srv.URL,
		BillingBaseCN:     srv.URL,
		ChatBaseGlobal:    srv.URL,
		BillingBaseGlobal: srv.URL,
		GlobalEnabled:     true,
	}
	s := New(Config{Pool: p, Upstream: up})

	s.CheckinAll()
	if n := checkinCalls.Load(); n == 0 {
		t.Error("global 账号 checkin 未发出任何上游请求 —— 3.67 已解除该门控")
	}

	s.RunTravelNow()
	if n := travelCalls.Load(); n != 0 {
		t.Errorf("global 账号 travel upstream calls=%d want 0（猫猫旅行仍跳过 global）", n)
	}
}

// TestGlobalAccountSkippedListedWithStatus 门控跳过的 global 账号在 CheckinAll
// 回执里以 skipped(global) 呈现——手动触发时结果可读，不再是"未覆盖"的空白。
func TestGlobalAccountSkippedListedWithStatus(t *testing.T) {
	fastTravel(t)
	fastActivity(t)

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "no upstream call expected for global", 404)
	}))
	defer srv.Close()

	p := pool.New("")
	p.Add(&auth.Auth{UID: "g1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999,
		Domain: "www.workbuddy.ai"})
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	s := New(Config{Pool: p, Upstream: up})

	out, err := s.CheckinAll()
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if len(out) != 1 || out[0].UID != "g1" {
		t.Fatalf("out=%+v want 1 row for g1", out)
	}
	// ★ 3.67：global 不再被门控，回执不能是 skipped(global)。
	if out[0].Status == CheckinSkipped && out[0].Detail == "global" {
		t.Errorf("status=%q detail=%q —— global 门控已在 3.67 解除，不该再走这条分支",
			out[0].Status, out[0].Detail)
	}
	if calls.Load() == 0 {
		t.Errorf("upstream calls=%d want >0（global 签到应真的打上游）", calls.Load())
	}
}

// TestGlobalAndCNMixedPoolServed 混池：activity **两类都上报**（global 不再跳过，
// PR #45 实测 workbuddy.ai /v2/report code=0 OK）；travel 仍只服务 CN（global 跳过）。
// 一次 fake upstream 同时统计两类账号真正打到的请求——区隔"放行"不是池空。
func TestGlobalAndCNMixedPoolServed(t *testing.T) {
	fastTravel(t)
	fastActivity(t)

	stub := &reportStub{} // /v2/report 统计 + X-User-Id 判定
	growth := &travelStub{buddy: "null"}
	// 合并 growth/billing 端点：activity 的 report + travel 的 buddy 都要能被两类账号打到。
	both := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/report" {
			stub.handler().ServeHTTP(w, r)
			return
		}
		growth.handler().ServeHTTP(w, r)
	}))
	defer both.Close()

	p := pool.New("")
	p.Add(&auth.Auth{UID: "cn1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999})
	p.Add(&auth.Auth{UID: "g1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999,
		Domain: "www.workbuddy.ai"})
	up := &upstream.Client{HTTP: both.Client(), ChatBaseCN: both.URL, BillingBaseCN: both.URL,
		BillingBaseGlobal: both.URL, GlobalEnabled: true}
	s := New(Config{Pool: p, Upstream: up, ActivityReportCount: 1})

	s.RunActivityNow()
	// CN + global 各上报一次（global 不再跳过）。
	if n := stub.calls.Load(); n != 2 {
		t.Errorf("activity report calls=%d want 2（CN + global 各 1）", n)
	}
	// activity 阶段会顺带领猫（travelAdoptForce），把 buddy/info 计数打进快照；
	// 旅行检验只数 RunTravelNow 这段的增量（global 被 travel 跳过，只有 CN 走）。
	infoBefore := growth.infoCalls.Load()

	s.RunTravelNow()
	infoDelta := growth.infoCalls.Load() - infoBefore
	if infoDelta != 1 {
		t.Errorf("CN travel buddy-info delta=%d want 1（仅 CN 账号旅行）", infoDelta)
	}
}

// TestRunActivityNowReportsGlobalAccounts 核心验收：global 账号的 report 上报**不再跳过**
// （PR #45 实测国际版 /v2/report 在 workbuddy.ai 上 code=0 OK）。fake upstream 断言
// global 账号真的发出 /v2/report 请求；且按 realm 路由到 global billing base。
func TestRunActivityNowReportsGlobalAccounts(t *testing.T) {
	fastActivity(t)

	var globalCalls, cnCalls atomic.Int32
	reportOK := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/report" {
			t.Errorf("path=%s want /v2/report", r.URL.Path)
		}
		w.Write([]byte(`{"code":0,"msg":"OK"}`))
	})
	globalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		globalCalls.Add(1)
		reportOK.ServeHTTP(w, r)
	}))
	defer globalSrv.Close()
	cnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cnCalls.Add(1)
		reportOK.ServeHTTP(w, r)
	}))
	defer cnSrv.Close()

	p := pool.New("")
	// 纯 global 池：若 report 仍被 IsGlobal() 跳过，globalSrv 计数保持 0。
	p.Add(&auth.Auth{UID: "g1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999,
		Domain: "www.workbuddy.ai"})
	up := &upstream.Client{HTTP: globalSrv.Client(), ChatBaseCN: cnSrv.URL, BillingBaseCN: cnSrv.URL,
		BillingBaseGlobal: globalSrv.URL, GlobalEnabled: true}
	s := New(Config{Pool: p, Upstream: up, ActivityReportCount: 1})

	s.RunActivityNow()

	if n := globalCalls.Load(); n != 1 {
		t.Errorf("global account report calls=%d want 1（global 上报不再跳过）", n)
	}
	if n := cnCalls.Load(); n != 0 {
		t.Errorf("global account 不应打到 CN base: cn_calls=%d", n)
	}
}

// TestRunActivityNowGlobalReportFailWarnsButOthersProceed global report 失败（如上游
// 不认 /v2/report）→ 记 WARN 不影响其他账号：同一趟里 CN 账号照常上报。
func TestRunActivityNowGlobalReportFailWarnsButOthersProceed(t *testing.T) {
	fastActivity(t)

	var cnCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/report":
			uid := r.Header.Get("X-User-Id")
			if uid == "g1" {
				http.Error(w, "no such report endpoint on global", 404)
				return
			}
			cnCalls.Add(1)
			w.Write([]byte(`{"code":0,"msg":"OK"}`))
		default:
			http.Error(w, "not found", 404)
		}
	}))
	defer srv.Close()

	p := pool.New("")
	p.Add(&auth.Auth{UID: "g1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999,
		Domain: "www.workbuddy.ai"})
	p.Add(&auth.Auth{UID: "cn1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999})
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL, GlobalEnabled: true}
	s := New(Config{Pool: p, Upstream: up, ActivityReportCount: 1})

	s.RunActivityNow() // 不应 panic，g1 的 report 失败只记 WARN

	if n := cnCalls.Load(); n != 1 {
		t.Errorf("CN account report calls=%d want 1（global 失败不影响 CN）", n)
	}
}

// TestRunKeepaliveStillRefreshesGlobal keepalive 不拦 global：token refresh 端点
// 对 global 存在，刷新调用照发。
func TestRunKeepaliveStillRefreshesGlobal(t *testing.T) {
	f := &fakeUpstream{}
	srv := f.server()
	defer srv.Close()

	p := pool.New("")
	a := &auth.Auth{UID: "g1", AccessToken: "old", RefreshToken: "rt", ExpiresAt: 1,
		Domain: "www.workbuddy.ai"}
	p.Add(a)

	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	s := New(Config{Pool: p, Upstream: up})
	s.RunKeepaliveNow()
	if f.refreshCalls.Load() != 1 {
		t.Errorf("global keepalive refresh calls=%d want 1（keepalive 不拦 global）", f.refreshCalls.Load())
	}
	if a.AccessToken != "new" {
		t.Errorf("global token 未刷新: %s", a.AccessToken)
	}
}
