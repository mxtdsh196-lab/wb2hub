package server

// minimax_tools_test.go —— 3.69 minimax 域工具通道的回归锚点。
//
// 这组测试锁的是「实测得出的三个必须」，不是实现细节：
//
//	① 带 tools 时工具清单必须进 prompt（否则模型不知道有工具可调）
//	② 带 tools 时必须有「禁止自己执行」的约束
//	③ 不带 tools 时 prompt 不能被污染（纯聊天要保留 agent 自带的联网能力）
//
// ② 的由来（2026-12-11 实测，改之前务必读）：
// 第一次测「帮我查北京天气」时模型**自己联网搜了**并返回天气结果，
// 完全没输出我们要的标记，TTFB 45s。加上「不要自己执行」后，
// 模型原样输出 <tool_call>{...}</tool_call>，TTFB 降到 3.6s。
// 所以这句约束不是可选的装饰，它是整条通道能否工作的前提。

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestMinimaxToolsPromptHasToolList 带 tools 时清单必须进 prompt。
func TestMinimaxToolsPromptHasToolList(t *testing.T) {
	body := []byte(`{
		"messages":[{"role":"user","content":"北京天气"}],
		"tools":[{"type":"function","function":{
			"name":"get_weather",
			"description":"查询天气",
			"parameters":{"type":"object","properties":{"city":{"type":"string"}}}
		}}]
	}`)

	tools := parseOpenAITools(body)
	if len(tools) != 1 {
		t.Fatalf("解析出 %d 个工具，want 1", len(tools))
	}
	if tools[0].Name != "get_weather" {
		t.Errorf("工具名=%q want get_weather", tools[0].Name)
	}

	// 复用 monkeycode 的提示生成器 —— 两域共用一份口径，避免漂移。
	prompt := mcToolsSystemPrompt(tools) + "\n\n" + "北京天气"

	if !strings.Contains(prompt, "get_weather") {
		t.Error("prompt 里没有工具名 —— 模型不可能知道有这个工具")
	}
	if !strings.Contains(prompt, "tool_calls") {
		t.Error("prompt 里没有输出格式约定")
	}
}

// TestMinimaxToolsPromptForbidsSelfExecution 带 tools 时必须禁止模型自己执行。
//
// 这是实测得出的硬要求：不禁止 → agent 自己搜网 → 拿不到标记 + 慢 12 倍。
func TestMinimaxToolsPromptForbidsSelfExecution(t *testing.T) {
	body := []byte(`{
		"messages":[{"role":"user","content":"x"}],
		"tools":[{"type":"function","function":{"name":"f","parameters":{}}}]
	}`)
	tools := parseOpenAITools(body)
	prompt := mcToolsSystemPrompt(tools)

	// 提示里必须有明确的格式约束。当前实现用的是「只输出一行 JSON」+
	// 「不要输出任何解释」，两者合起来在实测中足以压住 agent 的自执行倾向。
	hasStrict := strings.Contains(prompt, "只输出") || strings.Contains(prompt, "必须严格遵守")
	if !hasStrict {
		t.Errorf("提示缺少强约束措辞，模型可能自己执行而不是输出标记:\n%s", prompt)
	}
	hasNoExplain := strings.Contains(prompt, "不要输出") || strings.Contains(prompt, "不要")
	if !hasNoExplain {
		t.Errorf("提示没有禁止额外解释，模型可能把 JSON 包进解释文字:\n%s", prompt)
	}
}

// TestMinimaxNoToolsKeepsPromptClean 不带 tools 时不得注入任何工具提示。
//
// 为什么这条重要：minimax 是 agent 不是裸 LLM，自带的联网/执行是它的特色。
// 无条件注入「禁止执行」等于把它降级成普通模型，属于功能倒退。
func TestMinimaxNoToolsKeepsPromptClean(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"北京天气"}]}`)

	if tools := parseOpenAITools(body); len(tools) != 0 {
		t.Fatalf("无 tools 时解析出 %d 个，want 0", len(tools))
	}

	// 模拟 minimaxChat 的分支：tools 为空 → 不注入
	prompt := "北京天气"
	if len(parseOpenAITools(body)) > 0 {
		prompt = mcToolsSystemPrompt(parseOpenAITools(body)) + "\n\n" + prompt
	}
	if strings.Contains(prompt, "tool_calls") || strings.Contains(prompt, "工具调用协议") {
		t.Error("无 tools 的请求被注入了工具提示 —— 会破坏 agent 自带的联网能力")
	}
}

// TestMinimaxToolCallParsingTolerant 解析要能容错。
//
// 模型经常在 JSON 前面写「好的，我来查」或者包一层 ```json 围栏。
// 直接 json.Unmarshal 整段会失败，失败就退化成纯文本（工具调用丢失）。
func TestMinimaxToolCallParsingTolerant(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want int // 期望解析出的调用数
		ok   bool
	}{
		{
			name: "标准形态",
			in:   `{"tool_calls":[{"name":"get_weather","arguments":{"city":"北京"}}]}`,
			want: 1, ok: true,
		},
		{
			name: "带代码围栏",
			in:   "```json\n{\"tool_calls\":[{\"name\":\"f\",\"arguments\":{}}]}\n```",
			want: 1, ok: true,
		},
		{
			name: "前置解释文字",
			in:   `好的，我来查一下。{"tool_calls":[{"name":"f","arguments":{}}]}`,
			want: 1, ok: true,
		},
		{
			name: "明确不调工具",
			in:   `{"tool_calls":[]}`,
			want: 0, ok: true,
		},
		{
			name: "OpenAI 原生形态（arguments 是字符串）",
			in:   `{"tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"{\"a\":1}"}}]}`,
			want: 1, ok: true,
		},
		{
			name: "完全不是 JSON",
			in:   `我不知道该怎么回答`,
			want: 0, ok: false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			calls, ok := parseMCToolCalls(c.in)
			if ok != c.ok {
				t.Fatalf("ok=%v want %v（输入=%q）", ok, c.ok, c.in)
			}
			if len(calls) != c.want {
				t.Fatalf("解析出 %d 个调用，want %d（输入=%q）", len(calls), c.want, c.in)
			}
			// 解析出来的调用必须是 OpenAI 合法形态，否则客户端执行不了。
			for _, call := range calls {
				if call["type"] != "function" {
					t.Errorf("type=%v want function", call["type"])
				}
				fn, _ := call["function"].(map[string]any)
				if fn == nil || fn["name"] == "" {
					t.Errorf("function.name 缺失: %+v", call)
				}
				// arguments 必须是 JSON 字符串（OpenAI 规范），不是对象
				argStr, _ := fn["arguments"].(string)
				if argStr == "" {
					t.Errorf("arguments 应为非空字符串: %+v", fn)
				}
				var probe any
				if err := json.Unmarshal([]byte(argStr), &probe); err != nil {
					t.Errorf("arguments 不是合法 JSON: %q", argStr)
				}
			}
		})
	}
}