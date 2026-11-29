package qoder

// errors_403_test.go 锁定 3.12 对「403 多种含义」的细分。
//
// ── 用户报的现象 ──────────────────────────────────────────────────────
//
// 面板显示 wslim（01a144d0）被禁用，reason="12153 session dead"，
// 但同一个号的「余额」按钮能正常读出 credits=846。
//
// ── 为什么能读积分却不能对话 ──────────────────────────────────────────
//
// 两条完全不同的认证路径：
//
//	读积分/签到 → 裸 Authorization: Bearer <AccessToken>，打
//	              /api/v2/quota/usage（普通 REST）
//	对话        → COSY 全套签名（cosy-key / cosy-machinetoken /
//	              cosy-date / DPoP / login-version），打
//	              /algo/api/v2/service/pro/sse/agent_chat_generation
//
// 判死那一刻上游回的是 {"code":"105","message":"Login expired"}（HTTP 403）。
// 105 拒绝的是 COSY 会话层，不是 access_token。
//
// ── 实测它其实能自愈 ─────────────────────────────────────────────────
//
// revive 后连打 6 次对话，全部成功。所以 105 是**偶发**的会话抖动。
// 把它计入 sessionDeadFails、连判 3 次就永久 disabled，等于用偶发抖动
// 换一个号的死刑。
//
// ── 上游 403 的真实语义（github broken-air/qoder2api-skill，
//    references/qoder-protocol.md「网关行为」节）────────────────────
//
//	403 code 10605 → p3(免费)模型排队忙，带 retryAfterSeconds/waitTime
//	403 code 103   → request_id 重复（重放保护），换新 UUID 重试即可
//	403 code 105   → "Login expired"
//
// 三种都不是「凭证死了」。真正的凭证失效仍由 401 表达。

import (
	"net/http"
	"testing"
)

// TestClassifyBody403Code105IsTransient 403 + code 105 不得判 session dead。
//
// 这是用户实际撞到的那一条。判成 ErrSessionDead 就会走 NoteSessionDead →
// 连 3 次 disabled，而实测这个号能自愈。
func TestClassifyBody403Code105IsTransient(t *testing.T) {
	body := `{"code":"105","message":"Login expired"}`
	got := ClassifyBody(http.StatusForbidden, body)
	if got == ErrSessionDead {
		t.Fatalf("403 code=105 不该判 session dead（实测可自愈），实际 %v", got)
	}
	if got != ErrServer {
		t.Errorf("403 code=105 应归 ErrServer（瞬时故障，换号重试不判死），实际 %v", got)
	}
}

// TestClassifyBody403Code10605IsTransient 排队忙（10605）不得判死。
func TestClassifyBody403Code10605IsTransient(t *testing.T) {
	body := `{"code":"10605","message":"busy","retryAfterSeconds":30}`
	if got := ClassifyBody(http.StatusForbidden, body); got == ErrSessionDead {
		t.Fatalf("403 code=10605 是排队忙，不该判 session dead，实际 %v", got)
	}
}

// TestClassifyBody403Code103IsTransient 重放保护（103）不得判死。
func TestClassifyBody403Code103IsTransient(t *testing.T) {
	body := `{"code":"103","message":"duplicate request_id"}`
	if got := ClassifyBody(http.StatusForbidden, body); got == ErrSessionDead {
		t.Fatalf("403 code=103 是重放保护，不该判 session dead，实际 %v", got)
	}
}

// TestClassifyBody403UnknownCodeStillSessionDead 未知 code 的 403 仍判 session dead。
//
// 反向保护：不能因为细分就放松对真正凭证失效的判罚。
func TestClassifyBody403UnknownCodeStillSessionDead(t *testing.T) {
	body := `{"code":"99999","message":"forbidden"}`
	if got := ClassifyBody(http.StatusForbidden, body); got != ErrSessionDead {
		t.Errorf("未知 code 的 403 仍应判 session dead，实际 %v", got)
	}
	// 连 code 都没有的 403 也一样
	if got := ClassifyBody(http.StatusForbidden, `forbidden`); got != ErrSessionDead {
		t.Errorf("无 code 的 403 仍应判 session dead，实际 %v", got)
	}
}

// TestClassifyBody401StillSessionDead 401 一律 session dead（真凭证失效）。
func TestClassifyBody401StillSessionDead(t *testing.T) {
	if got := ClassifyBody(http.StatusUnauthorized, `{"code":"105"}`); got != ErrSessionDead {
		t.Errorf("401 应判 session dead（105 细分只针对 403），实际 %v", got)
	}
}

// TestQoderCodeParsesBothShapes code 可能是字符串或数字，两种都要认。
func TestQoderCodeParsesBothShapes(t *testing.T) {
	cases := []struct {
		body string
		want string
	}{
		{`{"code":"105","message":"x"}`, "105"},
		{`{"code":105,"message":"x"}`, "105"},
		{`{"code": 105 }`, "105"},
		{`{"msg":"no code"}`, ""},
		{`not json`, ""},
		{``, ""},
	}
	for _, c := range cases {
		if got := qoderCode(c.body); got != c.want {
			t.Errorf("qoderCode(%q) = %q want %q", c.body, got, c.want)
		}
	}
}
