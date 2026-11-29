// admin_cred_io_test.go 凭证导出/导入端点的回归测试。
//
// 这些用例锁的是三件容易在重构中被悄悄破坏的事：
//
//	① 导出必须**能读回** —— 只断言"响应里有 token 字段"是假绿：真正的契约是
//	   「导出的 JSON 本身就是一份合法的 auth 文件」，能被 auth.LoadDir 解析出
//	   同样的 uid/realm/token。
//	② 导入必须**真落盘** —— 断言 200 不代表文件写对了名（必须匹配
//	   auth.AuthFileGlob 才会被热加载认到）。故一律用 auth.LoadDir 读回验证。
//	③ realm 不能被 JSON 里的错值带偏 —— 手工编辑过的 JSON 必然出现
//	   realm/domain 冲突，写死错值会永久污染凭证（见 normalizeImportedRealm 注释）。
package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/pool"
)

// newCredIOHandler 构造启用管理面的 handler，AuthDir 指向临时目录。
func newCredIOHandler(t *testing.T) (*Handler, *pool.Pool, string) {
	t.Helper()
	dir := t.TempDir()
	p := pool.New("")
	h := NewHandler(Config{
		Pool:         p,
		APIKey:       "test-key",
		AdminEnabled: true,
		AuthDir:      dir,
	})
	return h, p, dir
}

