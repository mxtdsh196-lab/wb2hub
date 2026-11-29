// trae_refresh_test.go Trae access 续期判断（2.96）。
//
// 背景：Trae 的 access JWT 有硬过期，过期后上游 401 + code=1001。
// 2.95 及以前登录时只把 JWT 落盘，RefreshToken/ExpiresAt 被丢掉，
// 导致 JWT 一到期账号必然报废，只能人工重登。
//
// 这个文件锁的是「什么时候该续、什么时候不该续」—— 判断错了比不续更糟：
//   · 该续不续 → 打一次必然 401 的请求，用户看到失败；
//   · 不该续却续 → 白白轮换 RefreshToken，还可能因并发把凭证搞坏。
package server

import (
	"testing"
	"time"

	"workbuddy2api/internal/trae"
)

func TestTraeNeedsRefresh(t *testing.T) {
	now := time.Unix(1_800_000_000, 0) // 固定时刻，避免依赖真实时钟

	cases := []struct {
		name string
		cred trae.Cred
		want bool
		why  string
	}{
		{
			name: "还没到期",
			cred: trae.Cred{RefreshToken: "r", ExpiresAt: now.Unix() + 3600},
			want: false,
			why:  "离到期还有 1 小时，不该续",
		},
		{
			name: "进入 5 分钟余量",
			cred: trae.Cred{RefreshToken: "r", ExpiresAt: now.Unix() + 60},
			want: true,
			why:  "只剩 60 秒，必须提前续",
		},
		{
			name: "已过期",
			cred: trae.Cred{RefreshToken: "r", ExpiresAt: now.Unix() - 3600},
			want: true,
			why:  "已过期，要续",
		},
		{
			name: "边界：正好 5 分钟",
			cred: trae.Cred{RefreshToken: "r", ExpiresAt: now.Unix() + 300},
			want: true,
			why:  ">= 余量即续（含边界）",
		},
		{
			name: "边界：5 分钟 + 1 秒",
			cred: trae.Cred{RefreshToken: "r", ExpiresAt: now.Unix() + 301},
			want: false,
			why:  "刚出余量，先不续",
		},
		{
			name: "没有 RefreshToken（旧凭证）",
			cred: trae.Cred{ExpiresAt: now.Unix() - 3600},
			want: false,
			why:  "没凭证可换，续了也是白跑；交给 reactive 路径报错",
		},
		{
			name: "ExpiresAt 为 0（旧凭证）",
			cred: trae.Cred{RefreshToken: "r"},
			want: false,
			why:  "不知道何时到期，编一个时刻会导致误续",
		},
		{
			name: "两者都缺（纯旧凭证）",
			cred: trae.Cred{},
			want: false,
			why:  "只能重新登录",
		},
		{
			name: "RefreshToken 只有空白",
			cred: trae.Cred{RefreshToken: "   ", ExpiresAt: now.Unix() - 1},
			want: false,
			why:  "空白视为没有，TrimSpace 判定",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := traeNeedsRefresh(c.cred, now)
			if got != c.want {
				t.Errorf("traeNeedsRefresh = %v, want %v（%s）", got, c.want, c.why)
			}
		})
	}
}

// TestTraeRefreshMarginIsFiveMinutes 锁定余量常量。
//
// 单独断言这个常量：它同时决定「用户会不会看到 401」和「续期频率」。
// 有人把它改成 0（等于完全靠 reactive）或改成很大（频繁续期）时，
// 上面那些用例可能仍然通过，但行为已经偏离设计意图。
func TestTraeRefreshMarginIsFiveMinutes(t *testing.T) {
	if traeRefreshMargin != 5*time.Minute {
		t.Fatalf("traeRefreshMargin = %v, want 5m", traeRefreshMargin)
	}
}

// TestShortUID 日志用的 UID 截断。
//
// 完整 UID 是账号标识（14~16 位数字），日志里打全量没必要，
// 但截断不能越界 —— len 不足 8 时直接返回原值。
func TestShortUID(t *testing.T) {
	cases := map[string]string{
		"1430929870964698": "14309298",
		"12345678":         "12345678", // 正好 8 位
		"abc":              "abc",      // 短于 8
		"":                 "",
	}
	for in, want := range cases {
		if got := shortUID(in); got != want {
			t.Errorf("shortUID(%q) = %q, want %q", in, got, want)
		}
	}
}