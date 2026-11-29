package monkeycode

// relogin.go —— Cookie 失效时自动“重新登录”换新会话。
//
// ================== 为什么必须有这一层 ==================
// 本域认证是**浏览器 Cookie**（monkeycode_ai_session），服务端是 Redis session：
//   · 固定 TTL，**不滑动**（每次请求不会续命）
//   · **没有 refresh 端点**
// 所以 cookie 一过期，除了重新登录没有第二条路。
//
// 而“重新登录”被 captcha 拦住：线上 captcha_enabled=true，password-login 必须带
// captcha_token。这个 token 由一个 Cap.js proof-of-work 换：
//
//   POST /api/v1/public/captcha/challenge → {challenge:{c,s,d}, token}
//   POST /api/v1/public/captcha/redeem    → {token, solutions} → cap-token
//   POST /api/v1/users/password-login     → {email,password,captcha_token} → Set-Cookie
//
// 三块积木（SolveCaptcha / PasswordLogin / Solve）此前已经实现，但**从未被调用**——
// CanRelogin() 只有定义、零调用点，于是“cookie 过期后自动换新会话”这个能力
// 只存在于注释里。本文件把它们串起来，并接到失效链上。
//
// ================== 实现依据（不是猜的） ==================
// PoW 校验逻辑逐字取自 @cap.js/server 4.0.5 的 index.js：
//
//const challenges = Array.from({length: c}, () => {
//  i = i + 1;
//  return [ prng(`${token}${i}`,  s), prng(`${token}${i}d`, d) ];
//});
//const isValid = hashes.every(pair => pair?.[0].startsWith(pair[1]));
//
// 关键是**种子用 challenge 返回的 token**（不是客户端自选 salt），校验用前缀匹配。
// 这两点搞错就会永远 400 / invalid solutions。

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ReloginResult 一次重登的产物。
type ReloginResult struct {
	Credential Credential // 已换上新 Cookie 的凭据
	OldCookie  string     // 旧 Cookie（调用方据此判断是否真的换了）
}

// Relogin 用存着的 email/password 换一个**全新会话**。
//
// 返回的错误用 errors.Is 区分两类，调用方据此决定要不要重试：
//   - ErrReloginNoCredential：没存账号密码，**不可能**自动修复（不该重试）
//   - 其他：本次失败（网络/captcha/密码错），可以下轮再试
func (c *Client) Relogin(ctx context.Context, cred Credential) (*ReloginResult, error) {
	if !cred.CanRelogin() {
		return nil, ErrReloginNoCredential
	}
	base := cred.BaseOrDefault()

	// ① 取 captcha（含 PoW 求解）
	cap, err := c.SolveCaptcha(ctx, cred)
	if err != nil {
		return nil, fmt.Errorf("重新登录：取验证码失败: %w", err)
	}

	// ② 密码登录 → 新 Cookie
	cookie, err := c.PasswordLogin(ctx, base, cred.Email, cred.Password, cap)
	if err != nil {
		return nil, fmt.Errorf("重新登录：password-login 失败: %w", err)
	}
	if cookie == "" {
		return nil, fmt.Errorf("重新登录：登录成功但未拿到会话")
	}

	next := cred
	next.Cookie = cookie
	return &ReloginResult{Credential: next, OldCookie: cred.Cookie}, nil
}

// ErrReloginNoCredential 没有可用的账号密码 —— 自动重登不可能完成。
//
// 单独一个 sentinel：调用方要能区分“这次失败”和“永远不可能”，
// 后者不该被反复重试（每次都要跑一遍 PoW，纯浪费）。
var ErrReloginNoCredential = errors.New("monkeycode: 未存邮箱/密码，无法自动重新登录")

// IsSessionDead 判断一个错误是否属于“会话失效”（值得触发重登）。
func IsSessionDead(err error) bool {
	if err == nil {
		return false
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Kind == ErrSessionDead
	}
	return false
}

// reloginTimeout 单次重登的总预算。
//
// 为什么给 25 秒：PoW 本身 0.2~1 秒（50 个解），但两次 HTTP 往返 + 登录
// 在弱网下可能要十几秒。给足预算但它必须有上限 —— 否则一个卡死的
// 重登会把这个请求拖到客户端超时。
const reloginTimeout = 25 * time.Second

// ReloginWithTimeout 带预算的 Relogin，供调用方直接用。
func (c *Client) ReloginWithTimeout(ctx context.Context, cred Credential) (*ReloginResult, error) {
	ctx2, cancel := context.WithTimeout(ctx, reloginTimeout)
	defer cancel()
	return c.Relogin(ctx2, cred)
}
