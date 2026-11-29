// trae_login.go Trae 登录向导：start（出 URL）→ 回调服务器收 code → poll 取结果。
//
// ── 与 cn/global 登录流程的差异（为什么不能直接复用 adminLoginStart）────
//
//	cn/global：POST 上游 /state 拿 authUrl → 用户浏览器授权 → 我们轮询上游
//	           /token 拿凭证。**回调由上游托管**，我们只轮询。
//	Trae    ：我们自己**起一个本地 HTTP 服务器**（127.0.0.1:18080）接收浏览器
//	           回调，回调里直接带凭证；再由我们在服务端完成 ExchangeToken。
//
// 因此 Trae 侧多了一个「回调服务器」组件，且必须**单飞**（端口独占）——
// 与 codearts 的回调同性质，不能像 cn/global 那样允许多个流程并存。
//
// ── 为什么回调端口固定 18080 ─────────────────────────────────────────
//
// 登录 URL 里的 auth_callback_url 会被 Trae 原样使用；端口写进 URL 后中途改不了。
// 固定值也便于用户排查（"浏览器跳回 18080 失败"是个可检索的症状）。
// 已被占用时明确报错，不静默换端口（换了 URL 就对不上）。
package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/trae"
)

const (
	// traeCallbackPort Trae 登录回调端口（写进 login_url，不能中途改）。
	traeCallbackPort = 18080
	// traeCallbackPath 回调路径。
	traeCallbackPath = "/authorize"
	// traeLoginTTL 登录流程有效期（超时后 pending 作废，避免长期悬挂）。
	traeLoginTTL = 10 * time.Minute
)

// traeLoginSession 一次 Trae 登录的进程内状态。
type traeLoginSession struct {
	state     string // pending / success / failed / canceled
	loginURL  string
	machineID string
	deviceID  string
	created   time.Time

	// success 时填
	uid      string
	nickname string
	// failed 时填
	errMsg string
}

// traeLoginState 登录向导的进程内状态（单飞：同时只允许一个 Trae 登录流程）。
var traeLoginState struct {
	mu      sync.Mutex
	current *traeLoginSession
	// srv 回调服务器（流程结束即关，释放端口）。
	srv *http.Server
}

// randomHex 生成长度 n 字节的随机 hex（2n 字符）。
func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// adminTraeLoginStart POST /admin/login/trae/start：起回调服务器 + 返回 login_url。
//
// 单飞：已有进行中的流程时先取消它（用户重开一次登录是正常操作，
// 不该被"上一个还没结束"挡住；但端口必须先释放）。
func (h *Handler) adminTraeLoginStart(w http.ResponseWriter, r *http.Request) {
	// 先停掉上一个流程（含其回调服务器），确保端口可用。
	h.stopTraeLogin()

	// ★ deviceID 必须是 **16 位十进制**（NewDeviceID），绝不能用 hex/uuid：
	// 用 GUID/UUID 形态会触发风控，claim 恒回 9074。详见 NewDeviceID 注释。
	machineID, err := randomHex(16)
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "rand_failed", err.Error())
		return
	}
	deviceID, err := trae.NewDeviceID()
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "rand_failed", err.Error())
		return
	}
	callbackURL := fmt.Sprintf("http://127.0.0.1:%d%s", traeCallbackPort, traeCallbackPath)
	loginURL := trae.BuildLoginURL(machineID, deviceID, callbackURL)

	sess := &traeLoginSession{
		state:     "pending",
		loginURL:  loginURL,
		machineID: machineID,
		deviceID:  deviceID,
		created:   time.Now(),
	}

	// 起回调服务器：端口独占，失败则整个流程失败（URL 里的 callback 已写死）。
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", traeCallbackPort))
	if err != nil {
		writeOpenAIError(w, http.StatusConflict, "callback_port_busy",
			fmt.Sprintf("回调端口 %d 被占用：%v（请关闭占用该端口的程序后重试）", traeCallbackPort, err))
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc(traeCallbackPath, func(w2 http.ResponseWriter, r2 *http.Request) {
		h.handleTraeCallback(w2, r2, sess, machineID, deviceID)
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		// 忽略 Serve 的返回错误：正常关停会返回 ErrServerClosed。
		_ = srv.Serve(ln)
	}()

	traeLoginState.mu.Lock()
	traeLoginState.current = sess
	traeLoginState.srv = srv
	traeLoginState.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"login_url":    loginURL,
		"callback_url": callbackURL,
		"expires_in":   int(traeLoginTTL.Seconds()),
	})
}

