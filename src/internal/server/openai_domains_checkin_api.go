package server

// openai_domains_checkin_api.go 小浣熊 / LobsterAI 的单号签到端点（3.81）。
//
// ──为什么单独一个文件 ──────────────────────────────────────────────
//
// 与 minimax_checkin.go 同构：单号签到既要在面板上能点，又要给响应带上
// 面板需要的全部字段（claimed_today / signin_balance / 人类可读消息）。
//
// ──响应字段口径（与 minimax/monkeycode 对齐，不能自创）──────────────
//
//	ok               动作是否成功
//	realm            域名
//	claimed_today    今天是否已签
//	checkin_message  人类可读的一句话（面板直接显示）
//	signin_balance   余额（数字，不是字符串）
//	signin_points    今日签到可得/已得的积分
//	daily / reward   小浣熊特有：每日那部分与奖励那部分分列
//
// ★为什么 daily/reward 要单列：小浣熊的每日积分**会过期**，用户最关心
// "这 289 分里有多少是明天就作废的"。只给一个总额等于把这个问题藏起来。

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/lobsterai"
	"workbuddy2api/internal/xiaohuanxiong"
	"log"
)

// xhxAccountCheckin 小浣熊单号签到（面板「签到」按钮）。
//
// 链路：确保 token 有效 → 每日发放（GET setting_info）→ 读余额 → 写缓存。
// 首登奖励**不**在这里做：它是账号生命周期里一次性的，由批量签到
// （scheduler.CheckinAll）负责，单号点一次签到不该去翻首登状态。
func (h *Handler) xhxAccountCheckin(ctx context.Context, w http.ResponseWriter, a *auth.Auth) {
	cred, ok := xhxCredOf(a)
	if !ok {
		writeOpenAIError(w, http.StatusBadRequest, "bad_credential",
			"小浣熊凭据段不可用（需重新导入 token）")
		return
	}
	cred = h.ensureXhxCredential(ctx, a, cred)
	cli := &xiaohuanxiong.Client{}

	// ① 每日发放（幂等：已领过时 status 仍是 claimed，不会重复加分）
	res, err := cli.Checkin(ctx, cred.AccessToken)
	resp := map[string]any{"uid": a.UID, "realm": "xiaohuanxiong"}
	if err != nil {
		resp["ok"] = false
		resp["checkin_message"] = err.Error()
		writeJSON(w, http.StatusBadGateway, resp)
		return
	}
	resp["ok"] = true
	// 3.81：CheckinResult 没有 Already 字段 —— 它的 Granted 语义是
	// 「本次真的发了积分」，而「今天是否已签」要看 Status（claimed/unclaimed）。
	// 上游把「已领过」表达为 status==claimed，不是 granted=false。
	claimed := res.Granted || strings.EqualFold(res.Status, "claimed")
	resp["claimed_today"] = claimed
	resp["signin_points"] = res.Points
	if res.Granted {
		resp["checkin_message"] = fmt.Sprintf("签到成功，+%d 积分", res.Points)
	} else if claimed {
		resp["checkin_message"] = "今天已签到"
	} else {
		resp["checkin_message"] = "签到已触发（上游未明确回报积分，稍后刷新余额可见）"
	}
	xhxClaimedStore(a.UID, claimed)

	// ② 余额（签到会改变它，顺手刷新，卡片能立即变）
	if b, berr := cli.FetchBalance(ctx, cred.AccessToken); berr == nil && b != nil {
		xhxPointsStore(a.UID, b.Available, b.Daily, b.Reward)
		resp["signin_balance"] = b.Available
		resp["daily"] = b.Daily
		resp["reward"] = b.Reward
		resp["monthly"] = b.Monthly
	} else if berr != nil {
		resp["balance_error"] = berr.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

// lobAccountCheckin LobsterAI 单号签到。
//
// 链路：确保 token 有效 → 三步签到链（slot → context → check_in）→ 读摘要。
func (h *Handler) lobAccountCheckin(ctx context.Context, w http.ResponseWriter, a *auth.Auth) {
	cred, ok := lobCredOf(a)
	if !ok {
		writeOpenAIError(w, http.StatusBadRequest, "bad_credential",
			"LobsterAI 凭据段不可用（需重新导入 token）")
		return
	}
	cred = h.ensureLobCredential(ctx, a, cred)
	cli := &lobsterai.Client{}

	res, err := cli.Checkin(ctx, cred.AccessToken)
	resp := map[string]any{"uid": a.UID, "realm": "lobsterai"}
	if err != nil {
		resp["ok"] = false
		resp["checkin_message"] = err.Error()
		writeJSON(w, http.StatusBadGateway, resp)
		return
	}
	resp["ok"] = true
	resp["claimed_today"] = res.Granted || res.Already
	resp["checkin_message"] = res.Message
	if res.Activity != "" {
		resp["activity"] = res.Activity
	}
	lobClaimedStore(a.UID, res.Granted || res.Already)

	if p, perr := cli.FetchProfile(ctx, cred.AccessToken); perr == nil && p != nil {
		lobPointsStore(a.UID, p.Credits)
		resp["signin_balance"] = p.Credits
		if p.PlanName != "" {
			resp["plan_name"] = p.PlanName
		}
		if p.PlanExpire != "" {
			resp["plan_expire"] = p.PlanExpire
		}
	} else if perr != nil {
		resp["balance_error"] = perr.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

// xhxFetchBalanceRaw 读余额并写缓存（供余额轮询复用）。
//
// 单独抽出来是因为有两个调用点：签到端点 与 批量余额刷新。
func (h *Handler) xhxFetchBalanceRaw(ctx context.Context, a *auth.Auth) (int, error) {
	cred, ok := xhxCredOf(a)
	if !ok {
		return 0, fmt.Errorf("凭据段不可用")
	}
	cli := &xiaohuanxiong.Client{}
	b, err := cli.FetchBalance(ctx, cred.AccessToken)
	if err != nil {
		return 0, err
	}
	xhxPointsStore(a.UID, b.Available, b.Daily, b.Reward)
	return b.Available, nil
}

// lobFetchBalanceRaw 读 LobsterAI 积分并写缓存。
func (h *Handler) lobFetchBalanceRaw(ctx context.Context, a *auth.Auth) (int, error) {
	cred, ok := lobCredOf(a)
	if !ok {
		return 0, fmt.Errorf("凭据段不可用")
	}
	cli := &lobsterai.Client{}
	p, err := cli.FetchProfile(ctx, cred.AccessToken)
	if err != nil {
		return 0, err
	}
	lobPointsStore(a.UID, p.Credits)
	return p.Credits, nil
}
// xhxAccountBalance 小浣熊余额（面板「余额」按钮，3.81）。
//
// 与 minimax 同构：读上游余额 → 写回账号池（SetCredits）→ 回给面板。
// 写回是必须的：不写回，卡片上 credits 恒 0（3.80 的实际症状）。
func (h *Handler) xhxAccountBalance(ctx context.Context, w http.ResponseWriter, a *auth.Auth) {
c, ok := xhxCredOf(a)
if !ok {
writeOpenAIError(w, http.StatusBadRequest, "bad_credential",
"小浣熊凭据段不可用（需重新导入 token）")
return
}
c = h.ensureXhxCredential(ctx, a, c)

client := &xiaohuanxiong.Client{}
b, err := client.FetchBalance(ctx, c.AccessToken)
if err != nil {
writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "balance: "+err.Error())
return
}
if b == nil {
writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "balance: 上游返回空")
return
}

// ★写回两个地方，缺一不可：
//
// 1. Pool.SetCredits → 账号卡片的 credits 字段（进池统计、权重）
// 2. xhxPointsStore  → 卡片的 signin_balance / signin_daily / signin_reward
//
// ★3.83：之前只写了第一个，于是卡片上“余额”有数但
// “今日/奖励”三个子项是空的（面板显示—）。
// 它们是同一次调用拿到的同一份数据，没道理只存一半。
h.cfg.Pool.SetCredits(a.UID, int64(b.Available))
xhxPointsStore(a.UID, b.Available, b.Daily, b.Reward)
	// ★3.83：能读到余额 = 账号可用，此时清掉模型探测的负缓存
	// （否则启动时"没账号"记下的 5 分钟冷却会继续压制模型列表）。
	xiaohuanxiong.ResetModelProbeCooldown()

writeJSON(w, http.StatusOK, map[string]any{
"ok":          true,
"uid":         a.UID,
"realm":       "xiaohuanxiong",
"credits":     b.Available,
"available":   b.Available,
"daily":       b.Daily,
"reward":      b.Reward,
"topup":       b.Topup,
"monthly":     b.Monthly,
"frozen":      b.TopupFrozen,
"balance_hint": "小浣熊积分制：对话按 token 扣分，靠签到与首登奖励补充",
})
}

// lobAccountBalance LobsterAI 余额（面板「余额」按钮，3.81）。
func (h *Handler) lobAccountBalance(ctx context.Context, w http.ResponseWriter, a *auth.Auth) {
c, ok := lobCredOf(a)
if !ok {
writeOpenAIError(w, http.StatusBadRequest, "bad_credential",
"LobsterAI 凭据段不可用（需重新导入 token）")
return
}
c = h.ensureLobCredential(ctx, a, c)

client := &lobsterai.Client{}
prof, err := client.FetchProfile(ctx, c.AccessToken)
if err != nil {
writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "profile: "+err.Error())
return
}
if prof == nil {
writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "profile: 上游返回空")
return
}

if prof.Credits > 0 {
		h.cfg.Pool.SetCredits(a.UID, int64(prof.Credits))
		// ★3.83：一并写积分缓存，否则卡片上的 signin_balance 恒为空
		// （与 xhxAccountBalance 是同一处遗漏 —— 两处都只写了 SetCredits）。
		lobPointsStore(a.UID, prof.Credits)
	}
	// ★3.85：能读到余额=账号可用，清模型探测负缓存（否则列表退回静态表）。
	lobsterai.ResetModelProbeCooldown()

writeJSON(w, http.StatusOK, map[string]any{
"ok":           true,
"uid":          a.UID,
"realm":        "lobsterai",
"credits":      prof.Credits,
"total_credits": prof.TotalCredits,
"used_credits":  prof.UsedCredits,
"plan":          prof.PlanName,
"plan_expire":   prof.PlanExpire,
"nickname":      prof.Nickname,
})
}

