// realm_routing_test.go 单账号运维端点的 **realm 分流** 回归（2.31）。
//
// ★ 背景（真机缺陷）：面板账号卡片上的「签到 / 余额 / 保活」三个按钮打的是
// /admin/accounts/{uid}/{checkin,balance,keepalive}，其默认实现走 **WorkBuddy 上游**
// （DailyCheckin / UserResource / RefreshToken）。对 trae / codearts 账号它必然 401，
// 截图实测返回整页 `<h1>401 Authorization Required</h1>` 的 HTML（openresty），
// 且把好好的账号喂进连败/sessionDead 计数 → 误禁用。
//
// 修法：三个端点按 realm 分流（trae 走 trae 上游；其余非 WorkBuddy 域明确拒绝）。
// 本文件用"必须零上游调用"来锁死：非 WorkBuddy 账号触发时，若代码回退成
// 无脑调 WorkBuddy 上游，假上游计数会 >0，测试立刻变红。
package server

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

// traeTestAuth 造一个 trae 账号（trae 段非空 → realmLocked 判 trae）。
func traeTestAuth(uid string) *auth.Auth {
	a := &auth.Auth{UID: uid, AccessToken: "jwt", RefreshToken: "rt", ExpiresAt: 9999999999}
	a.SetTraeRaw([]byte(`{"jwt":"jwt","uid":"` + uid + `","machine_id":"m","device_id":"d"}`))
	return a
}

// noUpstreamHandler 造一个 handler：其 upstream 指向一个"任何请求都算违规"的假上游。
//
// 用于验证"非 WorkBuddy 账号不该打到 WorkBuddy 上游"。calls 非零即失败。
func noUpstreamHandler(t *testing.T, acct *auth.Auth) (*Handler, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "non-workbuddy account must not reach WorkBuddy upstream", 401)
	}))
	t.Cleanup(srv.Close)

	p := pool.New("")
	p.Add(acct)
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	h := NewHandler(Config{
		Pool:         p,
		Upstream:     up,
		APIKey:       "test-key",
		AdminEnabled: true,
	})
	return h, &calls
}

// TestCheckinTraeDoesNotHitWorkBuddy 单号签到对 trae 账号不得打 WorkBuddy 上游。
//
// trae 凭据段有效（ParseCred 能解析），但 trae.Checkin 会去 api.trae.cn（真上游，
// 本测试环境不可达）；关键断言是 **calls == 0** —— 即没有误打 WorkBuddy。
// （trae 那侧会失败，但那不影响本断言，且不污染 WorkBuddy 账号的计数。）
func TestCheckinTraeDoesNotHitWorkBuddy(t *testing.T) {
	h, calls := noUpstreamHandler(t, traeTestAuth("tr1"))
	w := doPanel(h, "POST", "/admin/accounts/tr1/checkin", "")
	if calls.Load() != 0 {
		t.Fatalf("trae 单号签到打到了 WorkBuddy 上游（calls=%d）—— 会 401 并误罚号", calls.Load())
	}
	// 响应仍是 200（签到错误不阻断，凭证解析成功）。
	if w.Code != http.StatusOK {
		t.Errorf("status=%d want 200（trae 签到结果应在 body 里，不是 HTTP 错误）", w.Code)
	}
}

// TestBalanceTraeDoesNotHitWorkBuddy 单号余额对 trae 不得打 WorkBuddy 上游。
func TestBalanceTraeDoesNotHitWorkBuddy(t *testing.T) {
	h, calls := noUpstreamHandler(t, traeTestAuth("tr2"))
	doPanel(h, "POST", "/admin/accounts/tr2/balance", "")
	if calls.Load() != 0 {
		t.Fatalf("trae 单号余额打到了 WorkBuddy 上游（calls=%d）", calls.Load())
	}
}

// TestKeepaliveTraeRejectedWithoutUpstream 单号保活对 trae 明确拒绝，零上游调用。
//
// trae 没有 refresh 端点：打 WorkBuddy /token/refresh 必然 401 且误喂 sessionDead 计数。
func TestKeepaliveTraeRejectedWithoutUpstream(t *testing.T) {
	h, calls := noUpstreamHandler(t, traeTestAuth("tr3"))
	w := doPanel(h, "POST", "/admin/accounts/tr3/keepalive", "")
	if calls.Load() != 0 {
		t.Fatalf("trae 单号保活打到了 WorkBuddy 上游（calls=%d）", calls.Load())
	}
	if w.Code != http.StatusBadRequest {
		t.Errorf("status=%d want 400（非 WorkBuddy 域应明确拒绝，而非误打上游）", w.Code)
	}
}

// TestKeepaliveCodeartsRejectedWithoutUpstream codearts 单号保活同样拒绝。
//
// ★ 断言用状态码而非仅 calls==0：codearts 账号没有 refreshToken，即使误入
// WorkBuddy 刷新链也会在**本地短路**（不打上游），故 calls==0 抓不住回归。
// 而"明确拒绝（400）"是分流的直接产物 —— 去掉分流后它会变成 200/502，必红。
func TestKeepaliveCodeartsRejectedWithoutUpstream(t *testing.T) {
	h, calls := noUpstreamHandler(t, testAuth("ca1", "codearts"))
	w := doPanel(h, "POST", "/admin/accounts/ca1/keepalive", "")
	if calls.Load() != 0 {
		t.Fatalf("codearts 单号保活打到了 WorkBuddy 上游（calls=%d）", calls.Load())
	}
	if w.Code != http.StatusBadRequest {
		t.Errorf("status=%d want 400（非 WorkBuddy 域应明确拒绝）", w.Code)
	}
}

