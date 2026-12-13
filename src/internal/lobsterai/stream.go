package lobsterai

// stream.go SSE 解析 + 模型缓存（3.77）。

import (
	"context"
	"log"
	"sync"
	"time"
)

// ── 模型缓存 ─────────────────────────────────────────────────────────

const (
	modelsTTL          = time.Hour
	modelsFailCooldown = 5 * time.Minute
	modelsProbeTimeout = 8 * time.Second
)

// staticModels 冷启动兜底（来自参考实现的官方客户端模型表）。
//
// 这是上游真实存在的 id，不是编的：dsh-connect-lobsterai 从官方客户端的
// 配置里抄出来，注释说明"冷启动无网络时至少让用户看到套餐里的模型"。
var staticModels = []Model{
	{ID: "deepseek-flash", Name: "DeepSeek Flash", Context: 1000000, MaxTokens: 65536},
	{ID: "deepseek-v4-pro", Name: "DeepSeek V4 Pro", Context: 1000000, MaxTokens: 65536, Reasoning: true},
	{ID: "deepseek-v4-flash", Name: "DeepSeek V4 Flash", Context: 262144, MaxTokens: 65536},
	{ID: "glm-5.3-flash", Name: "GLM 5.3 Flash", Context: 262144, MaxTokens: 65536},
	{ID: "glm-5.3-flashx", Name: "GLM 5.3 Flash X", Context: 262144, MaxTokens: 65536},
	{ID: "glm-5.3", Name: "GLM 5.3", Context: 262144, MaxTokens: 65536, Reasoning: true},
	{ID: "kimi-k3.1-pro", Name: "Kimi K3.1 Pro", Context: 262144, MaxTokens: 65536, Reasoning: true},
	{ID: "kimi-k2.8-preview", Name: "Kimi K2.8 Preview", Context: 262144, MaxTokens: 65536},
	{ID: "minimax-m3.1-flash", Name: "minimax M3.1 Flash", Context: 262144, MaxTokens: 65536},
	{ID: "minimax-m3", Name: "minimax M3", Context: 262144, MaxTokens: 65536, Reasoning: true},
	{ID: "qwen3.8-max", Name: "Qwen 3.8 Max", Context: 262144, MaxTokens: 65536, Reasoning: true},
	{ID: "qwen3.8-flash", Name: "Qwen 3.8 Flash", Context: 262144, MaxTokens: 65536},
	{ID: "qwen3.7-max", Name: "Qwen 3.7 Max", Context: 262144, MaxTokens: 65536, Reasoning: true},
	{ID: "qwen3.7-plus", Name: "Qwen 3.7 Plus", Context: 262144, MaxTokens: 65536},
	{ID: "doubao-seed-2-1-pro-260915", Name: "Doubao Seed 2.1 Pro", Context: 256000, MaxTokens: 65536},
	{ID: "yd-fast", Name: "有道快速", Context: 262144, MaxTokens: 65536},
	{ID: "yd-ultra", Name: "有道增强", Context: 262144, MaxTokens: 65536, Reasoning: true},
}

// StaticModelIDs 静态名单 id 列表。
func StaticModelIDs() []string {
	out := make([]string, 0, len(staticModels))
	for _, m := range staticModels {
		out = append(out, m.ID)
	}
	return out
}

type modelCache struct {
	mu       sync.Mutex
	models   []Model
	at       time.Time
	failAt   time.Time
	lastErr  string
	inflight bool
}

var (
	modelCacheMu sync.Mutex
	modelCaches  = map[string]*modelCache{}
)

func cacheFor(name string) *modelCache {
	modelCacheMu.Lock()
	defer modelCacheMu.Unlock()
	c := modelCaches[name]
	if c == nil {
		c = &modelCache{}
		modelCaches[name] = c
	}
	return c
}

// resetModelCache 清掉缓存（测试用，避免包级全局串味）。
func resetModelCache(name string) {
	modelCacheMu.Lock()
	defer modelCacheMu.Unlock()
	delete(modelCaches, name)
}

// CachedModels 取模型列表。
//
// 返回 (models, source)，source ∈ {"probe","cache","static"}。
//
// 失败语义与项目其它域一致（3.72 的教训）：有旧值返旧值、没旧值返静态表、
// **失败绝不清空缓存**、失败必打 WARN。
func (c *Client) CachedModels(ctx context.Context, token string) ([]Model, string) {
	cache := cacheFor("lobsterai")
	now := time.Now()

	cache.mu.Lock()
	if len(cache.models) > 0 && now.Sub(cache.at) < modelsTTL {
		out := append([]Model(nil), cache.models...)
		cache.mu.Unlock()
		return out, "cache"
	}
	if !cache.failAt.IsZero() && now.Sub(cache.failAt) < modelsFailCooldown {
		old := append([]Model(nil), cache.models...)
		errMsg := cache.lastErr
		cache.mu.Unlock()
		if len(old) > 0 {
			return old, "cache"
		}
		if errMsg != "" {
			log.Printf("WARN: [lobsterai] 模型探测处于负缓存期（%s），暂用静态表", errMsg)
		}
		return append([]Model(nil), staticModels...), "static"
	}
	if cache.inflight {
		old := append([]Model(nil), cache.models...)
		cache.mu.Unlock()
		if len(old) > 0 {
			return old, "cache"
		}
		return append([]Model(nil), staticModels...), "static"
	}
	cache.inflight = true
	cache.mu.Unlock()

	pctx, cancel := context.WithTimeout(ctx, modelsProbeTimeout)
	models, err := c.FetchModels(pctx, token)
	cancel()

	cache.mu.Lock()
	cache.inflight = false
	if err != nil {
		cache.failAt = now
		cache.lastErr = err.Error()
		old := append([]Model(nil), cache.models...)
		cache.mu.Unlock()
		log.Printf("WARN: [lobsterai] 模型探测失败（保留旧值 %d 个）：%v", len(old), err)
		if len(old) > 0 {
			return old, "cache"
		}
		return append([]Model(nil), staticModels...), "static"
	}
	cache.models = models
	cache.at = now
	cache.failAt = time.Time{}
	cache.lastErr = ""
	out := append([]Model(nil), models...)
	cache.mu.Unlock()
	log.Printf("[lobsterai] 模型探测成功：%d 个", len(out))
	return out, "probe"
}
// ResetModelProbeCooldown清掉模型探测的负缓存，让下次 CachedModels立刻回源。
//
//为什么需要（与小浣熊同因，实测各撞一次）：
//网关启动时池里没有本域账号 →探测必然失败（token为空）→记5分钟负缓存。
//用户随后导入账号，模型列表在5分钟内仍退回静态表（17条，
//缺 supports_tools / supportsThinking等动态字段），看起来像"导入没生效"。
//
//在「读到余额成功 /导入成功」这类"账号确实可用"的时机主动清一次。
func ResetModelProbeCooldown() {
 c := cacheFor("lobsterai")
 c.mu.Lock()
 c.failAt = time.Time{}
 c.lastErr = ""
 c.mu.Unlock()
}
