package server

// rawOpenAISSE.go 标准 OpenAI 兼容域的 **SSE 原样透传**（3.83）。
//
// ──为什么必须原样透传，而不是"sink 重新组装" ──────────────────────
//
// xhxChat / lobChat 之前走的是 openAIDeltas(ev.Data) → sink.emitDelta()，
// 那个函数只挑 content / reasoning_content 三类文本。
// 结果是：**上游明明返回了 tool_calls，网关转写时把它丢了**。
//
// 实测铁证（2026-12-12，xiaohuanxiong:sn-minimax-m4）：
//
//	直接打上游 /llm/v2/chat/completions 带 tools：
//	  finish_reason = "tool_calls"
//	  tool_calls    = [{function:{name:"get_weather", arguments:'{"city":"北京"}'}}]
//
// 但经过网关后客户端只看到空 content —— 工具帧在 openAIDeltas 里被过滤掉了。
//
// 这两个域是标准 OpenAI 协议，上游的 SSE 帧**本来就是**客户端要的格式，
// 正确做法是原样转发每个 data 帧，网关只在旁边"偷看"usage 与 finish_reason，
// 不重建、不挑选字段。这样：
//
//	· tool_calls / tool_choice 原样到达客户端
//	· 未来的新字段（multimodal / annotations / ...）自动兼容
//	· 不会再出现"上游支持但网关吃掉"的静默失败
//
// ──非流式怎么办 ────────────────────────────────────────────────────
//
// 这两个域的上游一律 stream=true（patchChatBody 强制），所以即使客户端
// 传 stream:false，网关读到的仍是 SSE。非流式响应在本函数里**聚合**成
// 一个完整的 chat.completion 再回给客户端，tool_calls 也要聚进去。
//
// 为避免重复实现 OpenAI 的聚合逻辑，非流式仍走 sink（它已有 emitToolCalls
// / finishToolCalls），但流式走原样透传。两条路径各自独立，互不干扰。

import (
	"encoding/json"
	"io"
	"net/http"
	"workbuddy2api/internal/sserelay"
)

// relayRawSSE 把上游 SSE 流原样转写给客户端，同时旁路抽 usage/finish_reason。
//
// 返回 (usageRaw, finishReason)：
//
//	usageRaw     最后一个非 null 的 usage JSON（给记账用）
//	finishReason 最后一个非空 finish_reason（"tool_calls" / "stop" / ...）
//
// 调用方负责设置响应头（Content-Type: text/event-stream 等）与 [DONE] 之后
// 的收尾；本函数只在读到 data:[DONE] 时停止转发。
// relayRawSSE 兼容旧调用点（3.83）。
//
// 实现已统一到 internal/sserelay.Relay；本函数只做转发。
// 保留这层是为了让 openai_domains_handler.go 的调用点不用大改。
func relayRawSSE(w http.ResponseWriter, r io.Reader, flusher http.Flusher) (json.RawMessage, string) {
	return sserelay.Relay(w, r, flusher)
}
