package sserelay

// relay.go 原样转发 SSE 到客户端，同时旁路抽 usage / finish_reason（3.83）。
//
// ──为什么"原样转发" ────────────────────────────────────────────────
//
// 标准 OpenAI 兼容上游返回的 SSE 帧**本来就是**客户端要的格式。
// 网关如果"挑字段重组"（以前用 openAIDeltas 只挑 content/reasoning），
// 就会静默丢掉 tool_calls / annotations / 未来新字段 ——
// 实测小浣熊回了 finish_reason=tool_calls + get_weather 工具调用，
// 客户端却什么都看不到，就是被重组逻辑吃了。
//
// 正确做法：逐行原样写给客户端，网关只在旁边"偷看"usage 用于记账。

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// Relay 把 r 里的 SSE 原样写到 w，旁路返回 (usage, finishReason)。
//
// 调用方负责：
//   - 设置响应头（Content-Type: text/event-stream 等）
//   - 自己写结尾的 "data: [DONE]\n\n"（如果上游没带）
//
// 本函数遇到 "[DONE]" 会停止转发（但不自己写 DONE，保持调用方可控）。
func Relay(w http.ResponseWriter, r io.Reader, flusher http.Flusher) (json.RawMessage, string) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, bufferInit), bufferMax)

	var usage json.RawMessage
	var reason string
	for sc.Scan() {
		line := sc.Text()

		// 原样转发每一行（含空行 / 心跳注释 / data 前缀）。
		if _, err := io.WriteString(w, line+"\n"); err != nil {
			return usage, reason
		}
		if flusher != nil {
			flusher.Flush()
		}

		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		// 旁路解析：只偷看 usage / finish_reason，不改写任何字段。
		var ch struct {
			Usage   json.RawMessage `json:"usage"`
			Choices []struct {
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(data), &ch); err != nil {
			continue
		}
		if len(ch.Usage) > 0 && string(ch.Usage) != "null" {
			usage = ch.Usage
		}
		for _, c := range ch.Choices {
			if c.FinishReason != "" {
				reason = c.FinishReason
			}
		}
	}
	return usage, reason
}