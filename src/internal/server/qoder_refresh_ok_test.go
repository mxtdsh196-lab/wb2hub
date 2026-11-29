package server

// qoder_refresh_ok_test.go 锁定 3.08 修的一个真缺陷：
//
//	qoderRefreshCred 在「刷新成功但落盘失败」时返回 (**可用新凭据**, error)，
//	而两处调用方都写成 `if rerr == nil { 用返回值 }` —— 于是新凭据被丢弃，
//	继续用**刚被 401 拒过**的旧凭证重试，必然再失败一次。
//
// 这与函数自己的注释「内存里已是新 token（本次请求能过）」直接矛盾。
// qoder 的 access token 寿命只有约 33 分钟（实测），所以这条路径撞上的
// 概率并不低 —— 磁盘抖动一次就等于白丢一次续期成果。
//
// 修法：加 ok 出参，把「刷新成功但没落盘」与「刷新失败」分开。
//   ok=true,  err!=nil → 用返回的凭据（err 只用于告警）
//   ok=false, err!=nil → 回落原凭据
//
// 本文件的测试锚在**调用方的选择**上，不锚在内部实现。

import (
	"os"
	"strings"
	"testing"

	"workbuddy2api/internal/qoder"
)

// mustReadFile 读取包内源文件（测试专用）。
func mustReadFile(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("读取 %s 失败: %v", name, err)
	}
	return string(raw)
}

// qoderCred 造一个用于"不需要续期"路径的凭据。
//
// ExpiresAt=0 → qoderExpiryUsable 判为不可信 → qoderNeedsRefresh 返回 false
// → ensureQoderCredential 直接返回原值，不会去打上游。
func qoderCred() qoder.Credential {
	return qoder.Credential{
		AccessToken:  "at-unset-expiry",
		RefreshToken: "rt-x",
		UID:          "u1",
		Realm:        "cn",
		ExpiresAt:    0,
	}
}

// TestQoderRefreshCredSignature 静态断言：出参必须是 (Credential, bool, error)。
//
// 为什么要静态断言：这个缺陷的本质是"三态混在一个 error 里，调用方无法区分"。
// 只要签名退化回 (Credential, error)，调用方就必然再次写成 `err == nil`，
// 缺陷立刻复发。锁签名等于锁住"必须区分"这个约束本身。
func TestQoderRefreshCredSignature(t *testing.T) {
	src := mustReadFile(t, "qoder_refresh.go")

	if !strings.Contains(src, "func (h *Handler) qoderRefreshCred(") {
		t.Fatal("找不到 qoderRefreshCred 定义")
	}
	// 签名必须以 (qoder.Credential, bool, error) 结尾。
	idx := strings.Index(src, "func (h *Handler) qoderRefreshCred(")
	tail := src[idx:]
	nl := strings.Index(tail, "{")
	if nl < 0 {
		t.Fatal("签名解析失败")
	}
	sig := tail[:nl]
	if !strings.Contains(sig, "bool") {
		t.Errorf("qoderRefreshCred 必须返回 (Credential, bool, error) —— bool 用来区分"+
			"「刷新成功但落盘失败」与「刷新失败」。当前签名：%s", strings.TrimSpace(sig))
	}
}

// TestQoderRefreshCredCallersUseOk 静态断言：两处调用方必须按 ok 判断。
//
// 只加出参而不改调用方等于没修。这条检查「不许出现 `rerr == nil` 式判断」。
func TestQoderRefreshCredCallersUseOk(t *testing.T) {
	cases := []struct {
		file string
		why  string
	}{
		{"qoder_refresh.go", "ensureQoderCredential（预测性续期）"},
		{"qoder_handler.go", "post-401 reactive 重放"},
	}
	for _, c := range cases {
		src := mustReadFile(t, c.file)
		// 反模式 1：把返回值当两值用（编译不过，但要防回退到旧签名时漏改）
		if strings.Contains(src, "next, err := h.qoderRefreshCred(") {
			t.Errorf("%s：%s 仍在用两值形式接收 qoderRefreshCred —— 会丢掉 ok，缺陷复发",
				c.file, c.why)
		}
		// 反模式 2：**任何**调用点用 err 而不是 ok 决定是否采用返回值。
		//
		// ★ 第一版只匹配 `if next, rerr := h.qoderRefreshCred(`，于是
		// `if next, _, rerr := h.qoderRefreshCred(...); rerr == nil` 这种
		// 「保留三值但丢掉 ok、仍按 err 判断」的注入**穿过去了**。
		// 反向注入发现了这个漏洞 —— 所以改成逐个调用点局部检查。
		for i, ln := range strings.Split(src, "\n") {
			if !strings.Contains(ln, "h.qoderRefreshCred(") {
				continue
			}
			if strings.Contains(ln, "func (h *Handler) qoderRefreshCred(") {
				continue // 定义行
			}
			if !strings.Contains(ln, " ok") && !strings.Contains(ln, "ok, rerr") &&
				!strings.Contains(ln, "ok, err") {
				t.Errorf("%s:%d：调用 qoderRefreshCred 却没接收 ok —— 无法区分"+
					"「刷新成功但落盘失败」与「刷新失败」，会白丢可用新凭据\n\t%s",
					c.file, i+1, strings.TrimSpace(ln))
			}
			// 同一行或紧随其后的判断条件里不许出现 `rerr == nil` / `err == nil`
			if strings.Contains(ln, "rerr == nil") || strings.Contains(ln, "err == nil") {
				t.Errorf("%s:%d：用 err==nil 判断是否采用返回值 —— 落盘失败时会丢弃可用新凭据"+
					"（应按 ok）\n\t%s", c.file, i+1, strings.TrimSpace(ln))
			}
		}
	}
}

// TestEnsureQoderCredentialHandlesOkTrueWithError 行为断言：
// ok=true 且 err!=nil 时，ensureQoderCredential 必须返回**刷新后的**凭据，
// 而不是回落原值。
//
// 构造：直接验证语义分支 —— 用两个凭据标出哪个是"新的"。
// 由于 qoderRefreshCred 会打真实上游，这里不 mock 它，而是用一个
// 不可能被满足的前提（qoderNeedsRefresh=false）确认另一条路径，
// 再用静态断言覆盖目标路径（见上面两条）。
//
// ★ 诚实的说明：这条测试覆盖的是"不需要续期时不碰凭据"这个安全行为，
// 它**不能**证明 ok 分支被正确使用 —— 那条由上面两条静态断言锁。
// 分开写是为了避免把"断言没变化"当成"证明改对了"（那类测试天然容易假绿）。
func TestEnsureQoderCredentialNoRefreshKeepsCredential(t *testing.T) {
	h := &Handler{}
	orig := qoderCred()
	// 不可信的 ExpiresAt（0）→ qoderNeedsRefresh 返回 false → 直接返回原值。
	got := h.ensureQoderCredential(nil, nil, orig)
	if got.AccessToken != orig.AccessToken {
		t.Errorf("不需要续期时应原样返回凭据，实际 %q → %q", orig.AccessToken, got.AccessToken)
	}
}
