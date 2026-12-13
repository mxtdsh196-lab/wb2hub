// admin_ops.go 手机面板的**运维操作**端点：单账号动作 + 批量任务触发。
//
// 与 admin.go（账号停用/恢复/复活）的分工：本文件覆盖需要打上游的操作
// （签到/查余额/保活）与批量任务（调度器的各定时任务），并把结果落到 jobs 注册表。
//
// 复用原则：单账号操作直接调 upstream + pool 的既有入口（与
// scheduler.CheckinAll 的单号语义逐字对齐），不另起一套账号遍历逻辑——
// 否则面板签到与定时签到的口径会漂移（如已签到的业务错误处理、解冻判定）。
package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/logfmt"
	"workbuddy2api/internal/scheduler"
	"workbuddy2api/internal/trae"
	"workbuddy2api/internal/upstream"
)

// jobKind 支持的任务类型（POST /admin/jobs/{kind}）。
//
// 与 scheduler.dispatch 的 taskKind 一一对应，另加 balance（批量查余额，
// 调度器无此定时任务，是面板专属的运维动作）与 runall（一键完成全部，见
// oneClickChain 的说明）。
var jobKinds = map[string]string{
	"checkin":   "签到 + 余额刷新（含冷却解冻）",
	"travel":    "猫猫旅行（领养/派出/领奖）",
	"activity":  "活跃地图上报（点亮连登）",
	"keepalive": "token 保活（全账号刷新）",
	"school":    "开学季任务",
	"cat":       "夜猫子任务",
	"balance":   "批量刷新余额（不打上游签到）",
	"runall":    "一键完成全部（按依赖顺序串行执行下列 7 项）",
}

// ★ 为什么没有独立的 "trae_checkin" 任务入口（2.38 用户要求移除）★
//
// 历史上它是个独立任务卡（第 4 域、status→claim→积分）。但 2.31 起
// **「签到 + 余额刷新」这一步已按 realm 分派、内联覆盖 trae 账号**
// （见 scheduler.CheckinAll 的 trae 分支 + Config.TraeCheckinOne），
// 于是面板上同时存在两个会签 trae 的按钮 —— 重复且令人困惑
// （用户反馈："最底下这个 trae 签到去了"）。
//
// 现在 trae 的**自动**签到（每日 8 点 taskTraeCheckin）与**手动**签到
// （走 checkin 任务内联）都保留，只是不再有单独的任务卡。

// oneClickChain 一键完成的执行顺序。
//
// 为什么是这个顺序（顺序本身是有语义的，不是随手排的）：
//
//	keepalive 先跑 —— 刷新全部 access token。后面的任务全部依赖有效 token，
//	                 且调度器的保活点是 22 点，用户白天点"一键完成"时 token
//	                 可能已接近过期，先补票能避免后面几步集体 401 白跑。
//	checkin   随后 —— 签到本身带"按需刷新 + 查余额 + 解冻冷却账号"，是最重的
//	                 一步，也让余额在后续上报前是最新的。
//	activity  第三 —— 活跃上报是 travel 的前置：领养猫需要 chat_5（5 次对话），
//	                 先刷满对话量，travel 里的领养才有机会成功。反过来排则本轮
//	                 必失败、只能等下一轮，白白多打一次上游。
//	travel    第四 —— 依赖上一步补满的对话量。
//	balance   第五 —— 前四步全部打了一遍上游，此时再统一读一次余额：用户拿到
//	                 的"最终余额"才是全部动作生效后的值，而不是中间态。
//	school    第六 —— 与前面互不依赖，放后面是因为它跑的是 python 脚本
//	                 （进程外、耗时不可控），不该阻塞核心的签到/保活链路。
//	 cat       最后 —— 夜猫子窗口是 23:00–08:00，非窗口期脚本内部判定 skip 正常
//	                 退出，放最后不浪费前面的时间。
//
// ★ trae 账号的签到：由 checkin 这一步**内联覆盖**（见 scheduler.CheckinAll 的
// realm 分派），故链里没有、也**不再有**独立的 trae_checkin 任务入口（2.38 移除）。
// trae 的单账号手动签到仍可在「账号」页那张卡上点（走单号端点）。
//
// 这是**依赖序**，不是优先级序：把 school/cat 提前不会更快，反而让核心任务晚完成。
var oneClickChain = []string{
	"keepalive", "checkin", "activity", "travel", "balance", "school", "cat",
}

// oneClickGap 一键完成时两个任务之间的间隔。
//
// 为什么必须留间隔：这些任务各自遍历账号时内部已有 800ms 级限速，但**任务与任务
// 之间**若 0 间隔，同一批账号会在极短时间内被连续多轮访问（签到一次、上报五次、
// 旅行一轮…），累计请求密度明显高于定时排程的自然分布（排程把这些任务分散在
// 09/10/12/22 等多个整点）。间隔让整体节奏更接近人工操作，降低风控概率。
//
// 3s 是折中：单次间隔不足以规避风控，但 7 个任务累计 18s，相比任务本身动辄
// 数分钟的耗时可以忽略，用户不会觉得卡。
//
// 定为「原子变量 + 存取函数」（而非裸 var）以便测试置 0——与 scheduler 的
// travelAccountDelay / activityAccountDelay「测试可置 0」同口径。
// 否则一次链路测试要干等 18 秒。
//
// ⚠️ 这里刻意不用裸 var：runOneClick 跑在后台 goroutine 里读这个值，而测试在
// 主 goroutine 里写它。裸 var 会被 -race 判定为数据竞争（真实报过 DATA RACE）。
// 用 atomic.Int64 让「随时可改、读取安全」成立，测试才不必为了躲竞争而放弃
// 缩短间隔、被迫真等 18 秒。
var oneClickGapNanos atomic.Int64

