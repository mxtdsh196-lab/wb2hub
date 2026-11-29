// qoder_refresh.go Qoder 凭据的对话路径自动续期（2.97）。
//
// ── 为什么必须补这一块 ──────────────────────────────────────
//
// 补之前，qoder 是四个域里**唯一**对话路径不做续期的：
//
//	WorkBuddy  handler.go:1213   NeedsRefresh → RefreshToken
//	trae       trae_handler.go   traeRefresh（2.96 加）
//	codearts   realm_handler.go  NeedsRefresh → Refresh
//	qoder      ——                （无）
//
// qoder 其实早就具备全部材料：`qoder.Refresh`（设备码刷新端点）、
// `Credential.Expired()`、`Credential.RefreshToken` 都有，只是**没人调用**
// —— `Expired()` 全项目零调用点，`qoder.Refresh` 只在签到路径
// （qoder_checkin.go:50 / :185）被用到。
//
// 后果：token 到期后只能硬撞上游 401，走 ErrSessionDead。虽然现在（2.97）
// 会正确分类并连续计数判死，但那是**事后处理**，账号已经白挨一次失败。
// 更糟的是中间态：签到窗口之间 token 悄悄过期，用户请求直接拿到 503。
//
// ── 为什么不直接用 cred.Expired(margin) ─────────────────────
//
// **不能**。`Credential.ExpiresAt` 目前是坏的：`login.go:196` 用
// `firstInt(doc, "expires_at", "expire_at", "expires_in")` 把上游的
// `expires_in=2026`（秒）当成绝对时间戳，`NormalizeExpire(2026)` 原样返回，
// 于是落盘的是 `expires_at: 2026`（见现有 6 个账号实测，全是 2026）。
//
// 用 `Expired()` 判 2026 → 恒为「已过期」→ 每个请求都去刷新 → 刷新本身
// 又会轮换 RT，等于自己制造反重放风暴（同 RefreshToken 单飞注释里的机理）。
//
// 所以这里**不信任该字段**，改用与 trae 同思路的保守判据：
//
//	① 有 refresh_token 才续（没有就只能等人工重登）
//	② ExpiresAt 落在一个"合理区间"才按时间续（见 qoderExpiryUsable）
//	③ 否则不预测，等上游真 401 再走 reactive 路径（qoderChat 里已有一处
//	   401 后刷新重试，见 qoder_handler.go）
//
// 判据 ② 的合理性检查是这次修复的核心：**不能因为字段脏就全盘弃用**，
// 也不能盲信 —— 先判断它是不是可信的 Unix 秒（> 2020-01-01），再判断是否
// 临近过期。等 login.go 的字段 bug 修好后，这里会自动开始按时间续期，
// 不需要再改本文件。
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
	"workbuddy2api/internal/qoder"
)

// qoderRefreshMargin token 到期前多久开始续期。
//
// 取 10 分钟（比 trae 的 5 分钟更宽）：qoder 的签到窗口是每天两次，
// 如果只在签到前续，中间有近 12 小时的空窗；给对话路径留足余量能覆盖
// 「刚好在两次签到之间到期」的情况，又不至于每几分钟就刷一次。
//
// 反重放约束下，"刷得勤"本身是风险 —— 每次 refresh 都轮换 RT，所以这个
// 余量不能太小（太小会频繁触发），也不能太大（太大会在 token 还很久时
// 白刷一次、平白消费一条 RT）。
const qoderRefreshMargin = 10 * time.Minute

// qoderExpiryFloor / Ceiling 可信 ExpiresAt 的区间：2020-01-01 ~ 2100-01-01 UTC。
//
// 用来识别「脏值」。现有账号落盘的 `expires_at: 2026` 是**年份数字**
// （login.go 把上游 `expires_in=2026` 秒当成绝对时间戳，NormalizeExpire
// 原样返回），它比下界小三个数量级，一眼可辨。
//
// 真实 Unix 秒（如 1792158056 ≈ 2026-10）稳稳落在区间内。
//
// 为什么要有上界：只判下界会把"远期合法时间戳"和"脏值"混为一谈，而上界
// 能挡住 `9999999999` 这类明显是占位符的值 —— 那种值会让 NeedsRefresh
// 永假，token 真过期了也不刷。
const (
	qoderExpiryFloor   int64 = 1577836800 // 2020-01-01T00:00:00Z
	qoderExpiryCeiling int64 = 4102444800 // 2100-01-01T00:00:00Z
)

