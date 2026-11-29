// admin_login.go 手机面板的 OAuth 登录向导端点（CN CodeBuddy / Global WorkBuddy）。
//
// 为什么在网关里做而不是让 App 直连上游：OAuth 的 token 交换需要 state 会话，
// 且换来的凭证要按网关的落盘约定（workbuddy*.json + realm 字段）写进 auths/ 目录
// 才能被账号池加载。放在网关侧做，手机 App 只需「打开浏览器 + 轮询结果」两件事——
// 与 CodeArts 的登录向导（admin_codearts.go）保持同一交互模式，面板 UI 可复用。
//
// 流程（设备授权，与 cmd/login/main.go 同源）：
//  1. POST /admin/login/start {realm} → 网关向上游 POST auth/state?platform=CLI，
//     拿授权 URL；state 记进网关内存会话表（带 TTL）。
//  2. App 用系统浏览器打开授权 URL，用户完成登录。
//  3. App 轮询 GET /admin/login/poll?state=xxx → 网关向上游查 token；
//     拿到后取 account 信息 → 建 Auth → 落盘 auths/workbuddy-<uid>.json → 热加载进池。
package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"workbuddy2api/internal/androidtls"
	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/logfmt"
)

// 设备授权三端点基础域 + Origin/Referer（与 upstream/headers.go 的口径一致）。
const (
	loginBaseCN     = "https://copilot.tencent.com"
	loginBaseGlobal = "https://www.workbuddy.ai"
	loginOriginCN   = "https://www.codebuddy.cn"
	loginOriginGL   = "https://www.workbuddy.ai"
	// loginClientUA 出站 UA（对齐官方 CLI 分发包；上游按 UA 归因"使用端"）。
	//登录链路的 UA。★注意 CLI段是 CLI自身的版本号（2.x），不是桌面端版本。
	//旧值误写成了 CLI/5.5.4（把桌面版本号复制过去了），与 upstream/headers.go
	//的 CLI/2.165.0不一致 ——上游按 UA归因"使用端"，两处不一致本身就可疑。
	loginClientUA = "WorkBuddy/5.9.2 WorkBuddy/5.9.2 CLI/2.165.0"
)

// loginSessionTTL 登录会话有效期：用户「点开弹窗走开」后 state 不应永久滞留。
const loginSessionTTL = 10 * time.Minute

// loginTransport 设备授权专用 Transport：显式挂 Android 根证书池。
//
// ── 为什么必须显式构造（2.27 修，真机事故）────────────────────────
// 这个 client 此前是裸的：
//
//	var loginHTTP = &http.Client{Timeout: 30 * time.Second}
//
// 于是它用 **Go 默认 transport**，而默认 transport 的 TLS 根证书池来自
// crypto/x509 运行期读系统证书 —— 本二进制 CGO_ENABLED=0 静态编译，**没有内置 CA**，
// 而 Go 只认 /etc/ssl/certs 这类 Linux 传统路径，不认识 Android 的
// /system/etc/security/cacerts（DER 散文件）→ **根证书池为空** →
// 所有 HTTPS 报 "certificate signed by unknown authority"。
//
// 症状极容易被误判：网关主程序（upstream.newTransport 挂了 androidtls）**一切正常**，
// 唯独登录向导炸 TLS，看起来像"这台手机不能跳浏览器"。实测 CN 与 global **都炸**——
// 因为与 realm 无关，是这一个 client 的问题。
//
// 关键点：它是**包级全局**，初始化早于任何运行期注入，所以不能指望别处补救；
// 必须在构造时就挂上池。androidtls.NewTransport() 是这条链路的权威构造函数
// （同类缺陷此前在三个包各犯一次，统一入口比逐个打补丁可靠）。
var loginTransport = androidtls.NewTransport()

// loginHTTP 设备授权专用 client：短超时（登录是交互式流程，慢即用户重试）。
var loginHTTP = &http.Client{Timeout: 30 * time.Second, Transport: loginTransport}