func init() { oneClickGapNanos.Store(int64(3 * time.Second)) }

// oneClickGap 读取任务间隔。
func oneClickGap() time.Duration { return time.Duration(oneClickGapNanos.Load()) }

// setOneClickGap 设置任务间隔（供测试缩短；生产不调用）。
func setOneClickGap(d time.Duration) { oneClickGapNanos.Store(int64(d)) }

// ── 单账号操作 ──────────────────────────────────────────────────────────────

// adminAccountCheckin POST /admin/accounts/{uid}/checkin — 单号签到 + 余额解冻。
//
// 与 p1 面板同款语义：DailyCheckin 的业务错误（如"今天已签到"）不阻塞余额刷新——
// 签到失败往往正是因为已签过，此时更需要把余额拉回来（顺带解冻冷却中的账号）。
func (h *Handler) adminAccountCheckin(w http.ResponseWriter, r *http.Request) {
	uid, ok := adminUID(w, r)
	if !ok {
		return
	}
	a := h.cfg.Pool.AuthByUID(uid)
	if a == nil {
		writeOpenAIError(w, http.StatusNotFound, "not_found", "account not found: "+uid)
		return
	}
	// ★ 按 realm 分流（2.31 修的真实缺陷）：本端点的默认路径是 WorkBuddy 的
	// DailyCheckin（打 codebuddy.cn / workbuddy.ai）。对 trae / codearts 账号它必然
	// 401（截图实测：报 `<h1>401 Authorization Required</h1>` 的整页 HTML），
	// 且把好好的账号喂进连败计数。故非 WorkBuddy 域一律走各自的上游。
	// ★3.81：域分派抽成 checkinDispatchFor，供本函数与守卫测试共用。
	//
	// 抽出来的原因：「这个域有没有单号签到实现」以前只能靠读这段 switch 判断，
	// 加域漏改时没人发现（第 7 次事故就是这样：小浣熊的签到按钮点了没用）。
	// 现在它是个可被测试遍历的纯函数。
	if h.checkinDispatchFor(r.Context(), w, a) {
		return
	}
	resp := map[string]any{"ok": true, "uid": uid}
	if err := h.cfg.Upstream.DailyCheckin(a); err != nil {
		resp["checkin_message"] = err.Error()
	}
	remain, err := h.cfg.Upstream.UserResource(a)
	if err != nil {
		resp["balance_error"] = err.Error()
		writeJSON(w, http.StatusOK, resp)
		return
	}
	h.cfg.Pool.ReenableIfCredits(uid, remain)
	h.cfg.Pool.SetCredits(uid, remain)
	resp["credits"] = remain
	if nickname := h.accountNickname(uid); nickname != "" {
		resp["label"] = logfmt.Label(uid, nickname)
	}
	log.Printf("panel: checkin uid=%s credits=%d", uid, remain)
	writeJSON(w, http.StatusOK, resp)
}

// traeAccountCheckin 单号 Trae 签到 + 积分刷新（trae 域专用）。
//
// 与 WorkBuddy 单号签到同语义：签到错误不阻断积分读取（签到的目的之一就是解冻）。
// 但**只读回填积分、不动连败计数** —— 签到失败多为上游抖动，不该罚号。
func (h *Handler) traeAccountCheckin(ctx context.Context, w http.ResponseWriter, a *auth.Auth) {
	uid := a.UID
	resp := map[string]any{"ok": true, "uid": uid, "realm": "trae"}
	cred, ok := trae.ParseCred(a.TraeRaw())
	if !ok {
		writeOpenAIError(w, http.StatusBadRequest, "bad_credential",
			"trae 凭据段不可用（需重新登录）")
		return
	}
	res, err := trae.Checkin(ctx, cred)
	if err != nil {
		resp["checkin_message"] = err.Error()
	} else if res.AlreadyCheckedIn {
		resp["checkin_message"] = "今天已签到"
	}
	if res != nil && res.CheckedCredits {
		h.cfg.Pool.ReenableIfCredits(uid, res.Credits)
		h.cfg.Pool.SetCredits(uid, res.Credits)
		resp["credits"] = res.Credits
	}
	log.Printf("panel: trae checkin uid=%s credits=%v err=%v", uid, resp["credits"], err)
	writeJSON(w, http.StatusOK, resp)
}

