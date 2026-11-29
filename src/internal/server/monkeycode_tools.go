package server

// monkeycode_tools.go monkeycode 域的「prompt 级工具调用适配层」。
//
// ──为什么必须走 prompt（2026-11-28 实测）───────────────────────────────
//
// MonkeyCode 的建任务接口**没有** tools 字段（body 只有 content / model /
// image_id / mode / cli_name），OpenAI 的 tools 传上去必然被静默丢弃 ——
// 所以"传 tools 看回不回 tool_calls"这种测法一开始就没有信息量。
//
// 但它**能力在**。把工具清单写进 prompt 并要求"只输出一行 JSON"后实测两次：
//
//	该用工具   → {"tool_calls":[{"name":"get_weather","arguments":{"city":"北京"}}]}
//	不该用工具 → {"tool_calls":[]}
//
// 两次都完全守格式、判断也对。所以在这里做「prompt → 结构化 tool_calls」的转换，
// 让本域也能被工具调用客户端（Operit 等）用上。
//
// ──边界（改这里之前先读）──────────────────────────────────────────────
//
//   - 解析失败时**原样当文本返回**，绝不假装调用成功（否则客户端会拿着一个
//     假的 tool_call 去执行工具，比失败更糟）；
//   - 工具清单会占 prompt token，随工具数量线性增长；
//   - 只透传模型给的调用数组，不保证并行调用语义（上游没有 OpenAI 那套约束）。

import (
	"encoding/json"
	"fmt"
	"strings"
)

// mcToolSpec 从一个 OpenAI tool 定义里抽出我们真正需要的三样东西。
type mcToolSpec struct {
	Name        string
	Description string
	Parameters  json.RawMessage
}

// parseOpenAITools 从请求体里读 tools（缺省/空数组 → nil）。
//
// 只认 chat completions 的 `{"type":"function","function":{...}}` 形态；
// 其它形态（如内置 tool 名数组）直接忽略 —— 我们无法把它翻成 prompt 里可描述的 schema。
func parseOpenAITools(body []byte) []mcToolSpec {
	var env struct {
		Tools []struct {
			Type     string `json:"type"`
			Function struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				Parameters  json.RawMessage `json:"parameters"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil
	}
	out := make([]mcToolSpec, 0, len(env.Tools))
	for _, t := range env.Tools {
		if strings.TrimSpace(t.Function.Name) == "" {
			continue
		}
		out = append(out, mcToolSpec{
			Name:        t.Function.Name,
			Description: t.Function.Description,
			Parameters:  t.Function.Parameters,
		})
	}
	if len(out) == 0 {
		// 与注释一致：缺省 / 空数组 / 全是无效定义 → nil。
		// 调用方用 len(tools)>0 判断，空切片也能工作；nil 让「没传工具」在调试时一眼可见。
		return nil
	}
	return out
}

// mcToolsSystemPrompt 把工具清单转成一段系统提示。
func mcToolsSystemPrompt(tools []mcToolSpec) string {
	var b strings.Builder
	b.WriteString("【工具调用协议】你有以下工具可以调用：\n")
	for _, t := range tools {
		b.WriteString("- ")
		b.WriteString(t.Name)
		b.WriteString("(")
		if len(t.Parameters) > 0 {
			b.WriteString(string(t.Parameters))
		} else {
			b.WriteString("无参数")
		}
		b.WriteString(")")
		if strings.TrimSpace(t.Description) != "" {
			b.WriteString("  // ")
			b.WriteString(t.Description)
		}
		b.WriteString("\n")
	}
	b.WriteString("\n输出规则（必须严格遵守，违反即视为失败）：\n")
	b.WriteString("1) 需要调用工具时，只输出一行 JSON：")
	b.WriteString(`{"tool_calls":[{"name":"工具名","arguments":{...}}]}` + "\n")
	b.WriteString(`2) 不需要调用工具时，只输出：{"tool_calls":[]}` + "\n")
	b.WriteString("3) 不要输出任何解释、不要 markdown 代码块、不要在 JSON 前后加文字。\n")
	return b.String()
}

// parseMCToolCalls 从模型输出里解析工具调用。
//
// 返回 (calls, true) 表示「解析成功且确实要调工具」；解析成功但没有调用
// （tool_calls 为空数组）返回 (nil, true) —— 调用方据此区分
// 「模型说不调工具（可以直接当文本用）」与「格式没守住（当文本兜底）」。
func parseMCToolCalls(text string) ([]map[string]any, bool) {
	body, ok := extractJSONObject(text)
	if !ok {
		return nil, false
	}
	// 两种形态都认：本文件约定的 {name,arguments}，以及 OpenAI 原生
	// {id,type,function:{name,arguments:"json 字符串"}}（模型有时会照后者输出）。
	var env struct {
		ToolCalls []struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
			Type      string          `json:"type"`
			ID        string          `json:"id"`
			Function  *struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		return nil, false
	}
	if len(env.ToolCalls) == 0 {
		return nil, true // 明确表示"不调工具"
	}
	calls := make([]map[string]any, 0, len(env.ToolCalls))
	for i, c := range env.ToolCalls {
		name := strings.TrimSpace(c.Name)
		args := c.Arguments
		if name == "" && c.Function != nil {
			name = strings.TrimSpace(c.Function.Name)
			args = c.Function.Arguments
		}
		if name == "" {
			return nil, false // 名字都取不出来：不是可用调用
		}
		// OpenAI 规范里 function.arguments 是 **JSON 字符串**，不是对象。
		argStr := ""
		if len(args) > 0 {
			trimmed := strings.TrimSpace(string(args))
			if strings.HasPrefix(trimmed, `"`) {
				// 已经是字符串：解包
				var s string
				if err := json.Unmarshal(args, &s); err == nil {
					argStr = s
				} else {
					argStr = trimmed
				}
			} else {
				argStr = trimmed
			}
		}
		if argStr == "" {
			argStr = "{}"
		}
		id := strings.TrimSpace(c.ID)
		if id == "" || strings.HasPrefix(id, "call_") == false {
			id = fmt.Sprintf("call_mc_%d", i+1)
		}
		calls = append(calls, map[string]any{
			"id":   id,
			"type": "function",
			"function": map[string]any{
				"name":      name,
				"arguments": argStr,
			},
		})
	}
	return calls, true
}

// extractJSONObject 从可能夹着解释文字/代码围栏的输出里取出第一个完整的 JSON 对象。
//
// 为什么要自己扫括号：模型常常在 JSON 前面写一句"好的"，或者包一层 ```json。
// 直接 json.Unmarshal 整段会失败，而失败就意味着退化成纯文本（工具调用丢失）。
// 扫的时候跳过字符串内的括号，否则参数里出现 "}" 就会提前截断。
func extractJSONObject(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, "```"); i >= 0 {
		s = s[i+3:]
		s = strings.TrimPrefix(s, "json")
		s = strings.TrimPrefix(s, "JSON")
		if j := strings.Index(s, "```"); j >= 0 {
			s = s[:j]
		}
		s = strings.TrimSpace(s)
	}
	start := strings.Index(s, "{")
	if start < 0 {
		return "", false
	}
	depth := 0
	inStr := false
	esc := false
	for i := start; i < len(s); i++ {
		ch := s[i]
		if esc {
			esc = false
			continue
		}
		if ch == '\\' {
			esc = true
			continue
		}
		if ch == '"' {
			inStr = !inStr
			continue
		}
		if inStr {
			continue
		}
		switch ch {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[start : i+1], true
			}
		}
	}
	return "", false
}
