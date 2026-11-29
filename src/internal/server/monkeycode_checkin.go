// monkeycode_checkin.go MonkeyCode 单号签到（PoW → checkin）。
//
// ──为什么这个域的签到必须做 ────────────────────────────────────────
//
// 上游是「签到发积分」模式，不是每日送 token：一次签到 +100 积分，
// 按实测 1 积分 ≈ 5000 token 算，等于每天 50 万 token 的额度。
// 不签到 = 号是空的，用户看到的是「模型能用但一请求就没额度」。
//
// ──PoW 为什么能全自动 ──────────────────────────────────────────────
//
// 签到要 captcha_token，但它是 Cap.js 的**工作量证明**（c=50 个子挑战、d=3，
// 本地实测 41ms 解完），不是图形验证码 —— 没有任何需要人看的东西。
// SolveCaptcha 已经是完整封装（挑战 → 本地求解 → 换 token），这里直接复用。
//
// 与 minimaxAccountCheckin 同构：读凭据 → 必要时解 PoW → 签到 → 回可读回执。

package server

import (
	"context"
	"log"
	"net/http"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/logfmt"
	"workbuddy2api/internal/monkeycode"
	"workbuddy2api/internal/pool"
	"workbuddy2api/internal/scheduler"
)

// monkeycodeAccountCheckin 单号签到。
//
// 幂等：已签到直接回「今天已签到」，不再解 PoW（省一次上游往返，
// 也避免重复提交被上游当成异常行为）。
func (h *Handler) monkeycodeAccountCheckin(ctx context.Context, w http.ResponseWriter, a *auth.Auth) {
	cred, ok := monkeycode.ParseCredential(a.MonkeycodeRaw())
	if !ok {
		writeOpenAIError(w, http.StatusBadRequest, "bad_credential",
			"monkeycode 凭据段不可用（缺 cookie，需重新导入）")
		return
	}

	resp := map[string]any{"ok": true, "uid": a.UID, "realm": a.Realm()}

	// ① 今天签过没？签过就不再打上游。
	if signed, err := mcClient.CheckinStatus(ctx, cred); err == nil && signed {
		resp["claimed_today"] = true
		monkeycodeClaimedStore(a.UID, true)
		resp["checkin_message"] = "今天已签到（+100 积分已入账）"
		attachMonkeycodeWallet(ctx, cred, a.UID, resp)
		writeJSON(w, http.StatusOK, resp)
		return
	}

	// ② 解 PoW 换 captcha_token。
	token, err := mcClient.SolveCaptcha(ctx, cred)
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "captcha_failed",
			"PoW 换取 captcha_token 失败："+err.Error())
		return
	}

	// ③ 签到。
	if err := mcClient.Checkin(ctx, cred, token); err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "checkin_failed",
			"签到失败："+err.Error())
		return
	}
	resp["claimed_today"] = true
	monkeycodeClaimedStore(a.UID, true)
	resp["checkin_message"] = "签到成功：+100 积分"
	attachMonkeycodeWallet(ctx, cred, a.UID, resp)
	writeJSON(w, http.StatusOK, resp)
}

// attachMonkeycodeWallet 签到后顺手读一次余额，让面板卡片立即变数。
//
// 读失败**不影响**签到结果的返回：签到已经成功了，把余额读失败说成
// 签到失败会误导用户去重复点击。所以这里只在读到时才写键。
func attachMonkeycodeWallet(ctx context.Context, cred monkeycode.Credential, uid string, resp map[string]any) {
	wl, err := mcClient.FetchWallet(ctx, cred)
	if err != nil || wl == nil {
		return
	}
	// 上游单位是 0.001 积分（balance=100000 表示 100 积分）。
	bal := float64(wl.Balance) / 1000
	// 顺手进缓存：/status 直接带出，卡片首屏就有数字（与 minimax 同构）。
	monkeycodeBalanceStore(uid, bal)
	resp["points_balance"] = bal
	resp["balance_credits"] = float64(wl.Balance) / 1000
}

