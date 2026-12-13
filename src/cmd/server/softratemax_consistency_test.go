package main

// softratemax_consistency_test.go软冷却封顶的一致性守卫（3.87）。
//
// ──它防什么 ──
//
// `soft_rate_max`这个值在两处各有一份默认值：
//
//cmd/server/config.go      Default() 里的 "24h"（实际生效，经 SetSoftRateMax 注入）
//internal/pool/entry.go    defaultSoftRateMax 常量（池被裸用时的兜底）
//
// 3.78 把常量从 2h 改成 24h，但 config 默认值没跟着改 —— 于是运行时
// 注入的仍是 2h，24h 改造**静默失效**。这个错误不会报错、不会崩，
// 只会让「明日 00:00 重置」被截成 2 小时，然后每隔 2 小时撞一次墙。
//
// 本测试把「两处必须相等」变成可强制的：以后只改一处，go test立刻红。

import (
"testing"
"time"

"workbuddy2api/internal/pool"
)

// TestSoftRateMaxDefaultsAgree 配置默认值与池常量必须相等。
func TestSoftRateMaxDefaultsAgree(t *testing.T) {
cfg := Default()
var err error
// normalize 会把字符串解析成 Duration（Default() 只给字符串）。
if err = cfg.normalize(); err != nil {
t.Fatalf("normalize: %v", err)
}

want := pool.DefaultSoftRateMax()
got := cfg.SoftRateMaxDur

if got != want {
t.Errorf("两处 soft_rate_max 默认值不一致：\n"+
"  cmd/server/config.go  = %v\n"+
"  internal/pool 常量     = %v\n"+
"只改一处会让另一处静默失效（3.78 就这样漏过 24h 改造）。", got, want)
}
}

// TestSoftRateMaxIs24h 锁住当前约定值（24h），避免被无意改小。
func TestSoftRateMaxIs24h(t *testing.T) {
if pool.DefaultSoftRateMax() != 24*time.Hour {
t.Errorf("默认软冷却封顶应为 24h，实际 %v —— "+
"改小会把上游明示的长重置时间截断", pool.DefaultSoftRateMax())
}
}
