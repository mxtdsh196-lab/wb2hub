package codearts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"workbuddy2api/internal/androidtls"
	"workbuddy2api/internal/auth"
)

// Manager CodeArts 凭据域管理器：持有 auth.Auth 指针（Realm()==codearts 的账号），
// 负责凭据过期判定、静默刷新（refresh_token → AK/SK/ST）、签名出站与账号目录写回。
//
// 双形态并存（对齐上游 dsh-codearts-auth 两步式登录 + 老 ticket 流程）：
//   - 新式 IAM OAuth：code_verifier + dpop_private_key_jwk 齐备 → 刷新走 /v1/oauth2/tokens
//   - 无刷新材料（手动导入凭据）：不可静默续期，过期后仅报错提示重新登录
type Manager struct {
	// HTTP 短 RPC 客户端（refresh/credits/models）。
	HTTP *http.Client
	// mu 保护 lastRefreshError 这个 map（并发读写会 panic）。
	//
	// ★ 3.10 修正：它**不再**用来串行化刷新流程。
	//
	// 原实现用 m.mu 包住整个 Refresh（含一次 30s 超时的 HTTPS 请求），
	// 而注释写的是「串行化刷新（同账号并发请求只触发一次刷新）」——
	// **语义与实现不符**：全局锁会连**不同账号**也串起来。
	// 后果：一个账号的 refresh 卡住（HTTP 超时 30s），其它所有 codearts 账号
	// 的请求都跟着阻塞 30 秒；账号越多、尾延迟越差。
	//
	// 现在改用 per-uid 锁（refreshLocks），语义与 qoder 的 qoderRefreshLocks 一致：
	// 同账号并发只刷一次，不同账号互不阻塞。m.mu 退化为只保护错误表。
	mu sync.Mutex

	// refreshLocks 每账号一把锁，防同账号并发重复刷新。
	//
	// 为什么必须防：上游 refresh_token 被消费后会轮换，两个并发请求若同时
	// 拿同一条 RT 去换，第一个成功、第二个必然失败（且可能触发反重放把整条
	// 链作废）—— 与 WorkBuddy 那边是同一个机理，只是端点不同。
	//
	// 用 sync.Map 而非全局锁：不同账号的续期必须互不阻塞。
	refreshLocks sync.Map // map[string]*sync.Mutex

	// lastRefreshError 每账号最近一次刷新错误（观测用；uid → err）。
	lastRefreshError map[string]string
}

