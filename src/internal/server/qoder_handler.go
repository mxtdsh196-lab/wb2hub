// qoder_handler.go Qoder 域分流：realm=="qoder" 的请求走 Qoder 自己的上游契约
// （COSY 签名 + 信封式 SSE + 自定义 Base64 请求体）。
//
// ── 与 trae/codearts 分流的同构之处（照它们写的）──────────────────────
//
//	· 同一账号池（Realm()=="qoder"）、同一粘性路由、同一 OpenAI 兼容入口；
//	· 全链路（改写出站 → 消费 SSE → 重试）在 qoderChat 内完成；
//	· 成功时流已透传（返回 nil），失败返回 *upstream.Error 交主循环走冷却/换号。
//
// ── 与 trae 的差异 ────────────────────────────────────────────────────
//
//  1. **信封式 SSE**：上游把内层 OpenAI chunk 包在外层 JSON 信封里
//     （`{"body":"<chunk>","statusCodeValue":200}`），且 `statusCodeValue != 200`
//     是**流内错误**（HTTP 可能仍是 200）。必须逐帧解信封，不能只按 HTTP 码判成功
//     （同 trae 9074 的教训：谎报成功比报错更糟）。
//  2. **双主机故障切换**：国际版有 api1/api2/api3，签名只覆盖 path、不含 host，
//     故换主机签名依然有效 —— 由 qoder.StreamChat 内部完成。
//  3. **无独立回调服务器**：Qoder 是设备码 PKCE 轮询登录，不占本地端口，
//     与 trae 的回调服务器流程形态不同（见 qoder_login.go）。
package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/qoder"
	"workbuddy2api/internal/upstream"
)

// qoderSessionCache 进程内 COSY 会话缓存（按 uid + access_token 缓存；
// token 轮换即重建）。qoder.Refresh 后接入点会 Invalidate 以强制重建。
var qoderSessionCache = qoder.NewCosySessionCache()

// qoderCredOf 从账号的 qoder 凭据段解析出请求所需快照。
//
// 解析失败（段缺失/坏 JSON/无 token）返回 ok=false —— 调用方据此返回
// ErrSessionDead 让主循环冷却换号，而不是拿零值凭证去打必然 401 的请求。
func qoderCredOf(acct *auth.Auth) (qoder.Credential, bool) {
	if acct == nil {
		return qoder.Credential{}, false
	}
	return qoder.ParseCredential(acct.QoderRaw())
}

