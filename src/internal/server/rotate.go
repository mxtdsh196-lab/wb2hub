// rotate.go 模型轮转（2.31）：把用户自选的多个模型聚合成一个**虚拟模型名**，
// 客户端请求该名时按策略在候选间轮转。
//
// ── 为什么在网关侧做 ─────────────────────────────────────────────────
//
// 客户端（Operit 等）一次只能选一个模型名。用户想"让请求在多个模型间分摊"
// （避开单模型的限流/额度，或按偏好混用）时，客户端无能为力。网关侧加一层
// 虚拟模型名，客户端**无感**：它只是"又一个模型"。
//
// ── 设计要点 ────────────────────────────────────────────────────────
//
//   - 候选可含 realm 前缀（"cn:glm-4.6" / "trae:Doubao-Seed-2.1-Pro"）。轮转选中后
//     直接作为本次请求的真实模型名，applyRotate 只替换 `model` 字段，其余**原样**；
//     前缀剥离仍由既有 resolveModel 负责（一处协议，不重复实现）。
//   - 轮转是**每账号无关**的全局轮转：按请求计数取模（round_robin）或随机。不引入
//     状态落盘 —— 轮转位置重启归零可接受（客户端感知不到"第几个"）。
//   - Enabled=false / 候选为空 → 全链路 no-op（虚拟模型名不生效，请求按原名走）。
package server

import (
	"strings"
	"sync/atomic"
)

// RotateConfig 模型轮转配置（对应 config.json 的 "rotate" 段）。
//
// 带 json tag 是有意的：它同时充当 **GET /admin/config 的 rotate 视图**
// （见 panelConfigView.Rotate）。面板读回配置必须看到与 config.json **同形**的
// 结构，否则「面板显示 → 用户改 → 面板写回」这条链会因为形状不一致而丢字段。
// 复用同一类型而非另立 DTO，是为了让「配置形状」只有一个真相来源。
type RotateConfig struct {
	// Enabled 是否启用。
	Enabled bool `json:"enabled"`
	// Name 虚拟模型名（客户端请求它即触发轮转）。空 = 不启用。
	Name string `json:"name"`
	// Models 候选真实模型（可含 realm 前缀）。
	Models []string `json:"models"`
	// Strategy 选取策略：
	//   - "round_robin"（缺省）：按序循环，把请求分摊到各候选，避开单模型限流；
	//   - "random"：随机选；
	//   - "health"：**跨域故障转移** —— 按声明顺序取第一个"域当前可服务"的候选
	//     （如先 cn 后 global，cn 池冷却时自动用 global 顶上）；全不可服务时回落
	//     轮询赌一个（域瞬时不可服务 ≠ 永久，交给下游换号/退避处理）。
	//
	// 为什么把「跨域聚合」并进这里：两者本质相同（一个虚拟名 → 一组真实模型），
	// 只是选取策略不同。合并后界面只需一套勾选列表，用户把 cn:/global: 同名模型
	// 都勾上再选 health，即等价于原「聚合」。（原 aggregate 段已废弃，见 history）
	Strategy string `json:"strategy"`
}

// realmProbe 域可服务性探针（由 handler 注入 *pool.Pool.ServableForRealm）。
// 抽成函数类型避免本文件直接依赖 *pool.Pool，单测可注入假探针。
type realmProbe func(realm string) bool

// active 报告轮转是否可用（启用 + 有名字 + 至少一个候选）。
func (c RotateConfig) active() bool {
	return c.Enabled && c.Name != "" && len(c.Models) > 0
}

// rotor 轮转状态：一个自增计数器（round_robin 用）。
//
// 为什么用 atomic 而非加锁：轮转只需"大致均匀"，计数器的**精确性**不重要；
// 每请求一次原子加远低于锁开销，且天然并发安全。
type rotor struct {
	seq atomic.Uint64
}

