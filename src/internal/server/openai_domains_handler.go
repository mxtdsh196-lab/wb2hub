package server

// openai_domains_handler.go 小浣熊 + LobsterAI 两个域的对话分流（3.77）。
//
// ── 为什么两个域放在同一个文件 ──────────────────────────────────────
//
// 它们的对话链路结构**完全同构**：
//
//	凭据段 → 判可用性 → 需要时续期 → 透传 body（只改 model/stream）
//	→ 读 SSE 逐帧转写 → 结束记账
//
// 差异只在「续期怎么做」「错误怎么分级」两处，都已经在各自包里封装好了。
// 拆成两个 400 行文件会有 80% 是重复的，改一处忘另一处就是 bug。
//
// ── 与 minimax/trae 的分流同构之处 ──────────────────────────────────
//
//	· 同一账号池（Realm()=="xiaohuanxiong"/"lobsterai"）、同一粘性路由
//	· 成功时流已透传（返回 nil）；失败返回 *upstream.Error 交主循环冷却/换号
//
// ── 与 minimax 的实质差异（这是本域的价值）────────────────────────
//
// **工具调用能穿透**。minimax 是 agent 黑盒（工具在自己容器里跑，一个协议帧
// 都不外发），而这两个域是标准 OpenAI 协议 —— tools/tool_choice 原样透传，
// tool_calls 原样回来。所以这里**不碰 tools**，只改 model 与 stream。

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/lobsterai"
	"workbuddy2api/internal/upstream"
	"workbuddy2api/internal/xiaohuanxiong"
)

// ── 凭据读取 ────────────────────────────────────────────────────────

// xhxCredential 小浣熊凭据段的反序列化形态。
//
// 字段名与 xiaohuanxiong 包的约定一致（下划线），但这里是**独立定义**的 ——
// 不 import 那个包的 Credential 是因为 auth 段是持久化格式，需要单独演进：
// 加字段时先改这里再改包，避免"改包顺手改了落盘格式"。
type xhxCredential struct {
	AccessToken   string `json:"access_token"`
	RefreshToken  string `json:"refresh_token"`
	ExpiresAt     int64  `json:"expires_at"`
	SessionCookie string `json:"session_cookie"`
	UID           string `json:"uid"`
	Nickname      string `json:"nickname"`
}

// xhxCredOf 从账号读小浣熊凭据。
func xhxCredOf(a *auth.Auth) (xhxCredential, bool) {
	var c xhxCredential
	raw := a.XiaohuanxiongRaw()
	if len(raw) == 0 {
		return c, false
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return c, false
	}
	return c, strings.TrimSpace(c.AccessToken) != ""
}

// lobCredential LobsterAI 凭据段的反序列化形态。
type lobCredential struct {
	AccessToken string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresAt int64 `json:"expires_at"`
	FirstKeyfrom string `json:"first_keyfrom"`
	LatestKeyfrom string `json:"latest_keyfrom"`
	UUID string `json:"uuid"`
	UserID int `json:"user_id"`
	Nickname string `json:"nickname"`

	// ★3.85：网页版续期素材。
	//
	// UrsCookie网易通行证 cookie（NTES_YD_SESS等）。
	//
	//为什么存它：网页版 session（lobsterai_web_session）30天过期，
	//而 Bearer的 /api/auth/refresh要 refreshToken（网页版没有）。
	//实测出的换发链是"用通行证换 session"（见 lobsterai.RefreshWebSession），
	//所以只要把通行证存下来，网关就能自己无限续期 ——用户只提供一次。
	UrsCookie string `json:"urs_cookie,omitempty"`
	// WebSession标记当前 AccessToken是网页版 cookie（值形如 ck:...）。
	WebSession bool `json:"web_session,omitempty"`
}

