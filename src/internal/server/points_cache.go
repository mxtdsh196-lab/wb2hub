package server

// points_cache.go 积分读数的通用缓存底座（3.83）。
//
// ──它统一了什么 ────────────────────────────────────────────────────
//
// minimax / monkeycode / xiaohuanxiong / lobsterai 四个域，此前各有一份：
//
//	var xxxCache = struct{ mu sync.Mutex; m map[string]xxxEntry }{...}
//	func xxxStore(uid, ...) { lock; 取entry; 改字段; 写回; unlock }
//	func xxxLoad(uid, ttl)  { lock; 读entry; 判TTL; unlock }
//
// 逻辑逐字相同，只有 entry 类型不同。这里抽成泛型容器：
//
//	· 各域**保留自己的 entry 结构和 TTL 策略**（语义不丢）
//	· 只共享「map + 锁 + Store/Load/Update」的机械部分
//
// ──为什么不统一 TTL 语义 ──────────────────────────────────────────
//
// minimax/monkeycode 选择「过期仍返回旧值」（清成 0 会被读成"额度用完"），
// xiaohuanxiong/lobsterai 选择「过期当无数据」。这是业务判断，底座不介入 ——
// 只提供带 At 时间戳的原始 entry，判 TTL 留给各域的 Load。

import (
	"sync"
	"time"
)

// pointsCache 泛型缓存底座。
//
// T 必须是包含一个 `At time.Time` 字段的结构体 ——底座在 Store/Update 时
// 自动刷新它。Go 泛型无法约束字段名，所以用 update 回调让各域自己写：
//
//	Store(uid, func(*T) { e.Balance = 100; e.HasBalance = true })
type pointsCache[T any] struct {
	mu sync.Mutex
	m  map[string]T
}

// newPointsCache 创建缓存。
func newPointsCache[T any]() *pointsCache[T] {
	return &pointsCache[T]{m: make(map[string]T)}
}

// Update 就地更新 uid 的条目（不存在则用零值），回调里设置字段与 At。
// 回调返回 false 表示不写入（例如 uid 为空）。
func (c *pointsCache[T]) Update(uid string, fn func(*T) bool) {
	if uid == "" || fn == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.m[uid]
	if !fn(&e) {
		return
	}
	c.m[uid] = e
}

// Get 返回 uid 的原始 entry（含 At），不判 TTL。
// 判 TTL 是各域 Load 的职责（语义不同，见文件头注释）。
func (c *pointsCache[T]) Get(uid string) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[uid]
	return e, ok
}

// Fresh 报告 entry 是否在 ttl 之内（ttl<=0 视为永远新鲜）。
//
// 各域 Load 用它判"过期"，但过期后怎么办（返回旧值 vs 当无数据）各自决定。
func Fresh(at time.Time, ttl time.Duration, now time.Time) bool {
	return ttl <= 0 || now.Sub(at) <= ttl
}