// adminAccountBalance POST /admin/accounts/{uid}/balance — 单号余额刷新。
//
// 只更新积分，不触碰冷却/熔断状态（与签到区分：签到带解冻语义，余额刷新是纯观测）。
func (h *Handler) adminAccountBalance(w http.ResponseWriter, r *http.Request) {
	uid, ok := adminUID(w, r)
	if !ok {
		return
	}
	a := h.cfg.Pool.AuthByUID(uid)
	if a == nil {
		writeOpenAIError(w, http.StatusNotFound, "not_found", "account not found: "+uid)
		return
	}
	// 按 realm 分流（同 adminAccountCheckin）：trae 的余额在 trae 上游（ent_usage），
	// UserResource 打的是 WorkBuddy → 对 trae 账号必然 401。
	if a.Realm() == "trae" {
		h.traeAccountBalance(w, a)
		return
	}
	if a.Realm() == "qoder" || a.Realm() == "qoder-intl" {
		h.qoderAccountBalance(w, a)
		return
	}
	// minimax（3.40）：本域没有独立余额端点，签到面板就是余额（积分）。
	if a.Realm() == "minimax" {
		h.minimaxAccountBalance(r.Context(), w, a)
		return
	}
	if a.Realm() == "monkeycode" || a.Realm() == "monkeycode-intl" {
		h.monkeycodeAccountBalance(r.Context(), w, a)
		return
	}
	// ★3.81：两个新域。此前没有这两个分支，点「余额」会得到
	// 「该账号属于 xiaohuanxiong 域，余额刷新请用对应的域入口」
	// —— 而那个入口不存在，等于按钮是死的。
	//
	// 这是「域清单副本」问题的**第 8 次**出现（签到分派是第 7 次）。
	// 两处都已抽成独立可测函数并纳入守卫测试。
	if a.Realm() == "xiaohuanxiong" {
		h.xhxAccountBalance(r.Context(), w, a)
		return
	}
	if a.Realm() == "lobsterai" {
		h.lobAccountBalance(r.Context(), w, a)
		return
	}
	if !a.IsWorkBuddyRealm() {
		writeOpenAIError(w, http.StatusBadRequest, "realm_not_supported",
			"该账号属于 "+a.Realm()+" 域，余额刷新请用对应的域入口")
		return
	}
	remain, err := h.cfg.Upstream.UserResource(a)
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "user resource: "+err.Error())
		return
	}
	h.cfg.Pool.SetCredits(uid, remain)
	log.Printf("panel: balance uid=%s credits=%d", uid, remain)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uid": uid, "credits": remain})
}

// traeAccountBalance 单号 Trae 积分刷新（只读，不动冷却/熔断 —— 与余额刷新语义一致）。
func (h *Handler) traeAccountBalance(w http.ResponseWriter, a *auth.Auth) {
	cred, ok := trae.ParseCred(a.TraeRaw())
	if !ok {
		writeOpenAIError(w, http.StatusBadRequest, "bad_credential",
			"trae 凭据段不可用（需重新登录）")
		return
	}
	usage, err := trae.QueryEntUsage(context.Background(), cred)
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "trae ent usage: "+err.Error())
		return
	}
	resp := map[string]any{"ok": true, "uid": a.UID, "realm": "trae"}
	if usage.OK {
		// ★3.34：同时写总额，否则面板拿不到分母、永远画不出百分比。
		// 两个数成对出现在上游同一响应里，分开写会让"余额更新了但分母还是旧值"。
		h.cfg.Pool.SetCreditsWithLimit(a.UID, usage.Remaining, usage.Limit)
		resp["credits"] = usage.Remaining
		resp["credits_limit"] = usage.Limit
	} else if usage.Packs > 0 {
		// ★ 文案必须区分"账号没有额度"与"上游返回看不懂"（2.33 修的真实缺陷）。
		// 实测：免费号（enable=false）的 ent_usage 只有一个 "免费" 包，其 quota 里
		// 只有 enable_solo_* 功能开关、**没有 credits_limit** —— 这账号就是 0 积分。
		// 旧文案一律说"上游未返回可解析的额度"，把"这号没额度"说成了"网关解析失败"，
		// 把用户引向排查网关（其实没问题）。如实告知阈值：它没有积分，也签不到积分。
		resp["credits"] = int64(0)
		resp["credits_limit"] = int64(0)
		// limit 传 0 会**清空**已有的总额（见 SetCreditsWithLimit 注释）：
		// 这个号确实没有额度，保留旧分母会画出一个永远填不满的条。
		h.cfg.Pool.SetCreditsWithLimit(a.UID, 0, 0)
		resp["balance_error"] = fmt.Sprintf(
			"该账号未被分配积分额度（上游返回 %d 个权益包但均不含积分），当前可用 0", usage.Packs)
	} else {
		// 上游没下发任何权益包：这才是真正的"形态异常"，保留可解析性怀疑。
		resp["balance_error"] = "上游未返回任何权益包（无额度信息）"
	}
	writeJSON(w, http.StatusOK, resp)
}

