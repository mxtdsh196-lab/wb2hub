package logring

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestClassifyLine(t *testing.T) {
	cases := []struct {
		line string
		want string
	}{
		// chat 表格行（server/logging.go logChatRow 的精确前缀）。
		{"| #001 | 12:00:00 | deepseek-v4 | cn | 200 | Nick(abcd1234) | TTFB=120ms |", ChChat},
		// 任务动作行（scheduler 各任务的行首词）。
		{"checkin ok uid=abc credits=100", ChTask},
		{"travel depart uid=abc", ChTask},
		{"activity report uid=abc streak=3", ChTask},
		{"keepalive refresh uid=abc", ChTask},
		{"user-resource abc remain=42", ChTask},
		{"scheduled checkin skipped: busy", ChTask},
		{"wakeup grace expired", ChTask},
		{"panel: checkin uid=abc", ChTask},
		// 级别前缀 + 任务词的复合形：剥级别后仍归 task。
		{"WARN: [server] checkin partial uid=abc", ChTask},
		{"ERR: travel depart failed uid=abc", ChTask},
		// 系统行。
		{"loaded 2 account(s) from ./auths", ChSys},
		{"[server] codearts login ok: /path", ChSys},
		{"status server listening on :7863", ChSys},
		{"WARN: [server] codearts login: something", ChSys},
		// 前缀近似但非任务：要落在 sys（避免误分类）。
		{"checking config file", ChSys},
		{"category unknown", ChSys},
	}
	for _, c := range cases {
		if got := classifyLine(c.line); got != c.want {
			t.Errorf("classifyLine(%q) = %q, want %q", c.line, got, c.want)
		}
	}
}

func TestWriteSplitsLines(t *testing.T) {
	r := NewRing(10)
	// 单次 Write 写多行（log 包每次写一行，但要容忍缓冲性批量）。
	n, err := r.Write([]byte("a\nb\nc\n"))
	if err != nil || n != 6 {
		t.Fatalf("Write returned (%d, %v), want (6, nil)", n, err)
	}
	snap := r.Snapshot()
	if len(snap) != 3 {
		t.Fatalf("got %d entries, want 3", len(snap))
	}
	for i, want := range []string{"a", "b", "c"} {
		if snap[i].Text != want {
			t.Errorf("entry %d = %q, want %q", i, snap[i].Text, want)
		}
	}
}

func TestWriteStripsTimestampPrefix(t *testing.T) {
	r := NewRing(10)
	r.Write([]byte("2026/09/19 14:40:51 checkin ok\n"))
	snap := r.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("got %d entries, want 1", len(snap))
	}
	// 行首日期时间必须剥离（面板自带时间戳，重复会挤占宽度）。
	if snap[0].Text != "checkin ok" {
		t.Errorf("text = %q, want %q", snap[0].Text, "checkin ok")
	}
}

func TestWriteSkipsEmptyLines(t *testing.T) {
	r := NewRing(10)
	r.Write([]byte("a\n\n\nb\n\n"))
	if got := len(r.Snapshot()); got != 2 {
		t.Fatalf("got %d entries, want 2 (empty lines dropped)", got)
	}
}

func TestFIFOEviction(t *testing.T) {
	r := NewRing(3)
	for i := 0; i < 5; i++ {
		r.Write([]byte(fmt.Sprintf("line%d\n", i)))
	}
	snap := r.Snapshot()
	if len(snap) != 3 {
		t.Fatalf("got %d entries, want 3 (capped)", len(snap))
	}
	// 保留最新 3 条：line2/line3/line4。
	for i, want := range []string{"line2", "line3", "line4"} {
		if snap[i].Text != want {
			t.Errorf("entry %d = %q, want %q", i, snap[i].Text, want)
		}
	}
}

func TestNewRingDefaultCapacity(t *testing.T) {
	for _, c := range []int{0, -1} {
		if got := NewRing(c).cap; got != 500 {
			t.Errorf("NewRing(%d).cap = %d, want 500", c, got)
		}
	}
}

