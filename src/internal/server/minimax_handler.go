// minimax_handler.go MiniMax 域分流：realm=="minimax" 的请求走 MiniMax Code
// 上游契约（三签名 + 建会话 + agent-stream 域 SSE）。
//
// ── 与 trae/qoder/codearts 分流的同构之处 ──────────────────────────────
//
//	· 同一账号池（Realm()=="minimax"）、同一粘性路由、同一 OpenAI 兼容入口；
//	· 全链路（建会话 → 发消息 → 消费 SSE）在 minimaxChat 内完成；
//	· 成功时流已透传（返回 nil），失败返回 *upstream.Error 交主循环走冷却/换号。
//
// ── 与其它四域的实质差异 ──────────────────────────────────────────────
//
//  1. **两段式**：每次请求先 `POST /agent/{id}/session` 建会话，再
//     `POST /session/{sid}/message` 发消息。会话是一次性的（网关无状态）。
//  2. **发消息换域名**：建会话在 agent.minimax.cn，发消息必须去
//     agent-stream.minimax.cn。打到 agent 域也能通，但那是另一个入口（不挂
//     渲染/工具通道）——这种差异不报错，只在"该出东西却没出"时才暴露。
//  3. **HTTP 200 不等于成功**：积分不足长这样（HTTP 仍是 200）：
//     `{"type":2,"agent_message":{"msg_content":"50110:insufficient balance",
//     "finish_reason":"error"}}`。所以必须扫事件体，不能只看状态码。
//  4. **请求历史必须压平**：上游一条 message 只有一个 content 字符串，没有
//     OpenAI 的 messages 数组。网关把 messages 压成带角色标记的转录文本。
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/minimax"
	"workbuddy2api/internal/upstream"
)