// adminAccountKeepalive POST /admin/accounts/{uid}/keepalive — 单号 token 保活。
func (h *Handler) adminAccountKeepalive(w http.ResponseWriter, r *http.Request) {
	uid, ok := adminUID(w, r)
	if !ok {
		return
	}
	a := h.cfg.Pool.AuthByUID(uid)
	if a == nil {
		writeOpenAIError(w, http.StatusNotFound, "not_found", "account not found: "+uid)
		return
	}
	// 按 realm 分流（2.31）：trae 的 JWT 靠重新登录、**没有 refresh 端点**；
	// codearts 的续期走 AK/SK+DPoP（codearts.Manager 管）。拿它们的 token 打
	// WorkBuddy /token/refresh 必然 401 并误喂 sessionDead 计数 → 误禁用账号。
	if !a.IsWorkBuddyRealm() {
		writeOpenAIError(w, http.StatusBadRequest, "realm_not_supported",
			"该账号属于 "+a.Realm()+" 域，无需 WorkBuddy token 保活"+
				"（trae 靠重新登录续期，codearts 走 AK/SK 刷新）")
		return
	}
	if err := h.cfg.Upstream.RefreshToken(a); err != nil {
		// ★ 3.66：与 scheduler 同一分级口径 —— 只有「上游明确吊销」才累计判死计数；
		// 网络抖动 / 上游闪断 / HTML 401 只报错给调用方，不动账号状态。
		//
		// 此前这里无条件 NoteSessionDead：面板点一次保活遇到网络抖动就加一次
		// 判死计数，三次之后健康账号被摘出池子 —— 与 scheduler 的老 bug 同源。
		if upstream.IsRefreshRevoked(err) {
			reason := upstream.RefreshFailReason(err)
			h.cfg.Pool.NoteSessionDeadReason(uid, reason)
			log.Printf("WARN: panel keepalive uid=%s: refresh token 已被上游吊销: %s", uid, reason)
		} else {
			log.Printf("WARN: panel keepalive uid=%s: refresh 暂时失败（不累计判死计数）: %v", uid, err)
		}
		writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "refresh token: "+err.Error())
		return
	}
	// 刷新成功即证明账号未死：清连续 12153 计数 + 落盘新 token。
	//
	// ★ 3.00：落盘（含 BackfillRealm）已在 upstream.RefreshToken 内部完成，
	// 失败会以 error 返回并走上面的失败分支（刷新成功但没存住 = 重启后退回
	// 已作废的旧 RT，必须当失败处理，不能像原来那样先 SaveAtomic 再说）。
	h.cfg.Pool.ClearSessionDead(uid)
	log.Printf("panel: keepalive uid=%s", uid)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uid": uid})
}

// adminAccountRemove POST /admin/accounts/{uid}/remove — 移除账号。
//
// 顺序要紧：先出池（立即落盘 state.json，防止重启复活），再删 auth 文件。
// 反过来的话，文件已删但 state 里还在，watch 触发的 SyncToDir 会把它剔除——
// 结果虽对但多一次无谓的状态漂移；先出池则两条路径都收敛到同一结果。
func (h *Handler) adminAccountRemove(w http.ResponseWriter, r *http.Request) {
	uid, ok := adminUID(w, r)
	if !ok {
		return
	}
	a := h.cfg.Pool.Remove(uid)
	if a == nil {
		writeOpenAIError(w, http.StatusNotFound, "not_found", "account not found: "+uid)
		return
	}
	resp := map[string]any{"ok": true, "uid": uid}
	if a.FilePath != "" {
		if err := os.Remove(a.FilePath); err != nil && !os.IsNotExist(err) {
			// 文件删除失败不影响「已出池」的事实：如实上报，让运维知道残留文件位置。
			resp["file_error"] = err.Error()
			resp["file_path"] = a.FilePath
			log.Printf("panel: remove uid=%s 文件删除失败: %v", uid, err)
		} else {
			resp["file_removed"] = true
		}
	}
	log.Printf("panel: remove uid=%s（已出池%s）", uid, map[bool]string{true: " + 删文件", false: ""}[resp["file_removed"] == true])
	writeJSON(w, http.StatusOK, resp)
}

// accountNickname 取账号昵称（不存在返回空串）。
func (h *Handler) accountNickname(uid string) string {
	if st, ok := h.cfg.Pool.Status(uid); ok {
		return st.Nickname
	}
	return ""
}

// ── 批量任务 ────────────────────────────────────────────────────────────────

