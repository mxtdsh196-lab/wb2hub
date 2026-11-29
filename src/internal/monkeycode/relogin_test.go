package monkeycode

// relogin_test.go —— 钉住 Cap.js PoW 与「重登前置条件」两条。
//
// ================== 为什么要钉 PoW ==================
// PoW 只要错一个细节就永远失败，而失败信息只有 `invalid solutions`（400），
// 完全指不出错在哪。我自己就错过三次：
//   ① 把 challenge.s 当成“前导 0 的位数”（实际是 target 的 hex 长度）
//   ② 自己随机生成 salt（实际种子必须是 challenge 返回的 token）
//   ③ 试图求 16 字节全 0 的哈希（2^128，永远算不出来）
// 所以这里用**官方实现的语义**做断言：与 @cap.js/server 4.0.5 的
// prng()+startsWith 校验逐字对应。

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"testing"
)

// TestPRNG_Deterministic 同一个种子必须永远得到同一个 target（否则服务端复算必然不符）。
func TestPRNG_Deterministic(t *testing.T) {
	a := PRNG("tok123", 32)
	b := PRNG("tok123", 32)
	if a != b {
		t.Fatalf("PRNG 不确定: %q != %q", a, b)
	}
	if len(a) != 32 {
		t.Fatalf("PRNG 长度应为 32，实际 %d", len(a))
	}
	// 不同种子必须不同（FNV-1a 若没把字符串真正混进去，这里会抓到）
	if PRNG("tok124", 32) == a {
		t.Fatal("不同种子得到了相同 target")
	}
}

// TestSolve_MatchesServerValidation 复刻服务端校验：
//
// challenges[i] = [prng(token+i, s), prng(token+id, d)]
// valid = sha256(salt+solution).hex().startsWith(target)
//
// 如果 Solve 与校验口径不一致，这条必然失败 —— 这是整条重登链路的地基。
func TestSolve_MatchesServerValidation(t *testing.T) {
	ch := &CaptchaChallenge{
		Challenge: Challenge{C: 8, S: 32, D: 3},
		Token:     "abc123def456",
	}
	sols := Solve(ch)
	if len(sols) != ch.Challenge.C {
		t.Fatalf("应解出 %d 个，实际 %d", ch.Challenge.C, len(sols))
	}

	for i, sol := range sols {
		idx := strconv.Itoa(i + 1)
		salt := PRNG(ch.Token+idx, ch.Challenge.S)
		target := PRNG(ch.Token+idx+"d", ch.Challenge.D)

		sum := sha256.Sum256([]byte(salt + strconv.FormatInt(sol, 10)))
		hexed := hex.EncodeToString(sum[:])
		if !strings.HasPrefix(hexed, target) {
			t.Fatalf("第 %d 个解无效\n  salt=%s\n  target=%s\n  sha256=%s",
				i+1, salt, target, hexed)
		}
	}
}

// TestSolve_EmptyChallenge 空/非法 challenge 不能 panic，也不能返回半截结果。
func TestSolve_EmptyChallenge(t *testing.T) {
	if got := Solve(nil); got != nil {
		t.Fatalf("nil challenge 应返回 nil，实际 %v", got)
	}
	if got := Solve(&CaptchaChallenge{Challenge: Challenge{C: 0}}); got != nil {
		t.Fatalf("c=0 应返回 nil，实际 %v", got)
	}
}

// TestCanRelogin 只有 email+password 都齐才允许自动重登。
//
// 这条决定“cookie 过期后能不能自愈”：少了任何一个，PoW 白算、登录必败。
func TestCanRelogin(t *testing.T) {
	cases := []struct {
		email, pass string
		want        bool
	}{
		{"a@b.com", "pw", true},
		{"", "pw", false},
		{"a@b.com", "", false},
		{"  ", "  ", false},
		{" a@b.com ", " pw ", true}, // 前后空格要能容忍
	}
	for _, c := range cases {
		cred := Credential{Email: c.email, Password: c.pass}
		if got := cred.CanRelogin(); got != c.want {
			t.Errorf("CanRelogin(email=%q,pass=%q)=%v want %v", c.email, c.pass, got, c.want)
		}
	}
}

// TestIsSessionDead 只有 ErrSessionDead 才触发重登，别的错误不该白跑 PoW。
func TestIsSessionDead(t *testing.T) {
	if IsSessionDead(nil) {
		t.Fatal("nil 不应判为 session dead")
	}
	if !IsSessionDead(&Error{Kind: ErrSessionDead}) {
		t.Fatal("ErrSessionDead 应判为 true")
	}
	if IsSessionDead(&Error{Kind: ErrSoftRate}) {
		t.Fatal("限流不该触发重登")
	}
	if IsSessionDead(&Error{Kind: ErrServer}) {
		t.Fatal("服务端错误不该触发重登")
	}
}
