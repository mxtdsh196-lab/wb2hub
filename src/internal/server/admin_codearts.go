// admin_codearts.go codearts 运维管理端点（config admin.enabled 门控，默认 404）：
//
//	POST /admin/codearts/login/start   → 启动 OAuth 流程，返回 {login_url}（浏览器打开）
//	GET  /admin/codearts/login/status  → 查询最近登录/刷新结果
//	POST /admin/codearts/checkin       → 对全部 codearts 账号执行每日签到领取
//	GET  /admin/codearts/models        → 拉取 CodeArts 模型列表（动态）
//
// 登录流程依赖 Go 进程内回调服务器（portal 重定向到 127.0.0.1:{port}/oauth/callback，
// 手机浏览器与本机进程同机可达）；APK 的 LoginActivity 只需唤起浏览器 + 轮询 status。
package server

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"workbuddy2api/internal/codearts"
	"workbuddy2api/internal/logfmt"
)

// loginMu 保护下面两个变量。
//
// 为什么需要：登录结果由 codearts.StartOAuthFlow 的回调 goroutine 写入，
// 而 APK 会**持续轮询** /admin/codearts/login/status 读取——写与读天然并发。
// 裸变量会被 -race 判定为数据竞争（实测复现出 4 处 DATA RACE）；理论上还可能
// 读到 loginFlow 的撕裂指针而触发 nil deref。
//
// 锁序约定：本锁是叶子锁，临界区内不调用任何会再取锁的方法（尤其不写 HTTP 响应），
// 因此不会与 jobRegistry 等其它锁形成环。
var (
	loginMu         sync.Mutex
	loginFlow       *codearts.StartedLoginFlow // 当前进行中的 OAuth 登录（进程内单飞；Close 幂等）
	loginResultText string                     // 最近一次登录结果文案
)

// snapshotLogin 一次性读走两个变量的副本，保证同一次响应里二者一致。
func snapshotLogin() (flow *codearts.StartedLoginFlow, text string) {
	loginMu.Lock()
	defer loginMu.Unlock()
	return loginFlow, loginResultText
}

// setLoginFlow 设置/清空进行中的登录流程（nil 表示无进行中流程）。
func setLoginFlow(f *codearts.StartedLoginFlow) {
	loginMu.Lock()
	defer loginMu.Unlock()
	loginFlow = f
}

// setLoginResultText 记录最近一次登录结果文案。
func setLoginResultText(s string) {
	loginMu.Lock()
	defer loginMu.Unlock()
	loginResultText = s
}

// adminCodeartsLoginStart 启动 OAuth 登录并返回 login_url（浏览器打开）。
func (h *Handler) adminCodeartsLoginStart(w http.ResponseWriter, r *http.Request) {
	if codeartsMgr == nil {
		writeOpenAIError(w, http.StatusServiceUnavailable, "codearts_disabled", "codearts manager not configured")
		return
	}
	// 单飞：已有**仍然活着**的进行中流程 → 直接返回其 login_url（幂等，不重复起回调服务器）。
	// 注意：先取快照再判断，避免"判空之后、用之前"流程被回调线程清掉。
	//
	// ★ 必须校验 flow.Alive()，不能只看 flow != nil。
	//
	// 真机故障（视频复现）：回调监听会因超时预算耗尽或 srv.Close() 而关闭，
	// 但流程对象仍被引用着 —— 此时若照旧"复用"，就是在把一个**已经死掉的端口**
	// 返回给用户：面板显示"已有进行中的授权流程，继续复用"，用户在浏览器里
	// 看到华为云提示"登录成功"，回调却打向没人监听的端口，浏览器报
	// "网站暂时无法打开"。而且**没有任何路径会让它重新起监听**，用户点几次
	// 都是同样结果 —— 死循环。
	//
	// 现在：监听已死就丢弃这个流程（显式 Close 幂等，顺手回收）并往下走新建。
	if flow, text := snapshotLogin(); flow != nil {
		if flow.Alive == nil || flow.Alive() {
			writeJSON(w, http.StatusOK, map[string]any{
				"login_url":   flow.LoginURL,
				"port":        flow.Port,
				"pending":     true,
				"last_result": text,
			})
			return
		}
		// 死流程：清掉引用后再建新的，避免下面新建成功、上面还挂着旧的。
		log.Printf("[server] codearts login: 丢弃已失效的回调流程（port=%d 监听已关闭），重建",
			flow.Port)
		setLoginFlow(nil)
		flow.Close()
	}
	// ★ 必须用后台 ctx，不能用 r.Context()。
	// 本请求返回后 r.Context() 立即被取消，而 OAuth 流程要活到用户在浏览器里
	// 完成授权（可能几十秒到几分钟）。用请求 ctx 会造成：授权页正常打开、
	// 用户也完成了授权，回调打回本机端口时流程已失效，浏览器报 ERR_CONNECTION_REFUSED。
	// 实测复现：从发起到回调只过了几秒，排除超时。
	flow, err := codearts.StartOAuthFlow(context.Background(), nil)
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "login_start_failed", err.Error())
		return
	}
	setLoginFlow(flow)
	go func(res <-chan codearts.LoginResult) {
		out := <-res
		if out.Err != nil {
			setLoginResultText("failed: " + out.Err.Error())
			log.Printf("WARN: [server] codearts login: %v", out.Err)
		} else if fp, serr := codearts.SaveLoginResult(out); serr != nil {
			setLoginResultText("save failed: " + serr.Error())
			log.Printf("ERR: [server] codearts login save: %v", serr)
		} else {
			setLoginResultText("ok: " + fp)
			log.Printf("[server] codearts login ok: %s", fp)
		}
		setLoginFlow(nil) // 流程终结：下次 start 重新起
	}(flow.Done)
	writeJSON(w, http.StatusOK, map[string]any{
		"login_url": flow.LoginURL,
		"port":      flow.Port,
		"pending":   true,
	})
}