// adminJobStart POST /admin/jobs/{kind} — 触发运维任务（异步）。
//
// 立即返回 job_id：签到遍历全部账号可能要几分钟，同步等待在移动网络下必然超时。
// 面板拿 job_id 轮询 GET /admin/jobs/{id}。
//
// 并发防护见 reg.claim 的注释：这里必须用**原子占用**而非「先查后起」，
// 且占用粒度是「会碰到的账号集合」而不是「kind 字符串」。
func (h *Handler) adminJobStart(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	desc, known := jobKinds[kind]
	if !known {
		writeOpenAIError(w, http.StatusBadRequest, "unknown_job",
			"unknown job kind: "+kind)
		return
	}
	if h.cfg.Scheduler == nil {
		writeOpenAIError(w, http.StatusNotImplemented, "scheduler_unset",
			"scheduler not configured; job endpoints unavailable")
		return
	}
	reg := h.jobsRegistry()

	// 原子占用：把「本次会跑哪些任务」一次性登记下来，占用冲突则返回已在跑的那个。
	// runall 占用的是一整张任务表，因此单项任务与它天然互斥。
	j, busyID := reg.claim(kind)
	if busyID != "" {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"accepted": true, "job_id": busyID, "kind": kind,
			"description": desc, "already_running": true,
		})
		return
	}
	log.Printf("panel: 任务触发 %s（job=%s）", kind, j.ID)

	if kind == "runall" {
		go h.runOneClick(j, reg)
		writeJSON(w, http.StatusAccepted, map[string]any{
			"accepted": true, "job_id": j.ID, "kind": kind, "description": desc,
			"chain": oneClickChain,
		})
		return
	}

	switch kind {
	case "checkin":
		// 签到用同步的 CheckinAll：它返回逐账号结果，且 ErrBusy 有明确语义。
		//
		// 台账（2.28）：这里**不能**换成 RunTaskNow —— 那样拿不到逐号结果，
		// 面板的 job 结果行会空。所以保留 CheckinAll，另补一次手动轮记账
		// （RecordManualRun 内部按同一套 tally 口径折算，与 RunTaskNow 一致）。
		go func() {
			defer finishOnPanic(j, reg, "checkin")
			outcomes, err := h.cfg.Scheduler.CheckinAll()
			// 记账放在 ErrBusy 判定之前：ErrBusy 说明"与定时轮撞车、本轮没跑"，
			// 但那正是运维需要看见的状态，tally 会把它记成 note 而非失败。
			h.cfg.Scheduler.RecordManualCheckin(outcomes, err)
			if err != nil {
				state := jobFailed
				if errors.Is(err, scheduler.ErrBusy) {
					state = jobBusy
				}
				reg.finish(j, state, err)
				return
			}
			rows := make([]jobResultRow, 0, len(outcomes))
			for _, o := range outcomes {
				row := jobResultRow{
					UID: o.UID, Label: logfmt.Label(o.UID, o.Nickname),
					Kind: string(o.Status), Message: o.Detail,
				}
				// Credits 是指针：余额查询成功才有值，nil 表示本次没查到（不是 0）。
				if o.Credits != nil {
					row.Credits = *o.Credits
				}
				rows = append(rows, row)
			}
			reg.addResults(j, rows...)
			reg.finish(j, jobDone, nil)
		}()
	case "balance":
		// 批量余额：调度器无此任务，面板自己遍历（复用单号刷新逻辑，语义一致）。
		go func() {
			defer finishOnPanic(j, reg, "balance")
			rows := h.refreshAllBalances()
			reg.addResults(j, rows...)
			reg.finish(j, jobDone, nil)
		}()
	default:
		// 其余任务走调度器的 Run*Now：它们自身只打日志，没有结构化返回，
		// 因此结果行由本层在执行完成后补一条汇总（面板至少能看到"完成"）。
		//
		// ★ 2.85 修复：原实现**漏了 addResults**，导致这几类任务（keepalive /
		//   activity / travel / school / cat）的 result_count 恒为 0，
		//   面板进度行永远显示「已处理 0 个账号」——
		//   用户看到的就是「任务跑完了但像是没跑」。
		//   注意上面那段注释本来就写着"由本层补一条汇总"，
		//   即：这是**代码与注释不一致**的缺陷，不是设计如此。
		go func() {
			defer finishOnPanic(j, reg, kind)
			start := time.Now()
			runSchedulerJob(h.cfg.Scheduler, kind)
			took := time.Since(start).Seconds()

			// 汇总行：让面板有"这一步跑完了、花了多久"的确定反馈。
			// 逐账号明细仍在日志里（这些任务本身是 fire-and-forget，
			// 拿不到结构化返回，不编造账号级结果）。
			reg.addResults(j, jobResultRow{
				Kind: "done", Label: oneClickLabel(kind),
				Message: fmt.Sprintf("完成（用时 %.0fs，逐账号明细见日志）", took),
			})
			reg.finish(j, jobDone, nil)
		}()
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"accepted": true, "job_id": j.ID, "kind": kind, "description": desc,
	})
}

// finishOnPanic 是任务 goroutine 的兜底：panic 时把 job 收敛到 failed 终态。
//
// 为什么必须要有（曾经真实缺失）：
//
//	job 的占用靠 claim 判定「State == jobRunning」。若 goroutine 因 panic 退出而
//	没走到 reg.finish，这个 job 就**永久停在 running** —— 于是 claim 里
//	intersects 永远命中它，后续所有涉及同一任务集合的触发全部被拒
//	（如卡死的 checkin 会让「签到」和「一键完成」一起失效），
//	面板上表现为点了没反应，只有重启网关才能恢复。
//
// 用法：在 goroutine 第一行 `defer finishOnPanic(j, reg, kind)`。
//
// ⚠️ 必须知道的一条 runtime 语义（已实测确认，别凭直觉推翻）：
//
//	recover() 生效后，**panic 点之后的调用者代码不会继续执行** —— 不只是
//	跳过 panic 那个函数，而是整个 goroutine 就此返回。实测：
//
//	    func runOneClick() {
//	        defer finisher()          // 内含 recover()
//	        for ... { panic(...) }
//	        reg.finish(j, jobDone)    // ← 这行永远不会执行
//	    }
//
//	这对 adminJobStart 的 4 个单项任务 goroutine **正是想要的**：panic 意味着
//	任务没跑完，job 应当收敛到 failed 而非 done，所以「后面的 reg.finish(done)
//	不执行」恰好避免了把失败报成成功。
//
//	但正因为这不是 Go 规范明文保证的行为（属 runtime 实现细节），**不要**在
//	需要「panic 后仍然继续跑完」的场景依赖它。若将来要让某条链在单步 panic 后
//	继续执行剩余步骤，必须改用显式子函数划分（每步独立 recover），而不是
//	指望 panic 点的代码还能接着走。
//
// 同时记一条 ERROR 日志：panic 往往意味着上游返回了意料外的数据形态，
// 静默吞掉会让排障失去线索。
func finishOnPanic(j *job, reg *jobRegistry, kind string) {
	if r := recover(); r != nil {
		log.Printf("ERROR panel: 任务 %s（job=%s）panic: %v", kind, j.ID, r)
		// 兜底自身再包一层：本函数是 goroutine 里最后一个 defer，若它自己
		// panic 就无处可退了，会直接带走进程。锁损坏等极端情况虽难触发，
		// 但代价是整进程崩溃，值得这一行保险。
		defer func() {
			if rr := recover(); rr != nil {
				log.Printf("ERROR panel: 任务 %s（job=%s）兜底处理自身 panic: %v", kind, j.ID, rr)
			}
		}()
		reg.addResults(j, jobResultRow{
			Kind: "error", Label: oneClickLabel(kind),
			Message: fmt.Sprintf("任务内部错误（已记录日志）：%v", r),
		})
		reg.finish(j, jobFailed, fmt.Errorf("panic: %v", r))
	}
}

