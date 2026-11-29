// fallback.go 模型降级链（2.67，借鉴 LiteLLM/Portkey 的 fallbacks 配置）。
//
// ── 解决什么 ───────────────────────────────────────────────────────────
//
// 现状：请求打某模型失败时，网关只换**账号**，不换**模型**。若该模型在整个池里
// 无可用账号（没有该域的号 / 该模型被全员 6004 限额 / 号都在冷却），请求直接 503。
//
// 降级链：给主模型配一串备选，主模型**不可用**时自动改用备选 —— 对客户端透明。
//
// ── 本实现的边界（明确说清，不含糊）────────────────────────────────────
//
// ★ 只覆盖「**进入上游之前**判定主模型不可用」的降级（前置检查）：
//   - 主模型在当前池里没有任何可用账号（AvailableUIDsForModelRealm 为空）。
//     这是最常见、也最可预测的"模型不可用"。
//
// ★ **不覆盖**「请求打到上游后中途失败再换模型」：现有换号循环有 10+ 处 break
// 与大量状态（粘性/账本/退避），在外层再套"换模型"循环会改变所有这些语义，
// 回归风险远大于收益。**这是有意的取舍，不是遗漏**：中途中失败已由既有的
// 「换号 + 冷却 + 熔断」覆盖，那些机制处理的正是"账号级"故障。
package server

// FallbackConfig 模型降级链配置（config.json 的 "fallback" 段）。
type FallbackConfig struct {
	// Enabled 开关（缺省 false：不改动任何请求行为，零回归）。
	Enabled bool `json:"enabled"`
	// Chains 主模型 → 备选模型列表（按优先级）。
	// key/value 都可用带 realm 前缀或裸名（与客户端请求的写法一致）。
	Chains map[string][]string `json:"chains,omitempty"`
}

// active 报告降级是否可用。
func (c FallbackConfig) active() bool {
	return c.Enabled && len(c.Chains) > 0
}

// candidates 返回该模型的降级候选序列（含主模型自身，主模型在最前）。
// 无配置时返回单元素（只有主模型）—— 调用方按"第一个可用者"统一处理。
func (c FallbackConfig) candidates(model string) []string {
	if !c.active() {
		return []string{model}
	}
	fb, ok := c.Chains[model]
	if !ok || len(fb) == 0 {
		return []string{model}
	}
	out := make([]string, 0, len(fb)+1)
	out = append(out, model)
	out = append(out, fb...)
	return out
}

// pickAvailable 从降级候选里挑第一个"当前有可用账号"的模型。
//
// probe 由 handler 注入（判定某模型是否有可用账号），便于单测替换。
// 返回空串 = 所有候选都不可用（调用方应保持原模型、交给既有链路报错，
// 不在这里编造错误 —— 那样会掩盖真实的"池空了"）。
func (c FallbackConfig) pickAvailable(model string, probe func(string) bool) string {
	cands := c.candidates(model)
	if probe == nil {
		return model
	}
	for _, m := range cands {
		if probe(m) {
			return m
		}
	}
	return ""
}
