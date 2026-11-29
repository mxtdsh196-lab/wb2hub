package monkeycode

// captcha.go Cap.js 工作量证明（PoW）验证码求解。
//
// ──协议（来自官方后端 + mobile/src/api/captcha.ts）──────────────────
//
//	POST /api/v1/public/captcha/challenge → {"challenge":{"c":50,"s":32,"d":3},"token":"..."}
//	POST /api/v1/public/captcha/redeem   {"token":...,"solutions":[int...]} → {"success":true,"token":"<captcha_token>"}
//
//c=子质询个数，s=salt长度，d=目标前缀的十六进制位数。
//第 i(nonce i从1开始)个子质询：salt=prng(token+i, s)，target=prng(token+i+"d", d)，
//需要找 nonce使 sha256hex(salt + strconv(nonce)) 的前 d 个 hex nibble等于 target。
//
//★prng 不是随机数：FNV-1a(32) 做种子，之后 xorshift32 迭代，每轮输出 8位十六进制。
//必须与 go-cap/前端**逐位一致**，否则 redeem 必然 false——这一点由 sign_test里的
//真实向量（token=0e322052cbc1024d97071ce63 → 首解3407、末解8983）钉住。

import (
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"
)

// Challenge服务端下发的参数。
type Challenge struct {
	C int `json:"c"`
	S int `json:"s"`
	D int `json:"d"`
}

// CaptchaChallenge挑战响应。
type CaptchaChallenge struct {
	Challenge Challenge `json:"challenge"`
	Token     string    `json:"token"`
	Expires   int64     `json:"expires"`
}

// FNV1a32 FNV-1a 32位哈希（按 ASCII字节）。
func FNV1a32(seed string) uint32 {
	var h uint32 = 2166136261
	for i := 0; i < len(seed); i++ {
		h ^= uint32(seed[i])
		h *= 16777619
	}
	return h
}

// PRNG确定性十六进制串（对齐 go-cap 的 prng）。
func PRNG(seed string, length int) string {
	st := FNV1a32(seed)
	var b strings.Builder
	b.Grow(length + 8)
	for b.Len() < length {
		st ^= st << 13
		st ^= st >> 17
		st ^= st << 5
		fmt.Fprintf(&b, "%08x", st)
	}
	return b.String()[:length]
}

// hexNibble十进制/十六进制字符 →数值。
func hexNibble(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10
	default:
		return 0
	}
}

// SolveOne爆破单个子质询，返回命中的 nonce（找不到返回-1）。
//
// 热路径优化与前端一致：salt只拷贝一次，nonce的十进制 ASCII直接写进复用缓冲；
// 只按 target长度逐 nibble比较 digest，不把整个 digest转成 hex。
func SolveOne(salt, target string) int {
	saltB := []byte(salt)
	d := len(target)
	tn := make([]byte, d)
	for k := 0; k < d; k++ {
		tn[k] = hexNibble(target[k])
	}
	buf := make([]byte, len(saltB)+8)
	copy(buf, saltB)
	const maxNonce = 5000000
	for nonce := 0; nonce < maxNonce; nonce++ {
		ns := strconv.Itoa(nonce)
		copy(buf[len(saltB):], ns)
		sum := sha256.Sum256(buf[:len(saltB)+len(ns)])
		ok := true
		for k := 0; k < d; k++ {
			by := sum[k>>1]
			var nib byte
			if k&1 == 0 {
				nib = by >> 4
			} else {
				nib = by & 0x0f
			}
			if nib != tn[k] {
				ok = false
				break
			}
		}
		if ok {
			return nonce
		}
	}
	return -1
}

// Solve解整组质询，返回 solutions（顺序必须与 i=1..c对应）。
func Solve(ch *CaptchaChallenge) []int64 {
	if ch == nil || ch.Challenge.C <= 0 {
		return nil
	}
	out := make([]int64, ch.Challenge.C)
	for i := 0; i < ch.Challenge.C; i++ {
		idx := i + 1
		salt := PRNG(ch.Token+strconv.Itoa(idx), ch.Challenge.S)
		target := PRNG(ch.Token+strconv.Itoa(idx)+"d", ch.Challenge.D)
		out[i] = int64(SolveOne(salt, target))
	}
	return out
}
