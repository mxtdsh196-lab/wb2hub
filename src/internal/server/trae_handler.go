// trae_handler.go Trae 域分流：realm=="trae" 的请求走 Trae 自己的上游契约
// （Cloud-IDE-JWT 头 + SOLO 请求体改写 + 自有 SSE 格式）。
//
// ── 与 codearts 分流的同构之处（照它写的）──────────────────────────────
//
//	· 同一账号池（Realm()=="trae"）、同一粘性路由、同一 OpenAI 兼容入口；
//	· 全链路（改写出站 → 消费 SSE → 重试）在 traeChat 内完成；
//	· 成功时流已透传（返回 nil），失败返回 *upstream.Error 交主循环走冷却/换号。
//
// ── 与 codearts 的差异 ────────────────────────────────────────────────
//
//  1. **Trae 上游只吃流式**：PrepareBody 强制 stream=true，非流式请求由我们
//     在本地把流聚合回一个完整响应。所以这里必然拿到 SSE，不存在"非流式直通"。
//  2. **Trae 事件是自有格式**（event:output / token_usage / done），不是 OpenAI
//     chunk —— 必须逐事件翻译成 OpenAI SSE 才能透传给客户端。
//  3. 无排队/签名链，比 codearts 简单：一次请求 + 一次 401 刷新重试即可。
package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/trae"
	"workbuddy2api/internal/upstream"
)

