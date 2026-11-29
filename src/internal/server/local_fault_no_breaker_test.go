// local_fault_no_breaker_test.go 端到端锚定「本地故障不熔断账号」（3.01）。
//
// ── 为什么不能只在 upstream 包里测 ──────────────────────────
//
// upstream 包的测试只能证明"错误带了 ErrLocalFault 这个 Kind"。
// 真正会伤号的是**调用方怎么处理它**：handler 主循环若仍走
// `else → Pool.NoteError`，健康账号照样被熔断。
//
// 所以这里直接打 /v1/chat/completions，让整条链跑起来。
// 断言锚在**账号的熔断状态**上，不是"日志里有没有某句话"——
// 前者是目标效果，后者只是我自己的产物。
//
// ── 一个必须记住的踩坑（第一版这个用例是假绿）─────────────────
//
// 我第一版只循环打 5 次请求，没有重置 ExpiresAt。结果：
//   · 第 1 次：NeedsRefresh 真 → refresh 成功 → 落盘失败 → local_fault（1 次）
//   · 第 2~5 次：ExpiresAt 已被刷成 60 天后 → NeedsRefresh **假** → 根本不再 refresh
//
// 也就是说整条用例只产生了 **1 次** local_fault，远达不到 breakerThreshold(3)，
// 熔断断言永远不会触发 —— 无论代码对错都是绿的。
// 反向注入（删掉 ErrLocalFault 分支）时它依然 PASS，这才暴露出来。
//
// 教训：验证「某条错误路径不会被累积惩罚」时，必须确保**那条路径真的被反复命中**，
// 否则测的是"没发生"而不是"发生了但不罚"。
package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/upstream"
)

// localFaultUpstream 构造假上游：refresh 返回新 token（刷新"成功"），其他路径回最小 SSE。
func localFaultUpstream(refreshCalls *int32) *upstream.Client {
	return &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "/token/refresh") {
				atomic.AddInt32(refreshCalls, 1)
				return &http.Response{
					StatusCode: 200,
					Header:     make(http.Header),
					Body: io.NopCloser(strings.NewReader(
						`{"code":0,"msg":"ok","data":{"accessToken":"at2","refreshToken":"rt2","expiresIn":5184000}}`)),
				}, nil
			}
			return &http.Response{
				StatusCode: 200,
				Header:     make(http.Header),
				Body: io.NopCloser(strings.NewReader(
					"data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")),
			}, nil
		})},
		ChatBaseCN:    "https://fake.example",
		BillingBaseCN: "https://fake.example",
	}
}

// TestChatLocalFaultDoesNotBreaker 落盘失败（local_fault）反复发生时不得熔断账号。
//
// 关键构造点：**每轮重置 ExpiresAt=1**，强制每次都走 refresh 分支。
// 否则第一次刷新成功会把 ExpiresAt 推到 60 天后，后续不再 refresh，
// 本用例就退化成"只测 1 次"——达不到 breakerThreshold，永远不会变红。
//
// 反向注入可验：删掉 handler 里 ErrLocalFault 的 case（回 default → NoteError），
// 第 3 轮起 breaker_fails 累加到 3 → 熔断 → 断言精确变红。
func TestChatLocalFaultDoesNotBreaker(t *testing.T) {
	var refreshCalls int32
	up := localFaultUpstream(&refreshCalls)

	a := &auth.Auth{
		UID: "u-localfault", AccessToken: "at1", RefreshToken: "rt1", ExpiresAt: 1,
		// 父目录不存在 → SaveAtomic 写不进去 → 必然 local_fault
		FilePath: filepath.Join(t.TempDir(), "no-such-dir", "auth.json"),
	}
	p := testPoolWith(a)
	h := NewHandler(Config{Pool: p, Upstream: up})

	const rounds = 5 // > breakerThreshold(3)
	for i := 0; i < rounds; i++ {
		// 强制本轮走 refresh（见注释：不重置就只测到第一次）
		a.Lock()
		a.ExpiresAt = 1
		a.Unlock()

		body := `{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}]}`
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
	}

	// 前置校验：必须真的反复命中 refresh，否则本用例什么也没证明。
	if got := atomic.LoadInt32(&refreshCalls); got < rounds {
		t.Fatalf("refresh 只发生了 %d 次（期望 >= %d）—— 测试构造无效，"+
			"local_fault 没有被反复命中，熔断断言无从成立", got, rounds)
	}

	st, ok := p.Status("u-localfault")
	if !ok {
		t.Fatalf("账号不在池里")
	}
	if st.BreakerFails != 0 {
		t.Errorf("breaker_fails = %d, want 0 —— 本地落盘失败被当成账号故障喂了熔断计数。\n"+
			"连续 3 次就熔断 30 分钟，retryCount 还会指数放大到封顶 6 小时并持久化，"+
			"一次磁盘写失败就能熔掉健康账号、且越熔越久、重启不忘。", st.BreakerFails)
	}
	if st.BreakerUntil != nil {
		t.Errorf("breaker_until = %v, want nil —— 本地故障不该触发熔断", *st.BreakerUntil)
	}
	if st.Disabled {
		t.Errorf("本地故障不该禁用账号")
	}
}