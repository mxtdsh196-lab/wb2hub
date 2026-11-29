package logfmt

import "testing"

func TestMaskPhone(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"13812345678", "138*******8"}, // 11 位：首 3 + 7 个 '*' + 尾 1
		{"1381234", "138***4"},          // 7 位：首 3 + 3 个 '*' + 尾 1
		{"1381", "1381"[:3] + "" + "1"}, // 长度 4：n-4=0，只保留首 3 尾 1
		{"138", "***"},                  // <4 位：整体打码
		{"1", "*"},
		{"", "-"},
		{"  13812345678  ", "138*******8"}, // 先 TrimSpace
	}
	for _, c := range cases {
		if got := MaskPhone(c.in); got != c.want {
			t.Errorf("MaskPhone(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestMaskPhoneKeepsLength 打码后长度必须与原号一致（中间用 '*' 填充）。
func TestMaskPhoneKeepsLength(t *testing.T) {
	for _, s := range []string{"13812345678", "18600000000", "1991234"} {
		got := MaskPhone(s)
		if len(got) != len(s) {
			t.Errorf("MaskPhone(%q) len = %d, want %d", s, len(got), len(s))
		}
	}
}

// TestMaskPhoneHidesMiddleDigits 中间数字必须全部被隐去——
// 防止实现退化成"只打码部分数字"仍让测试通过。
func TestMaskPhoneHidesMiddleDigits(t *testing.T) {
	const in = "13812345678"
	got := MaskPhone(in)
	// 去掉首 3 尾 1 后，剩余字符必须全是 '*'。
	mid := got[3 : len(got)-1]
	for i := 0; i < len(mid); i++ {
		if mid[i] != '*' {
			t.Fatalf("MaskPhone(%q) = %q: middle contains non-mask byte %q", in, got, mid[i])
		}
	}
	if got[0:3] != "138" || got[len(got)-1] != '8' {
		t.Fatalf("MaskPhone(%q) = %q: head/tail not preserved", in, got)
	}
}