// qoderChat Qoder 域 chat 全链路。
//
// 成功时已向客户端写出完整响应（流式或聚合后的非流式），返回 nil。
// 失败时返回 *upstream.Error，主循环据此冷却账号并轮转下一个。
//
// 参数 stream 决定输出形态：true 逐事件透传 SSE；false 聚合后一次性写 JSON。
// **注意**：上游那边一律是流式（BuildChatBody 强制 stream=true），这里的
// stream 只影响"我们怎么回给客户端"。
func (h *Handler) qoderChat(ctx context.Context, w http.ResponseWriter,
	acct *auth.Auth, body []byte, model string, stream bool, st *chatStat) error {

	cred, ok := qoderCredOf(acct)
	if !ok {
		return &upstream.Error{
			Kind: upstream.ErrSessionDead, Status: http.StatusServiceUnavailable,
			Msg: "qoder credential not usable (re-login required)",
		}
	}
	// ★ 2.97：对话前主动续期（qoder 此前是四域里唯一不续期的，见 qoder_refresh.go）。
	// 续期失败不阻断——回落旧凭据让上游自己判（可能只是网络抖动，旧 token 仍有效）。
	// 后面的 COSY 会话缓存 key 用的是 cred 的 token，所以必须在取 cacheKey **之前**
	// 完成续期，否则会拿旧 token 的 key 命中旧会话。
	cred = h.ensureQoderCredential(ctx, acct, cred)

	// 请求体改写：下游 JSON → 内层 payload（结构映射，不虚构上游字段）。
	// 出站编码（自定义 Base64）在 qoder.StreamChat 内完成。
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return &upstream.Error{
			Kind: upstream.ErrBadParams, Status: http.StatusBadRequest,
			Msg: "qoder: unparsable request body: " + err.Error(),
		}
	}
	// 会话缓存：token 轮换即重建（旧的 info 密文嵌的是旧 token）。
	cacheKey := qoder.CosyIdentity{
		UID: cred.UID, AccessToken: cred.AccessToken, RefreshToken: cred.RefreshToken,
		Nickname: cred.Nickname, UserType: cred.UserType, OrgID: cred.OrgID, OrgName: cred.OrgName,
	}
	if _, err := qoderSessionCache.Get(cacheKey); err != nil {
		return &upstream.Error{
			Kind: upstream.ErrSessionDead, Status: http.StatusServiceUnavailable,
			Msg: "qoder cosy session: " + err.Error(),
		}
	}

	// 事件桥：把 qoder.Event 收集为顺序帧，实时写回客户端。
	// qoder.StreamChat 的回调签名不能直接拿到 http.ResponseWriter（避免包间耦合），
	// 故这里用一个 sink 记录"是否已写过头"以决定流式/聚合。
	sink := newQoderSink(w, model, stream, st)

	err := qoder.StreamChat(ctx, qoder.StreamHTTPClient(), cred, payload, model,
		func(ev qoder.Event) error { return sink.emit(ev) })

	// ★ 3.02：401 后先续期重放一次，再判 session_dead。
	//
	// ── 为什么这个域最需要这层兜底 ──────────────────────────────
	//
	// qoder 的 access token **实测只有约 33 分钟寿命**（WorkBuddy 是 60 天，
	// trae 也远长于它）。而 qoder 的 classifyStatus 把 401 和 403 **都**归
	// ErrSessionDead（合理：Qoder 的 403 也常是签名/凭证无效）。
	//
	// 两者叠加就是一条很脆的链路：
	//
	//	续期时网络抖一下 → ensureQoderCredential 只记日志、回落旧 token（设计如此）
	//	→ 旧 token 此时已过期（33 分钟，很容易到点）
	//	→ 请求必然 401 → ErrSessionDead
	//	→ 主网关连续计数 3 次 → **Disable**
	//	→ 一个本可自愈的账号被判死，只能人工重登
	//
	// trae 早就有这层（trae_handler.go 的 post-401 refresh），qoder 一直缺。
	//
	// ── 为什么只在"还没给客户端写任何字节"时重试 ────────────────
	//
	// 流式响应一旦写了头/正文，就无法回头改成另一个结果——重放只会让客户端
	// 收到两段拼接的输出。sink.wroteHead 精确记录这一点（流式首个事件才写头，
	// 非流式 finish() 才写）。已经写过就如实报错，让主循环换号。
	//
	// ── 只重放一次 ────────────────────────────────────────────
	//
	// 与 trae 同纪律：换过新 token 仍 401 说明是账号级问题，再重放只是白打上游。
	if err != nil && !sink.wroteHead && isQoderUnauthorized(err) &&
		strings.TrimSpace(cred.RefreshToken) != "" {
		// ★ 3.08：按 ok 判断而不是 err。落盘失败时 ok 仍为 true —— 新 token
		// 已在上游生效、内存里也可用，必须拿它重放；否则会拿**刚被 401 拒过**
		// 的旧凭证再撞一次，必然再失败。
		if next, ok, rerr := h.qoderRefreshCred(ctx, acct, cred); ok {
			if rerr != nil {
				log.Printf("WARN: [qoder] post-401 refresh ok but %v uid=%s（用内存新 token 重放）",
					rerr, shortUID(cred.UID))
			}
			sink2 := newQoderSink(w, model, stream, st)
			if err2 := qoder.StreamChat(ctx, qoder.StreamHTTPClient(), next, payload, model,
				func(ev qoder.Event) error { return sink2.emit(ev) }); err2 == nil {
				log.Printf("[qoder] recovered after post-401 refresh uid=%s", shortUID(cred.UID))
				sink2.finish()
				return nil
			} else {
				// 换过 token 仍失败：若仍未写头，用新 sink 的错误如实上报；
				// 若已写头，只能沿用 err2（无法再改输出形态）。
				err = err2
				sink = sink2
			}
		} else {
			log.Printf("WARN: [qoder] post-401 refresh failed uid=%s: %v", shortUID(cred.UID), rerr)
		}
	}

	if err != nil {
		// 流内错误（信封 statusCodeValue != 200）：sink 可能已写 error 帧。
		var qerr *qoder.Error
		if errors.As(err, &qerr) {
			// ★ 3.12：已写头就**不能**把错误抛给主循环。
			//
			// 实测日志（2026-10-24）：
			//   http: superfluous response.WriteHeader call from
			//   workbuddy2api/internal/server.(*qoderSink).ensureHead (qoder_handler.go:414)
			//   http: superfluous response.WriteHeader call from
			//   workbuddy2api/internal/server.writeJSON (handler.go:1763)
			//
			// 链路：流式首个事件 → ensureHead() 写 200 + 头 → 随后流内信封
			// 报错 → 返回 *upstream.Error → 主循环 applyErrorPolicy 后 continue
			// 换号 → 全部号试完 → 末尾 writeOpenAIErrorHint(w, 4xx/5xx) 再写一次头。
			//
			// 为什么"降级为 ErrNone 返回"不够（我第一版就是这么写的，错的）：
			// ErrNone 只是"不罚账号"，主循环照样 continue 换号、照样在末尾
			// writeOpenAIErrorHint —— 头已经出去了，再写还是 superfluous。
			//
			// 正确处置：**在这里收尾，返回 nil**。
			//   1) 头已发、错误帧也已随流下发给客户端（sink 的 error 帧）；
			//   2) 再换号重试毫无意义 —— 客户端已经在读这一条流了，
			//      换号只会产生第二段拼接输出（3.07 codearts 修的就是这个）；
			//   3) 返回 nil 让主循环走"成功"分支（NoteSuccess 会让这个号
			//      记一次成功 —— 但这是真实发生的：上游确实回了错，不是号坏。
			//      若担心误记成功，见下方 NoteFailures 的取舍说明）。
			//
			// 取舍：宁可让它记一次成功，也不要二次写头污染客户端 + 日志。
			// 账号健康度由 applyErrorPolicy 的 kind 分类决定，而这里的 105
			// 已被 3.12 归为 ErrServer（不计入判死），所以不会误杀。
			if sink.wroteHead {
				log.Printf("WARN: [qoder] stream already started, cannot change status uid=%s kind=%v: %s",
					shortUID(cred.UID), qerr.Kind, qerr.Message)
				sink.finish()
				return nil
			}
			return &upstream.Error{
				Kind:   qoderErrToUpstream(qerr.Kind),
				Status: httpStatusFor(qerr.Status),
				Msg:    qerr.Message,
			}
		}
		return err // 传输层错误：交主循环走 transport 抖动换号分支
	}
	sink.finish()
	return nil
}

