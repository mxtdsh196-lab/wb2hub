// trae_refresh.go Trae access JWT 的自动续期（2.96）。
//
// ── 为什么需要它 ─────────────────────────────────────────────
//
// Trae 的 access JWT 有**硬过期**。过期后上游返回：
//
//	HTTP 401 + {"code":1001,"message":"We're sorry, but we are not able to authenticate you..."}
//
// 而 2.95 及以前，登录回调虽然**拿到了** RefreshToken 与 ExpiresAt，却只把
// JWT 写进了 trae 凭证段，把另外两个扔了。于是：
//
//	JWT 到期 → 必然 401 → 网关既不知道到期时间、也没有续期凭证
//	→ 只能人工重新登录
//
// 实测症状（这也是最难排查的地方）：账号 credits 还剩 5121、
// consecutive_fails=0、不冷却不停用，**last_success 却停在四天前**。
// 从面板上看它完全健康，实际早已报废。
//
// ── 两个续期时机，缺一不可 ───────────────────────────────────
//
//  1. **提前续期**（proactive）：请求前检查 ExpiresAt，接近到期就换新。
//     好处是用户完全无感，不会看到一次 401。
//  2. **失败后重试**（reactive）：真的收到 401 + 1001 时，用 RefreshToken
//     再换一次并重放请求。兜住「提前续期没赶上」的窗口
//     （比如进程刚启动、或 ExpiresAt 缺失的旧凭证）。
//
// 只有 (1) 会漏掉时钟偏差/进程重启；(2) 会漏掉无 refresh 的旧凭证。
// 两个都做才闭合。
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/trae"
)

// traeRefreshMargin access 到期前多久开始续期。
//
// 5 分钟的依据：一次 chat 请求（含流式）正常几秒到几十秒，
// 但长上下文/大输出可能跑几分钟。留 5 分钟余量可覆盖绝大多数请求，
// 又不至于频繁续期（Trae 的 access 通常按小时计）。
const traeRefreshMargin = 5 * time.Minute

// traeRefreshLocks 每个 UID 一把锁，防止并发续期。
//
// ★ 为什么必须锁：Exchange 会**轮换 RefreshToken**（注释里写明
// "会轮换 refreshToken"）。若两个并发请求同时发现过期、同时去换：
//   - 第一个用 R1 换到 R2，R1 立即失效；
//   - 第二个拿 R1 去换 → 上游拒绝 → 这个账号在内存里变成「refresh 无效」，
//     而实际上 R2 是好的。
//
// 所以按 UID 串行化：同一账号同一时刻只有一次续期在飞，其他等它的结果。
// 用 sync.Map 而非全局锁：不同账号的续期互不阻塞（池里可能有几十个 trae 号）。
var traeRefreshLocks sync.Map // map[string]*sync.Mutex

