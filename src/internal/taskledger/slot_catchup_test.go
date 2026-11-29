package taskledger

import (
	"testing"
	"time"
)

// cstSlot 构造一个 **CST** 时刻。
//
// ★必须用 cstZone 而不是 time.Local：ledger 的 day() 内部用
// `t.In(cstZone).Format("2006-01-02")` 取自然日。若测试用本地时区
// （机器可能是 UTC 或别的），同一天会被判成不同日，测试假红/假绿。
func cstSlot(y int, m time.Month, d, h int) time.Time {
	return time.Date(y, m, d, h, 0, 0, 0, cstZone)
}

// TestSlotMissedSameDayLaterSlot 今天跑过早槽位，晚槽位仍必须补。
//
// ★3.35 修的真实 bug：签到默认 [9,21] 两个槽位。9 点签过之后白天关机，
// 22 点开机时，旧实现只看「今天有没有记录」→ 认为已跑过 → 21 点永久丢失。
// 用户实际反馈：「晚上打开没签到过，不会自动补签」。
//
// 这条测试是那个 bug 的回归锚：只要有人把判断改回「看日期不看小时」，它就红。
func TestSlotMissedSameDayLaterSlot(t *testing.T) {
	s := New("")
	// 今天 9 点跑过
	s.MarkSlot("checkin", cstSlot(2026, 11, 12, 9), 9)

	// 22 点开机，检查 21 点槽位
	now := cstSlot(2026, 11, 12, 22)
	if !s.SlotMissed("checkin", now, 21) {
		t.Fatal("9点已签、21点槽位未跑过，22点开机时必须补跑 —— 否则当天漏签一次")
	}
}

// TestSlotMissedSameDayEarlierSlot 今天跑过晚槽位，早槽位不该重复补。
//
// 反向守卫：不能为了修上一条就把「防重复」丢了。
func TestSlotMissedSameDayEarlierSlot(t *testing.T) {
	s := New("")
	s.MarkSlot("checkin", cstSlot(2026, 11, 12, 21), 21)

	now := cstSlot(2026, 11, 12, 23)
	if s.SlotMissed("checkin", now, 9) {
		t.Fatal("21点已跑过，9点槽位不该再补（会重复打上游）")
	}
}

// TestSlotMissedSameSlotNoRepeat 同一个槽位绝不重复补。
func TestSlotMissedSameSlotNoRepeat(t *testing.T) {
	s := New("")
	s.MarkSlot("checkin", cstSlot(2026, 11, 12, 21), 21)

	now := cstSlot(2026, 11, 12, 21)
	if s.SlotMissed("checkin", now, 21) {
		t.Fatal("同一槽位已跑过，不能再补")
	}
}

// TestSlotMissedYesterday 昨天跑过，今天槽位已过 → 补。
func TestSlotMissedYesterday(t *testing.T) {
	s := New("")
	s.MarkSlot("checkin", cstSlot(2026, 11, 11, 21), 21)

	now := cstSlot(2026, 11, 12, 10)
	if !s.SlotMissed("checkin", now, 9) {
		t.Fatal("昨天跑过、今天9点已过，应补跑")
	}
}

// TestSlotMissedTodaySlotNotYet 今天槽位还没到 → 不补（等正常排程）。
func TestSlotMissedTodaySlotNotYet(t *testing.T) {
	s := New("")
	s.MarkSlot("checkin", cstSlot(2026, 11, 12, 9), 9)

	now := cstSlot(2026, 11, 12, 12)
	if s.SlotMissed("checkin", now, 21) {
		t.Fatal("21点还没到，不该提前补跑")
	}
}

// TestSlotMissedCorruptHour 小时段损坏 → 不补（宁可不跑也不能重复触发）。
func TestSlotMissedCorruptHour(t *testing.T) {
	s := New("")
	s.MarkSlot("checkin", cstSlot(2026, 11, 12, 9), 9) // 先建好 map
	s.mu.Lock()
	s.lastSlot["checkin"] = "2026-11-12|abc" // 再写坏
	s.mu.Unlock()

	now := cstSlot(2026, 11, 12, 22)
	if s.SlotMissed("checkin", now, 21) {
		t.Fatal("小时段损坏时应保守返回 false，避免重复触发")
	}
}

// TestSlotMissedFirstRun 首次运行（无任何记录）不补历史。
func TestSlotMissedFirstRun(t *testing.T) {
	s := New("")
	now := cstSlot(2026, 11, 12, 22)
	if s.SlotMissed("checkin", now, 21) {
		t.Fatal("首次运行不应补跑，否则升级后会突然补一堆历史任务")
	}
}