// lockFor 取某账号的刷新锁。
func (m *Manager) lockFor(uid string) *sync.Mutex {
	v, _ := m.refreshLocks.LoadOrStore(uid, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// NewManager 构建管理器（HTTP nil 时用**已挂 Android 根证书池**的 30s 客户端）。
//
// ★ 为什么不能用裸 `&http.Client{...}`（2.27 修）：CodeArts 的 refresh/credits/models
// 全是 HTTPS（codearts.huaweicloud.com）。裸 client 走 Go 默认 transport，而其根证书池
// 在 Android 上是空的（静态二进制无内置 CA，Go 只认 Linux 传统路径）→
// 所有请求报 "certificate signed by unknown authority"。
// 实测调用方传的就是 nil（`codearts.NewManager(nil)`），所以这条兜底路径**必然走到**。
// androidtls.NewClient 是该问题的权威构造函数。
func NewManager(httpClient *http.Client) *Manager {
	if httpClient == nil {
		httpClient = androidtls.NewClient(30*time.Second, nil)
	}
	return &Manager{HTTP: httpClient, lastRefreshError: map[string]string{}}
}

// CredentialOf 从 auth.Auth 的 codearts 段提取凭据（无段/空 → nil）。
// 导出面：server 层分流用；包内 credentialOf 同义。
func CredentialOf(a *auth.Auth) *Credential {
	if a == nil {
		return nil
	}
	raw := a.CodeartsRaw()
	if len(raw) == 0 {
		return nil
	}
	c, err := parseCredentialJSON(raw)
	if err != nil {
		return nil
	}
	return c
}

// NeedsRefresh 报告凭据是否将在 within 内过期（或已过期/无 expiry）。
//
// 长期 AK/SK 无过期语义也无刷新材料 → 恒 false：既不该被判定为待刷新
// （会导致每个请求都触发一次注定失败的 Refresh），也不该被判为已失效
// （ExpiresAtTime 对长期凭证返回远未来时间，这里显式短路让意图更清楚）。
func (m *Manager) NeedsRefresh(a *auth.Auth, within time.Duration) bool {
	c := CredentialOf(a)
	if c == nil {
		return false // 无凭据 = 非 codearts 账号，不参与刷新
	}
	if c.IsLongTerm() {
		return false // 长期凭证不会过期，无需刷新
	}
	return time.Now().Add(within).Unix() >= c.ExpiresAtTime().Unix()
}

// Refreshable 报告该账号凭据是否具备静默续期材料（可走 Refresh）。
// 长期 AK/SK 与手工导入的临时凭证都没有 refresh_token，不可续期。
func (m *Manager) Refreshable(a *auth.Auth) bool {
	c := CredentialOf(a)
	if c == nil {
		return false
	}
	return c.RefreshToken != "" && c.CodeVerifier != "" && c.DpopPrivateJwk != nil
}

// Refresh 静默刷新一次凭据：refresh_token + code_verifier + DPoP 密钥 → 新
// AK/SK/SecurityToken，原子写回 auth 文件（账号池热加载自动生效）。
// Refresh 用 refresh_token 换一套新 STS 凭据（AK/SK/SecurityToken）。
//
// ★ 3.10：必须**同时写内存和磁盘**。原实现只 SaveAuthFile（写盘），
// 内存里的 auth.Auth.CodeartsRaw 保持旧值 —— 而 CredentialOf 读的正是内存：
//
//	CredentialOf(a) → a.CodeartsRaw() → 内存 RawMessage
//
// 于是 realm_handler.go:52-59 那段「临近过期 → Refresh → 重新取凭据」的实际
// 效果是：
//
//  1. NeedsRefresh 判真（旧凭据快过期）
//  2. Refresh 成功，新凭据只落到磁盘
//  3. c = CredentialOf(acct)  ← 读内存，仍是**旧的**
//  4. 拿旧凭据请求 → 上游 401
//  5. 走 ChatAuthRetryable → 再 Refresh 一次（Refreshable 也读旧值，仍为 true）
//
// 表现出来就是「每次请求都续期一次、且续完还是用旧票」；配合上游对
// refresh_token 的反重放（被消费后再用会作废整条链），足以把好号刷死。
// 这与 3.00 修的 WorkBuddy「刷新成功但只在内存／只在磁盘」是同一类缺陷，
// 只是方向相反：那边是内存新、磁盘旧；这边是磁盘新、内存旧。
//
// 顺序：先写内存（SetCodeartsRaw），再写磁盘。
// 这样即使磁盘失败，本次请求已经能用新凭据（内存生效）；而 error 仍会
// 如实返回，让调用方知道「重启后会退回旧凭据」这个风险。
func (m *Manager) Refresh(a *auth.Auth) error {
	c := CredentialOf(a)
	if c == nil {
		return fmt.Errorf("codearts: no credential on account")
	}
	if !m.Refreshable(a) {
		// 长期 AK/SK 不走这里：它无 refresh_token 也不需要续期。
		// 走到这里说明是「临时凭证却缺刷新材料」的异常态，只能重新登录。
		return fmt.Errorf("codearts: refresh materials missing (re-login required)")
	}
	// m.lockFor 只锁**本账号**：不同账号的续期必须互不阻塞（见 lockFor 注释）。
	// 全局锁会让一个账号的 30s HTTP 超时拖住所有 codearts 账号。
	lock := m.lockFor(a.UID)
	lock.Lock()
	defer lock.Unlock()

	// ★ 双重检查：等锁期间可能已被同账号的另一个请求续过。
	// 不做这一步的话，N 个等待者会依次拿同一个旧 refresh_token 去换，
	// 第 2 个开始就全失败（RT 已被第 1 个消费）。
	//
	// 判据：内存里的 AK 已经变了 = 别人换过了 → 直接复用，不再打上游。
	if latest := CredentialOf(a); latest != nil && latest.AccessKeyID != "" &&
		latest.AccessKeyID != c.AccessKeyID {
		m.setRefreshError(a.UID, "")
		return nil
	}

	form := urlValues{m: map[string]string{
		"client_id":     ClientID,
		"code_verifier": c.CodeVerifier,
		"grant_type":    GrantRefreshToken,
		"refresh_token": c.RefreshToken,
	}}
	tc := &tokenClient{HTTP: m.HTTP, KeyPair: c.DpopPrivateJwk}
	token, err := tc.requestToken(form.values())
	if err != nil {
		m.setRefreshError(a.UID, err.Error())
		return err
	}
	fresh := credentialFromTokenResponse(token, PkcePair{CodeVerifier: c.CodeVerifier}, c.DpopPrivateJwk)
	fresh.DomainID = c.DomainID
	fresh.UserID = c.UserID
	fresh.UserName = c.UserName
	m.setRefreshError(a.UID, "")

	// ① 内存优先：让本次请求立即可用新凭据。
	//    Marshal 失败极少见（纯结构体），但不静默：返回错误且不写盘，
	//    避免「内存没更新、磁盘却被更新」的新的不一致。
	raw, mErr := json.Marshal(fresh)
	if mErr != nil {
		return fmt.Errorf("codearts: marshal refreshed credential: %w", mErr)
	}
	a.SetCodeartsRaw(raw)

	// ② 再落盘。失败时内存已生效，error 如实返回（调用方据此告警）。
	if _, sErr := SaveAuthFile(fresh); sErr != nil {
		return fmt.Errorf("codearts: save refreshed credential (memory updated, disk failed): %w", sErr)
	}
	return nil
}

// setRefreshError 写/清某账号的最近刷新错误（空串 = 清除）。
//
// ★ 3.10：必须加 m.mu —— 原实现直接 `m.lastRefreshError[uid] = ...` /
// `delete(m.lastRefreshError, uid)`，而它是普通 map。并发刷新不同账号时
// 会 **panic: concurrent map writes**（Go 的 map 非并发安全）。
// 原代码用一把全局锁包住整个 Refresh 顺带保护了它，但那个锁同时是
// 「所有账号串行」的根源（见 Manager.mu 的注释）。拆开之后必须显式保护。
func (m *Manager) setRefreshError(uid, msg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastRefreshError == nil {
		m.lastRefreshError = map[string]string{}
	}
	if msg == "" {
		delete(m.lastRefreshError, uid)
		return
	}
	m.lastRefreshError[uid] = msg
}

// LastRefreshError 返回该账号最近一次刷新错误（空 = 无错误）。
func (m *Manager) LastRefreshError(uid string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastRefreshError[uid]
}

// signedRequest 发起一次带签名的 GET/POST 请求（chat/credits/models 共用）。
// unsignedHeaders 签名后追加（不参与签名计算）；extraSignedHeaders 参与签名。
func (m *Manager) signedRequest(ctx context.Context, method, url string, c *Credential, body []byte,
	unsignedHeaders, extraSignedHeaders map[string]string) (*http.Response, error) {
	headers, err := SignRequestHuawei(c.AccessKeyID, c.SecretAccessKey, c.SecurityToken, method, url, body, extraSignedHeaders)
	if err != nil {
		return nil, err
	}
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rdr)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		if k != "Host" {
			req.Header[k] = v
		}
	}
	for k, v := range unsignedHeaders {
		req.Header.Set(k, v)
	}
	return m.HTTP.Do(req)
}