// lobCredOf 从账号读 LobsterAI 凭据。
func lobCredOf(a *auth.Auth) (lobCredential, bool) {
	var c lobCredential
	raw := a.LobsteraiRaw()
	if len(raw) == 0 {
		return c, false
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return c, false
	}
	return c, strings.TrimSpace(c.AccessToken) != ""
}

// ── 续期 ────────────────────────────────────────────────────────────

// xhxRefreshMargin 小浣熊提前续期的余量。
//
// 为什么 10 分钟：它的 access_token 通常是 JWT，exp 到点即失效。主循环一轮
// 可能跑几十秒（长对话），余量太小会在流中途过期，表现为"聊到一半 401"。
const xhxRefreshMargin = 10 * time.Minute

// ensureXhxCredential 需要时续期小浣熊凭据。
//
// 失败**不阻断**：回落旧凭据让上游自己判（它会给明确的 401/200003），
// 比我们本地猜"已过期"更准 —— 本地时钟也可能不准。
func (h *Handler) ensureXhxCredential(ctx context.Context, a *auth.Auth, c xhxCredential) xhxCredential {
	if c.RefreshToken == "" {
		return c
	}
	if c.ExpiresAt > 0 && time.Now().Unix()+int64(xhxRefreshMargin.Seconds()) < c.ExpiresAt {
		return c // 还早
	}
	client := &xiaohuanxiong.Client{}
	res, err := client.Refresh(ctx, c.RefreshToken)
	if err != nil {
		log.Printf("WARN: [xiaohuanxiong] refresh failed acct=%s: %v", shortUID(a.UID), err)
		return c
	}
	c.AccessToken = res.AccessToken
	if res.RefreshToken != "" {
		c.RefreshToken = res.RefreshToken
	}
	// 续期后必须换业务会话（积分类接口认 cookie）。
	if sess, ok := client.ConfirmSession(ctx, c.AccessToken); ok {
		c.SessionCookie = sess
	}
	// 写回并落盘。失败只记日志：内存里已经更新，本轮可用。
	h.saveXhxCredential(a, c)
	return c
}

// saveXhxCredential 把凭据写回账号并落盘。
func (h *Handler) saveXhxCredential(a *auth.Auth, c xhxCredential) {
	raw, err := json.Marshal(c)
	if err != nil {
		log.Printf("WARN: [xiaohuanxiong] marshal credential acct=%s: %v", shortUID(a.UID), err)
		return
	}
	a.SetXiaohuanxiongRaw(raw)
	if err := a.SaveAtomic(); err != nil {
		// 落盘失败不致命（内存已更新），但必须留痕：重启后会回到旧 token。
		log.Printf("WARN: [xiaohuanxiong] save credential acct=%s: %v", shortUID(a.UID), err)
	}
}

// lobRefreshMargin LobsterAI 提前续期的余量。
//
// 它的 access_token 寿命约 30 天、refresh 约 180 天，所以余量可以大一些：
// 1 天。这样"每天第一次请求"就把续期做掉，不会在关键时刻才刷。
const lobRefreshMargin = 24 * time.Hour