// minimaxChat MiniMax 域 chat 全链路。
//
// 成功时已向客户端写出完整响应（流式或聚合后的非流式），返回 nil。
// 失败时返回 *upstream.Error，主循环据此冷却账号并轮转下一个。
//
// 参数 stream 决定输出形态；上游那边一律是流式 SSE。
func (h *Handler) minimaxChat(ctx context.Context, w http.ResponseWriter,
	acct *auth.Auth, body []byte, model string, stream bool, st *chatStat) error {

	cred, ok := minimaxCredOf(acct)
	if !ok {
		return &upstream.Error{
			Kind: upstream.ErrSessionDead, Status: http.StatusServiceUnavailable,
			Msg: "minimax credential not usable (re-login required)",
		}
	}
	// 对话前主动续期（access 只有 12 小时）。续期失败不阻断——回落旧凭据。
	cred = h.ensureMinimaxCredential(ctx, acct, cred)

	prompt, err := minimaxPromptFromBody(body)
	if err != nil {
		return &upstream.Error{
			Kind: upstream.ErrBadParams, Status: http.StatusBadRequest,
			Msg: "minimax: " + err.Error(),
		}
	}

	// 3.69 tool channel (prompt-level adaptation, same shape as monkeycode).
	//
	// Why prompt: minimax msg_content carries plain text only; the session/message
	// bodies have no tools field, so OpenAI tools would be silently dropped.
	// But the model CAN follow the format - measured 2026-12-11: once told not to
	// execute anything itself, it emits the marker verbatim, and TTFB drops from
	// 45s to 3.6s (skipping the whole agent tool-chain startup).
	//
	// Why only when tools are present: plain chat keeps the agent's built-in
	// search/exec ability - that is minimax's own feature. Disabling it always
	// would demote this realm to a plain LLM. Only switch to text mode when the
	// client explicitly asks for tools.
	tools := parseOpenAITools(body)
	bufferTools := len(tools) > 0
	if bufferTools {
		// 用 minimax 专用提示（带硬禁令），不用 monkeycode 那个软措辞版本。
		// 实测：软措辞下模型会自己联网搜，tool_calls 永远为空。详见
		// minimax_tools_prompt.go 头注的两组对照数据。
		prompt = minimaxToolsPrompt(tools) + "\n\n" + prompt
		prompt = appendMinimaxToolsTail(prompt, tools) // ★3.89：末尾再提醒一次，防长对话稀释
	}

	sink := newMinimaxSink(w, model, stream)
	cli := &minimax.Client{}

	// With tools we must buffer the whole turn before deciding "text or tool call":
	// we only know it is a call after the full JSON arrives, and a frame once sent
	// cannot be recalled (the JSON would show up as user-visible text).
	var toolBuf strings.Builder
	onText := func(txt string) {
		if bufferTools {
			toolBuf.WriteString(txt)
			return
		}
		if sink.err == nil {
			sink.err = sink.emitDelta(txt)
		}
	}

	err = h.minimaxTurnWith(ctx, cli, cred, model, prompt, sink, onText)

	// 401 后先续期重放一次，再判 session_dead（与 qoder 同纪律，见
	// qoder_handler.go 的 post-401 注释：一次误判就能把一个可自愈的号禁用掉）。
	//
	// 只在「一个字节都没写给客户端」时重放：流一旦开始就改不了结果，
	// 重放只会让客户端收到两段拼接输出。
	if err != nil && !sink.wroteHead && isMinimaxUnauthorized(err) &&
		strings.TrimSpace(cred.RefreshToken) != "" {
		if next, ok, rerr := minimaxRefreshShared(ctx, acct, cred); ok {
			if rerr != nil {
				log.Printf("WARN: [minimax] post-401 refresh ok but %v acct=%s（用内存新 token 重放）",
					rerr, shortUID(cred.RealUserID))
			}
			sink2 := newMinimaxSink(w, model, stream)
			if err2 := h.minimaxTurn(ctx, cli, next, model, prompt, sink2); err2 == nil {
				log.Printf("[minimax] recovered after post-401 refresh acct=%s", shortUID(next.RealUserID))
				sink2.finish()
				return nil
			} else {
				err = err2
				sink = sink2
			}
		} else {
			log.Printf("WARN: [minimax] post-401 refresh failed acct=%s: %v", shortUID(cred.RealUserID), rerr)
		}
	}

	if err != nil {
		var merr *minimax.Error
		if errors.As(err, &merr) {
			// 已经写过头就**不能**把错误抛给主循环：头已发、状态码改不了，
			// 主循环会在末尾再写一次错误体 → superfluous WriteHeader + 污染客户端。
			// 正确处置是在这里收尾返回 nil（与 qoder 3.12 的修复同构）。
			if sink.wroteHead {
				log.Printf("WARN: [minimax] stream already started, cannot change status acct=%s kind=%v: %s",
					shortUID(cred.RealUserID), merr.Kind, merr.Msg)
				sink.finish()
				return nil
			}
			return &upstream.Error{
				Kind:   minimaxErrToUpstream(merr.Kind),
				Status: httpStatusFor(merr.Status),
				Msg:    merr.Msg,
			}
		}
		return err // 传输层错误：交主循环走 transport 抖动换号分支
	}

	// 3.69: with tools we buffered the whole turn - decide now.
	//
	// Two outcomes only:
	//   parsed && len(calls)>0 -> emit tool_calls frames, finish_reason=tool_calls
	//   anything else          -> treat the buffer as plain text
	//
	// Why "anything else" falls back to text instead of erroring: a model that
	// broke the format still produced something the user can read. Pretending it
	// was a tool call would be worse - the client would execute a tool with
	// arguments we guessed. Same discipline as monkeycode_tools.go.
	if bufferTools {
		calls, ok := parseMCToolCalls(toolBuf.String())
		if ok && len(calls) > 0 {
			if sink.err == nil {
				sink.err = sink.emitToolCalls(calls)
			}
			sink.finishToolCalls(sink.used)
			return sink.err
		}
		// Not a call: flush the buffer as normal text so the user still sees it.
		if text := toolBuf.String(); text != "" {
			if sink.err == nil {
				sink.err = sink.emitDelta(text)
			}
		}
	}

	sink.finish()
	return nil
}

// minimaxTurn 建会话 + 发消息一次回合。
func (h *Handler) minimaxTurn(ctx context.Context, cli *minimax.Client,
	cred minimax.Credential, model, prompt string, sink *minimaxSink) error {
	// onChunk has no error channel (the minimax callback is func(string)), so write
	// failures are parked on sink and judged by the caller after the turn ends.
	return h.minimaxTurnWith(ctx, cli, cred, model, prompt, sink, func(txt string) {
		if sink.err == nil {
			sink.err = sink.emitDelta(txt)
		}
	})
}

