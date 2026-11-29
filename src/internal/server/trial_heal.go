// trial_heal.go 国际版账号「14017 trial 未激活」的**自愈**：代账号补领一次性 trial 加油包。
//
// 现象与成因（真机复现）：国际版账号路由判定正确、/v1/models 也列得出 global: 前缀模型，
// 但一发对话就被上游以
//
//	code 14017 "The trial version is not yet activated. Please log out ... and log in again"
//
// 挡住。上游给的 remedial 动作是「退出重登」，其对应的注册体其实是 global 专属的
// POST /billing/ide/trial（见 upstream.ClaimTrial，已有实现 + 幂等处理）——也就是说
// 这一步网关完全可以代做，不该让用户跑去官方 App 反复重登。
//
// 这是「国际版用不了」最容易被误判成网关故障的一个成因：模型前缀、域名判定、billing
// 路径全都正确，唯独缺少「激活」这一步，症状却是 100% 用不了。
//
// 两条入口共用一套语义（healTrialOnce）：
//   - 请求出错时自动触发（tryHealTrialAccount，异步 + 每账号节流）——用户无感；
//   - 面板手工点按钮（POST /admin/accounts/{uid}/trial，同步 + 回显结果）——排障用。
package server

import (
	"log"
	"net/http"
	"sync"
	"time"
)

// trialHealCooldown 同一账号**自动**补领的最小间隔。
//
// 目的是节流而非正确性：领取成功后账号立即可用，不会再撞 14017；只有「领了也没用」
// （如账号确实没有试用资格）才会反复进入，此时就该退避，而不是每个失败请求都去打一次
// 激活接口，把一个自愈动作放大成对上游的额外负载。
// 手工入口不受此限制（运维点了就是要看当次结果），且点完会重置计时。
const trialHealCooldown = 10 * time.Minute

// trialHealLast 每账号最近一次自动补领的时刻（uid → time.Time）。
var trialHealLast sync.Map

// trialHealReset 清空全部节流记录（仅测试用：否则用例之间互相影响）。
func trialHealReset() {
	trialHealLast.Range(func(k, _ any) bool {
		trialHealLast.Delete(k)
		return true
	})
}

// trialHealOutcome 补领结果归一（面板回显与日志共用一套口径）。
type trialHealOutcome string

const (
	// trialHealClaimed 本次成功领到——14017 的成因（未激活）已解除。
	trialHealClaimed trialHealOutcome = "claimed"
	// trialHealAlready 幂等码 14051：早就领过了。说明 14017 **另有成因**
	//（账号资格/地域/风控等），自愈无能为力，日志据此给出明确结论而不是含糊重试。
	trialHealAlready trialHealOutcome = "already"
	// trialHealFailed 调用上游失败（网络/非幂等业务错误）。
	trialHealFailed trialHealOutcome = "failed"
	// trialHealNotApplicable 本账号不适用：不存在，或非 global（CN 无此端点）。
	trialHealNotApplicable trialHealOutcome = "not_applicable"
)

// healTrialOnce 同步执行一次补领，返回归一化结果与人类可读说明。
//
// 只有**成功领到**才顺手清冷却：此时 14017 的判罚成因确实消失，账号立刻回到选号池
// 比让软冷却跑满一个周期更符合用户预期（用户点重试时多数还在这个周期内）。
// 其余三种结果一律不动账号状态——自愈没成功就不该撤销判罚。
func (h *Handler) healTrialOnce(uid, reason string) (trialHealOutcome, string) {
	a := h.cfg.Pool.AuthByUID(uid)
	if a == nil {
		return trialHealNotApplicable, "account not found: " + uid
	}
	if a.Realm() != "global" {
		// CN 号没有 trial 端点，强行调用只会拿到 404；CN 侧同名 14017 另有成因
		// （见 handler 分支注释），此处明确切割，避免把两套问题混为一谈。
		return trialHealNotApplicable, "trial 加油包仅国际版账号可用（当前 realm=" + a.Realm() + "）"
	}
	claimed, err := h.cfg.Upstream.ClaimTrial(a)
	switch {
	case err != nil:
		log.Printf("WARN: trial 补领失败 uid=%s reason=%s err=%v", uid, reason, err)
		return trialHealFailed, err.Error()
	case claimed:
		log.Printf("trial 补领成功 uid=%s reason=%s —— 14017 判罚成因已解除，同步清冷却", uid, reason)
		h.cfg.Pool.ClearCooldown(uid)
		return trialHealClaimed, "已补领一次性 trial 加油包，账号立即可用"
	default:
		log.Printf("trial 早已领取（幂等 14051）uid=%s reason=%s —— 14017 另有成因，需查上游账号资格", uid, reason)
		return trialHealAlready, "该账号早已领取过（幂等），14017 另有成因：请检查上游账号试用资格"
	}
}

// tryHealTrialAccount 进入自愈流程（异步 + 节流），返回是否真的派发了本次尝试。
//
// 异步的原因：调用点在失败判罚路径上，用户这次请求已经失败，自愈只需在**下一次**请求
// 之前落地，不该让用户多等一个 RTT。失败只落日志，绝不改变调用方的判罚语义——自愈是
// 尽力而为，掩盖原始错误会让排障时看到的世界失真。
func (h *Handler) tryHealTrialAccount(uid, reason string) bool {
	a := h.cfg.Pool.AuthByUID(uid)
	if a == nil || a.Realm() != "global" {
		return false
	}
	now := time.Now()
	if prev, ok := trialHealLast.Load(uid); ok {
		if t, ok := prev.(time.Time); ok && now.Sub(t) < trialHealCooldown {
			return false // 冷却期内不重复尝试
		}
	}
	trialHealLast.Store(uid, now)
	go h.healTrialOnce(uid, reason) //nolint:errcheck // 自愈结果只落日志
	return true
}

// adminAccountTrial POST /admin/accounts/{uid}/trial — 手工补领国际版 trial 加油包。
//
// 同步返回：运维点按钮就是要看当次结果（成功/已领过/失败原因），异步 + 轮询会让人
// 不知道到底成没成。领成功会一并清冷却，效果与自动自愈完全一致（同一入口）。
func (h *Handler) adminAccountTrial(w http.ResponseWriter, r *http.Request) {
	uid, ok := adminUID(w, r)
	if !ok {
		return
	}
	outcome, detail := h.healTrialOnce(uid, "panel")
	// 手工点过之后重置节流：运维既然手动触发，说明他想立刻看到效果，
	// 不该让 10 分钟内的自动自愈被跳过（反之亦然——自动失败了，手动重试应被允许）。
	trialHealLast.Delete(uid)
	switch outcome {
	case trialHealNotApplicable:
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", detail)
	case trialHealFailed:
		writeOpenAIError(w, http.StatusBadGateway, "upstream_error", detail)
	default:
		log.Printf("panel: trial 手工补领 uid=%s result=%s", uid, outcome)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "uid": uid, "result": string(outcome), "message": detail,
		})
	}
}
