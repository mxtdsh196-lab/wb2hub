package server

// openai_domains_checkin.go 小浣熊 + LobsterAI 的签到与账号导入（3.77）。
//
// ── 为什么签到单独一个文件 ─────────────────────────────────────────
//
// 两个域的签到语义与 WorkBuddy 那条链**完全不同**：
//
//	WorkBuddy  ：POST /billing/meter/daily-checkin，一次调用给固定积分
//	小浣熊     ：GET /office/v3/setting_info（幂等副作用）+ 双首登奖励
//	LobsterAI ：slot → context → check_in 三步链（活动驱动）
//
// 混在 handler 里会让「签到到底打哪个接口」变得难读，所以独立成文件。
//
// ── CheckinOutcome 的三态语义（与既有域对齐）──────────────────────
//
//	CheckinOK      本次真的签到了（有新积分入账）
//	CheckinAlready 今天已经签过（幂等命中，不是失败）
//	CheckinSkipped 未接线/无凭据（配置问题，不是上游问题）
//	其它           失败（CheckinFail）
//
// ★「已签过」必须与「失败」分开：调度器每天跑多次（手动 + 定时），
// 把 already 记成 fail 会让面板天天报红。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/lobsterai"
	"workbuddy2api/internal/pool"
	"workbuddy2api/internal/scheduler"
	"workbuddy2api/internal/xiaohuanxiong"
	"time"
)

// XiaohuanxiongCheckinOne 单个小浣熊账号签到（供 scheduler.CheckinAll 内联）。
//
// 三步都做：每日发放 + 桌面首登 + 移动首登（见 xiaohuanxiong.CheckinAll）。
// 任一成功即算 OK —— 首登奖励是一次性的，老账号必然 already。
func XiaohuanxiongCheckinOne(ctx context.Context, p *pool.Pool, a *auth.Auth) scheduler.CheckinOutcome {
	oc := scheduler.CheckinOutcome{UID: a.UID, Nickname: a.Nickname}
	c, ok := xhxCredOf(a)
	if !ok {
		oc.Status, oc.Detail = scheduler.CheckinSkipped, "凭据不可用（需重新导入）"
		return oc
	}

	// 签到前先续期：access_token 过期时签到必然 401，续一下能救回来。
	h := &Handler{}
	c = h.ensureXhxCredential(ctx, a, c)

	client := &xiaohuanxiong.Client{}
	sum := client.CheckinAll(ctx, c.AccessToken)

	// 汇总明细成一行（面板直接显示）。
	detail := strings.Join(xiaohuanxiong.SortedDetail(sum.Detail), "; ")
	if sum.Balance != nil {
		detail = fmt.Sprintf("余额 %d（可用）/ %d（每日）/ %d（奖励）｜%s",
			sum.Balance.Available, sum.Balance.Daily, sum.Balance.Reward, detail)
	}
	oc.Detail = detail

	switch {
	case sum.OK && sum.GrantedPoints > 0:
		oc.Status = scheduler.CheckinOK
		log.Printf("[xiaohuanxiong] 签到 acct=%s 新增 %d 积分：%s",
			shortUID(a.UID), sum.GrantedPoints, detail)
	case sum.OK && sum.Already:
		oc.Status = scheduler.CheckinAlready
		log.Printf("[xiaohuanxiong] 已签到 acct=%s：%s", shortUID(a.UID), detail)
	case sum.OK:
		// 动作成功但没有新增（首登都领过、每日也已领）—— 按已签到处理。
		oc.Status = scheduler.CheckinAlready
	case sum.Err != nil:
		oc.Status = scheduler.CheckinFail
		oc.Detail = sum.Err.Error() + "｜" + detail
		log.Printf("WARN: [xiaohuanxiong] 签到失败 acct=%s: %v", shortUID(a.UID), sum.Err)
	default:
		oc.Status = scheduler.CheckinFail
		oc.Detail = "未知失败｜" + detail
	}
	return oc
}

