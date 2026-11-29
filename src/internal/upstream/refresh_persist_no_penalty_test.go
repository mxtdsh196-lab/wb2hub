// refresh_persist_no_penalty_test.go 锚定「本地落盘失败不能罚账号」（3.01）。
//
// ── 这是一个我自己在 3.00 引入的风险 ────────────────────────
//
// 3.00 把落盘收进 upstream.RefreshToken 内部，失败时返回一个**普通 error**：
//
//	fmt.Errorf("refresh ok but persist failed (...): %w", err)
//
// 它既不是 *upstream.Error，也没有 Kind。而 handler 主循环的判定是：
//
//	var ue *upstream.Error
//	if errors.As(err, &ue) && ue.Kind == upstream.ErrSessionDead {
//	    Pool.NoteSessionDead(uid)
//	} else {
//	    Pool.NoteError(uid)      // ← 落盘失败会掉进这里
//	}
//
// Pool.NoteError = 喂熔断计数。连续 3 次 → 熔断 30 分钟，且 retryCount 指数放大
// 到封顶 6 小时，**BreakerUntil/RetryCount 还会持久化**（重启不忘）。
//
// 也就是说：一次磁盘写不进去（磁盘满、文件被占用、临时 I/O 抖动），
// 会被当成"上游账号故障"，把**完全健康的账号**熔断掉，而且越熔越久、重启也不恢复。
//
// 这是典型的「本地故障被记到账号头上」——与 11133、DNS 残留旧网关是同一个病
// （见项目里那两次事故），只是这次是我自己新开的。
//
// 正确语义：落盘失败是**本地问题**，账号的上游凭证其实已经刷新成功、仍然可用。
// 应当：本次请求继续用内存里的新 token（可成功），但不能因此给账号记失败。
//
// 修法：给这类错误一个可识别的 Kind（ErrLocalFault），handler 侧对它零动作。
package upstream

import (
	"errors"
	"net/http"
	"path/filepath"
	"testing"

	"workbuddy2api/internal/auth"
)

// TestRefreshPersistErrorIsLocalFault 落盘失败的错误必须能与其他失败区分开。
//
// 判据用 errors.As 拿 Kind —— 与 handler 主循环同一套机制，所以这条测试
// 直接对应生产里的分发逻辑，不是"测我自己的实现细节"。
func TestRefreshPersistErrorIsLocalFault(t *testing.T) {
	c := newRefreshTestClient(func(r *http.Request) (*http.Response, error) {
		return jsonResp(200, `{"code":0,"msg":"ok","data":{"accessToken":"at-new","refreshToken":"rt-new","expiresIn":3600}}`), nil
	})

	a := writeAuthFile(t, "localfault1", "at-old", "rt-old")
	// 父目录不存在 → WriteFile 必失败
	a.FilePath = filepath.Join(t.TempDir(), "no-such-dir", "auth.json")

	err := c.RefreshToken(a)
	if err == nil {
		t.Fatalf("落盘失败必须返回 error")
	}

	var ue *Error
	if !errors.As(err, &ue) {
		t.Fatalf("落盘失败应返回 *upstream.Error（带 Kind），实际是 %T: %v ——\n"+
			"否则 handler 的 `errors.As(err,&ue) && ue.Kind==...` 判不出类型，"+
			"会走 else 分支喂 NoteError，把磁盘问题记成账号故障、进而熔断健康账号。",
			err, err)
	}
	if ue.Kind != ErrLocalFault {
		t.Fatalf("落盘失败的 Kind = %s, want %s ——\n"+
			"必须是「本地故障」语义，handler 才能对它零动作；"+
			"归到任何账号类 Kind 都会让健康账号被罚。",
			ue.Kind.String(), ErrLocalFault.String())
	}
	// 内存里的新 token 必须保留：它本次真的可用。
	if a.AccessToken != "at-new" || a.RefreshToken != "rt-new" {
		t.Errorf("落盘失败不应撤销内存中的新 token: at=%q rt=%q", a.AccessToken, a.RefreshToken)
	}
}

// TestRefreshUpstreamErrorKeepsItsKind 上游真错（12153）仍必须是 ErrSessionDead，
// 不能被新加的 ErrLocalFault 吞掉。
//
// 反向注入可验：把落盘失败的包装改成"无条件 ErrLocalFault"（连上游错误也包），
// 本用例变红 —— 那会导致死号不再被判死、永远留在池里撞。
func TestRefreshUpstreamErrorKeepsItsKind(t *testing.T) {
	c := newRefreshTestClient(func(r *http.Request) (*http.Response, error) {
		return jsonResp(401, `{"code":12153,"msg":"12153:refresh token is invalid"}`), nil
	})

	a := writeAuthFile(t, "upstreamerr1", "at-old", "rt-old")

	err := c.RefreshToken(a)
	if err == nil {
		t.Fatalf("12153 必须返回 error")
	}
	var ue *Error
	if !errors.As(err, &ue) {
		t.Fatalf("应为 *upstream.Error，实际 %T", err)
	}
	if ue.Kind != ErrSessionDead {
		t.Fatalf("上游 12153 的 Kind = %s, want session_dead ——\n"+
			"绝不能因为新增本地故障分类而改变上游错误的语义，否则死号不会被判死。",
			ue.Kind.String())
	}
}

// TestRefreshSuccessStillNil 成功路径必须返回 nil（落盘成功时）。
func TestRefreshSuccessStillNil(t *testing.T) {
	c := newRefreshTestClient(func(r *http.Request) (*http.Response, error) {
		return jsonResp(200, `{"code":0,"msg":"ok","data":{"accessToken":"at-new","refreshToken":"rt-new","expiresIn":3600}}`), nil
	})
	a := writeAuthFile(t, "ok1", "at-old", "rt-old")
	if err := c.RefreshToken(a); err != nil {
		t.Fatalf("落盘成功时不该报错: %v", err)
	}
	_ = auth.Auth{}
}