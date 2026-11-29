// minimax_login.go MiniMax登录向导：start（出设备授权链接）→ poll（轮询授权结果）。
//
// ──与其它域登录的形态差异 ────────────────────────────────────────────
//
//	cn/global ：上游托管回调，只轮询 token端点。
//	Trae ：起本地回调服务器（127.0.0.1:18080）接浏览器回调。
//	Qoder ：设备码 PKCE轮询（RFC8628风格）。
//	MiniMax ：**设备码 PKCE轮询**，与 Qoder同型；上游是
//	            account.minimax.cn/oauth2/device/code（实测 expires_in=300、interval=3）。
//
// 不占本地端口，故与 qoder一样用 nonce索引的会话表，允许多流程并存。
//
// ──为什么登录时必须把 realUserID问回来 ──────────────────────────────
//
// 上游每个带签名的业务请求都要 query里的 user_id=**realUserID**，而它
// **不等于** JWT/OAuth里的 user.id，也无法从任何令牌推导（实测两者只差中间
// 几位：JWT user.id=545759451297263617，realUserID=545759451355983881）。
// 唯一途径是登录后调一次 `GET /v1/api/user/info?user_id=0`（该端点接受0）。
//
// 缺 realUserID的账号发任何 /minimax-cloud/请求都会被判空 body401，
// 而401会让账号被当坏号退役 ——所以这步必须在落盘**之前**做完。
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
	"workbuddy2api/internal/minimax"
)

// minimaxLoginTTL登录流程有效期。上游 device_code是300秒；这里给10分钟
// 宽容期（用户可能开链接后走开一会儿），过期即作废，避免 nonce永久滞留。
const minimaxLoginTTL = 10 * time.Minute

// minimaxLoginSession一次 MiniMax登录的进程内状态。
type minimaxLoginSession struct {
	realm      string
	deviceCode string
	verifier   string
	created    time.Time
}

var minimaxLoginState struct {
	mu         sync.Mutex
	sessions   map[string]minimaxLoginSession
	lastResult string
	lastFile   string
}