// loginSession 一次进行中的登录（Key 为上游下发的 state）。
type loginSession struct {
	realm   string
	created time.Time
}

// loginWizardState 登录向导的进程内状态。
//
// 单飞 vs 多并发：允许多个 state 并存（用户可能同时开 CN 与 Global 两个登录），
// 用 session 表而非单个「当前流程」变量。与 admin_codearts 的单飞不同——
// 那里是回调服务器占用端口，必须单飞；这里是纯轮询，无端口冲突。
var loginWizardState struct {
	mu       sync.Mutex
	sessions map[string]loginSession
	// lastResult 最近一次成功登录的结果文案（面板展示用）。
	lastResult string
	lastFile   string
}

// loginEndpointSet 按 realm 返回三端点 + Origin。
func loginEndpointSet(realm string) (state, token, account, origin string) {
	if realm == "global" {
		return loginBaseGlobal + "/v2/plugin/auth/state?platform=CLI",
			loginBaseGlobal + "/v2/plugin/auth/token?state=",
			loginBaseGlobal + "/v2/plugin/login/account?state=",
			loginOriginGL
	}
	return loginBaseCN + "/v2/plugin/auth/state?platform=CLI",
		loginBaseCN + "/v2/plugin/auth/token?state=",
		loginBaseCN + "/v2/plugin/login/account?state=",
		loginOriginCN
}

// loginDoJSON 发一次 JSON 请求并解 {code,msg,data} 信封（code!=0 视为业务错误）。
func loginDoJSON(method, fullURL, bearer string, body io.Reader, origin string) (json.RawMessage, int, error) {
	req, err := http.NewRequest(method, fullURL, body)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Origin", origin)
	req.Header.Set("Referer", origin+"/")
	req.Header.Set("User-Agent", loginClientUA)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := loginHTTP.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return nil, resp.StatusCode, fmt.Errorf("upstream http %d", resp.StatusCode)
	}
	var env struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("parse envelope: %w", err)
	}
	if env.Code != 0 {
		// 业务错误（含"登录尚未完成"）——poll 端点据此判定 pending。
		return nil, resp.StatusCode, fmt.Errorf("code=%d msg=%s", env.Code, env.Msg)
	}
	return env.Data, resp.StatusCode, nil
}

// validLoginUID 校验上游返回的 uid 可安全用于拼文件名。
// 只放行字母数字与 -_（腾讯侧 uid 实测为 UUID 形态），拒绝路径字符与超长串——
// uid 来自上游响应，直接拼路径有目录穿越风险。
func validLoginUID(uid string) bool {
	if uid == "" || len(uid) > 64 {
		return false
	}
	for _, c := range uid {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z',
			c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// adminLoginStart POST /admin/login/start {realm:"cn"|"global"} — 发起设备授权登录。
//
// 返回 {login_url, state, realm}；App 用系统浏览器打开 login_url，随后轮询 poll。
func (h *Handler) adminLoginStart(w http.ResponseWriter, r *http.Request) {
	realm := "cn"
	if raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<10)); err == nil && len(raw) > 0 {
		var body struct {
			Realm string `json:"realm"`
		}
		if json.Unmarshal(raw, &body) == nil && body.Realm == "global" {
			realm = "global"
		}
	}
	epState, _, _, origin := loginEndpointSet(realm)
	data, status, err := loginDoJSON(http.MethodPost, epState, "", bytes.NewReader([]byte("{}")), origin)
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "upstream_error",
			fmt.Sprintf("auth state (upstream %d): %v", status, err))
		return
	}
	var st struct {
		State   string `json:"state"`
		AuthURL string `json:"authUrl"`
	}
	if err := json.Unmarshal(data, &st); err != nil || st.State == "" || st.AuthURL == "" {
		writeOpenAIError(w, http.StatusBadGateway, "upstream_error",
			"auth state: missing state or authUrl")
		return
	}
	loginWizardState.mu.Lock()
	if loginWizardState.sessions == nil {
		loginWizardState.sessions = make(map[string]loginSession)
	}
	// 顺手回收过期会话，防「开弹窗走开」的 state 永久滞留。
	for s, sess := range loginWizardState.sessions {
		if time.Since(sess.created) > loginSessionTTL {
			delete(loginWizardState.sessions, s)
		}
	}
	loginWizardState.sessions[st.State] = loginSession{realm: realm, created: time.Now()}
	loginWizardState.mu.Unlock()

	log.Printf("panel: 发起 OAuth 登录 realm=%s state=%s", realm, shortState(st.State))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "login_url": st.AuthURL, "state": st.State, "realm": realm,
	})
}