// LobsteraiCheckinOne 单个 LobsterAI 账号签到（三步链）。
func LobsteraiCheckinOne(ctx context.Context, p *pool.Pool, a *auth.Auth) scheduler.CheckinOutcome {
	oc := scheduler.CheckinOutcome{UID: a.UID, Nickname: a.Nickname}
	c, ok := lobCredOf(a)
	if !ok {
		oc.Status, oc.Detail = scheduler.CheckinSkipped, "凭据不可用（需重新导入）"
		return oc
	}

	h := &Handler{}
	c = h.ensureLobCredential(ctx, a, c)

	client := &lobsterai.Client{}
	res, err := client.Checkin(ctx, c.AccessToken)
	if err != nil {
		oc.Status = scheduler.CheckinFail
		oc.Detail = err.Error()
		log.Printf("WARN: [lobsterai] 签到失败 acct=%s: %v", shortUID(a.UID), err)
		return oc
	}
	oc.Detail = res.Message
	if res.Activity != "" {
		oc.Detail += "（活动 " + res.Activity + "）"
	}
	if res.Already {
		oc.Status = scheduler.CheckinAlready
	} else if res.Granted {
		oc.Status = scheduler.CheckinOK
	} else {
		// 上游 200 但没明确 granted：保守算成功（不重复报失败）。
		oc.Status = scheduler.CheckinOK
	}
	// 顺带读一次余额，让面板能看到积分。
	if prof, perr := client.FetchProfile(ctx, c.AccessToken); perr == nil && prof.Credits > 0 {
		oc.Detail = fmt.Sprintf("积分 %d｜%s", prof.Credits, oc.Detail)
	}
	log.Printf("[lobsterai] 签到 acct=%s status=%v：%s", shortUID(a.UID), oc.Status, oc.Detail)
	return oc
}

// ── 账号导入端点 ────────────────────────────────────────────────────

// xhxImportRequest 小浣熊导入请求体。
//
// 两种用法：
//
//	{"token": "<access_token>"}                              只贴一个 token（最常见）
//	{"token": "...", "refresh_token": "...", "uid": "...", "nickname": "..."}
//
// token 可以是从浏览器 Cookie 里抄的 xhx_token，也可以是登录返回的
// access_token —— 实测两者是同一个 JWT，都能直接当 Bearer 用。
type xhxImportRequest struct {
	Token        string `json:"token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	UID          string `json:"uid,omitempty"`
	Nickname     string `json:"nickname,omitempty"`
}

// adminXiaohuanxiongImport POST /admin/xiaohuanxiong/import
//
// ── 为什么导入前必须验 token ───────────────────────────────────────
//
// 不验就落盘的话，用户贴错一个字符会得到一个"在池里但永远 401"的账号，
// 而面板看不出区别（账号列表里它长得和好号一样）。先打一次 user_info，
// 无效直接拒收 —— 与 monkeycode 导入验 Cookie 同一纪律。
func (h *Handler) adminXiaohuanxiongImport(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "bad_request", "read body: "+err.Error())
		return
	}
	var req xhxImportRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "bad_request",
			"请求体不是合法 JSON（期望 {token, refresh_token?, uid?}）: "+err.Error())
		return
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		writeOpenAIError(w, http.StatusBadRequest, "bad_request", "token 不能为空")
		return
	}
	// 容错：用户可能连 "xhx_token=" 前缀或 "Bearer " 一起贴进来。
	token = strings.TrimPrefix(token, "Bearer ")
	token = strings.TrimPrefix(token, "bearer ")
	token = strings.TrimPrefix(token, "xhx_token=")
	token = strings.TrimSpace(token)

	ctx := r.Context()
	client := &xiaohuanxiong.Client{}

	// ① 验 token（user_info 是最轻的探针，且能顺带拿到 uid/nickname）。
	info, err := client.FetchUserInfo(ctx, token)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_token",
			"token 校验失败（上游拒绝）："+err.Error())
		return
	}

	// ② 换业务会话（积分类接口认 cookie；失败不阻断）。
	sessionCookie := ""
	if sess, ok := client.ConfirmSession(ctx, token); ok {
		sessionCookie = sess
	}

	// ③ uid：优先用上游给的 id，其次用户填的，最后按 token 哈希。
	uid := strings.TrimSpace(info.ID)
	if uid == "" {
		uid = strings.TrimSpace(req.UID)
	}
	if uid == "" {
		uid = "xhx-" + shortHash(token)
	}
	nick := strings.TrimSpace(info.Name)
	if nick == "" {
		nick = strings.TrimSpace(req.Nickname)
	}
	if nick == "" {
		nick = "小浣熊 " + maskTail(uid)
	}
	if !safeUIDForFilename(uid) {
		writeOpenAIError(w, http.StatusBadRequest, "bad_request",
			fmt.Sprintf("uid 含非法字符（不允许路径分隔符）：%q", uid))
		return
	}

	// ④ 组装凭据段。
	cred := xhxCredential{
		AccessToken:   token,
		RefreshToken:  strings.TrimSpace(req.RefreshToken),
		SessionCookie: sessionCookie,
		UID:           uid,
		Nickname:      nick,
	}
	// 没有显式给 refresh_token 时，把 token 本身当 refresh 用。
	//
	// ★为什么这样安全：小浣熊的 access/refresh 实测是同一个 JWT，用它续期能
	// 成功。但**必须记在单独的字段里** —— 如果哪天上游改成真轮换，我们拿旧
	// access 去刷会失败并如实报错（而不是悄悄把用户的官方客户端顶掉）。
	if cred.RefreshToken == "" {
		cred.RefreshToken = token
	}
	// 解析 JWT 的 exp 作为到期时刻（解析不了就留 0 = 未知）。
	cred.ExpiresAt = jwtExp(token)

	credRaw, merr := json.Marshal(cred)
	if merr != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "internal", "marshal credential: "+merr.Error())
		return
	}

	a := &auth.Auth{
		UID:      uid,
		Nickname: nick,
		Domain:   "xiaohuanxiong.com",
		FilePath: h.authFilePath(uid),
	}
	a.SetRealmForCompat("xiaohuanxiong")
	a.SetXiaohuanxiongRaw(credRaw)
	if err := a.SaveAtomic(); err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "save_failed", err.Error())
		return
	}

	log.Printf("panel: import xiaohuanxiong %s realm=%s", logfmtLabel(uid, nick), a.Realm())
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"uid":          uid,
		"nickname":     nick,
		"realm":        a.Realm(),
		"phone":        maskPhone(info.Phone),
		"session_ok":   sessionCookie != "",
		"has_refresh":  cred.RefreshToken != "",
		"expires_at":   cred.ExpiresAt,
		"gateway_hint": "已导入。重启网关或等热加载后生效；建议到账号页点一次「签到」领每日积分。",
	})
}

// lobImportRequest LobsterAI 导入请求体。
//
// ★五个归因字段是续期的硬要求。允许用户只贴 token（此时**不能**自动续期，
// 到期需重新导入），但会在返回里明确提示 —— 不让用户以为能一直用。
type lobImportRequest struct {
	Token string `json:"token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	FirstKeyfrom string `json:"first_keyfrom,omitempty"`
	LatestKeyfrom string `json:"latest_keyfrom,omitempty"`
	UUID string `json:"uuid,omitempty"`
	UserID int `json:"user_id,omitempty"`
	Nickname string `json:"nickname,omitempty"`
	// ★3.85 UrsCookie网易通行证 cookie（NTES_YD_SESS）。
	//
	//给了它就不必给 token：网关自己调 exchange→callback换出
	// lobsterai_web_session，并把通行证存进凭据，之后**自动续期**。
	//这是没有电脑时的唯一可行路径（桌面客户端 token在 SQLite里）。
	UrsCookie string `json:"urs_cookie,omitempty"`
	// WebCookie已经是现成的 lobsterai_web_session值（可整段 cookie）。
	//与 UrsCookie二选一：这个只能用30天，不能自动续。
	WebCookie string `json:"web_cookie,omitempty"`
}

