package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/codearts"
)

// newImportTestHandler 构造一个只用于导入端点的 Handler。
//
// 不启用 AdminEnabled 之外的任何东西：本测试只关心
// 「请求体如何被校验」与「落盘结果长什么样」，
// 不涉及认证链（withAuth 由其它测试覆盖）。
func newImportTestHandler(t *testing.T) *Handler {
	t.Helper()
	h := &Handler{}
	h.mux = http.NewServeMux()
	registerCodeartsAdminRoutes(h)
	return h
}

// TestCodeartsImportRejectsIncompleteCredential 缺 AK 或 SK 必须拒绝。
//
// AK/SK 是 SDK-HMAC-SHA256 的签名材料，缺任一项都签不出请求：账号会进池、
// 面板显示"可用"，但每次对话都签名失败 —— 用户看到的是"账号加进去了却用不了"，
// 比直接报错难排查得多。宁可在入口挡住。
//
// ★ SecurityToken **不在**必填之列：它是临时凭证（IAM OAuth / STS，24h 过期）
// 的附加头；华为云控制台签发的长期 AK/SK 没有该字段，且签名时**不该带**它。
// 把 ST 当必填会把官方推荐的接入方式堵死（旧版本就是这么错的，见下方注释）。
func TestCodeartsImportRejectsIncompleteCredential(t *testing.T) {
	dir := t.TempDir()
	codearts.SetAuthDir(dir)
	h := newImportTestHandler(t)

	cases := []struct {
		name string
		body string
	}{
		{"全空", `{}`},
		{"缺 SK", `{"access_key_id":"AK1","security_token":"ST1"}`},
		{"缺 AK", `{"secret_access_key":"SK1","security_token":"ST1"}`},
		{"只有空白", `{"access_key_id":"  ","secret_access_key":"\t","security_token":" "}`},
		{"JSON 非法", `{not json`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/admin/codearts/import",
				strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			h.adminCodeartsImport(rec, req)

			if rec.Code == http.StatusOK {
				t.Fatalf("不完整/非法凭据不该被接受，却返回 200：%s", rec.Body.String())
			}
			// 关键：拒绝时**不能留下任何文件**。
			ents, _ := os.ReadDir(dir)
			if len(ents) != 0 {
				t.Fatalf("拒绝的请求却写入了文件：%v", ents)
			}
		})
	}
}

