package server

// session_dead_reason_test.go 锁定 3.12 的「禁用原因带真实错误码」。
//
// ── 用户看到的现象 ────────────────────────────────────────────────────
//
// 面板 /status 里 qoder 账号显示：
//
//	disabled: true
//	disabled_reason: "12153 session dead"
//
// 但 12153 是 **WorkBuddy** 的错误码。qoder 域不产它（grep 全仓确认：
// internal/qoder 下只有 login.go 的注释提到 12153，没有任何产生它的路径）。
// 用户去查 WorkBuddy 文档 → 方向跑偏。
//
// 那次真实错误是 {"code":"105","message":"Login expired"}（HTTP 403）。
//
// ── 修法 ──────────────────────────────────────────────────────────────
//
// applyErrorPolicy 的 ErrSessionDead 分支改为从 body 提取 code，
// 拼成 "<code> <message>" 传给 NoteSessionDeadReason。
// 提取不到 code 时返回 ""，由 pool 回落默认 "12153 session dead"
// —— WorkBuddy 路径文案保持不变。

import (
	"strings"
	"testing"
)

// TestSessionDeadReasonOfQoder105 qoder 的 105 要如实带出来。
func TestSessionDeadReasonOfQoder105(t *testing.T) {
	body := `{"code":"105","message":"Login expired"}`
	got := sessionDeadReasonOf(body)
	if got != "105 Login expired" {
		t.Errorf("应得 %q，实际 %q", "105 Login expired", got)
	}
}

// TestSessionDeadReasonOfNumericCode code 是数字时也要认。
func TestSessionDeadReasonOfNumericCode(t *testing.T) {
	body := `{"code":105,"message":"Login expired"}`
	if got := sessionDeadReasonOf(body); got != "105 Login expired" {
		t.Errorf("数字 code 应同样解析，实际 %q", got)
	}
}

// TestSessionDeadReasonOfMsgField 有的域用 msg 而不是 message。
func TestSessionDeadReasonOfMsgField(t *testing.T) {
	body := `{"code":"12153","msg":"session dead"}`
	if got := sessionDeadReasonOf(body); got != "12153 session dead" {
		t.Errorf("应回落到 msg 字段，实际 %q", got)
	}
}

// TestSessionDeadReasonOfNoMessage 只有 code、没有文案 → "<code> session dead"。
func TestSessionDeadReasonOfNoMessage(t *testing.T) {
	body := `{"code":"11111"}`
	if got := sessionDeadReasonOf(body); got != "11111 session dead" {
		t.Errorf("应得 %q，实际 %q", "11111 session dead", got)
	}
}

// TestSessionDeadReasonOfFallsBackEmpty 取不到 code → 返回空串（让 pool 回落默认）。
//
// 反向保护：不能因为解析失败就编造一个 reason。
func TestSessionDeadReasonOfFallsBackEmpty(t *testing.T) {
	cases := []string{
		``,
		`not json`,
		`{"msg":"no code here"}`,
		`<html>403 Forbidden</html>`,
	}
	for _, body := range cases {
		if got := sessionDeadReasonOf(body); got != "" {
			t.Errorf("sessionDeadReasonOf(%q) 应返回空串（回落默认），实际 %q", body, got)
		}
	}
}

// TestSessionDeadReasonOfSingleLine 多行文案要压成单行，不能污染 /status。
func TestSessionDeadReasonOfSingleLine(t *testing.T) {
	body := `{"code":"105","message":"Login expired\nplease re-login\r\n  now"}`
	got := sessionDeadReasonOf(body)
	if strings.ContainsAny(got, "\r\n") {
		t.Errorf("reason 必须是单行，实际: %q", got)
	}
}