// qoderExpiryUsable 判断 Credential.ExpiresAt 是否是可信的绝对 Unix 秒。
//
// 返回 false 时调用方**不该**据此判过期（否则脏值会让每个请求都去刷新）。
// 这是对 login.go 字段 bug 的防御，而不是对它的认可 —— bug 修好后本函数
// 依然返回 true，行为自动转为正常的按时间续期。
func qoderExpiryUsable(exp int64) bool {
	return exp >= qoderExpiryFloor && exp < qoderExpiryCeiling
}

// qoderNeedsRefresh 判断是否该在对话前主动续期。
//
// 返回 false 的每一种情况都是**故意不续**：
//   - 无 refresh_token：没有可换的材料，只能等人工重登（旧凭证）；
//   - ExpiresAt 不可信（脏值/为 0）：不预测，等真 401 再 reactive 刷新；
//   - 离到期还早。
func qoderNeedsRefresh(cred qoder.Credential, now time.Time) bool {
	if strings.TrimSpace(cred.RefreshToken) == "" {
		return false
	}
	if !qoderExpiryUsable(cred.ExpiresAt) {
		return false
	}
	return now.Unix() >= cred.ExpiresAt-int64(qoderRefreshMargin.Seconds())
}

// qoderRefreshLocks 每个 UID 一把锁，防止并发续期。
//
// ★ 与 upstream.RefreshToken 的单飞是**两层不同的保护**，都要有：
//
//   - upstream 那层保护 WorkBuddy 的 refresh 端点（按 UID 单飞 + 结果复用）；
//   - 这层保护 qoder 的 deviceToken/refresh 端点，机理完全相同：
//     上游会轮换 refresh_token，两个并发请求同时拿 R1 去换，第一个拿到 R2、
//     R1 立即失效，第二个用 R1 必然被拒 —— 而且可能连 R2 一起作废。
//
// 用 sync.Map 而非全局锁：池里可能有几十个 qoder 号，不同账号的续期
// 必须互不阻塞，否则全量保活会退化成串行。
var qoderRefreshLocks sync.Map // map[string]*sync.Mutex

