package codearts

// manager_refresh_test.go 锁定 3.10 修的两处缺陷。
//
// ── 缺陷 1：Refresh 只写磁盘、不写内存 ──────────────────────────────
//
// 原实现末尾只有 `_, err = SaveAuthFile(fresh); return err`。
// 而 CredentialOf(a) 读的是**内存**（a.CodeartsRaw()）：
//
//	CredentialOf(a) → a.CodeartsRaw() → 内存 RawMessage
//
// 于是 realm_handler.go:52-59 「临近过期 → Refresh → 重新取凭据」的实际效果：
//   1. NeedsRefresh 判真
//   2. Refresh 成功，新凭据只落磁盘
//   3. c = CredentialOf(acct)  ← 读内存，仍是旧的
//   4. 拿旧凭据请求 → 401
//   5. ChatAuthRetryable → 再 Refresh（Refreshable 也读旧值，仍为 true）
// → 每次请求都续期一次、且续完还是用旧票。
//
// 这与 3.00 修的 WorkBuddy「刷新成功但只在内存／只在磁盘」是同一类缺陷，
// 方向相反：那边是内存新、磁盘旧；这边是磁盘新、内存旧。
//
// ── 缺陷 2：全局锁 m.mu 包住整个 Refresh ─────────────────────────────
//
// 注释写「串行化刷新（同账号并发请求只触发一次刷新）」，但实现用的是
// 一把全局锁，连**不同账号**也串起来。HTTP 超时 30s → 一个账号卡住会
// 拖住所有 codearts 账号。改成 per-uid 锁后，m.mu 只保护错误表。
//
// 拆锁后必须显式保护 lastRefreshError（普通 map，并发写会 panic）。

import (
	"encoding/json"
	"os"
	"sync"
	"testing"
	"time"

	"workbuddy2api/internal/auth"
)

// newTestAuth 造一个带 codearts 段的最小 auth。
func newTestAuth(t *testing.T, uid, ak, sk, st, rt string) *auth.Auth {
	t.Helper()
	a := &auth.Auth{UID: uid}
	cred := &Credential{
		AccessKeyID:     ak,
		SecretAccessKey: sk,
		SecurityToken:   st,
		RefreshToken:    rt,
		CodeVerifier:    "verifier-" + uid,
		ExpiresAt:       time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}
	raw, err := json.Marshal(cred)
	if err != nil {
		t.Fatalf("marshal credential: %v", err)
	}
	a.SetCodeartsRaw(raw)
	return a
}

// TestRefreshWritesMemoryNotJustDisk 核心断言：Refresh 之后内存里必须能看到新凭据。
//
// 直接测 Refresh 会打真实上游（不可行）。所以这里测的是**这件事的下游可观测点**：
// CredentialOf 读内存，而 SetCodeartsRaw 是唯一改内存的入口。
// 若 Refresh 不调 SetCodeartsRaw，内存永远不变。
//
// 静态断言：manager.go 的 Refresh 函数体内必须同时出现 SetCodeartsRaw 与 SaveAuthFile。
func TestRefreshWritesMemoryNotJustDisk(t *testing.T) {
	src := mustRead(t, "manager.go")
	body := funcBody(t, src, "func (m *Manager) Refresh(a *auth.Auth) error {")
	if !contains(body, "a.SetCodeartsRaw(") {
		t.Fatal("Refresh 必须调 SetCodeartsRaw 把新凭据写回内存 —— " +
			"否则 CredentialOf（读内存）会一直返回旧凭据，续期等于白做，" +
			"每次请求都会拿刚过期的票去撞上游并再次触发刷新")
	}
	if !contains(body, "SaveAuthFile(") {
		t.Fatal("Refresh 必须仍然落盘（重启后要用）")
	}
	// 顺序：内存先于磁盘。这样磁盘失败时本次请求仍可用新凭据。
	if idxMem, idxDisk := indexOf(body, "a.SetCodeartsRaw("), indexOf(body, "SaveAuthFile("); idxMem > idxDisk {
		t.Errorf("应先写内存再落盘（内存优先）：SetCodeartsRaw@%d SaveAuthFile@%d", idxMem, idxDisk)
	}
}