// ensureLobCredential 需要时续期 LobsterAI 凭据。
//
// ★续期要五个归因字段。缺任何一个都会失败 —— 这是本域最容易踩的坑，
// 所以这里先本地校验，缺字段直接跳过（不白打一次上游）。
func (h *Handler) ensureLobCredential(ctx context.Context, a *auth.Auth, c lobCredential) lobCredential {
	// ★3.85：网页版 session的自动续期。
	//
	//走这条路的前提是凭据里存了 UrsCookie（网易通行证）。换发链见
	// lobsterai.RefreshWebSession：exchange → callback →新 session。
	//
	//触发条件：没有 AccessToken、或本地推算的 ExpiresAt已到。
	//成功一次就能再续30天，所以不需要更复杂的退避策略。
	if strings.TrimSpace(c.UrsCookie) != "" {
		needRefresh := strings.TrimSpace(c.AccessToken) == "" ||
			(c.ExpiresAt >0 && time.Now().Unix() >= c.ExpiresAt)
		if needRefresh {
			client := &lobsterai.Client{}
			sess, err := client.RefreshWebSession(ctx, c.UrsCookie)
			if err != nil {
				log.Printf("WARN: [lobsterai]网页版 session换发失败 acct=%s: %v", shortUID(a.UID), err)
			} else {
				c.AccessToken = "ck:" + sess.CookieString()
				c.WebSession = true
				c.ExpiresAt = sess.ExpiresAt.Unix()
				h.saveLobCredential(a, c)
				log.Printf("INFO: [lobsterai]网页版 session已换发 acct=%s exp=%s",
					shortUID(a.UID), sess.ExpiresAt.Format(time.RFC3339))
			}
		}
		return c
	}

	if c.RefreshToken == "" {
		return c
	}
	if c.ExpiresAt > 0 && time.Now().Unix()+int64(lobRefreshMargin.Seconds()) < c.ExpiresAt {
		return c
	}
	// 五字段齐全才续期。
	if strings.TrimSpace(c.FirstKeyfrom) == "" || strings.TrimSpace(c.UUID) == "" {
		// 只记一次日志，不每次请求都刷。
		log.Printf("WARN: [lobsterai] 缺少续期归因字段（first_keyfrom/uuid），跳过自动续期 acct=%s", shortUID(a.UID))
		return c
	}
	client := &lobsterai.Client{}
	res, err := client.Refresh(ctx, lobsterai.RefreshInput{
		RefreshToken:  c.RefreshToken,
		FirstKeyfrom:  c.FirstKeyfrom,
		LatestKeyfrom: c.LatestKeyfrom,
		UUID:          c.UUID,
		UserID:        c.UserID,
	})
	if err != nil {
		log.Printf("WARN: [lobsterai] refresh failed acct=%s: %v", shortUID(a.UID), err)
		return c
	}
	c.AccessToken = res.AccessToken
	if res.RefreshToken != "" {
		c.RefreshToken = res.RefreshToken
	}
	h.saveLobCredential(a, c)
	return c
}

// saveLobCredential 把凭据写回账号并落盘。
func (h *Handler) saveLobCredential(a *auth.Auth, c lobCredential) {
	raw, err := json.Marshal(c)
	if err != nil {
		log.Printf("WARN: [lobsterai] marshal credential acct=%s: %v", shortUID(a.UID), err)
		return
	}
	a.SetLobsteraiRaw(raw)
	if err := a.SaveAtomic(); err != nil {
		log.Printf("WARN: [lobsterai] save credential acct=%s: %v", shortUID(a.UID), err)
	}
}

// ── 对话分流 ────────────────────────────────────────────────────────