// adminClearStaleModelBlocks POST /admin/maintenance/clear-stale-model-blocks
//
// ── 清什么 ────────────────────────────────────────────────────────
//
// 清掉「带内置域前缀的模型名」的负缓存条目。
//
// ── 为什么要这个端点 ───────────────────────────────────────────────
//
// 3.80 之前 resolveModel 的白名单漏了 xiaohuanxiong / lobsterai，于是
// `xiaohuanxiong:sn-minimax-m4` 被解析成 realm="cn" + bare=整个原串，
// 拿这个带冒号的怪名去打 CN 上游必然「该后端无此模型」，然后写进
// modelCooldowns —— 面板上就出现「该后端无此模型 xiaohuanxiong:sn-minimax-m4」。
//
// 3.80 修了解析逻辑，但**旧账号的 modelCooldowns 里还留着这些脏条目**
// （落到磁盘的 state 文件里，重启也不消失）。它们会持续压制新域的模型选择。
// 本端点一次性清掉。
//
// ── 判据为什么是「含冒号」而不是「等于某几个域」──────────────
//
// 正常的模型名不会带冒号（上游的 model id 里没有冒号）。所以「含冒号」
// 就是「当初被误当裸名传出去」的充分判据，不需要再列一遍域清单 ——
// 那又会变成第 9 份副本。
func (h *Handler) adminClearStaleModelBlocks(w http.ResponseWriter, r *http.Request) {
n := h.cfg.Pool.ClearModelCooldownsMatching(func(model, reason string) bool {
return strings.Contains(model, ":")
})
log.Printf("panel: 清理 stale model blocks，共 %d 条", n)
writeJSON(w, http.StatusOK, map[string]any{
"ok":      true,
"cleared": n,
"hint":    "已清掉带域前缀的脏模型负缓存。若面板仍显示旧文案，刷新页面即可。",
})
}