func qoderLockFor(uid string) *sync.Mutex {
	v, _ := qoderRefreshLocks.LoadOrStore(uid, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// qoderRefreshShared是 qoderRefreshCred的**包级**版本，供没有 Handler的
//路径（如自动签到 QoderCheckinOne）复用同一套单飞语义。
//
//★3.32为什么必须有它：签到原来直接裸调 qoder.Refresh，绕过了 per-UID锁。
// qoder的 refresh token是**一次性轮换**的——换一次旧 RT立刻作废。签到任务
//与对话请求并发时，两个 goroutine会拿同一个旧 RT去换：第一个成功拿到新 RT，
//第二个必然失败，而且这次失败会让账号滑向「AT过期 + RT已废、只能重登」。
//对话路径早有单飞锁，签到却没有——这是同一个 bug的两份实现。
//
//返回 ok而非只看 err：落盘失败时 ok仍为 true（新 token内存可用），
//只有 err用于告警。按 err判断会白丢一次已到手的续期成果（3.08的教训）。
func qoderRefreshShared(ctx context.Context, acct *auth.Auth, cur qoder.Credential) (qoder.Credential, bool, error) {
	if acct == nil {
		return cur, false, fmt.Errorf("nil account")
	}
	if strings.TrimSpace(cur.RefreshToken) == "" {
		return cur, false, fmt.Errorf("no refresh_token (re-login required)")
	}
	lock := qoderLockFor(acct.UID)
	lock.Lock()
	defer lock.Unlock()
	//双重检查：等锁期间可能已被别的请求续过。不做这步的话，N个等待者会
	//依次拿同一个旧 RT去换，第2个开始全失败。
	if latest, ok := qoderCredOf(acct); ok && latest.AccessToken != cur.AccessToken {
		if !qoderExpiryUsable(latest.ExpiresAt) || time.Now().Unix() < latest.ExpiresAt {
			return latest, true, nil
		}
		cur = latest
	}
	next, err := qoder.Refresh(ctx, qoder.ShortHTTPClient(), cur)
	if err != nil {
		return cur, false, err
	}
	if next == nil {
		return cur, false, fmt.Errorf("refresh returned nil credential")
	}
	raw, mErr := next.Marshal()
	if mErr != nil {
		qoderSessionCache.Invalidate(acct.UID)
		return *next, true, fmt.Errorf("marshal refreshed credential: %w", mErr)
	}
	acct.SetQoderRaw(raw)
	if sErr := acct.SaveAtomic(); sErr != nil {
		qoderSessionCache.Invalidate(acct.UID)
		return *next, true, fmt.Errorf("save refreshed credential: %w", sErr)
	}
	qoderSessionCache.Invalidate(acct.UID)
	return *next, true, nil
}

// qoderRefreshCred用 RefreshToken换新凭据，并把新凭据落盘 +更新内存对象。
//
// 返回值语义（★ 3.08 修正，此前是三态混在 error 里，调用方无法区分）：
//
//	ok=true, err=nil              → 刷新成功且已落盘。用返回的凭据。
//	ok=true, err!=nil             → **刷新成功但落盘失败**。返回的凭据**可用**
//	                                （内存与上游都认），只是重启后会退回旧 RT。
//	                                err 仅用于日志/告警，调用方必须照常使用返回值。
//	ok=false, err!=nil            → 刷新本身失败。返回的 cur 是原值，可继续试。
//
// 为什么必须加 ok 出参（原实现的真缺陷）：
//
//	原来落盘失败时返回 `(*next, err)` —— 新 token 在 next 里有效，但 err 非空。
//	而两处调用方都写成 `if rerr == nil { 用 next }`，于是：
//	  - next 被丢弃（明明可用）；
//	  - 继续用**刚被 401 拒过**的旧凭证重试，必然再失败一次。
//	这与本函数自己的注释「内存里已是新 token（本次请求能过）」直接矛盾。
//	qoder 的 access token 寿命只有约 33 分钟（实测），所以这条路径撞上的概率
//	并不低 —— 磁盘抖动一次就等于白丢一次续期成果。
func (h *Handler) qoderRefreshCred(ctx context.Context, acct *auth.Auth, cur qoder.Credential) (qoder.Credential, bool, error) {
	// ★3.32：实现已下沉到包级 qoderRefreshShared，这里只做委托。
	//签到路径（QoderCheckinOne）没有 Handler，但它必须用**同一把锁**——
	//否则两条路径并发时各拿一个旧 RT去换，一次性轮换下必然有一个白换、
	//并把账号推向「AT过期 + RT已废」。所以不复制实现，只共享入口。
	return qoderRefreshShared(ctx, acct, cur)
}

// ensureQoderCredential 对话前确保凭据可用：临近到期则续期。
//
// 返回**可用的凭据**。续期失败不阻断 —— 回落旧凭据让上游自己判
// （可能只是网络抖动，旧 token 其实还没过期）。这与 trae 同一哲学：
// 预测性续期只是"提前补票"，不是硬门槛。
//
// ★ 3.08：按 ok 而不是 err 判断。落盘失败时 ok 仍为 true（新 token 可用），
// 只有 err 仅用于告警。原实现按 err==nil 判断 → 白丢已到手的新 token，
// 继续拿刚过期的旧 token 去撞上游。
func (h *Handler) ensureQoderCredential(ctx context.Context, acct *auth.Auth, cred qoder.Credential) qoder.Credential {
	if !qoderNeedsRefresh(cred, time.Now()) {
		return cred
	}
	next, ok, err := h.qoderRefreshCred(ctx, acct, cred)
	if err != nil {
		// 只记日志，不改变本次请求的可选性。
		// ok=true 表示「刷新成功、只是没落盘」——此时 next 完全可用，必须用。
		if ok {
			log.Printf("WARN: [server] qoder proactive refresh ok but %v acct=%s（用内存新 token 继续）",
				err, logfmt.Label(acct.UID, acct.Nickname))
			return next
		}
		log.Printf("WARN: [server] qoder proactive refresh failed acct=%s: %v (falling back to current token)",
			logfmt.Label(acct.UID, acct.Nickname), err)
		return cred
	}
	return next
}
