// error_policy_log_test.go 锁住「applyErrorPolicy 的每次判罚都留痕」（2.99）。
//
// ── 为什么需要 ──────────────────────────────────────────────
//
// 2.97 排「账号一用就冷却」时，最大的障碍是**日志里什么都没有**：
// 冷却到期自动解除、reason 字段还会被下次写入覆盖，事后完全无从追溯。
// 最终是手动打上游 /keepalive 才拿到 12153 原文 —— 代价极高。
//
// 2.97 只给 ErrSessionDead 一个分支补了日志，其余（429 / 402 / WAF / 404 /
// 11140）仍然静默。2.99 把留痕移到 applyErrorPolicy 入口，一处覆盖全部分支。
//
// 本测试锁的是「覆盖性」而不是某条分支的细节：
// 任一新分类如果没走这个入口（或被绕过），这里就会缺行。
//
// 反向注入可验：把入口那条 log.Printf 注释掉，下面所有用例同时变红。
package server

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"workbuddy2api/internal/upstream"
)

// captureLog 在 fn 执行期间捕获标准 logger 的输出。
//
// log.SetOutput 是全局的，因此这里**不能用 t.Parallel()**，且必须 defer 恢复，
// 否则会污染同包其他用例的输出捕获（handler_test.go 里也有一个捕获点）。
func captureLog(t *testing.T, fn func()) string {
	t.Helper()
	var buf bytes.Buffer
	prevOut := log.Writer()
	prevFlags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	}()
	fn()
	return buf.String()
}

// TestApplyErrorPolicyAlwaysLogs 每种错误分类都必须留下 error_policy 日志行。
//
// 用真实分类枚举而非手写字符串：kind.String() 决定日志里的 kind= 字段，
// 测试跟着枚举走，新增分类后若忘记处理也会在这里体现。
func TestApplyErrorPolicyAlwaysLogs(t *testing.T) {
	kinds := []upstream.ErrKind{
		upstream.ErrHardCredit,
		upstream.ErrSoftRate,
		upstream.ErrSessionDead,
		upstream.ErrNotFound,
		upstream.ErrServer,
		upstream.ErrContentBlocked,
		upstream.ErrBadParams,
		upstream.ErrAccountFault,
		upstream.ErrModelBlocked,
		upstream.ErrWafBlock,
		upstream.ErrPromptTooLong,
		upstream.ErrClient,
	}

	for _, kind := range kinds {
		kind := kind
		t.Run(kind.String(), func(t *testing.T) {
			p := testPoolWith()
			h := NewHandler(Config{Pool: p})

			out := captureLog(t, func() {
				// uid 用一个池里不存在的值：applyErrorPolicy 的 Pool.* 调用对未知 uid
				// 都是安全 no-op（见 pool 各方法），这样测的是「有没有打日志」本身，
				// 不被冷却状态影响。
				h.applyErrorPolicy("uid-log-test", kind, `{"code":1,"msg":"probe"}`, "m1", nil)
			})

			if !strings.Contains(out, "error_policy") {
				t.Fatalf("kind=%s 没有留下 error_policy 日志；实际输出=%q\n"+
					"（冷却/禁用必须可追溯，否则事后只能手动打上游反推）",
					kind.String(), out)
			}
			if !strings.Contains(out, "kind="+kind.String()) {
				t.Errorf("日志里缺 kind=%s，实际=%q", kind.String(), out)
			}
		})
	}
}

// TestApplyErrorPolicySkipsErrNone ErrNone 是防御路径（status>=400 但分类成功），
// 零动作且可能高频，**故意不记**以免刷屏。
//
// 这条同时防止「把判断条件写成恒真」的反向改动：去掉 `kind != ErrNone` 后本用例变红。
func TestApplyErrorPolicySkipsErrNone(t *testing.T) {
	p := testPoolWith()
	h := NewHandler(Config{Pool: p})

	out := captureLog(t, func() {
		h.applyErrorPolicy("uid-log-test", upstream.ErrNone, "", "m1", nil)
	})
	if strings.Contains(out, "error_policy") {
		t.Errorf("ErrNone 不该留 error_policy 日志（零动作高频防御路径），实际=%q", out)
	}
}

// TestApplyErrorPolicyLogsBodySnippet body 摘要要进日志（能看出上游说了什么）。
//
// 但必须是**单行且截断**的：上游 4xx 常是带 \r\n 的 HTML 错误页，直接 %q 会把
// 一行日志撑成几百字符，挤掉后续条目。oneLine 负责压平与截断。
func TestApplyErrorPolicyLogsBodySnippet(t *testing.T) {
	p := testPoolWith()
	h := NewHandler(Config{Pool: p})

	// 真实形态：openresty 的 HTML 错误页（多行、带 \r）
	body := "<html>\r<head><title>401 Authorization Required</title></head>\r<body>openresty</body></html>"

	out := captureLog(t, func() {
		h.applyErrorPolicy("uid-log-test", upstream.ErrClient, body, "m1", nil)
	})

	if !strings.Contains(out, "error_policy") {
		t.Fatalf("缺日志: %q", out)
	}
	if !strings.Contains(out, "401 Authorization Required") {
		t.Errorf("日志里应含 body 摘要（能看出上游说了什么），实际=%q", out)
	}
	// 压平：不得出现真实换行（\r 被替换成空格，不应残留）
	if strings.Contains(out, "\r") {
		t.Errorf("body 摘要必须压成单行（\\r 未清理），实际=%q", out)
	}
}