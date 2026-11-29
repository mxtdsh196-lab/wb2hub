// minimax_checkin.go MiniMax域签到执行器（供调度器注入 +手动端点复用）。
//
// ──本域签到的特殊性 ─────────────────────────────────────────────────
//
//	·它不是"锦上添花"，而是**可用性前置条件**：免费号只有签到积分，
//	  积分用完当天聊天就返回 `50110:insufficient balance`（HTTP仍200）。
//	·上游语义是幂等的：status里今天 `status==3`表示已领；
//	  claim返回 `claim_result=2`表示今天已领（不是错误）。
//	·积分单位是"积分"，与 WorkBuddy的 credit**不是同一个东西**，
//	  所以这里**不回写 pool的 credits**（单位不同不能共用一个分母）。
//	  签到结果只走 Detail字段展示。
package server

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/logfmt"
	"workbuddy2api/internal/minimax"
	"workbuddy2api/internal/pool"
	"workbuddy2api/internal/scheduler"
)

// minimaxPanelSummary从签到面板算出（今日积分,本周累计已领,今日第几天,今日是否已领）。
//
// ★口径说明：这里算出的"累计"只能到"本7天面板里 status==3的那几天之和"，
// **不是余额**（余额只能从 membership_info读，见 internal/minimax/credit.go）。
// 两个数含义不同，所以字段分别叫 Earned（已领）与 Balance（余额），不得互相代替：
// 领800、用掉28.752、真正剩771.248——只报"已领800"会让人以为还能用800。
func minimaxPanelSummary(p *minimax.SigninPanel) (todayPoints, earned, dayNo int, claimed bool) {
	if p == nil {
		return
	}
	for _, d := range p.Days {
		if d.Status == minimax.SigninDayClaimed {
			earned += d.Points + d.BonusPoints
		}
		if d.IsToday {
			todayPoints = d.Points + d.BonusPoints
			dayNo = d.DayNo
			claimed = d.Status == minimax.SigninDayClaimed
		}
	}
	return
}

