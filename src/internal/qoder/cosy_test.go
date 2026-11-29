package qoder

import (
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

const testGateway = "https://gateway.test"

// ── 自定义 Base64 变体 ────────────────────────────────────────────────

// TestQoderEncodeRoundTrip 编解码互逆 + 字母表替换正确。
func TestQoderEncodeRoundTrip(t *testing.T) {
	for _, plain := range [][]byte{{}, []byte("a"), []byte("ab"), []byte("abc"),
		[]byte("hello world!hello world!hello world!hello world!hello world!hello world!hello world!")} {
		enc := QoderEncode(plain)
		got, err := QoderDecode(enc)
		if err != nil {
			t.Fatalf("解码 %q: %v", enc, err)
		}
		if string(got) != string(plain) {
			t.Errorf("往返不一致: %q → %q → %q", plain, enc, got)
		}
	}
}

// TestQoderEncodeCustomAlphabet 编码结果**不含**标准字母表的 + / =，且填充符是 $。
//
// ★ 这条锁的是协议核心：请求体必须用自定义字母表，混入标准字符服务端解不开。
func TestQoderEncodeCustomAlphabet(t *testing.T) {
	enc := QoderEncode([]byte{0x00})
	if strings.ContainsAny(enc, "+/=") {
		t.Errorf("编码结果含标准 base64 字符: %q", enc)
	}
	if !strings.Contains(enc, "$") {
		t.Errorf("填充符应为 $: %q", enc)
	}
}

// TestQoderEncodeMatchesTransform 逐步复算参考实现的变换（尾/中/首轮转 + 映射）。
//
// 逐字对照上游测试 test_qoder_encode_matches_documented_transform。
func TestQoderEncodeMatchesTransform(t *testing.T) {
	plain := []byte(`{"a":1}`)
	std := base64.StdEncoding.EncodeToString(plain)
	size := len(std)
	head := size / 3
	rearranged := std[size-head:] + std[head:size-head] + std[:head]
	expected := mapChars(rearranged)
	if got := QoderEncode(plain); got != expected {
		t.Errorf("QoderEncode=%q want %q", got, expected)
	}
}

// mapChars 测试内独立实现的字母表映射（不复用被测代码的表，避免自证）。
func mapChars(std string) string {
	const from = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/="
	const to = "_doRTgHZBKcGVjlvpC,@aFSx#DPuNJme&i*MzLOEn)sUrthbf%Y^w.(kIQyXqWA!$"
	out := make([]byte, len(std))
	for i := 0; i < len(std); i++ {
		j := strings.IndexByte(from, std[i])
		if j < 0 {
			out[i] = std[i]
			continue
		}
		out[i] = to[j]
	}
	return string(out)
}

// ── 设备指纹 ──────────────────────────────────────────────────────────

func TestDeriveHelpersStableAndShaped(t *testing.T) {
	if deriveID("u1", "machine") != deriveID("u1", "machine") {
		t.Error("同一 uid+salt 应稳定")
	}
	if deriveID("u1", "machine") == deriveID("u2", "machine") {
		t.Error("不同 uid 应不同指纹（否则多账号被判同一设备）")
	}
	if deriveID("", "machine") != deriveID("", "machine") {
		t.Error("uid 缺失时应稳定（anonymous 占位）")
	}
	if mt := DeriveMachineType("u1"); len(mt) != 18 || strings.Contains(mt, "-") {
		t.Errorf("machine_type 应 18 位无横线: %q (len=%d)", mt, len(mt))
	}
	if tk := DeriveMachineToken("u1"); len(tk) != 43 {
		t.Errorf("machine_token 应 43 字符: %q (len=%d)", tk, len(tk))
	}
	if !strings.HasPrefix(DeriveRequestID("u1"), deriveID("u1", "req")+"-") {
		t.Error("request_id 应以 deriveID(uid,req) 为前缀")
	}
}

// ── 签名路径 ──────────────────────────────────────────────────────────

// TestSignPathStripsAlgoAndQuery ★ 签名只覆盖 path、且去掉 /algo 前缀。
//
// 这是"国际版 api1/api2/api3 切主机不影响签名"的原因，也是**最容易移植错**的一处。
func TestSignPathStripsAlgoAndQuery(t *testing.T) {
	cases := []struct{ in, want string }{
		{testGateway + EpModels, "/api/v2/model/list"},
		{testGateway + EpChat, "/api/v2/service/pro/sse/agent_chat_generation"},
		{"https://gw.test/other", "/other"},
		{"https://gw.test", "/"},
		{"", "/"},
		{"/algo/api/v2/x", "/api/v2/x"},
	}
	for _, c := range cases {
		if got := SignPath(c.in); got != c.want {
			t.Errorf("SignPath(%q)=%q want %q", c.in, got, c.want)
		}
	}
}

// ── 签名算法 ──────────────────────────────────────────────────────────

func TestCosySignatureIsMD5OfParts(t *testing.T) {
	sum := md5.Sum([]byte("p\nk\nd\nb\n/x"))
	if got := CosySignature("p", "k", "d", "b", "/x"); got != hex.EncodeToString(sum[:]) {
		t.Errorf("签名=%q want %q", got, hex.EncodeToString(sum[:]))
	}
}

// ── json_sorted_compact ───────────────────────────────────────────────

// TestJSONSortedCompactNoneBecomesEmptyString nil → ""（不是 null），键排序、无空白。
//
// 逐字对照上游 test_json_sorted_compact_none_becomes_empty_string。
func TestJSONSortedCompactNoneBecomesEmptyString(t *testing.T) {
	got, err := jsonSortedCompact(map[string]any{"b": 1, "a": nil})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"a":"","b":1}` {
		t.Errorf("got %s want {\"a\":\"\",\"b\":1}", got)
	}
	got, _ = jsonSortedCompact(map[string]any{})
	if string(got) != "{}" {
		t.Errorf("空 map got %s want {}", got)
	}
}

// TestJSONSortedCompactNoHTMLEscape ★ 不转义 HTML 字符。
//
// Go 的 json.Marshal 默认把 < > & 转成 \u003c 等；官方实现不转义。
// 若这里错了，所有含这些字符的账号信息都会导致签名不匹配（且极难排查）。
func TestJSONSortedCompactNoHTMLEscape(t *testing.T) {
	got, err := jsonSortedCompact(map[string]any{"name": "a<b>c&d"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), `\u003c`) || strings.Contains(string(got), `\u0026`) {
		t.Errorf("不应转义 HTML 字符: %s", got)
	}
	if !strings.Contains(string(got), "a<b>c&d") {
		t.Errorf("原文应保留: %s", got)
	}
}

// ── AES / PKCS7 ───────────────────────────────────────────────────────

func TestAESCBCText(t *testing.T) {
	key := []byte("0123456789abcdef")
	plain := []byte(`{"uid":"u9"}`)
	ct, err := aesCBCEncrypt(plain, key, key)
	if err != nil {
		t.Fatal(err)
	}
	if len(ct)%16 != 0 {
		t.Errorf("密文长度应块对齐: %d", len(ct))
	}
	pt, err := aesCBCDecrypt(ct, key, key)
	if err != nil {
		t.Fatal(err)
	}
	if string(pt) != string(plain) {
		t.Errorf("往返不一致: %q → %q", plain, pt)
	}
}

// TestPKCS7UnpadRejectsBad 非法填充必须报错（不静默返回半截数据）。
func TestPKCS7UnpadRejectsBad(t *testing.T) {
	bad := [][]byte{
		{},                           // 空
		{1, 2, 3},                    // 非块对齐
		append(make([]byte, 15), 0),  // 填充值 0
		append(make([]byte, 15), 17), // 填充值 > 16
		append(make([]byte, 15), 4),  // 声称 4 字节填充但内容不符
	}
	for i, b := range bad {
		if _, err := pkcs7Unpad(b); err == nil {
			t.Errorf("case %d 应报错: %v", i, b)
		}
	}
}

// ── 会话（固定向量）──────────────────────────────────────────────────

// TestSessionHeadersAndSignatureVector 逐字节对照上游固定向量。
//
// temp_key/date/request_id 全部注入，故结果完全确定 —— 这条能证明
// 「payload 组装 + 签名串 + Bearer 格式」三处都对。
func TestSessionHeadersAndSignatureVector(t *testing.T) {
	sess, err := NewCosySession(CosyIdentity{
		UID: "u1", AccessToken: "tok", TempKey: "0123456789abcdef",
	})
	if err != nil {
		t.Fatal(err)
	}
	url := testGateway + EpChat
	h := sess.Headers("BODY", url, "qmodel_38max", true, "1700000000", "rid")

	payload, _ := jsonSortedCompact(map[string]any{
		"cosyVersion": CosyVersion, "ideVersion": "", "info": sess.Info(),
		"requestId": "rid", "version": "v1",
	})
	payloadB64 := base64.StdEncoding.EncodeToString(payload)
	sum := md5.Sum([]byte(strings.Join([]string{
		payloadB64, sess.CosyKey(), "1700000000", "BODY",
		"/api/v2/service/pro/sse/agent_chat_generation"}, "\n")))
	want := "Bearer COSY." + payloadB64 + "." + hex.EncodeToString(sum[:])

	if h["authorization"] != want {
		t.Errorf("authorization=\n%q\nwant\n%q", h["authorization"], want)
	}
	if h["cosy-date"] != "1700000000" {
		t.Errorf("cosy-date=%q", h["cosy-date"])
	}
	if h["cosy-user"] != "u1" {
		t.Errorf("cosy-user=%q", h["cosy-user"])
	}
	if h["x-model-key"] != "qmodel_38max" || h["x-model-source"] != "system" {
		t.Errorf("模型头缺失: %v", h)
	}
	if h["cache-control"] != "no-cache" {
		t.Errorf("sse 应有 cache-control")
	}
	if h["cosy-machineid"] != deriveID("u1", "machine") {
		t.Errorf("machineid 应派生自 uid")
	}
}

// TestSessionNonSSEOmitsOptionalHeaders 非 SSE 时不带 cache-control / x-model-key。
func TestSessionNonSSEOmitsOptionalHeaders(t *testing.T) {
	sess, _ := NewCosySession(CosyIdentity{AccessToken: "tok", TempKey: "0123456789abcdef"})
	h := sess.Headers("x", testGateway+EpModels, "", false, "1", "r")
	if _, ok := h["cache-control"]; ok {
		t.Error("非 SSE 不应带 cache-control")
	}
	if _, ok := h["x-model-key"]; ok {
		t.Error("无 modelKey 不应带 x-model-key")
	}
	if h["accept"] != "application/json" {
		t.Errorf("accept=%q", h["accept"])
	}
}

// TestSessionInfoIsDecryptableIdentity info 必须能用 tempKey 解回身份 JSON。
//
// 这条同时验证：JSON 字段名、key==iv、PKCS7、base64 四层都对。
func TestSessionInfoIsDecryptableIdentity(t *testing.T) {
	sess, err := NewCosySession(CosyIdentity{
		UID: "u9", AccessToken: "tok", Nickname: "N", RefreshToken: "drt-9",
		TempKey: "0123456789abcdef", UserType: "pro", OrgID: "org-1", OrgName: "Org",
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(sess.Info())
	if err != nil {
		t.Fatal(err)
	}
	pt, err := aesCBCDecrypt(raw, []byte("0123456789abcdef"), []byte("0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	var id map[string]any
	if err := json.Unmarshal(pt, &id); err != nil {
		t.Fatalf("身份 JSON 无法解析: %v (%s)", err, pt)
	}
	if id["uid"] != "u9" || id["name"] != "N" {
		t.Errorf("uid/name=%v/%v", id["uid"], id["name"])
	}
	if id["security_oauth_token"] != "tok" {
		t.Errorf("token 未嵌入: %v", id["security_oauth_token"])
	}
	if id["refresh_token"] != "drt-9" {
		t.Errorf("refresh_token 未嵌入: %v", id["refresh_token"])
	}
	if id["organization_id"] != "org-1" || id["yx_uid"] != "" {
		t.Errorf("org/yx_uid=%v/%v", id["organization_id"], id["yx_uid"])
	}
}

// TestSessionRejectsEmptyTokenAndBadKey 空 token / 密钥长度不对都应报错。
func TestSessionRejectsEmptyTokenAndBadKey(t *testing.T) {
	if _, err := NewCosySession(CosyIdentity{UID: "u"}); err == nil {
		t.Error("空 access token 应报错")
	}
	if _, err := NewCosySession(CosyIdentity{AccessToken: "t", TempKey: "short"}); err == nil {
		t.Error("temp key 非 16 字节应报错")
	}
}

// ── 会话缓存 ──────────────────────────────────────────────────────────

// TestSessionCacheRebuildsOnTokenChange 同 token 复用；token 变了必须重建。
//
// ★ 为什么重要：access token 轮换后旧会话携带**旧身份密文**与旧 cosy-key，
// 若沿用会让新 token 的请求按旧身份计权（上游看到的仍是旧 token）。
func TestSessionCacheRebuildsOnTokenChange(t *testing.T) {
	c := NewCosySessionCache()
	id := CosyIdentity{UID: "u-1", AccessToken: "t1"}
	s1, err := c.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	s2, _ := c.Get(id)
	if s1 != s2 {
		t.Error("同 token 应复用同一会话")
	}
	s3, _ := c.Get(CosyIdentity{UID: "u-1", AccessToken: "t2"})
	if s3 == s1 {
		t.Error("token 变化后必须重建会话")
	}
	c.Invalidate("u-1")
	s4, _ := c.Get(id)
	if s4 == s1 {
		t.Error("Invalidate 后应重建")
	}
}

// TestSessionCacheKeysByTokenWhenUIDMissing uid 空时以 token 为键（多账号仍隔离）。
func TestSessionCacheKeysByTokenWhenUIDMissing(t *testing.T) {
	c := NewCosySessionCache()
	a, _ := c.Get(CosyIdentity{AccessToken: "token-aaaaaaaaaaaa"})
	b, _ := c.Get(CosyIdentity{AccessToken: "token-bbbbbbbbbbbb"})
	if a == b {
		t.Error("uid 缺失时不同 token 不应共用会话（会串号）")
	}
}