// TestCheckinCodeartsRejectedWithoutUpstream codearts 单号签到走独立入口，本端点拒绝。
func TestCheckinCodeartsRejectedWithoutUpstream(t *testing.T) {
	h, calls := noUpstreamHandler(t, testAuth("ca2", "codearts"))
	w := doPanel(h, "POST", "/admin/accounts/ca2/checkin", "")
	if calls.Load() != 0 {
		t.Fatalf("codearts 单号签到打到了 WorkBuddy 上游（calls=%d）", calls.Load())
	}
	if w.Code != http.StatusBadRequest {
		t.Errorf("status=%d want 400", w.Code)
	}
}

// TestBalanceCodeartsRejectedWithoutUpstream codearts 单号余额拒绝。
func TestBalanceCodeartsRejectedWithoutUpstream(t *testing.T) {
	h, calls := noUpstreamHandler(t, testAuth("ca3", "codearts"))
	doPanel(h, "POST", "/admin/accounts/ca3/balance", "")
	if calls.Load() != 0 {
		t.Fatalf("codearts 单号余额打到了 WorkBuddy 上游（calls=%d）", calls.Load())
	}
}

// TestCheckinCNStillHitsWorkBuddy 零回归锚：cn 账号签到**仍**打 WorkBuddy 上游。
//
// 分流改动最怕"顺手把 cn 也拦了"。本测试锁死 cn 正常路径不变。
func TestCheckinCNStillHitsWorkBuddy(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		// daily-checkin 与 get-user-resource 都回一个能解析的最小体。
		w.Write([]byte(`{"code":0,"msg":"ok","data":{}}`))
	}))
	defer srv.Close()

	p := pool.New("")
	p.Add(testAuth("cn1", "cn"))
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	h := NewHandler(Config{Pool: p, Upstream: up, APIKey: "test-key", AdminEnabled: true})

	doPanel(h, "POST", "/admin/accounts/cn1/checkin", "")
	if calls.Load() == 0 {
		t.Fatal("cn 账号签到应打 WorkBuddy 上游（零回归锚被破坏）")
	}
}

// qoderTestAuth 造一个 qoder 账号（qoder 段非空 → realmLocked 判 qoder）。
func qoderTestAuth(uid string) *auth.Auth {
	a := &auth.Auth{UID: uid}
	a.SetQoderRaw([]byte(`{"access_token":"at-` + uid + `","refresh_token":"rt","uid":"` + uid + `","realm":"cn"}`))
	return a
}

// TestCheckinQoderDoesNotHitWorkBuddy 单号签到对 qoder 账号不得打 WorkBuddy 上游。
//
// ★ 与 trae 同类回归锚（2.31）：qoder 账号带 refreshToken，会通过 CheckinAll 的
// "token 非空"判据；若不按 realm 分流，就会拿 Qoder 凭据去打 WorkBuddy
// /daily-checkin，必然 401 并误罚号。这里锁死 calls==0。
func TestCheckinQoderDoesNotHitWorkBuddy(t *testing.T) {
	h, calls := noUpstreamHandler(t, qoderTestAuth("qd1"))
	w := doPanel(h, "POST", "/admin/accounts/qd1/checkin", "")
	if calls.Load() != 0 {
		t.Fatalf("qoder 单号签到打到了 WorkBuddy 上游（calls=%d）—— 会 401 并误罚号", calls.Load())
	}
	if w.Code != http.StatusOK {
		t.Errorf("status=%d want 200（qoder 签到结果应在 body 里，不是 HTTP 错误）", w.Code)
	}
}

// TestBalanceQoderDoesNotHitWorkBuddy 单号余额对 qoder 不得打 WorkBuddy 上游。
//
// 断言 body 里 realm=qoder：这锁死"走了 qoder 专用分支"（qoderAccountBalance 会把
// realm 写进响应）。仅断言 calls==0 抓不住回归 —— qoder 账号无 WorkBuddy token 时，
// 即使误入 WorkBuddy 余额链也会在本地短路（不打上游）。
func TestBalanceQoderDoesNotHitWorkBuddy(t *testing.T) {
	h, calls := noUpstreamHandler(t, qoderTestAuth("qd2"))
	w := doPanel(h, "POST", "/admin/accounts/qd2/balance", "")
	if calls.Load() != 0 {
		t.Fatalf("qoder 单号余额打到了 WorkBuddy 上游（calls=%d）", calls.Load())
	}
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d want 200", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"realm":"qoder"`) {
		t.Errorf("余额响应未走 qoder 专用分支（缺 realm=qoder）：%s", w.Body.String())
	}
}

// TestKeepaliveQoderRejectedWithoutUpstream 单号保活对 qoder 明确拒绝，零上游调用。
func TestKeepaliveQoderRejectedWithoutUpstream(t *testing.T) {
	h, calls := noUpstreamHandler(t, qoderTestAuth("qd3"))
	w := doPanel(h, "POST", "/admin/accounts/qd3/keepalive", "")
	if calls.Load() != 0 {
		t.Fatalf("qoder 单号保活打到了 WorkBuddy 上游（calls=%d）", calls.Load())
	}
	if w.Code != http.StatusBadRequest {
		t.Errorf("status=%d want 400（非 WorkBuddy 域应明确拒绝）", w.Code)
	}
}
