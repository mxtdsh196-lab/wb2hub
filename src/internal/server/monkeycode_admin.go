package server

// monkeycode_admin.go MonkeyCode账号接入（粘贴 Cookie）。
//
//为什么没有 OAuth登录向导：上游认证就是浏览器会话 Cookie（服务端 Redis session），
//**没有 refresh端点**，所以我们只能"收一段 Cookie"。这里做三件事：
//
//1. **立刻用这段 Cookie打一次 /users/status**——验证有效性并取回 uid/昵称；
//   不做这一步就落盘，等于把一段可能已失效的字符串写进账号池。
//2. 顺带拉一次 wallet（余额）写进凭据段，面板首屏就有数。
//3. 落盘/进池走与其它域相同的 saveLoginCredential（文件名 workbuddy-<uid>.json）。

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/logfmt"
	"workbuddy2api/internal/monkeycode"
)

// mcUID账号在池里的 UID形态。
func mcUID(upstreamID string) string { return "mc-" + upstreamID }

// adminMonkeycodeImport POST /admin/monkeycode/import
//
// 请求体：{"base":"cn|intl","cookie":"monkeycode_ai_session=…","email":"…","password":"…"}
// base缺省 cn；email/password可选（只用于 Cookie失效后自动换新会话）。
func (h *Handler) adminMonkeycodeImport(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Base     string `json:"base"`
		Cookie   string `json:"cookie"`
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "bad_request", "解析请求体失败: "+err.Error())
		return
	}
	cookie := strings.TrimSpace(body.Cookie)
	if cookie == "" {
		writeOpenAIError(w, http.StatusBadRequest, "bad_request", "缺少 cookie")
		return
	}
	// 只收名值对；粘成整段 Cookie头也接受（原样存）。
	if !strings.Contains(cookie, "=") {
		writeOpenAIError(w, http.StatusBadRequest, "bad_request", "cookie 形态应为 cookieName=cookieValue")
		return
	}
	base := monkeycode.HostCN
	if strings.EqualFold(strings.TrimSpace(body.Base), "intl") {
		base = monkeycode.HostIntl
	}
	cred := monkeycode.Credential{
		Base:     base,
		Cookie:   cookie,
		Email:    strings.TrimSpace(body.Email),
		Password: body.Password,
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	cli := &monkeycode.Client{}
	// ① 验证 Cookie并取身份（失败即拒收，不落盘）
	u, err := cli.FetchStatus(ctx, cred)
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "cookie 校验失败: "+err.Error())
		return
	}
	if strings.TrimSpace(u.ID) == "" {
		writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "上游未返回用户 id")
		return
	}
	cred.UID = u.ID
	cred.Nickname = strings.TrimSpace(u.Name)
	if cred.Nickname == "" {
		cred.Nickname = u.ID
	}
	// ② 余额快照（失败不阻断：账号本身可用）
	if wl, werr := cli.FetchWallet(ctx, cred); werr == nil && wl != nil {
		cred.Balance = wl.Balance
		cred.DailyTokenLimit = wl.DailyTokenLimit
	}
	// ③ 落盘 +进池
	raw, mErr := cred.Marshal()
	if mErr != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "save_failed", mErr.Error())
		return
	}
	a := &auth.Auth{UID: mcUID(cred.UID), Nickname: cred.Nickname}
	//国内/国际分属两个 realm（模型清单与额度政策不同）：realm字符串必须显式写对，
	//不能靠凭据段兜底——兜底只看"有没有段"，会把 intl写成国内。
	realm := "monkeycode"
	if base == monkeycode.HostIntl {
		realm = "monkeycode-intl"
	}
	a.SetRealmForLogin(realm)
	a.SetMonkeycodeRaw(raw)
	if err := h.saveLoginCredential(a, "monkeycode"); err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "save_failed", err.Error())
		return
	}
	logf := logfmt.Label(a.UID, a.Nickname)
	w2 := map[string]any{
		"ok": true, "uid": a.UID, "nickname": cred.Nickname, "base": base,
		"balance_credits": float64(cred.Balance) / 1000,
		"can_relogin":     cred.CanRelogin(),
	}
	writeJSON(w, http.StatusOK, w2)
	_ = logf
}

// registerMonkeycodeRoutes注册 MonkeyCode的接入端点。
func registerMonkeycodeRoutes(h *Handler) {
	h.mux.HandleFunc("POST /admin/monkeycode/import", h.withAuth(h.adminMonkeycodeImport))
}
