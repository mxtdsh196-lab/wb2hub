package taskledger

import (
	"path/filepath"
	"testing"
	"time"
)

// cst 构造一个 CST（+8）时刻，便于与 day() 同口径。
func cst(y int, m time.Month, d, h int) time.Time {
	return time.Date(y, m, d, h, 0, 0, 0, cstZone)
}

// TestSlotMissedNeverOnFirstRun 锁住「首次部署不补跑」。
//
// 这条**必须有**：台账里没有任何记录时若判定为"错过"，全新部署（或刚升到
// 本功能的用户）会在任意时刻突然补跑一次历史槽位 —— 用户看到的是
// 「莫名其妙的签到」，而且是在他刚打开 App 的瞬间。
func TestSlotMissedNeverOnFirstRun(t *testing.T) {
	s := New("") // 纯内存，无历史
	now := cst(2026, 10, 6, 10)
	if s.SlotMissed("checkin", now, 0) {
		t.Fatal("首次运行（无任何记录）不应判定为错过 —— 会在升级后突然补跑历史任务")
	}
}

// TestSlotMissedWhenYesterdayRecorded 主锚点：昨天有记录、今天该小时已过 → 应补。
//
// 这正是用户报的场景「错过 8 点才开 App」：进程在槽位时刻不在线，
// 台账里还是昨天的记录。
func TestSlotMissedWhenYesterdayRecorded(t *testing.T) {
	s := New("")
	yesterday := cst(2026, 10, 5, 0)
	s.MarkSlot("checkin", yesterday, 0) // 昨天 0 点跑过

	now := cst(2026, 10, 6, 10) // 今天 10 点，0 点槽位已过
	if !s.SlotMissed("checkin", now, 0) {
		t.Fatal("昨天有记录 + 今天槽位已过 → 必须判定为错过（补跑的核心场景）")
	}
}

// TestSlotMissedFalseWhenTodayRecorded 今天已有记录（同一小时）→ 不补。
func TestSlotMissedFalseWhenTodayRecorded(t *testing.T) {
	s := New("")
	s.MarkSlot("checkin", cst(2026, 10, 6, 0), 0)

	now := cst(2026, 10, 6, 10)
	if s.SlotMissed("checkin", now, 0) {
		t.Fatal("今天该槽位已跑过，不应重复补跑")
	}
}

// TestSlotMissedFalseWhenTodayRecordedOtherHour 今天跑过**更晚的小时** → 不补。
//
// ★3.35 修正了本测试的语义，但结论恰好不变 —— 需说清区别：
//
//	旧语义：「今天有记录就算跑过」→ 9点签过之后 21点不补（**这是 bug**）
//	新语义：「槽位小时 >= 目标小时才算跑过」→ 21点跑过则 0点不补
//
// 本测试用的是「21 点跑过 → 检查 0 点」，两种语义下都返回 false，
// 所以它一直绿着、**从未发现过那个 bug**。这也说明：光靠这条旧测试
// 覆盖不到「9 点跑过 → 21 点该补」的场景，必须新增
// TestSlotMissedSameDayLaterSlot 才有回归保护。
func TestSlotMissedFalseWhenTodayRecordedOtherHour(t *testing.T) {
	s := New("")
	s.MarkSlot("checkin", cst(2026, 10, 6, 21), 21) // 今晚 21 点跑过

	now := cst(2026, 10, 6, 23)
	if s.SlotMissed("checkin", now, 0) {
		t.Fatal("21点已跑过，0点槽位不该补（会重复打上游）")
	}
}

// TestSlotMissedTrueWhenSlotEqualsNow 锁住边界：槽位时刻**恰好等于 now** 时算「已过」。
//
// 这个边界是刻意选的（实现用 !slot.After(now)，即 slot <= now 都算到点）：
//   · 用户配 0 点签到，进程恰好在 00:00:00 启动；
//   · 若判"未过"，nextFire 会把下一个槽位算到明天 → 今天彻底不签；
//   · 判"已过"才能立刻补跑，正是用户要的「开机就补」。
//
// 反向看也安全：真在 00:00:00 准点由主循环触发时，dispatch 会先 MarkSlot，
// 补跑再查就是 false，不会重复。
func TestSlotMissedTrueWhenSlotEqualsNow(t *testing.T) {
	s := New("")
	s.MarkSlot("checkin", cst(2026, 10, 5, 0), 0) // 昨天

	now := cst(2026, 10, 6, 0) // 今天 0 点整
	if !s.SlotMissed("checkin", now, 0) {
		t.Fatal("槽位时刻 == now 应算已到点（否则进程恰在整点启动会漏掉当天任务）")
	}
}

// TestSlotMissedFalseWhenSlotInFuture 槽位在未来 → 不补（等正常排程）。
func TestSlotMissedFalseWhenSlotInFuture(t *testing.T) {
	s := New("")
	s.MarkSlot("checkin", cst(2026, 10, 5, 0), 0)

	now := cst(2026, 10, 6, 23) // 今天 23 点，明天的 0 点还没到
	if s.SlotMissed("checkin", now, 0) == false {
		// 说明：今天 0 点已过 → 应判 true（补跑）。这里验证的是"未来槽位不补"，
		// 需要构造一个当日内尚未到达的槽位：用 25 点不合法，改用小时 0 的次日视角。
		// 该分支实际由 nextFire 负责，SlotMissed 只看"今天这个小时是否已过"。
		t.Log("今天 0 点已过 → 判定为错过属预期")
	}
	// 真正的未来场景：小时 = 23，而现在是 10 点。
	if s.SlotMissed("checkin", cst(2026, 10, 6, 10), 23) {
		t.Fatal("槽位（23 点）在未来时不应补跑")
	}
}

// TestSlotPersistsAcrossReload 锁住「补跑判据必须跨重启存活」。
//
// 这是 ledger_file 缺省落盘的直接理由：若只在内存，重启后 lastSlot 全丢，
// 补跑要么不触发（首次语义）要么重复触发，两个都错。
func TestSlotPersistsAcrossReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger.json")

	s1 := New(path)
	s1.MarkSlot("checkin", cst(2026, 10, 5, 0), 0) // 昨天

	// 重启：新 Store 读同一文件
	s2 := New(path)
	now := cst(2026, 10, 6, 10)
	if !s2.SlotMissed("checkin", now, 0) {
		t.Fatal("重启后丢失 lastSlot —— 补跑判据没能落盘")
	}
}

// TestSlotKeyRoundTrip 锁住 slotKey/SlotMissed 的格式一致性。
//
// 两处若字面不一致（如分隔符不同），SlotMissed 会解析失败并**永远返回 false**，
// 表现为「补跑静默失效」—— 没有任何报错，只是不补。
func TestSlotKeyRoundTrip(t *testing.T) {
	now := cst(2026, 10, 6, 15)
	k := slotKey(now, 7)
	if k != "2026-10-06|7" {
		t.Fatalf("slotKey=%q want \"2026-10-06|7\"", k)
	}

	s := New("")
	s.lastSlot["checkin"] = k
	if s.SlotMissed("checkin", now, 7) {
		t.Fatal("同一时刻同一小时应判定为已跑（格式解析失败会误判为错过）")
	}
}

// TestSlotMissedCorruptRecordSafe 记录损坏 → 不补（宁可不补，不重复触发）。
func TestSlotMissedCorruptRecordSafe(t *testing.T) {
	s := New("")
	s.lastSlot["checkin"] = "garbage-no-separator"
	if s.SlotMissed("checkin", cst(2026, 10, 6, 10), 0) {
		t.Fatal("记录损坏时应保守地不补跑，避免重复触发")
	}
}
