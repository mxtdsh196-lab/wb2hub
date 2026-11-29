package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"workbuddy2api/internal/pool"
	"workbuddy2api/internal/upstream"
)

// trialStub 记录 /billing/ide/trial 的调用次数，并按 script 返回响应。
//
// ⚠️ 必须加锁：handler 由 httptest.NewServer 提供服务，每个请求跑在独立 goroutine；
// 而本测试的意图正是「换候选路径重试」会**并发**打到该端点。此前 hits++ 与 status/body
// 读取全部无同步，多个并发请求下构成真实数据竞争（go test -race 可复现）。
type trialStub struct {
	mu     sync.Mutex
	hits   int
	body   string
	status int
}

func (s *trialStub) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.hits++
		status, body := s.status, s.body
		s.mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
		}
		w.Write([]byte(body))
	})
}

// hitCount 返回当前命中次数（供断言，同样持锁读）。
func (s *trialStub) hitCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits
}

// newTrialHealHandler 构造带 trial 假上游的 handler（billing 通道走 httptest）。
//
// 为什么这里用 httptest 而非 roundTripFunc 假 Transport：billing 家族有「换候选路径
// 重试」的分支，用真实 server 才能同时验证**请求确实打到了 trial 端点**（stub.hits），
// 而不是被某条兜底路径吞掉。
func newTrialHealHandler(t *testing.T, stub *trialStub) (*Handler, *pool.Pool) {
	t.Helper()
	srv := httptest.NewServer(stub.handler())
	t.Cleanup(srv.Close)

	p := pool.New("")
	c := &upstream.Client{
		HTTP:              srv.Client(),
		BillingBaseCN:     srv.URL,
		BillingBaseGlobal: srv.URL,
		GlobalEnabled:     true,
	}
	h := NewHandler(Config{
		Pool:         p,
		Upstream:     c,
		APIKey:       "test-key",
		AdminEnabled: true,
		Version:      "2.12.0",
		Started:      time.Now(),
		Listen:       "127.0.0.1:7863",
		SoftCooldown: 30 * time.Second,
	})
	return h, p
}

// TestTrialHealOnceClaimsAndClearsCooldown 成功补领 = 判罚成因解除 → 立刻清冷却。
//
// 锚定的是「自愈要有用」的最低标准：只弹日志不清冷却的话，用户即使补领成功也要等满
// 一个冷却周期才能用上这个号，体感上等于没自愈（而他已经重装/重登过一轮了）。
func TestTrialHealOnceClaimsAndClearsCooldown(t *testing.T) {
	stub := &trialStub{body: `{"code":0,"msg":"ok","data":{"granted":500}}`}
	h, p := newTrialHealHandler(t, stub)
	p.Add(testAuth("g1", "global"))
	p.Cooldown("g1", pool.CoolSoft, 5*time.Minute, "account fault (14017)")

	outcome, detail := h.healTrialOnce("g1", "14017")
	if outcome != trialHealClaimed {
		t.Fatalf("outcome=%s detail=%q want claimed", outcome, detail)
	}
	if got := stub.hitCount(); got != 1 {
		t.Errorf("stub.hits=%d want 1（自愈必须真去打 /billing/ide/trial）", got)
	}
	st, _ := p.Status("g1")
	if st.Cooling {
		t.Errorf("补领成功后仍在冷却：until=%v reason=%q", st.Until, st.Reason)
	}
}

// TestTrialHealAlreadyKeepsCooldown 幂等「已领过」说明 14017 **另有成因** → 保持冷却。
//
// 反面锚点：自愈没解决成因就撤销判罚，会让网关在同一个坏号上反复重试、每次都撞
// 14017，把一个「账号资格问题」放大成「网关看起来在抽风」。
func TestTrialHealAlreadyKeepsCooldown(t *testing.T) {
	stub := &trialStub{body: `{"code":14051,"msg":"already claimed"}`}
	h, p := newTrialHealHandler(t, stub)
	p.Add(testAuth("g1", "global"))
	p.Cooldown("g1", pool.CoolSoft, 5*time.Minute, "account fault (14017)")

	outcome, _ := h.healTrialOnce("g1", "14017")
	if outcome != trialHealAlready {
		t.Fatalf("outcome=%s want already（14051 = 已领过，幂等成功）", outcome)
	}
	st, _ := p.Status("g1")
	if !st.Cooling {
		t.Error("早已领取并不等于修好了：冷却必须保留，否则会在坏号上反复重试")
	}
}