func traeLockFor(uid string) *sync.Mutex {
	v, _ := traeRefreshLocks.LoadOrStore(uid, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// traeNeedsRefresh 判断是否该提前续期。
//
// 返回 false 的三种情况都是**故意不续**：
//   - 没有 RefreshToken：旧凭证（2.96 之前登录），无凭证可换，只能等人工重登；
//   - ExpiresAt == 0：不知道何时到期。编一个时刻会导致过早或过晚续期，
//     不如等真的 401 再走 reactive 路径；
//   - 还没到期。
func traeNeedsRefresh(cred trae.Cred, now time.Time) bool {
	if strings.TrimSpace(cred.RefreshToken) == "" {
		return false
	}
	if cred.ExpiresAt <= 0 {
		return false
	}
	return now.Unix() >= cred.ExpiresAt-int64(traeRefreshMargin.Seconds())
}

// traeRefresh 用 RefreshToken 换新 access，并把新凭证落盘 + 更新内存对象。
//
// 失败时**不改写任何数据**（对齐 trae.Exchange 的契约：由调用方决定是否
// 保留旧凭证重试）。返回的 error 只用于日志，调用方通常降级为「继续用旧 JWT
// 试一次」—— 因为可能只是网络抖动，旧 JWT 其实还没过期。
func (h *Handler) traeRefresh(ctx context.Context, acct *auth.Auth, cur trae.Cred) (trae.Cred, error) {
	if strings.TrimSpace(cur.RefreshToken) == "" {
		return cur, fmt.Errorf("no refresh_token (credential predates 2.96, re-login required)")
	}
	lock := traeLockFor(cur.UID)
	lock.Lock()
	defer lock.Unlock()

	// ★ 双重检查：等锁期间可能已被别的请求续过。
	// 这里给 acct 加读锁重新解析一次，拿到最新凭证。
	// 不做这一步的话，N 个等待者会依次用同一个旧 RefreshToken 去换，
	// 第 2 个开始就全失败（R1 已被第 1 个换掉）。
	if latest, ok := traeCredOf(acct); ok {
		if latest.JWT != cur.JWT {
			// 别人已经换过了，直接用；顺带确认它还没到期。
			if latest.ExpiresAt <= 0 || time.Now().Unix() < latest.ExpiresAt {
				return latest, nil
			}
		}
		cur = latest
	}

	ex, err := trae.Exchange(ctx, cur.RefreshToken)
	if err != nil {
		return cur, fmt.Errorf("exchange: %w", err)
	}
	if strings.TrimSpace(ex.AccessToken) == "" {
		return cur, fmt.Errorf("exchange returned empty access token")
	}
	// 上游若不轮换 refresh（返回空），沿用旧的 —— 这是合法情况，不是错误。
	nextRefresh := ex.RefreshToken
	if strings.TrimSpace(nextRefresh) == "" {
		nextRefresh = cur.RefreshToken
	}
	next := trae.Cred{
		JWT:          ex.AccessToken,
		UID:          cur.UID,
		MachineID:    cur.MachineID,
		DeviceID:     cur.DeviceID,
		RefreshToken: nextRefresh,
		ExpiresAt:    ex.ExpiresAt,
	}
	// 落盘 + 更新内存里的 acct，让后续请求直接拿到新 JWT。
	// 落盘失败不阻止本次使用（新 JWT 在内存里是有效的），但要打日志 ——
	// 否则重启后会退回旧 JWT 再次失效，而用户不知道发生过什么。
	if err := h.persistTraeCred(acct, next); err != nil {
		log.Printf("WARN: [trae] refresh ok but persist failed uid=%s: %v", shortUID(cur.UID), err)
	}
	log.Printf("[trae] access refreshed uid=%s expires_at=%d", shortUID(cur.UID), next.ExpiresAt)
	return next, nil
}

// persistTraeCred 把续期后的凭证写回 trae 段并同步内存对象。
//
// 只改 trae 段的 6 个字段，**不碰** auth.Auth 上的其它状态（昵称、积分、
// 冷却、realm 等）—— 那些由别处维护，这里重新 marshal 整个 Auth 会把
// 并发改动的字段覆盖掉。
func (h *Handler) persistTraeCred(acct *auth.Auth, c trae.Cred) error {
	raw, err := json.Marshal(map[string]any{
		"jwt":           c.JWT,
		"uid":           c.UID,
		"machine_id":    c.MachineID,
		"device_id":     c.DeviceID,
		"refresh_token": c.RefreshToken,
		"expires_at":    c.ExpiresAt,
	})
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	acct.SetTraeRaw(raw)
	// AccessToken/ExpiresAt 也要同步：其它路径（如凭证导出、面板展示）
	// 读的是 Auth 顶层字段，只更新 trae 段会让两处不一致。
	acct.AccessToken = c.JWT
	acct.RefreshToken = c.RefreshToken
	acct.ExpiresAt = c.ExpiresAt
	return acct.SaveAtomic()
}

// oneLine 把上游 body 压成单行并截断，用于日志（2.97）。
//
// 为什么需要：上游 4xx 的 body 常是 HTML 错误页或带 \r\n 的 JSON，直接 %q 打进
// 日志会变成一整段转义串，既难读又会把一行日志撑成几百字符、挤掉后续条目。
// 日志只需要「大概是什么错误」，完整原文仍在 lastErr / 客户端错误体里。
//
// 截断按**字符**而非字节切，避免把多字节汉字切成半个（日志里出现乱码）。
func oneLine(s string, max int) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.Join(strings.Fields(s), " ")
	if max <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// shortUID 取 UID 前 8 位用于日志（完整 UID 是账号标识，日志里不必全量）。
func shortUID(uid string) string {
	if len(uid) > 8 {
		return uid[:8]
	}
	return uid
}