// MonkeycodeCheckinOne 对**单个**账号执行签到（供主「签到」动作内联）。
//
// 返回语义与其它域对齐：
//
//	CheckinOK      这次真的签到成功
//	CheckinAlready 今天已领（幂等，不是错误）
//	CheckinSkipped 本地没材料（凭据段坏）—— 不该计入连败，上游没被碰过
//	CheckinFail    上游拒绝/网络失败
//
// p 参数与其它 *One 保持同一签名（本域不需要池子信息，保留是为了调用点整齐）。
func MonkeycodeCheckinOne(ctx context.Context, p *pool.Pool, acct *auth.Auth) scheduler.CheckinOutcome {
	oc := scheduler.CheckinOutcome{UID: acct.UID, Nickname: acct.Nickname}
	cred, ok := monkeycode.ParseCredential(acct.MonkeycodeRaw())
	if !ok {
		oc.Status, oc.Detail = scheduler.CheckinSkipped, "monkeycode 凭据段不可用"
		log.Printf("[server] monkeycode checkin %s：凭据段不可用，跳过",
			logfmt.Label(acct.UID, acct.Nickname))
		return oc
	}
	if signed, err := mcClient.CheckinStatus(ctx, cred); err == nil && signed {
		oc.Status, oc.Detail = scheduler.CheckinAlready, "今天已签到"
		return oc
	}
	token, err := mcClient.SolveCaptcha(ctx, cred)
	if err != nil {
		oc.Status, oc.Detail = scheduler.CheckinFail, "PoW: "+err.Error()
		log.Printf("[server] monkeycode checkin %s：%v",
			logfmt.Label(acct.UID, acct.Nickname), err)
		return oc
	}
	if err := mcClient.Checkin(ctx, cred, token); err != nil {
		oc.Status, oc.Detail = scheduler.CheckinFail, err.Error()
		log.Printf("[server] monkeycode checkin %s：%v",
			logfmt.Label(acct.UID, acct.Nickname), err)
		return oc
	}
	// 签到会改变余额：顺手读一次写缓存，面板卡片立即变数（不必等余额轮询）。
	if wl, werr := mcClient.FetchWallet(ctx, cred); werr == nil && wl != nil {
		monkeycodeBalanceStore(acct.UID, float64(wl.Balance)/1000)
	}
	monkeycodeClaimedStore(acct.UID, true)
	oc.Status, oc.Detail = scheduler.CheckinOK, "+100 积分"
	return oc
}

// monkeycodeAccountBalance 单号余额（钱包）。
//
// 与 minimax 的分工说清楚：MiniMax 的「余额」要打 membership_info，
// MonkeyCode 的余额就是 /wallet（单位 0.001 积分，balance=100000 表示 100 积分）。
// 两者都是"上游自有量纲"，所以字段一律用 points_*（不与 WorkBuddy 的 credits 混）。
func (h *Handler) monkeycodeAccountBalance(ctx context.Context, w http.ResponseWriter, a *auth.Auth) {
	cred, ok := monkeycode.ParseCredential(a.MonkeycodeRaw())
	if !ok {
		writeOpenAIError(w, http.StatusBadRequest, "bad_credential",
			"monkeycode 凭据段不可用（缺 cookie，需重新导入）")
		return
	}
	wl, err := mcClient.FetchWallet(ctx, cred)
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "wallet: "+err.Error())
		return
	}
	// 单位换算写在这里、不散到 UI：上游是 0.001 积分。
	bal := float64(wl.Balance) / 1000
	// 顺手进缓存：/status 用它让卡片首屏就显示余额（与 minimax 同构）。
	monkeycodeBalanceStore(a.UID, bal)
	resp := map[string]any{
		"ok": true, "uid": a.UID, "realm": a.Realm(),
		// 单位换算写在这里、不散到 UI：上游是 0.001 积分。
		"points_balance": bal,
	}
	if signed, serr := mcClient.CheckinStatus(ctx, cred); serr == nil {
		resp["claimed_today"] = signed
		monkeycodeClaimedStore(a.UID, signed)
	}
	writeJSON(w, http.StatusOK, resp)
}
