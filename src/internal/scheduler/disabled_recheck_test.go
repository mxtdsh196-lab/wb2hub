package scheduler

// disabled_recheck_test.go 锁定 3.05「判死账号会被低频复查，且复查成功自动复活」。
//
// 修复前的死结（实测于 2026-10-24 排查 139 时确认）：
//
//	判死(disabled=true) → RunKeepaliveNow 第一行 `if st.Disabled { continue }`
//	→ 永不刷新 → ClearSessionDead 永不调用 → 永久禁用
//
// 唯一出口是面板手动 revive（ReviveDisabled 全项目仅 admin.go:118 一处调用）。
// 而 sessionDeadFails 是个落盘、无时间窗口的计数器，喂满它的 3 次 12153
// 可能来自临时故障（网络抖动/上游闪断/refresh 竞态）—— 于是「本来能好的号」
// 被永久判死。state.go:25 的注释自己承认「P0-1 侦察：13 个 disabled 号全部
// refresh 成功，是历史误判的受害者」。
//
// 本文件的测试锚在**目标行为**上：
//   - 复查到期 → 真的发起上游刷新（不是"没跳过"就算过）
//   - 刷新成功 → 账号真的回到可选状态
//   - 未到期 → 不发起请求（限频生效，不白打上游）
//   - 复查失败 → 账号保持 disabled（真死的号不能被误复活）

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/pool"
	"workbuddy2api/internal/upstream"
)

// newRecheckSched 起一个假上游 + 池，refresh 由 refreshOK 决定返回什么。
func newRecheckSched(t *testing.T, refreshOK bool, refreshCalls *atomic.Int32) (*Scheduler, *pool.Pool) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/token/refresh") {
			if refreshCalls != nil {
				refreshCalls.Add(1)
			}
			if !refreshOK {
				w.WriteHeader(http.StatusUnauthorized)
				w.Write([]byte(`{"code":12153,"msg":"12153:refresh token failed"}`))
				return
			}
			w.Write([]byte(`{"code":0,"data":{"accessToken":"newat","refreshToken":"newrt","expiresIn":3600}}`))
			return
		}
		w.Write([]byte(`{"code":0}`))
	}))
	t.Cleanup(srv.Close)

	p := pool.New("")
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	return New(Config{Pool: p, Upstream: up}), p
}

// TestKeepaliveRechecksDisabledAccountWhenDue 复查到期时，disabled 号必须被真的尝试刷新。
//
// 这是修复的核心：判死不再是终点。用 disabledAt 设为 7h 前（> 6h 门槛）。
func TestKeepaliveRechecksDisabledAccountWhenDue(t *testing.T) {
	var calls atomic.Int32
	s, p := newRecheckSched(t, true, &calls)

	p.Add(&auth.Auth{UID: "dead", AccessToken: "at", RefreshToken: "rt"})
	p.Disable("dead", "12153 session dead")
	// 把判死时刻推到 7h 前（超过 disabledRetryInterval=6h）。
	old := time.Now().Add(-7 * time.Hour)
	p.SetDisabledAtForTest("dead", old)

	st, _ := p.Status("dead")
	if !st.Disabled {
		t.Fatal("前置条件失败：账号应处于 disabled")
	}

	s.RunKeepaliveNow()

	if got := calls.Load(); got != 1 {
		t.Fatalf("到期复查应发起 1 次上游刷新，实际 %d 次 —— 死结未解开", got)
	}
	// 刷新成功 → 必须真的复活（不只是"请求发出去了"）。
	st, _ = p.Status("dead")
	if st.Disabled {
		t.Error("复查刷新成功后仍 disabled —— 没接上自动复活")
	}
	if st.DisabledAt != nil {
		t.Errorf("复活后 disabled_at 应清空，实际 %v", st.DisabledAt)
	}
}

// TestKeepaliveSkipsDisabledAccountBeforeDue 未到复查时间时不得打上游。
//
// 限频的意义：真死的号不能每小时被白打一次（KeepaliveHours 可被配成每小时）。
func TestKeepaliveSkipsDisabledAccountBeforeDue(t *testing.T) {
	var calls atomic.Int32
	s, p := newRecheckSched(t, true, &calls)

	p.Add(&auth.Auth{UID: "dead", AccessToken: "at", RefreshToken: "rt"})
	p.Disable("dead", "12153 session dead")
	p.SetDisabledAtForTest("dead", time.Now().Add(-1*time.Hour)) // 才 1h，未到 6h

	s.RunKeepaliveNow()

	if got := calls.Load(); got != 0 {
		t.Errorf("未到 6h 复查间隔，不该发起刷新，实际 %d 次", got)
	}
	// 账号仍 disabled（不能因为"跳过"就把它复活）。
	if st, _ := p.Status("dead"); !st.Disabled {
		t.Error("跳过的账号不该被复活")
	}
}