// traeCredOf 从账号的 trae 凭据段解析出请求所需快照。
//
// 解析失败（段缺失/坏 JSON）返回 ok=false —— 调用方据此返回 ErrSessionDead
// 让主循环冷却换号，而不是拿零值凭证去打出必然 401 的请求。
func traeCredOf(acct *auth.Auth) (trae.Cred, bool) {
	if acct == nil {
		return trae.Cred{}, false
	}
	raw := acct.TraeRaw()
	if len(raw) == 0 {
		return trae.Cred{}, false
	}
	var doc struct {
		JWT       string `json:"jwt"`
		UID       string `json:"uid"`
		MachineID string `json:"machine_id"`
		DeviceID  string `json:"device_id"`
		// 2.96 新增：旧凭证没有这两个字段，反序列化后为零值，属正常情况。
		RefreshToken string `json:"refresh_token"`
		ExpiresAt    int64  `json:"expires_at"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return trae.Cred{}, false
	}
	if strings.TrimSpace(doc.JWT) == "" {
		return trae.Cred{}, false
	}
	return trae.Cred{
		JWT:          doc.JWT,
		UID:          doc.UID,
		MachineID:    doc.MachineID,
		DeviceID:     doc.DeviceID,
		RefreshToken: doc.RefreshToken,
		ExpiresAt:    doc.ExpiresAt,
	}, true
}

// traeChat Trae 域 chat 全链路。
//
// 成功时已向客户端写出完整响应（流式或聚合后的非流式），返回 nil。
// 失败时返回 *upstream.Error，主循环据此冷却账号并轮转下一个。
//
// 参数 stream 决定输出形态：true 逐事件透传 SSE；false 聚合后一次性写 JSON。
// **注意**：上游那边一律是流式（PrepareBody 强制），这里的 stream 只影响
// "我们怎么回给客户端"。
func (h *Handler) traeChat(ctx context.Context, w http.ResponseWriter,
	acct *auth.Auth, body []byte, model string, stream bool, st *chatStat) (wroteHead bool, err error) {
	cred, ok := traeCredOf(acct)
	if !ok {
		return false, &upstream.Error{
			Kind: upstream.ErrSessionDead, Status: http.StatusServiceUnavailable,
			Msg: "trae credential not usable (re-login required)",
		}
	}
	// ★ 2.96 主动续期：快到期的 access 先换掉，避免打一次必然 401 的请求。
	//
	// 早期这里是「401 了就只能重新登录」—— 但 Trae 其实有 Exchange 端点
	// （trae.Exchange 早已实现，只是当时只在登录流程里用）。登录回调本来就
	// 下发 RefreshToken，只是早期版本没落盘，才导致「JWT 一过期账号就废」。
	//
	// 续期失败**不阻断**本次请求：可能只是网络抖动而旧 JWT 仍然有效，
	// 继续用旧凭证试，真的 401 下面还有一次 reactive 兜底。
	if traeNeedsRefresh(cred, time.Now()) {
		if next, rerr := h.traeRefresh(ctx, acct, cred); rerr == nil {
			cred = next
		} else {
			log.Printf("WARN: [trae] proactive refresh failed uid=%s: %v（继续用旧 JWT）",
				shortUID(cred.UID), rerr)
		}
	}
	// 请求体改写：OpenAI → SOLO。坏 body 原样返回由上游报错（与主网关同契约）。
	outBody := trae.PrepareBody(body)
	if len(outBody) == 0 {
		return false, &upstream.Error{
			Kind: upstream.ErrBadParams, Status: http.StatusBadRequest,
			Msg: "trae: empty request body",
		}
	}
	rc, status, respBody, err := h.traeOpenStream(ctx, cred, outBody)
	if err != nil {
		return false, err // 传输层错误：交主循环走 transport 抖动分支
	}
	// ★ 2.96 被动兜底：401 时先尝试用 RefreshToken 换新并重放**一次**。
	//
	// 为什么主动续期之外还要这一层：
	//   - 进程刚启动时内存里是旧凭证，proactive 可能没触发；
	//   - 旧凭证（2.96 之前登录）ExpiresAt=0，proactive 判断为"未知"直接跳过；
	//   - 时钟偏差导致本地认为还没到期，上游已判过期。
	//
	// 只重放一次：若换完新 token 仍 401，说明是账号级问题（被封/被禁用），
	// 再重放只是白打上游。
	if status == http.StatusUnauthorized {
		_ = rc.Close()
		// 只有拿得到 RefreshToken 才值得试；旧凭证没有就按原样报 session_dead。
		if strings.TrimSpace(cred.RefreshToken) != "" {
			next, rerr := h.traeRefresh(ctx, acct, cred)
			if rerr == nil {
				rc2, status2, respBody2, err2 := h.traeOpenStream(ctx, next, outBody)
				if err2 != nil {
					return false, err2
				}
				if status2 == http.StatusOK {
					log.Printf("[trae] recovered after post-401 refresh uid=%s", shortUID(cred.UID))
					if stream {
						return h.traePipeStream(w, rc2, st)
					}
					return false, h.traeAggregate(w, rc2, model, st)
				}
				_ = rc2.Close()
				// 换过 token 仍失败：如实报上游原文，让主循环按策略处理。
				return false, &upstream.Error{
					Kind:   traeErrToUpstream(trae.Classify(status2, string(respBody2))),
					Status: status2,
					Msg:    string(respBody2),
				}
			}
			log.Printf("WARN: [trae] post-401 refresh failed uid=%s: %v", shortUID(cred.UID), rerr)
		}
		return false, &upstream.Error{
			Kind: upstream.ErrSessionDead, Status: status,
			Msg: "trae: unauthorized (jwt expired and refresh unavailable, re-login required)",
		}
	}
	if status != http.StatusOK {
		_ = rc.Close()
		errText := string(respBody)
		return false, &upstream.Error{
			Kind:   traeErrToUpstream(trae.Classify(status, errText)),
			Status: status,
			Msg:    errText,
		}
	}

	// 200：消费 SOLO SSE。
	if stream {
		return h.traePipeStream(w, rc, st)
	}
	return false, h.traeAggregate(w, rc, model, st)
}

// traeOpenStream 发起上游请求并返回尚未消费的响应体。
//
// 单独抽出来是为了让 traeChat 的"错误分支"集中一处：传输层错误、非 200
// 都在调用方处理，这里只管发出去 + 拿到 status/body。
func (h *Handler) traeOpenStream(ctx context.Context, cred trae.Cred, body []byte) (
	rc interface {
		Read([]byte) (int, error)
		Close() error
	}, status int, respBody []byte, err error) {

	req, err := trae.NewChatRequest(ctx, cred, body)
	if err != nil {
		return nil, 0, nil, err
	}
	resp, err := trae.StreamHTTPClient().Do(req)
	if err != nil {
		return nil, 0, nil, err
	}
	if resp.StatusCode != http.StatusOK {
		// ★ 不能 defer Close 后再 return resp.Body：defer 在 return 时先执行，
		//   调用方拿到的是**已经关掉的** reader（现在侥幸无害，因为该分支只
		//   Close 不再读；但下一个改动一旦想读错误体就会踩空）。
		//   改成：读完错误体就关，返回 nil reader，让调用方拿到明确语义。
		defer resp.Body.Close()
		buf := make([]byte, 0, 2048)
		tmp := make([]byte, 1024)
		for i := 0; i < 4; i++ { // 最多读 4KB：错误体够用，不被恶意的巨大体拖住
			n, rerr := resp.Body.Read(tmp)
			buf = append(buf, tmp[:n]...)
			if rerr != nil {
				break
			}
		}
		return nil, resp.StatusCode, buf, nil   // body 已关闭，交出去只会读到 EOF
	}
	return resp.Body, resp.StatusCode, nil, nil
}

// traePipeStream 把 SOLO SSE 逐事件翻译成 OpenAI SSE 并透传。
//
// 翻译规则（对照 internal/trae/chat.go 的 Event 定义）：
//
//	output      → choices[0].delta{content, reasoning_content}
//	token_usage → 末帧 usage
//	done        → finish_reason + [DONE]
//	error       → 透传 error 帧后 [DONE]（客户端能看到原因，不是静默截断）
//
// metadata / timing_cost / extra_info 等控制事件**直接丢弃**：它们对 OpenAI
// 客户端无意义，转发只会让客户端解析器困惑。
func (h *Handler) traePipeStream(w http.ResponseWriter, rc interface {
	Read([]byte) (int, error)
	Close() error
	// ★★ 为什么返回 wroteHead，以及为什么不在开头写头：
	//
	// 这是 trae 一直缺的那道守卫（qoder:130 / minimax:74 / codearts 都有）。
	// 上游的“业务错误”是**走流内 error 事件**下发的（HTTP 仍是 200）。原实现
	// 在收到任何数据前就 WriteHeader(200)，于是链路必然是：
	//
	//	写 200 头 → 收到 error 事件 → 返回 *upstream.Error → 主循环换号
	//	→ 再次 traeChat → 再次 WriteHeader(200)（superfluous）
	//	→ **客户端收到第二段从头开始的流**
	//
	// 改法：头推迟到“真的要写第一帧”时才提交。这样
	//
	//	· 上游刚连上就报错（没产出任何帧）→ wroteHead=false → 可安全换号重放
	//	· 已经吐过内容再报错        → wroteHead=true  → 如实报错，不重放
}, st *chatStat) (wroteHead bool, err error) {
	defer rc.Close()

	flusher, canFlush := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	// ensureHead 在真要写第一帧之前提交头，并保证只提交一次。
	ensureHead := func() {
		if wroteHead {
			return
		}
		w.WriteHeader(http.StatusOK)
		wroteHead = true
		if canFlush {
			flusher.Flush()
		}
	}

	// wroteDone 是否已写过 [DONE]。
	//
	// ★ 上游会先发一个 done 事件（走 case "done" → writeTraeDone），循环结束后
	//   又走到“自然结束补收尾”——两处都写就变成**两个 [DONE]**。实测这次流里
	//   第 55 行与第 59 行各一个。多一个不致命，但有的客户端会把它当成
	//   “第二条响应流的开头”而报错。
	wroteDone := false

	scanner := bufio.NewScanner(rc)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var (
		eventName string
		streamErr error
		// ★ 3.09：跨帧累积 tool_calls 的**元数据**（name / id / type）。
		//
		// 实测证据（2026-10-24，trae:seed-code-pro-0430 + get_weather）：
		// 上游把一次工具调用拆成多帧下发，且**元数据只在首帧给**：
		//
		//	帧1: {"function_call":{"arguments":"","name":"get_weather","namespace":null},
		//	      "id":"call_gjeqod2johqpprstchr245e9","index":0,"type":"function"}
		//	帧2: {"function_call":{"arguments":"{\"city\": \"Tokyo\"}","name":""},
		//	      "id":"","index":0,"type":""}          ← name/id/type 全空
		//
		// 原实现把每帧**原样透传**，客户端在第 2 帧收到空 name/空 id 后
		// 会把它当成"新的工具调用"或直接丢弃已累积的状态 —— 表现为
		// 「模型想调工具，但客户端拿不到函数名」。
		//
		// 处理：记住首个非空的 name/id/type，后续帧若为空则沿用。
		// **不伪造**：从没给过就是空（上游确实没给名字时不该编一个）。
		tcName, tcID, tcType string
	)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "event:"):
			eventName = strings.TrimSpace(line[len("event:"):])
			continue
		case !strings.HasPrefix(line, "data:"):
			continue // 空行/注释/id: 行：跳过
		}
		payload := strings.TrimSpace(line[len("data:"):])

		ev, perr := trae.ParseEvent(eventName, payload)
		if perr != nil {
			// 单条事件解析失败**不中断整条流**：上游偶发脏帧时宁可丢一帧，
			// 也不该让用户看到半截回复。记日志由上层（scan 完）统一处理。
			continue
		}
		switch ev.Event {
		case "output":
			if ev.Response == "" && ev.Reasoning == "" && len(ev.ToolCalls) == 0 {
				continue
			}
			// 先吸收本帧带来的元数据，再把合并后的结果写给客户端。
			if len(ev.ToolCalls) > 0 && string(ev.ToolCalls) != "null" {
				ev.ToolCalls, tcName, tcID, tcType = mergeTraeToolCallMeta(ev.ToolCalls, tcName, tcID, tcType)
			}
			ensureHead()
			if werr := writeTraeDelta(w, canFlush, flusher, ev); werr != nil {
				return wroteHead, werr
			}
		case "token_usage":
			// ★3.18：先回填 chatStat（metrics靠这条），再写给客户端。
			applyTraeUsage(st, ev.Usage)
			ensureHead()
			if werr := writeTraeUsage(w, canFlush, flusher, ev); werr != nil {
				return wroteHead, werr
			}
		case "error":
			// 流内业务错误：透传 error 帧 + [DONE]，并按类别上报给主循环。
			ensureHead()
			writeTraeErrorFrame(w, canFlush, flusher, ev)
			streamErr = &upstream.Error{
				Kind:   traeErrToUpstream((&trae.StreamError{Code: ev.ErrorCode, Msg: ev.ErrorMsg}).Kind()),
				Status: http.StatusBadGateway,
				Msg:    fmt.Sprintf("trae stream error code=%d msg=%s", ev.ErrorCode, ev.ErrorMsg),
			}
		case "done":
			ensureHead()
			wroteDone = true
			writeTraeDone(w, canFlush, flusher, ev.FinishReason)
		}
	}
	// ★ 必须检查 scanner.Err()：scanner.Buffer 上限 4MB，单帧超限时 Scan()
	//   返回 false —— 原实现把它当成“流自然结束”，补一个 DONE 后 return nil，
	//   主循环还会 NoteSuccess。结果是：客户端拿到**悄悄断在半句**的回复，
	//   账号还被记了一次成功。codearts 早修了这条（realm_handler.go:284），
	//   trae 一直没修。
	if serr := scanner.Err(); serr != nil {
		return wroteHead, &upstream.Error{
			Kind:   upstream.ErrServer,
			Status: http.StatusBadGateway,
			Msg:    "trae: 读流失败（单帧超 4MB 或连接中断）: " + serr.Error(),
		}
	}
	if streamErr != nil {
		// 已向客户端写出 error 帧：这里的返回值只用于让主循环决定是否冷却账号。
		// 不能再写 [DONE]（上面 error 帧已补过）。
		return wroteHead, streamErr
	}
	// ★ 流结束但**一帧都没产出**：这是上游静默返回空（异常），不能当成成功。
	//   两个理由：
	//   ① 若此时写头，wroteHead 变 true，主循环就失去“可换号重放”的机会；
	//   ② 给客户端发一个空 DONE，等于告诉它“模型就是这么答的”，把故障伪装成
	//      正常结束。
	//   所以：没写过任何东西就返回错误，让主循环按失败处理（可换号）。
	if !wroteHead {
		return wroteHead, &upstream.Error{
			Kind:   upstream.ErrServer,
			Status: http.StatusBadGateway,
			Msg:    "trae: 上游流结束但未产出任何事件",
		}
	}
	// 已经吐过内容但没收到 done：补收尾，避免客户端挂等。
	if !wroteDone {
		writeTraeDone(w, canFlush, flusher, "")
	}
	return wroteHead, nil
}

// traeAggregate 把 SOLO 流聚合成一个完整的 OpenAI 响应（非流式请求用）。
func (h *Handler) traeAggregate(w http.ResponseWriter, rc interface {
	Read([]byte) (int, error)
	Close() error
}, model string, st *chatStat) error {
	defer rc.Close()

	scanner := bufio.NewScanner(rc)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var (
		content   strings.Builder
		reasoning strings.Builder
		usage     map[string]any
		finish    string
		eventName string
		// ★ 3.02：非流式必须累积 tool_calls。
		//
		// 此前这个 switch 只有 output/token_usage/done/error，
		// **完全没有处理 ev.ToolCalls** —— 工具调用被静默丢弃。
		// 实测表现（trae:Doubao-Seed-2.1-Pro + tools）：
		//   reasoning_content 里写着「Need to call get_weather」，
		//   但返回 finish_reason="stop"、content=""、无 tool_calls
		//   → 客户端以为模型什么都没干。
		//
		// 这是 2026-10-19 那次「网关吞 tool_calls」事故的同一形态，
		// 当时是流式路径的别的成因；qoder 域的非流式聚合也是同一个坑（同批修）。
		toolCalls json.RawMessage
		// ★ 3.09：跨帧累积 tool_calls 的元数据（同流式那条路径的理由，见
		// mergeTraeToolCallMeta 的注释）。实测上游把一次调用拆多帧，
		// name/id/type 只在首帧给，后续帧全是空串。
		tcName, tcID, tcType string
	)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "event:"):
			eventName = strings.TrimSpace(line[len("event:"):])
			continue
		case !strings.HasPrefix(line, "data:"):
			continue
		}
		ev, perr := trae.ParseEvent(eventName, strings.TrimSpace(line[len("data:"):]))
		if perr != nil {
			continue
		}
		switch ev.Event {
		case "output":
			content.WriteString(ev.Response)
			reasoning.WriteString(ev.Reasoning)
			// ★ 3.02：tool_calls 也在 output 事件里下发（与 response/reasoning 同级）。
			//
			// ★ 3.09 修正：原注释写「Event.ToolCalls 是完整 JSON 数组快照，
			// 后续帧带同一份或更新后的完整数组，不像 OpenAI 那样需要拼接
			// arguments」—— **这句是错的**。实测（2026-10-24）上游分片下发：
			//
			//	帧1: {"function_call":{"arguments":"","name":"get_weather"},
			//	      "id":"call_gjeq...","index":0,"type":"function"}
			//	帧2: {"function_call":{"arguments":"{\"city\": \"Tokyo\"}","name":""},
			//	      "id":"","index":0,"type":""}
			//
			// 所以既不能"取最后一次"（会丢掉首帧的 name/id/type），
			// 也不能简单拼接（那是 OpenAI 的分片语义，trae 是**整帧覆盖**）：
			// trae 每帧给的是**完整** tool_calls 数组，只是元数据在首帧、
			// arguments 在末帧。正确做法是——用最后一帧作为骨架（arguments 最新），
			// 同时跨帧记住 name/id/type 并回填空值。合并逻辑见
			// mergeTraeToolCallMeta（流式与非流式共用同一份）。
			if len(ev.ToolCalls) > 0 && string(ev.ToolCalls) != "null" {
				merged, n, i2, t2 := mergeTraeToolCallMeta(ev.ToolCalls, tcName, tcID, tcType)
				toolCalls = append(json.RawMessage(nil), merged...)
				tcName, tcID, tcType = n, i2, t2
			}
		case "token_usage":
			usage = ev.Usage
			// ★3.18：非流式也要回填 ——此前 usage只进了响应体，metrics看不到。
			applyTraeUsage(st, ev.Usage)
		case "done":
			finish = ev.FinishReason
		case "error":
			return &upstream.Error{
				Kind:   traeErrToUpstream((&trae.StreamError{Code: ev.ErrorCode, Msg: ev.ErrorMsg}).Kind()),
				Status: http.StatusBadGateway,
				Msg:    fmt.Sprintf("trae stream error code=%d msg=%s", ev.ErrorCode, ev.ErrorMsg),
			}
		}
	}
	// ★ 同流式那条：scanner.Buffer 4MB 超限时 Scan() 返回 false，原实现当成
	//   “流自然结束”，直接拿半截内容组装响应并 return nil → 主循环 NoteSuccess。
	//   客户端会收到一条**悄悄断在半句**的回复，账号还被记成功。
	if serr := scanner.Err(); serr != nil {
		return &upstream.Error{
			Kind:   upstream.ErrServer,
			Status: http.StatusBadGateway,
			Msg:    "trae: 读流失败（单帧超 4MB 或连接中断）: " + serr.Error(),
		}
	}
	if finish == "" {
		finish = "stop"
	}
	// ★ 3.02：有工具调用时，finish_reason 必须是 tool_calls。
	//
	// 上游的 done 事件不一定把 finish 设成 "tool_calls"（实测 trae 返回 "stop"），
	// 而客户端**靠 finish_reason 决定要不要执行工具**。所以我们按内容纠偏：
	// 有 tool_calls → 置 "tool_calls"。这是把上游口径对齐到 OpenAI 标准，
	// 不是编造——tool_calls 字段本身是上游给的。
	if len(toolCalls) > 0 {
		finish = "tool_calls"
	}
	msg := map[string]any{"role": "assistant", "content": content.String()}
	if reasoning.Len() > 0 {
		// 与主网关同口径：思考链单独放 reasoning_content，不混进 content。
		msg["reasoning_content"] = reasoning.String()
	}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}
	resp := map[string]any{
		"id":      "trae-" + model,
		"object":  "chat.completion",
		"model":   model,
		"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}},
	}
	if usage != nil {
		resp["usage"] = normalizeTraeUsage(usage)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
	return nil
}

// ── 事件 → OpenAI SSE 帧 ──────────────────────────────────────────────

// mergeTraeToolCallMeta 合并一帧 tool_calls 的元数据，并转成 OpenAI 格式。
//
// ── 两个必须修的格式问题（3.09，实测证据见 traeStreamChat 里的注释）──
//
//	① 字段名 `function_call` → `function`。
//
//	  入站方向（trae.PrepareBody）早就做了 function → function_call 的转换，
//	  但**出站方向一直没转回来** —— 入站出站不对称，标准客户端读
//	  tool_calls[i].function.name 永远拿不到，等于拿不到函数名。
//
//	② 元数据（name/id/type）只在**首帧**下发，后续分片帧全是空串。
//	  必须跨帧记住首帧值，否则客户端在第 2 帧收到空 name 会把已累积的
//	  状态丢掉。
//
// 记忆策略：把 name/id/type 作为"已见过的最佳值"传来传去，
// 本帧非空则更新记忆，本帧为空则用记忆回填。**不伪造**：从没给过就留空
// （唯一例外是 type，见下）。
//
// 为什么用三个标量而不是 map[index]：trae 的并行工具调用在**同一次响应**里
// 也是按 index 分别成帧的，而每帧的数组通常只含一个元素（index 相同）。
// 用标量记忆 + 每帧原地回填已经正确；引入 index 表反而会让"上游换了 index
// 编码"时更难排查。若将来实测出现同帧多 index 且元数据交叉，再升级。
func mergeTraeToolCallMeta(raw json.RawMessage, prevName, prevID, prevType string) (json.RawMessage, string, string, string) {
	var arr []map[string]any
	if err := json.Unmarshal(raw, &arr); err != nil {
		return raw, prevName, prevID, prevType
	}
	name, id, typ := prevName, prevID, prevType
	changed := false
	for _, tc := range arr {
		fn, ok := tc["function"].(map[string]any)
		if !ok {
			if legacy, ok2 := tc["function_call"].(map[string]any); ok2 {
				fn = legacy
			}
		}
		if fn == nil {
			fn = map[string]any{}
		}
		// ① 吸收本帧非空元数据。
		if v, _ := fn["name"].(string); strings.TrimSpace(v) != "" {
			name = v
		}
		if v, _ := tc["id"].(string); strings.TrimSpace(v) != "" {
			id = v
		}
		if v, _ := tc["type"].(string); strings.TrimSpace(v) != "" {
			typ = v
		}
		// ② 回填空值（用记忆）。
		if cur, _ := fn["name"].(string); strings.TrimSpace(cur) == "" && name != "" {
			fn["name"] = name
			changed = true
		}
		if cur, _ := tc["id"].(string); strings.TrimSpace(cur) == "" && id != "" {
			tc["id"] = id
			changed = true
		}
		if cur, _ := tc["type"].(string); strings.TrimSpace(cur) == "" {
			if typ != "" {
				tc["type"] = typ
			} else {
				// 上游从未给过 type：OpenAI 规范只允许 "function"。
				// 这不是编造 —— 本网关只转发 function 类型工具
				// （trae.PrepareBody 的 normalizeTools 会剔除缺 function 的项）。
				tc["type"] = "function"
			}
			changed = true
		}
		// ③ 字段名规范化：function_call → function（OpenAI 标准）。
		if _, hasLegacy := tc["function_call"]; hasLegacy {
			delete(tc, "function_call")
			changed = true
		}
		tc["function"] = fn
	}
	if !changed {
		return raw, name, id, typ
	}
	out, err := json.Marshal(arr)
	if err != nil {
		return raw, name, id, typ
	}
	return out, name, id, typ
}

func writeTraeDelta(w http.ResponseWriter, canFlush bool, f http.Flusher, ev *trae.Event) error {
	delta := map[string]any{}
	if ev.Response != "" {
		delta["content"] = ev.Response
	}
	if ev.Reasoning != "" {
		delta["reasoning_content"] = ev.Reasoning
	}
	if len(ev.ToolCalls) > 0 && string(ev.ToolCalls) != "null" {
		delta["tool_calls"] = json.RawMessage(ev.ToolCalls)
	}
	chunk := map[string]any{
		"object":  "chat.completion.chunk",
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}},
	}
	return writeTraeFrame(w, canFlush, f, chunk)
}

// applyTraeUsage把 SOLO的 token_usage回填进 chatStat（3.18）。
//
// ──为什么必须单独做这一层 ────────────────────────────────────────────
//
// trae上游**完全不给 credit**（2026-10-25实测：usage里只有 prompt_tokens/
// completion_tokens/total_tokens与 cache字段，没有任何积分）。所以这个域
// 在"积分"这个量纲里永远是0 ——不是没花钱，是**没有这个量纲**。
//
// 它只有 token可记。而 metrics的 noteDailyLocked原来以 hasUsage为门槛，
// trae的 sink从不设该标志 →连"今天调了几次 trae"都记不上。
//
// 这里只回填**上游真的给了的字段**：没给 completion就保持 toks<0哨兵
// （面板显示"-"），不给它编一个0。
func applyTraeUsage(st *chatStat, u map[string]any) {
	if st == nil || u == nil {
		return
	}
	prompt := intFromUsage(u, "prompt_tokens")
	completion := intFromUsage(u, "completion_tokens")
	//两个都缺 →这条 usage事件没有可用信息，不置 hasUsage（避免"空事件
	//把 hasUsage点亮，进而产生一条0消耗记录"）。
	if prompt == 0 && completion == 0 && u["prompt_tokens"] == nil && u["completion_tokens"] == nil {
		return
	}
	st.hasUsage = true
	st.prompt = prompt
	st.toks = completion
	st.cacheHit = intFromUsage(u, "cache_read_input_tokens")
	st.cacheMiss = intFromUsage(u, "cache_creation_input_tokens")
}

func writeTraeUsage(w http.ResponseWriter, canFlush bool, f http.Flusher, ev *trae.Event) error {
	chunk := map[string]any{
		"object":  "chat.completion.chunk",
		"choices": []any{},
		"usage":   normalizeTraeUsage(ev.Usage),
	}
	return writeTraeFrame(w, canFlush, f, chunk)
}

func writeTraeDone(w http.ResponseWriter, canFlush bool, f http.Flusher, finish string) {
	if finish == "" {
		finish = "stop"
	}
	chunk := map[string]any{
		"object":  "chat.completion.chunk",
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}},
	}
	_ = writeTraeFrame(w, canFlush, f, chunk)
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
	if canFlush {
		f.Flush()
	}
}

func writeTraeErrorFrame(w http.ResponseWriter, canFlush bool, f http.Flusher, ev *trae.Event) {
	payload, _ := json.Marshal(map[string]any{
		"error": map[string]any{"code": ev.ErrorCode, "message": ev.ErrorMsg, "type": "trae_error"},
	})
	_, _ = w.Write([]byte("data: " + string(payload) + "\n\n"))
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
	if canFlush {
		f.Flush()
	}
}

func writeTraeFrame(w http.ResponseWriter, canFlush bool, f http.Flusher, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := w.Write([]byte("data: " + string(b) + "\n\n")); err != nil {
		return err
	}
	if canFlush {
		f.Flush()
	}
	return nil
}

// normalizeTraeUsage 把 SOLO 的 usage 字段名映射成 OpenAI 的字段名。
//
// SOLO 用 prompt_tokens/completion_tokens/total_tokens（其实与 OpenAI 同名），
// 但多一个 reasoning_tokens —— 那个在 OpenAI 里位于 completion_tokens_details。
// 保留未知字段（不删），避免丢失上游新加的统计维度。
func normalizeTraeUsage(u map[string]any) map[string]any {
	if u == nil {
		return nil
	}
	out := make(map[string]any, len(u)+1)
	for k, v := range u {
		out[k] = v
	}
	if rt, ok := u["reasoning_tokens"]; ok {
		if _, exists := out["completion_tokens_details"]; !exists {
			out["completion_tokens_details"] = map[string]any{"reasoning_tokens": rt}
		}
		delete(out, "reasoning_tokens")
	}
	return out
}

// traeErrToUpstream 把 trae.ErrKind 映射到主网关的 upstream 错误分类。
//
// 两个包的分类体系必须显式对齐（不能靠 iota 数值碰巧一致）：
//
//	trae.ErrPlanLimit   → ErrBadParams  权益不足：换号无用，但**不罚号**（不是账号的错）
//	trae.ErrSoftRate    → ErrServer     限流：可重试
//	trae.ErrSessionDead → ErrSessionDead 凭证失效：禁用/冷却
//	trae.ErrNotFound    → ErrBadParams  模型不存在：请求侧问题
//	trae.ErrServer      → ErrServer
//	trae.ErrClient      → ErrClient
//
// 注意 PlanLimit→ErrBadParams 而非 ErrClient：ErrClient 会喂连败计数导致降权，
// 而"套餐额度用完"不是账号故障（与 2.24 修的 11133 同类判断）。
func traeErrToUpstream(k trae.ErrKind) upstream.ErrKind {
	switch k {
	case trae.ErrPlanLimit:
		return upstream.ErrBadParams
	case trae.ErrSoftRate:
		return upstream.ErrServer
	case trae.ErrSessionDead:
		return upstream.ErrSessionDead
	case trae.ErrNotFound:
		return upstream.ErrBadParams
	case trae.ErrServer:
		return upstream.ErrServer
	case trae.ErrClient:
		return upstream.ErrClient
	default:
		return upstream.ErrNone
	}
}

// errTraeDisabled Trae 域未启用时的统一错误（与 codeartsMgr==nil 同形）。
var errTraeDisabled = errors.New("trae domain disabled (manager not configured)")