// adminLoginPoll GET /admin/login/poll?state=xxx — 轮询登录态并在完成时落盘凭证。
//
// 响应语义（面板据此渲染）：
//   - {done:false, message}：仍未完成（含上游"登录中"的业务错误），继续轮询；
//   - {done:true, uid, nickname, file, realm}：已建凭证并落盘，账号池热加载生效。
func (h *Handler) adminLoginPoll(w http.ResponseWriter, r *http.Request) {
	state := strings.TrimSpace(r.URL.Query().Get("state"))
	if state == "" {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "missing state")
		return
	}
	loginWizardState.mu.Lock()
	sess, known := loginWizardState.sessions[state]
	loginWizardState.mu.Unlock()
	if !known {
		writeOpenAIError(w, http.StatusNotFound, "unknown_state",
			"unknown or expired state; please start the login again")
		return
	}
	_, epToken, epAcct, origin := loginEndpointSet(sess.realm)

	// auth/token 是权威登录状态端点：pending 时业务 code 非 0（"login ing"）。
	tokRaw, _, err := loginDoJSON(http.MethodGet, epToken+state, "", nil, origin)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"done": false, "message": err.Error()})
		return
	}
	var tok struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		ExpiresIn    int64  `json:"expiresIn"`
		Domain       string `json:"domain"`
	}
	if err := json.Unmarshal(tokRaw, &tok); err != nil || tok.AccessToken == "" {
		writeJSON(w, http.StatusOK, map[string]any{"done": false, "message": "waiting for login"})
		return
	}
	// 取 uid/nickname（失败不阻塞建凭证，仅缺展示名）。
	var acct struct {
		UID          string `json:"uid"`
		EnterpriseID string `json:"enterpriseId"`
		Nickname     string `json:"nickname"`
	}
	if acctRaw, _, aerr := loginDoJSON(http.MethodGet, epAcct+state, tok.AccessToken, nil, origin); aerr == nil {
		_ = json.Unmarshal(acctRaw, &acct)
	}
	if !validLoginUID(acct.UID) {
		writeOpenAIError(w, http.StatusBadGateway, "invalid_uid",
			"upstream returned an unusable uid; login aborted")
		return
	}
	cred := &auth.Auth{
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		UID:          acct.UID,
		EnterpriseID: acct.EnterpriseID,
		Nickname:     acct.Nickname,
		Domain:       tok.Domain,
	}
	if tok.ExpiresIn > 0 {
		cred.ExpiresAt = time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second).Unix()
	}
	if cred.Domain == "" {
		cred.Domain = sess.realm
	}
	// realm 必须在落盘**之前**显式写上：BackfillRealm 是按 domain 后缀推断的，
	// 而部分上游响应不带 domain，会让国际版账号被推断成 cn 并永久污染凭证文件。
	cred.SetRealmForLogin(sess.realm)
	if err := h.saveLoginCredential(cred, sess.realm); err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "save_failed", err.Error())
		return
	}
	// 会话终结：后续 poll 会撞 404，明确告知"已完成"而不是无限轮询。
	loginWizardState.mu.Lock()
	delete(loginWizardState.sessions, state)
	loginWizardState.lastResult = "ok"
	loginWizardState.lastFile = cred.FilePath
	loginWizardState.mu.Unlock()

	log.Printf("panel: OAuth 登录成功 realm=%s %s", sess.realm, logfmt.Label(cred.UID, cred.Nickname))
	writeJSON(w, http.StatusOK, map[string]any{
		"done": true, "uid": cred.UID, "nickname": cred.Nickname,
		"file": cred.FilePath, "realm": sess.realm,
	})
}

