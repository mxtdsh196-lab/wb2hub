package server

// monkeycode_relogin.go —— 把“会话失效 → 自动重登换新 cookie”接到本域链路上。
//
// ================== 为什么之前永远修不好 ==================
// `Credential.CanRelogin()` 早就写好了（判 email+password 是否齐），
// `SolveCaptcha` / `PasswordLogin` / `Solve` 三块也都实现了 —— 但**没有任何
// 调用点**。于是“cookie 过期后自动换新会话”只存在于注释里：cookie 一死，
// 账号就进冷却，只能人工去浏览器重抓。
//
// 本文件把那条链接上：
//   session_dead → 判断是否写了客户端字节 → 用内存里的 email/password 重登
//   → 新 cookie 落盘 → 用新凭据重试一次。
//
// ================== 三条纪律 ==================
// ① **已写头就不重试**：流式响应一旦向客户端提交了字节，换号/重放只会
//    产生“两段拼接”的输出（trae 刚踩过同一个坑）。这种情况如实报错。
// ② **只重试一次**：新 cookie 仍 401 说明是账号级问题（被封/密码改了），
//    再重试只是白跑一遍 PoW。
// ③ **没存账号密码就别试**：`ErrReloginNoCredential` 是“永远不可能”，
//    每次失败都跑一遍 PoW 是纯浪费（50 个解 + 两次往返）。

import (
	"context"
	"errors"
	"log"
	"strings"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/monkeycode"
)

// mcTryRelogin 尝试用存着的 email/password 换一个新会话，并落盘。
//
// 返回换上新 cookie 的凭据；失败返回 nil（调用方按原错误继续处理）。
func (h *Handler) mcTryRelogin(ctx context.Context, acct *auth.Auth, cred monkeycode.Credential) *monkeycode.Credential {
	if !cred.CanRelogin() {
		// 明确的“不可能”：不打日志刷屏，也不重试。
		// 这条对用户是可行动的 —— 重新导入账号时把邮箱/密码一起填上即可。
		log.Printf("WARN: [monkeycode] session 失效且未存邮箱/密码，无法自动重登 uid=%s", shortUID(acct.UID))
		return nil
	}

	cli := &monkeycode.Client{}
	res, err := cli.ReloginWithTimeout(ctx, cred)
	if err != nil {
		if errors.Is(err, monkeycode.ErrReloginNoCredential) {
			log.Printf("WARN: [monkeycode] 重登材料不足 uid=%s", shortUID(acct.UID))
			return nil
		}
		log.Printf("WARN: [monkeycode] 自动重登失败 uid=%s: %v", shortUID(acct.UID), err)
		return nil
	}
	if res == nil || strings.TrimSpace(res.Credential.Cookie) == "" {
		log.Printf("WARN: [monkeycode] 重登返回空会话 uid=%s", shortUID(acct.UID))
		return nil
	}

	// 落盘：不写回的话，进程重启就又变回死 cookie，等于白干。
	raw, mErr := res.Credential.Marshal()
	if mErr != nil {
		log.Printf("WARN: [monkeycode] 新会话序列化失败 uid=%s: %v", shortUID(acct.UID), mErr)
		return nil
	}
	acct.SetMonkeycodeRaw(raw)
	if err := h.saveLoginCredential(acct, "monkeycode"); err != nil {
		// 落盘失败不等于不能用：新 cookie 已在内存生效，本次请求可以继续。
		// 但要说清楚 —— 下次重启会退回旧 cookie，所以这条必须是 WARN。
		log.Printf("WARN: [monkeycode] 新会话内存可用但落盘失败 uid=%s: %v", shortUID(acct.UID), err)
	}
	log.Printf("[monkeycode] 已自动重登并换新会话 uid=%s", shortUID(acct.UID))
	return &res.Credential
}