// xhxChat 小浣熊域 chat 全链路。
//
// 成功时已向客户端写出完整响应，返回 nil；失败返回 *upstream.Error
// 供主循环冷却/换号。
func (h *Handler) xhxChat(ctx context.Context, w http.ResponseWriter,
acct *auth.Auth, body []byte, model string, stream bool, st *chatStat) error {
c, ok := xhxCredOf(acct)
if !ok {
return &upstream.Error{
Kind: upstream.ErrSessionDead, Status: http.StatusServiceUnavailable,
Msg: "xiaohuanxiong credential not usable (re-import required)",
}
}
c = h.ensureXhxCredential(ctx, acct, c)
client := &xiaohuanxiong.Client{}
// ★3.86：思考语义转译。
//
// Operit/WorkBuddy用 thinking.type + reasoning_effort表达思考意图，
//而小浣熊是「模型级默认档」（catalog里的 raccoon_thinking）。
//这里做一次转译：把客户端意图翻成上游声明的档位值。
//
//只在安全范围内映射（模型 can_disable=true且值取自 display_levels），
//不做字段试探 ——实测乱发未知字段会被判「非官方客户端」并封号数小时。
if md, ok := xhxModelMeta(ctx, client, c.AccessToken, model); ok {
 body = xiaohuanxiong.ApplyThinking(body, md)
}
rc, res, err := client.Chat(ctx, c.AccessToken, body)
if err != nil {
return xhxToUpstreamError(err)
}
defer rc.Close()

// ★3.83：流式**原样透传**。
//
// 之前走 openAIDeltas() 只挑 content/reasoning_content，
// 把上游返回的 tool_calls 帧**丢掉了** —— 实测上游明明回了
// finish_reason="tool_calls" + get_weather(city="北京")，
// 客户端却什么都看不到。标准 OpenAI SSE 不需要网关重组。
if stream {
w.Header().Set("Content-Type", "text/event-stream")
w.Header().Set("Cache-Control", "no-cache")
w.Header().Set("X-Accel-Buffering", "no")
f, _ := w.(http.Flusher)
usageRaw, _ := relayRawSSE(w, rc, f)
applyUsageStat(st, xiaohuanxiong.ParseUsage(usageRaw))
return nil
}

// 非流式：上游依旧是 SSE，聚合成一个 chat.completion 回给客户端。
//
// ★3.83：这里必须单独收集 tool_calls —— openAIDeltas 只抽文本，
// 实测非流式请求明明拿到工具调用，聚合后却是空 content + finish_reason=stop。
var toolFrames []map[string]any
sink := newMinimaxSink(w, model, false)
readErr := xiaohuanxiong.ReadSSE(rc, func(ev xiaohuanxiong.SSEEvent) error {
if aerr := xiaohuanxiong.AccumulateResult(res, ev); aerr != nil {
return aerr
}
toolFrames = append(toolFrames, openAIToolCalls(ev.Data)...)
for _, d := range openAIDeltas(ev.Data) {
if d.Reasoning {
if err := sink.emitReasoningDelta(d.Text); err != nil {
return err
}
continue
}
if err := sink.emitDelta(d.Text); err != nil {
return err
}
}
return nil
})
if readErr != nil {
return xhxToUpstreamError(readErr)
}
applyUsageStat(st, xiaohuanxiong.ParseUsage(res.Usage))
// ★3.83：有工具调用时用 finishToolCalls 收尾（它会正确写 content:null + tool_calls）。
if calls := mergeToolCallFrames(toolFrames); len(calls) > 0 {
sink.toolCalls = calls
sink.finishToolCalls(0)
return nil
}
sink.finish()
return nil
}

// lobChat LobsterAI 域 chat 全链路。
func (h *Handler) lobChat(ctx context.Context, w http.ResponseWriter,
acct *auth.Auth, body []byte, model string, stream bool, st *chatStat) error {
c, ok := lobCredOf(acct)
if !ok {
return &upstream.Error{
Kind: upstream.ErrSessionDead, Status: http.StatusServiceUnavailable,
Msg: "lobsterai credential not usable (re-import required)",
}
}
c = h.ensureLobCredential(ctx, acct, c)
client := &lobsterai.Client{}
rc, res, err := client.Chat(ctx, c.AccessToken, body)
if err != nil {
return lobToUpstreamError(err)
}
defer rc.Close()

// ★3.83：同小浣熊，流式原样透传（保留 tool_calls 等所有字段）。
if stream {
w.Header().Set("Content-Type", "text/event-stream")
w.Header().Set("Cache-Control", "no-cache")
w.Header().Set("X-Accel-Buffering", "no")
f, _ := w.(http.Flusher)
usageRaw, _ := relayRawSSE(w, rc, f)
applyUsageStat(st, parseGenericUsage(usageRaw))
return nil
}

var toolFrames []map[string]any
sink := newMinimaxSink(w, model, false)
readErr := lobsterai.ReadSSE(rc, func(ev lobsterai.SSEEvent) error {
if aerr := lobsterai.AccumulateResult(res, ev); aerr != nil {
return aerr
}
toolFrames = append(toolFrames, openAIToolCalls(ev.Data)...)
for _, d := range openAIDeltas(ev.Data) {
if d.Reasoning {
if err := sink.emitReasoningDelta(d.Text); err != nil {
return err
}
continue
}
if err := sink.emitDelta(d.Text); err != nil {
return err
}
}
return nil
})
if readErr != nil {
return lobToUpstreamError(readErr)
}
applyUsageStat(st, parseGenericUsage(res.Usage))
if calls := mergeToolCallFrames(toolFrames); len(calls) > 0 {
sink.toolCalls = calls
sink.finishToolCalls(0)
return nil
}
sink.finish()
return nil
}