// snapEnvelope ops/* 与 statistics/plugin 双形态信封解包：
//   - ops/*：{ code, message, data }，code != 0 即业务失败
//   - statistics/plugin：裸对象（无 code 字段）
func snapEnvelope(body []byte) (map[string]any, int, string, bool) {
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, 0, "请求失败或响应无法解析", false
	}
	if code, ok := raw["code"].(float64); ok {
		if code != 0 {
			msg, _ := raw["message"].(string)
			if msg == "" {
				msg, _ = raw["msg"].(string)
			}
			if msg == "" {
				msg = fmt.Sprintf("业务码 %d", int(code))
			}
			return nil, int(code), msg, false
		}
		if data, ok := raw["data"].(map[string]any); ok {
			return data, 0, "", true
		}
		return nil, int(code), "响应缺少 data 字段", false
	}
	return raw, 0, "", true // 裸对象形态
}

// describeHTTPFailure 非 2xx 响应整理为带服务端原因的说明。
func describeHTTPFailure(status int, text string) string {
	var parsed struct {
		ErrorCode string `json:"error_code"`
		ErrorMsg  string `json:"error_msg"`
	}
	if err := json.Unmarshal([]byte(text), &parsed); err == nil && (parsed.ErrorCode != "" || parsed.ErrorMsg != "") {
		return fmt.Sprintf("HTTP %d：%s %s", status, parsed.ErrorCode, parsed.ErrorMsg)
	}
	trimmed := strings.TrimSpace(text)
	if len(trimmed) > 200 {
		trimmed = trimmed[:200]
	}
	if trimmed != "" {
		return fmt.Sprintf("HTTP %d：%s", status, trimmed)
	}
	return fmt.Sprintf("HTTP %d", status)
}