// isQoderUnauthorized 判断这次失败是不是"凭证层面的未授权"（值得先续期重试）。
//
// 判据收窄到 ErrSessionDead，与 qoder.classifyStatus 的口径一致：
//   - 401/403 → ErrSessionDead（凭证/签名问题，续期可能救回来）
//   - ErrSoftRate / ErrServer / ErrClient 等 → 不重试（换号或重试无意义）
//
// 不在这里判 HTTP 状态码，是因为流内错误可能只有 ErrKind 没有 Status。
func isQoderUnauthorized(err error) bool {
	var qerr *qoder.Error
	if !errors.As(err, &qerr) {
		return false
	}
	return qerr.Kind == qoder.ErrSessionDead
}

// httpStatusFor 上游 status 为 0（流内错误无 HTTP 码）时给一个可读的兜底。
func httpStatusFor(status int) int {
	if status <= 0 {
		return http.StatusBadGateway
	}
	return status
}

// qoderErrToUpstream 把 qoder.ErrKind 映射到主网关的 upstream 错误分类。
//
// 两个包的分类体系显式对齐（不靠 iota 数值碰巧一致）：
//
//	qoder.ErrPlanLimit   → ErrBadParams  权益不足：换号无用，但**不罚号**（不是账号的错）
//	qoder.ErrSoftRate    → ErrServer     限流：可重试
//	qoder.ErrSessionDead → ErrSessionDead 凭证失效：禁用/冷却
//	qoder.ErrNotFound    → ErrBadParams  模型不存在：请求侧问题
//	qoder.ErrServer      → ErrServer
//	qoder.ErrClient      → ErrClient
//
// 与 trae 同纪律：PlanLimit→ErrBadParams 而非 ErrClient（ErrClient 会喂连败计数）。
func qoderErrToUpstream(k qoder.ErrKind) upstream.ErrKind {
	switch k {
	case qoder.ErrPlanLimit:
		return upstream.ErrBadParams
	case qoder.ErrSoftRate:
		return upstream.ErrServer
	case qoder.ErrSessionDead:
		return upstream.ErrSessionDead
	case qoder.ErrNotFound:
		return upstream.ErrBadParams
	case qoder.ErrServer:
		return upstream.ErrServer
	case qoder.ErrClient:
		return upstream.ErrClient
	default:
		return upstream.ErrNone
	}
}