// TestRefreshUsesPerAccountLock 断言 Refresh 用 per-uid 锁而不是全局 m.mu。
//
// 反向保护：全局锁会让一个账号的 30s HTTP 超时拖住所有 codearts 账号。
func TestRefreshUsesPerAccountLock(t *testing.T) {
	src := mustRead(t, "manager.go")
	body := funcBody(t, src, "func (m *Manager) Refresh(a *auth.Auth) error {")

	if !contains(body, "m.lockFor(") {
		t.Error("Refresh 应使用 per-uid 锁（m.lockFor）—— 全局锁会跨账号串行，" +
			"一个账号的 30s 超时会阻塞其它所有 codearts 账号")
	}
	if contains(body, "m.mu.Lock()") {
		t.Error("Refresh 里不该再出现全局 m.mu.Lock()（那是跨账号串行的根源）；" +
			"m.mu 现在只用于保护 lastRefreshError 这个 map")
	}
	// 双重检查必须在锁内、且在发请求之前。
	if !contains(body, "latest := CredentialOf(a)") {
		t.Error("Refresh 应在锁内做双重检查（同账号并发时，等锁期间可能已被别人续过，" +
			"再用旧 refresh_token 去换会撞反重放）")
	}
}

// TestLastRefreshErrorIsRaceFree lastRefreshError 的读写必须都加锁。
//
// 这是拆掉全局锁之后的必要补丁：原实现靠全局锁顺带保护了这个普通 map，
// 拆锁后若不显式保护，并发刷新不同账号会 **panic: concurrent map writes**。
//
// 用 -race 跑这条能真正验证；不带 -race 时它至少验证「不同 uid 互不干扰」。
func TestLastRefreshErrorIsRaceFree(t *testing.T) {
	m := NewManager(nil)

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			uid := "u" + string(rune('a'+n%8))
			m.setRefreshError(uid, "err-"+uid)
			_ = m.LastRefreshError(uid)
			m.setRefreshError(uid, "")
		}(i)
	}
	wg.Wait()

	// 全部清空后不该残留
	for i := 0; i < 8; i++ {
		uid := "u" + string(rune('a'+i))
		if got := m.LastRefreshError(uid); got != "" {
			t.Errorf("%s 应已清空，实际 %q", uid, got)
		}
	}
}

// TestPerAccountLocksAreIndependent 不同账号的锁互不相同（这是不串行的前提）。
func TestPerAccountLocksAreIndependent(t *testing.T) {
	m := NewManager(nil)
	a := m.lockFor("uid-a")
	b := m.lockFor("uid-b")
	if a == b {
		t.Fatal("不同账号必须拿到不同的锁 —— 否则退化成全局锁，会跨账号串行")
	}
	// 同账号多次取必须拿到同一把（否则防不住并发重复刷新）。
	if m.lockFor("uid-a") != a {
		t.Error("同账号的锁必须稳定（sync.Map LoadOrStore 语义）")
	}
}

// TestCredentialOfReadsMemory 锁住「CredentialOf 读内存」这个前提。
//
// 上面的修复全靠这条成立：如果哪天 CredentialOf 改成读磁盘，
// 那 SetCodeartsRaw 就不是唯一入口了，整套分析要重做。
func TestCredentialOfReadsMemory(t *testing.T) {
	a := newTestAuth(t, "uid-1", "AK-OLD", "SK", "", "RT")
	if c := CredentialOf(a); c == nil || c.AccessKeyID != "AK-OLD" {
		t.Fatalf("前置失败：应读到 AK-OLD，实际 %+v", c)
	}

	// 改内存 → CredentialOf 必须立刻反映。
	next := &Credential{AccessKeyID: "AK-NEW", SecretAccessKey: "SK2"}
	raw, _ := json.Marshal(next)
	a.SetCodeartsRaw(raw)

	if c := CredentialOf(a); c == nil || c.AccessKeyID != "AK-NEW" {
		t.Errorf("CredentialOf 应读内存（SetCodeartsRaw 后立刻可见），实际 %+v", c)
	}
}

// ── 小工具 ─────────────────────────────────────────────────────────

func mustRead(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("读取 %s 失败: %v", name, err)
	}
	return string(raw)
}

// funcBody 粗略截取以 sig 开头的函数体（到下一个顶格 '}' 为止）。
func funcBody(t *testing.T, src, sig string) string {
	t.Helper()
	i := indexOf(src, sig)
	if i < 0 {
		t.Fatalf("找不到函数签名: %s", sig)
	}
	rest := src[i:]
	// 顶格 } 结束
	for j := 0; j < len(rest); j++ {
		if rest[j] == '\n' && j+1 < len(rest) && rest[j+1] == '}' {
			return rest[:j+2]
		}
	}
	return rest
}

func contains(s, sub string) bool { return indexOf(s, sub) >= 0 }

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
