package minimax

// sign_test.go签名实现的一致性测试。
//
// ★为什么这些向量可信：它们由一份**已实测通过上游**的 python实现算出
// （2026-11-25，四变体全部200、完整聊天链路成功）。Go实现与它逐字节一致，
//才说明 Go版本也能通过上游——否则「本地算得出摘要」毫无意义，摘要错了
//上游只回一个空 body的401，看不出是哪错了。

import (
	"testing"
	"time"
)

// TestXSignatureVectors x-signature与已知向量一致。
func TestXSignatureVectors(t *testing.T) {
	cases := []struct {
		unix int64
		body string
		want string
	}{
		{1795617107, "", "cbbd32184ba636fab7c4b7d756d10d61"},
		{1795616960, `{"agent_id":"431806895542773","worktreeMode":false}`, "411b1a768245c2c3bc231cd891d83502"},
		{1700000000, "{}", "b0c74b46e28053fb22e53239b1061505"},
	}
	for _, c := range cases {
		got := XSignature(time.Unix(c.unix, 0), c.body)
		if got != c.want {
			t.Fatalf("x-signature(ts=%d, body=%q) = %s, want %s", c.unix, c.body, got, c.want)
		}
	}
}

// TestYYVectors yy与已知向量一致。
//
// 三条覆盖了三种形态：GET空body、POST带JSON body、以及含多个 query参数的 URL。
func TestYYVectors(t *testing.T) {
	cases := []struct {
		url       string
		body      string
		unixMilli int64
		want      string
	}{
		{
			"https://agent.minimax.cn/v1/api/user/info?user_id=0",
			"",
			1795617107000,
			"9e7468e89eafc9f9d0ebc13cbdfe3014",
		},
		{
			"https://agent.minimax.cn/minimax-cloud/api/v1/agent/431806895542773/session?user_id=545759451355983881",
			`{"agent_id":"431806895542773","worktreeMode":false}`,
			1795617000000,
			"c10656d1ba63a31f45eaaa7695219704",
		},
		{
			"https://x.cn/a?b=1&c=2",
			"hi",
			1795000000123,
			"6509e085eca33998b485deebaac232ad",
		},
	}
	for _, c := range cases {
		ts := time.UnixMilli(c.unixMilli)
		got := YY(c.url, c.body, ts)
		if got != c.want {
			t.Fatalf("yy(url=%q, body=%q, ms=%d) = %s, want %s", c.url, c.body, c.unixMilli, got, c.want)
		}
	}
}

// TestEncodeURIComponentVectors编码与 JS encodeURIComponent一致。
//
// 重点覆盖与 url.QueryEscape不同的三个字符类：空格、!*'()、~。
// 用 QueryEscape实现会在这三条上全部失败。
func TestEncodeURIComponentVectors(t *testing.T) {
	cases := []struct{ in, want string }{
		{"https://a.cn/b?c=1&d=2", "https%3A%2F%2Fa.cn%2Fb%3Fc%3D1%26d%3D2"},
		{"a b!*'()~-._", "a%20b!*'()~-._"},
		{"中文", "%E4%B8%AD%E6%96%87"},
		//空格必须是 %20而不是 +（QueryEscape会产出 +）
		{"a b", "a%20b"},
		// ~不该被编码（QueryEscape会编成 %7E）
		{"~", "~"},
	}
	for _, c := range cases {
		if got := encodeURIComponent(c.in); got != c.want {
			t.Fatalf("encodeURIComponent(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestSignatureSaltIsProtocolConstant盐值不得被"优化"成配置项以外的值。
//
// 这条挡的是误改：盐改一个字符，全站请求变401，而日志里只会看到
// "token is required"这类误导性提示。
func TestSignatureSaltIsProtocolConstant(t *testing.T) {
	const want = "I*7Cf%WZ#S&%1RlZJ&C2"
	if signatureSalt != want {
		t.Fatalf("signatureSalt被改动：%q（上游全站会401，除非上游同步换了盐）", signatureSalt)
	}
	if signatureSuffix != "ooui" {
		t.Fatalf("signatureSuffix被改动：%q", signatureSuffix)
	}
}