// adminLobsteraiImport POST /admin/lobsterai/import
func (h *Handler) adminLobsteraiImport(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "bad_request", "read body: "+err.Error())
		return
	}
	var req lobImportRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "bad_request",
			"请求体不是合法 JSON（期望 {token, refresh_token?, first_keyfrom?, ...}）: "+err.Error())
		return
	}
	token := strings.TrimSpace(req.Token)
	ursCookie := strings.TrimSpace(req.UrsCookie)
	webCookie := strings.TrimSpace(req.WebCookie)

	// ★3.85：先处理 cookie形态（没有电脑时唯一可行路径）。
	//
	//三种输入优先级：urs_cookie > web_cookie > token。
	// urs_cookie最好（能自动续期），web_cookie次之（30天），token需客户端。
	var webSessionExp int64
	if token == "" {
		client := &lobsterai.Client{}
		ctx := r.Context()
		if ursCookie != "" {
			sess, serr := client.RefreshWebSession(ctx, ursCookie)
			if serr != nil {
				writeOpenAIError(w, http.StatusBadRequest, "invalid_urs_cookie",
					"网易通行证换发 session失败："+serr.Error())
				return
			}
			token = "ck:" + sess.CookieString()
			webSessionExp = sess.ExpiresAt.Unix()
		} else if webCookie != "" {
			//允许用户贴整段 cookie，这里归一化成只保留 session那一段。
			ck := webCookie
			if strings.Contains(ck, "lobsterai_web_session=") {
				for _, seg := range strings.Split(ck, ";") {
					if strings.Contains(seg, "lobsterai_web_session=") {
						ck = strings.TrimSpace(seg)
						break
					}
				}
			} else if !strings.Contains(ck, "=") {
				ck = "lobsterai_web_session=" + ck
			}
			token = "ck:" + ck
			webSessionExp = time.Now().Add(lobsterai.WebSessionTTL).Unix()
		}
	}

	if token == "" {
		writeOpenAIError(w, http.StatusBadRequest, "bad_request",
			"token不能为空（或用 urs_cookie / web_cookie导入）")
		return
	}
	token = strings.TrimPrefix(token, "Bearer ")
	token = strings.TrimSpace(token)

	ctx := r.Context()
	client := &lobsterai.Client{}

	// ① 验 token：拉一次模型目录（最轻的有意义探针，且能验证能力头是否生效）。
	models, err := client.FetchModels(ctx, token)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_token",
			"token 校验失败（上游拒绝）："+err.Error())
		return
	}

	// ② 账号标识：优先 uuid，其次 token 哈希。
	uid := strings.TrimSpace(req.UUID)
	if uid == "" {
		uid = "lob-" + shortHash(token)
	}
	nick := strings.TrimSpace(req.Nickname)
	if nick == "" {
		nick = "LobsterAI " + maskTail(uid)
	}
	if !safeUIDForFilename(uid) {
		writeOpenAIError(w, http.StatusBadRequest, "bad_request",
			fmt.Sprintf("uuid 含非法字符（不允许路径分隔符）：%q", uid))
		return
	}

	cred := lobCredential{
		AccessToken: token,
		RefreshToken: strings.TrimSpace(req.RefreshToken),
		// ★3.85：cookie模式的过期时刻来自换发（30天），Bearer来自 JWT。
		ExpiresAt: func() int64 {
			if webSessionExp >0 {
				return webSessionExp
			}
			return jwtExp(token)
		}(),
		FirstKeyfrom: strings.TrimSpace(req.FirstKeyfrom),
		LatestKeyfrom: strings.TrimSpace(req.LatestKeyfrom),
		UUID: strings.TrimSpace(req.UUID),
		UserID: req.UserID,
		Nickname: nick,
		UrsCookie: ursCookie,
		WebSession: strings.HasPrefix(token, "ck:"),
	}
	credRaw, merr := json.Marshal(cred)
	if merr != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "internal", "marshal credential: "+merr.Error())
		return
	}

	a := &auth.Auth{
		UID:      uid,
		Nickname: nick,
		Domain:   "lobsterai-server.youdao.com",
		FilePath: h.authFilePath(uid),
	}
	a.SetRealmForCompat("lobsterai")
	a.SetLobsteraiRaw(credRaw)
	if err := a.SaveAtomic(); err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "save_failed", err.Error())
		return
	}

	// 续期能力判定：五字段齐全才算「可自动续期」。
	// ★3.85：网页版 cookie模式的可续期判据不同 ——存了网易通行证就能无限换发。
	canRefresh := cred.UrsCookie != "" ||
		(cred.RefreshToken != "" && cred.FirstKeyfrom != "" && cred.UUID != "")
	hint := "已导入。"
	if canRefresh {
		hint += "续期字段齐全，可自动续期。"
	} else {
		hint += "⚠ 缺 first_keyfrom/uuid/refresh_token —— 到期后需重新导入（不能自动续期）。"
	}

	log.Printf("panel: import lobsterai %s realm=%s models=%d canRefresh=%v",
		logfmtLabel(uid, nick), a.Realm(), len(models), canRefresh)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"uid":          uid,
		"nickname":     nick,
		"realm":        a.Realm(),
		"models":       len(models),
		"can_refresh":  canRefresh,
		"expires_at":   cred.ExpiresAt,
		"gateway_hint": hint,
	})
}

