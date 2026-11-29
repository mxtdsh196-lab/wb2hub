// session_dead_bare401_test.go 锚定「401 无业务信封 → session_dead」（2.97）。
//
// ── 为什么必须有这条测试 ────────────────────────────────────
//
// 这是「账号一用就冷却」的回归护栏。改动前，中间层（openresty/APISIX）返回的
// HTML 401 不命中 sessionDeadRule（它只认字面 "12153" / "Offline user session
// not found"），一路落进 Classify 末尾的 `status >= 400` → ErrClient →
// NoteFailures 连败降权 → 面板显示**黄色「冷却 N秒」**，而 reason 只是一个
// 笼统的 "consecutive failures"，看不出账号凭证已死。
//
// 降权到期账号回池 → 又拿死 token 撞 401 → 再降权，无限循环。账号有 credits、
// 有几千 success_count、ExpiresAt 还在一个月后 —— 面板看着完全健康。
//
// 这条测试锁两件事：
//  1. 无信封 401 必须是 session_dead（走连续计数判死，有明确 reason）；
//  2. 带信封 401 仍保持 ErrClient（业务层具体答复，语义未必是凭证死）。
//
// 第 2 点同样重要：反向注入「把 isBareUnauthorized 改成无条件 true」时，
// 带信封的 401 会一起变成 session_dead，本测试必须变红。
package upstream

import (
	"testing"
)

func TestClassifyBare401IsSessionDead(t *testing.T) {
	// 真实抓到的上游应答：死 token 撞 openresty 鉴权层。
	openrestyHTML := "<html>\r<head><title>401 Authorization Required</title></head>\r" +
		"<body>\r<center><h1>401 Authorization Required</h1></center>\r" +
		"<hr><center>openresty</center>\r</body>\r</html>"

	cases := []struct {
		name   string
		status int
		body   string
		want   ErrKind
		why    string
	}{
		{
			name:   "openresty HTML 401",
			status: 401,
			body:   openrestyHTML,
			want:   ErrSessionDead,
			why:    "中间层鉴权拒绝 = 凭证已失效，必须走判死计数而不是静默降权",
		},
		{
			name:   "空 body 的 401",
			status: 401,
			body:   "",
			want:   ErrSessionDead,
			why:    "无信封即无业务语义，401 状态码本身已说明认证失败",
		},
		{
			name:   "nginx 风格纯文本 401",
			status: 401,
			body:   "401 Authorization Required",
			want:   ErrSessionDead,
			why:    "同上，不含 code:/msg: 信封",
		},
		{
			name:   "带业务信封的 401 保持 ErrClient",
			status: 401,
			body:   `{"code":9999,"msg":"bad token"}`,
			want:   ErrClient,
			why:    "业务层具体答复，语义未必是凭证死（权限/租户/签名），不升级为判死",
		},
		{
			name:   "带信封且含 12153 仍是 session_dead",
			status: 401,
			body:   `{"code":12153,"msg":"Offline user session not found"}`,
			want:   ErrSessionDead,
			why:    "原有 sessionDeadRule 的确定性指纹，不受新判据影响",
		},
		{
			name:   "403 无信封不属于本判据",
			status: 403,
			body:   openrestyHTML,
			want:   ErrWafBlock,
			why:    "403 是 WAF 语义，不该被 401 判据吞掉（判据只看 401）",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Classify(c.status, c.body)
			if got != c.want {
				t.Fatalf("Classify(%d, %q) = %s, want %s（%s）",
					c.status, c.body, got.String(), c.want.String(), c.why)
			}
		})
	}
}

// TestBareUnauthorizedOnlyMatches401 单独锁 isBareUnauthorized 的边界。
//
// 独立于 Classify 的原因：Classify 里 401 判据排在多处之后，若上游未来插进
// 新的前置规则，本函数的行为会被掩盖。这里直接测它自己的输入输出。
func TestBareUnauthorizedOnlyMatches401(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"401 无信封", 401, "<html>openresty</html>", true},
		{"401 空体", 401, "", true},
		{"401 有 code 信封", 401, `{"code":12153,"msg":"x"}`, false},
		{"401 有 msg 信封", 401, `{"msg":"x"}`, false},
		{"403 无信封", 403, "<html>openresty</html>", false},
		{"400 无信封", 400, "bad request", false},
		{"200 无信封", 200, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := isBareUnauthorized(c.status, c.body); got != c.want {
				t.Fatalf("isBareUnauthorized(%d, %q) = %v, want %v", c.status, c.body, got, c.want)
			}
		})
	}
}
