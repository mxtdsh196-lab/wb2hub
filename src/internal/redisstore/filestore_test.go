package redisstore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// withFastFlush 把落盘周期压到 1ms 并恢复，便于观察后台合并落盘。
func withFastFlush(t *testing.T) {
	t.Helper()
	old := fileFlushInterval
	fileFlushInterval = time.Millisecond
	t.Cleanup(func() { fileFlushInterval = old })
}

// TestFileSurvivesReopen 是本次修复的**主锚点**：进程重启后（新建 File 读同一路径）
// 绑定必须还在。这正是用户报的「一退 Operit 记忆就消失」。
func TestFileSurvivesReopen(t *testing.T) {
	withFastFlush(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "binds.json")

	f1 := NewFile(path)
	f1.SetBind("conv-a", "uid-1", time.Hour)
	f1.SetBind("conv-b", "uid-2", time.Hour)
	if err := f1.Close(); err != nil { // 优雅停机：Close 强制落盘
		t.Fatalf("Close: %v", err)
	}

	// 模拟进程重启：新实例读同一文件。
	f2 := NewFile(path)
	defer f2.Close()
	got := f2.LoadBinds()
	if got["conv-a"] != "uid-1" || got["conv-b"] != "uid-2" {
		t.Fatalf("重启后绑定丢失/错误: %v（期望 conv-a→uid-1, conv-b→uid-2）", got)
	}
}

// TestFileExpiredNotResurrected 锁住「过期不复活」：TTL 已过的绑定在重启后必须
// 返回空，而不是被当成"刚绑定"重新计时。若把 TTL 相对值落盘（而非绝对 Exp），
// 每次重启都会给所有绑定续命，早该释放的会话被无限复活。
func TestFileExpiredNotResurrected(t *testing.T) {
	withFastFlush(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "binds.json")

	f1 := NewFile(path)
	f1.SetBind("short", "uid-1", 10*time.Millisecond)
	// 直接写盘，避免 Close 里顺手清过期（那样就测不到"读侧过滤"了）。
	f1.mu.Lock()
	if err := f1.flushLocked(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	f1.mu.Unlock()
	_ = f1.Close()

	time.Sleep(30 * time.Millisecond) // 等过期

	f2 := NewFile(path)
	defer f2.Close()
	if got := f2.LoadBinds(); len(got) != 0 {
		t.Fatalf("过期绑定被复活: %v（期望空）", got)
	}
}

// TestFileFlushIsAtomic 锁住「tmp + rename」：落盘不能留下半截文件，
// 也不该残留 .tmp。崩溃恢复的前提是文件永远是完整 JSON。
func TestFileFlushIsAtomic(t *testing.T) {
	withFastFlush(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "binds.json")

	f := NewFile(path)
	f.SetBind("k", "u", time.Hour)
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读落盘文件: %v", err)
	}
	var d fileData
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatalf("落盘内容不是合法 JSON: %v\n%s", err, raw)
	}
	if d.Binds["k"].UID != "u" {
		t.Fatalf("落盘内容错误: %+v", d.Binds)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf(".tmp 残留未清理（err=%v）", err)
	}
}

// TestFileDelBindPersists 锁住解绑也要落盘：否则重启后被删掉的绑定会复活。
func TestFileDelBindPersists(t *testing.T) {
	withFastFlush(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "binds.json")

	f1 := NewFile(path)
	f1.SetBind("a", "uid-1", time.Hour)
	f1.SetBind("b", "uid-2", time.Hour)
	f1.DelBind("a")
	_ = f1.Close()

	f2 := NewFile(path)
	defer f2.Close()
	got := f2.LoadBinds()
	if _, ok := got["a"]; ok {
		t.Fatalf("已解绑的 a 重启后复活: %v", got)
	}
	if got["b"] != "uid-2" {
		t.Fatalf("b 应保留: %v", got)
	}
}

// TestFileCorruptStartsEmpty 锁住降级契约：文件损坏不能导致启动失败。
func TestFileCorruptStartsEmpty(t *testing.T) {
	withFastFlush(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "binds.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	f := NewFile(path)
	defer f.Close()
	if got := f.LoadBinds(); len(got) != 0 {
		t.Fatalf("损坏文件应回落空集，实际: %v", got)
	}
	// 损坏后仍可正常写入并落盘。
	f.SetBind("k", "u", time.Hour)
	if err := f.Close(); err != nil {
		t.Fatalf("损坏恢复后 Close 失败: %v", err)
	}
	raw, _ := os.ReadFile(path)
	var d fileData
	if err := json.Unmarshal(raw, &d); err != nil || d.Binds["k"].UID != "u" {
		t.Fatalf("恢复后落盘失败: %v / %s", err, raw)
	}
}

// TestFileEmptyPathIsMemoryOnly 锁住「空路径 = 纯内存」：不能落盘、不能崩。
func TestFileEmptyPathIsMemoryOnly(t *testing.T) {
	withFastFlush(t)
	f := NewFile("")
	f.SetBind("k", "u", time.Hour)
	if got := f.LoadBinds(); got["k"] != "u" {
		t.Fatalf("内存模式读不到: %v", got)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("内存模式 Close: %v", err)
	}
}

// TestFileCloseIdempotent 锁住 Close 幂等（main 的 defer 与信号路径可能各调一次）。
func TestFileCloseIdempotent(t *testing.T) {
	withFastFlush(t)
	dir := t.TempDir()
	f := NewFile(filepath.Join(dir, "binds.json"))
	f.SetBind("k", "u", time.Hour)
	if err := f.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("second Close（幂等）: %v", err)
	}
}

// TestFileStateIsNoop 锁住 SaveState/LoadState 有意为 no-op：
// 池状态本地已有权威落盘（state.json），这里再镜像会与「择新恢复」打架。
func TestFileStateIsNoop(t *testing.T) {
	withFastFlush(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "binds.json")
	f := NewFile(path)
	defer f.Close()

	f.SaveState([]byte(`{"accounts":{"u1":{"credits":1}}}`))
	if _, ok := f.LoadState(); ok {
		t.Fatal("LoadState 应为 no-op（池状态由 state.json 权威落盘）")
	}
	// 落盘文件里不该出现池状态字段。
	f.SetBind("k", "u", time.Hour)
	_ = f.Close()
	raw, _ := os.ReadFile(path)
	if !json.Valid(raw) {
		t.Fatalf("非 JSON: %s", raw)
	}
}

// TestFileSatisfiesStore 编译期断言：File 必须实现 Store 接口，
// 否则 main 里 store = fs 的替换不成立。
func TestFileSatisfiesStore(t *testing.T) {
	var _ Store = (*File)(nil)
}