// minimaxTurnWith is minimaxTurn with "what to do with each text chunk" injected.
//
// 3.69 extracted this variant for exactly one reason: the tool channel needs to
// buffer first and decide later. With tools we cannot stream frames as chunks
// arrive (the JSON would be rendered as body text); we must collect the whole
// turn and then choose between emitting text and emitting tool_calls.
// Injecting onText is the smallest possible change - the alternative would be a
// bufferTools branch inside minimaxTurn, which would make the plain-chat path
// pay for a check it never needs.
func (h *Handler) minimaxTurnWith(ctx context.Context, cli *minimax.Client,
	cred minimax.Credential, model, prompt string, sink *minimaxSink,
	onText func(string)) error {

	sid, err := cli.CreateSession(ctx, cred, cred.AgentID, model)
	if err != nil {
		return err
	}
	// 3.69: 把上游上报的用量交给 sink，finish() 时输出成 usage 块。
	// 之前这里丢掉返回值，导致 usage 永远为空（consumeSSE 虽然解析了，但没人接）。
	res, err := cli.SendMessage(ctx, cred, sid, prompt, onText)
	if res != nil {
		sink.used = res.Used
		sink.size = res.Size
	}
	if err != nil {
		return err
	}
	return sink.err
}

// isMinimaxUnauthorized 判断这次失败是不是"凭证层面的未授权"（值得先续期重试）。
func isMinimaxUnauthorized(err error) bool {
	var merr *minimax.Error
	if !errors.As(err, &merr) {
		return false
	}
	return merr.Kind == minimax.ErrSessionDead
}

// minimaxErrToUpstream 把 minimax.ErrKind 映射到主网关的错误分类。
//
//	ErrHardCredit  → ErrBadParams   积分不足：换号**有用**（别的号有额度），
//	                                但不罚当前号 —— 这不是账号坏了，是今天的额度用完了。
//	ErrSoftRate    → ErrServer      429：可重试
//	ErrSessionDead → ErrSessionDead 凭证失效：冷却/判死
//	ErrServer      → ErrServer
//	ErrClient      → ErrClient      参数/签名问题
//
// 与 qoder 的 PlanLimit→ErrBadParams 同纪律：额度类错误绝不喂连败计数。
func minimaxErrToUpstream(k minimax.ErrKind) upstream.ErrKind {
	switch k {
	case minimax.ErrHardCredit:
		return upstream.ErrBadParams
	case minimax.ErrSoftRate:
		return upstream.ErrServer
	case minimax.ErrSessionDead:
		return upstream.ErrSessionDead
	case minimax.ErrServer:
		return upstream.ErrServer
	case minimax.ErrClient:
		return upstream.ErrClient
	default:
		return upstream.ErrNone
	}
}

// minimaxPromptFromBody 把 OpenAI 请求体压平成上游要的单条 content 字符串。
//
// ── 为什么必须压平 ────────────────────────────────────────────────
//
// 上游一条 message 只有一个 content 字符串（实测请求体是
// `{"content":...,"turn_id":...,"worktreeMode":false}`，**没有 messages 数组**，
// 也没有 system 角色）。所以要由网关把整段对话渲染成文本。
//
// 格式取「角色标记 + 原文」的朴素转录：MiniMax 的 agent 本身就是读任务描述的，
// 这种形态它读得懂；不注入任何指令性前缀（不替用户改写 prompt）。
//
// 多模态 content（[{type:"text"},{type:"image_url"}]）只取文本部分，图片显式
// 标注为 `[image omitted]` —— **不静默丢弃**，否则模型会以为用户没发图。
func minimaxPromptFromBody(body []byte) (string, error) {
	var req struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return "", fmt.Errorf("unparsable request body: %w", err)
	}
	if len(req.Messages) == 0 {
		return "", errors.New("empty messages")
	}
	var b strings.Builder
	for _, m := range req.Messages {
		txt := minimaxContentText(m.Content)
		if strings.TrimSpace(txt) == "" {
			continue
		}
		role := strings.TrimSpace(m.Role)
		if role == "" {
			role = "user"
		}
		b.WriteString("[")
		b.WriteString(role)
		b.WriteString("]\n")
		b.WriteString(txt)
		b.WriteString("\n\n")
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return "", errors.New("messages 里没有可发送的文本内容")
	}
	return out, nil
}

// minimaxContentText 从 OpenAI content（字符串或分片数组）里取纯文本。
func minimaxContentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return ""
	}
	var b strings.Builder
	for _, p := range parts {
		switch p.Type {
		case "text", "input_text", "":
			if p.Text != "" {
				if b.Len() > 0 {
					b.WriteString("\n")
				}
				b.WriteString(p.Text)
			}
		case "image_url", "input_image":
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString("[image omitted]")
		}
	}
	return b.String()
}