// adminCodeartsLoginStatus 查询最近登录结果（APK 轮询用）。
func (h *Handler) adminCodeartsLoginStatus(w http.ResponseWriter, r *http.Request) {
	flow, text := snapshotLogin()
	// ★ pending 必须同时要求"监听还活着"，不能只看对象非 nil。
	//
	// 否则流程一死（超时预算耗尽 / srv.Close），面板会永远显示
	// "等待华为账号授权… Ns" 并把秒数一直往上加，用户以为在等授权，
	// 实际上那个端口早就不监听了 —— 比直接报错更误导。
	live := flow != nil && (flow.Alive == nil || flow.Alive())
	resp := map[string]any{
		"last_result": text,
		"pending":     live,
	}
	if live {
		resp["login_url"] = flow.LoginURL
	}
	writeJSON(w, http.StatusOK, resp)
}

// adminCodeartsCheckin 对全部 codearts 账号执行每日签到领取（APK 一键领取积分）。
func (h *Handler) adminCodeartsCheckin(w http.ResponseWriter, r *http.Request) {
	if codeartsMgr == nil {
		writeOpenAIError(w, http.StatusServiceUnavailable, "codearts_disabled", "codearts manager not configured")
		return
	}
	results := make([]map[string]any, 0)
	claimed, failed := 0, 0
	for _, st := range h.cfg.Pool.List() {
		if st.Realm != "codearts" {
			continue
		}
		acct := h.cfg.Pool.AuthByUID(st.UID)
		if acct == nil {
			continue
		}
		c := codearts.CredentialOf(acct)
		outcome := codeartsMgr.ClaimDailyCheckin(r.Context(), c)
		row := map[string]any{
			"uid":      st.UID,
			"nickname": st.Nickname,
			"kind":     outcome.Kind,
			"credit":   outcome.Credit,
		}
		if outcome.Message != "" {
			row["message"] = outcome.Message
		}
		switch outcome.Kind {
		case "claimed":
			claimed++
			// 领取成功把 credits 记入池（与 CN 签到同口径：签到解冻）。
		case "failed":
			failed++
		}
		results = append(results, row)
		log.Printf("[server] codearts checkin %s: %s %+v", logfmt.Label(st.UID, st.Nickname), outcome.Kind, outcome)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"claimed": claimed,
		"failed":  failed,
		"results": results,
	})
}