// runSchedulerJob 按类型调调度器的立即执行入口。
//
// 这些方法都是 fire-and-forget（内部把逐账号结果写进日志）。
//
// ⚠️ 重要：**它们之中只有 CheckinAll 有互斥保护**（scheduler.checkinMu），
// RunTravelNow / RunActivityNow / RunKeepaliveNow / RunSchoolNow / RunCatNow
// 全都**没有**任何互斥 —— 重复调用会真的并发跑，同一批账号被两轮遍历同时打，
// 且 school/cat 会各起一个 python 子进程并发执行写操作。
//
// 因此互斥责任在**调用方**：本文件的 adminJobStart 通过 jobRegistry.claim 做
// 占用判定（runall 与单项任务共用同一张占用表，天然互斥），调度器的定时入口
// 则由其自身的时点编排避免与手动触发撞车。
// 未来若新增直接调用这些 Run*Now 的入口，必须自带互斥，否则会重复打上游。
//
// ── 2026-10-02（2.28）：改走 s.RunTaskNow，让手动轮也进任务台账 ──
//
// 原先这里是一堆 `s.RunXxxNow()`，**绕过 scheduler.dispatch**，于是手动/一键
// 触发的那一轮不会写台账 —— /status 的 task_ledger 与 /metrics 的任务指标
// 只能看到定时轮，运维"刚点的那次到底成没成"反而查不到。
//
// RunTaskNow 内部把触发源标成 manual：仍写台账，但**不排重试**
// （人工触发不自动补跑，见 scheduler.recordRun 注释）。
// 互斥语义完全不变 —— 它只是把原来的调用包了一层记账。
func runSchedulerJob(s *scheduler.Scheduler, kind string) {
	switch kind {
	// 注意不再含 "trae_checkin"：该独立任务入口已于 2.38 移除，
	// trae 账号由 checkin 内联覆盖（见 jobKinds 注释）。
	case "travel", "activity", "keepalive", "school", "cat":
		s.RunTaskNow(kind)
	}
}

// runOneClick 「一键完成全部」的执行体（异步，由 adminJobStart 起 goroutine）。
//
// 设计要点：
//
//  1. **串行而非并行**。这些任务争抢同一批账号的上游配额，并行只会让请求密度
//     翻倍、风控概率上升，且日志与结果交错不可读。串行的总时长约等于各任务
//     耗时之和（数分钟量级），这是可接受的代价。
//
//  2. **子步骤结果并入同一个 job**。面板只需轮询一个 job_id 就能看到全过程，
//     不必为链式任务再引入"子任务"概念。每步用 kind 前缀区分（如
//     "keepalive:start" / "checkin:done"），面板按前缀分组的成本很低。
//
//  3. **单个任务失败不中断链**。与 shell 的 set -e 语义相反：这里刻意继续，
//     因为各步之间只存在弱依赖（activity→travel 是"更可能成功"而非"必须"），
//     任一步失败就放弃后面全部，会让用户为了一个已签过到的账号白跑一趟。
//     每步的成败都记进结果，用户自己判断要不要单独重跑。
//
//  4. **checkin 的 ErrBusy 单独处理**。CheckinAll 有全局互斥，若恰好与 22 点
//     的定时签到撞车会返回 ErrBusy。这不是失败，继续跑后面的步骤即可。
func (h *Handler) runOneClick(j *job, reg *jobRegistry) {
	s := h.cfg.Scheduler
	// panic 兜底：这个 job 占用的是 oneClickChain 全集，一旦卡在 running，
	// 「一键完成」和全部 7 个单项任务会一起失效（见 finishOnPanic 注释）。
	defer finishOnPanic(j, reg, "runall")
	log.Printf("panel: 一键完成开始（job=%s，共 %d 步）", j.ID, len(oneClickChain))

	for i, kind := range oneClickChain {
		if i > 0 {
			time.Sleep(oneClickGap())
		}
		reg.addResults(j, jobResultRow{
			Kind: "step", Label: oneClickLabel(kind),
			Message: fmt.Sprintf("第 %d/%d 步开始", i+1, len(oneClickChain)),
		})

		start := time.Now()
		rows := h.runChainStep(s, kind)
		took := time.Since(start).Seconds()

		if len(rows) == 0 {
			// 步骤自身无结构化结果（travel/activity/keepalive/school/cat 都是
			// fire-and-forget，逐账号明细在日志里）——补一条汇总，让面板至少
			// 看得到"这步跑了、花了多久"。
			reg.addResults(j, jobResultRow{
				Kind: "step", Label: oneClickLabel(kind),
				Message: fmt.Sprintf("完成（用时 %.0fs，明细见日志）", took),
			})
		} else {
			reg.addResults(j, rows...)
			reg.addResults(j, jobResultRow{
				Kind: "step", Label: oneClickLabel(kind),
				Message: fmt.Sprintf("完成（用时 %.0fs）", took),
			})
		}
		log.Printf("panel: 一键完成 %s 结束（%.0fs）", kind, took)
	}

	reg.finish(j, jobDone, nil)
	log.Printf("panel: 一键完成全部结束（job=%s）", j.ID)
}

