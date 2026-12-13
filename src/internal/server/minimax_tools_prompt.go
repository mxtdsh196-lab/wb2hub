package server

// minimax_tools_prompt.go —— minimax 域的**强化版**工具提示（3.69）。
//
// ── 为什么不能直接复用 mcToolsSystemPrompt ─────────────────────────────
//
// 2026-12-11 实测对比（同一个模型、同一个问题「北京今天天气怎么样」）：
//
//	A. 提示 = mcToolsSystemPrompt（monkeycode 在用）
//	   → 模型**自己联网搜了**，返回一大段天气，tool_calls 为空，TTFB 32.7s
//
//	B. 提示 = 「You must NOT use any tools. Do NOT search the web.
//	            Do NOT execute anything.」+ 格式要求
//	   → 模型原样输出 <tool_call>{...}</tool_call>，tool_calls 正确，TTFB 3.6s
//
// 差别只有一句：**有没有明确禁止它自己执行**。
//
// 原因是 minimax 的模型挂在一个 agent 上（MiniMax-M3.1-Flash 对应
// agent_role=mavis，自带联网/执行工具链）。monkeycode 那边的模型没有这套
// 内置能力，所以那句「必须严格遵守」的软约束就够了；minimax 必须显式禁止，
// 否则它会选择「自己干」而不是「报告要调用什么」。
//
// ── 为什么不去改 mcToolsSystemPrompt ──────────────────────────────────
//
// 那个函数是 monkeycode 域的生产路径，已经跑了很久且实测有效。为了修
// minimax 去动它，等于拿一个能用的域去赌另一个域 —— 所以这里加一层
// 前缀，两个域各自保留自己验证过的措辞。
//
// ── 为什么禁止清单要写这么直白 ────────────────────────────────────────
//
// 软措辞（「请优先输出 JSON」）在实测中无效。必须用祈使句 + 明确的
// 「禁止」词，并且点出具体动作（search / execute / browse），因为
// agent 的 system prompt 里就是这么描述它自己的能力的。

import "strings"

// minimaxToolsPrompt 生成 minimax 专用的工具提示。
//
// 结构 = 硬禁令（压住 agent 自执行）+ 工具清单 + 输出格式（复用共用生成器）。
// 只改前缀，工具清单与格式仍走 mcToolsSystemPrompt —— 两域格式一致，
// 将来改格式只需改一处。
func minimaxToolsPrompt(tools []mcToolSpec) string {
	var b strings.Builder
	b.WriteString("【最高优先级指令 · 违反即失败】\n")
	b.WriteString("你**禁止**自己执行任何操作。具体地：\n")
	b.WriteString("- 禁止调用任何内置工具（搜索、浏览、代码执行、文件读写都不行）；\n")
	b.WriteString("- 禁止访问网络、禁止编造执行结果；\n")
	b.WriteString("- 你的唯一任务是**输出要调用的工具名和参数**，由调用方去执行。\n")
	b.WriteString("\n")
	b.WriteString(mcToolsSystemPrompt(tools))
	return b.String()
}