// ── 小工具 ──────────────────────────────────────────────────────────

// jwtExp 从 JWT 里读 exp（不验签，只取展示/续期用的到期时刻）。
//
// 解析失败返回 0（= 未知）。绝不因此拒收账号 —— 有的 token 不是 JWT。
func jwtExp(token string) int64 {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return 0
	}
	// base64url 补 padding
	seg := parts[1]
	if m := len(seg) % 4; m != 0 {
		seg += strings.Repeat("=", 4-m)
	}
	seg = strings.NewReplacer("-", "+", "_", "/").Replace(seg)
	dec, err := base64.URLEncoding.DecodeString(seg)
	if err != nil {
		return 0
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(dec, &claims); err != nil {
		return 0
	}
	return claims.Exp
}

// maskTail 取 uid 末 4 位做显示后缀（不给完整 uid 时用）。
func maskTail(s string) string {
	if len(s) <= 4 {
		return s
	}
	return s[len(s)-4:]
}

// maskPhone 手机号打码（中间四位星号）。空串原样返回。
func maskPhone(s string) string {
	s = strings.TrimSpace(s)
	if len(s) < 7 {
		return s
	}
	return s[:3] + "****" + s[len(s)-2:]
}

// authFilePath 拼 auth 文件路径。
//
// 与既有域同一命名规则（workbuddy-<uid>.json），保证 LoadDir 的 glob 能扫到。
func (h *Handler) authFilePath(uid string) string {
	return h.cfg.AuthDir + "/workbuddy-" + uid + ".json"
}

// logfmtLabel 日志标签（uid8 + 昵称），与其它域同口径。
func logfmtLabel(uid, nick string) string {
	if len(uid) > 8 {
		uid = uid[:8]
	}
	if nick == "" {
		return uid
	}
	return uid + "/" + nick
}
