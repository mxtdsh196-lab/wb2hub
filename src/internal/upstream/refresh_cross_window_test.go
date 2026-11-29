// refresh_cross_window_test.go 验证「单飞之后再来的刷新会不会重复打上游」（3.02 审查）
//
// ── 为什么专门测这个 ──────────────────────────────────────
//
// 2.98 的单飞只保证「**同时**在途的刷新合并成一次」。但如果一个调用方在
// 别人刷新**完成之后**才进来，而且它手上的判定依据还是旧的，就会再刷一次。
// 上游对 refreshToken 反重放：同一条 RT 被消费两次 → 整条链作废 → 只能人工重登。
//
// 所以真正该问的不是「并发是否被合并」，而是：
//
//	RefreshToken 的单飞入口是否会在**进入时重新判断「其实已经不需要刷了」**？
//
// 看代码：RefreshToken 只查 refreshInFlight 有没有同 uid 的在途项；
// 没有就直接 refreshTokenOnce。**它不检查 a.ExpiresAt 是否已经被别人更新过。**
//
// 这意味着：是否重复刷新，完全依赖**调用方先调 NeedsRefresh**。
// 四个调用点里，handler/scheduler 都在调之前判了 NeedsRefresh，
// 所以现实链路是安全的 —— 但这是"约定"，不是"保证"。
//
// 本测试把这条约定钉成断言：只要调用方按规范先判 NeedsRefresh，
// 就不会出现第二次上游命中。
package upstream

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"workbuddy2api/internal/auth"
)

// TestRefreshSerialAfterSuccessDoesNotHitUpstream 串行场景：
// 第一次刷新成功后，NeedsRefresh 必须变假，因此第二次调用不该发生。
//
// 这条锚在**目标行为**（上游命中次数 == 1），不是锚在我的实现上。
func TestRefreshSerialAfterSuccessDoesNotHitUpstream(t *testing.T) {
	var hits int32
	c := newRefreshTestClient(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&hits, 1)
		return jsonResp(200, `{"code":0,"msg":"ok","data":{"accessToken":"at2","refreshToken":"rt2","expiresIn":5184000}}`), nil
	})

	a := &auth.Auth{UID: "uid-serial", AccessToken: "at1", RefreshToken: "rt1", ExpiresAt: 1}

	// 第一次：ExpiresAt=1 → 需要刷新
	if !a.NeedsRefresh(10 * time.Minute) {
		t.Fatalf("前置条件错：初始状态应需要刷新")
	}
	if err := c.RefreshToken(a); err != nil {
		t.Fatalf("第一次刷新失败: %v", err)
	}

	// 刷新后 ExpiresAt 应被推到 60 天后 → NeedsRefresh 必须变假
	if a.NeedsRefresh(10 * time.Minute) {
		t.Fatalf("刷新成功后 NeedsRefresh 仍为真（ExpiresAt=%d）——\n"+
			"这会让每个请求都去刷一次，而上游对 RT 反重放：\n"+
			"同一条 RT 被消费两次会把整条链作废、账号只能人工重登。", a.ExpiresAt)
	}

	// 模拟第二个调用方：它按规范先判 NeedsRefresh，判假就不调
	if a.NeedsRefresh(10 * time.Minute) {
		_ = c.RefreshToken(a)
	}

	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("上游 refresh 命中 %d 次，want 1 —— 串行场景下不该重复刷新", got)
	}
}

// TestCallerMustGateOnNeedsRefresh 固定一个**事实**：RefreshToken 不做"已刷过就不刷"的去重。
//
// ★ 这里记录一次失败的尝试（3.02），比成功更有参考价值：
//
// 我一度想在 RefreshToken 入口加去重，挡掉「别人刚刷完、我又拿旧快照来一次」这条缝隙。
// 试了两个判据，都被既有测试打回：
//
//  1. 「未过期就不刷」 → 打破 TestRefreshTokenExpiresInSanityCap：
//     token 还有效（1 小时后到期）但确实需要刷新时被拦掉，token 没更新。
//     真实语义上更糟："还有效"≠"不用刷"——上游踢会话后往往 access 还没到期，
//     那时必须主动轮换。
//
//  2. 「1 秒内 + access 快照相同就跳过」 → 打破 TestRunKeepaliveSessionDeadResetBySuccess：
//     12153 场景**每轮都必须真去刷**，那是判断"会话是否恢复"的唯一手段；
//     同一轮 keepalive 里连着两次 refresh 是正常且必要的。而 12153 失败后
//     access 本来就不变，所以"快照相同"这条判据把正当重试当成重复挡掉了。
//
// 结论：**在 RefreshToken 里做去重不可行** —— 它拿不到"这次调用是正常续期还是
// 12153 重试"这个语义。所以保护保留在调用方（四个调用点都先判 NeedsRefresh）。
//
// 本测试把这个现状钉住：串行两次 → 确实打两次上游。
// 它提醒的是"去重责任在调用方"，不是"这里有个 bug"。
func TestCallerMustGateOnNeedsRefresh(t *testing.T) {
	var hits int32
	c := newRefreshTestClient(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&hits, 1)
		return jsonResp(200, `{"code":0,"msg":"ok","data":{"accessToken":"at2","refreshToken":"rt2","expiresIn":5184000}}`), nil
	})

	a := &auth.Auth{UID: "uid-ungated", AccessToken: "at1", RefreshToken: "rt1", ExpiresAt: 1}

	// 不做 NeedsRefresh 判定，连调两次（模拟漏判的调用方）
	for i := 0; i < 2; i++ {
		if err := c.RefreshToken(a); err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
	}

	got := atomic.LoadInt32(&hits)
	if got != 2 {
		t.Fatalf("上游命中 %d 次，本例预期 2 ——\n"+
			"RefreshToken 不做去重（它分不清'正常续期'和'12153 重试'，见上方注释）。\n"+
			"若变成 1，说明有人加了去重：请先确认它不会挡掉 12153 重试\n"+
			"（TestRunKeepaliveSessionDeadResetBySuccess 会告诉你），再更新本断言。", got)
	}
}

// TestRefreshStillHitsWhenTrulyExpired 反方向守卫：真的过期时必须去刷。
//
// 防止把上面的短路写成"无条件 return nil"——那会让 token 永远不刷新，
// 到期后所有请求 401，比重复刷更糟。
func TestRefreshStillHitsWhenTrulyExpired(t *testing.T) {
	var hits int32
	c := newRefreshTestClient(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&hits, 1)
		return jsonResp(200, `{"code":0,"msg":"ok","data":{"accessToken":"at2","refreshToken":"rt2","expiresIn":5184000}}`), nil
	})

	// 已过期 60 秒
	a := &auth.Auth{
		UID: "uid-expired", AccessToken: "at1", RefreshToken: "rt1",
		ExpiresAt: time.Now().Unix() - 60,
	}
	if err := c.RefreshToken(a); err != nil {
		t.Fatalf("真过期时刷新失败: %v", err)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("上游命中 %d 次，want 1 —— 真过期必须去刷", got)
	}

	// ExpiresAt=0（被判死/未给）也必须去刷，不能被短路吃掉
	a2 := &auth.Auth{UID: "uid-zero", AccessToken: "at1", RefreshToken: "rt1", ExpiresAt: 0}
	if err := c.RefreshToken(a2); err != nil {
		t.Fatalf("ExpiresAt=0 时刷新失败: %v", err)
	}
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Fatalf("ExpiresAt=0 也必须刷新，命中数 %d，want 2", got)
	}
}