package server

// monkeycode_task_cache.go —— 3.70：task 复用表（sessionKey → taskID）。
//
// ── 为什么需要它 ──────────────────────────────────────────────────────
//
// monkeycode 每次对话都要先 POST /tasks 建任务，上游据此**拉起容器/沙箱、
// 启动 agent、加载工具链**，然后才开始推理。实测（2026-12-11）：
//
//	"Reply with exactly: OK"  → TTFB 45.08s，正文 2 字符
//	"Reply with exactly: ONE" → TTFB 36.57s
//	对比 cn:deepseek-v4.1-flash → TTFB 1.04s（43 倍）
//
// 首帧占 99.6% 的时间，说明瓶颈全在建任务 + agent 冷启动，不是网络、
// 不是我们解码（两层 base64 解下来 < 1ms）。
//
// 包里的 NewRound() 早就实现了「复用同一 task 开新一轮」，注释里的实测是
// 「第二轮 used 只从 35576 涨到 35588（+12 token）」，说明上游**保留了上下文**，
// 而且不需要重建沙箱。但 handler 从来没调用过它。
//
// ── 为什么不直接全量切 NewRound ────────────────────────────────────────
//
// 2026-12-11 实测：同一账号连发两个请求，第二个（本该复用）**43 秒无输出**。
// 原因是上游 task 槽位（10811）—— 第一个 task 还占着，第二个建不出来。
// 所以复用必须做到：
//
//	① 每个会话**只保留一个 task**（按 key 唯一）；
//	② 复用失败立刻回退新建，不能让用户等超时；
//	③ 记录 model + accountUID，任一变化就重建（task 绑定在这两者上）。
//
// ── TTL 为什么是 25 分钟 ──────────────────────────────────────────────
//
// 上游 public_host 的 resource.life = 1800s（30 分钟）。取 25 分钟留 5 分钟
// 余量：留太少会在边界上撞「刚过期」；留太多等于把过期 task 当活的用，
// 每次都要先失败再回退，反而更慢。

import (
	"sync"
	"time"
)

const (
	// mcTaskTTL task 复用窗口。上游 resource.life=1800s，这里保守取 25 分钟。
	mcTaskTTL = 25 * time.Minute
	// mcTaskCacheMax 表容量上限，防止长跑进程无限增长。
	// 超过就整体丢弃（不做 LRU：复用表丢了只是退化成新建，不影响正确性）。
	mcTaskCacheMax = 256
)

// mcTaskEntry 一个可复用的 task。
type mcTaskEntry struct {
	TaskID string
	Model  string // 建这个 task 时用的模型名（变了必须重建）
	UID    string // 账号 UID（task 绑定在该账号的 cookie 上）
	At     time.Time
}

// mcTaskCacheT task 复用表。
//
// 用 map + RWMutex 而不是 sync.Map：这里除了读写还要定期清理过期项，
// 遍历在 RWMutex 下更自然，且热点路径（单 key 读）足够快。
type mcTaskCacheT struct {
	mu sync.RWMutex
	m  map[string]mcTaskEntry
}

var mcTaskCache = &mcTaskCacheT{m: make(map[string]mcTaskEntry)}

// get 取一个**仍然可用**的 task；不可用（不存在/过期/模型或账号变了）返回空。
//
// 返回空不代表出错 —— 调用方据此走新建路径，这是正常分支不是异常。
func (c *mcTaskCacheT) get(key, model, uid string) string {
	if key == "" {
		return ""
	}
	c.mu.RLock()
	e, ok := c.m[key]
	c.mu.RUnlock()
	if !ok {
		return ""
	}
	// 三个维度都要匹配：task 绑定在 model + 账号上，任一变了都不能复用。
	if e.Model != model || e.UID != uid {
		return ""
	}
	if time.Since(e.At) >= mcTaskTTL {
		// 过期：顺手删掉，别让它一直占着 key（下次新建会覆盖，但先清更干净）。
		c.del(key)
		return ""
	}
	return e.TaskID
}

// put 记录一个新建成功的 task。
func (c *mcTaskCacheT) put(key, taskID, model, uid string) {
	if key == "" || taskID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// 容量兜底：满了就整体清空。复用表是纯优化，丢了不影响正确性，
	// 所以不需要 LRU 那种精细淘汰。
	if len(c.m) >= mcTaskCacheMax {
		c.m = make(map[string]mcTaskEntry)
	}
	c.m[key] = mcTaskEntry{TaskID: taskID, Model: model, UID: uid, At: time.Now()}
}

// del 移除一个 key（复用完 / 复用失败时调用）。
func (c *mcTaskCacheT) del(key string) {
	if key == "" {
		return
	}
	c.mu.Lock()
	delete(c.m, key)
	c.mu.Unlock()
}

// len 当前条目数（仅诊断用）。
func (c *mcTaskCacheT) len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.m)
}