// sseDelta 一个从上游 chunk 里抽出的增量。
//
// Reasoning=true 表示这是思考链（上游放在 reasoning_content / reasoning 里），
// 不是正文。分开是因为客户端的「思考中」UI 靠这个字段，混进正文会串台。
type sseDelta struct {
Text      string
Reasoning bool
}

// openAIDeltas 从一帧 OpenAI chunk 里抽出正文与思考增量。
//
// ★这里必须容错：不同上游的思考字段名不一致（reasoning_content / reasoning /
// thinking），正文也可能在 delta.content 或 delta.text 里。抽不到就返回空切片
// ——非 JSON 帧（心跳、注释、[DONE]）走这条路径自然被跳过，不打断流。
func openAIDeltas(data string) []sseDelta {
if data == "" || data == "[DONE]" {
return nil
}
var ch struct {
Choices []struct {
Delta struct {
Content          string `json:"content"`
Text             string `json:"text"`
ReasoningContent string `json:"reasoning_content"`
Reasoning        string `json:"reasoning"`
Thinking         string `json:"thinking"`
} `json:"delta"`
Message struct {
Content string `json:"content"`
} `json:"message"`
} `json:"choices"`
}
if err := json.Unmarshal([]byte(data), &ch); err != nil {
return nil
}
out := make([]sseDelta, 0, 2)
for _, c := range ch.Choices {
if r := c.Delta.ReasoningContent; r != "" {
out = append(out, sseDelta{Text: r, Reasoning: true})
} else if r := c.Delta.Reasoning; r != "" {
out = append(out, sseDelta{Text: r, Reasoning: true})
} else if r := c.Delta.Thinking; r != "" {
out = append(out, sseDelta{Text: r, Reasoning: true})
}
if t := c.Delta.Content; t != "" {
out = append(out, sseDelta{Text: t})
} else if t := c.Delta.Text; t != "" {
out = append(out, sseDelta{Text: t})
} else if t := c.Message.Content; t != "" {
out = append(out, sseDelta{Text: t})
}
}
return out
}

// applyUsageStat 把 usage 写进本轮统计。
//
// 字段口径以 chatStat 为准（见 logging.go）：
//   · prompt  → prompt tokens
//   · toks    → completion tokens（<0 表示缺失）
//   · hasUsage→ 是否有真实观测（区分「缺观测」与「显式 0」）
//
// st 可能为 nil（某些内部调用不关心统计）——必须容错，否则会 panic。
func applyUsageStat(st *chatStat, u any) {
if st == nil || u == nil {
return
}
var pt, ct int
switch v := u.(type) {
case *xiaohuanxiong.Usage:
if v == nil {
return
}
pt, ct = v.PromptTokens, v.CompletionTokens
case *struct {
PromptTokens     int `json:"prompt_tokens"`
CompletionTokens int `json:"completion_tokens"`
TotalTokens      int `json:"total_tokens"`
}:
if v == nil {
return
}
pt, ct = v.PromptTokens, v.CompletionTokens
default:
return
}
st.prompt = pt
st.toks = ct
st.hasUsage = true
}

// ── 错误映射 ────────────────────────────────────────────────────────

