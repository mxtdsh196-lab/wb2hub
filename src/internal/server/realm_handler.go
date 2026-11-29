// realm_handler.go codearts 域分流：realm=="codearts" 的请求由 codearts.Manager
// 认证链（AK/SK/SecurityToken 签名）处理，与 CN/global 域的 WorkBuddy token 链
// 正交。复用同一账号池（Realm()==codearts 的账号）、同一粘性路由、同一 OpenAI
// 兼容入口（POST /v1/chat/completions）；轮转/退避/成本账本语义与主循环一致。
package server

import (
	"bufio"
	"context"
	"net/http"
	"strings"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/codearts"
	"workbuddy2api/internal/upstream"
)

// codeartsMgr codearts 凭据域管理器（main.go 经 SetCodeartsManager 注入；
// nil = codearts 域关闭，codearts: 模型请求一律按 ErrServer 返回）。
var codeartsMgr *codearts.Manager

// SetCodeartsManager 注入管理器（main.go 启动时调用一次）。
func SetCodeartsManager(m *codearts.Manager) { codeartsMgr = m }

// codeartsRetryLimit 排队重试上限（对齐上游 runner.rs：180 × 10s = 30 分钟）。
const codeartsRetryLimit = 180

// codeartsRetryDelay 排队重试间隔。
const codeartsRetryDelay = 10 * time.Second

