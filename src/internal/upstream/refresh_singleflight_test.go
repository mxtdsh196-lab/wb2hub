// refresh_singleflight_test.go 锁住「同账号 refresh 单飞」（2.97）。
//
// ── 为什么这是保号手段而不是性能优化 ──────────────────────────
//
// 上游对 refreshToken 有**反重放**：同一条 RT 被消费后再用一次，会撞
// `12153: refresh token is invalid`，并且**把整条 RT 链作废** —— 账号从此恒 401，
// 只能人工重新登录。
//
// 我们有三个并发入口会刷新同一账号：
//
//	① handler 主循环（每个对话请求前 NeedsRefresh）
//	② scheduler keepalive（定时 + 面板手动，全量刷新）
//	③ scheduler checkin（签到前预刷新）
//
// 加上 MaxRotate 默认 6，多个并发对话请求会同时发现同一账号临近过期，一起发
// refresh。第一个消费掉 RT 拿到新的，其余拿着**已消费的旧 RT** 再打 → 反重放
// → 整条链作废。这正是「账号本来好好的，某天突然一用就冷却，重登才好」的真因。
//
// 下面两个用例分别锁：
//   - 同账号 8 个并发调用 → 上游只被打 1 次，且并发峰值 == 1；
//   - 不同账号之间必须能并行（不能被同一把锁串行化，否则 keepalive 慢成串行）。
package upstream

import (
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"workbuddy2api/internal/auth"
)

// roundTripFunc 把函数适配成 http.RoundTripper。
// （jsonResp 已存在于 client_test.go，签名一致，这里不重复定义。）
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newRefreshTestClient(fn roundTripFunc) *Client {
	return &Client{
		HTTP:          &http.Client{Transport: fn},
		ChatBaseCN:    "https://fake.example",
		BillingBaseCN: "https://fake.example",
	}
}

// TestRefreshTokenSingleFlightPerAccount 同账号并发 refresh 只打一次上游。
//
// 反向注入可验：去掉 RefreshToken 里的 refreshInFlight 查找/占位逻辑后，
// 本用例的 hits 会变成 callers（8），maxInFlight 也会 >1 —— 精确变红。
func TestRefreshTokenSingleFlightPerAccount(t *testing.T) {
	var hits, inFlight, maxInFlight int32

	c := newRefreshTestClient(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&hits, 1)
		n := atomic.AddInt32(&inFlight, 1)
		for {
			old := atomic.LoadInt32(&maxInFlight)
			if n <= old || atomic.CompareAndSwapInt32(&maxInFlight, old, n) {
				break
			}
		}
		// 拉长窗口：没有单飞时这 8 个调用必然真的并发。
		time.Sleep(50 * time.Millisecond)
		atomic.AddInt32(&inFlight, -1)
		return jsonResp(200, `{"code":0,"msg":"ok","data":{"accessToken":"at1","refreshToken":"rt1","expiresIn":3600}}`), nil
	})

	a := &auth.Auth{UID: "uid-single", AccessToken: "at0", RefreshToken: "rt0", ExpiresAt: 1}

	const callers = 8
	var wg sync.WaitGroup
	errs := make([]error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = c.RefreshToken(a)
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d: %v", i, err)
		}
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Errorf("上游 refresh 命中 %d 次，want 1（单飞）—— 多次命中会触发 RT 反重放、作废整条链", got)
	}
	if got := atomic.LoadInt32(&maxInFlight); got != 1 {
		t.Errorf("并发峰值 %d，want 1（同账号不得并发 refresh）", got)
	}
	if a.AccessToken != "at1" || a.RefreshToken != "rt1" {
		t.Errorf("token 未更新: at=%q rt=%q", a.AccessToken, a.RefreshToken)
	}
}

// TestRefreshTokenSingleFlightIsPerAccount 单飞按账号隔离：
// 不同 UID 的刷新必须能并行，不能被同一把锁串行化。
//
// 反向注入可验：把 refreshInFlight 的 key 从 uid 改成常量（全局一把），
// 本用例的 maxInFlight 会变成 1、耗时翻倍 —— 精确变红。
func TestRefreshTokenSingleFlightIsPerAccount(t *testing.T) {
	var inFlight, maxInFlight int32

	c := newRefreshTestClient(func(r *http.Request) (*http.Response, error) {
		n := atomic.AddInt32(&inFlight, 1)
		for {
			old := atomic.LoadInt32(&maxInFlight)
			if n <= old || atomic.CompareAndSwapInt32(&maxInFlight, old, n) {
				break
			}
		}
		time.Sleep(60 * time.Millisecond)
		atomic.AddInt32(&inFlight, -1)
		return jsonResp(200, `{"code":0,"msg":"ok","data":{"accessToken":"at1","refreshToken":"rt1","expiresIn":3600}}`), nil
	})

	const accounts = 4
	var wg sync.WaitGroup
	for i := 0; i < accounts; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			a := &auth.Auth{
				UID:          "uid-" + string(rune('a'+i)),
				AccessToken:  "at0",
				RefreshToken: "rt0",
				ExpiresAt:    1,
			}
			if err := c.RefreshToken(a); err != nil {
				t.Errorf("acct %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()

	if got := atomic.LoadInt32(&maxInFlight); got < 2 {
		t.Errorf("不同账号的并发峰值 %d，want >= 2（单飞必须按 UID 分桶，不能全局串行）", got)
	}
}

// TestRefreshTokenSingleFlightPropagatesError 单飞时错误也要原样传播给所有等待者。
//
// 反重放场景下这点很重要：一个调用者拿到 12153，其余等待者必须看到同一个失败，
// 而不是各自再去打一次上游（会二次触发反重放）。
func TestRefreshTokenSingleFlightPropagatesError(t *testing.T) {
	var hits int32
	c := newRefreshTestClient(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&hits, 1)
		time.Sleep(40 * time.Millisecond)
		return jsonResp(401, `{"code":12153,"msg":"12153:refresh token is invalid"}`), nil
	})

	a := &auth.Auth{UID: "uid-err", AccessToken: "at0", RefreshToken: "rt0", ExpiresAt: 1}

	const callers = 5
	var wg sync.WaitGroup
	errs := make([]error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = c.RefreshToken(a)
		}(i)
	}
	wg.Wait()

	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Errorf("上游命中 %d 次，want 1（失败也必须单飞，否则二次触发反重放）", got)
	}
	for i, err := range errs {
		if err == nil {
			t.Fatalf("caller %d 期望失败，实际 nil", i)
		}
	}
}