// qoderSink 把 qoder 事件转成 OpenAI 帧写回客户端。
//
// 流式：逐事件写 SSE（首个事件才写响应头）。
// 非流式：累积 content/reasoning/usage/finish，finish() 时一次性写 JSON。
type qoderSink struct {
	w         http.ResponseWriter
	model     string
	stream    bool
	flusher   http.Flusher
	canFlush  bool
	wroteHead bool
	// 非流式累积
	content      strings.Builder
	reasoning    strings.Builder
	usage        *qoder.Usage
	finishReason string
	// ★ 3.02：非流式必须累积 tool_calls。
	//
	// 此前 emitAggregate 的 switch **没有 EventToolCalls 分支**，工具调用事件被静默丢弃，
	// 但 finishReason 照常记成 "tool_calls" —— 客户端看到
	// `finish_reason:"tool_calls"` 却拿不到 `message.tool_calls`，
	// 表现为「模型像要调工具但什么也没给」，工具能力等于失效。
	//
	// 这是 2026-10-19 那次「网关吞 tool_calls」事故的同一形态，只是换了域。
	//
	// 为什么用 append 累加而不是覆盖：上游把一次工具调用**拆成多个 delta 帧**流式下发
	// （第一帧带 id/name + 空 arguments，后续帧只带 arguments 片段）。
	// 流式路径直接把每帧透传给客户端，由客户端按 index 拼接；非流式这里必须自己拼。
	// ★3.18：父请求统计（供 usage回填）。可为 nil（测试直接构造 sink时）。
	//
	//为什么用指针而不是值：done()在请求出口才落账，sink在流中途就要把
	//usage写进去，两者必须**同一个对象**。传值会写到副本上，静默丢数据。
	st *chatStat
	toolCalls []map[string]any
}

// mergeToolCallDeltas 把一次流式下发的 tool_calls delta 合并进累积表。
//
// OpenAI 流式协议里 tool_calls 是**按 index 分片**的：
//
//	帧1: [{index:0, id:"call_x", type:"function", function:{name:"get_weather", arguments:""}}]
//	帧2: [{index:0, function:{arguments:"{\"city\":"}}]
//	帧3: [{index:0, function:{arguments:"\"Beijing\"}"}}]
//
// 所以同 index 的条目要把 `function.arguments` **字符串拼接**，而不是替换。
// 不用 index 时（部分上游省略 index）退回按出现顺序追加。
func (s *qoderSink) mergeToolCallDeltas(deltas []map[string]any) {
	for _, d := range deltas {
		idx, hasIdx := d["index"]
		var pos = -1
		if hasIdx {
			if n, ok := idx.(float64); ok {
				pos = int(n)
			} else if n, ok := idx.(int); ok {
				pos = n
			}
		}
		// 有 index 且该位已有条目 → 合并进它
		if pos >= 0 && pos < len(s.toolCalls) {
			s.mergeOneToolCall(s.toolCalls[pos], d)
			continue
		}
		// 新条目（或上游没给 index）
		cur := map[string]any{}
		s.mergeOneToolCall(cur, d)
		s.toolCalls = append(s.toolCalls, cur)
	}
}

// mergeOneToolCall 把单个 delta 并入已有的 tool_call 条目（arguments 字符串拼接）。
func (s *qoderSink) mergeOneToolCall(dst, delta map[string]any) {
	for k, v := range delta {
		switch k {
		case "index":
			// index 只用于定位，不进最终输出（OpenAI 非流式响应不含 index）
		case "function":
			dm, _ := v.(map[string]any)
			if dm == nil {
				continue
			}
			fn, _ := dst["function"].(map[string]any)
			if fn == nil {
				fn = map[string]any{}
				dst["function"] = fn
			}
			for fk, fv := range dm {
				if fk == "arguments" {
					// 关键：arguments 是分片下发的，必须拼接
					prev, _ := fn["arguments"].(string)
					add, _ := fv.(string)
					fn["arguments"] = prev + add
					continue
				}
				fn[fk] = fv
			}
		default:
			dst[k] = v
		}
	}
}

// newQoderSink st可为 nil（测试直接构造 sinks时不需要 metrics）。
func newQoderSink(w http.ResponseWriter, model string, stream bool, st *chatStat) *qoderSink {
	f, ok := w.(http.Flusher)
	return &qoderSink{w: w, model: model, stream: stream, flusher: f, canFlush: ok, st: st}
}