// codeartsChat codearts 域 chat 全链路：凭据预刷新 → 签名出站 → SSE 透传 →
// 排队/鉴权重试。成功时已向客户端透传完整流（返回 nil error）。
// 失败时返回 *upstream.Error（与主循环错误信封同构，主循环据此走冷却/换号）。
func (h *Handler) codeartsChat(ctx context.Context, w http.ResponseWriter, acct *auth.Auth, body []byte, model string, st *chatStat) error {
	if codeartsMgr == nil {
		return &upstream.Error{
			Kind: upstream.ErrServer, Status: http.StatusServiceUnavailable,
			Msg: "codearts domain disabled (manager not configured)",
		}
	}
	c := codearts.CredentialOf(acct)
	if !c.Usable() {
		return &upstream.Error{
			Kind: upstream.ErrSessionDead, Status: http.StatusServiceUnavailable,
			Msg: "codearts credential not usable (re-login required)",
		}
	}

	// 凭据临近过期 → 先 refresh（失败按 ErrSessionDead 返回，主循环冷却换号）。
	if codeartsMgr.NeedsRefresh(acct, h.cfg.RefreshSkew) {
		if err := codeartsMgr.Refresh(acct); err != nil {
			return &upstream.Error{
				Kind: upstream.ErrSessionDead, Status: http.StatusServiceUnavailable,
				Msg: "codearts refresh failed: " + err.Error(),
			}
		}
		c = codearts.CredentialOf(acct)
		if !c.Usable() {
			return &upstream.Error{
				Kind: upstream.ErrSessionDead, Status: http.StatusServiceUnavailable,
				Msg: "codearts credential missing after refresh",
			}
		}
	}

	authRefreshed := false
	// streamStarted 一旦为 true 表示响应已开始下发（写过头或数据），
	// 此后**不能**再换账号重试 —— 客户端那头已经收到半截流，
	// 重放只会让它收到两段拼接的内容。见下方各分支的处理。
	streamStarted := false
	for attempt := 0; attempt < codeartsRetryLimit; attempt++ {
		rc, status, respBody, err := codeartsMgr.ChatStream(ctx, c, body, model)
		if err != nil {
			// ★ 3.07：客户端断连（ctx 取消）不是账号故障，必须归 ErrLocalFault。
			//
			// 原实现 `return err` 返回裸 error，而主循环用 errors.As(cerr, &cuerr)
			// 判断——裸 error 不是 *upstream.Error，于是掉进"传输层错误"分支：
			//
			//	h.cfg.Pool.NoteFailures(acct.UID)   // 连败降权计数 +1
			//
			// degradeThreshold=5 → **用户连续 5 次在排队中途取消，
			// 就把 codearts 账号降权 10 分钟**。这与 11133 误罚、
			// DNS 残留旧网关同型：非账号自身问题被记成账号失败。
			// 断连/取消是本地侧事件，与账号健康无关。
			if ctx.Err() != nil {
				return &upstream.Error{
					Kind: upstream.ErrLocalFault, Status: 0,
					Msg: "codearts request canceled: " + ctx.Err().Error(),
				}
			}
			// 传输层错误（非 *Error）：返回给主循环走 transport 抖动换号分支。
			return err
		}
		if status == http.StatusOK {
			// 200：消费 SSE 流。CodeArts 以 HTTP 200 + SSE 内嵌 error_code 返回
			// 排队/限流（InferHub.ModelArts.81111.429 TPM 超限等）——可重试排队
			// 错误延迟重试整个 chat 请求；不可重试错误透传 error 帧后返回。
			queueErr, sseErr, wrote := consumeCodeartsSSE(w, rc, st)
			if wrote {
				streamStarted = true
			}
			rc.Close()
			if queueErr != "" {
				// ★ 3.07：已经下发过内容就不能重试（会导致两段拼接的流 +
				// 二次 WriteHeader）。此时如实报错让调用方中止。
				if streamStarted {
					return &upstream.Error{
						Kind: upstream.ErrServer, Status: http.StatusServiceUnavailable,
						Msg: "codearts queued after partial stream: " + queueErr,
					}
				}
				if attempt >= codeartsRetryLimit-1 {
					return &upstream.Error{
						Kind: upstream.ErrServer, Status: http.StatusServiceUnavailable,
						Msg: "codearts queue wait timed out after 30 minutes",
					}
				}
				select {
				case <-ctx.Done():
					// 同上的口径：排队期间断连不是账号故障。
					return &upstream.Error{
						Kind: upstream.ErrLocalFault, Status: 0,
						Msg: "codearts queue wait canceled: " + ctx.Err().Error(),
					}
				case <-time.After(codeartsRetryDelay):
				}
				continue
			}
			if sseErr != "" {
				return &upstream.Error{
					Kind: upstream.ErrBadParams, Status: http.StatusBadRequest,
					Msg: sseErr,
				}
			}
			return nil // 成功：流已透传
		}
		// 非 200 错误分支。
		errText := string(respBody)
		// 鉴权失败（SecurityToken 过期/被吊销/APIG.0602）：刷新一次凭据后重试。
		if codearts.ChatAuthRetryable(status, errText) && !authRefreshed {
			authRefreshed = true
			if rerr := codeartsMgr.Refresh(acct); rerr == nil {
				c = codearts.CredentialOf(acct)
				continue
			}
		}
		// 排队限流（TM.00001041 / peak usage 文案）：延迟重试。
		if codearts.ChatQueueRetryable(status, errText) {
			if attempt >= codeartsRetryLimit-1 {
				return &upstream.Error{
					Kind: upstream.ErrServer, Status: http.StatusServiceUnavailable,
					Msg: "codearts queue wait timed out after 30 minutes",
				}
			}
			select {
			case <-ctx.Done():
				return &upstream.Error{
					Kind: upstream.ErrLocalFault, Status: 0,
					Msg: "codearts queue wait canceled: " + ctx.Err().Error(),
				}
			case <-time.After(codeartsRetryDelay):
			}
			continue
		}
		// 其余错误：按 HTTP 状态分类（上游原文透传，与主循环同口径）。
		return &upstream.Error{
			Kind: upstream.Classify(status, errText), Status: status, Msg: errText,
		}
	}
	return &upstream.Error{
		Kind: upstream.ErrServer, Status: http.StatusServiceUnavailable,
		Msg: "codearts retry exhausted",
	}
}

// applyCodeartsUsage把 codearts的 usage回填进 chatStat（3.18）。
//
// ──为什么这个域最惨 ─────────────────────────────────────────────────
//
//qoder/trae至少解析了 usage（只是没回填）；codearts连 chatRaw里都没有
//Usage字段——整条链路对用量是**完全盲**的。所以它在 metrics里连"请求过
//几次"都看不到（noteDailyLocked以 hasUsage为门槛，这个域永远是 false）。
//
//只回填上游真的给了的字段：ok=false的帧根本不会走到这里（见调用点的
// codearts.UsageOf）。
func applyCodeartsUsage(st *chatStat, prompt, completion, cacheHit, cacheMiss int) {
	if st == nil {
		return
	}
	st.hasUsage = true
	st.prompt = prompt
	st.toks = completion
	st.cacheHit = cacheHit
	st.cacheMiss = cacheMiss
}

