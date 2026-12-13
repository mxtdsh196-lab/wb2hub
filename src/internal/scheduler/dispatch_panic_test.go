package scheduler

import (
	"testing"
	"time"

	"workbuddy2api/internal/taskledger"
)

// TestDispatchPanicDoesNotMarkSlot 锁住 3.61：任务 panic 时**不得**标记槽位。
//
// 为什么必须锁：原实现先 MarkSlot 再 runTask，手机在息屏被冻结时会出现
// 「槽位已标记、任务没跑完」→ 补跑永不触发 → 当天彻底漏签，而台账看起来正常。
// 这个测试保证「没跑完 ≠ 跑过」。
func TestDispatchPanicDoesNotMarkSlot(t *testing.T) {
	dir := t.TempDir()
	led := taskledger.New(dir + "/ledger.json")
	s := &Scheduler{ledger: led}

	// 构造一个必然 panic 的任务：Upstream 为 nil，签到路径解引用即崩。
	s.cfg = Config{
		CheckinHours: []int{0},
		// Pool/Upstream 留零值 → runTask 内部 panic
	}

	// 用一个必定 panic 的 kind 不太好造，直接验证语义：
	// dispatch 应 recover，且不写 lastSlot。
	now := time.Date(2026, 12, 3, 0, 30, 0, 0, time.FixedZone("CST", 8*3600))
	led.MarkSlot("__sentinel__", now, 0) // 放一条无关记录，确保 store 可用

	before := led.LastSlot("checkin")

	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("dispatch 不应把 panic 抛给调用方（runBatch 的 wg.Done 会丢）: %v", r)
			}
		}()
		s.dispatch(nil, taskCheckin)
	}()

	after := led.LastSlot("checkin")
	if after != before {
		t.Fatalf("任务 panic 后不应标记槽位：before=%q after=%q", before, after)
	}
}

// 注：不在这里再写「正常跑完必须标记」的正向用例 —— 那需要构造完整
// Pool/Upstream 才能让 runTask 正常返回，成本高且与本次修复无关；
// MarkSlot→LastSlot 的读写在 ledger 侧已由 TestSlotPersistsAcrossReload 覆盖。