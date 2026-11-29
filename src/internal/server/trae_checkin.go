// trae_checkin.go Trae 域签到的执行器（供调度器注入 + 手动端点复用）。
//
// ── 为什么放在 server 层而不是 scheduler ────────────────────────────
//
// Trae 签到打的是 api.trae.cn（与 WorkBuddy 完全不同的上游），需要
// internal/trae 的契约与 auth 的 trae 凭据段。scheduler 包刻意不依赖
// internal/trae（见其 Config.TraeCheckin 注释：用函数注入解耦）。本函数
// 就是那个被注入的实现 —— 放在 server 层，因为 server 已经同时依赖 pool
// 与 auth，再加一个 trae 不引入新耦合方向。
//
// ── 与 CN 签到的差异 ────────────────────────────────────────────────
//
//   - CN 用 upstream.Client 的 token 链（refresh → daily-checkin → 余额）；
//     Trae 用 Cloud-IDE-JWT 头 + ug 端点（status → claim → ent_usage）。
//   - Trae 凭证不刷新（JWT 靠重新登录），故无"签到前预刷新"步骤。
//   - 逐账号失败**不喂池的连败计数**：Trae 上游抖动不该降权一个健康账号
//     （与主循环对传输层错误的口径一致）。这里只计数、不回写 pool 健康态。
package server

import (
	"context"
	"log"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/logfmt"
	"workbuddy2api/internal/pool"
	"workbuddy2api/internal/scheduler"
	"workbuddy2api/internal/trae"
)

// TraeCheckinAll 对池内全部 trae 账号执行一次签到，返回逐类计数。
//
// 计数口径对齐调度器的 runTally（见 scheduler.tallyFromCounts）：
//
//	ok      本次真正签到成功
//	already 上游判"今天已签到"（幂等成功，不是失败）
//	fail    真失败（网络/5xx/权限）
//	skipped 无凭据 / 禁用 / 凭据段坏（未参与）
//
// 冷却是刻意不做的：签到失败多为上游抖动，把失败喂进连败计数会误罚健康账号
// （2.24 修的 11133 同类教训）。真失效（401）由后续 chat 请求按 ErrSessionDead
// 正常处理，不必在签到路径上抢着禁用账号。
func TraeCheckinAll(ctx context.Context, p *pool.Pool) (ok, already, fail, skipped int) {
	if p == nil {
		return 0, 0, 0, 0
	}
	for _, st := range p.List() {
		if st.Realm != "trae" {
			continue // 只签 Trae 域；其余域各有自己的签到链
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
		oc := TraeCheckinOne(ctx, p, acct)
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

// TraeCheckinOne 对单个 trae 账号签到，返回调度器口径的 CheckinOutcome。
//
// 由 TraeCheckinAll（独立 8 点排程）与 CheckinAll（主「签到」动作内联 trae 账号）
// 共用 —— 两处必须同一套语义，否则"手动签 Trae"与"8 点排程签 Trae"行为漂移。
//
// 积分回写：仅当上游真的返回了可解析余额（CheckedCredits）时才写池，且带解冻
// （ReenableIfCredits）—— 与 WorkBuddy 签到同口径。**不回写失败计数**：trae 签到
// 失败多为上游抖动（9074 已内部重试），不该喂进连败/冷却而误罚账号。
func TraeCheckinOne(ctx context.Context, p *pool.Pool, acct *auth.Auth) scheduler.CheckinOutcome {
	oc := scheduler.CheckinOutcome{UID: acct.UID, Nickname: acct.Nickname}
	cred, credOK := trae.ParseCred(acct.TraeRaw())
	if !credOK {
		// 凭据段坏/缺失：跳过而非 fail。这不是"上游拒绝"，是我们本地没材料，
		// 计成失败会触发无意义的当日重试（重试也变不出凭据）。
		oc.Status, oc.Detail = scheduler.CheckinSkipped, "trae 凭据段不可用"
		log.Printf("[server] trae checkin %s: 凭据段不可用，跳过", logfmt.Label(acct.UID, acct.Nickname))
		return oc
	}

	res, err := trae.Checkin(ctx, cred)
	switch {
	case err != nil:
		oc.Status, oc.Detail = scheduler.CheckinFail, err.Error()
		log.Printf("[server] trae checkin %s: %v", logfmt.Label(acct.UID, acct.Nickname), err)
		return oc
	case res.AlreadyCheckedIn:
		oc.Status = scheduler.CheckinAlready
		log.Printf("[server] trae checkin %s: already checked in", logfmt.Label(acct.UID, acct.Nickname))
	case res.Skipped:
		// 签到活动未启用（免费号）：正常态，计 skipped 而非 fail。
		oc.Status, oc.Detail = scheduler.CheckinSkipped, "trae 签到活动未启用"
		log.Printf("[server] trae checkin %s: 签到活动未启用，跳过（非故障）", logfmt.Label(acct.UID, acct.Nickname))
	default:
		oc.Status = scheduler.CheckinOK
		log.Printf("[server] trae checkin %s: ok (credits=%d checked=%v)",
			logfmt.Label(acct.UID, acct.Nickname), res.Credits, res.CheckedCredits)
	}
	// 积分回写（仅解析成功时）+ 解冻。
	if res.CheckedCredits && p != nil {
		p.ReenableIfCredits(acct.UID, res.Credits)
		p.SetCredits(acct.UID, res.Credits)
		c := res.Credits
		oc.Credits = &c
	}
	return oc
}
