package taskledger

import (
	"testing"
	"time"
)

// TestSlotMissedOnCrossDay 锁住 3.36 的跨天补跑判据。
//
// 真实场景（用户实测）：12-02 21:00 槽位时 App 不在线，12-03 01:19 才开机。
// 此刻 runCatchUp 遍历「今天」的槽位（9/21）全都还没到 → 原实现 best<0 直接
// continue，昨晚 21:00 那档永久丢失。所以需要能按「昨天」这个基准日去问。
func TestSlotMissedOnCrossDay(t *testing.T) {
	cases := []struct {
		name     string
		markAt   time.Time // 写进台账的槽位
		markHour int
		target   time.Time // 要检查的那一天
		hour     int
		now      time.Time
		want     bool
	}{
		{
			name: "昨天21点漏了（记录停在前天21点）→ 补",
			// 12-01 21:00 跑过；12-02 21:00 没跑；12-03 01:19 开机
			markAt: cst(2026, 12, 1, 21), markHour: 21,
			target: cst(2026, 12, 2, 0), hour: 21,
			now: cst(2026, 12, 3, 1),
			want: true,
		},
		{
			name: "昨天21点已跑过 → 不补",
			markAt: cst(2026, 12, 2, 21), markHour: 21,
			target: cst(2026, 12, 2, 0), hour: 21,
			now:  cst(2026, 12, 3, 1),
			want: false,
		},
		{
			name: "昨天只跑了9点、21点漏了 → 补",
			markAt: cst(2026, 12, 2, 9), markHour: 9,
			target: cst(2026, 12, 2, 0), hour: 21,
			now:  cst(2026, 12, 3, 1),
			want: true,
		},
		{
			name: "记录比目标日更晚 → 不补（防重复）",
			markAt: cst(2026, 12, 3, 9), markHour: 9,
			target: cst(2026, 12, 2, 0), hour: 21,
			now:  cst(2026, 12, 3, 10),
			want: false,
		},
		{
			name: "目标槽位还没到点 → 不补（提前跑无意义）",
			// 12-02 的 21:00 尚未发生就想去补？不可能，但守住边界
			markAt: cst(2026, 12, 1, 21), markHour: 21,
			target: cst(2026, 12, 2, 0), hour: 21,
			now:  cst(2026, 12, 2, 10), // 12-02 10:00，21点还没到
			want: false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := New("")
			s.MarkSlot("checkin", c.markAt, c.markHour)
			got := s.SlotMissedOn("checkin", c.target, c.now, c.hour)
			if got != c.want {
				t.Fatalf("SlotMissedOn(target=%s hour=%d, now=%s) = %v, want %v",
					day(c.target), c.hour, day(c.now), got, c.want)
			}
		})
	}
}

// TestSlotMissedOnNeverOnFirstRun 首次部署不补历史（与 SlotMissed 同边界）。
func TestSlotMissedOnNeverOnFirstRun(t *testing.T) {
	s := New("")
	if s.SlotMissedOn("checkin", cst(2026, 12, 2, 0), cst(2026, 12, 3, 1), 21) {
		t.Fatal("首次运行（无记录）不应补跑 —— 升级后会突然冒出一次签到")
	}
}

// TestSlotMissedOnTZ 设备时区不是 +8 时，判据必须仍按 CST 自然日算。
//
// 原实现用 now.Year/Month/Day（now 自己的时区）去配合 cstZone 构造槽位，
// 在 UTC 设备上会构造出「昨天 21:00+08」却按「今天」比，跨天判断整体偏移一天。
func TestSlotMissedOnTZ(t *testing.T) {
	s := New("")
	s.MarkSlot("checkin", cst(2026, 12, 1, 21), 21) // 12-01 21:00 CST

	// 同一时刻的 UTC 表示：12-02 17:19Z 之后 = 12-03 01:19 CST
	utc := time.Date(2026, 12, 2, 17, 19, 0, 0, time.UTC)
	if !s.SlotMissedOn("checkin", cst(2026, 12, 2, 0), utc, 21) {
		t.Fatal("UTC 表示下也应判定 12-02 21:00 CST 槽位漏了（时区折算必须走 cstZone）")
	}
}
