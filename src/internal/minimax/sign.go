package minimax

// sign.go请求签名。
//
//上游要三个头，缺一个就是**空 body的401**（与「token失效」不可区分）：
//
//	x-timestamp = unix秒
//	x-signature = MD5(unix秒 + salt + body)
//	yy = MD5(encodeURIComponent(签名URL) + "_" + body + MD5(str(毫秒)) + "ooui")
//
//★两个容易搞错的地方：
//
//1. **yy绑定完整 URL（含 query）**，所以 query的参数顺序也是协议的一部分。
//本包用字面量数组拼 query，不用 url.Values——后者按键排序会改变摘要。
//
//2. **x-signature与 yy用不同的 body来源**：x-signature用实际要发的 body；
// yy在签到接口上要用「含 op_ticket=undefined的 URL」+同一个 body。
//两条串不同，但 body相同——把 URL和 body分开传就是为了这个。

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// md5Hex小写32位十六进制 MD5。
func md5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

// XSignature计算 x-signature头：MD5(unix秒 + salt + body)。
//
// note：与 URL无关，只覆盖时间戳、盐与请求体。GET请求的 body传空串。
func XSignature(ts time.Time, body string) string {
	return md5Hex(strconv.FormatInt(ts.Unix(), 10) + signatureSalt + body)
}

// YY计算 yy头：MD5(encodeURIComponent(url) + "_" + body + MD5(ms) + "ooui")。
//
// url必须是**实际签名用的那条**：签到接口要求它比真实请求多一个
// op_ticket=undefined（见 SigninQuery），其余接口两者相同。
func YY(url, body string, ts time.Time) string {
	ms := strconv.FormatInt(ts.UnixMilli(), 10)
	return md5Hex(encodeURIComponent(url) + "_" + body + md5Hex(ms) + signatureSuffix)
}

// encodeURIComponent对齐 JavaScript的 encodeURIComponent。
//
// **不能用 url.QueryEscape**：后者把空格编码成 "+"、对 !*'()与 ~的处理也与
// JS相反。摘要差一个字节上游就拒，而这个差异在 URL里看不出来。
//
// 保留字符集（不编码）：A-Z a-z0-9 - _ . ! * ' ( ) ~
// 其余（含非 ASCII的每个 UTF-8字节）逐个 %XX，十六进制大写。
func encodeURIComponent(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z',
			c >= 'a' && c <= 'z',
			c >= '0' && c <= '9',
			c == '-', c == '_', c == '.', c == '!',
			c == '*', c == '\'', c == '(', c == ')', c == '~':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