// handleTraeCallback 浏览器回调落点：解析凭证 → 换 token → 落盘 → 标记成功。
//
// 这个 handler 跑在**独立回调服务器**上（不是主 mux），所以：
//   - 不能依赖主 mux 的鉴权中间件（浏览器不会带 Authorization）；
//   - 但流程状态由 sess 指针直接持有，不需要额外鉴权（只有本次登录的 state 能对上）。
func (h *Handler) handleTraeCallback(w http.ResponseWriter, r *http.Request, sess *traeLoginSession,
	machineID, deviceID string) {

	// 只认本次流程的登录（sess 由 start 时创建并独占）。
	info, err := trae.ParseCallback(r.URL.String())
	if err != nil {
		sess.state, sess.errMsg = "failed", "解析回调失败: "+err.Error()
		writeTraeBrowserPage(w, false, "登录回调解析失败", err.Error())
		return
	}
	if info.RefreshToken == "" && info.AccessToken == "" {
		sess.state, sess.errMsg = "failed", "回调未携带任何凭证"
		writeTraeBrowserPage(w, false, "回调缺少凭证", "请重新登录")
		return
	}

	// 换 access token（有 refreshToken 时）。
	access := info.AccessToken
	refresh := info.RefreshToken
	expires := info.ExpiresAt
	if refresh != "" {
		ex, exErr := trae.Exchange(r.Context(), refresh)
		if exErr != nil {
			sess.state, sess.errMsg = "failed", "ExchangeToken 失败: "+exErr.Error()
			writeTraeBrowserPage(w, false, "换取令牌失败", exErr.Error())
			return
		}
		access, refresh, expires = ex.AccessToken, ex.RefreshToken, ex.ExpiresAt
	}

	cred := trae.Cred{JWT: access, UID: info.UID, MachineID: machineID, DeviceID: deviceID}

	// 补全 uid/nickname（失败不阻断：以回调里的值兜底）。
	uid, nick := info.UID, info.Nickname
	if ui, uiErr := trae.GetUserInfo(r.Context(), cred); uiErr == nil && ui != nil {
		if ui.UID != "" {
			uid = ui.UID
		}
		if ui.Nickname != "" {
			nick = ui.Nickname
		}
	}
	if uid == "" {
		sess.state, sess.errMsg = "failed", "无法确定账号 UID（回调与 GetUserInfo 均为空）"
		writeTraeBrowserPage(w, false, "缺少账号标识", "请重新登录")
		return
	}

	// 落盘：realm=trae + trae 凭据段。
	if err := h.saveTraeCredential(uid, nick, access, refresh, expires, machineID, deviceID); err != nil {
		sess.state, sess.errMsg = "failed", "落盘失败: "+err.Error()
		writeTraeBrowserPage(w, false, "保存凭证失败", err.Error())
		return
	}

	sess.state, sess.uid, sess.nickname = "success", uid, nick
	writeTraeBrowserPage(w, true, "登录成功", "可以关闭此页面，回到 WB2Hub·Trae 继续。")
}

// saveTraeCredential 把 Trae 凭证写入 auths 目录并立即进池。
func (h *Handler) saveTraeCredential(uid, nickname, access, refresh string, expires int64,
	machineID, deviceID string) error {

	dir := h.cfg.AuthDir
	if dir == "" {
		return fmt.Errorf("auth_dir not configured")
	}
	cred := &auth.Auth{
		UID:          uid,
		Nickname:     nickname,
		AccessToken:  access,
		RefreshToken: refresh,
		ExpiresAt:    expires,
		Domain:       "trae.cn",
	}
	// realm 与凭据段成对设置 —— realmLocked() 依赖二者之一即可判 trae，
	// 但两个都写才能保证"落盘 → 重启 → 仍判 trae"。
	cred.SetRealmForLogin("trae")
	// ★ 2.96：refresh_token / expires_at 必须一并落盘。
	//
	// 早期版本这里只写了 jwt/uid/machine_id/device_id，把登录时**已经拿到**的
	// RefreshToken 和 ExpiresAt 丢掉了 —— 于是 JWT 一到期（Trae 的 access 有
	// 硬过期），账号必然 401 + code=1001，而网关既不知道它何时到期、也没有
	// 续期凭证，只能等人工重新登录。
	//
	// 实测后果（2.95 及以前）：账号 credits 还有 5121、consecutive_fails=0、
	// 不冷却不停用，但 last_success 停在四天前 —— 从面板上完全看不出它已经废了。
	// 三个 trae 账号先后进入这个状态。
	raw, jErr := json.Marshal(map[string]any{
		"jwt":           access,
		"uid":           uid,
		"machine_id":    machineID,
		"device_id":     deviceID,
		"refresh_token": refresh,
		"expires_at":    expires,
	})
	if jErr != nil {
		return fmt.Errorf("marshal trae credential: %w", jErr)
	}
	cred.SetTraeRaw(raw)

	if err := h.saveLoginCredential(cred, "trae"); err != nil {
		return err
	}
	return nil
}

