// refresh_persist_test.go 锁住「refresh 成功后立刻落盘」（3.00）。
//
// ── 为什么这条比看起来重要 ──────────────────────────────────
//
// 上游对 refreshToken 反重放（见 refresh_singleflight_test.go）。所以一条
// **已经消费过一次的旧 RT** 在磁盘上多留一刻，就多一次"重启后拿它去换 →
// 12153 → 整条链作废 → 只能人工重登"的机会。
//
// 改之前：落盘由四个调用点各自做，其中三条（chat 主循环 / keepalive / checkin）
// 失败时**只打日志继续跑**。于是存在这个形态：
//
//	内存: RT=R2（新，本次能用）
//	磁盘: RT=R1（已被本次刷新作废）
//	→ 进程被 iAware 杀掉 → 重启读到 R1 → 换 → 反重放 → 账号废
//
// 改之后：落盘收进 RefreshToken 内部，成功即写；写失败**返回 error**，
// 不允许调用方误以为"刷完就存好了"。
//
// 本测试锁两件事：
//  1. refresh 成功后，磁盘上的 auth 文件**已经是新 token**（不等调用方）；
//  2. 落盘失败时返回 error（而不是静默成功）。
package upstream

import (
	"os"
	"path/filepath"
	"net/http"
	"strings"
	"testing"

	"workbuddy2api/internal/auth"
)

// writeAuthFile 在临时目录里造一个真实的 auth 文件并解析成 *auth.Auth。
//
// 真实文件是必须的：本测试要验证的就是"磁盘上有没有被更新"，用纯内存对象
// 根本测不到落盘这一步。
func writeAuthFile(t *testing.T, uid, at, rt string) *auth.Auth {
	t.Helper()
	dir := t.TempDir()
	fp := filepath.Join(dir, "workbuddy-"+uid+".json")
	body := `{"auth":{"accessToken":"` + at + `","refreshToken":"` + rt + `","expiresAt":1,"domain":"www.workbuddy.ai","realm":"global"},` +
		`"account":{"uid":"` + uid + `"}}`
	if err := os.WriteFile(fp, []byte(body), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	a, err := auth.Parse([]byte(body))
	if err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	a.FilePath = fp
	return a
}

// readDiskRT 从磁盘上的 auth 文件读回 refreshToken。
func readDiskRT(t *testing.T, fp string) string {
	t.Helper()
	raw, err := os.ReadFile(fp)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	b, err := auth.Parse(raw)
	if err != nil {
		t.Fatalf("reparse: %v", err)
	}
	return b.RefreshToken
}

// TestRefreshPersistsWithoutCaller 刷新成功后磁盘必须已是新 RT —— 不需要调用方
// 再调 SaveAtomic。
//
// 反向注入可验：把 RefreshToken 末尾的落盘段删掉（回到"等调用方落盘"的旧形态），
// 本用例精确变红（磁盘仍是 rt-old）。
func TestRefreshPersistsWithoutCaller(t *testing.T) {
	c := newRefreshTestClient(func(r *http.Request) (*http.Response, error) {
		return jsonResp(200, `{"code":0,"msg":"ok","data":{"accessToken":"at-new","refreshToken":"rt-new","expiresIn":3600}}`), nil
	})

	a := writeAuthFile(t, "persist1", "at-old", "rt-old")

	// ★ 关键：调完 RefreshToken 之后**不做任何落盘动作**。
	if err := c.RefreshToken(a); err != nil {
		t.Fatalf("RefreshToken: %v", err)
	}

	got := readDiskRT(t, a.FilePath)
	if got != "rt-new" {
		t.Fatalf("磁盘上的 refreshToken = %q, want rt-new ——\n"+
			"刷新成功后必须立刻落盘。留在磁盘上的 %q 已被本次刷新作废，"+
			"进程重启后拿它去换会撞上游反重放（12153），整条 RT 链作废、只能人工重登。",
			got, got)
	}
}

// TestRefreshReturnsErrorWhenPersistFails 落盘失败必须返回 error，不能静默成功。
//
// 构造方式：把 FilePath 指到一个**不可写**的路径（父目录不存在）。
// 这让 SaveAtomic 的 WriteFile 失败，从而走到返回 error 的分支。
//
// 为什么这条重要：旧代码在三条调用点把落盘失败降级成"打条日志继续跑"，
// 于是"刷新成功但没存住"被当成完全成功 —— 正是上面那个致命形态的来源。
func TestRefreshReturnsErrorWhenPersistFails(t *testing.T) {
	c := newRefreshTestClient(func(r *http.Request) (*http.Response, error) {
		return jsonResp(200, `{"code":0,"msg":"ok","data":{"accessToken":"at-new","refreshToken":"rt-new","expiresIn":3600}}`), nil
	})

	a := writeAuthFile(t, "persist2", "at-old", "rt-old")
	// 指向一个必然写不进去的路径（父目录不存在）。
	a.FilePath = filepath.Join(t.TempDir(), "no-such-dir", "auth.json")

	err := c.RefreshToken(a)
	if err == nil {
		t.Fatalf("落盘失败时 RefreshToken 必须返回 error（否则调用方会误以为已存好，" +
			"重启后退回已作废的旧 RT）")
	}
	if !strings.Contains(err.Error(), "persist failed") {
		t.Errorf("错误信息应能看出是落盘失败，实际: %v", err)
	}
	// 内存里的新 token 不该被撤销：它本次仍然可用，撤了等于白扔刚拿到的凭证。
	if a.AccessToken != "at-new" || a.RefreshToken != "rt-new" {
		t.Errorf("落盘失败不应撤销内存中的新 token: at=%q rt=%q", a.AccessToken, a.RefreshToken)
	}
}

// TestRefreshSkipsPersistWithoutFilePath FilePath 为空（纯内存 auth）时跳过落盘，
// 且**不能**因此报错 —— 否则测试里构造的临时 auth、以及任何未落盘的账号
// 都会在刷新后变成失败。
func TestRefreshSkipsPersistWithoutFilePath(t *testing.T) {
	c := newRefreshTestClient(func(r *http.Request) (*http.Response, error) {
		return jsonResp(200, `{"code":0,"msg":"ok","data":{"accessToken":"at-new","refreshToken":"rt-new","expiresIn":3600}}`), nil
	})

	a := &auth.Auth{UID: "mem-only", AccessToken: "at-old", RefreshToken: "rt-old", ExpiresAt: 1}
	if err := c.RefreshToken(a); err != nil {
		t.Fatalf("FilePath 为空时不该报错（无处可写而已）: %v", err)
	}
	if a.RefreshToken != "rt-new" {
		t.Errorf("内存 token 应已更新: %q", a.RefreshToken)
	}
}