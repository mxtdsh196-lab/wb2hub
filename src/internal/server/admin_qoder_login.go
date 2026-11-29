// admin_qoder_login.go Qoder 登录向导：start（出设备授权 URL）→ poll（轮询授权结果）。
//
// ── 与 cn/global/trae 登录的流程差异（为什么不能复用它们的 start/poll）────
//
//	cn/global：上游托管回调，我们只轮询 token 端点。
//	Trae    ：我们**起本地回调服务器**（127.0.0.1:18080 单飞）接浏览器回调。
//	Qoder   ：**设备码 PKCE 轮询**（RFC 8628 风格）——用户在某页面授权，
//	          我们轮询 deviceToken/poll；**HTTP 404/202 表示"还没授权"而非错误**。
//	          Qoder 不占本地端口，故无需 trae 那样的回调服务器与单飞约束。
//
// 单飞 vs 多并发：同 cn/global，用 nonce 索引的 session 表允许多个流程并存
// （用户可能同时开 cn 与 intl 两个登录）；无端口冲突，不需要单飞。
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/logfmt"
	"workbuddy2api/internal/qoder"
)

// qoderLoginTTL 登录流程有效期（超时后 nonce 作废，避免长期悬挂）。
const qoderLoginTTL = 10 * time.Minute

// qoderLoginSession 一次 Qoder 登录的进程内状态。
type qoderLoginSession struct {
	realm   string
	session *qoder.LoginSession
	created time.Time
}

// qoderLoginState 登录向导的进程内状态（按 nonce 索引，允许多流程并存）。
var qoderLoginState struct {
	mu       sync.Mutex
	sessions map[string]qoderLoginSession
	// lastResult / lastFile 最近一次成功登录的结果（面板展示用）。
	lastResult string
	lastFile   string
}

// adminQoderLoginStart POST /admin/login/qoder/start — 发起 Qoder 设备码登录。
//
// ★ 双区域（2.43 恢复国际版登录）：请求体 {"realm":"cn"|"intl"} 决定走哪个区域。
// 早前一度写死 cn（理由是"国际版没有签到活动"），该结论已被推翻——真机直打上游
// 确认国际版 qoder.sh 的账号同样有 CLAIM_BENEFIT 活动、且注入 UMID 头后能领取。
// 两个区域的**上游地址、client 与签名域都不同**（见 qoder.NewLoginSession），
// 由 App 的选择页明确指定，缺失/非法时回落 cn（保持旧面板兼容）。
//
// 返回 {login_url, nonce, realm}；App 用系统浏览器打开 login_url，随后轮询 poll。
func (h *Handler) adminQoderLoginStart(w http.ResponseWriter, r *http.Request) {
	realm := "cn"
	var body struct {
		Realm string `json:"realm"`
	}
	if r.Body != nil {
		// 读失败不致命：缺 realm 时按 cn 处理（历史面板只传空体）。
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	if body.Realm == "intl" || body.Realm == "cn" {
		realm = body.Realm
	}
	sess, err := qoder.NewLoginSession(realm)
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "login_init_failed", err.Error())
		return
	}
	qoderLoginState.mu.Lock()
	if qoderLoginState.sessions == nil {
		qoderLoginState.sessions = make(map[string]qoderLoginSession)
	}
	// 顺手回收过期会话，防「开弹窗走开」的 nonce 永久滞留。
	for n, s := range qoderLoginState.sessions {
		if time.Since(s.created) > qoderLoginTTL {
			delete(qoderLoginState.sessions, n)
		}
	}
	qoderLoginState.sessions[sess.Nonce] = qoderLoginSession{realm: realm, session: sess, created: time.Now()}
	qoderLoginState.mu.Unlock()

	log.Printf("panel: 发起 Qoder 登录 realm=%s nonce=%s", realm, shortState(sess.Nonce))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "login_url": sess.AuthURL, "nonce": sess.Nonce, "realm": realm,
	})
}