// adminTraeLoginPoll GET /admin/login/trae/poll：查登录结果。
func (h *Handler) adminTraeLoginPoll(w http.ResponseWriter, r *http.Request) {
	traeLoginState.mu.Lock()
	sess := traeLoginState.current
	traeLoginState.mu.Unlock()

	if sess == nil {
		writeJSON(w, http.StatusOK, map[string]any{"state": "none",
			"message": "尚未发起登录"})
		return
	}
	if time.Since(sess.created) > traeLoginTTL && sess.state == "pending" {
		sess.state, sess.errMsg = "failed", "登录超时（超过 10 分钟未完成）"
		h.stopTraeLogin()
	}

	out := map[string]any{"state": sess.state, "login_url": sess.loginURL}
	if sess.state == "success" {
		out["uid"] = sess.uid
		out["nickname"] = sess.nickname
		// 成功即收工：关掉回调服务器释放端口。
		h.stopTraeLogin()
	}
	if sess.errMsg != "" {
		out["error"] = sess.errMsg
	}
	writeJSON(w, http.StatusOK, out)
}

// adminTraeLoginCancel POST /admin/login/trae/cancel：取消当前流程。
func (h *Handler) adminTraeLoginCancel(w http.ResponseWriter, r *http.Request) {
	traeLoginState.mu.Lock()
	sess := traeLoginState.current
	traeLoginState.mu.Unlock()
	if sess != nil && sess.state == "pending" {
		sess.state = "canceled"
	}
	h.stopTraeLogin()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// stopTraeLogin 关掉回调服务器并清空当前流程（幂等）。
//
// **必须关服务器**：端口独占，不关的话下一次 start 会报"端口被占用"，
// 用户表现为"点了登录没反应"（实为上一轮的服务器还挂着）。
func (h *Handler) stopTraeLogin() {
	traeLoginState.mu.Lock()
	srv := traeLoginState.srv
	traeLoginState.srv = nil
	traeLoginState.mu.Unlock()
	if srv != nil {
		// 给 2 秒优雅关闭：正在写响应的回调请求能被写完。
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
}

// writeTraeBrowserPage 向浏览器渲染一个极简结果页（不是 JSON —— 这是给人看的）。
//
// 为什么不用 Dialog/JSON：这个响应直接落在浏览器标签页里。
// 返回 JSON 会显示成一串花括号，用户不知道该怎么办。
func writeTraeBrowserPage(w http.ResponseWriter, ok bool, title, detail string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	icon := "❌"
	color := "#d9534f"
	if ok {
		icon, color = "✅", "#2e9e4f"
	}
	_, _ = io.WriteString(w, "<!doctype html><html><head><meta charset=\"utf-8\">"+
		"<meta name=\"viewport\" content=\"width=device-width,initial-scale=1\">"+
		"<title>"+htmlEscape(title)+"</title></head>"+
		"<body style=\"font-family:system-ui,-apple-system,sans-serif;text-align:center;"+
		"padding:48px 24px;background:#111;color:#eee\">"+
		"<div style=\"font-size:56px\">"+icon+"</div>"+
		"<h2 style=\"color:"+color+"\">"+htmlEscape(title)+"</h2>"+
		"<p style=\"color:#aaa;line-height:1.6\">"+htmlEscape(detail)+"</p>"+
		"</body></html>")
}

// htmlEscape 委托标准库（手写替换表的引号转义极易写坏）。
func htmlEscape(s string) string { return html.EscapeString(s) }
