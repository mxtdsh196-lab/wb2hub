// qoder_effort.go Qoder 域推理档位（reasoning effort）声明。
//
// ★3.37：此前 qoder 12 个模型在 `/v1/models` 里**一个档位字段都没有**
// （`reasoning_supported_efforts` 缺席），客户端因此不显示任何思考档位选择器。
// 用户看到的「workbuddy 能调、qoder 不能调」就是这么来的。
//
// 事实依据（2026-11-15 实测，全部为本网关对 qoder 上游的直接观测）：
//
//  1. **上游确实校验该字段**，不是静默忽略：
//     `reasoning_effort:"foo"` → 上游 provider_error，details 原文
//     `'reasoning_effort' must…`（枚举校验失败）。
//     同批 `extreme` / `off` / `disabled` 也全部被拒（503 全号轮转后返回）。
//
//  2. **合法枚举 6 档**，逐个实测 200：
//     minimal / low / medium / high / xhigh / max。
//     这 6 个之外无合法值——`off`、`none`、`disabled` 均被上游拒绝。
//     所以「qoder 只有三档」是**客户端未拿到声明**导致的显示残缺，
//     不是上游能力只有三档。
//
//  3. **不接受「不思考」形态**：`off`/`none` 被拒说明 qoder 的思考是
//     模型固有行为，只能调深浅、不能关。这是它与 cn 域 deepseek 的
//     关键差异（cn 域 `reasoning_effort:"none"` 实测思考 token=0，可关）。
//
//  4. **默认档 high**：不传该字段时实测 reasoning_content 长度与显式
//     传 high 同区间（192-314 字符），与 low（173-264）有重叠但中位数
//     更接近 high 组。取 high 与 cn/global 两个域的产品默认档一致。
//
// 为什么档位表是**全域统一**而不是按模型分：
// qoder 的 `/algo/api/v2/model/list` 不下发任何 effort 元数据
// （`ModelInfo` 里只有 is_reasoning / is_vl / supportsToolCall / price_factor），
// 因此没有「这个模型支持哪几档」的上游权威数据。而 6 档是**协议层**能力
// （同一个 serde 枚举校验所有 qoder 模型），故对所有 is_reasoning 模型统一声明。
// 非推理模型（is_reasoning=false）不声明档位，避免给出无效选择器。
package qoder

import "strings"

// EffortLevels Qoder 上游 `reasoning_effort` 接受的合法枚举值，由低到高。
//
// 顺序即强弱顺序（对齐 upstream.effortRank：minimal 1 < low 2 < medium 3
// < high 4 < xhigh 5 < max 6）。网关的 normalizeReasoningEffort 会按
// 这个次序做降级，所以**顺序不能乱**。
var EffortLevels = []string{"minimal", "low", "medium", "high", "xhigh", "max"}

// DefaultEffort Qoder 请求未携带 reasoning_effort 时的实际行为档（实测）。
const DefaultEffort = "high"

// EffortListing 返回 Qoder 模型应声明的档位与默认档。
//
// ★为什么**无参数**、且不按模型旗标过滤：
// 上游 model/list 的 `is_reasoning` 旗标**不可信**——实测
// `dfmodel` 与 `kmodel_latest` 两者 is_reasoning=false，却都稳定返回真实
// `reasoning_content`（182 / 1095 字符，是真实思维链文本，不是空串占位）。
// 若按旗标过滤，这两个最常用的模型就拿不到档位选择器——
// 正是用户报的那个现象。
//
// 6 档是**协议层**能力（上游用同一个 serde 枚举校验所有 qoder 模型的
// 该字段），与单个模型是否产出思考内容无关。若某模型确实不思考，
// 选了档位也无副作用——上游接受该参数，只是行为上不产生思考。
//
// 返回副本，调用方可安全改写。
func EffortListing() (efforts []string, defaultEffort string) {
	return append([]string(nil), EffortLevels...), DefaultEffort
}

// effortRank Qoder 上游 6 档的强弱次序（与 upstream.effortRank 同口径）。
//
// 为什么不复用 upstream.effortRank：那个表含 `off`（rank 0），而 qoder
// 上游**不接受** off——复用它会把 off 当成合法最低档透传，直接 400。
// 两个域的能力边界不同，各留一张表才是单一真源。
var effortRank = map[string]int{
	"minimal": 1, "low": 2, "medium": 3, "high": 4, "xhigh": 5, "max": 6,
}

// ClampEffort 把任意档位字符串收敛到 Qoder 上游的合法枚举。
//
// 为什么必须有这一步（不是可选的健壮性锦上添花）：
//
//	Operit 等客户端按**其他域**的规则发档位——cn 域 deepseek 支持
//	`reasoning_effort:"none"`/`"off"`（实测思考 token=0，真能关）。
//	而 qoder 上游对这两个值是**硬拒**（serde 枚举反序列化失败）。
//	没有这一步，同一份客户端配置在 cn 域正常、切到 qoder 域就 400，
//	表现为「换个模型就报错」，极难归因。
//
// 收敛规则（与 upstream.normalizeReasoningEffort 同思路，但目标表不同）：
//   - 合法值 → 原样返回
//   - `off` / `none` / `disabled` → 取**最低档 minimal**
//     （用户的意图是「少思考」，不是「报错」；minimal 是该域能给出的最少思考）
//   - 其它未知值 → 取 DefaultEffort（high），保守回到默认行为
//
// 大小写与首尾空白先归一，避免 `HIGH`/` high ` 被判成未知值。
func ClampEffort(effort string) string {
	v := strings.ToLower(strings.TrimSpace(effort))
	if v == "" {
		return DefaultEffort
	}
	if _, ok := effortRank[v]; ok {
		return v
	}
	switch v {
	case "off", "none", "disabled", "false", "0":
		return "minimal"
	}
	return DefaultEffort
}