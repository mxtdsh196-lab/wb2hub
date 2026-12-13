// monkeycode_handler.go MonkeyCode域分流：realm=="monkeycode"的请求走
// 「建任务 + WebSocket」上游契约。
//
// ──与其它域的差异（决定实现形态）──────────────────────────────────────
//
// 1. **一次只能跑一个任务**：上游对已有 processing任务再建任务返回 code=10811。
// 网关侧靠 pool的 inFlightLimit(realm==monkeycode)=1把它变成"单号租约"：
// 一个号在跑就换号，全满则503。包内 Chat遇10811还会自动清槽重试一次。
// 2. **模型必须用 UUID**：/v1/models里给人看的是名字（如 monkeycode-basic/xxx），
// 建任务要的是目录里的 id。所以这里带一层60s的 name→Model缓存。
// 3. **文本从 WebSocket里来**，不是 SSE；但对外仍然是 OpenAI帧 ——复用
// minimaxSink（它只负责"文本块 → chunk/finish"，与来源无关）。
// 4. **上下文由上游保留**：同一 task可多轮（mode=new上行 user-input）。
// 本版先做"每请求建新任务"（简单、无状态、与其它域一致）；
// task级复用（sessionKey→taskID）留作下一步优化，见包内 NewRound。
package server

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/monkeycode"
	"workbuddy2api/internal/session"
	"workbuddy2api/internal/upstream"
)

// mcClient上游客户端（共享连接池）。
var mcClient = &monkeycode.Client{}

// mcModels模型目录缓存：按 base+uid缓存，60秒有效。
//
// 为什么必须有这层：/v1/models与 chat都要目录（前者列名、后者查 UUID），
// 而目录接口要带 Cookie请求上游；每次请求都拉一遍会明显拖慢首字节。
// 为什么按 key 分槽（3.45）：拆域后 /v1/models 每次会**连续**问两个域（国内+国际），
// 单槽缓存在两个 key 之间来回覆盖 —— 等于永远不命中，每轮白打两次上游。
var mcModels = struct {
	mu    sync.Mutex
	byKey map[string]*mcCatalogEntry
}{byKey: map[string]*mcCatalogEntry{}}

type mcCatalogEntry struct {
	at      time.Time
	byName  map[string]monkeycode.Model
	imageID string
}

// mcCatalog取（并缓存）账号可用的模型目录 +一个可用的 devbox镜像 id。
func mcCatalog(ctx context.Context, cred monkeycode.Credential) (map[string]monkeycode.Model, string, error) {
	key := cred.BaseOrDefault() + "|" + cred.UID
	mcModels.mu.Lock()
	e := mcModels.byKey[key]
	// 3.45：TTL 60s → 10min。原来一分钟就过期，而模型广场每次打开都调
	// /v1/models，等于几乎每次都等两轮上游往返。模型目录不会分钟级变化，
	// 10 分钟足够新；真要刷新，切一下域就会重拉。
	if e != nil && time.Since(e.at) < 10*time.Minute && len(e.byName) > 0 {
		byName, img := e.byName, e.imageID
		mcModels.mu.Unlock()
		return byName, img, nil
	}
	mcModels.mu.Unlock()

	// 档位：basic账号只能用 monkeycode-basic/*（实测传其它模型是流内报错）。
	// 这里不猜账号档位，直接把**全部可见模型**收进 map，由调用方按模型名匹配；
	// 若用户选了无权模型，上游会明确回「模型不存在或无权访问」，比我们本地拒绝更准。
	all, err := mcClient.FetchModels(ctx, cred)
	if err != nil {
		return nil, "", err
	}
	byName := make(map[string]monkeycode.Model, len(all))
	for _, m := range all {
		if m.Name == "" || m.ID == "" {
			continue
		}
		byName[m.Name] = m
		// 有的部署 list里 name不带前缀，额外用短名兜一层。
		if i := strings.LastIndex(m.Name, "/"); i >= 0 && i+1 < len(m.Name) {
			if _, ok := byName[m.Name[i+1:]]; !ok {
				byName[m.Name[i+1:]] = m
			}
		}
	}
	img := cred.ImageID
	if img == "" {
		if ids, ierr := mcClient.FetchImages(ctx, cred); ierr == nil && len(ids) > 0 {
			img = ids[0]
		}
	}
	mcModels.mu.Lock()
	ne := mcModels.byKey[key]
	if ne == nil {
		ne = &mcCatalogEntry{}
		mcModels.byKey[key] = ne
	}
	ne.at = time.Now()
	ne.byName = byName
	ne.imageID = img
	mcModels.mu.Unlock()
	return byName, img, nil
}

