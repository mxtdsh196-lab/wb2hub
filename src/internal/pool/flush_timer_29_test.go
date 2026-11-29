package pool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"workbuddy2api/internal/auth"
)

// flushWait 轮询等待落盘文件里出现 want（最多 3 秒），否则红。
func flushWait(t *testing.T, fp, want, why string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if raw, err := os.ReadFile(fp); err == nil && strings.Contains(string(raw), want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(why)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestFlushArmedByDirty 是 2.29「落盘改脏数据驱动」的**主锚点**。
//
// 落盘从「Ticker 每 flushInterval 轮询 dirty」改成「markDirty 时上一次一次性
// 定时器」后，出现了一条新的不变量：**置脏必须顺带上表（armFlushTimer）**。
// 若哪天有人把 markDirty 改回只做 p.dirty.Store(true)，症状是「内存改了却永远
// 不落盘」—— 进程被强杀后运行态全丢，正是 2.23 修过的同类病。
func TestFlushArmedByDirty(t *testing.T) {
	old := flushInterval
	flushInterval = 50 * time.Millisecond
	defer func() { flushInterval = old }()

	fp := filepath.Join(t.TempDir(), "state.json")
	p := New(fp)
	defer p.Close()

	p.Add(&auth.Auth{UID: "u1"})
	p.SetCredits("u1", 42) // 置脏：应顺带上表

	flushWait(t, fp, "42", "置脏后未落盘 —— markDirty 很可能漏了上表（armFlushTimer）")
}

// TestNoFlushWhenIdle 锁住省电的另一半：**无变更时一次都不写**。
//
// 与主锚点互补：那个保证「该写必写」，这个保证「不该写不写」。
//
// 注：本用例只能证明「没走到 saveLocked」，无法观测 CPU 是否被唤醒；
// 零唤醒由实现保证（Ticker 已删、只剩按需 Timer）。它能挡的回归是
// 「有人给无变更路径加回无条件落盘」。
func TestNoFlushWhenIdle(t *testing.T) {
	old := flushInterval
	flushInterval = 30 * time.Millisecond
	defer func() { flushInterval = old }()

	fp := filepath.Join(t.TempDir(), "state.json")
	p := New(fp)
	defer p.Close()

	// 远超 3 个 flushInterval，期间不做任何变更。
	time.Sleep(200 * time.Millisecond)

	if _, err := os.Stat(fp); err == nil {
		t.Fatal("空闲期不应产生任何落盘（无变更却写盘 = 空转回归）")
	}
}

// TestFlushTimerRearmsAfterFire 锁住「定时器触发后能再次上表」。
//
// 门闩（flushArm）若不在触发时释放，**只有第一次变更会被落盘**，之后全被
// 跳过直到进程重启。隐蔽性极高：第一次写入正常，看起来功能是好的。
func TestFlushTimerRearmsAfterFire(t *testing.T) {
	old := flushInterval
	flushInterval = 50 * time.Millisecond
	defer func() { flushInterval = old }()

	fp := filepath.Join(t.TempDir(), "state.json")
	p := New(fp)
	defer p.Close()

	p.Add(&auth.Auth{UID: "u1"})
	p.SetCredits("u1", 11)
	flushWait(t, fp, "11", "第一笔变更未落盘")

	p.SetCredits("u1", 22)
	flushWait(t, fp, "22", "第二笔变更未落盘 —— 门闩触发后没释放（flushArm 未复位）")
}