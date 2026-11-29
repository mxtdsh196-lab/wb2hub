package main

import (
	"path/filepath"
	"testing"

	"workbuddy2api/internal/redisstore"
)

// TestSelectStoreFallsBackToFile 是「一退 Operit 记忆就消失」的根因锚点：
// 手机端 upstash 未配置（url 空），过去会退到 Noop（纯内存），绑定随进程消失。
// 现在必须退到**文件后端**（第 2 级），而不是 Noop。
func TestSelectStoreFallsBackToFile(t *testing.T) {
	dir := t.TempDir()
	bindFile := filepath.Join(dir, "binds.json")

	cfg := Default()
	cfg.StateFile = filepath.Join(dir, "state.json")
	cfg.SessionSticky.BindFile = bindFile
	if err := cfg.normalize(); err != nil {
		t.Fatalf("normalize: %v", err)
	}

	store, mode := selectStore(cfg)
	defer store.Close()

	if mode != "file" {
		t.Fatalf("upstash 未配置时应降级到 file，实际 mode=%q", mode)
	}
	if _, ok := store.(redisstore.Noop); ok {
		t.Fatal("退到了 Noop（纯内存）—— 绑定会随进程消失，正是本次要修的缺陷")
	}
	// 必须真的是可落盘的 File 后端。
	if _, ok := store.(*redisstore.File); !ok {
		t.Fatalf("store 类型=%T，期望 *redisstore.File", store)
	}
}

// TestSelectStoreFilePersistsBind 端到端：选出的后端必须真的持久化。
// 只断言类型不够——类型对但路径写不进去同样是"重启即丢"。
func TestSelectStoreFilePersistsBind(t *testing.T) {
	dir := t.TempDir()
	cfg := Default()
	cfg.StateFile = filepath.Join(dir, "state.json")
	cfg.SessionSticky.BindFile = filepath.Join(dir, "binds.json")
	if err := cfg.normalize(); err != nil {
		t.Fatalf("normalize: %v", err)
	}

	store, _ := selectStore(cfg)
	store.SetBind("conv-1", "uid-9", 3600e9)
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// 模拟重启：新后端读同一路径。
	store2, mode2 := selectStore(cfg)
	defer store2.Close()
	if mode2 != "file" {
		t.Fatalf("重启后 mode=%q", mode2)
	}
	if got := store2.LoadBinds(); got["conv-1"] != "uid-9" {
		t.Fatalf("重启后绑定丢失: %v —— selectStore 选出的后端不持久", got)
	}
}

// TestSelectStoreNoPathIsNoop 锁住第 3 级：连路径都没有时退 Noop（同旧行为），
// 不能因为无法落盘就让启动失败。
func TestSelectStoreNoPathIsNoop(t *testing.T) {
	cfg := Default()
	cfg.StateFile = "" // 无 state_file → normalize 不推导 bind_file
	cfg.SessionSticky.BindFile = ""
	if err := cfg.normalize(); err != nil {
		t.Fatalf("normalize: %v", err)
	}

	store, mode := selectStore(cfg)
	defer store.Close()
	if mode != "noop" {
		t.Fatalf("无任何回退路径时应 mode=noop，实际 %q", mode)
	}
}

// TestNormalizeDerivesBindFile 锁住路径推导：手机端 App 自举的 config.json
// 只写 state_file（没有 bind_file），靠这条推导才能拿到落盘路径。
func TestNormalizeDerivesBindFile(t *testing.T) {
	dir := t.TempDir()
	cfg := Default()
	cfg.StateFile = filepath.Join(dir, "data", "state.json")
	if err := cfg.normalize(); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if want := filepath.Join(dir, "data", "binds.json"); cfg.SessionSticky.BindFile != want {
		t.Fatalf("bind_file=%q want %q", cfg.SessionSticky.BindFile, want)
	}
}