// emit 处理单个事件。
func (s *qoderSink) emit(ev qoder.Event) error {
	if s.stream {
		return s.emitStream(ev)
	}
	return s.emitAggregate(ev)
}

// emitStream 流式：逐事件写 OpenAI SSE。
func (s *qoderSink) emitStream(ev qoder.Event) error {
	switch ev.Kind {
	case qoder.EventContent, qoder.EventReasoning, qoder.EventToolCalls:
		delta := map[string]any{}
		if ev.Kind == qoder.EventContent && ev.Content != "" {
			delta["content"] = ev.Content
		}
		if ev.Kind == qoder.EventReasoning && ev.Content != "" {
			delta["reasoning_content"] = ev.Content
		}
		if ev.Kind == qoder.EventToolCalls && len(ev.ToolCalls) > 0 {
			delta["tool_calls"] = ev.ToolCalls
		}
		if len(delta) == 0 {
			return nil
		}
		return s.writeChunk(delta, nil)
	case qoder.EventUsage:
		if ev.Usage == nil {
			return nil
		}
		// ★3.18：先回填 chatStat再写给客户端。顺序不影响正确性（两者独立），
		//但放前面能保证「即使写客户端失败，观测也已经落地」——
		//写失败（客户端断连）不该连带丢掉这次的用量观测。
		s.usage = ev.Usage
		s.applyUsage()
		return s.writeChunkWithUsage(ev.Usage)
	case qoder.EventFinish:
		fr := ev.FinishReason
		if fr == "" {
			fr = "stop"
		}
		return s.writeChunk(map[string]any{}, fr)
	case qoder.EventError:
		// ★3.36：**没有输出过任何内容时，不要写头**。
		//
		// 原实现无条件 ensureHead() 后再发错误帧，后果（用户实测）：
		// 上游偶发 105「Login expired」→ 头已写成 200 + SSE →
		// 网关无法改状态码、无法换号重试 → 客户端看到的就是
		// 「403 Login expired」直接暴露。日志里连刷 10 次
		// "stream already started, cannot change status"。
		//
		// 关键事实：wroteHead 只在 ensureHead() 里置 true，而 ensureHead()
		// 只在首次输出时才调用。所以 **wroteHead==false 等价于「一个字节都
		// 没发给客户端」**，此时回滚是完全安全的：返回 error 让主循环
		// 换号重试，客户端根本不知道第一次尝试失败过。
		//
		// 反过来，若已经发过内容（wroteHead==true），仍必须就地发错误帧 ——
		// 换号会产生两段拼接输出（3.07 codearts 修过同一个坑）。
		if !s.wroteHead {
			return &qoder.Error{Kind: ev.ErrKind, Status: ev.ErrCode, Message: ev.ErrMessage}
		}
		s.ensureHead()
		payload, _ := json.Marshal(map[string]any{
			"error": map[string]any{"code": ev.ErrCode, "message": ev.ErrMessage, "type": "qoder_error"},
		})
		_, _ = s.w.Write([]byte("data: " + string(payload) + "\n\n"))
		_, _ = s.w.Write([]byte("data: [DONE]\n\n"))
		if s.canFlush {
			s.flusher.Flush()
		}
		return &qoder.Error{Kind: ev.ErrKind, Status: ev.ErrCode, Message: ev.ErrMessage}
	}
	return nil
}

// emitAggregate 非流式：仅累积，finish() 时一次写。
func (s *qoderSink) emitAggregate(ev qoder.Event) error {
	switch ev.Kind {
	case qoder.EventContent:
		s.content.WriteString(ev.Content)
	case qoder.EventReasoning:
		s.reasoning.WriteString(ev.Content)
	case qoder.EventToolCalls:
		// ★ 3.02：此前缺这个分支 → 工具调用被静默丢弃，但 finish_reason 仍是
		// "tool_calls"，客户端拿到空 tool_calls，工具能力等于失效。
		s.mergeToolCallDeltas(ev.ToolCalls)
	case qoder.EventUsage:
		// ★3.18：非流式同样回填 —— aggregate路径此前只把 usage存进
		// s.usage供响应体用，metrics一直看不到。
		s.usage = ev.Usage
		s.applyUsage()
	case qoder.EventFinish:
		s.finishReason = ev.FinishReason
	case qoder.EventError:
		return &upstream.Error{
			Kind: qoderErrToUpstream(ev.ErrKind), Status: httpStatusFor(ev.ErrCode),
			Msg: ev.ErrMessage,
		}
	}
	return nil
}

