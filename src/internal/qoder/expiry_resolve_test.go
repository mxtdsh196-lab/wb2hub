// expiry_resolve_test.go 锁住上游过期时间的两种形态归一化（3.00）。
//
// ── 这个 bug 的真实形态 ────────────────────────────────────
//
// 实测现有 6 个 qoder 账号落盘的 `qoder.expires_at` **全是 2026**（年份数字）。
// 链路上有两处写 ExpiresAt：
//
//	登录  login.go  → NormalizeExpire(...) 之后**有**相对秒换算
//	刷新  login.go  → NormalizeExpire(...) **没有**换算，且字段列表不含 expires_in
//
// 于是签到前那次 Refresh（qoder_checkin.go:50/:185 会调）把 2026 原样写回，
// 覆盖登录时算对的值 —— 这就是"改了登录、漏了刷新"的典型。
//
// 2.98 加 qoder 对话续期时，我在 server 层用 qoderExpiryUsable 做了防御
// （区间外不按时间续期）。那是**防御**，不是修复。3.00 修的是源头。
//
// 本测试锁 resolveExpiry 本身，两处调用点共用它，所以测一处即覆盖两条路径。
package qoder

import (
	"testing"
	"time"
)

func TestResolveExpiryForms(t *testing.T) {
	now := time.Now().Unix()

	// 相对秒的上界：100 年。用来断言"算出来的值落在合理未来"，而不是钉死具体秒。
	const hugeSlack = int64(100 * 365 * 24 * 3600)

	cases := []struct {
		name     string
		doc      map[string]any
		fallback int64
		// check 返回错误描述；nil 表示符合预期。
		check func(got int64) string
		why   string
	}{
		{
			name: "绝对秒：原样采用",
			doc:  map[string]any{"expires_at": float64(1792158056)},
			check: func(got int64) string {
				if got != 1792158056 {
					return "应原样保留绝对秒"
				}
				return ""
			},
			why: "> 1e9 才是可信的 Unix 秒",
		},
		{
			name: "相对秒 expires_in=2026：换算成 now+2026",
			doc:  map[string]any{"expires_in": float64(2026)},
			check: func(got int64) string {
				if got < now+2020 || got > now+2032 {
					return "应换算成 now+2026 附近"
				}
				return ""
			},
			why: "这是实测值 —— 上游确实会回 expires_in=2026（约 33 分钟）",
		},
		{
			name: "★ expires_at 里给了年份数字 2026：按相对秒处理，不能原样落盘",
			doc:  map[string]any{"expires_at": float64(2026)},
			check: func(got int64) string {
				if got == 2026 {
					return "原样返回 2026 —— 正是被写坏的那个值"
				}
				if got < now || got > now+hugeSlack {
					return "应换算成 future 附近"
				}
				return ""
			},
			why: "上游字段错用时，原样保留会让每个请求都判过期 → 反重放风暴",
		},
		{
			name: "毫秒时间戳：归一化成秒",
			doc:  map[string]any{"expires_at": float64(1792158056000)},
			check: func(got int64) string {
				if got != 1792158056 {
					return "毫秒应除以 1000"
				}
				return ""
			},
			why: "NormalizeExpire 的既有职责，不能被新逻辑破坏",
		},
		{
			name:     "两者都没有：保留旧值",
			doc:      map[string]any{},
			fallback: 1792158056,
			check: func(got int64) string {
				if got != 1792158056 {
					return "没给值时必须保留旧值，不能写 0"
				}
				return ""
			},
			why: "写 0 会让 NeedsRefresh 恒真、每个请求都刷新",
		},
		{
			name:     "两者都是 0：保留旧值",
			doc:      map[string]any{"expires_at": float64(0), "expires_in": float64(0)},
			fallback: 1792158056,
			check: func(got int64) string {
				if got != 1792158056 {
					return "0 值视为未给出，应保留旧值"
				}
				return ""
			},
			why: "同上",
		},
		{
			name:     "字符串形态也认",
			doc:      map[string]any{"expires_in": "3600"},
			fallback: 0,
			check: func(got int64) string {
				if got < now+3500 || got > now+3700 {
					return "字符串相对秒应同样换算"
				}
				return ""
			},
			why: "firstInt 支持字符串解析，别在归一化里丢掉这个能力",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := resolveExpiry(c.doc, c.fallback)
			if msg := c.check(got); msg != "" {
				t.Fatalf("resolveExpiry(%v, fallback=%d) = %d：%s（%s）",
					c.doc, c.fallback, got, msg, c.why)
			}
		})
	}
}

// TestResolveExpiryNeverReturnsYearLike 单独锁一条硬性质：
// 返回值绝不会是"像年份的小整数"。
//
// 这是最容易被回归破坏的一条 —— 现有账号盘的脏值就是 2026，任何实现只要
// 在某个分支原样透传小整数，就会把 bug 带回来。
func TestResolveExpiryNeverReturnsYearLike(t *testing.T) {
	// 枚举一批可能被上游当成 expires_at 给出的"怪值"
	for _, v := range []float64{1, 60, 2026, 3600, 86400, 999999} {
		got := resolveExpiry(map[string]any{"expires_at": v}, 0)
		if got > 0 && got < 1_000_000_000 {
			t.Errorf("resolveExpiry(expires_at=%v) = %d —— 小于 1e9 的值不可能是真实 Unix 秒，必须按相对秒换算或返回 0", v, got)
		}
	}
}