func TestSnapshotIsCopy(t *testing.T) {
	r := NewRing(10)
	r.Write([]byte("original\n"))
	snap := r.Snapshot()
	snap[0].Text = "mutated"
	// 快照是拷贝：改写不应影响环内数据。
	if got := r.Snapshot()[0].Text; got != "original" {
		t.Errorf("ring entry mutated through snapshot: %q", got)
	}
}

func TestSnapshotSinceIncremental(t *testing.T) {
	r := NewRing(10)
	r.Write([]byte("a\nb\n"))
	first, next := r.SnapshotSince(0, "")
	if len(first) != 2 || next != 2 {
		t.Fatalf("first poll = (%d entries, next=%d), want (2, 2)", len(first), next)
	}
	r.Write([]byte("c\n"))
	inc, next2 := r.SnapshotSince(next, "")
	if len(inc) != 1 || inc[0].Text != "c" || next2 != 3 {
		t.Fatalf("incremental = (%v, next=%d), want ([c], 3)", inc, next2)
	}
}

func TestSnapshotSinceChannelFilter(t *testing.T) {
	r := NewRing(10)
	r.Write([]byte("checkin ok\n"))
	r.Write([]byte("| #001 | 12:00 | model |\n"))
	r.Write([]byte("loaded 1 account\n"))
	only, _ := r.SnapshotSince(0, ChChat)
	if len(only) != 1 || only[0].Ch != ChChat {
		t.Fatalf("chat filter = %v, want 1 chat entry", only)
	}
	tasks, _ := r.SnapshotSince(0, ChTask)
	if len(tasks) != 1 || tasks[0].Ch != ChTask {
		t.Fatalf("task filter = %v, want 1 task entry", tasks)
	}
}

func TestSnapshotSinceRecoversFromEviction(t *testing.T) {
	r := NewRing(3)
	for i := 0; i < 5; i++ {
		r.Write([]byte(fmt.Sprintf("line%d\n", i)))
	}
	// since=99 超出当前长度（调用方持有的序号因淘汰而失效）→ 从头返回，不漏行。
	got, next := r.SnapshotSince(99, "")
	if len(got) != 3 {
		t.Fatalf("got %d entries after overflow, want 3 (fallback to all)", len(got))
	}
	if next != 3 {
		t.Errorf("next = %d, want 3", next)
	}
	// 负序号同样兜底。
	if neg, _ := r.SnapshotSince(-1, ""); len(neg) != 3 {
		t.Errorf("negative since = %d entries, want 3", len(neg))
	}
}

func TestLen(t *testing.T) {
	r := NewRing(10)
	if got := r.Len(); got != 0 {
		t.Errorf("empty Len() = %d, want 0", got)
	}
	r.Write([]byte("a\nb\n"))
	if got := r.Len(); got != 2 {
		t.Errorf("Len() = %d, want 2", got)
	}
}

// TestConcurrentWriteAndSnapshot 并发写入与读取不得触发数据竞争（-race 下验证）。
func TestConcurrentWriteAndSnapshot(t *testing.T) {
	r := NewRing(64)
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				r.Write([]byte(fmt.Sprintf("checkin w%d i%d\n", w, i)))
			}
		}(w)
	}
	for rd := 0; rd < 4; rd++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				_ = r.Snapshot()
				_, _ = r.SnapshotSince(i, ChTask)
				_ = r.Len()
			}
		}()
	}
	wg.Wait()
	if got := r.Len(); got != 64 {
		t.Errorf("Len() = %d, want 64 (capped)", got)
	}
}

// TestWriteNeverErrors 作为 MultiWriter 一环，Write 必须恒成功（不影响业务写入）。
func TestWriteNeverErrors(t *testing.T) {
	r := NewRing(1)
	for i := 0; i < 100; i++ {
		if n, err := r.Write([]byte(strings.Repeat("x", 100) + "\n")); err != nil || n != 101 {
			t.Fatalf("Write = (%d, %v), want (101, nil)", n, err)
		}
	}
}