// ensureHead 首次输出时才写响应头（流式）。
func (s *qoderSink) ensureHead() {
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

func (s *qoderSink) writeChunk(delta map[string]any, finish any) error {
	if !s.stream {
		return nil
	}
	s.ensureHead()
	chunk := map[string]any{
		"object":  "chat.completion.chunk",
		"model":   s.model,
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
	}
	return s.writeFrame(chunk)
}

// applyUsage把上游 usage回填进 chatStat（3.18）。
//
// ──为什么 sink要拿得到 chatStat ─────────────────────────────────────
//
//qoder/trae/codearts三域各有自己的 sink，它们把 usage写进**发给客户端的
//响应**，却从不写回 chatStat ——于是 metrics那条链路完全看不到这些域。
//表现：models[]里 qoder:dfmodel有159次请求、token却是0；daily[].by_model
//里连这个key都没有。面板"总积分"看着像"这些模型不花钱"。
//
//修法：sink构造时带上 chatStat，收到 usage事件时顺手回填。
//**只回填观测到的字段**，没观测到的不动（保持 toks<0哨兵语义）。
func (s *qoderSink) applyUsage() {
	if s.st == nil || s.usage == nil {
		return
	}
	s.st.hasUsage = true
	s.st.prompt = int(s.usage.PromptTokens)
	s.st.toks = int(s.usage.CompletionTokens)
	// cache命中：qoder把它放在 CachedTokens（顶层或 details里，见 parseUsage）。
	// st.cacheHit是「命中」那一段，与 cn的 prompt_cache_hit_tokens同语义。
	s.st.cacheHit = int(s.usage.CachedTokens)
}

func (s *qoderSink) writeChunkWithUsage(u *qoder.Usage) error {
	if !s.stream {
		return nil
	}
	s.ensureHead()
	chunk := map[string]any{
		"object": "chat.completion.chunk",
		"model": s.model,
		"choices": []any{},
		"usage": normalizeQoderUsage(u),
	}
	return s.writeFrame(chunk)
}

func (s *qoderSink) writeFrame(v any) error {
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

// finish 收尾：流式补 [DONE]；非流式一次性写 JSON。
func (s *qoderSink) finish() {
	if s.stream {
		finish := s.finishReason
		if finish == "" {
			finish = "stop"
		}
		s.ensureHead()
		_ = s.writeChunk(map[string]any{}, finish)
		_, _ = s.w.Write([]byte("data: [DONE]\n\n"))
		if s.canFlush {
			s.flusher.Flush()
		}
		return
	}
	msg := map[string]any{"role": "assistant", "content": s.content.String()}
	if s.reasoning.Len() > 0 {
		msg["reasoning_content"] = s.reasoning.String()
	}
	// ★ 3.02：必须输出 tool_calls，否则这个域的工具能力等于没有。
	//
	// 背景：finish_reason 由上游给的 EventFinish 决定，即使我们没有累积到
	// tool_calls，它依然会是 "tool_calls" —— 于是客户端看到
	// `finish_reason:"tool_calls"` 但 `message.tool_calls` 缺失，
	// 表现为「模型说要调工具，但什么也没给」。
	//
	// 顺带把 content 处理成 ""：有工具调用时 OpenAI 惯例是 content 为 null 或 ""，
	// 这里保留上游实际给的内容（不篡改），只在它为空时不强塞。
	if len(s.toolCalls) > 0 {
		msg["tool_calls"] = s.toolCalls
	}
	finish := s.finishReason
	if finish == "" {
		finish = "stop"
	}
	resp := map[string]any{
		"id":      "qoder-" + s.model,
		"object":  "chat.completion",
		"model":   s.model,
		"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}},
	}
	if s.usage != nil {
		resp["usage"] = normalizeQoderUsage(s.usage)
	}
	s.w.Header().Set("Content-Type", "application/json")
	s.w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(s.w).Encode(resp)
}

// normalizeQoderUsage Qoder Usage → OpenAI usage 字段名。
func normalizeQoderUsage(u *qoder.Usage) map[string]any {
	if u == nil {
		return nil
	}
	out := map[string]any{
		"prompt_tokens":     u.PromptTokens,
		"completion_tokens": u.CompletionTokens,
		"total_tokens":      u.TotalTokens,
	}
	if u.CachedTokens > 0 {
		out["prompt_tokens_details"] = map[string]any{"cached_tokens": u.CachedTokens}
	}
	return out
}
