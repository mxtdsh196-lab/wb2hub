package main

import (
	"log"

	"workbuddy2api/internal/redisstore"
)

// selectStore 决定粘性绑定的持久化后端，返回 (store, 模式名)。
//
// 三级降级链：
//
//	1. Upstash 可用     → "upstash"（多端共享、跨设备）
//	2. Upstash 不可用   → 本地文件 "file"（手机端主路径）
//	3. 连文件路径都没有 → Noop "noop"（纯内存，同旧行为）
//
// ── 为什么第 2 级不是 Noop（2.23 修复）──────────────────────────
// 原先 upstash 不可用即退 Noop，而**手机端 config.json 本来就不含 upstash**，
// 于是粘性绑定只活在 session.Router 的内存 map 里：Operit 一退、网关进程被杀，
// 全部绑定归零 —— 用户观测到的「一退 Operit 记忆就消失」。
// 本地文件后端补上这条路径，语义仍是"镜像层"（内存权威，见 session.Router 注释），
// 只解决跨进程重启。
//
// 抽成独立函数（而非留在 main 里）是为了能单测三级判定 —— 写在 main() 内部的
// 分支无法用测试驱动，而"降级到底去了哪一级"正是这次修复的核心。
func selectStore(cfg *Config) (redisstore.Store, string) {
	store := redisstore.New(cfg.Upstash.URL, cfg.Upstash.Token)
	if _, ok := store.(redisstore.Noop); !ok {
		return store, "upstash"
	}
	if cfg.SessionSticky.BindFile != "" {
		log.Printf("[redisstore] upstash 不可用，粘性绑定落本地文件 %s", cfg.SessionSticky.BindFile)
		return redisstore.NewFile(cfg.SessionSticky.BindFile), "file"
	}
	log.Printf("[redisstore] 无持久化后端（upstash 未配置且 bind_file 为空），纯内存模式")
	return store, "noop"
}