// TestCodeartsImportAcceptsLongTermAkSkWithoutSecurityToken 长期 AK/SK（无 ST）
// 必须被接受 —— 这是华为云官方推荐的凭证形态，也是手机端唯一可行的接入方式。
//
// 旧版本在这里返回 400「三者必填」，理由是"缺 ST 时签名请求必失败"。该判断
// 建立在「临时凭证是唯一形态」的错误前提上：长期 AK/SK 长期有效、无需刷新，
// 签名时省略 x-security-token 头反而是正确做法（带上会让服务端按临时凭证
// 解析，回 401 APIG.0301 验签失败）。
func TestCodeartsImportAcceptsLongTermAkSkWithoutSecurityToken(t *testing.T) {
	dir := t.TempDir()
	codearts.SetAuthDir(dir)
	h := newImportTestHandler(t)

	body := `{"access_key_id":"AKIDLONGTERM01","secret_access_key":"LONGSECRET","user_name":"李四"}`
	req := httptest.NewRequest(http.MethodPost, "/admin/codearts/import",
		strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.adminCodeartsImport(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("长期 AK/SK（无 ST）应被接受，得到 %d：%s", rec.Code, rec.Body.String())
	}

	// 落盘文件必须能被 auth 包读回：这条断言是真正的回归闸门 ——
	// 只看文件存在会漏掉"写进去了但读不出来"的死锁形态。
	auths, err := auth.LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(auths) != 1 {
		t.Fatalf("长期 AK/SK 导入后应能读回 1 个账号，实际 %d 个", len(auths))
	}
	a := auths[0]
	if a.Realm() != "codearts" {
		t.Fatalf("realm 应为 codearts，实际 %q（realm 落在 auth 段才生效）", a.Realm())
	}
	c := codearts.CredentialOf(a)
	if c == nil {
		t.Fatal("读回的账号不带 codearts 凭据段")
	}
	if !c.Usable() {
		t.Fatalf("读回的长期 AK/SK 凭据应可用：%+v", c)
	}
	if !c.IsLongTerm() {
		t.Fatalf("无 ST 无 refresh_token 的凭据应判定为长期形态：%+v", c)
	}
	if c.AccessKeyID != "AKIDLONGTERM01" || c.SecretAccessKey != "LONGSECRET" {
		t.Fatalf("落盘内容与请求不一致：%+v", c)
	}
}

// TestCodeartsImportWritesUsableAccount 临时凭证（AK/SK/ST 三要素）落盘且可读回。
//
// 断言到"文件内容能被 auth.Parse + CredentialOf 还原成同样的凭据"，而不是只看
// 有没有文件：曾经出现过"写了个空壳 JSON"的形态 —— 文件在、账号也能被扫到，
// 但 Usable() 为 false，请求照样发不出去。
func TestCodeartsImportWritesUsableAccount(t *testing.T) {
	dir := t.TempDir()
	codearts.SetAuthDir(dir)
	h := newImportTestHandler(t)

	body := `{"access_key_id":"AKIDEXAMPLE1234","secret_access_key":"SECRET",
	          "security_token":"TOKEN","user_name":"张三","user_id":"u-1"}`
	req := httptest.NewRequest(http.MethodPost, "/admin/codearts/import",
		strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.adminCodeartsImport(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("完整凭据应被接受，得到 %d：%s", rec.Code, rec.Body.String())
	}

	// uid 取 AK 末 8 位 —— 面板据此定位账号，必须与 SaveAuthFile 的规则一致。
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON：%v", err)
	}
	if got, _ := out["uid"].(string); !strings.HasPrefix(got, "codearts-") {
		t.Fatalf("uid 前缀不对：%v", out["uid"])
	}

	// 落盘文件必须能被 auth 包读回成"可用"凭据（端到端，不直读文件形状）。
	auths, err := auth.LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(auths) != 1 {
		t.Fatalf("应恰好读回一个账号，实际 %d 个", len(auths))
	}
	a := auths[0]
	if a.Realm() != "codearts" {
		t.Fatalf("realm 必须是 codearts，实际 %q", a.Realm())
	}
	c := codearts.CredentialOf(a)
	if c == nil || !c.Usable() {
		t.Fatalf("落盘的凭据不可用：%+v", c)
	}
	if c.AccessKeyID != "AKIDEXAMPLE1234" || c.SecretAccessKey != "SECRET" ||
		c.SecurityToken != "TOKEN" {
		t.Fatalf("落盘内容与请求不一致：%+v", c)
	}
	if c.IsLongTerm() {
		t.Fatalf("带 ST 的临时凭证不该被判为长期形态：%+v", c)
	}
	if a.Nickname != "张三" {
		t.Fatalf("昵称未保留：%q", a.Nickname)
	}
}

// TestCodeartsImportNeverEchoesSecrets 响应体绝不能回显 SK / SecurityToken。
//
// 这条不是洁癖：导入结果会显示在面板上，而面板经常被截图发出来（本工程的
// 排障流程就是靠用户截图驱动的）。一旦 SK 出现在响应里，就等于出现在了
// 聊天记录和截图里 —— 泄漏路径是确定存在的，不是理论风险。
func TestCodeartsImportNeverEchoesSecrets(t *testing.T) {
	dir := t.TempDir()
	codearts.SetAuthDir(dir)
	h := newImportTestHandler(t)

	const sk = "SUPER-SECRET-KEY-VALUE"
	const st = "SECURITY-TOKEN-VALUE"
	body := `{"access_key_id":"AKIDEXAMPLE1234","secret_access_key":"` + sk + `",
	          "security_token":"` + st + `"}`
	req := httptest.NewRequest(http.MethodPost, "/admin/codearts/import",
		strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.adminCodeartsImport(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("前置条件失败，应 200：%d %s", rec.Code, rec.Body.String())
	}
	respText := rec.Body.String()
	if strings.Contains(respText, sk) {
		t.Fatalf("响应体回显了 SecretAccessKey —— 面板截图即泄漏：%s", respText)
	}
	if strings.Contains(respText, st) {
		t.Fatalf("响应体回显了 SecurityToken —— 面板截图即泄漏：%s", respText)
	}
}