// runChainStep 执行链中单个任务并返回其结构化结果行（无结构化结果的任务返回 nil）。
//
// 复用 adminJobStart 里各 kind 的既有实现口径，不另写遍历逻辑——否则一键完成
// 与单独触发的行为会漂移（这正是本文件开头"复用原则"要防的事）。
func (h *Handler) runChainStep(s *scheduler.Scheduler, kind string) []jobResultRow {
	switch kind {
	case "checkin":
		// 唯一有 ErrBusy 语义的一步：与定时签到撞车不算失败。
		outcomes, err := s.CheckinAll()
		// 台账（2.28）：一键完成的签到段同样要记账（与 adminJobStart 的
		// checkin 分支同一处理 —— 见那里 RecordManualCheckin 的注释）。
		s.RecordManualCheckin(outcomes, err)
		if err != nil {
			msg := err.Error()
			if errors.Is(err, scheduler.ErrBusy) {
				msg = "已有签到在运行（可能与定时任务撞车），本步跳过"
			}
			return []jobResultRow{{Kind: "skipped", Label: oneClickLabel(kind), Message: msg}}
		}
		rows := make([]jobResultRow, 0, len(outcomes))
		for _, o := range outcomes {
			row := jobResultRow{
				UID: o.UID, Label: logfmt.Label(o.UID, o.Nickname),
				Kind: string(o.Status), Message: o.Detail,
			}
			if o.Credits != nil {
				row.Credits = *o.Credits
			}
			rows = append(rows, row)
		}
		return rows
	case "balance":
		return h.refreshAllBalances()
	default:
		// 其余走调度器的 Run*Now：fire-and-forget，逐账号结果进日志。
		runSchedulerJob(s, kind)
		return nil
	}
}

// oneClickLabel 链中步骤在面板上的显示名（带序号感的前缀，便于结果流里分组）。
func oneClickLabel(kind string) string {
	if d, ok := jobKinds[kind]; ok {
		return d
	}
	return kind
}

// refreshAllBalances 遍历全部账号刷新余额，返回逐账号结果行。
//
// 禁用账号也查（余额是只读观测，且可能正是运维排查的依据）；
// 账号间加 200ms 间隔，避免短时间内打满上游（对齐调度器遍历的限速口径）。
//
// 余额写入用 SetCreditsDetailed 而非 SetCredits：后者只改总量、不动快过架子集
// （creditsExpiring），一旦总量被压低到低于 creditsExpiring，就破坏了
// SetCreditsDetailed 维护的 expiring ∈ [0, credits] 不变式，进而污染
// weightOf 的快过期积分权重（选号被带偏）。
//
// 这里刻意传 expiring=0（而不是沿用旧值）：本接口只调 UserResource 拿总量，
// 没有分桶信息，若沿用旧值就等于宣称"新的总量里仍然是那批积分快过期"，
// 那是无依据的推断。归零表示"本次未获知分桶"，与签到时拿到真实分桶再刷新
// 的路径互补 —— 签到会覆盖成准确值。
func (h *Handler) refreshAllBalances() []jobResultRow {
	list := h.cfg.Pool.List()
	rows := make([]jobResultRow, 0, len(list))
	for i, st := range list {
		if i > 0 {
			time.Sleep(200 * time.Millisecond)
		}
		a := h.cfg.Pool.AuthByUID(st.UID)
		if a == nil {
			continue
		}
		row := jobResultRow{UID: st.UID, Label: logfmt.Label(st.UID, st.Nickname), Kind: "ok"}
		remain, err := h.cfg.Upstream.UserResource(a)
		if err != nil {
			row.Kind = "failed"
			row.Message = err.Error()
		} else {
			h.cfg.Pool.SetCreditsDetailed(st.UID, remain, 0)
			row.Credits = remain
		}
		rows = append(rows, row)
	}
	return rows
}

// adminJobGet GET /admin/jobs/{id} — 查询任务结果（面板轮询）。
func (h *Handler) adminJobGet(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	j, found := h.jobsRegistry().get(id)
	if !found {
		writeOpenAIError(w, http.StatusNotFound, "not_found", "job not found: "+id)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": j.ID, "kind": j.Kind, "state": j.State,
		"started_at": j.Started, "finished_at": j.Finished,
		"elapsed_sec":  j.elapsed(time.Now()),
		"error":        j.Err,
		"results":      j.Results,
		"result_count": len(j.Results),
	})
}