// adminQoderLoginPoll GET /admin/login/qoder/poll?nonce=xxx — 轮询授权结果并落盘。
//
// 响应语义（面板据此渲染）：
//   - {done:false, message}：仍未授权（HTTP 202/404 或 token 未就绪），继续轮询；
//   - {done:true, uid, nickname, file, realm}：已建凭证并落盘，账号池热加载生效。
func (h *Handler) adminQoderLoginPoll(w http.ResponseWriter, r *http.Request) {
	nonce := strings.TrimSpace(r.URL.Query().Get("nonce"))
	if nonce == "" {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "missing nonce")
		return
	}
	qoderLoginState.mu.Lock()
	s, known := qoderLoginState.sessions[nonce]
	qoderLoginState.mu.Unlock()
	if !known {
		writeOpenAIError(w, http.StatusNotFound, "unknown_nonce",
			"unknown or expired nonce; please start the login again")
		return
	}
	if time.Since(s.created) > qoderLoginTTL {
		qoderLoginState.mu.Lock()
		delete(qoderLoginState.sessions, nonce)
		qoderLoginState.mu.Unlock()
		writeOpenAIError(w, http.StatusGone, "login_expired",
			"登录超时（超过 10 分钟未完成），请重新发起")
		return
	}
	res, err := qoder.Poll(context.Background(), qoder.ShortHTTPClient(), s.session)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"done": false, "message": err.Error()})
		return
	}
	if res.Pending || res.Credential == nil {
		writeJSON(w, http.StatusOK, map[string]any{"done": false, "message": "waiting for authorization"})
		return
	}
	cred := res.Credential
	if err := cred.Validate(); err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "invalid_credential", err.Error())
		return
	}
	// 落盘：realm=qoder + qoder 凭据段。
	if err := h.saveQoderCredential(cred); err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "save_failed", err.Error())
		return
	}
	// 会话终结：后续 poll 会撞 404，明确告知"已完成"而不是无限轮询。
	qoderLoginState.mu.Lock()
	delete(qoderLoginState.sessions, nonce)
	qoderLoginState.lastResult = "ok"
	fileName := "workbuddy-" + cred.UID + ".json"
	qoderLoginState.lastFile = fileName
	qoderLoginState.mu.Unlock()

	log.Printf("panel: Qoder 登录成功 realm=%s %s", s.realm, logfmt.Label(cred.UID, cred.Nickname))
	writeJSON(w, http.StatusOK, map[string]any{
		"done": true, "uid": cred.UID, "nickname": cred.Nickname,
		"file": fileName, "realm": s.realm,
	})
}

// adminQoderLoginStatus GET /admin/login/qoder/status — 最近一次登录结果（面板展示）。
func (h *Handler) adminQoderLoginStatus(w http.ResponseWriter, r *http.Request) {
	qoderLoginState.mu.Lock()
	res := qoderLoginState.lastResult
	file := qoderLoginState.lastFile
	pending := len(qoderLoginState.sessions)
	qoderLoginState.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"last_result": res, "last_file": file, "pending": pending,
	})
}

// saveQoderCredential 把 Qoder 凭据写入 auths 目录并立即进池。
//
// realm=realmLocked 判定依赖 qoder 段非空（见 auth.realmLocked），故写段
// 与 SetRealmForLogin 必须成对 —— 只设一个会出现"有凭证却被判成 cn"的静默失效。
func (h *Handler) saveQoderCredential(c *qoder.Credential) error {
	raw, err := c.Marshal()
	if err != nil {
		return fmt.Errorf("marshal qoder credential: %w", err)
	}
	cred := &auth.Auth{
		UID:          c.UID,
		Nickname:     c.Nickname,
		AccessToken:  c.AccessToken,
		RefreshToken: c.RefreshToken,
		ExpiresAt:    c.ExpiresAt,
		// Domain 用于展示与 BackfillRealm 推断；Qoder 双区域 domain 分别是
		// qoder.com.cn / qoder.com —— 但 realm 必须显式写，不能靠 domain 猜
		// （realmLocked 的注释已说明：Qoder CN 的 domain 按后缀会推断成 cn，
		// 与 trae 同型的坑）。
		Domain: "qoder." + realmDomainSuffix(c.Realm),
	}
	// 3.45：拆域后落盘 realm 要带上站点（凭据里的 c.Realm 是设备码登录时
	// 按实际站点写入的事实值：cn → qoder / intl → qoder-intl）。
	// 只写 "qoder" 会让国际号暂时落在国内域，靠 RepairQoderRealm 事后纠正 ——
	// 那会有一次「请求打到空域返回 503」的窗口，不如当场写对。
	if c.Realm == "intl" {
		cred.SetRealmForLogin("qoder-intl")
	} else {
		cred.SetRealmForLogin("qoder")
	}
	cred.SetQoderRaw(raw)
	return h.saveLoginCredential(cred, "qoder")
}

// realmDomainSuffix qoder realm → domain 后缀（cn→com.cn / intl→com）。
func realmDomainSuffix(realm string) string {
	if realm == "intl" {
		return "com"
	}
	return "com.cn"
}

// registerQoderLoginRoutes 注册 Qoder 登录向导端点。
func registerQoderLoginRoutes(h *Handler) {
	h.mux.HandleFunc("POST /admin/login/qoder/start", h.withAuth(h.adminQoderLoginStart))
	h.mux.HandleFunc("GET /admin/login/qoder/poll", h.withAuth(h.adminQoderLoginPoll))
	h.mux.HandleFunc("GET /admin/login/qoder/status", h.withAuth(h.adminQoderLoginStatus))
}
