package server

// minimax_tools_tail.go —— minimax 长对话工具防稀释（3.89）。
//
// 问题：工具提示只在 prompt 最前面出现一次（见 minimax_handler.go）。
// 对话一长，模型注意力被后面的历史占满，开头的硬禁令就被稀释 ——
// 表现为「长对话调不出工具」，而同样的请求在短对话能正常返回 tool_calls。
//
// 解法：在整段 prompt 末尾再放一条**精简**提醒。
//   - 近因效应：离输出越近的指令权重越高。
//   - 只放工具名清单，不重复整段大提示，避免 token 浪费。
//
// 与前面的 minimaxToolsPrompt 配合：前面管「定规矩」，末尾管「别忘记」。

import "strings"

// minimaxToolsTail 生成末尾精简提醒。
//
// tools 为客户端声明的工具列表（已解析成 mcToolSpec）。
func minimaxToolsTail(tools []mcToolSpec) string {
	if len(tools) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("【最后提醒·必须遵守】本轮是工具调用场景：\n")
	b.WriteString("你只能输出 {\"tool_calls\":[...]}，禁止自己执行任何操作。\n")
	b.WriteString("可用工具：")
	for i, t := range tools {
		if i > 0 {
			b.WriteString("、")
		}
		b.WriteString(t.Name)
	}
	b.WriteString("\n不需要调用就输出 {\"tool_calls\":[]}。")
	return b.String()
}

// appendMinimaxToolsTail 把末尾提醒追加到 prompt（无工具时原样返回）。
func appendMinimaxToolsTail(prompt string, tools []mcToolSpec) string {
	tail := minimaxToolsTail(tools)
	if tail == "" {
		return prompt
	}
	return prompt + "\n\n" + tail
}