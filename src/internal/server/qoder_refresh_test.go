// qoder_refresh_test.go 锁住 qoder 对话路径续期的判据（2.97）。
//
// ── 这里锁的不是"会不会刷新"，而是"什么时候**不能**刷新" ──────────
//
// 上游 refresh 会轮换 refresh_token，反复无谓刷新本身就是风险（反重放）。
// 而 qoder 的 `Credential.ExpiresAt` 目前是**脏的**：现有 6 个账号落盘的
// 全是 `expires_at: 2026`（login.go 把上游 `expires_in=2026` 秒当成绝对
// 时间戳）。如果用 `Credential.Expired(margin)` 直接判，2026 恒小于当前
// 时间 → **每个请求都去刷新** → 每次消费一条 RT → 自己制造反重放风暴。
//
// 所以 qoderNeedsRefresh 必须做到：
//   - 脏值（2026）→ 判定为"不可信"，**不按时间续期**（等真 401 reactive）；
//   - 0 / 负数 → 同上（上游没给）；
//   - 无 refresh_token → 不续（旧凭证，只能人工重登）；
//   - 可信且临近 → 续；
//   - 可信但还早 → 不续。
//
// 反向注入可验：把 qoderExpiryUsable 改成恒 true，第一条用例（2026 脏值）
// 会精确变红 —— 那正是"全盘盲信脏字段"的写法。
package server

import (
	"testing"
	"time"

	"workbuddy2api/internal/qoder"
)

func TestQoderNeedsRefreshRejectsDirtyExpiry(t *testing.T) {
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)

	// 真实实测值：现有 6 个 qoder 账号落盘的 expires_at 全都是 2026。
	dirty := qoder.Credential{
		AccessToken:  "dt-x",
		RefreshToken: "drt-y",
		ExpiresAt:    2026,
	}
	if qoderNeedsRefresh(dirty, now) {
		t.Fatalf("expires_at=2026 是脏值（年份数字，来自 expires_in 误存），" +
			"绝不能据此判定过期 —— 否则每个请求都会刷一次、消费掉 RT")
	}
}

func TestQoderNeedsRefreshBoundaries(t *testing.T) {
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	good := now.Unix() + 86400 // 一天后

	cases := []struct {
		name string
		cred qoder.Credential
		want bool
		why  string
	}{
		{
			name: "无 refresh_token 不续",
			cred: qoder.Credential{AccessToken: "a", ExpiresAt: now.Unix() - 10},
			want: false,
			why:  "没有可换的材料，只能等人工重登（旧凭证）",
		},
		{
			name: "ExpiresAt=0 不续",
			cred: qoder.Credential{AccessToken: "a", RefreshToken: "r", ExpiresAt: 0},
			want: false,
			why:  "上游没给过期时间，编一个时刻会导致过早或过晚续期",
		},
		{
			name: "ExpiresAt 负数不续",
			cred: qoder.Credential{AccessToken: "a", RefreshToken: "r", ExpiresAt: -1},
			want: false,
			why:  "同 0，且负值更明显是脏数据",
		},
		{
			name: "可信且还早不续",
			cred: qoder.Credential{AccessToken: "a", RefreshToken: "r", ExpiresAt: good},
			want: false,
			why:  "一天后才到期，白刷一次会平白消费一条 RT",
		},
		{
			name: "可信且已过期 → 续",
			cred: qoder.Credential{AccessToken: "a", RefreshToken: "r", ExpiresAt: now.Unix() - 60},
			want: true,
			why:  "已过期必须续，这是补上对话路径续期的核心目的",
		},
		{
			name: "可信且落在 margin 内 → 续",
			cred: qoder.Credential{
				AccessToken:  "a",
				RefreshToken: "r",
				ExpiresAt:    now.Unix() + int64(qoderRefreshMargin.Seconds()) - 1,
			},
			want: true,
			why:  "margin 内提前续，避免'发出去正好过期'",
		},
		{
			name: "可信且刚出 margin → 不续",
			cred: qoder.Credential{
				AccessToken:  "a",
				RefreshToken: "r",
				ExpiresAt:    now.Unix() + int64(qoderRefreshMargin.Seconds()) + 2,
			},
			want: false,
			why:  "margin 边界外不该触发",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := qoderNeedsRefresh(c.cred, now); got != c.want {
				t.Fatalf("qoderNeedsRefresh = %v, want %v（%s）", got, c.want, c.why)
			}
		})
	}
}

// TestQoderExpiryUsable 单独锁"可信区间"判据。
//
// 2020-01-01 之前的一切都当脏值：qoder 是 2026 年才有的服务，任何早于
// 2020 的"过期时间"都不可能是真实时间戳，只可能是字段错位。
func TestQoderExpiryUsable(t *testing.T) {
	cases := []struct {
		exp  int64
		want bool
		why  string
	}{
		{2026, false, "年份数字（现有账号实测值）"},
		{0, false, "未给出"},
		{-5, false, "负数"},
		{1577836799, false, "2019-12-31 23:59:59，早于下界"},
		{1577836800, true, "2020-01-01 00:00:00，恰好下界"},
		{1792158056, true, "2026-10 的真实 Unix 秒（现有顶层 auth.expiresAt 就是这个量级）"},
		{4102444800, false, "2100-01-01，恰好上界（不含）"},
		{9999999999, false, "明显是占位符，会让 NeedsRefresh 永假、token 真过期也不刷"},
	}
	for _, c := range cases {
		if got := qoderExpiryUsable(c.exp); got != c.want {
			t.Errorf("qoderExpiryUsable(%d) = %v, want %v（%s）", c.exp, got, c.want, c.why)
		}
	}
}