// mcCatalogCachedOnly 只读缓存，不发任何上游请求（3.72）。
//
// 用途：mcCatalog 失败时的 stale-while-error 兜底 —— 网络抖一下不该让整域
// 从模型广场消失 5 分钟。mcCatalog 只在**成功**时写缓存，所以缓存里永远是
// 最后一次成功的目录，正好拿来兜底。
//
// 第三个返回值 ok=false 表示「缓存里也没有」，调用方应如实返回空。
func mcCatalogCachedOnly(cred monkeycode.Credential) (map[string]monkeycode.Model, string, bool) {
	key := cred.BaseOrDefault() + "|" + cred.UID
	mcModels.mu.Lock()
	defer mcModels.mu.Unlock()
	e := mcModels.byKey[key]
	if e == nil || len(e.byName) == 0 {
		return nil, "", false
	}
	return e.byName, e.imageID, true
}

// mcErrToUpstream把 monkeycode.ErrKind映射到主网关分类。
//
//	ErrNoCredit → ErrBadParams余额不足：换号有用（别的号还有积分），但不罚当前号
//	ErrModelNotAllowed → ErrBadParams模型无权：请求侧问题，不罚号
//	ErrTaskBusy → ErrServer任务槽被占（包内已清槽重试过一次）
//	ErrSessionDead → ErrSessionDead Cookie失效：冷却/需重登
//	ErrSoftRate → ErrServer
//	ErrServer → ErrServer
//	ErrClient → ErrClient
func mcErrToUpstream(k monkeycode.ErrKind) upstream.ErrKind {
	switch k {
	case monkeycode.ErrNoCredit, monkeycode.ErrModelNotAllowed:
		return upstream.ErrBadParams
	case monkeycode.ErrSessionDead:
		return upstream.ErrSessionDead
	case monkeycode.ErrSoftRate, monkeycode.ErrServer, monkeycode.ErrTaskBusy:
		return upstream.ErrServer
	case monkeycode.ErrClient:
		return upstream.ErrClient
	default:
		return upstream.ErrNone
	}
}