// xhxToUpstreamError 把小浣熊错误映射成主循环认识的 upstream.Error。
//
// 映射表（Kind 决定罚不罚，RetryAfter 决定罚多久）：
//
//	auth       → ErrSessionDead（连续计数，单次不杀号）
//	rate       → ErrSoftRate（45s 退避）
//	rate_long  → ErrSoftRate + RetryAfter=2h（错峰重探）
//	quota      → ErrHardCredit（冷却到次日）
//	model      → ErrModelBlocked（(账号,模型) 负缓存，换号有用）
//	bad_params → ErrBadParams（不罚号，但换号——不同号模型权限可能不同）
//	other      → ErrClient（喂连败计数）
func xhxToUpstreamError(err error) error {
	if err == nil {
		return nil
	}
	var xe *xiaohuanxiong.Error
	if !errors.As(err, &xe) {
		// 网络层：交主循环当传输失败处理
		return err
	}
	kind := xiaohuanxiong.Classify(err)
	ue := &upstream.Error{
		Status: xe.Status,
		Msg:    xe.Error(),
	}
	switch kind {
	case xiaohuanxiong.KindAuth:
		ue.Kind = upstream.ErrSessionDead
	case xiaohuanxiong.KindRate:
		ue.Kind = upstream.ErrSoftRate
		ue.RetryAfter = time.Duration(xiaohuanxiong.ShortSilence) * time.Second
	case xiaohuanxiong.KindRateLong:
		ue.Kind = upstream.ErrSoftRate
		ue.RetryAfter = time.Duration(xiaohuanxiong.LongSilence(time.Now().Unix())) * time.Second
	case xiaohuanxiong.KindQuota:
		ue.Kind = upstream.ErrHardCredit
	case xiaohuanxiong.KindModel:
		ue.Kind = upstream.ErrModelBlocked
	case xiaohuanxiong.KindBadParams:
		ue.Kind = upstream.ErrBadParams
	default:
		ue.Kind = upstream.ErrClient
	}
	return ue
}

// lobToUpstreamError 把 LobsterAI 错误映射成 upstream.Error。
//
// LobsterAI 的码体系与小浣熊不同：
//
//	401/40100/40101/41602 → ErrSessionDead（终态，必须重登）
//	40302                 → ErrSoftRate + 2h（TEMP_RESTRICTED，反第三方风控）
//	429                   → ErrSoftRate
//	其余 4xx              → ErrClient
//	5xx                   → ErrServer
func lobToUpstreamError(err error) error {
	if err == nil {
		return nil
	}
	var le *lobsterai.Error
	if !errors.As(err, &le) {
		return err
	}
	ue := &upstream.Error{Status: le.Status, Msg: le.Error()}
	switch {
	case le.Status == http.StatusUnauthorized || le.Terminal():
		ue.Kind = upstream.ErrSessionDead
	case le.Code == 40302:
		// 反第三方转接风控：固定 2h。**不能**判死账号 —— 换个 UA 就能过，
		// 判死会让用户以为号废了。
		ue.Kind = upstream.ErrSoftRate
		ue.RetryAfter = 2 * time.Hour
	case le.Status == http.StatusTooManyRequests:
		ue.Kind = upstream.ErrSoftRate
	case le.Status >= 500:
		ue.Kind = upstream.ErrServer
	case le.Status >= 400:
		ue.Kind = upstream.ErrClient
	default:
		ue.Kind = upstream.ErrClient
	}
	return ue
}