// minimaxSink 把上游文本块转成 OpenAI 帧写回客户端。
//
// 流式：逐块写 SSE（首块才写响应头）。
// 非流式：累积 content，finish() 时一次性写 JSON。
type minimaxSink struct {
	w         http.ResponseWriter
	model     string
	stream    bool
	flusher   http.Flusher
	canFlush  bool
	wroteHead bool
	content   strings.Builder
	// err客户端写失败（断连）后的第一个错误。onChunk签名是 func(string)，
	//没有回传错误的通道，所以在这里兜住，回合结束后统一判。
	err error
	// toolCalls 非流式下要一次性输出的工具调用（流式直接写帧，不留存）。
	toolCalls []map[string]any
	// reasoning 思考链累积（只有 monkeycode 域会填：它的上游把推理作为
	// agent_thought_chunk 单独推下来）。非流式收尾时写进 message.reasoning_content。
	reasoning strings.Builder
	// used / size 上游上报的上下文用量（3.69）。
	//
	// 由调用方在回合结束后写入（值来自 StreamResult.Used/Size），
	// finish() 时输出成 OpenAI 的 usage 块。此前这两个数被 consumeSSE
	// 丢掉，客户端完全看不到用量。
	used int
	size int
}

func newMinimaxSink(w http.ResponseWriter, model string, stream bool) *minimaxSink {
	f, ok := w.(http.Flusher)
	return &minimaxSink{w: w, model: model, stream: stream, flusher: f, canFlush: ok}
}

// emitDelta 收到一块文本。
func (s *minimaxSink) emitDelta(txt string) error {
	if txt == "" {
		return nil
	}
	s.content.WriteString(txt)
	if !s.stream {
		return nil
	}
	s.ensureHead()
	return s.writeFrame(map[string]any{
		"object":  "chat.completion.chunk",
		"model":   s.model,
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": txt}, "finish_reason": nil}},
	})
}

// ensureHead 首次输出时才写响应头。
func (s *minimaxSink) ensureHead() {
	if s.wroteHead {
		return
	}
	s.wroteHead = true
	s.w.Header().Set("Content-Type", "text/event-stream")
	s.w.Header().Set("Cache-Control", "no-cache")
	s.w.Header().Set("X-Accel-Buffering", "no")
	s.w.WriteHeader(http.StatusOK)
	if s.canFlush {
		s.flusher.Flush()
	}
}

func (s *minimaxSink) writeFrame(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := s.w.Write([]byte("data: " + string(b) + "\n\n")); err != nil {
		return err
	}
	if s.canFlush {
		s.flusher.Flush()
	}
	return nil
}

// emitReasoningDelta 输出一段思考链（delta.reasoning_content）。
//
// 为什么用 reasoning_content 这个字段名：本工程其它域（cn/global）回填的就是它，
// Operit 也按这个字段展示思考过程。换名字会让客户端把它当正文显示。
//
// 非流式不逐帧写，只累积，由 finish 一次性塞进 message。
func (s *minimaxSink) emitReasoningDelta(txt string) error {
	if txt == "" {
		return nil
	}
	s.reasoning.WriteString(txt)
	if !s.stream {
		return nil
	}
	s.ensureHead()
	return s.writeFrame(map[string]any{
		"object": "chat.completion.chunk",
		"model":  s.model,
		"choices": []any{map[string]any{
			"index":         0,
			"delta":         map[string]any{"reasoning_content": txt},
			"finish_reason": nil,
		}},
	})
}

// emitToolCalls 输出一次工具调用。
//
// 用途：monkeycode 域的「prompt 级工具适配层」（见 monkeycode_tools.go）。
// 为什么写在 minimaxSink 而不是另起一套写出器：工具帧与文本帧共用同一个
// responseWriter、同一个 head/DONE 收尾，换地方再写一遍必然出现两条不一致的帧。
//
// 流式按 OpenAI 增量语义发：每个调用一个 chunk（带 index/id/type/function）。
// 非流式只记下来，由 finishToolCalls 一次性输出。
func (s *minimaxSink) emitToolCalls(calls []map[string]any) error {
	if len(calls) == 0 {
		return nil
	}
	if !s.stream {
		s.toolCalls = calls
		return nil
	}
	s.ensureHead()
	for i, c := range calls {
		if err := s.writeFrame(map[string]any{
			"object": "chat.completion.chunk",
			"model":  s.model,
			"choices": []any{map[string]any{
				"index": 0,
				"delta": map[string]any{"tool_calls": []any{map[string]any{
					"index":    i,
					"id":       c["id"],
					"type":     "function",
					"function": c["function"],
				}}},
				"finish_reason": nil,
			}},
		}); err != nil {
			return err
		}
	}
	return nil
}