// adminCodeartsModels 拉取 CodeArts 模型列表（动态，任一 codearts 账号）。
func (h *Handler) adminCodeartsModels(w http.ResponseWriter, r *http.Request) {
	if codeartsMgr == nil {
		writeOpenAIError(w, http.StatusServiceUnavailable, "codearts_disabled", "codearts manager not configured")
		return
	}
	for _, st := range h.cfg.Pool.List() {
		if st.Realm != "codearts" {
			continue
		}
		acct := h.cfg.Pool.AuthByUID(st.UID)
		if acct == nil {
			continue
		}
		c := codearts.CredentialOf(acct)
		if !c.Usable() {
			continue
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		models, err := codeartsMgr.FetchModels(ctx, c)
		cancel()
		if err != nil {
			continue
		}
		writeJSON(w, http.StatusOK, map[string]any{"models": models, "count": len(models)})
		return
	}
	writeOpenAIError(w, http.StatusServiceUnavailable, "no_codearts_account", "no usable codearts account")
}

// adminCodeartsImport 手工导入 AK/SK 凭据，绕开浏览器授权。
//
// ★ 为什么必须有这条路径（不是"锦上添花的后门"）：
//
// CodeArts 的 OAuth 是**本地回调**设计（portal 授权后重定向到
// http://127.0.0.1:{port}/oauth/callback）。这在桌面浏览器上成立，但真机上
// 存在结构性障碍 —— 实测（用户录屏）手机浏览器打开华为云门户后**永远停在
// "登录中…"**：门户前端需要一套移动端浏览器不满足的运行环境，页面根本不渲染。
// 用户再怎么等、再怎么重试都拿不到 code，回调端口一直空等。
//
// 而华为云控制台本身就能签发 AK/SK（访问密钥），而且是**长期凭据**，
// 比 OAuth 拿到的临时 STS 更稳。既然用户手上能拿到这组值，网关就该接受它。
//
// 安全约束：
//   · 只接受 AK/SK 齐备 —— 这两要素是 SDK-HMAC-SHA256 的签名材料，缺任一项
//     都签不出请求。SecurityToken 是**可选**的（见下方说明）；
//   · 落盘复用 SaveAuthFile（0600 权限 + tmp/rename 原子写），账号池热加载；
//   · 响应体**不回显** SK/ST，只回 uid 与文件名 —— 避免密钥经面板日志/截图外泄。
//
// ★ SecurityToken 为什么从必填改为可选：
//
// 原实现要求三要素齐备，理由是"缺 ST 时签名请求必失败"。这个判断是错的——
// 它把「临时凭证」当成了唯一形态。华为云控制台「我的凭证 → 访问密钥」签发的
// 是**长期 AK/SK**：长期有效、不需要刷新，签名时**根本不该带** x-security-token
// 头（带了反而让服务端按临时凭证解析，回 401 APIG.0301 验签失败）。
// 强制要求 ST 等于把官方推荐的、也是手机端唯一可行的接入方式堵在门外。
func (h *Handler) adminCodeartsImport(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AccessKeyID     string `json:"access_key_id"`
		SecretAccessKey string `json:"secret_access_key"`
		SecurityToken   string `json:"security_token"`
		ExpiresAt       string `json:"expires_at"`
		UserName        string `json:"user_name"`
		UserID          string `json:"user_id"`
		DomainID        string `json:"domain_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "bad_request", "invalid JSON body: "+err.Error())
		return
	}
	ak := strings.TrimSpace(in.AccessKeyID)
	sk := strings.TrimSpace(in.SecretAccessKey)
	st := strings.TrimSpace(in.SecurityToken)
	if ak == "" || sk == "" {
		writeOpenAIError(w, http.StatusBadRequest, "missing_credential",
			"access_key_id / secret_access_key 必填"+
				"（华为云控制台「我的凭证 → 访问密钥」可生成长期 AK/SK；"+
				"security_token 仅在用临时凭证时提供，长期凭证留空即可）")
		return
	}
	c := &codearts.Credential{
		AccessKeyID:     ak,
		SecretAccessKey: sk,
		SecurityToken:   st,
		ExpiresAt:       strings.TrimSpace(in.ExpiresAt),
		UserName:        strings.TrimSpace(in.UserName),
		UserID:          strings.TrimSpace(in.UserID),
		DomainID:        strings.TrimSpace(in.DomainID),
	}
	fp, err := codearts.SaveAuthFile(c)
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "save_failed", err.Error())
		return
	}
	// uid 规则与 SaveAuthFile 内部一致（AK 末 8 位），回给面板用于定位账号。
	short := ak
	if len(short) > 8 {
		short = short[len(short)-8:]
	}
	// 只打 AK 前 4 位用于对账：完整 AK 已是敏感信息，SK/ST 更是绝不能进日志。
	head := ak
	if len(head) > 4 {
		head = head[:4]
	}
	log.Printf("[server] codearts import ok: ak=%s… uid=codearts-%s file=%s",
		head, short, filepath.Base(fp))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"uid":  "codearts-" + short,
		"file": filepath.Base(fp),
		"note": "凭据已写入并热加载进账号池；如未立即出现请在账号页点「刷新」。",
	})
}

// adminCodeartsRoutes 注册 codearts 管理端点（NewHandler AdminEnabled 时调用）。
// 与既有 admin/accounts/* 同款：路径注册而非 handler 内 404（未注册路由对探测
// 完全不可区分，注册后"带 key 得 401 / GET 得 405"会暴露管理面——预期行为）。
func registerCodeartsAdminRoutes(h *Handler) {
	h.mux.HandleFunc("POST /admin/codearts/login/start", h.withAuth(h.adminCodeartsLoginStart))
	h.mux.HandleFunc("GET /admin/codearts/login/status", h.withAuth(h.adminCodeartsLoginStatus))
	h.mux.HandleFunc("POST /admin/codearts/checkin", h.withAuth(h.adminCodeartsCheckin))
	h.mux.HandleFunc("GET /admin/codearts/models", h.withAuth(h.adminCodeartsModels))
	// 手机浏览器渲染不了华为云门户时的替代入口（见 adminCodeartsImport 注释）。
	h.mux.HandleFunc("POST /admin/codearts/import", h.withAuth(h.adminCodeartsImport))
}