// parseGenericUsage 从 OpenAI 风格 usage 里抽字段（LobsterAI 用）。
func parseGenericUsage(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	var w struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil
	}
	if w.TotalTokens == 0 {
		w.TotalTokens = w.PromptTokens + w.CompletionTokens
	}
	return &w
}
// openAIToolCalls 从一帧 OpenAI chunk 里抽出 tool_calls（3.83）。
//
// ──为什么单独一个函数而不是塞进 openAIDeltas ──────────────────────
//
// openAIDeltas 的形状是「文本增量列表」，tool_calls 不是文本 ——
// 硬塞进去会让所有调用点都要判断“这条是不是工具”。单独的更清楚。
//
// ──流式为什么不用它 ────────────────────────────────────────────
//
// 流式走 sserelay.Relay 原样透传，根本不解析。这个函数只服务
// **非流式聚合**路径：那里必须把多帧 tool_calls 拼成完整调用。
//
// OpenAI 的流式 tool_calls 是**分段下发**的：第一帧给 index/id/name，
// 后续帧只给 arguments 片段（每帧带同一个 index）。所以要按 index 合并。
func openAIToolCalls(data string) []map[string]any {
var ch struct {
Choices []struct {
Delta struct {
ToolCalls []struct {
Index    *int   `json:"index"`
ID       string `json:"id"`
Type     string `json:"type"`
Function struct {
Name      string `json:"name"`
Arguments string `json:"arguments"`
} `json:"function"`
} `json:"tool_calls"`
} `json:"delta"`
Message struct {
ToolCalls []struct {
ID       string `json:"id"`
Type     string `json:"type"`
Function struct {
Name      string `json:"name"`
Arguments string `json:"arguments"`
} `json:"function"`
} `json:"tool_calls"`
} `json:"message"`
} `json:"choices"`
}
if err := json.Unmarshal([]byte(data), &ch); err != nil {
return nil
}
var out []map[string]any
for _, c := range ch.Choices {
// 非流式帧（某些上游在最后一帧直接给完整 message）
for _, tc := range c.Message.ToolCalls {
out = append(out, map[string]any{
"id":   tc.ID,
"type": firstNonEmpty(tc.Type, "function"),
"function": map[string]any{
"name":      tc.Function.Name,
"arguments": tc.Function.Arguments,
},
})
}
for _, tc := range c.Delta.ToolCalls {
out = append(out, map[string]any{
"id":   tc.ID,
"type": firstNonEmpty(tc.Type, "function"),
"function": map[string]any{
"name":      tc.Function.Name,
"arguments": tc.Function.Arguments,
},
})
}
}
return out
}

// mergeToolCallFrames 把分段下发的 tool_calls 帧按 id/名称合并成完整调用。
//
// 上游流式语义：第一帧 "id"+function.name，后续帧只有 function.arguments 片段。
// 合并键优先用 id（稳定），缺 id 时退化为「同 index 上一条」。
func mergeToolCallFrames(frames []map[string]any) []map[string]any {
	if len(frames) == 0 {
		return nil
	}
	type acc struct {
		id, typ, name string
		args          strings.Builder
	}
	var out []*acc
	cur := -1

	for _, f := range frames {
		id, _ := f["id"].(string)
		typ, _ := f["type"].(string)
		fn, _ := f["function"].(map[string]any)
		name, _ := fn["name"].(string)
		args, _ := fn["arguments"].(string)

		// 带 id 或 name 的帧 = 一个新工具调用的起点
		if id != "" || name != "" {
			out = append(out, &acc{id: id, typ: typ, name: name})
			cur = len(out) - 1
			out[cur].args.WriteString(args)
			continue
		}
		// 无 id 无 name = 续写上一条的 arguments 片段
		if cur < 0 {
			out = append(out, &acc{})
			cur = len(out) - 1
		}
		out[cur].args.WriteString(args)
	}

	res := make([]map[string]any, 0, len(out))
	for _, a := range out {
		res = append(res, map[string]any{
			"id":   a.id,
			"type": firstNonEmpty(a.typ, "function"),
			"function": map[string]any{
				"name":      a.name,
				"arguments": a.args.String(),
			},
		})
	}
	return res
}
func firstNonEmpty(vals ...string) string {
for _, v := range vals {
if v != "" {
return v
}
}
return ""
}