// monkeycodeChat MonkeyCode域 chat全链路。
//
// 成功时已向客户端写出完整响应，返回 nil；失败返回 *upstream.Error交主循环冷却/换号。
func (h *Handler) monkeycodeChat(ctx context.Context, w http.ResponseWriter,
	acct *auth.Auth, body []byte, model string, stream bool, st *chatStat) error {

	raw := acct.MonkeycodeRaw()
	cred, ok := monkeycode.ParseCredential(raw)
	if !ok {
		return &upstream.Error{
			Kind: upstream.ErrSessionDead, Status: http.StatusServiceUnavailable,
			Msg: "monkeycode credential not usable (need cookie)",
		}
	}
	prompt, err := minimaxPromptFromBody(body)
	if err != nil {
		return &upstream.Error{Kind: upstream.ErrBadParams, Status: http.StatusBadRequest, Msg: "monkeycode: " + err.Error()}
	}
	// 工具适配（3.45）：本域没有 OpenAI tools 通道（建任务 body 里没这个字段），
	// 所以工具清单只能走 prompt。**有工具时必须缓冲整段输出再判定** ——
	// 要先知道这轮是文本还是工具调用，帧选错了收不回来。
	tools := parseOpenAITools(body)
	bufferTools := len(tools) > 0
	if bufferTools {
		prompt = mcToolsSystemPrompt(tools) + "\n\n" + prompt
	}
	byName, img, err := mcCatalog(ctx, cred)
	// ★ 会话失效 → 自动重登换新 cookie 后**重试一次**（目录接口要带 Cookie）。
	//   只在没向客户端写过任何字节时才会走到这里（本函数前半段没写过），
	//   所以不存在“两段拼接”的风险。
	if monkeycode.IsSessionDead(err) {
		if next := h.mcTryRelogin(ctx, acct, cred); next != nil {
			cred = *next
			byName, img, err = mcCatalog(ctx, cred)
		}
	}
	if err != nil {
		return &upstream.Error{Kind: mcErrToUpstream(errKindOf(err)), Status: http.StatusBadGateway, Msg: "monkeycode catalog: " + err.Error()}
	}
	m, found := byName[model]
	if !found {
		return &upstream.Error{
			Kind: upstream.ErrBadParams, Status: http.StatusBadRequest,
			Msg: "monkeycode: unknown model " + model + "（可用：monkeycode-basic/*）",
		}
	}
	var toolBuf strings.Builder
	sink := newMinimaxSink(w, model, stream)

	onText := func(txt string) {
		if bufferTools {
			toolBuf.WriteString(txt)
			return
		}
		if sink.err == nil {
			sink.err = sink.emitDelta(txt)
		}
	}
	// 思考链回调（3.45）：上游把推理单独作为 agent_thought_chunk 推下来。
	// 之前只取正文，推理被整个丢掉；现在透成 reasoning_content（Operit 认这个字段）。
	onThought := func(th string) {
		if sink.err == nil {
			sink.err = sink.emitReasoningDelta(th)
		}
	}

	// 3.70：优先复用已有 task，省掉建任务 + 沙箱冷启动。
	//
	// 实测（2026-12-11）建任务这一段占 TTFB 的 99.6%：回 "OK" 也要 45s，
	// 而首帧一到正文瞬间结束。NewRound 在同一 task 上开新一轮，
	// 上游保留上下文（注释实测第二轮 used 只 +12 token）。
	//
	// key 用对话级标识，**不是消息级**：
	//   conversation_id（客户端给的）优先，否则 StickyFallbackKey ——
	//   后者哈希的是**首条** user 消息（firstUserText 注释明确「同会话恒同键」），
	//   所以多轮对话里 key 不会随每轮新消息漂移。
	//   用「最后一条消息」当 key 是最容易犯的错：那样永远命中不了。
	taskKey := session.ResolveConversationID(body)
	if taskKey == "" {
		taskKey = session.StickyFallbackKey(body)
	}

	var res *monkeycode.StreamResult
	var cerr error
	if tid := mcTaskCache.get(taskKey, m.ID, acct.UID); tid != "" {
		res, cerr = mcClient.NewRound(ctx, cred, tid, prompt, onText, onThought)
		if cerr != nil {
			// ★ 复用失败必须**静默回退新建**，绝不能把错误抛给用户：
			// task 可能已被上游回收（TTL 只是我们的乐观假设），也可能上一轮的
			// 流没正常结束。清掉映射，本次重建。
			mcTaskCache.del(taskKey)
			log.Printf("[monkeycode] NewRound failed, falling back to new task acct=%s task=%s: %v",
				shortUID(acct.UID), tid, cerr)
			res, cerr = nil, nil
		} else {
			log.Printf("[monkeycode] reused task acct=%s task=%s（省掉冷启动）",
				shortUID(acct.UID), tid)
		}
	}
	if res == nil && cerr == nil {
		res, cerr = mcClient.Chat(ctx, cred, m.ID, img, prompt, onText, onThought)
		if cerr == nil && res != nil && res.TaskID != "" {
			// 建任务成功：记下来供后续轮次复用。
			mcTaskCache.put(taskKey, res.TaskID, m.ID, acct.UID)
		}
	}

	if cerr != nil {
		if sink.wroteHead {
			// 已经给客户端写过字节：换号只会产生第二段拼接输出，就地收尾。
			log.Printf("WARN: [monkeycode] stream already started, cannot change status acct=%s: %v",
				shortUID(acct.UID), cerr)
			sink.finish()
			return nil
		}
		// ★ 会话失效时**刷新 cookie 供下次用**，但本次不重放。
		//
		// 为什么不重放：chat 已绑定 sink 与两个回调（正文/思考链），重试要重建
		// 整条回调链，一处漏掉就会向客户端写出半截或重复内容。而 cookie 过期
		// 几乎总会在**前面的目录请求**（mcCatalog）暴露 —— 那里已经做了自动重登
		// 并重试；这里是兜底：把新会话换好，下次请求即恢复正常。
		if monkeycode.IsSessionDead(cerr) {
			h.mcTryRelogin(ctx, acct, cred)
		}
		var me *monkeycode.Error
		if errors.As(cerr, &me) {
			return &upstream.Error{Kind: mcErrToUpstream(me.Kind), Status: http.StatusBadGateway, Msg: me.Msg}
		}
		return &upstream.Error{Kind: upstream.ErrServer, Status: http.StatusBadGateway, Msg: "monkeycode: " + cerr.Error()}
	}
	if res.Used > 0 && st != nil {
		// 上游给的是 used/size（上下文占用），不是精确的 prompt/completion拆分；
		// 只记录"观测到用量"这一事实，不编造拆分。
		st.hasUsage = true
		st.toks = res.Used
	}
	if bufferTools {
		if calls, ok := parseMCToolCalls(toolBuf.String()); ok && len(calls) > 0 {
			if res.Used > 0 && st != nil {
				st.hasUsage = true
				st.toks = res.Used
			}
			if err := sink.emitToolCalls(calls); err != nil {
				return err
			}
			sink.finishToolCalls(res.Used)
			return nil
		}
		// 模型明确说"不调工具"、或根本没守住格式：原样当文本返回。
		// ★不假装成功 —— 客户端拿着假的 tool_call 去执行工具，比失败更糟。
		if sink.err == nil {
			sink.err = sink.emitDelta(toolBuf.String())
		}
	}
	sink.finish()
	return sink.err
}

