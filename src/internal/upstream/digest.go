package upstream

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// bigBodyThreshold 超大请求体阈值（字节）。超过即在摘要里打 BIG_BODY。
//
// 取 256KB 的理由：实测触发上游 6004 模型级用量限流的请求是 1.1MB / 391 条消息；
// 正常对话轮次远小于此。定在 256KB 能在"还只是偏大"时就预警，而不是等限流发生。
const bigBodyThreshold = 256 << 10

// reqDigest 出站请求体的**结构摘要**：只记「形状」，不记内容。
//
// ── 为什么需要它 ──────────────────────────────────────────────
// 上游 11133（model_param_invalid）此前无迹可查：日志只有错误 body，看不到
// **我们发出去的是什么**。同一个模型，手发最小请求能 200，真实请求却 11133 ——
// 说明差异在请求形态里（多模态 part？tool 定义？reasoning 参数？），但没有
// 出站侧的记录，只能靠猜。
//
// 本摘要就是为这个场景设计的：11133 一出现，日志同时给出「哪个字段可疑」。
//
// ── 隐私与体积边界（硬约束）──────────────────────────────────
//   - **绝不落用户文本**：只记条数、类型名、长度。message 内容、system 提示词、
//     tool 描述全部不入日志（反代网关的日志不该成为对话泄露面）。
//   - 字段名白名单 + 有序输出：日志可 diff、可 grep，不随 JSON map 顺序抖动。
//   - 单行、定长上限：异常请求（几万条 message）不会把日志刷爆。
func reqDigest(body []byte) string {
	if len(body) == 0 {
		return "empty"
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		// 解析失败本身就是强信号（上游多半也会 400）：只记长度与首字节类别。
		return fmt.Sprintf("UNPARSABLE bytes=%d", len(body))
	}

	var b strings.Builder
	// 固定顺序输出，便于 diff —— 不遍历 map。
	b.WriteString(fmt.Sprintf("bytes=%d", len(body)))
	// 超大请求体显式标出来（2.25 加）：实测 1,143,475 字节 / 391 条消息的请求会触发
	// 上游 6004 模型级用量限流，而单纯一个 bytes=N 在看日志时要自己数位数才发现异常。
	if len(body) > bigBodyThreshold {
		b.WriteString(" BIG_BODY")
	}

	if v, ok := obj["model"]; ok {
		b.WriteString(fmt.Sprintf(" model=%v", v))
	}
	if v, ok := obj["stream"]; ok {
		b.WriteString(fmt.Sprintf(" stream=%v", v))
	}

	// messages：条数 + 角色序列（截断）+ 是否含非文本 part。
	// 角色序列能暴露"首条不是 system"这类形态问题，长度能暴露异常膨胀。
	if msgs, ok := obj["messages"].([]any); ok {
		b.WriteString(fmt.Sprintf(" msgs=%d", len(msgs)))
		roles := make([]string, 0, len(msgs))
		nonText := 0
		partTypes := map[string]int{}
		// nilContent 计数拆两类 —— 见下方 case nil 的说明。
		nilSuspicious := 0 // 可疑：既无 tool_calls 也无 name，content 却是 null
		emptyContent := 0  // 纯空白字符串 content
		for i, m := range msgs {
			mm, ok := m.(map[string]any)
			if !ok {
				continue
			}
			role, _ := mm["role"].(string)
			if i < 8 { // 只记前 8 条角色，避免长会话刷屏
				roles = append(roles, role)
			}
			switch c := mm["content"].(type) {
			case string:
				if role != "tool" && strings.TrimSpace(c) == "" {
					// 非 tool 角色的空字符串 content：上游常视为非法参数。
					emptyContent++
				}
			case []any:
				for _, p := range c {
					pp, ok := p.(map[string]any)
					if !ok {
						continue
					}
					t, _ := pp["type"].(string)
					if t == "" {
						t = "?" // 空 type 是最常见的参数错误形态，必须显式记出来
					}
					if t != "text" {
						nonText++
						partTypes[t]++
					}
				}
			case nil:
				// ★ content=null 不能一律报"异常"（2.25 修正的误报）。
				//
				// 按 OpenAI 规范，**带 tool_calls 的 assistant 消息 content 本就该是 null**，
				// tool 角色消息也常只有 tool_call_id 而无 content —— 这些是**合法形态**。
				// 此前一律打 [content=nil!]，于是在正常的工具调用循环（实测 391 条消息里
				// 74 条 assistant/tool）上刷出 74 个感叹号，把"可疑"信号淹没了。
				//
				// 只有两种才值得记：
				//   - user/system 角色的 null（用户消息没内容 = 上游必拒）；
				//   - 既无 tool_calls 也无 name 的 null（连工具痕迹都没有，形态可疑）。
				_, hasToolCalls := mm["tool_calls"]
				name, hasName := mm["name"].(string)
				suspicious := role == "user" || role == "system" ||
					(!hasToolCalls && (!hasName || name == ""))
				if suspicious {
					nilSuspicious++
				}
			}
		}
		b.WriteString(" roles=" + strings.Join(roles, ","))
		if nilSuspicious > 0 {
			b.WriteString(fmt.Sprintf(" nilContentSuspicious=%d", nilSuspicious))
		}
		if emptyContent > 0 {
			b.WriteString(fmt.Sprintf(" emptyTextContent=%d", emptyContent))
		}
		if nonText > 0 {
			keys := make([]string, 0, len(partTypes))
			for k := range partTypes {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			parts := make([]string, 0, len(keys))
			for _, k := range keys {
				parts = append(parts, fmt.Sprintf("%s×%d", k, partTypes[k]))
			}
			b.WriteString(fmt.Sprintf(" nonTextParts=%d(%s)", nonText, strings.Join(parts, ",")))
		}
		// 首条角色：ensureConsoleSystem 是否真的补上 system，看这个。
		if len(msgs) > 0 {
			if mm, ok := msgs[0].(map[string]any); ok {
				if r, ok := mm["role"].(string); ok {
					b.WriteString(" firstRole=" + r)
				}
			}
		}
	}

	// tools / tool_choice：tool 定义里一个不支持的字段就能整套被拒。
	if t, ok := obj["tools"].([]any); ok {
		b.WriteString(fmt.Sprintf(" tools=%d", len(t)))
	}
	if v, ok := obj["tool_choice"]; ok {
		b.WriteString(fmt.Sprintf(" tool_choice=%v", compactAny(v)))
	}

	// 思考/推理参数：本项目会主动注入或删改（thinking.go / payload.go），
	// 是最可能因模型而异被拒的一组字段。
	for _, k := range []string{"thinking", "reasoning_effort", "reasoning", "enable_thinking"} {
		if v, ok := obj[k]; ok {
			b.WriteString(fmt.Sprintf(" %s=%v", k, compactAny(v)))
		}
	}

	// 采样/长度参数：max_tokens 与 max_completion_tokens 各模型接受度不同。
	for _, k := range []string{"max_tokens", "max_completion_tokens", "temperature", "top_p"} {
		if v, ok := obj[k]; ok {
			b.WriteString(fmt.Sprintf(" %s=%v", k, compactAny(v)))
		}
	}

	// 其余顶层键名（只记名不记值）：暴露"我们多发了什么意料之外的字段"。
	known := map[string]bool{
		"model": true, "stream": true, "messages": true, "tools": true,
		"tool_choice": true, "thinking": true, "reasoning_effort": true,
		"reasoning": true, "enable_thinking": true, "max_tokens": true,
		"max_completion_tokens": true, "temperature": true, "top_p": true,
	}
	var extra []string
	for k := range obj {
		if !known[k] {
			extra = append(extra, k)
		}
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		b.WriteString(" otherKeys=" + strings.Join(extra, ","))
	}
	return b.String()
}

// compactAny 把任意 JSON 值压成单行短串（对象/数组只记形状，不展开内容）。
// 上限 80 字符：这些字段本身都该是短标量，超长说明形态异常，截断即可。
func compactAny(v any) string {
	var s string
	switch t := v.(type) {
	case string:
		s = t
	case float64, bool:
		s = fmt.Sprintf("%v", t)
	case nil:
		s = "null"
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		s = fmt.Sprintf("{keys:%s}", strings.Join(keys, ","))
	case []any:
		s = fmt.Sprintf("[len:%d]", len(t))
	default:
		s = "?"
	}
	return truncate(s, 80)
}