// pick 选出本次要用的真实模型名。
//
// round_robin：按 seq 取模（0,1,2,…n-1,0,1,…）。
// random：用 seq 的不同位做伪随机（不引入 math/rand 的全局锁与种子问题）。
// health：按声明顺序取第一个"域可服务"的候选（跨域故障转移）；全不可服务时
//
//	回落 round_robin 赌一个（域瞬时不可服务 ≠ 永久）。
//
// 未知策略按 round_robin（宽容：配置写错也不该让请求失败）。
//
// probe 为 nil（未接线）时 health 退化为 round_robin（不动语义、不 panic）。
func (r *rotor) pick(c RotateConfig, probe realmProbe) string {
	n := len(c.Models)
	if n == 0 {
		return ""
	}
	// health：按声明顺序挑第一个域可服务的候选 —— 声明顺序即优先级。
	if c.Strategy == "health" && probe != nil {
		for _, m := range c.Models {
			realm := realmOfModel(m)
			if realm == "" {
				// 裸名 = cn 域（与 resolveModel 同口径）。
				realm = "cn"
			}
			if probe(realm) {
				return m
			}
		}
		// 全不可服务：落到下面的轮询（不在这里直接失败）。
	}
	k := r.seq.Add(1) - 1 // 从 0 开始
	if c.Strategy == "random" {
		// splitmix64 混合：低位分布已足够均匀，无需真随机源。
		x := k
		x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
		x = (x ^ (x >> 27)) * 0x94d049bb133111eb
		x = x ^ (x >> 31)
		return c.Models[int(x%uint64(n))]
	}
	return c.Models[int(k%uint64(n))] // round_robin
}

// realmOfModel 取模型名的域前缀（不含 ":" 时返回 ""，由调用方按 cn 处理）。
// 与 resolveModel 的前缀枚举保持一致（五个域）。
func realmOfModel(m string) string {
	i := strings.IndexByte(m, ':')
	if i <= 0 {
		return ""
	}
	p := m[:i]
	switch p {
	case "cn", "global", "codearts", "trae", "qoder", "qoder-intl", "minimax", "monkeycode", "monkeycode-intl":
		return p
	}
	return ""
}

// applyRotate 若请求的 model 命中虚拟名，则替换为轮转选中的真实模型名。
//
// 只改 `model` 字段，其余字节原样 —— 与既有的 rewriteModel 同款"最小改写"原则
// （避免解析-再序列化破坏客户端 body 里我们不认识的字段/顺序）。
//
// 返回：新的 body，以及是否发生了替换（调用方据此决定后续用哪个名字做路由/账本）。
// 未命中（禁用/名字不符/no-op）时原样返回 body 与 false。
//
// probe 用于 health 策略（跨域故障转移），nil 时 health 退化为 round_robin。
func applyRotate(body []byte, model string, c RotateConfig, r *rotor, probe realmProbe) ([]byte, bool) {
	if !c.active() || model != c.Name {
		return body, false
	}
	chosen := r.pick(c, probe)
	if chosen == "" {
		return body, false
	}
	// 复用 handler 既有的 rewriteModel（顶层 model 字段的字节级替换）。
	return rewriteModel(body, chosen), true
}

// rotateModelEntries 返回虚拟模型在 /v1/models 里的条目（供客户端发现）。
//
// 虚拟模型不是真实上游模型，故列一条 id=Name 的条目，并附 owned_by="rotate"
// 与候选列表（便于用户确认配置生效）。禁用/无候选时返回 nil（不列）。
func rotateModelEntries(c RotateConfig) []map[string]any {
	if !c.active() {
		return nil
	}
	strategy := c.Strategy
	if strategy == "" {
		strategy = "round_robin"
	}
	return []map[string]any{{
		"id":       c.Name,
		"object":   "model",
		"created":  1753600000,
		"owned_by": "rotate",
		// 非标准字段：把轮转配置透出，便于客户端/用户核对。
		"rotate_models":   c.Models,
		"rotate_count":    len(c.Models),
		"rotate_strategy": strategy,
	}}
}
