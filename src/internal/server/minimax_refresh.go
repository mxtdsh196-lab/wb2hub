// minimax_refresh.go MiniMax 域凭据解析 + 对话前主动续期（单飞）。
//
// ── 为什么必须单飞（与 qoder 同构，机理完全相同）───────────────────────
//
// MiniMax 的 refresh_token **会轮换**：每次刷新返回新的 mmort_，旧的立即作废
// （2026-11-25 实测）。两个 goroutine 同时拿同一个旧 RT 去换：
//
//	第一个成功 → 拿到 RT2，RT1 失效
//	第二个用 RT1 → 必然被拒，而且可能连 RT2 一起作废
//
// 结果是把一个健康账号推进「access 过期 + RT 已废、只能人工重登」的死局。
// 所以同一账号的刷新**必须串行**，且刷完要双重检查（等锁期间别人可能已经刷过）。
//
// ── 为什么锁要用 sync.Map 而不是一把全局锁 ─────────────────────────────
//
// 池里可能有多个 MiniMax 号；不同账号的续期必须互不阻塞，否则全量保活会退化成
// 串行（一个号刷新超时就拖住所有号）。
package server

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/logfmt"
	"workbuddy2api/internal/minimax"
)

// minimaxRefreshMargin access_token 到期前多久开始续期。
//
// MiniMax 的 access_token 只有 **12 小时**（expires_in=43200）。取 5 分钟余量：
// 太小会在临界点撞 401、太大则白白消费一条 RT（RT 是一次性的，每次刷新都是
// 一次不可逆的链式推进，不能刷得勤）。
const minimaxRefreshMargin = 5 * time.Minute

// minimaxRefreshLocks 每个 UID 一把锁，防止并发续期把 RT 链打废。
var minimaxRefreshLocks sync.Map // map[string]*sync.Mutex

func minimaxLockFor(uid string) *sync.Mutex {
	v, _ := minimaxRefreshLocks.LoadOrStore(uid, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// minimaxCredOf 从账号的 minimax 凭据段解析出请求所需快照。
//
// 解析失败（段缺失/坏 JSON/无 token）返回 ok=false —— 调用方据此返回
// ErrSessionDead 让主循环冷却换号，而不是拿零值凭证去打必然 401 的请求。
func minimaxCredOf(acct *auth.Auth) (minimax.Credential, bool) {
	if acct == nil {
		return minimax.Credential{}, false
	}
	return minimax.ParseCredential(acct.MinimaxRaw())
}

// minimaxNeedsRefresh 判断是否该在对话前主动续期。
//
// 三种情况**故意不续**：
//   - 无 refresh_token：没有可换的材料，只能等人工重登；
//   - ExpiresAt 未知（<=0）：不预测，等上游真 401 再走 reactive 路径；
//   - 离到期还早。
func minimaxNeedsRefresh(c minimax.Credential, now time.Time) bool {
	if strings.TrimSpace(c.RefreshToken) == "" {
		return false
	}
	if c.ExpiresAt <= 0 {
		return false
	}
	return now.Add(minimaxRefreshMargin).Unix() >= c.ExpiresAt
}

// minimaxRefreshShared 刷新凭据并落盘 + 更新内存对象。
//
// 返回值语义（与 qoderRefreshShared 完全一致，调用方按 ok 判断而不是 err）：
//
//	ok=true, err=nil   → 刷新成功且已落盘。
//	ok=true, err!=nil  → **刷新成功但落盘失败**：新 token 内存与上游都认，必须用；
//	                     err 仅用于告警（重启后会退回旧 RT）。
//	ok=false, err!=nil → 刷新失败，返回的 cur 是原值，可继续试。
func minimaxRefreshShared(ctx context.Context, acct *auth.Auth, cur minimax.Credential) (minimax.Credential, bool, error) {
	if acct == nil {
		return cur, false, fmt.Errorf("nil account")
	}
	if strings.TrimSpace(cur.RefreshToken) == "" {
		return cur, false, fmt.Errorf("no refresh_token (re-login required)")
	}
	lock := minimaxLockFor(acct.UID)
	lock.Lock()
	defer lock.Unlock()

	// 双重检查：等锁期间可能已被别的请求续过。
	// 不做这步的话，N 个等待者会依次拿同一个旧 RT 去换，从第 2 个开始全失败。
	if latest, ok := minimaxCredOf(acct); ok && latest.AccessToken != cur.AccessToken {
		if latest.ExpiresAt <= 0 || time.Now().Unix() < latest.ExpiresAt {
			return latest, true, nil
		}
		cur = latest
	}

	g, err := minimax.RefreshToken(ctx, minimax.ShortHTTPClient(), cur.Realm, cur.RefreshToken)
	if err != nil {
		return cur, false, err
	}
	next := cur
	next.Apply(g)
	raw, mErr := next.Marshal()
	if mErr != nil {
		return next, true, fmt.Errorf("marshal refreshed credential: %w", mErr)
	}
	acct.SetMinimaxRaw(raw)
	if sErr := acct.SaveAtomic(); sErr != nil {
		return next, true, fmt.Errorf("save refreshed credential: %w", sErr)
	}
	return next, true, nil
}

// ensureMinimaxCredential 对话前确保凭据可用：临近到期则续期。
//
// 续期失败不阻断 —— 回落旧凭据让上游自己判（可能只是网络抖动，旧 token 其实
// 还没过期）。这与 qoder/trae 同一哲学：预测性续期只是"提前补票"，不是硬门槛。
func (h *Handler) ensureMinimaxCredential(ctx context.Context, acct *auth.Auth, cred minimax.Credential) minimax.Credential {
	if !minimaxNeedsRefresh(cred, time.Now()) {
		return cred
	}
	next, ok, err := minimaxRefreshShared(ctx, acct, cred)
	if err != nil {
		if ok {
			// 刷新成功、只是没落盘：新 token 完全可用，必须用。
			log.Printf("WARN: [minimax] proactive refresh ok but %v acct=%s（用内存新 token 继续）",
				err, logfmt.Label(acct.UID, acct.Nickname))
			return next
		}
		log.Printf("WARN: [minimax] proactive refresh failed acct=%s: %v (falling back to current token)",
			logfmt.Label(acct.UID, acct.Nickname), err)
		return cred
	}
	return next
}