// adminMinimaxLoginStart POST /admin/login/minimax/start —发起设备码登录。
//
// 请求体 {"realm":"cn"|"intl"}，缺省 cn。返回 {login_url, user_code, nonce, realm}。
func (h *Handler) adminMinimaxLoginStart(w http.ResponseWriter, r *http.Request) {
	realm := "cn"
	var body struct {
		Realm string `json:"realm"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	if body.Realm == "intl" || body.Realm == "cn" {
		realm = body.Realm
	}
	pk, err := minimax.NewPKCE()
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "login_init_failed", err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	da, err := minimax.StartDeviceAuth(ctx, minimax.ShortHTTPClient(), realm, pk)
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "login_init_failed", err.Error())
		return
	}
	nonce, err := minimax.RandomUUID()
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "login_init_failed", err.Error())
		return
	}
	minimaxLoginState.mu.Lock()
	if minimaxLoginState.sessions == nil {
		minimaxLoginState.sessions = make(map[string]minimaxLoginSession)
	}
	for n, s := range minimaxLoginState.sessions {
		if time.Since(s.created) > minimaxLoginTTL {
			delete(minimaxLoginState.sessions, n)
		}
	}
	minimaxLoginState.sessions[nonce] = minimaxLoginSession{
		realm: realm, deviceCode: da.DeviceCode, verifier: pk.Verifier, created: time.Now(),
	}
	minimaxLoginState.mu.Unlock()

	loginURL := da.VerificationURIComplete
	if loginURL == "" {
		loginURL = da.VerificationURI
	}
	log.Printf("panel:发起 MiniMax登录 realm=%s nonce=%s", realm, shortState(nonce))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "login_url": loginURL, "user_code": da.UserCode,
		"nonce": nonce, "realm": realm, "expires_in": da.ExpiresIn,
	})
}

// adminMinimaxLoginPoll GET /admin/login/minimax/poll?nonce=xxx —轮询授权结果并落盘。
//
// 响应语义（面板据此渲染）：
// - {done:false, message}：仍未授权，继续轮询；
// - {done:true, uid, nickname, file, realm, agent_id}：已建凭证并落盘，池已热加载。
func (h *Handler) adminMinimaxLoginPoll(w http.ResponseWriter, r *http.Request) {
	nonce := strings.TrimSpace(r.URL.Query().Get("nonce"))
	if nonce == "" {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "missing nonce")
		return
	}
	minimaxLoginState.mu.Lock()
	s, known := minimaxLoginState.sessions[nonce]
	minimaxLoginState.mu.Unlock()
	if !known {
		writeOpenAIError(w, http.StatusNotFound, "unknown_nonce",
			"unknown or expired nonce; please start the login again")
		return
	}
	if time.Since(s.created) > minimaxLoginTTL {
		minimaxLoginState.mu.Lock()
		delete(minimaxLoginState.sessions, nonce)
		minimaxLoginState.mu.Unlock()
		writeOpenAIError(w, http.StatusGone, "login_expired", "登录超时（超过10分钟未完成），请重新发起")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	g, err := minimax.ExchangeDeviceCode(ctx, minimax.ShortHTTPClient(), s.realm, s.deviceCode, s.verifier)
	if err == minimax.ErrAuthorizationPending {
		writeJSON(w, http.StatusOK, map[string]any{"done": false, "message": "waiting for authorization"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"done": false, "message": err.Error()})
		return
	}

	cred := minimax.Credential{Realm: s.realm}
	cred.Apply(g)
	//指纹：device_id必须纯数字（见 minimax.Credential注释），uuid是随机会话标识。
	uuid, err := minimax.RandomUUID()
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "login_failed", err.Error())
		return
	}
	devID, err := minimax.RandomDeviceID()
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "login_failed", err.Error())
		return
	}
	cred.UUID = uuid
	cred.DeviceID = devID

	cli := &minimax.Client{HTTP: minimax.ShortHTTPClient()}
	//① realUserID：缺它之后所有请求都是空 body401，必须先问回来。
	ui, err := cli.FetchUserInfo(ctx, cred)
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "userinfo_failed",
			"授权成功但读取账号信息失败（credential未落盘）："+err.Error())
		return
	}
	if strings.TrimSpace(ui.RealUserID) == "" {
		writeOpenAIError(w, http.StatusBadGateway, "userinfo_failed",
			"上游没有返回 realUserID，无法建立可用凭证")
		return
	}
	cred.RealUserID = ui.RealUserID
	cred.Nickname = ui.Label()

	//② agent：发消息必须指定 agent_id，为空时 CreateSession会明确报错。
	agents, err := cli.FetchAgents(ctx, cred)
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "agents_failed",
			"读取 agent列表失败（credential未落盘）："+err.Error())
		return
	}
	ag, ok := minimax.PickAgent(agents)
	if !ok {
		writeOpenAIError(w, http.StatusBadGateway, "agents_failed", "账号下没有可用 agent")
		return
	}
	cred.AgentID = ag.Name

	if err := h.saveMinimaxCredential(&cred); err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "save_failed", err.Error())
		return
	}
	uid := minimaxUID(cred.RealUserID)
	minimaxLoginState.mu.Lock()
	delete(minimaxLoginState.sessions, nonce)
	minimaxLoginState.lastResult = "ok"
	minimaxLoginState.lastFile = "workbuddy-" + uid + ".json"
	minimaxLoginState.mu.Unlock()

	log.Printf("panel: MiniMax登录成功 realm=%s %s agent=%s",
		s.realm, logfmt.Label(uid, cred.Nickname), ag.Name)
	writeJSON(w, http.StatusOK, map[string]any{
		"done": true, "uid": uid, "nickname": cred.Nickname,
		"file": "workbuddy-" + uid + ".json", "realm": s.realm,
		"agent_id": ag.Name, "agent_role": ag.AgentRole,
	})
}

// adminMinimaxLoginStatus GET /admin/login/minimax/status —最近一次登录结果。
func (h *Handler) adminMinimaxLoginStatus(w http.ResponseWriter, r *http.Request) {
	minimaxLoginState.mu.Lock()
	res := minimaxLoginState.lastResult
	file := minimaxLoginState.lastFile
	pending := len(minimaxLoginState.sessions)
	minimaxLoginState.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"last_result": res, "last_file": file, "pending": pending,
	})
}

// minimaxUID账号在池里的 UID形态。
//
// 用 realUserID而不是昵称/短 id：它是上游唯一稳定且唯一的身份，
// 昵称可改（实测同一账号 JWT里存的是旧昵称）。
func minimaxUID(realUserID string) string { return "mm-" + realUserID }

// saveMinimaxCredential把 MiniMax凭据写入 auths目录并立即进池。
//
// realm与凭据段必须**成对**设置（realmLocked依赖二者之一判 minimax）：
// 只设一个会出现"有凭证却被判成 cn"的静默失效 ——与 trae/qoder同型。
func (h *Handler) saveMinimaxCredential(c *minimax.Credential) error {
	raw, err := c.Marshal()
	if err != nil {
		return fmt.Errorf("marshal minimax credential: %w", err)
	}
	domain := "agent.minimax.cn"
	if c.IsIntl() {
		domain = "agent.minimax.io"
	}
	cred := &auth.Auth{
		UID:      minimaxUID(c.RealUserID),
		Nickname: c.Nickname,
		// Domain只用于展示与 BackfillRealm推断；realm必须显式写，不能靠 domain猜
		// （agent.minimax.cn按 CN后缀会推断成 cn；realmLocked里已把 minimax放在
		//逃生门之前，这里再显式标注是为了「落盘即正确」）。
		Domain: domain,
	}
	cred.SetRealmForLogin("minimax")
	cred.SetMinimaxRaw(raw)
	return h.saveLoginCredential(cred, "minimax")
}

// registerMinimaxLoginRoutes注册 MiniMax登录向导端点。
func registerMinimaxLoginRoutes(h *Handler) {
	h.mux.HandleFunc("POST /admin/login/minimax/start", h.withAuth(h.adminMinimaxLoginStart))
	h.mux.HandleFunc("GET /admin/login/minimax/poll", h.withAuth(h.adminMinimaxLoginPoll))
	h.mux.HandleFunc("GET /admin/login/minimax/status", h.withAuth(h.adminMinimaxLoginStatus))
}
