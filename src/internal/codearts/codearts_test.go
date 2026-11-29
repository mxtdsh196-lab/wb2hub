package codearts

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"workbuddy2api/internal/auth"
)

// TestSignRequestHuaweiCanonical 签名头结构与 canonical 顺序验证：
// Authorization 必须含 SDK-HMAC-SHA256 Access/SignedHeaders/Signature 三段，
// SignedHeaders 按字典序（content-type < host < x-sdk-content-sha256 < x-sdk-date < x-security-token）。
func TestSignRequestHuaweiCanonical(t *testing.T) {
	headers, err := SignRequestHuawei("AKTEST", "SKTEST", "STTOKEN", "POST",
		"https://snap-access.cn-north-4.myhuaweicloud.com/api/v2/chat/completions",
		[]byte(`{"model":"GLM-5.2"}`), nil)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	authz := headers.Get("Authorization")
	if !strings.HasPrefix(authz, "SDK-HMAC-SHA256 Access=AKTEST,") {
		t.Fatalf("Authorization prefix wrong: %s", authz)
	}
	if !strings.Contains(authz, "SignedHeaders=content-type;host;x-sdk-content-sha256;x-sdk-date;x-security-token,") {
		t.Fatalf("SignedHeaders order wrong: %s", authz)
	}
	if !strings.Contains(authz, "Signature=") {
		t.Fatalf("Signature missing: %s", authz)
	}
	if headers.Get("x-sdk-date") == "" || headers.Get("x-sdk-content-sha256") == "" {
		t.Fatal("x-sdk-date / x-sdk-content-sha256 missing")
	}
	if headers.Get("host") != "snap-access.cn-north-4.myhuaweicloud.com" {
		t.Fatalf("host wrong: %s", headers.Get("host"))
	}
}

// TestSignRequestHuaweiMaasType maas_type: benefit 头必须参与签名
//（glm-5.3-flash 必需，缺失后端 404 model not registered）。
func TestSignRequestHuaweiMaasType(t *testing.T) {
	headers, err := SignRequestHuawei("AK", "SK", "ST", "POST",
		"https://snap-access.cn-north-4.myhuaweicloud.com/api/v2/chat/completions",
		[]byte(`{}`), map[string]string{"maas_type": "benefit"})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if !strings.Contains(headers.Get("Authorization"), "maas_type") {
		t.Fatalf("maas_type not in SignedHeaders: %s", headers.Get("Authorization"))
	}
	if headers.Get("maas_type") != "benefit" {
		t.Fatalf("maas_type header wrong: %s", headers.Get("maas_type"))
	}
}

// TestSignRequestHuaweiGetNoContentType GET 请求（排队轮询）无 content-type。
func TestSignRequestHuaweiGetNoContentType(t *testing.T) {
	headers, err := SignRequestHuawei("AK", "SK", "ST", "GET",
		"https://snap-access.cn-north-4.myhuaweicloud.com/api/v1/queue/status?model=GLM-5.2",
		nil, nil)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if headers.Get("Content-Type") != "" && headers.Get("content-type") != "" {
		t.Fatal("GET request should not have content-type")
	}
}

// TestGeneratePkcePair PKCE 配对：challenge 为 verifier 的 S256。
func TestGeneratePkcePair(t *testing.T) {
	pkce := GeneratePkcePair()
	if len(pkce.CodeVerifier) == 0 || len(pkce.CodeChallenge) == 0 {
		t.Fatal("pkce fields empty")
	}
	if pkce.CodeVerifier == pkce.CodeChallenge {
		t.Fatal("challenge must differ from verifier")
	}
	// base64url 无填充。
	if strings.Contains(pkce.CodeVerifier, "=") || strings.Contains(pkce.CodeChallenge, "=") {
		t.Fatal("base64url padding not allowed")
	}
}

// TestDpopKeyPairRoundtrip DPoP 密钥对往返：JWK 重建后可签发。
func TestDpopKeyPairRoundtrip(t *testing.T) {
	kp, err := GenerateDpopKeyPair()
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if kp.Kty != "EC" || kp.Crv != "P-256" || kp.D == "" || kp.X == "" || kp.Y == "" {
		t.Fatalf("jwk fields wrong: %+v", kp)
	}
	jws, err := SignDpopJws(kp, "POST", STSTokenEndpoint)
	if err != nil {
		t.Fatalf("sign dpop: %v", err)
	}
	// JWS 三段：header.payload.signature；header 是 base64url，需解码后验证。
	parts := strings.Split(jws, ".")
	if len(parts) != 3 {
		t.Fatalf("jws should have 3 parts: %d", len(parts))
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decode jws header: %v", err)
	}
	header := string(headerBytes)
	if !strings.Contains(header, `"alg":"ES256"`) || !strings.Contains(header, `"typ":"dpop+jwt"`) {
		t.Fatalf("jws header wrong: %s", header)
	}
	if !strings.Contains(header, `"crv":"P-256"`) {
		t.Fatalf("jwk crv missing: %s", header)
	}
}