// finishToolCalls 收尾（finish_reason=tool_calls）。
//
// used 是上游报的上下文占用量：只填 total_tokens，不编 prompt/completion 拆分
// （上游给的就是 used/size 两个数，拆不出来）。
func (s *minimaxSink) finishToolCalls(used int) {
	s.ensureHead()
	if s.stream {
		_ = s.writeFrame(map[string]any{
			"object": "chat.completion.chunk",
			"model":  s.model,
			"choices": []any{map[string]any{
				"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls",
			}},
		})
		_, _ = s.w.Write([]byte("data: [DONE]\n\n"))
		if s.canFlush {
			s.flusher.Flush()
		}
		return
	}
	usage := map[string]any{}
	if used > 0 {
		usage["total_tokens"] = used
	}
	resp := map[string]any{
		"id":     "monkeycode-" + s.model,
		"object": "chat.completion",
		"model":  s.model,
		"choices": []any{map[string]any{
			"index": 0,
			"message": map[string]any{
				"role": "assistant", "content": nil, "tool_calls": s.toolCalls,
			},
			"finish_reason": "tool_calls",
		}},
	}
	if len(usage) > 0 {
		resp["usage"] = usage
	}
	b, err := json.Marshal(resp)
	if err != nil {
		return
	}
	_, _ = s.w.Write(b)
	if s.canFlush {
		s.flusher.Flush()
	}
}

// assistantMessage 组装非流式的 message 对象。
//
// 有思考链时才加 reasoning_content（无则不加键：minimax 等域不应凭空多出一个空字段）。
func (s *minimaxSink) assistantMessage() map[string]any {
	msg := map[string]any{"role": "assistant", "content": s.content.String()}
	if s.reasoning.Len() > 0 {
		msg["reasoning_content"] = s.reasoning.String()
	}
	return msg
}

// finish 收尾：流式补 finish 帧 + [DONE]；非流式一次性写 JSON。
func (s *minimaxSink) finish() {
	if s.stream {
		s.ensureHead()
		// 3.69：流式也要带 usage。OpenAI 的约定是「最后一个带 finish_reason 的
		// chunk 里附 usage」，客户端（含 Operit 的用量统计）按这个位置读。
		last := map[string]any{
			"object":  "chat.completion.chunk",
			"model":   s.model,
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
		}
		if u := s.usageBlock(); u != nil {
			last["usage"] = u
		}
		_ = s.writeFrame(last)
		_, _ = s.w.Write([]byte("data: [DONE]\n\n"))
		if s.canFlush {
			s.flusher.Flush()
		}
		return
	}
	resp := map[string]any{
		"id":     "minimax-" + s.model,
		"object": "chat.completion",
		"model":  s.model,
		"choices": []any{map[string]any{
			"index":         0,
			"message":       s.assistantMessage(),
			"finish_reason": "stop",
		}},
	}
	if u := s.usageBlock(); u != nil {
		resp["usage"] = u
	}
	s.w.Header().Set("Content-Type", "application/json")
	s.w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(s.w).Encode(resp)
}

// usageBlock 组装 OpenAI 形态的 usage（无数据时返回 nil，不写空对象）。
//
// 口径说明（改之前先读）：
//
//	total_tokens         = 上游 used（本回合上下文占用量）
//	minimax_context_size = 上游 size（上下文窗口上限，**不是**用量）
//
// 不拆 prompt_tokens / completion_tokens：上游只给 used/size 两个数，
// 拆不出来。编一个出来会让客户端以为看到了精确计费 —— 与 finishToolCalls
// 的既有取舍保持一致（那里也只填 total_tokens）。
//
// size 用非标准字段透出而不是丢掉：排障时「用量 35k / 窗口 1M」比单看
// 35k 有用得多，而且客户端不认这个键也无害。
func (s *minimaxSink) usageBlock() map[string]any {
	if s.used <= 0 {
		return nil
	}
	u := map[string]any{"total_tokens": s.used}
	if s.size > 0 {
		u["minimax_context_size"] = s.size
	}
	return u
}