// doCred 发一次带鉴权的请求（复用面板测试的鉴权口径）。
func doCred(h *Handler, method, path, body string) *httptest.ResponseRecorder {
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	r.Header.Set("Authorization", "Bearer test-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// TestExportSingleAccountRoundTrips 导出的单账号 JSON 必须能被原样导入读回。
//
// 这是**导出与导入的接合点**测试：两侧各自的字段拼写只要有一处不一致
// （如导出写 access_token、导入读 accessToken），单独测任一侧都发现不了——
// 导出测试只看响应体、导入测试自己造 JSON。只有往返一次才会红。
//
// 同时锁住「导出文件可当 auth 文件用」这一性质：把导出体直接落盘后
// auth.LoadDir 必须能解析出同一账号。
func TestExportSingleAccountRoundTrips(t *testing.T) {
	h, p, dir := newCredIOHandler(t)
	a := testAuth("u-round", "cn", "13812345678")
	a.RefreshToken = "rt-round"
	a.ExpiresAt = 1900000000
	a.Domain = "copilot.tencent.com"
	a.DeviceToken = "dev-round"
	p.Add(a)

	w := doCred(h, "GET", "/admin/accounts/u-round/export", "")
	if w.Code != http.StatusOK {
		t.Fatalf("导出应 200，得到 %d：%s", w.Code, w.Body.String())
	}
	body := w.Body.String()

	// ① token 必须出现在导出体里（否则用户拿到的文件没有搬运价值）。
	if !strings.Contains(body, "tok-u-round") || !strings.Contains(body, "rt-round") {
		t.Fatalf("导出体缺 token 明文，无法搬运：%s", body)
	}
	// ② 响应头必须是下载语义而非页面渲染：这段文本等同密码，不该留在浏览器历史里。
	cd := w.Header().Get("Content-Disposition")
	if !strings.HasPrefix(cd, "attachment") {
		t.Errorf("Content-Disposition 应为 attachment，实际 %q", cd)
	}

	// ③ 导出体直接当 auth 文件落盘 → 必须能被既有加载器读回同一账号。
	//    这一步同时验证了导出用的字段名（auth.accessToken / account.uid）与
	//    auth.Parse 的期望一致，是真正的跨模块契约断言。
	fp := filepath.Join(dir, "workbuddy-u-round.json")
	if err := os.WriteFile(fp, []byte(body), 0o600); err != nil {
		t.Fatalf("写入导出体: %v", err)
	}
	auths, err := auth.LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(auths) != 1 {
		t.Fatalf("导出体应能被读回 1 个账号，实际 %d 个", len(auths))
	}
	got := auths[0]
	if got.UID != "u-round" {
		t.Errorf("uid = %q, want u-round", got.UID)
	}
	if got.AccessTokenValue() != "tok-u-round" || got.RefreshTokenValue() != "rt-round" {
		t.Errorf("token 往返失真：at=%q rt=%q", got.AccessTokenValue(), got.RefreshTokenValue())
	}
	if got.Realm() != "cn" {
		t.Errorf("realm = %q, want cn", got.Realm())
	}
	if got.Nickname != "13812345678" {
		t.Errorf("nickname 往返失真：%q", got.Nickname)
	}
	if got.DeviceToken != "dev-round" {
		t.Errorf("device_token 往返失真：%q", got.DeviceToken)
	}
}

// TestExportImportTraeRoundTrips Trae 账号经「导出 → 导入」后凭据段必须完整保留。
//
// ★ 锁 2.31 真缺陷：exportOne 早期只导 codearts 段、漏了 trae 段 —— 导出的 trae
// 账号重新导入后 trae 段丢失，realmLocked 读不到、聊天必 ErrSessionDead。
// 与 codearts 曾踩的「导出漏凭据段」同型。走 HTTP 导出体 → 导入端点，验证两侧字段对齐。
func TestExportImportTraeRoundTrips(t *testing.T) {
	src, srcPool, _ := newCredIOHandler(t)
	a := &auth.Auth{UID: "trae-rt", Nickname: "字节号",
		AccessToken: "jwt-rt", RefreshToken: "rt-rt", ExpiresAt: 1900000000, Domain: "trae.cn"}
	a.SetTraeRaw([]byte(`{"jwt":"jwt-rt","uid":"trae-rt","machine_id":"m-rt","device_id":"d-rt"}`))
	srcPool.Add(a)

	w := doCred(src, "GET", "/admin/accounts/trae-rt/export", "")
	if w.Code != http.StatusOK {
		t.Fatalf("导出应 200，得到 %d：%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	// ① 导出体必须含 trae 段（否则导入端无从恢复）。
	if !strings.Contains(body, `"trae"`) || !strings.Contains(body, "m-rt") {
		t.Fatalf("导出体缺 trae 段（凭据搬运丢失）：%s", body)
	}

	// ② 导入到另一个实例，凭据段必须完整还原。
	dst, dstPool, _ := newCredIOHandler(t)
	iw := doCred(dst, "POST", "/admin/accounts/import", body)
	if iw.Code != http.StatusOK {
		t.Fatalf("导入应 200，得到 %d：%s", iw.Code, iw.Body.String())
	}
	got := dstPool.AuthByUID("trae-rt")
	if got == nil {
		t.Fatal("导入后账号应在池中")
	}
	if got.Realm() != "trae" {
		t.Errorf("导入后 Realm() = %q, want trae", got.Realm())
	}
	if len(got.TraeRaw()) == 0 {
		t.Fatal("导入后 TraeRaw() 为空 —— trae 段在导出/导入往返中丢失")
	}
	if !strings.Contains(string(got.TraeRaw()), "m-rt") {
		t.Errorf("trae 段内容不完整：%s", got.TraeRaw())
	}
}

// TestExportImportQoderRoundTrips Qoder 账号经「导出 → 导入」后凭据段必须完整保留。
//
// ★ 与 trae 同型（2.31 踩过的坑）：exportOne 漏导凭据段 → 导入后 realmLocked
// 读不到段、账号被判成 cn，聊天必 ErrSessionDead。走 HTTP 导出体 → 导入端点。
func TestExportImportQoderRoundTrips(t *testing.T) {
	src, srcPool, _ := newCredIOHandler(t)
	a := &auth.Auth{UID: "qoder-rt", Nickname: "阿里号"}
	a.SetQoderRaw([]byte(`{"access_token":"at-qoder-rt","refresh_token":"rt-qoder","uid":"qoder-rt","realm":"cn"}`))
	srcPool.Add(a)

	w := doCred(src, "GET", "/admin/accounts/qoder-rt/export", "")
	if w.Code != http.StatusOK {
		t.Fatalf("导出应 200，得到 %d：%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	// ① 导出体必须含 qoder 段（否则导入端无从恢复）。
	if !strings.Contains(body, `"qoder"`) || !strings.Contains(body, "rt-qoder") {
		t.Fatalf("导出体缺 qoder 段（凭据搬运丢失）：%s", body)
	}

	// ② 导入到另一个实例，凭据段必须完整还原。
	dst, dstPool, _ := newCredIOHandler(t)
	iw := doCred(dst, "POST", "/admin/accounts/import", body)
	if iw.Code != http.StatusOK {
		t.Fatalf("导入应 200，得到 %d：%s", iw.Code, iw.Body.String())
	}
	got := dstPool.AuthByUID("qoder-rt")
	if got == nil {
		t.Fatal("导入后账号应在池中")
	}
	if got.Realm() != "qoder" {
		t.Errorf("导入后 Realm() = %q, want qoder", got.Realm())
	}
	if len(got.QoderRaw()) == 0 {
		t.Fatal("导入后 QoderRaw() 为空 —— qoder 段在导出/导入往返中丢失")
	}
	if !strings.Contains(string(got.QoderRaw()), "rt-qoder") {
		t.Errorf("qoder 段内容不完整：%s", got.QoderRaw())
	}
}

// TestExportUsesStoredRealmNotRoutingDecision realm 字段必须导出**持久化标识**
// 而非 Realm() 的路由结论。
//
// 差异出现在逃生门（global.enabled=false）下：Realm() 会把 global 降级成 cn，
// 若把降级结论写进导出文件，用户 A 机（纯 CN 模式）导出的文件拿到 B 机
// （开了国际版）导入后，那个国际版账号就永远被标成 cn —— 且因为
// RepairGlobalRealm 只修 codebuddy.ai 家族、workbuddy.ai 家族的 cn 被视作
// "用户显式意图"，这个污染再也不自愈。
func TestExportUsesStoredRealmNotRoutingDecision(t *testing.T) {
	h, p, _ := newCredIOHandler(t)
	a := &auth.Auth{UID: "u-global", AccessToken: "tok-g", Domain: "www.workbuddy.ai"}
	a.SetRealmForLogin("global")
	p.Add(a)

	// 打开逃生门：Realm() 此时会降级成 cn。
	auth.SetGlobalEnabled(false)
	defer auth.SetGlobalEnabled(true)

	if a.Realm() != "cn" {
		t.Fatalf("前置条件不成立：逃生门下 Realm() 应为 cn，实际 %q", a.Realm())
	}
	w := doCred(h, "GET", "/admin/accounts/u-global/export", "")
	if w.Code != http.StatusOK {
		t.Fatalf("导出应 200，得到 %d：%s", w.Code, w.Body.String())
	}
	var got struct {
		Auth struct {
			Realm string `json:"realm"`
		} `json:"auth"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Auth.Realm != "global" {
		t.Fatalf("导出 realm = %q，应为持久化标识 global 而非路由结论 cn——"+
			"否则逃生门期间导出的文件会把国际版账号永久污染成 CN", got.Auth.Realm)
	}
}

// TestExportAllSortedAndCounted 全量导出：确定性排序 + 计数 + 敏感提示。
//
// 排序断言不是洁癖：账号池是 map，不排序时两次导出的条目顺序随机，
// 用户拿两份文件 diff 会误以为"账号丢了/多了"。
func TestExportAllSortedAndCounted(t *testing.T) {
	h, p, _ := newCredIOHandler(t)
	for _, uid := range []string{"u-c", "u-a", "u-b"} {
		p.Add(testAuth(uid, "cn"))
	}
	w := doCred(h, "GET", "/admin/accounts/export", "")
	if w.Code != http.StatusOK {
		t.Fatalf("全量导出应 200，得到 %d：%s", w.Code, w.Body.String())
	}
	var got struct {
		Count    int `json:"count"`
		Accounts []struct {
			Account struct {
				UID string `json:"uid"`
			} `json:"account"`
		} `json:"accounts"`
		Warning string `json:"warning"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Count != 3 || len(got.Accounts) != 3 {
		t.Fatalf("count=%d len=%d, want 3", got.Count, len(got.Accounts))
	}
	uids := []string{got.Accounts[0].Account.UID, got.Accounts[1].Account.UID, got.Accounts[2].Account.UID}
	if uids[0] != "u-a" || uids[1] != "u-b" || uids[2] != "u-c" {
		t.Errorf("导出未按 uid 排序：%v", uids)
	}
	// warning 必须随文件走：它会被存进备忘录，提醒不能只写在面板上。
	if !strings.Contains(got.Warning, "凭证") {
		t.Errorf("导出体应带敏感信息提示，实际 %q", got.Warning)
	}
	if !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
		t.Errorf("全量导出也应是下载语义，实际 %q", w.Header().Get("Content-Disposition"))
	}
}

// TestImportRequiresTokenAndUID 缺 token / 缺 uid / 坏 JSON 必须拒绝且不落盘。
//
// 「不落盘」是这里的重点断言：写过半个坏文件比直接报错危害大得多 ——
// 它会进账号池、面板显示可用、每次对话都 401，用户完全不知道问题在哪。
func TestImportRequiresTokenAndUID(t *testing.T) {
	h, _, dir := newCredIOHandler(t)
	cases := []struct {
		name string
		body string
	}{
		{"空体", ``},
		{"非法 JSON", `{not json`},
		{"空对象", `{}`},
		{"缺 uid", `{"auth":{"accessToken":"tok1"}}`},
		{"缺 token", `{"account":{"uid":"u1"}}`},
		{"uid 只有空白", `{"auth":{"accessToken":"tok1"},"account":{"uid":"   "}}`},
		{"token 只有空白", `{"auth":{"accessToken":"  "},"account":{"uid":"u1"}}`},
		{"空数组", `{"accounts":[]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := doCred(h, "POST", "/admin/accounts/import", tc.body)
			if w.Code == http.StatusOK {
				t.Fatalf("非法请求不该 200：%s", w.Body.String())
			}
			ents, _ := os.ReadDir(dir)
			if len(ents) != 0 {
				t.Fatalf("被拒的请求却写入了文件：%v", ents)
			}
		})
	}
}

// TestImportRejectsUIDPathTraversal uid 会被拼进文件名，必须挡住目录穿越。
//
// 不设防时 uid="../../evil" 能让文件写到 auths 目录之外 —— 这是请求体直接
// 控制写入位置的典型形态，不依赖鉴权绕过即可利用（有 key 的用户即可）。
func TestImportRejectsUIDPathTraversal(t *testing.T) {
	h, _, dir := newCredIOHandler(t)
	cases := []string{
		`{"auth":{"accessToken":"tok1"},"account":{"uid":"../../evil"}}`,
		`{"auth":{"accessToken":"tok1"},"account":{"uid":"a/b"}}`,
		`{"auth":{"accessToken":"tok1"},"account":{"uid":".."}}`,
		`{"auth":{"accessToken":"tok1"},"account":{"uid":"a\\b"}}`,
	}
	for _, body := range cases {
		w := doCred(h, "POST", "/admin/accounts/import", body)
		if w.Code == http.StatusOK {
			t.Fatalf("含路径分隔符的 uid 必须被拒：%s", w.Body.String())
		}
		if ents, _ := os.ReadDir(dir); len(ents) != 0 {
			t.Fatalf("被拒的请求却写入了文件：%v", ents)
		}
	}
	// 目录穿越的实际后果检查：auths 目录的**父目录**只该有 auths 自己一个条目。
	// t.TempDir() 每例一个独立目录，若发生了 ../ 写出，父目录里会多出东西。
	parent := filepath.Dir(dir)
	ents, err := os.ReadDir(parent)
	if err != nil {
		t.Fatalf("读父目录: %v", err)
	}
	if len(ents) != 1 || filepath.Join(parent, ents[0].Name()) != dir {
		t.Fatalf("auths 目录的父目录出现了额外条目，疑似目录穿越写入：%v", ents)
	}
}

// TestImportSingleAccountLandsAndLoads 单条导入必须落成能被既有加载器认到的文件。
//
// 文件名规则（workbuddy-<uid>.json）是关键：auth.AuthFileGlob = "workbuddy*.json"，
// 名字不对则文件躺在目录里但永远不会被热加载 —— 表现为"导入成功了但账号没出现"，
// 而接口返回的是 200，排查时毫无线索。故这里一律用 auth.LoadDir 读回断言。
func TestImportSingleAccountLandsAndLoads(t *testing.T) {
	h, p, dir := newCredIOHandler(t)
	body := `{"auth":{"accessToken":"tok-imp","refreshToken":"rt-imp","expiresAt":1900000000,` +
		`"domain":"copilot.tencent.com","realm":"cn"},"account":{"uid":"u-imp","enterpriseId":"ent1",` +
		`"nickname":"13812345678"},"device_token":"dev-imp"}`
	w := doCred(h, "POST", "/admin/accounts/import", body)
	if w.Code != http.StatusOK {
		t.Fatalf("合法导入应 200，得到 %d：%s", w.Code, w.Body.String())
	}

	fp := filepath.Join(dir, "workbuddy-u-imp.json")
	if _, err := os.Stat(fp); err != nil {
		ents, _ := os.ReadDir(dir)
		t.Fatalf("文件名未按 workbuddy-<uid>.json 落盘（热加载 glob 为 workbuddy*.json）："+
			"stat %s: %v，目录内容 %v", fp, err, ents)
	}
	auths, err := auth.LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(auths) != 1 {
		t.Fatalf("应读回 1 个账号，实际 %d 个", len(auths))
	}
	got := auths[0]
	if got.UID != "u-imp" || got.AccessTokenValue() != "tok-imp" {
		t.Errorf("落盘内容失真：uid=%q at=%q", got.UID, got.AccessTokenValue())
	}
	if got.RefreshTokenValue() != "rt-imp" || got.DeviceToken != "dev-imp" {
		t.Errorf("refresh/device token 失真：rt=%q dev=%q",
			got.RefreshTokenValue(), got.DeviceToken)
	}
	if got.ExpiresAt != 1900000000 {
		t.Errorf("expiresAt = %d, want 1900000000", got.ExpiresAt)
	}
	if got.Nickname != "13812345678" || got.EnterpriseID != "ent1" {
		t.Errorf("account 段失真：nick=%q ent=%q", got.Nickname, got.EnterpriseID)
	}
	// 立即进池（不等 5s 目录轮询）：用户点完导入就该看到账号出现。
	if p.AuthByUID("u-imp") == nil {
		t.Error("导入的账号未进池（应走 Pool.Add 立即生效）")
	}

	// 文件权限必须 0600：里面有 refreshToken，同机其它用户不该能读。
	info, err := os.Stat(fp)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("凭证文件权限 = %04o, want 0600", perm)
	}
}

// TestImportBatchIsolatesBadItem 批量导入中单条坏数据不该拖垮整批。
//
// 用户在换机时一次贴 20 条，若第 3 条少个字段就全部拒绝，他要自己逐条比对
// 哪条有问题 —— 逐条独立处理 + 逐条报错才可用。同时**好数据必须真的落盘**，
// 这条断言防止"逐条处理"被实现成"遇到坏的就 return"。
func TestImportBatchIsolatesBadItem(t *testing.T) {
	h, p, dir := newCredIOHandler(t)
	body := `{"accounts":[
		{"auth":{"accessToken":"tok-a"},"account":{"uid":"u-ok-1"}},
		{"auth":{"accessToken":""},"account":{"uid":"u-bad"}},
		{"auth":{"accessToken":"tok-c"},"account":{"uid":"u-ok-2"}}
	]}`
	w := doCred(h, "POST", "/admin/accounts/import", body)
	if w.Code != http.StatusOK {
		t.Fatalf("含坏条目的批量导入应部分成功（200），得到 %d：%s", w.Code, w.Body.String())
	}
	var got struct {
		Total   int  `json:"total"`
		Saved   int  `json:"saved"`
		Failed  int  `json:"failed"`
		OK      bool `json:"ok"`
		Results []struct {
			UID    string `json:"uid"`
			OK     bool   `json:"ok"`
			Error  string `json:"error"`
			Action string `json:"action"`
		} `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Total != 3 || got.Saved != 2 || got.Failed != 1 || !got.OK {
		t.Fatalf("计数不对：total=%d saved=%d failed=%d ok=%v", got.Total, got.Saved, got.Failed, got.OK)
	}
	if got.Results[1].OK || got.Results[1].Error == "" {
		t.Errorf("坏条目应带错误信息：%+v", got.Results[1])
	}
	// 新建的条目 action 应为 created（重复导入才变 updated）。
	for _, i := range []int{0, 2} {
		if got.Results[i].Action != "created" {
			t.Errorf("第 %d 条 action = %q, want created", i+1, got.Results[i].Action)
		}
	}
	for _, uid := range []string{"u-ok-1", "u-ok-2"} {
		if p.AuthByUID(uid) == nil {
			t.Errorf("好条目 %s 未进池——批量处理不应因坏条目提前退出", uid)
		}
	}
	if p.AuthByUID("u-bad") != nil {
		t.Error("坏条目不该进池")
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 2 {
		t.Fatalf("应只落盘 2 个文件，实际 %d：%v", len(ents), ents)
	}
}

// TestImportWrappedAndBareArrayAndSingle 三种请求体形态都要能解析。
//
// 用户不会按我们的格式贴：他会从全量导出文件里整段复制（带 accounts 包装）、
// 手工拼数组、或只贴一条。三种都是真实用法，解析层兼容比 UI 层教育便宜。
//
// 反向断言也在里面：**未知形态不能被静默当成空成功**（返回 200 但 0 条），
// 那会让用户以为导入成功而实际什么都没发生。
func TestImportWrappedAndBareArrayAndSingle(t *testing.T) {
	cases := []struct {
		name string
		body string
		uids []string
	}{
		{
			"包装对象",
			`{"accounts":[{"auth":{"accessToken":"t1"},"account":{"uid":"w1"}},` +
				`{"auth":{"accessToken":"t2"},"account":{"uid":"w2"}}]}`,
			[]string{"w1", "w2"},
		},
		{
			"裸数组",
			`[{"auth":{"accessToken":"t1"},"account":{"uid":"b1"}}]`,
			[]string{"b1"},
		},
		{
			"单条对象",
			`{"auth":{"accessToken":"t1"},"account":{"uid":"s1"}}`,
			[]string{"s1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, p, _ := newCredIOHandler(t)
			w := doCred(h, "POST", "/admin/accounts/import", tc.body)
			if w.Code != http.StatusOK {
				t.Fatalf("应 200，得到 %d：%s", w.Code, w.Body.String())
			}
			for _, uid := range tc.uids {
				if p.AuthByUID(uid) == nil {
					t.Errorf("形态 %s 未导入 %s", tc.name, uid)
				}
			}
		})
	}
}

// TestImportRealmConflictPrefersDomain realm 与 domain 冲突时以 domain 为准。
//
// 场景：用户手工编辑 JSON 时把 realm 改成 cn，但 domain 仍是国际版域名。
// realm 一旦以 cn 落盘，auth.LoadDir 的 RepairGlobalRealm 只修「历史漏识家族」
// （codebuddy.ai），workbuddy.ai 家族的 cn 被视作"用户显式意图"而**不会**
// 自愈 —— 也就是这个号会永久读不到国际版模型。
//
// 代价不对称是判据：错标成 cn 的后果是永久不可用（要重登），
// 错标成 global 的后果只是走错网关（重登即可），所以倾向于相信 domain。
func TestImportRealmConflictPrefersDomain(t *testing.T) {
	h, _, dir := newCredIOHandler(t)
	body := `{"auth":{"accessToken":"t1","domain":"www.workbuddy.ai","realm":"cn"},` +
		`"account":{"uid":"u-conflict"}}`
	w := doCred(h, "POST", "/admin/accounts/import", body)
	if w.Code != http.StatusOK {
		t.Fatalf("应 200，得到 %d：%s", w.Code, w.Body.String())
	}
	auths, err := auth.LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(auths) != 1 {
		t.Fatalf("应读回 1 个账号，实际 %d 个", len(auths))
	}
	if got := auths[0].Realm(); got != "global" {
		t.Fatalf("realm = %q, want global（domain=workbuddy.ai 是上游事实值，"+
			"JSON 里被改错的 realm=cn 不该带入落盘）", got)
	}
	if got := auths[0].RealmStored(); got != "global" {
		t.Errorf("落盘 realm 标识 = %q, want global", got)
	}
}

// TestImportRealmWithoutDomainKeepsExplicit domain 缺失时只能信显式 realm。
//
// 上游部分响应不带 domain（admin_login.go 有同样注释），此时 JSON 里的 realm
// 是唯一线索，不能因为 domain 为空就一律降级成 cn —— 那会把用户在另一台机器上
// 明确标好的 global 账号打成 CN。
func TestImportRealmWithoutDomainKeepsExplicit(t *testing.T) {
	h, _, dir := newCredIOHandler(t)
	body := `{"auth":{"accessToken":"t1","realm":"global"},"account":{"uid":"u-nodom"}}`
	w := doCred(h, "POST", "/admin/accounts/import", body)
	if w.Code != http.StatusOK {
		t.Fatalf("应 200，得到 %d：%s", w.Code, w.Body.String())
	}
	auths, err := auth.LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(auths) != 1 {
		t.Fatalf("应读回 1 个账号，实际 %d 个", len(auths))
	}
	if got := auths[0].Realm(); got != "global" {
		t.Fatalf("domain 为空时应尊重显式 realm=global，实际 %q", got)
	}
}

// TestImportRejectsGarbageRealmButKeepsAccount 非法 realm 值只丢弃标识，不该整条拒绝。
//
// 用户可能把 realm 拼错（"GLobal"、"国际版"）或误填 codearts。整条拒绝会让
// 一个本来能用的账号导不进来，代价过大；丢弃非法标识、按 domain/缺省推断即可。
func TestImportRejectsGarbageRealmButKeepsAccount(t *testing.T) {
	h, _, dir := newCredIOHandler(t)
	body := `{"auth":{"accessToken":"t1","domain":"copilot.tencent.com","realm":"国际版"},` +
		`"account":{"uid":"u-badrealm"}}`
	w := doCred(h, "POST", "/admin/accounts/import", body)
	if w.Code != http.StatusOK {
		t.Fatalf("非法 realm 不该导致整条被拒，得到 %d：%s", w.Code, w.Body.String())
	}
	auths, err := auth.LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(auths) != 1 {
		t.Fatalf("应读回 1 个账号，实际 %d 个", len(auths))
	}
	if got := auths[0].Realm(); got != "cn" {
		t.Fatalf("非法 realm 应被丢弃并回落到 domain 推断的 cn，实际 %q", got)
	}
}

// TestImportIsIdempotentAndPreservesPoolState 重复导入幂等：覆盖凭证但不重置运行状态。
//
// 这是「token 过期后手工替换凭证」的主路径。若实现换成先 Remove 再 Add，
// credits/冷却/成本台账会被清空 —— 表现为"换个 token 余额就归零了"。
func TestImportIsIdempotentAndPreservesPoolState(t *testing.T) {
	h, p, dir := newCredIOHandler(t)
	first := `{"auth":{"accessToken":"tok-old","expiresAt":100},"account":{"uid":"u-idem","nickname":"13812345678"}}`
	if w := doCred(h, "POST", "/admin/accounts/import", first); w.Code != http.StatusOK {
		t.Fatalf("首次导入应 200，得到 %d：%s", w.Code, w.Body.String())
	}
	p.SetCredits("u-idem", 4242)

	second := `{"auth":{"accessToken":"tok-new","expiresAt":200},"account":{"uid":"u-idem","nickname":"13812345678"}}`
	w := doCred(h, "POST", "/admin/accounts/import", second)
	if w.Code != http.StatusOK {
		t.Fatalf("重复导入应 200，得到 %d：%s", w.Code, w.Body.String())
	}
	var got struct {
		Results []struct {
			Action string `json:"action"`
		} `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Results) != 1 || got.Results[0].Action != "updated" {
		t.Fatalf("重复导入应报 updated，实际 %+v", got.Results)
	}

	// ① token 被替换成新的。
	a := p.AuthByUID("u-idem")
	if a == nil {
		t.Fatal("账号应仍在池中")
	}
	if a.AccessTokenValue() != "tok-new" {
		t.Errorf("accessToken = %q, want tok-new", a.AccessTokenValue())
	}
	// ② 运行状态（credits）不被重置。
	if st, ok := p.Status("u-idem"); !ok || st.Credits != 4242 {
		t.Errorf("重复导入把 credits 重置了：%+v（应保留 4242）", st)
	}
	// ③ 目录里只有一个文件（同 uid 覆盖同路径），不是两个。
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("同 uid 重复导入应覆盖同一文件，实际落盘 %d 个：%v", len(ents), ents)
	}
}

// TestImportCodeartsCredentialAcceptsNoAccessToken codearts 条目不带 accessToken 也要能导入。
//
// codearts 域本就不用 accessToken 语义（鉴权靠 AK/SK 签名），auth.Parse 对它
// 有豁免。若导入侧照搬「accessToken 必填」就会把这条路径堵死 ——
// 而 CodeArts 的浏览器授权在手机端根本走不通（见 adminCodeartsImport 注释），
// 手工导入 AK/SK 是唯一可行路径，堵死等于该能力全废。
func TestImportCodeartsCredentialAcceptsNoAccessToken(t *testing.T) {
	h, _, dir := newCredIOHandler(t)
	body := `{"auth":{"realm":"codearts"},"account":{"uid":"codearts-abc12345"},` +
		`"codearts":{"access_key_id":"AKIDEXAMPLE","secret_access_key":"SECRETEXAMPLE"}}`
	w := doCred(h, "POST", "/admin/accounts/import", body)
	if w.Code != http.StatusOK {
		t.Fatalf("codearts 条目（无 accessToken）应被接受，得到 %d：%s", w.Code, w.Body.String())
	}
	auths, err := auth.LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(auths) != 1 {
		t.Fatalf("应读回 1 个账号，实际 %d 个", len(auths))
	}
	if got := auths[0].Realm(); got != "codearts" {
		t.Fatalf("realm = %q, want codearts（凭证段在即判 codearts）", got)
	}
	if raw := auths[0].CodeartsRaw(); len(raw) == 0 {
		t.Fatal("codearts 凭证段未落盘")
	}
}

// TestImportIncompleteCodeartsFallsBackToTokenRequired 残缺 codearts 段不构成豁免。
//
// 只有 AK 没 SK 的段签不出任何请求。若它也被当成"可用 codearts"，
// 就会同时发生两件坏事：① 账号被 realmLocked 判成 codearts（走错上游）；
// ② 豁免掉 accessToken 校验，放进一个完全不能用的账号。故必须回落到
// 「accessToken 必填」并拒绝。
func TestImportIncompleteCodeartsFallsBackToTokenRequired(t *testing.T) {
	h, _, dir := newCredIOHandler(t)
	body := `{"account":{"uid":"u-halfak"},` +
		`"codearts":{"access_key_id":"AKIDONLY"}}`
	w := doCred(h, "POST", "/admin/accounts/import", body)
	if w.Code == http.StatusOK {
		t.Fatalf("残缺 codearts 段且无 accessToken 应被拒：%s", w.Body.String())
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("被拒的请求却写入了文件：%v", ents)
	}
}

// TestExportImportRoundTripThroughHTTP 端到端：导出 → 原样导入另一实例 → 结果一致。
//
// 前面的 TestExportSingleAccountRoundTrips 走的是"落盘后 LoadDir"，覆盖的是
// 文件格式；本用例走的是"导出体直接 POST 给导入端点"，覆盖的是**两个端点之间**
// 的契约（导出字段名 ↔ 导入解析字段名）。两者缺一不可：前者漏掉导入解析器，
// 后者漏掉磁盘格式。
func TestExportImportRoundTripThroughHTTP(t *testing.T) {
	src, srcPool, _ := newCredIOHandler(t)
	a := testAuth("u-e2e", "global", "13800000000")
	a.RefreshToken = "rt-e2e"
	a.Domain = "www.workbuddy.ai"
	srcPool.Add(a)

	exported := doCred(src, "GET", "/admin/accounts/u-e2e/export", "")
	if exported.Code != http.StatusOK {
		t.Fatalf("导出失败 %d：%s", exported.Code, exported.Body.String())
	}

	dst, dstPool, _ := newCredIOHandler(t)
	imp := doCred(dst, "POST", "/admin/accounts/import", exported.Body.String())
	if imp.Code != http.StatusOK {
		t.Fatalf("导入导出体失败 %d：%s", imp.Code, imp.Body.String())
	}
	got := dstPool.AuthByUID("u-e2e")
	if got == nil {
		t.Fatal("往返后账号未进目标池")
	}
	if got.AccessTokenValue() != "tok-"+a.UID || got.RefreshTokenValue() != "rt-e2e" {
		t.Errorf("token 往返失真：at=%q rt=%q", got.AccessTokenValue(), got.RefreshTokenValue())
	}
	if got.Realm() != "global" {
		t.Errorf("realm 往返失真：%q", got.Realm())
	}
	if got.DomainValue() != "www.workbuddy.ai" {
		t.Errorf("domain 往返失真：%q", got.DomainValue())
	}
	if got.Nickname != "13800000000" {
		t.Errorf("nickname 往返失真：%q", got.Nickname)
	}
}

// TestCredIORoutesRequireAuth 三条路由都必须走鉴权。
//
// 导出端点会把 refreshToken 明文吐出来，鉴权缺失等于任何人都能拉走全部账号。
// 这里用"不带 Authorization 头"验证 401 —— 与 withAuth 的既有契约一致。
func TestCredIORoutesRequireAuth(t *testing.T) {
	dir := t.TempDir()
	p := pool.New("")
	h := NewHandler(Config{Pool: p, APIKey: "test-key", AdminEnabled: true, AuthDir: dir})
	p.Add(testAuth("u-auth", "cn"))

	cases := []struct{ method, path, body string }{
		{"GET", "/admin/accounts/u-auth/export", ""},
		{"GET", "/admin/accounts/export", ""},
		{"POST", "/admin/accounts/import", `{"auth":{"accessToken":"t"},"account":{"uid":"u"}}`},
	}
	for _, tc := range cases {
		var r *http.Request
		if tc.body == "" {
			r = httptest.NewRequest(tc.method, tc.path, nil)
		} else {
			r = httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s 未带鉴权应 401，实际 %d", tc.method, tc.path, w.Code)
		}
	}
}

// TestImportRequiresAuthDirConfigured 未配置 auth_dir 时必须明确拒绝而不是假装成功。
//
// 没有 auth_dir 就没有落盘位置，静默 200 会让用户以为导入成功 —— 实际下次
// 重启账号全无。用 501 明确表达"这个部署形态不支持该功能"。
func TestImportRequiresAuthDirConfigured(t *testing.T) {
	p := pool.New("")
	h := NewHandler(Config{Pool: p, APIKey: "test-key", AdminEnabled: true})
	w := doCred(h, "POST", "/admin/accounts/import",
		`{"auth":{"accessToken":"t"},"account":{"uid":"u1"}}`)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("未配 auth_dir 应 501，实际 %d：%s", w.Code, w.Body.String())
	}
}

// TestImportRouteNotShadowedByUIDRoute 路由不能互相遮蔽。
//
// `/admin/accounts/export` 与 `/admin/accounts/{uid}` 在 Go 1.22 的 ServeMux 下
// 是两条不同模式（末段字面量 vs 通配），但若顺序或模式写错，GET export 会被
// 当成 uid="export" 的账号详情查询 —— 表现为导出端点返回 404「account not found」，
// 排查时很难联想到路由问题。
func TestImportRouteNotShadowedByUIDRoute(t *testing.T) {
	h, p, _ := newCredIOHandler(t)
	p.Add(testAuth("u-route", "cn"))

	w := doCred(h, "GET", "/admin/accounts/export", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /admin/accounts/export 应命中全量导出，实际 %d：%s",
			w.Code, w.Body.String())
	}
	var got struct {
		Accounts []json.RawMessage `json:"accounts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("响应不是导出结构（可能被 {uid} 路由遮蔽）：%s", w.Body.String())
	}
	// 逐条导出的路由也必须仍然可用。
	w2 := doCred(h, "GET", "/admin/accounts/u-route/export", "")
	if w2.Code != http.StatusOK {
		t.Fatalf("GET /admin/accounts/{uid}/export 应 200，实际 %d：%s",
			w2.Code, w2.Body.String())
	}
	var one struct {
		Account struct {
			UID string `json:"uid"`
		} `json:"account"`
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &one); err != nil {
		t.Fatalf("单条导出结构解析失败：%s", w2.Body.String())
	}
	if one.Account.UID != "u-route" {
		t.Errorf("单条导出 uid = %q, want u-route", one.Account.UID)
	}
}