// adminJobList GET /admin/jobs — 最近任务列表（面板"任务历史"）。
func (h *Handler) adminJobList(w http.ResponseWriter, r *http.Request) {
	list := h.jobsRegistry().list()
	out := make([]map[string]any, 0, len(list))
	for _, j := range list {
		out = append(out, map[string]any{
			"id": j.ID, "kind": j.Kind, "state": j.State,
			"started_at": j.Started, "finished_at": j.Finished,
			"elapsed_sec":  j.elapsed(time.Now()),
			"result_count": len(j.Results), "error": j.Err,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"jobs": out,
		"kinds": func() map[string]string {
			m := make(map[string]string, len(jobKinds))
			for k, v := range jobKinds {
				m[k] = v
			}
			return m
		}(),
	})
}

// registerOpsRoutes 注册运维操作端点（NewHandler AdminEnabled 时调用）。
func registerOpsRoutes(h *Handler) {
	// 凭证导出/导入（换机/重装场景的账号搬运，见 admin_cred_io.go）。
	registerCredIORoutes(h)
	h.mux.HandleFunc("POST /admin/accounts/{uid}/checkin", h.withAuth(h.adminAccountCheckin))
	// 3.81：清理历史脏模型负缓存（带域前缀的怪名）。
	h.mux.HandleFunc("POST /admin/maintenance/clear-stale-model-blocks", h.withAuth(h.adminClearStaleModelBlocks))
	h.mux.HandleFunc("POST /admin/accounts/{uid}/balance", h.withAuth(h.adminAccountBalance))
	// ★ 3.67 临时诊断：minimax 上游能力探测（验证完删除）
	h.mux.HandleFunc("GET /admin/debug/minimax/{uid}/{what}", h.withAuth(h.adminDebugMinimaxProbe))
	h.mux.HandleFunc("POST /admin/accounts/{uid}/keepalive", h.withAuth(h.adminAccountKeepalive))
	h.mux.HandleFunc("POST /admin/accounts/{uid}/remove", h.withAuth(h.adminAccountRemove))
	// trial 补领（国际版 14017 自愈的手工入口，见 trial_heal.go）：
	// 与上面四个同属单账号操作，但面板**只在国际版账号上露出**——CN 号点了必 400。
	h.mux.HandleFunc("POST /admin/accounts/{uid}/trial", h.withAuth(h.adminAccountTrial))
	// 手动清除冷却 + 连败降权（2.25）：单号与全池两个入口。
	// 降权（degrade）不属冷却域，ClearCooldown 清不掉 —— 面板上"冷却 9 分 xx 秒"
	// 此前只能干等，这两个端点给出运维主动权（详见 admin.go 的 handler 注释）。
	h.mux.HandleFunc("POST /admin/accounts/{uid}/clear-cooling", h.withAuth(h.adminAccountClearCooling))
	h.mux.HandleFunc("POST /admin/accounts/clear-cooling", h.withAuth(h.adminAccountsClearCooling))
	h.mux.HandleFunc("POST /admin/jobs/{kind}", h.withAuth(h.adminJobStart))
	h.mux.HandleFunc("GET /admin/jobs/{id}", h.withAuth(h.adminJobGet))
	h.mux.HandleFunc("GET /admin/jobs", h.withAuth(h.adminJobList))
}
// checkinDispatchFor 单号签到的域分派（3.81）。
//
// 返回 true 表示「已处理并写出响应」，调用方直接 return；
// 返回 false 表示「这个域没有单号签到实现」，调用方继续走 WorkBuddy 主链
// （只有 cn/global 会走到那里）。
//
// ★为什么必须返回 false 而不是直接报错：cn/global 是默认路径，它们不属于
// 「特殊域」，硬塞一个 case 只会让主链逻辑变绕。
//
// ★这是「域清单副本」的第 7 处收敛点。配套测试在 realm_guard_test.go 的
// TestCheckinDispatchCoversAllRealms：遍历 realm.All()，断言每个非 WorkBuddy
// 域都能被这里分派。
func (h *Handler) checkinDispatchFor(ctx context.Context, w http.ResponseWriter, a *auth.Auth) bool {
	switch realm := a.Realm(); {
	case realm == "trae":
		h.traeAccountCheckin(ctx, w, a)
		return true
	case realm == "qoder" || realm == "qoder-intl":
		h.qoderAccountCheckin(ctx, w, a)
		return true
	case realm == "minimax":
		h.minimaxAccountCheckin(ctx, w, a)
		return true
	case realm == "monkeycode" || realm == "monkeycode-intl":
		h.monkeycodeAccountCheckin(ctx, w, a)
		return true
	case realm == "xiaohuanxiong":
		h.xhxAccountCheckin(ctx, w, a)
		return true
	case realm == "lobsterai":
		h.lobAccountCheckin(ctx, w, a)
		return true
	// ★codearts 必须**显式拒绝**，不能靠"没有 case 就落到主链"。
	//
	// 这个分支是重构时差点丢掉的：原实现在 adminAccountCheckin 里有一个
	// `case !a.IsWorkBuddyRealm()` 兜底，返回 400「请用对应的域入口」。
	// 抽成 checkinDispatchFor 后如果只列"有实现的域"，codearts 就会掉进
	// 主链 → 拿 AK/SK 账号去打 WorkBuddy 的 daily-checkin → 必然 401 →
	// 还会喂连败计数。
	//
	// TestCheckinCodeartsRejectedWithoutUpstream 就是抓这个的（实测抓到了）。
	case realm == "codearts":
		writeOpenAIError(w, http.StatusBadRequest, "realm_not_supported",
			"codearts 的单号签到走 AK/SK 独立入口，本端点不代劳（打 WorkBuddy 上游只会得到 401 HTML）")
		return true
	}
	return false
}

// CheckinDispatchRealmKnown 报告该域是否被单号签到分派认知。
//
// 只导出给测试用（生产代码走 checkinDispatchFor 的行为）。
func CheckinDispatchRealmKnown(r string) bool {
	switch r {
	case "trae", "qoder", "qoder-intl", "minimax",
		"monkeycode", "monkeycode-intl", "xiaohuanxiong", "lobsterai",
		// codearts 的"被认知"形式是**显式拒绝**（返 400），不是走主链。
		// 它必须在这个名单里，否则守卫测试会误报。
		"codearts":
		return true
	}
	return false
}
