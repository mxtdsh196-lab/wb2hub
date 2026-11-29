package codearts

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestCallbackRedirectURIUsesOwnPort 回调换 token 时，redirect_uri 里的端口必须等于
// **本次回调监听的端口**。
//
// 真机故障（华为云码道登录失败，23:21 日志）：
//
//	[codearts-oauth] 收到回调 port=45699 ...
//	[codearts-oauth] code 换取失败 port=&{[127 0 0 1] 45699 %!d(string=)} err=... HTTP 400 STS5.1804
//
// 那行 `%!d(string=)` 是根因的指纹：取端口用的是
// `r.Context().Value(http.LocalAddrContextKey)`，而这个 key 只有在 http.Server
// 亲手处理连接时才会被注入。类型断言一旦失败 portNum 保持 0，于是
// redirect_uri 变成 `http://127.0.0.1:0/oauth/callback`，与授权时用的 :45699
// 不一致 —— OAuth 规范（RFC 6749 §4.1.3）要求换 token 的 redirect_uri 与
// 授权请求**逐字相同**，华为云 STS 因此直接回 400 STS5.1804。
//
// 迷惑性在于它**间歇性**：断言有时成功有时失败，表现为"偶尔能登进去"。
// 本测试把不变式钉死：port 闭包变量与 redirect_uri 必须一致。
func TestCallbackRedirectURIUsesOwnPort(t *testing.T) {
	// 用 httptest 当 STS：接住换 token 请求，把 form 原样回传供断言。
	gotForm := make(chan url.Values, 1)
	sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotForm <- r.PostForm
		// 返回一个"能过校验"的最小响应，避免测试因后续解析失败而跑偏。
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"credentials":{"access_key_id":"AK","secret_access_key":"SK"}}`))
	}))
	defer sts.Close()

	// 把 STS 端点指到测试服务器：SaveAndRestore 由 defer 兜底。
	orig := STSTokenEndpoint
	setSTSTokenEndpointForTest(sts.URL)
	defer func() { setSTSTokenEndpointForTest(orig) }()

	flow, err := StartOAuthFlow(context.Background(), sts.Client())
	if err != nil {
		t.Fatalf("启动流程失败: %v", err)
	}
	defer flow.Close()

	// 模拟浏览器带着授权码回调。httptest 的 client 走真实 TCP，
	// 因此 LocalAddrContextKey 的行为与线上一致。
	cbURL := "http://127.0.0.1:" + itoa(flow.Port) + RedirectPath + "?code=test-code"
	resp, err := sts.Client().Get(cbURL)
	if err != nil {
		t.Fatalf("回调请求失败: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	select {
	case form := <-gotForm:
		ru := form.Get("redirect_uri")
		want := "http://127.0.0.1:" + itoa(flow.Port) + RedirectPath
		if ru != want {
			t.Fatalf("redirect_uri = %q，期望 %q\n"+
				"（端口必须是本次回调监听端口；端口 0 或其它值会让华为云 STS 回 400 STS5.1804）",
				ru, want)
		}
		if strings.Contains(ru, ":0/") {
			t.Errorf("redirect_uri 端口退化成 0：%q —— 说明仍在依赖 LocalAddrContextKey 取端口", ru)
		}
		if form.Get("code") != "test-code" {
			t.Errorf("code = %q，期望 test-code", form.Get("code"))
		}
		if form.Get("code_verifier") == "" {
			t.Error("code_verifier 为空：PKCE 校验必然失败")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("STS 未收到换 token 请求（回调路径没有走到换取步骤）")
	}
}

// TestDpopSignatureIsRawJwsNotDer ES256 的 DPoP 签名必须是 JWS 规定的
// **raw R||S（定长 64 字节）**，不能是 ASN.1/DER 编码。
//
// 这是「华为云登录失败 HTTP 400 STS5.1804」的根因：
// 原实现用 ecdsa.SignASN1 产出 DER 编码（0x30 开头、长度 70~72 可变），
// 而 RFC 7515 §3.4 明确要求 ES256 的 JWS 签名段是
// base64url( R || S )，R、S 各 32 字节定长。
// 华为云 STS 用标准 JOSE 库验签，长度不是 64 就直接判格式非法。
//
// 迷惑性极强：DER 长度随 r/s 的数值大小在 70/71/72 之间浮动，
// 偶尔能与"看起来合理"的长度撞上，表现为"有时候能登进去、有时候不能"。
// 本测试把格式钉死，让它无法再退化。
func TestDpopSignatureIsRawJwsNotDer(t *testing.T) {
	kp, err := GenerateDpopKeyPair()
	if err != nil {
		t.Fatalf("生成密钥失败: %v", err)
	}
	// 多签几次：DER 编码的缺陷是**概率性**暴露的，单次可能侥幸通过。
	for i := 0; i < 32; i++ {
		jws, err := SignDpopJws(kp, "POST", "https://sts.cn-north-4.myhuaweicloud.com/v1/oauth2/tokens")
		if err != nil {
			t.Fatalf("第 %d 次签名失败: %v", i, err)
		}
		parts := strings.Split(jws, ".")
		if len(parts) != 3 {
			t.Fatalf("JWS 段数 = %d，期望 3（header.payload.signature）", len(parts))
		}
		sig, err := base64.RawURLEncoding.DecodeString(parts[2])
		if err != nil {
			t.Fatalf("签名段不是合法 base64url: %v", err)
		}
		if len(sig) != 64 {
			t.Fatalf("第 %d 次：ES256 签名长度 = %d 字节，期望 64（raw R||S 各 32 字节）。\n"+
				"长度 70~72 说明用的是 ASN.1/DER 编码（ecdsa.SignASN1）—— "+
				"RFC 7515 要求 ES256 用 raw R||S，华为云 STS 会回 400 STS5.1804。",
				i, len(sig))
		}
		// ★ 判"是不是 DER"不能看 sig[0] == 0x30。
	//
	// 原写法正是这么判的，于是**约 11.8% 的概率误报**（实测 40 次跑出 4 次红）：
	// raw R||S 的 R 是一个 32 字节随机数，首字节本来就可能是 0x30（概率 1/256）；
	// 循环 32 次时至少命中一次的概率 = 1-(255/256)^32 ≈ 11.8%。
	// 也就是说**生产代码完全正确时它照样会红** —— 典型的 flaky 断言。
	//
	// 正确的判别依据是**长度与结构**，不是首字节：
	//   - raw R||S：恒 64 字节（上面已断言）；
	//   - DER SEQUENCE：首字节 0x30 且第二字节是长度（70~72 区间）。
	// 用"首字节 0x30 且长度 70~72"联合判据：raw 形态长度恒 64，与 70~72 无交集，
	// 因此该判据不会误伤，也能真正抓住 SignASN1 的回归。
	if len(sig) >= 2 && sig[0] == 0x30 && sig[1] >= 70 && sig[1] <= 72 {
		t.Fatalf("第 %d 次：签名形如 DER SEQUENCE（首字节 0x30 + 长度 %d）—— "+
			"确认仍是 ASN.1 编码（raw R||S 长度恒为 64，不会出现该组合）。", i, sig[1])
	}
		// header 必须是 dpop+jwt 且带 jwk 公钥
		hb, err := base64.RawURLEncoding.DecodeString(parts[0])
		if err != nil {
			t.Fatalf("header 段解码失败: %v", err)
		}
		hs := string(hb)
		if !strings.Contains(hs, `"typ":"dpop+jwt"`) {
			t.Errorf(`header 缺少 "typ":"dpop+jwt"：%s`, hs)
		}
		if !strings.Contains(hs, `"alg":"ES256"`) {
			t.Errorf(`header 缺少 "alg":"ES256"：%s`, hs)
		}
		if !strings.Contains(hs, `"jwk"`) {
			t.Errorf("header 缺少 jwk 公钥：%s", hs)
		}
		// payload 必需声明
		pb, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			t.Fatalf("payload 段解码失败: %v", err)
		}
		ps := string(pb)
		for _, claim := range []string{`"htm":"POST"`, `"htu":`, `"iat":`, `"jti":`} {
			if !strings.Contains(ps, claim) {
				t.Errorf("payload 缺少声明 %s：%s", claim, ps)
			}
		}
	}
}