// consumeCodeartsSSE返回 (queueErr, sseErr, wrote bool)。
//
// ★ 3.07 修复三处缺陷（2026-10-24 审查发现）：
//
//	① 不再一上来就 WriteHeader(200)。
//
//	  原实现第 6 行就是 `w.WriteHeader(http.StatusOK)`，而调用方在
//	  queueErr != "" 时会 `continue` 重试 —— 第二次进入本函数又调一次
//	  WriteHeader，Go 打 `superfluous response.WriteHeader call`；更糟的是
//	  第一次可能已转发过若干正常帧，客户端会收到**两段拼接的流**：第一段
//	  截断在半句，第二段从头开始。
//
//	  现在改为**惰性写头**：拿到第一个要下发的字节时才 WriteHeader。
//	  若在写头之前就撞到可重试排队错误 → 什么都没写过，重试是干净的。
//
//	② 检查 scanner.Err()。
//
//	  原实现 `for scanner.Scan() { ... }` 之后直接补 [DONE] 返回成功。
//	  而 scanner.Buffer 上限是 4MB —— 单帧超限（超长 tool_calls 或大 usage
//	  帧）时 Scan() 返回 false，代码把它当成"流自然结束"，补一个 [DONE]
//	  就报成功。客户端拿到悄悄截断的回复，账号还被记 NoteSuccess。
//	  静默截断是最难查的一类故障，必须显式区分。
//
//	③ wrote 出参让调用方能判断"响应已经发出去了"。
//
//	  一旦写过任何字节，就不该再换号重试（那头已经不可撤回了），也不该
//	  把失败记到账号头上 —— 那时客户端看到的是半截流，需要的是中止而不是重放。
func consumeCodeartsSSE(w http.ResponseWriter, rc interface{ Read([]byte) (int, error) }, st *chatStat) (queueErr, sseErr string, wrote bool) {
	flusher, canFlush := w.(http.Flusher)

	// writeHead 惰性写响应头：只在真的要下发第一段数据时调一次。
	// wrote 同时充当"头已写"的标记（头和数据是同一次提交）。
	writeHead := func() {
		if wrote {
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		wrote = true
	}
	emit := func(b []byte) {
		writeHead()
		_, _ = w.Write(b)
		if canFlush {
			flusher.Flush()
		}
	}

	scanner := bufio.NewScanner(rc)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(line[5:])
		if payload == "[DONE]" {
			emit([]byte("data: [DONE]\n\n"))
			return "", "", wrote
		}
		ev := codearts.ParseSseEvent([]byte(payload))
		// SSE 内嵌错误检测（HTTP 200 + error_code/error_msg）。
		if ev.ErrorCode != "" {
			if codearts.IsSseQueueErrorCode(ev.ErrorCode) {
				// 可重试排队：**不发任何字节**，让调用方的重试是干净的。
				// 若此前已转发过正常帧（wrote=true），调用方不能重试
				// （见 codeartsChat 对 wrote 的处理）。
				return ev.ErrorCode, "", wrote
			}
			// 不可重试：透传 error 帧 + [DONE] 兜底。
			emit([]byte("data: " + payload + "\n\n"))
			emit([]byte("data: [DONE]\n\n"))
			return "", ev.ErrorCode, wrote
		}
//正常事件直通（OpenAI兼容格式原样转发）。
		// ★3.18：转发前先抓 usage回填 ——codearts此前全链路不记用量，
		//在 metrics里连"请求过几次"都没有。UsageOf对无 usage的帧返回
		// ok=false，不会把"没观测到"写成"0 token"。
		if p, c, ch, cm, ok := codearts.UsageOf([]byte(payload)); ok {
			applyCodeartsUsage(st, p, c, ch, cm)
		}
		emit([]byte("data: " + payload + "\n\n"))
	}
	// ★ 扫描提前终止必须区分两种原因：正常 EOF vs 单帧超限/读错误。
	if err := scanner.Err(); err != nil {
		// 已下发过部分内容 → 无法回滚，只能补一个 [DONE] 收尾并如实报错，
		// 让调用方知道这是一条**残缺**的流（不能记 NoteSuccess）。
		if wrote {
			emit([]byte("data: [DONE]\n\n"))
			return "", "codearts stream aborted: " + err.Error(), wrote
		}
		// 还没写过任何字节 → 干净失败，可作为服务端错误重试/换号。
		return "", "codearts stream read error: " + err.Error(), wrote
	}
	// 流自然结束（无 [DONE]）：补一个兜底帧。
	emit([]byte("data: [DONE]\n\n"))
	return "", "", wrote
}