// TestKeepaliveRecheckFailureKeepsDisabled 复查失败（RT 真死）→ 保持 disabled。
//
// 这是「误判才复活」的另一面：真死的号不能被乐观放回池。
func TestKeepaliveRecheckFailureKeepsDisabled(t *testing.T) {
	var calls atomic.Int32
	s, p := newRecheckSched(t, false, &calls)

	p.Add(&auth.Auth{UID: "dead", AccessToken: "at", RefreshToken: "rt"})
	p.Disable("dead", "12153 session dead")
	p.SetDisabledAtForTest("dead", time.Now().Add(-7*time.Hour))

	s.RunKeepaliveNow()

	if got := calls.Load(); got == 0 {
		t.Fatal("到期应发起复查（哪怕结果会失败）")
	}
	st, _ := p.Status("dead")
	if !st.Disabled {
		t.Error("复查失败（12153）却复活了 —— 真死的号不能被误放回池")
	}
	if st.DisabledAt == nil {
		t.Error("复查失败时首次判死时刻不该被清")
	}
}

// TestKeepaliveRecheckLegacyStateWithoutDisabledAt 旧状态文件没有 disabled_at → 放行一次。
//
// 兼容性：升级到 3.05 时，历史 disabled 账号的 disabled_at 是零值。
// 若那时判「未到期」，这些号会再等 6h 才第一次复查——而它们正是最该复查的
// （可能就是历史上的误判）。所以零值必须视为"该复查了"。
//
// ★ 构造方式：直接写一份**旧版** state.json（没有 disabled_at 键），让 load
// 自己恢复出 disabled=true + 零值 disabledAt。不能用 Disable() 构造——
// 3.05 之后它会自动写入 disabledAt，做不出零值状态。
func TestKeepaliveRecheckLegacyStateWithoutDisabledAt(t *testing.T) {
	var calls atomic.Int32

	dir := t.TempDir()
	fp := filepath.Join(dir, "state.json")
	// 旧格式：只有 disabled + reason，没有 disabled_at（3.05 之前就是这么写的）。
	legacy := `{"accounts":{"legacy":{"disabled":true,"reason":"12153 session dead","session_dead_fails":3}}}`
	if err := os.WriteFile(fp, []byte(legacy), 0o600); err != nil {
		t.Fatalf("写旧 state.json: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/token/refresh") {
			calls.Add(1)
			w.Write([]byte(`{"code":0,"data":{"accessToken":"newat","refreshToken":"newrt","expiresIn":3600}}`))
			return
		}
		w.Write([]byte(`{"code":0}`))
	}))
	defer srv.Close()

	p := pool.New(fp) // load 旧状态
	p.SyncToDir([]*auth.Auth{{UID: "legacy", AccessToken: "at", RefreshToken: "rt"}})

	st, ok := p.Status("legacy")
	if !ok {
		t.Fatal("前置条件失败：账号未从旧状态恢复")
	}
	if !st.Disabled {
		t.Fatal("前置条件失败：旧状态里 disabled=true 应被恢复")
	}
	if st.DisabledAt != nil {
		t.Fatalf("前置条件失败：旧状态不该有 disabled_at，实际 %v", st.DisabledAt)
	}

	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	s := New(Config{Pool: p, Upstream: up})
	s.RunKeepaliveNow()

	if got := calls.Load(); got != 1 {
		t.Errorf("旧状态（无 disabled_at）应放行一次复查，实际 %d 次", got)
	}
}

// TestKeepaliveHealthyAccountUnaffected 健康账号的行为不能被这轮改动带偏。
//
// 反向保护：确认「给 disabled 加复查」没有顺手改动健康号的刷新节奏。
func TestKeepaliveHealthyAccountUnaffected(t *testing.T) {
	var calls atomic.Int32
	s, p := newRecheckSched(t, true, &calls)

	p.Add(&auth.Auth{UID: "ok", AccessToken: "at", RefreshToken: "rt"})

	s.RunKeepaliveNow()

	if got := calls.Load(); got != 1 {
		t.Errorf("健康账号应照常刷新 1 次，实际 %d 次", got)
	}
	if st, _ := p.Status("ok"); st.Disabled {
		t.Error("健康账号不该被禁用")
	}
}