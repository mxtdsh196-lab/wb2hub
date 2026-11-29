package monkeycode

// captcha_test.go PoW求解的正确性测试。
//
//锚点：用**上游真实下发过的挑战**做向量。这些数字不是我们自己算出来再抄的，
//而是2026-11-27对 monkeycode-ai.net 实打实 redeem 成功的一次：
//challenge {c:50,s:32,d:3} token=0e322052cbc1024d97071ce63
//→ 首解3407、末解8983，redeem 返回 success:true。
//
//如果 prng / FNV / xorshift 任一处与 go-cap 不一致，solutions就会变，redeem必false，
//所以这条测试等价于"验证码能不能真的过"。

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// TestSolveUpstreamVector 真实挑战向量。
func TestSolveUpstreamVector(t *testing.T) {
	ch := &CaptchaChallenge{
		Challenge: Challenge{C: 50, S: 32, D: 3},
		Token:     "0e322052cbc1024d97071ce63",
	}
	sols := Solve(ch)
	if len(sols) != 50 {
		t.Fatalf("solutions长度=%d want50", len(sols))
	}
	if sols[0] != 3407 {
		t.Fatalf("首解=%d want3407（prng/xorshift与 go-cap不一致）", sols[0])
	}
	if sols[49] != 8983 {
		t.Fatalf("末解=%d want8983", sols[49])
	}
	for i, v := range sols {
		if v < 0 {
			t.Fatalf("第%d个子质询未解出（返回-1）", i)
		}
	}
}

// TestSolveOnePrefix真值校验：解出来的 nonce 必须让 sha256 前缀等于 target。
//
// 这条不依赖任何外部向量，纯自洽——防止"向量抄对了但算法其实错了"。
func TestSolveOnePrefix(t *testing.T) {
	for _, d := range []int{1, 2, 3} {
		salt := PRNG("self-check-salt", 32)
		target := PRNG("self-check-target", d)
		nonce := SolveOne(salt, target)
		if nonce < 0 {
			t.Fatalf("d=%d没解出来", d)
		}
		sum := sha256.Sum256([]byte(salt + itoaTest(nonce)))
		got := hex.EncodeToString(sum[:])[:d]
		if got != target {
			t.Fatalf("d=%d nonce=%d 前缀=%s want %s", d, nonce, got, target)
		}
	}
}

// TestPRNGLength PRNG输出长度与字符集。
func TestPRNGLength(t *testing.T) {
	for _, n := range []int{1, 8, 32, 64} {
		s := PRNG("seed", n)
		if len(s) != n {
			t.Fatalf("len=%d want %d", len(s), n)
		}
		if strings.Trim(s, "0123456789abcdef") != "" {
			t.Fatalf("含非十六进制字符: %s", s)
		}
	}
}

// TestFNV1a32Known 一组已知的 FNV-1a 32位值（离线可验）。
func TestFNV1a32Known(t *testing.T) {
	cases := map[string]uint32{
		"":       2166136261,
		"a":      0xe40c292c,
		"foobar": 0xbf9cf968,
	}
	for in, want := range cases {
		if got := FNV1a32(in); got != want {
			t.Errorf("FNV1a32(%q)=%#x want %#x", in, got, want)
		}
	}
}

// itoa避免引入 strconv只为测试。
func itoaTest(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
