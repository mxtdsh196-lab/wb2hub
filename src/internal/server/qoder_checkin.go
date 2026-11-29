// qoder_checkin.go Qoder 域签到的执行器（供调度器注入 + 手动端点复用）。
//
// ── 为什么放在 server 层而不是 scheduler ────────────────────────────
//
// Qoder 签到打的是 openapi.qoder.com.cn/.sh（与 WorkBuddy 完全不同的上游），
// 需要 internal/qoder 的契约与 auth 的 qoder 凭据段。scheduler 包刻意不依赖
// internal/qoder（用函数注入解耦），本函数就是那个被注入的实现。
//
// ── 与 trae 签到的差异 ──────────────────────────────────────────────
//
//   - Trae 是 status→claim 两步；Qoder 是 **campaigns 列表 → claim**，且
//     查询/领取都必须带 `Cosy-ClientType: 10`（缺它上游静默返回空列表）。
//   - Qoder 有 access token 刷新链（deviceToken/refresh），签到前可预刷新；
//     Trae 的 JWT 只能重新登录。
//   - 窗口语义：Qoder 每日 10:00(UTC+8) 轮换 campaign，窗口 endAt 是**下一轮
//     开放时刻**（详见 internal/qoder.checkin.go）。
//
// 逐账号失败**不喂池的连败计数**：上游抖动不该降权一个健康账号（与
// TraeCheckinOne 同纪律）。
package server

import (
	"context"
	"fmt"
	"log"
	"net/http"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/logfmt"
	"workbuddy2api/internal/pool"
	"workbuddy2api/internal/qoder"
	"workbuddy2api/internal/scheduler"
)

// qoderAccountCheckin 单号 Qoder 签到 + 积分刷新（面板「签到」动作的 qoder 分支）。
//
// 与 WorkBuddy 单号签到同语义：签到错误不阻断积分读取（签到的目的之一就是解冻）。
// 但**只读回填积分、不动连败计数** —— 签到失败多为上游抖动，不该罚号。
func (h *Handler) qoderAccountCheckin(ctx context.Context, w http.ResponseWriter, a *auth.Auth) {
	uid := a.UID
	resp := map[string]any{"ok": true, "uid": uid, "realm": "qoder"}
	cred, ok := qoder.ParseCredential(a.QoderRaw())
	if !ok {
		writeOpenAIError(w, http.StatusBadRequest, "bad_credential",
			"qoder 凭据段不可用（需重新登录）")
		return
	}
hc := qoder.ShortHTTPClient()
 //签到前刷新 token：**复用对话路径的 qoderRefreshCred**，不再裸调 qoder.Refresh。
 //
 //★3.32真根因：原来这里直接 `qoder.Refresh(...)`，绕过了单飞锁。
 //qoder的 refresh token是**一次性轮换**的（换一次，旧 RT立刻作废）。
 //当签到任务与对话/别的签到并发时，两个 goroutine会拿着**同一个 RT**
 //一起去换：第一个成功并拿到新 RT，第二个必然失败（旧 RT已被用掉）——
 //更糟的是这会让「第一个换到的新 RT」的合法性也受影响，最终两个都拿不到，
 //账号进入「AT过期 + RT已废」的死局，只能重登。
 //
 //qoderRefreshCred已具备三件事：per-UID互斥锁、等锁后双重检查
 //（别人换过就复用）、落盘失败时仍返回可用凭据。签到没有理由不用它。
 //
 //第二个返回值是 ok而非 err：落盘失败时 ok仍为 true（新 token可用），
 //只有 err用于告警——按 err判断会白丢一次续期成果。
 refreshErr := ""
 if h != nil {
 if nc, ok2, rerr := h.qoderRefreshCred(ctx, a, cred); ok2 && nc.AccessToken != "" {
 cred = nc
 } else if rerr != nil {
 refreshErr = rerr.Error()
 log.Printf("[server] qoder checkin %s:签到前刷新 token失败（继续用旧 token）: %v",
 logfmt.Label(uid, ""), rerr)
 }
 }
 status, err := qoder.FetchCheckinStatus(ctx, hc, cred)
 switch {
 case err != nil:
 //把刷新失败拼进去——不然「TOKEN_EXPIRE」看不出是刷新被拒还是上游抖动
 if refreshErr != "" {
 resp["checkin_message"] = err.Error() +
 "\n（签到前刷新 token也失败：" + refreshErr + "，多半需要重新登录该账号）"
 } else {
 resp["checkin_message"] = err.Error()
 }
	case !status.Active:
		resp["checkin_message"] = "Qoder 签到活动未开放（该账号暂无签到类活动，属正常状态）"
	case status.TodayCheckedIn:
		resp["checkin_message"] = "今天已签到"
	default:
		batch, cerr := qoder.ClaimAllFor(ctx, hc, cred, status)
		if cerr != nil {
			resp["checkin_message"] = cerr.Error()
			break
		}
		if batch.HasCredit {
			resp["credits"] = int64(batch.Credit)
			// ★ 3.07：与 QoderCheckinOne（自动签到）同口径 —— 积分恢复即解冻。
			// 只在「真的领到了积分」时调（batch.HasCredit），
			// 不做成无条件的：没领到就意味着余额没变，此时清冷却没有依据。
			h.cfg.Pool.ReenableIfCredits(uid, int64(batch.Credit))
			h.cfg.Pool.SetCredits(uid, int64(batch.Credit))
		}
		switch {
		case batch.Claimed > 0:
			resp["checkin_message"] = fmt.Sprintf("签到成功（领取 %d 个活动）", batch.Claimed)
		case batch.Already > 0:
			resp["checkin_message"] = "今天已签到"
		case batch.FirstErr != nil:
			resp["checkin_message"] = "签到失败：" + batch.FirstErr.Error()
		default:
			resp["checkin_message"] = "暂无可领活动"
		}
	}
	log.Printf("panel: qoder checkin uid=%s credits=%v err=%v", uid, resp["credits"], err)
	writeJSON(w, http.StatusOK, resp)
}