// TestTrialHealRejectsNonGlobal CN 账号不得触碰 trial 端点（CN 无此注册表）。
func TestTrialHealRejectsNonGlobal(t *testing.T) {
	stub := &trialStub{body: `{"code":0,"msg":"ok"}`}
	h, p := newTrialHealHandler(t, stub)
	p.Add(testAuth("c1", "cn"))

	outcome, detail := h.healTrialOnce("c1", "14017")
	if outcome != trialHealNotApplicable {
		t.Fatalf("outcome=%s detail=%q want not_applicable", outcome, detail)
	}
	if got := stub.hitCount(); got != 0 {
		t.Errorf("stub.hits=%d want 0（CN 号不该打 global 注册接口）", got)
	}
}

// TestTrialHealThrottle 同一账号节流：连续触发只发一次，重置后可再发。
func TestTrialHealThrottle(t *testing.T) {
	stub := &trialStub{body: `{"code":0,"msg":"ok"}`}
	h, p := newTrialHealHandler(t, stub)
	trialHealReset()
	t.Cleanup(trialHealReset)
	p.Add(testAuth("g1", "global"))

	if !h.tryHealTrialAccount("g1", "14017") {
		t.Fatal("首次自愈应被派发")
	}
	if h.tryHealTrialAccount("g1", "14017") {
		t.Error("节流期内第二次触发不应再打上游（否则每个失败请求都会放大一次注册调用）")
	}
	trialHealReset()
	if !h.tryHealTrialAccount("g1", "14017") {
		t.Error("重置节流后应允许再次尝试")
	}
}

// TestTrialHealEndpoint 面板手工入口：成功回显 result=claimed，且**不受节流限制**。
//
// 运维点了按钮就是要看当次结果 —— 若被自动自愈的节流挡掉，排障时会出现「点了没反应，
// 但日志里也没有请求」这种最难查的现象。
// waitStubHits 轮询等待 stub 命中数达到 want（上限 ~2s），返回实际值。
//
// ★ 为什么必须有它（2.24 修复一个**预先存在**的 flaky）：
// `tryHealTrialAccount` 内部是 `go h.healTrialOnce(...)` —— **异步派发、立即返回**。
// 原测试在调用后**直接断言** `stub.hitCount() == 2`（"自动 1 次 + 手工 1 次"），
// 于是"自动"那次是否已被计入完全取决于 goroutine 调度：实测在整包并发跑时
// 约 40% 概率红（`stub.hits=1 want 2`），单跑该用例则几乎恒绿。
//
// 关键证据：**在未做任何 2.24 改动的 2.23 原状代码上，它同样会红** ——
// 所以这不是"新改动引入的回归"，而是测试自身的同步缺陷（典型 flaky）。
// 修法是把断言改成**等待**而非"假定已发生"，不去动生产代码的异步语义
// （异步本身是有意设计：自愈不该让失败请求多等一个 RTT，见 trial_heal.go 头注）。
func waitStubHits(stub *trialStub, want int) int {
	deadline := time.Now().Add(2 * time.Second)
	for {
		got := stub.hitCount()
		if got >= want || time.Now().After(deadline) {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestTrialHealEndpoint(t *testing.T) {
	stub := &trialStub{body: `{"code":0,"msg":"ok","data":{"granted":500}}`}
	h, p := newTrialHealHandler(t, stub)
	trialHealReset()
	t.Cleanup(trialHealReset)
	p.Add(testAuth("g1", "global"))
	p.Add(testAuth("c1", "cn"))

	// 先让自动自愈占掉节流位，再点按钮：手工入口必须照样发出请求。
	// 自动那次是异步 goroutine，等它落地再继续（见 waitStubHits 注释）。
	h.tryHealTrialAccount("g1", "14017")

	w := doPanel(h, "POST", "/admin/accounts/g1/trial", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s want 200", w.Code, w.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["result"] != string(trialHealClaimed) {
		t.Errorf("result=%v want claimed", got["result"])
	}
	if msg, _ := got["message"].(string); !strings.Contains(msg, "可用") {
		t.Errorf("message=%q 应给出人话结论", msg)
	}
	if got := waitStubHits(stub, 2); got != 2 {
		t.Errorf("stub.hits=%d want 2（自动 1 次 + 手工 1 次，手工不受节流限制）", got)
	}

	// CN 号点了应当 400 且不打上游（而不是 404 路径缺失）。
	w = doPanel(h, "POST", "/admin/accounts/c1/trial", "")
	if w.Code != http.StatusBadRequest {
		t.Errorf("CN 账号 status=%d want 400; body=%s", w.Code, w.Body.String())
	}
	if got := stub.hitCount(); got != 2 {
		t.Errorf("stub.hits=%d want 2（CN 请求不得打上游）", got)
	}
}