// adminLoginStatus GET /admin/login/status — 最近一次登录结果（面板展示）。
func (h *Handler) adminLoginStatus(w http.ResponseWriter, r *http.Request) {
	loginWizardState.mu.Lock()
	res := loginWizardState.lastResult
	file := loginWizardState.lastFile
	pending := len(loginWizardState.sessions)
	loginWizardState.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"last_result": res, "last_file": file, "pending": pending,
	})
}

// saveLoginCredential 把登录凭证按网关落盘约定写入 auths 目录，并热加载进池。
//
// 文件名 workbuddy-<uid>.json：必须匹配 auth.AuthFileGlob（workbuddy*.json）
// 才能被账号池的目录扫描与热加载识别。
func (h *Handler) saveLoginCredential(cred *auth.Auth, realm string) error {
	dir := h.cfg.AuthDir
	if dir == "" {
		return fmt.Errorf("auth_dir not configured")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create auth dir: %w", err)
	}
	cred.FilePath = filepath.Join(dir, "workbuddy-"+cred.UID+".json")
	if err := cred.SaveAtomic(); err != nil {
		return fmt.Errorf("save credential: %w", err)
	}
	// 立即进池（不等 5s 热加载轮询）：用户点完登录就该看到账号出现。
	h.cfg.Pool.Add(cred)
	return nil
}

// shortState 取 state 前 8 位用于日志（完整 state 是敏感凭据，不入日志）。
func shortState(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

// registerLoginRoutes 注册登录向导端点（NewHandler AdminEnabled 时调用）。
func registerLoginRoutes(h *Handler) {
	h.mux.HandleFunc("POST /admin/login/start", h.withAuth(h.adminLoginStart))
	h.mux.HandleFunc("GET /admin/login/poll", h.withAuth(h.adminLoginPoll))
	h.mux.HandleFunc("GET /admin/login/status", h.withAuth(h.adminLoginStatus))

	// Trae 登录向导（2.31）：独立前缀，因为它比 cn/global 多一个**本地回调
	// 服务器**（端口 18080 单飞），流程形态不同，不能共用上面的 start/poll。
	//   start  → 起回调服务器 + 返回 login_url
	//   poll   → 查结果（成功后自动关掉回调服务器释放端口）
	//   cancel → 用户主动放弃
	h.mux.HandleFunc("POST /admin/login/trae/start", h.withAuth(h.adminTraeLoginStart))
	h.mux.HandleFunc("GET /admin/login/trae/poll", h.withAuth(h.adminTraeLoginPoll))
	h.mux.HandleFunc("POST /admin/login/trae/cancel", h.withAuth(h.adminTraeLoginCancel))

	// Qoder登录向导（WB2Hub扩展）：设备码 PKCE轮询，不占本地端口，
	//故不需要 trae那样的回调服务器与单飞约束（见 admin_qoder_login.go）。
	registerQoderLoginRoutes(h)

	// MiniMax登录向导（WB2Hub扩展）：设备码 PKCE轮询，与 Qoder同型
	//（见 minimax_login.go）。区别在登录后要额外做两件事：问回 realUserID、
	//探出默认 agent——缺任一项落盘的凭证都不可用。
	registerMinimaxLoginRoutes(h)

	//MonkeyCode接入端点（无 OAuth：只有"粘贴 Cookie"一条路，见 monkeycode_admin.go）。
	registerMonkeycodeRoutes(h)
}