// qoderAccountBalance 单号 Qoder 积分刷新（只读，不动冷却/熔断）。
//
// Qoder 积分即 quota（`/api/v2/quota/usage`）：**必须把各桶求和**——Free 号的
// 订阅额度 userQuota 恒 0，真正的积分（签到/活动攒的）在 **addOnQuota** 桶里。
// 早期只读 userQuota → Free 号明明有积分却显示 0（2.42 修，实测上游行为）。
func (h *Handler) qoderAccountBalance(w http.ResponseWriter, a *auth.Auth) {
	cred, ok := qoder.ParseCredential(a.QoderRaw())
	if !ok {
		writeOpenAIError(w, http.StatusBadRequest, "bad_credential",
			"qoder 凭据段不可用（需重新登录）")
		return
	}
	resp := map[string]any{"ok": true, "uid": a.UID, "realm": "qoder"}
	hc := qoder.ShortHTTPClient()
	q, err := qoder.FetchQuota(context.Background(), hc, cred)
	if err != nil {
		resp["balance_error"] = "读取积分失败：" + err.Error()
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if q.HasQuota {
		// 各桶求和后的剩余积分；回写池供账户卡展示。
		credits := int64(q.Remaining)
		h.cfg.Pool.SetCredits(a.UID, credits)
		resp["credits"] = credits
		if len(q.Buckets) > 0 {
			resp["buckets"] = q.Buckets
		}
	} else {
		// 上游没给任何积分桶：这才是真正的"无额度信息"（与"0 积分"不同）。
		resp["credits"] = int64(0)
		h.cfg.Pool.SetCredits(a.UID, 0)
		resp["balance_error"] = "该账号上游未返回任何积分额度（未订阅且未领取过活动积分）"
	}
	// plan 层级：解释"为何签不到"（Free 无签到资格 / Pro Trial 有）。
	if tier := qoder.FetchPlanTier(context.Background(), hc, cred); tier != "" {
		resp["plan"] = tier
	}
	log.Printf("panel: qoder balance uid=%s credits=%v buckets=%v", a.UID, resp["credits"], q.Buckets)
	writeJSON(w, http.StatusOK, resp)
}

// QoderCheckinAll 对池内全部 qoder 账号执行一次签到，返回逐类计数。
//
// 计数口径对齐调度器的 runTally：ok/already/fail/skipped。
func QoderCheckinAll(ctx context.Context, p *pool.Pool) (ok, already, fail, skipped int) {
	if p == nil {
		return 0, 0, 0, 0
	}
	for _, st := range p.List() {
		if st.Realm != "qoder" {
			continue
		}
		if st.Disabled {
			skipped++
			continue
		}
		acct := p.AuthByUID(st.UID)
		if acct == nil {
			skipped++
			continue
		}
		oc := QoderCheckinOne(ctx, p, acct)
		switch oc.Status {
		case scheduler.CheckinOK:
			ok++
		case scheduler.CheckinAlready:
			already++
		case scheduler.CheckinSkipped:
			skipped++
		default:
			fail++
		}
	}
	return ok, already, fail, skipped
}

// QoderCheckinOne 对单个 qoder 账号签到，返回调度器口径的 CheckinOutcome。
//
// 由 QoderCheckinAll（独立排程）与 CheckinAll（主「签到」动作内联 qoder 账号）
// 共用 —— 两处必须同一套语义。
func QoderCheckinOne(ctx context.Context, p *pool.Pool, acct *auth.Auth) scheduler.CheckinOutcome {
	oc := scheduler.CheckinOutcome{UID: acct.UID, Nickname: acct.Nickname}
	cred, credOK := qoder.ParseCredential(acct.QoderRaw())
	if !credOK {
		oc.Status, oc.Detail = scheduler.CheckinSkipped, "qoder 凭据段不可用"
		log.Printf("[server] qoder checkin %s: 凭据段不可用，跳过", logfmt.Label(acct.UID, acct.Nickname))
		return oc
	}

hc := qoder.ShortHTTPClient()
 //签到前刷新 token：**必须走共享单飞入口**，不能裸调 qoder.Refresh。
 //
 //★3.32真根因：qoder的 refresh token是一次性轮换的（换一次旧 RT立刻作废）。
 //自动签到与面板单号签到、以及对话请求是三条独立路径，原来各自裸调
 //qoder.Refresh：并发时两个 goroutine拿同一个旧 RT去换，第一个成功、第二个
 //必失败，并让账号滑向「AT过期 + RT已废、只能重登」的死局。
 //三条路径必须共用同一把 per-UID锁，否则单飞等于没做。
 refreshErr := ""
 if nc, ok2, rerr := qoderRefreshShared(ctx, acct, cred); ok2 && nc.AccessToken != "" {
 cred = nc
 } else if rerr != nil {
 refreshErr = rerr.Error()
 log.Printf("[server] qoder checkin %s:签到前刷新 token失败（继续用旧 token）: %v",
 logfmt.Label(acct.UID, acct.Nickname), rerr)
 }

 status, err := qoder.FetchCheckinStatus(ctx, hc, cred)
 switch {
 case err != nil:
 oc.Status = scheduler.CheckinFail
 oc.Detail = err.Error()
 if refreshErr != "" {
 oc.Detail += "（签到前刷新 token也失败：" + refreshErr + "，多半需要重新登录）"
 }
 log.Printf("[server] qoder checkin %s: %v（refreshErr=%v）",
 logfmt.Label(acct.UID, acct.Nickname), err, refreshErr)
 return oc
	case !status.Active:
		// 无签到类活动（未开放/未登录）：正常态，计 skipped 而非 fail。
		oc.Status, oc.Detail = scheduler.CheckinSkipped, "qoder 签到活动未开放"
		log.Printf("[server] qoder checkin %s: 签到活动未开放，跳过（非故障）",
			logfmt.Label(acct.UID, acct.Nickname))
		return oc
	case status.TodayCheckedIn:
		oc.Status = scheduler.CheckinAlready
		if status.HasAmount() {
			c := int64(status.TodayCredit)
			oc.Credits = &c
		}
		log.Printf("[server] qoder checkin %s: already checked in", logfmt.Label(acct.UID, acct.Nickname))
		return oc
	}

	// ★ 用 ClaimAllFor（2.42）：上游可能一次下发**多个**可领活动，逐个领完，
	// 只领第一个会漏（官方客户端会全领）。
	batch, err := qoder.ClaimAllFor(ctx, hc, cred, status)
	if err != nil {
		oc.Status, oc.Detail = scheduler.CheckinFail, err.Error()
		log.Printf("[server] qoder checkin %s claim: %v", logfmt.Label(acct.UID, acct.Nickname), err)
		return oc
	}
	// 部分成功也算成功：已领到≥1 或已是"已领"态 → 成功/已签；一个都没成且全失败 → fail。
	switch {
	case batch.OK():
		if batch.Claimed == 0 {
			oc.Status = scheduler.CheckinAlready
		} else {
			oc.Status = scheduler.CheckinOK
		}
	case batch.FirstErr != nil:
		oc.Status, oc.Detail = scheduler.CheckinFail, batch.FirstErr.Error()
		log.Printf("[server] qoder checkin %s claim failed: %v", logfmt.Label(acct.UID, acct.Nickname), batch.FirstErr)
		return oc
	default:
		// 无可领且非失败（如活动瞬时不可领）：计 skipped，不误报成功。
		oc.Status, oc.Detail = scheduler.CheckinSkipped, "qoder 暂无可领活动"
		log.Printf("[server] qoder checkin %s: 无可领活动（%d 个尝试）", logfmt.Label(acct.UID, acct.Nickname), batch.Total)
		return oc
	}
	if batch.HasCredit {
		c := int64(batch.Credit)
		oc.Credits = &c
	} else if status.HasAmount() {
		c := int64(status.TodayCredit)
		oc.Credits = &c
	}
	// 积分回写（仅解析成功时）：Qoder 积分即 credit，写回池供面板展示。
	//
	// ★ 3.07：必须同时调 ReenableIfCredits —— 与 WorkBuddy / trae 同口径。
	//
	// 原来这里只调 SetCredits，于是 qoder 账号「签到拿到积分了却还在冷却」：
	//   - ReenableIfCredits 在 remain > 0 且未 disabled 时走 reviveCoolingLocked，
	//     清除 until/coolKind/softStreak/reason **且**重置熔断器
	//     （fails/retryCount/breakerUntil）——即「积分恢复 → 解冻」这条自愈路径。
	//   - SetCredits 只写 e.credits，一个冷却位都不动。
	//
	// 对照（写这一行前先核过）：
	//	scheduler.go:898     WorkBuddy 签到→ ReenableIfCredits + SetCreditsDetailed
	//	trae_checkin.go:114  trae       → ReenableIfCredits + SetCredits
	//	qoder_checkin.go:256 qoder      → 只有 SetCredits        ← 本处
	//
	// 为什么"只写积分不解冻"是错的：余额耗尽号被 CoolHard 冷却的原因就是
	// 「调了必 402」，签到把余额补上了却不解除冷却 → 该号继续被跳过，
	// 直到冷却自然到期（最长数小时），而它此刻已经完全可用。这正是
	// 「明明充值了/签到了却还是不能用」那类体感。
	if oc.Credits != nil && p != nil {
		p.ReenableIfCredits(acct.UID, *oc.Credits)
		p.SetCredits(acct.UID, *oc.Credits)
	}
	log.Printf("[server] qoder checkin %s: status=%v claimed=%d already=%d credits=%v",
		logfmt.Label(acct.UID, acct.Nickname), oc.Status, batch.Claimed, batch.Already, oc.Credits)
	return oc
}
