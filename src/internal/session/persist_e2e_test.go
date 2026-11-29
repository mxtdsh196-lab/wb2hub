package session

import (
	"path/filepath"
	"testing"
	"time"

	"workbuddy2api/internal/redisstore"
)

// TestBindingsSurviveStoreReopen 是「一退 Operit 记忆就消失」的**端到端锚点**：
// 用 File store 装配 Router，绑定后模拟进程重启（新建 Router + 同路径 store），
// LoadFromStore 必须把绑定恢复回来，且后续请求仍走同一个号。
//
// 为什么不只测 File store 本身（redisstore 包已有单测）：那条只证明"文件读写对"，
// 证明不了 Router 侧的恢复链路是通的 —— LoadFromStore 有没有被调用、key 前缀
// 是否对得上、恢复出来的 entry 会不会因 lastActive 语义被立刻判过期。
// 这里驱动的是拼装后的真实路径。
func TestBindingsSurviveStoreReopen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "binds.json")
	avail := func() []string { return []string{"cn-a", "cn-b", "cn-c"} }

	mk := func(store redisstore.Store) *Router {
		r := New(Config{
			TTL:       time.Hour,
			Store:     store,
			Available: avail,
			AvailableForModel: func(string) []string { return avail() },
		})
		r.LoadFromStore() // 启动恢复（main.go 同款接线）
		return r
	}

	// ── 第一个"进程"：建立绑定 ──
	f1 := redisstore.NewFile(path)
	r1 := mk(f1)
	uid, ok := r1.ResolveForModel("conv-x", "m")
	if !ok || uid == "" {
		t.Fatalf("首次分配失败: uid=%q ok=%v", uid, ok)
	}
	r1.Bind("conv-x", uid)
	if err := f1.Close(); err != nil { // 优雅停机落盘
		t.Fatalf("Close: %v", err)
	}
	r1.StopGC()

	// ── 第二个"进程"：重启后必须恢复同一绑定 ──
	f2 := redisstore.NewFile(path)
	defer f2.Close()
	r2 := mk(f2)
	defer r2.StopGC()

	// ★ 恢复断言**必须在 ResolveForModel 之前**。
	//
	// 教训（反向注入抓到）：最初这里先调 ResolveForModel 再比 uid，结果在
	// "Close 不落盘"的注入下**测试照样绿** —— 因为未恢复时 ResolveForModel
	// 会走慢路径重新分配，同一个 key 哈希到同一个号，看起来"恢复成功"。
	// 那条断言实际测的是"哈希稳定"，不是"绑定被恢复"。
	//
	// Count 在分配前断言才有鉴别力：恢复 → 1，未恢复 → 0。
	if n := r2.Count(); n != 1 {
		t.Fatalf("重启后未从文件恢复绑定（Count=%d want 1）", n)
	}

	got, ok := r2.ResolveForModel("conv-x", "m")
	if !ok {
		t.Fatal("重启后解析失败")
	}
	if got != uid {
		t.Fatalf("重启后换号了: got=%s want=%s —— 粘性绑定未从文件恢复", got, uid)
	}
}

// TestNoopStoreLosesBindingsOnRestart 是上一条的**反向对照**：证明"没有落盘就真的会丢"。
//
// 没有这条，TestBindingsSurviveStoreReopen 可能是假绿 —— 比如恢复逻辑其实是
// 从别处（包级变量、全局 map）拿到的，那用 Noop 也照样"恢复"。
// 两个测试必须一个绿一个红，才证明"文件落盘"是恢复的**唯一来源**。
func TestNoopStoreLosesBindingsOnRestart(t *testing.T) {
	avail := func() []string { return []string{"cn-a", "cn-b", "cn-c"} }
	mk := func() *Router {
		r := New(Config{
			TTL:       time.Hour,
			Store:     redisstore.Noop{},
			Available: avail,
			AvailableForModel: func(string) []string { return avail() },
		})
		r.LoadFromStore()
		return r
	}

	r1 := mk()
	uid, _ := r1.ResolveForModel("conv-x", "m")
	r1.Bind("conv-x", uid)
	r1.StopGC()

	r2 := mk()
	defer r2.StopGC()
	if n := r2.Count(); n != 0 {
		t.Fatalf("Noop store 下重启不应有任何绑定，实际 %d —— "+
			"说明恢复走了其他来源，文件落盘不是唯一恢复路径", n)
	}
}