// TestNormalizeModelId 日期版本后缀剥离（对齐上游：末尾 -NNNN 4 位数字才去，
// 仅匹配长度 >5 的 id；glm-5.3-flash 等无后缀 id 不动）。
func TestNormalizeModelId(t *testing.T) {
	cases := map[string]string{
		"deepseek-v4-flash-0731": "deepseek-v4-flash",
		"deepseek-v4-flash":      "deepseek-v4-flash",
		"glm-5.3-flash":          "glm-5.3-flash",
		"GLM-5.2":                "GLM-5.2",
		"openpangu-2.0-pro":      "openpangu-2.0-pro",
		"model-12345":            "model-12345", // 后缀 "12345" 非 -NNNN 形，不去
		"ab-1234":                "ab",          // 长度 7 >5，后缀 -1234 → 去
		"a-1234":                 "a",           // 长度 6 >5，去
		"abcde":                  "abcde",       // 长度 5 不进判定
		"model-123":              "model-123",   // 3 位数字不去
	}
	for in, want := range cases {
		if got := normalizeModelId(in); got != want {
			t.Errorf("normalizeModelId(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestSseQueueErrorCode SSE 内嵌排队/限流错误码判定。
func TestSseQueueErrorCode(t *testing.T) {
	queueCases := []string{
		"TM.00001041",
		"InferHub.ModelArts.81111.429",
		"rate_limit",
		"排队中",
		"too many requests",
	}
	for _, code := range queueCases {
		if !IsSseQueueErrorCode(code) {
			t.Errorf("IsSseQueueErrorCode(%q) should be true", code)
		}
	}
	if IsSseQueueErrorCode("InferHub.002002009.404") {
		t.Error("model-not-registered should not be queue error")
	}
}

// TestParseSseEvent SSE 事件解析（text/error_code）。
func TestParseSseEvent(t *testing.T) {
	ev := ParseSseEvent([]byte(`{"text":"hello","error_code":"","error_msg":""}`))
	if ev.Text != "hello" || ev.ErrorCode != "" {
		t.Fatalf("event parse wrong: %+v", ev)
	}
	ev2 := ParseSseEvent([]byte(`{"text":"[DONE]","error_code":"TM.00001041","error_msg":"busy"}`))
	if ev2.ErrorCode != "TM.00001041" || ev2.ErrorMsg != "busy" {
		t.Fatalf("event parse wrong: %+v", ev2)
	}
}

// TestChatQueueRetryable / TestChatAuthRetryable 排队与鉴权重试判定。
func TestChatRetryable(t *testing.T) {
	if !ChatQueueRetryable(400, "TM.00001041 concurrent session limit") {
		t.Error("TM.00001041 should be queue retryable")
	}
	if ChatQueueRetryable(200, "ok") {
		t.Error("200 should not be queue retryable")
	}
	if !ChatAuthRetryable(401, `{"error_code":"APIG.0602"}`) {
		t.Error("401 should be auth retryable")
	}
	if !ChatAuthRetryable(200, "APIG.0602 invalid token") {
		t.Error("APIG.0602 body should be auth retryable")
	}
	if ChatAuthRetryable(200, "fine") {
		t.Error("200 fine should not be auth retryable")
	}
}

// TestBuildOAuthLoginUrl portal 授权 URL 参数对齐（code_challenge_method=SHA-256，
// 不含 auth_callback_url——多余参数会被 portal 视为异常回退旧流程）。
func TestBuildOAuthLoginUrl(t *testing.T) {
	pkce := PkcePair{CodeChallenge: "challenge123"}
	url := BuildOAuthLoginUrl(12345, pkce, "ticket456")
	for _, want := range []string{
		"theme=2", "locale=zh-cn", "uri_scheme=codearts-agent", "client_id=codearts-agent",
		"port=12345", "code_challenge=challenge123", "code_challenge_method=SHA-256",
		"ticket_id=ticket456", "plugin-name=snap_AIIDE", "plugin-version=5.2.0",
	} {
		if !strings.Contains(url, want) {
			t.Errorf("login url missing %q: %s", want, url)
		}
	}
	if strings.Contains(url, "auth_callback_url") {
		t.Error("login url must NOT contain auth_callback_url")
	}
}

// TestCredentialUsable 可用性判定：AK/SK 是硬要求，SecurityToken 是**可选**的。
//
// ★ 本条曾被写成"缺 SecurityToken 即不可用"，那是错的契约，已纠正（2026-09-21）。
//
// 为什么错：SecurityToken 只属于**临时凭证**（IAM 换来的 STS token，24h 过期）。
// 华为云官方同时支持**长期 AK/SK**（控制台「我的凭证 → 访问密钥」生成），
// 官方文档明确写明「AK/SK 是长期有效凭证，不像 IAM Token 有 24 小时有效期，
// 无需定期刷新」，其签名请求**不带也不该带** x-security-token 头。
//
// 旧判定的实际后果：用户在登录向导里粘贴长期 AK/SK（这是官方推荐做法）后，
// Credential.Usable() 恒为 false → ChatStream 直接返回
// "credential not usable (re-login required)" → realm_handler 判为
// ErrSessionDead → 账号被冷却、无限换号。表现为"华为码道怎么都连不上"。
func TestCredentialUsable(t *testing.T) {
	if (*Credential)(nil).Usable() {
		t.Error("nil credential should not be usable")
	}

	// 临时凭证形态（带 ST）：三要素齐备 → 可用。
	temp := &Credential{AccessKeyID: "ak", SecretAccessKey: "sk", SecurityToken: "st"}
	if !temp.Usable() {
		t.Error("临时凭证（AK/SK/ST 齐备）应当可用")
	}

	// 长期 AK/SK 形态（无 ST）：也必须可用。这是官方推荐用法。
	longTerm := &Credential{AccessKeyID: "ak", SecretAccessKey: "sk"}
	if !longTerm.Usable() {
		t.Error("长期 AK/SK（无 SecurityToken）必须可用 —— " +
			"SecurityToken 只是临时凭证的附加字段，不是 AK/SK 认证的前提")
	}

	// AK/SK 缺失才是真的不可用。
	if (&Credential{AccessKeyID: "ak"}).Usable() {
		t.Error("缺 SecretAccessKey 应当不可用")
	}
	if (&Credential{SecretAccessKey: "sk"}).Usable() {
		t.Error("缺 AccessKeyID 应当不可用")
	}
}

// TestSaveAuthFile 落盘文件名（workbuddy-codearts-<shortid>.json，短 id 取 AK 末 8 位）。
func TestSaveAuthFile(t *testing.T) {
	dir := t.TempDir()
	SetAuthDir(dir)
	c := &Credential{
		AccessKeyID: "ABCDEFGHIJKLMNOP", SecretAccessKey: "sk",
		SecurityToken: "st", UserName: "tester",
	}
	fp, err := SaveAuthFile(c)
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if !strings.HasSuffix(fp, "workbuddy-codearts-IJKLMNOP.json") {
		t.Fatalf("filename wrong: %s", fp)
	}
	// 同号刷新覆盖同一文件。
	fp2, err := SaveAuthFile(c)
	if err != nil || fp2 != fp {
		t.Fatalf("second save should overwrite same file: %s vs %s", fp2, fp)
	}
}
// ── 长期 AK/SK 支持（2026-09-21）────────────────────────────────────────────
//
// 华为云官方对 CodeArts CLI 提供两种授权，长期 AK/SK 是推荐做法：
//   1. 临时凭证：IAM OAuth 换取 AK/SK/SecurityToken，24h 过期需刷新
//   2. 长期凭证：控制台「我的凭证 → 访问密钥」生成 AK/SK，长期有效、无需刷新
//
// 本包此前只支持第 1 种，导致用户按官方推荐粘贴长期 AK/SK 后完全不可用。
// 下面几条测试锁死对第 2 种的支持，防止回归。

// TestSignOmitsSecurityTokenHeaderWhenEmpty 长期 AK/SK 签名不得包含 x-security-token。
//
// 为什么必须是"不包含"而不是"包含空值"：华为云 APIG 的 SDK-HMAC-SHA256 验签会
// 把 SignedHeaders 里列出的每个头都纳入 canonical 计算。若带一个空的
// x-security-token 并声明它参与签名，服务端可能按"临时凭证但 token 为空"解析，
// 得到 APIG.0301 verify ak sk signature fail —— 与上游实际行为不符的请求形态。
// 正确做法是长期模式下**根本不下发这个头**，SignedHeaders 里自然也不出现。
func TestSignOmitsSecurityTokenHeaderWhenEmpty(t *testing.T) {
	body := []byte(`{"model":"GLM-5.2"}`)

	withSt, err := SignRequestHuawei("AK", "SK", "ST", "POST",
		"https://snap-access.cn-north-4.myhuaweicloud.com/api/v2/chat/completions", body, nil)
	if err != nil {
		t.Fatalf("临时凭证签名: %v", err)
	}
	if withSt.Get("X-Security-Token") != "ST" {
		t.Errorf("临时凭证必须下发 X-Security-Token，got %q", withSt.Get("X-Security-Token"))
	}
	if !strings.Contains(withSt.Get("Authorization"), "x-security-token") {
		t.Error("临时凭证的 SignedHeaders 必须含 x-security-token")
	}

	noSt, err := SignRequestHuawei("AK", "SK", "", "POST",
		"https://snap-access.cn-north-4.myhuaweicloud.com/api/v2/chat/completions", body, nil)
	if err != nil {
		t.Fatalf("长期 AK/SK 签名: %v", err)
	}
	if v := noSt.Get("X-Security-Token"); v != "" {
		t.Errorf("长期 AK/SK 不得下发 X-Security-Token，got %q", v)
	}
	if strings.Contains(noSt.Get("Authorization"), "x-security-token") {
		t.Error("长期 AK/SK 的 SignedHeaders 不得含 x-security-token —— " +
			"带一个空的 token 头会让服务端按临时凭证解析，报 APIG.0301 验签失败")
	}
	// 其余签名要素必须完好（host / x-sdk-date / content-type 仍参与签名）。
	for _, need := range []string{"host", "x-sdk-date", "x-sdk-content-sha256", "content-type"} {
		if !strings.Contains(noSt.Get("Authorization"), need) {
			t.Errorf("长期 AK/SK 的 SignedHeaders 缺少 %q —— 签名要素不完整", need)
		}
	}
}

// TestLongTermCredentialNeedsNoRefresh 长期 AK/SK 不得被判为"需要刷新"。
//
// 背景：RealmHandler 在每次 codearts 请求前调 NeedsRefresh，若为 true 就调
// Manager.Refresh。而 Refresh 依赖 refresh_token + DPoP 私钥（只有 OAuth 流程
// 才产出），长期 AK/SK 没有这些材料 → Refresh 返回
// "refresh materials missing (re-login required)" → 上层判 ErrSessionDead
// → 账号被冷却并换号。
//
// 于是会出现荒谬的结果：一个**永远有效**的长期凭证，因为"到期要刷新"却刷不了，
// 被系统当成死号反复踢出。ExpiresAt 为空时 ExpiresAtTime() 回退 now+24h，
// 配合 RefreshSkew 判定，会在写入后约 23h50m 开始触发这条错误路径。
//
// 正确语义：长期凭证**永不需要刷新**，无论 ExpiresAt 怎么填、过了多久。
func TestLongTermCredentialNeedsNoRefresh(t *testing.T) {
	m := NewManager(nil)

	longTerm := credentialAuth(t, &Credential{AccessKeyID: "AK", SecretAccessKey: "SK"})
	if m.NeedsRefresh(longTerm, time.Hour) {
		t.Error("长期 AK/SK 不需要刷新（无 refresh 材料），NeedsRefresh 必须为 false —— " +
			"否则会触发必然失败的 Refresh，把有效账号判成死号")
	}

	// 即便硬塞一个很远的过期时间（模拟用户手填 expires_at），长期模式下也不该要刷新。
	far := credentialAuth(t, &Credential{
		AccessKeyID: "AK", SecretAccessKey: "SK",
		ExpiresAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), // 已过期
	})
	if m.NeedsRefresh(far, time.Hour) {
		t.Error("长期 AK/SK 即使 expires_at 已过期也不该要求刷新 —— " +
			"AK/SK 本身长期有效，过期字段对长期模式无意义")
	}

	// 临时凭证的刷新语义必须原样保留（防回归）。
	temp := credentialAuth(t, &Credential{
		AccessKeyID: "AK", SecretAccessKey: "SK", SecurityToken: "ST",
		ExpiresAt:   time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
		RefreshToken: "rt",
	})
	if !m.NeedsRefresh(temp, time.Hour) {
		t.Error("已过期的临时凭证必须要求刷新 —— 临时凭证的刷新逻辑不能被本次改动破坏")
	}
}

// credentialAuth 构造一个仅用于 NeedsRefresh 测试的 auth.Auth。
//
// 用 auth.Parse 而非新增构造函数：它对 codearts 段是**无字段白名单**的
// （整段作为 json.RawMessage 透传），因此可以直接喂一个只含 codearts 段的
// 最小 JSON，无需把一个真实凭证文件的全部门面字段都拼出来。
func credentialAuth(t *testing.T, c *Credential) *auth.Auth {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"uid":      "codearts-" + c.AccessKeyID,
		"realm":    "codearts",
		"codearts": c,
	})
	if err != nil {
		t.Fatalf("marshal credential: %v", err)
	}
	a, err := auth.Parse(raw)
	if err != nil {
		t.Fatalf("auth.Parse: %v —— 长期 AK/SK 形态的 codearts 账号必须能被解析", err)
	}
	return a
}