// snapHeaders 所有 snap-access 请求共用的附加头（签名后追加，不参与签名计算）。
// 实测：Agent-Type 进入 SignedHeaders 会被 401 APIG.0301 拒绝；签名后追加则 200。
func snapHeaders() map[string]string {
	return map[string]string{
		"Agent-Type": "PromptCenter",
		"X-Language": "zh-cn",
	}
}

// FetchModels 拉取 CodeArts 内置模型列表（snap-access /v1/model/builtin +
// opengw gateway/config 合并去重），失败时返回错误（调用方决定是否兜底静态表）。
func (m *Manager) FetchModels(ctx context.Context, c *Credential) ([]string, error) {
	if !c.Usable() {
		return nil, fmt.Errorf("codearts: credential not usable")
	}
	out := make([]string, 0)
	seen := map[string]bool{}

	fetch := func(url string, extra map[string]string, path []string) {
		resp, err := m.signedRequest(ctx, "GET", url, c, nil, extra, nil)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return
		}
		var body json.RawMessage
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			return
		}
		items := extractArray(body, path)
		for _, it := range items {
			obj, ok := it.(map[string]any)
			if !ok {
				continue
			}
			rawID, _ := obj["model_id"].(string)
			if rawID == "" {
				continue
			}
			id := normalizeModelId(rawID)
			// 过滤视觉（VL）多模态模型：上下文小、不支持工具调用。
			if strings.Contains(id, "-VL-") || strings.HasSuffix(id, "-VL") {
				continue
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
	}

	// 1. opengw gateway/config — benefit 模型（glm-5.3-flash 等）。
	fetch(OpenGWGatewayConfigURL, nil, []string{"result", "models"})
	// 2. snap-access /v1/model/builtin — 常规模型（GLM-5.2、openpangu 等）。
	fetch(SnapModelBuiltinURL, map[string]string{"Content-Type": "application/json"}, []string{"builtinModels"})

	if len(out) == 0 {
		return nil, fmt.Errorf("codearts: no models fetched")
	}
	sort.Strings(out)
	return out, nil
}

// extractArray 从 JSON 沿路径指针取数组。
func extractArray(raw json.RawMessage, path []string) []any {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	for _, key := range path {
		obj, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = obj[key]
	}
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	return arr
}

// urlValues 简易 url.Values 包装（预留结构化）。
type urlValues struct{ m map[string]string }

func (u urlValues) values() (out map[string][]string) {
	out = map[string][]string{}
	for k, v := range u.m {
		out[k] = []string{v}
	}
	return
}