// errKindOf从 error里提取 *monkeycode.Error的分类（拿不到就按服务端错误算）。
func errKindOf(err error) monkeycode.ErrKind {
	var me *monkeycode.Error
	if errors.As(err, &me) {
		return me.Kind
	}
	return monkeycode.ErrServer
}

// mcModelEntries生成 /v1/models里的 monkeycode条目。
//
// 只列该账号**实际能跑**的名字（从目录缓存取）；缓存还没建好时返回空 ——
// 不硬编码模型名：两站的目录不同（CN8个 basic / INTL4个），编一份必然错。
func (h *Handler) mcModelEntries(ctx context.Context, a *auth.Auth) []map[string]any {
	if a == nil {
		return nil
	}
	cred, ok := monkeycode.ParseCredential(a.MonkeycodeRaw())
	if !ok {
		// ★ 静默失败必须留痕（3.65）：凭据段缺失/格式错会让模型广场整域消失，
		//   而旧代码在这里一声不响地返回 nil，排查时只能看到"模型没了"。
		log.Printf("WARN: [models] monkeycode 凭据段解析失败（realm=%s uid=%s rawLen=%d）",
			a.Realm(), a.UID, len(a.MonkeycodeRaw()))
		return nil
	}
	byName, img, err := mcCatalog(ctx, cred)
	if err != nil {
		log.Printf("WARN: [models] monkeycode 目录拉取失败（realm=%s uid=%s）: %v",
			a.Realm(), a.UID, err)
		// ★ 3.72：mcCatalog 失败时缓存里**还有上一次成功的目录**（它只在成功时
		// 写 byKey），但这里直接 return nil 等于把它扔了。改成读一次缓存兜底：
		// 网络抖一下不该让整域消失 5 分钟。
		if cached, img2, ok2 := mcCatalogCachedOnly(cred); ok2 && len(cached) > 0 {
			log.Printf("[models] monkeycode 用旧缓存兜底（realm=%s，%d 个模型）", a.Realm(), len(cached))
			byName, img = cached, img2
		} else {
			return nil
		}
	}
	_ = img // 模型列表不需要 imageID；保留变量是为了兜底分支能赋值
	// ★★3.45 修（真 bug）：前缀必须取**账号自己的域**。原来写死 "monkeycode:"，
	// 拆域后国际站的条目也挂国内前缀，结果是：
	//   ① /v1/models 里一条 monkeycode-intl: 都没有（模型广场看不到国际版模型）；
	//   ② 两个域各列一份同名模型 → 出现两条**完全相同**的 id。
	realm := a.Realm()
	out := make([]map[string]any, 0, len(byName))
	seen := map[string]bool{}
	for _, m := range byName {
		if seen[m.ID] || !strings.HasPrefix(m.Name, "monkeycode-basic/") {
			continue
		}
		seen[m.ID] = true
		entry := map[string]any{
			"id":                realm + ":" + m.Name,
			"object":            "model",
			"created":           1753600000,
			"owned_by":          realm,
			"monkeycode_source": "dynamic",
		}
		// 3.45：工具调用走 prompt 级适配（见 monkeycode_tools.go）。实测模型能稳定
		// 产出可解析的 tool_calls，所以**所有 basic 模型**都标 true —— 不按模型旗标猜
		// （上游模型目录里根本没这个字段，猜就是编）。
		// 真实模型名：去掉 `monkeycode-basic/` 这个**档位命名空间**，只留模型本名
		// （qwen3.8-flash / glm-4.7 …）。广场卡片标题读它，副标题仍显示完整 id
		// （请求必须用带前缀的全名，不能拿短名去打上游）。
		if i := strings.LastIndex(m.Name, "/"); i >= 0 && i+1 < len(m.Name) {
			entry["name"] = m.Name[i+1:]
		} else {
			entry["name"] = m.Name
		}
		entry["supports_tool_call"] = true
		// 思考链：上游把推理作为 agent_thought_chunk 单独推下来（实测 6 个 chunk 有内容），
		// 网关透成 reasoning_content。所以这里也标上 —— 不标会让模型广场把“能推理”的
		// 模型显示成“不支持推理”，用户选型时就会错过。
		entry["supports_reasoning"] = true
		if m.SupportImage {
			entry["supports_images"] = true
		}
		if m.InputPrice > 0 {
			entry["credit_rate"] = m.InputPrice
		}
		out = append(out, entry)
	}
	return out
}