// MinimaxCheckinAll对池内全部 minimax账号执行一次签到，返回逐类计数。
//
// 计数口径对齐调度器的 runTally：ok/already/fail/skipped。
// 冷却是刻意不做的：签到失败多为上游抖动，喂进连败计数会误罚健康账号。
func MinimaxCheckinAll(ctx context.Context, p *pool.Pool) (ok, already, fail, skipped int) {
	if p == nil {
		return 0, 0, 0, 0
	}
	for _, st := range p.List() {
		if st.Realm != "minimax" {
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
		switch MinimaxCheckinOne(ctx, p, acct).Status {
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

// MinimaxCheckinOne对单个 minimax账号签到，返回调度器口径的 CheckinOutcome。
func MinimaxCheckinOne(ctx context.Context, p *pool.Pool, acct *auth.Auth) scheduler.CheckinOutcome {
	oc := scheduler.CheckinOutcome{UID: acct.UID, Nickname: acct.Nickname}
	cred, ok := minimaxCredOf(acct)
	if !ok {
		//凭据段坏/缺失：这不是"上游拒绝"，是我们本地没材料，计 skipped。
		oc.Status, oc.Detail = scheduler.CheckinSkipped, "minimax凭据段不可用"
		log.Printf("[server] minimax checkin %s:凭据段不可用，跳过",
			logfmt.Label(acct.UID, acct.Nickname))
		return oc
	}
	//签到前先补一次续期：access只有12小时，而签到是"每天一次"的动作，
	//很容易落在过期之后（否则签到必然401，白跑一趟）。
	if minimaxNeedsRefresh(cred, time.Now()) {
		if next, ok, err := minimaxRefreshShared(ctx, acct, cred); ok {
			if err != nil {
				log.Printf("WARN: [server] minimax checkin refresh ok but %v acct=%s",
					err, logfmt.Label(acct.UID, acct.Nickname))
			}
			cred = next
		} else if err != nil {
			log.Printf("WARN: [server] minimax checkin refresh failed acct=%s: %v",
				logfmt.Label(acct.UID, acct.Nickname), err)
		}
	}
	cli := &minimax.Client{HTTP: minimax.ShortHTTPClient()}
	added, panel, err := cli.EnsureSignedIn(ctx, cred)
	if err != nil {
		oc.Status, oc.Detail = scheduler.CheckinFail, err.Error()
		log.Printf("[server] minimax checkin %s: %v", logfmt.Label(acct.UID, acct.Nickname), err)
		return oc
	}
	if added {
		oc.Status = scheduler.CheckinOK
	} else {
		oc.Status = scheduler.CheckinAlready
	}
	if d := panel.Today(); d != nil {
		oc.Detail = fmt.Sprintf("day=%d points=%d claimed=%v", d.DayNo, d.Points, d.Status == minimax.SigninDayClaimed)
	}
	log.Printf("[server] minimax checkin %s: %s %s",
		logfmt.Label(acct.UID, acct.Nickname), oc.Status, oc.Detail)
	return oc
}

// minimaxAccountCheckin POST /admin/accounts/{uid}/checkin的 minimax分支。
//
// 与 traeAccountCheckin同语义：签到错误不阻断面板展示（签到失败往往正是因为
// "今天已领"，此时更需要把面板读回来）。
func (h *Handler) minimaxAccountCheckin(ctx context.Context, w http.ResponseWriter, a *auth.Auth) {
	cred, ok := minimaxCredOf(a)
	if !ok {
		writeOpenAIError(w, http.StatusBadRequest, "bad_credential",
			"minimax凭据段不可用（需重新登录）")
		return
	}
	cred = h.ensureMinimaxCredential(ctx, a, cred)
	cli := &minimax.Client{HTTP: minimax.ShortHTTPClient()}
	added, panel, err := cli.EnsureSignedIn(ctx, cred)

	//缓存面板读数 +余额：/status用它们在卡片首屏直接带出数字，
	//不必等余额轮询刷到（MiniMax号在列表末尾，一轮要几分钟）。
	var earned, todayPoints, dayNo int
	var claimedToday bool
	if panel != nil {
		todayPoints, earned, dayNo, claimedToday = minimaxPanelSummary(panel)
		minimaxPointsStore(a.UID, todayPoints, earned, dayNo, claimedToday)
	}
	//余额（真实总剩余）：签到会改变它，顺手刷新，卡片能立即变。
	if cb, cerr := cli.FetchCredit(ctx, cred); cerr == nil && cb != nil {
		minimaxBalanceStore(a.UID, cb.Remaining)
	}
	resp := map[string]any{"ok": true, "uid": a.UID, "realm": "minimax"}
	//★3.42：两个接口（签到/余额）必须回**同一组字段**，否则面板会拼出自相矛盾的文案：
	//实测弹窗曾出现「今天未签到（第0天）」+「今天已签到：第2天」同屏——
	//因为签到响应没带 claimed_today/today_day_no，面板读默认值0/false。
	//两边都写齐：顶层给字段，checkin_message里也保留一份人类可读的。
	if panel != nil {
		resp["claimed_today"] = panel.ClaimedToday()
		resp["today_day_no"] = dayNo
	}
	//★3.42：回执必须带**领到多少积分**。用户反馈「签到不显示领了多少积分」——
	//原来只说"签到成功/今天已签到"，而本域的全部价值就是那几个积分，不说数字
	//等于没说。数字直接取自签到面板的 today格（day_no/points）。
	if panel != nil {
		if t := panel.Today(); t != nil {
			resp["points"] = t.Points
			resp["day_no"] = t.DayNo
			if err != nil {
				resp["checkin_message"] = fmt.Sprintf("签到失败（第%d天，今日 %d积分未领到）", t.DayNo, t.Points)
			} else if added {
				resp["checkin_message"] = fmt.Sprintf("签到成功：第%d天 +%d积分", t.DayNo, t.Points)
			} else {
				resp["checkin_message"] = fmt.Sprintf("今天已签到：第%d天（%d积分已入账）", t.DayNo, t.Points)
			}
		}
	}
	if _, ok := resp["checkin_message"]; !ok {
		//面板没读到（panel==nil或 today格缺失）：退回不带数字的表述，但**不编数字**。
		if err != nil {
			resp["checkin_message"] = err.Error()
		} else if added {
			resp["checkin_message"] = "签到成功"
		} else {
			resp["checkin_message"] = "今天已签到（幂等）"
		}
	}
	if panel != nil {
		days := make([]map[string]any, 0, len(panel.Days))
		for _, d := range panel.Days {
			days = append(days, map[string]any{
				"day_no": d.DayNo, "points": d.Points,
				"status": d.Status, "is_today": d.IsToday, "bonus_points": d.BonusPoints,
			})
		}
		resp["signin_panel"] = map[string]any{
			"scene": panel.Scene, "days": days, "claimed_today": panel.ClaimedToday(),
		}
		if t := panel.Today(); t != nil {
			resp["today_points"] = t.Points
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// minimaxAccountBalance 单号余额刷新（本域没有独立余额端点，签到面板就是余额）。
//
// 为什么用签到面板当余额：MiniMax 的可用额度就是“积分”，而积分只能通过签到
// 面板读到（status 的 days[] 带每天的值）。硬造一个 balance 端点既不存在也没必要。
//
// ★不回写 pool 的 credits：积分与 credit 不同源，见本文件头注释。
func (h *Handler) minimaxAccountBalance(ctx context.Context, w http.ResponseWriter, a *auth.Auth) {
	cred, ok := minimaxCredOf(a)
	if !ok {
		writeOpenAIError(w, http.StatusBadRequest, "bad_credential",
			"minimax 凭据段不可用（需重新登录）")
		return
	}
	cred = h.ensureMinimaxCredential(ctx, a, cred)
	cli := &minimax.Client{HTTP: minimax.ShortHTTPClient()}
	panel, err := cli.FetchSigninStatus(ctx, cred)
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "signin status: "+err.Error())
		return
	}
	//缓存给 /status用（卡片首屏显示积分）。
	todayPoints, earned, dayNo, claimedToday := minimaxPanelSummary(panel)
	minimaxPointsStore(a.UID, todayPoints, earned, dayNo, claimedToday)
	resp := map[string]any{
		"ok": true, "uid": a.UID, "realm": "minimax",
		"claimed_today": panel.ClaimedToday(), "scene": panel.Scene,
		"today_points": todayPoints, "signin_earned": earned, "today_day_no": dayNo,
	}
	//★总余额：本域唯一能读出"还剩多少积分"的端点。
	//签到面板只能算"本周领了多少"，不等于余额（用掉的不在里面）。
	if cb, cerr := cli.FetchCredit(ctx, cred); cerr == nil && cb != nil {
		minimaxBalanceStore(a.UID, cb.Remaining)
		resp["points_balance"] = cb.Remaining
		resp["points_free"] = cb.Free
	}
	if d := panel.Today(); d != nil {
		resp["today_points"] = d.Points
		resp["today_day_no"] = d.DayNo
		resp["today_status"] = d.Status
	}
	days := make([]map[string]any, 0, len(panel.Days))
	for _, d := range panel.Days {
		days = append(days, map[string]any{
			"day_no": d.DayNo, "points": d.Points, "status": d.Status,
			"is_today": d.IsToday, "bonus_points": d.BonusPoints,
		})
	}
	resp["signin_panel"] = days
	writeJSON(w, http.StatusOK, resp)
}
