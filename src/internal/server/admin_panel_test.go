package server

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/logring"
	"workbuddy2api/internal/pool"
)

// testAuth 造一个指定 realm 的账号。
//
// 分两条构造路径（反映真实的两类凭证形态）：
//   - cn/global：OAuth 登录路径，realm 由 SetRealmForLogin 显式设定；
//   - codearts：AK/SK 凭证链，realm 靠 codearts 凭证段 + 持久化标识判定
//     （SetRealmForLogin 刻意只接受 cn/global，见其注释）。
func testAuth(uid, realm string, nickname ...string) *auth.Auth {
	a := &auth.Auth{UID: uid, AccessToken: "tok-" + uid}
	if len(nickname) > 0 {
		a.Nickname = nickname[0]
	}
	if realm == "codearts" {
		a.SetCodeartsRaw([]byte(`{"access_key_id":"AK` + uid + `"}`))
		return a
	}
	a.SetRealmForLogin(realm)
	return a
}

// parseIP4 解析点分十进制 IPv4（测试辅助，失败即 Fatal）。
func parseIP4(t *testing.T, s string) net.IP {
	t.Helper()
	ip := net.ParseIP(s)
	if ip == nil {
		t.Fatalf("bad test IP: %s", s)
	}
	return ip
}

// newPanelHandler 构造一个启用了管理面的 handler（无上游依赖，纯观测端点可用）。
func newPanelHandler(t *testing.T, ring *logring.Ring) (*Handler, *pool.Pool) {
	t.Helper()
	p := pool.New("")
	return NewHandler(Config{
		Pool:         p,
		APIKey:       "test-key",
		AdminEnabled: true,
		LogRing:      ring,
		Version:      "2.0.0",
		Started:      time.Now(),
		Listen:       "127.0.0.1:7863",
		StateFile:    "./data/state.json",
	}), p
}

// doPanel 发一次带鉴权的请求。
func doPanel(h *Handler, method, path, body string) *httptest.ResponseRecorder {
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

func TestOverviewEndpoint(t *testing.T) {
	h, p := newPanelHandler(t, logring.NewRing(10))
	p.Add(testAuth("u1", "cn"))
	p.Add(testAuth("u2", "codearts"))

	w := doPanel(h, "GET", "/admin/overview", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["total"].(float64) != 2 {
		t.Errorf("total = %v, want 2", got["total"])
	}
	if got["version"] != "2.0.0" {
		t.Errorf("version = %v, want 2.0.0", got["version"])
	}
	// ★ 五个域必须全部出现（面板据此稳定渲染，含 0 账号的域）。
	//
	// 2.41 修的真缺陷：realmTotals/realm_servable 早期只列 cn/global/codearts，
	// 漏了 trae/qoder → 面板那两盏域状态灯恒显示 0 / 不可服务，用户以为"没配号"。
	// 本用例是那个修复的回归锚：任何"加域却漏列"都会让它变红。
	rt, ok := got["realm_totals"].(map[string]any)
	if !ok {
		t.Fatalf("realm_totals missing: %v", got["realm_totals"])
	}
	for _, realm := range []string{"cn", "global", "codearts", "trae", "qoder"} {
		if _, ok := rt[realm]; !ok {
			t.Errorf("realm_totals missing %q (must always be present): %v", realm, rt)
		}
	}
	rs, ok := got["realm_servable"].(map[string]any)
	if !ok {
		t.Fatalf("realm_servable missing: %v", got["realm_servable"])
	}
	for _, realm := range []string{"cn", "global", "codearts", "trae", "qoder"} {
		if _, ok := rs[realm]; !ok {
			t.Errorf("realm_servable missing %q (must always be present): %v", realm, rs)
		}
	}
	if got["uptime_sec"].(float64) < 0 {
		t.Errorf("uptime_sec = %v, want >= 0", got["uptime_sec"])
	}
}

// TestOverviewRealmTotalsReflectQoderAccount 面板域卡片必须反映真实账号数。
//
// ★ 锁 2.41 缺陷的另一面：不仅"键要在"，值也要对 —— 往池里加一个 qoder 账号后，
// overview.realm_totals.qoder.total 必须≥1、realm_servable.qoder 必须为 true。
// 只断言"键存在"抓不住"键在但值恒 0"的回归。
func TestOverviewRealmTotalsReflectQoderAccount(t *testing.T) {
	h, p := newPanelHandler(t, logring.NewRing(10))
	p.Add(qoderTestAuth("qd-ov"))

	w := doPanel(h, "GET", "/admin/overview", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	rt := got["realm_totals"].(map[string]any)
	qt, ok := rt["qoder"].(map[string]any)
	if !ok {
		t.Fatalf("realm_totals.qoder 缺失：%v", rt)
	}
	if tot, _ := qt["total"].(float64); tot < 1 {
		t.Errorf("realm_totals.qoder.total = %v, want >= 1（面板域卡片应反映真实账号数）", qt["total"])
	}
	rs := got["realm_servable"].(map[string]any)
	if s, _ := rs["qoder"].(bool); !s {
		t.Errorf("realm_servable.qoder = %v, want true（有健康 qoder 账号即可服务）", rs["qoder"])
	}
}

func TestAccountsFilterByRealm(t *testing.T) {
	h, p := newPanelHandler(t, nil)
	p.Add(testAuth("cn1", "cn"))
	p.Add(testAuth("cn2", "cn"))
	p.Add(testAuth("gl1", "global"))

	w := doPanel(h, "GET", "/admin/accounts?realm=cn", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var got struct {
		Accounts []map[string]any `json:"accounts"`
		Count    int              `json:"count"`
		Total    int              `json:"total"`
	}
	json.Unmarshal(w.Body.Bytes(), &got)
	if got.Count != 2 || got.Total != 3 {
		t.Errorf("count/total = %d/%d, want 2/3", got.Count, got.Total)
	}
}

func TestAccountsSearchQuery(t *testing.T) {
	h, p := newPanelHandler(t, nil)
	p.Add(testAuth("uid-aaa", "cn", "Alice"))
	p.Add(testAuth("uid-bbb", "cn", "Bob"))

	// 按昵称搜（大小写不敏感）。
	w := doPanel(h, "GET", "/admin/accounts?q=alice", "")
	var got struct {
		Accounts []map[string]any `json:"accounts"`
	}
	json.Unmarshal(w.Body.Bytes(), &got)
	if len(got.Accounts) != 1 {
		t.Fatalf("q=alice matched %d accounts, want 1", len(got.Accounts))
	}
	// 按 uid 搜。
	w = doPanel(h, "GET", "/admin/accounts?q=bbb", "")
	json.Unmarshal(w.Body.Bytes(), &got)
	if len(got.Accounts) != 1 {
		t.Fatalf("q=bbb matched %d accounts, want 1", len(got.Accounts))
	}
}

func TestAccountGetNotFound(t *testing.T) {
	h, _ := newPanelHandler(t, nil)
	w := doPanel(h, "GET", "/admin/accounts/missing", "")
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", w.Code)
	}
}

func TestAccountGetIncludesRealm(t *testing.T) {
	h, p := newPanelHandler(t, nil)
	p.Add(testAuth("u1", "codearts"))
	w := doPanel(h, "GET", "/admin/accounts/u1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	var got map[string]any
	json.Unmarshal(w.Body.Bytes(), &got)
	if got["realm"] != "codearts" {
		t.Errorf("realm = %v, want codearts", got["realm"])
	}
	if _, ok := got["label"]; !ok {
		t.Error("label missing (panel renders nickname(uid8) inline)")
	}
}

func TestLogsEndpointEmptyRing(t *testing.T) {
	// LogRing 未注入（nil）→ 返回空集而非 501（面板日志页应正常渲染"暂无日志"）。
	h, _ := newPanelHandler(t, nil)
	w := doPanel(h, "GET", "/admin/logs", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var got struct {
		Entries []any `json:"entries"`
		Next    int   `json:"next"`
	}
	json.Unmarshal(w.Body.Bytes(), &got)
	if got.Next != 0 {
		t.Errorf("next = %d, want 0", got.Next)
	}
}

func TestLogsEndpointIncremental(t *testing.T) {
	ring := logring.NewRing(50)
	ring.Write([]byte("checkin ok uid=u1\n"))
	ring.Write([]byte("| #001 | 12:00:00 | model | cn | 200 |\n"))
	h, _ := newPanelHandler(t, ring)

	w := doPanel(h, "GET", "/admin/logs?since=0", "")
	var got struct {
		Entries []logring.LogEntry `json:"entries"`
		Next    int                `json:"next"`
	}
	json.Unmarshal(w.Body.Bytes(), &got)
	if len(got.Entries) != 2 || got.Next != 2 {
		t.Fatalf("entries/next = %d/%d, want 2/2", len(got.Entries), got.Next)
	}
	// 频道过滤。
	w = doPanel(h, "GET", "/admin/logs?since=0&ch=task", "")
	json.Unmarshal(w.Body.Bytes(), &got)
	if len(got.Entries) != 1 || got.Entries[0].Ch != logring.ChTask {
		t.Fatalf("task filter = %+v, want 1 task entry", got.Entries)
	}
	// 非法频道 → 400。
	w = doPanel(h, "GET", "/admin/logs?ch=bogus", "")
	if w.Code != http.StatusBadRequest {
		t.Errorf("bogus channel status = %d, want 400", w.Code)
	}
}

func TestConfigMasking(t *testing.T) {
	h, _ := newPanelHandler(t, nil)
	w := doPanel(h, "GET", "/admin/config", "")
	var got panelConfigView
	json.Unmarshal(w.Body.Bytes(), &got)
	if !got.HasAPIKey {
		t.Error("has_api_key = false, want true")
	}
	// 真实密钥绝不能出现在响应里。
	if strings.Contains(w.Body.String(), "test-key") {
		t.Error("GET /admin/config leaked the raw API key")
	}
	if !strings.Contains(got.APIKeyMasked, "*") {
		t.Errorf("api_key_masked = %q, want masked form", got.APIKeyMasked)
	}
}

func TestMaskKey(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"short", "*****"},
		{"0123456789ab", "************"}, // 12 位：全掩码（保留首尾会泄露过多）
		{"wb2h-0123456789abcdef", "wb2h" + strings.Repeat("*", 8) + "cdef"},
	}
	for _, c := range cases {
		if got := maskKey(c.in); got != c.want {
			t.Errorf("maskKey(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestShareStatusNeverLeaksKey(t *testing.T) {
	h, _ := newPanelHandler(t, nil)
	w := doPanel(h, "GET", "/admin/share/status", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if strings.Contains(w.Body.String(), "test-key") {
		t.Error("GET /admin/share/status leaked the raw API key")
	}
}

func TestJobsUnknownKind(t *testing.T) {
	h, _ := newPanelHandler(t, nil)
	w := doPanel(h, "POST", "/admin/jobs/bogus", "")
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400 for unknown kind", w.Code)
	}
}

func TestJobsSchedulerUnset(t *testing.T) {
	// Scheduler 未注入 → 501 NotImplemented（明确的"未配置"语义，不是 500）。
	h, _ := newPanelHandler(t, nil)
	w := doPanel(h, "POST", "/admin/jobs/checkin", "")
	if w.Code != http.StatusNotImplemented {
		t.Errorf("status = %d, want 501 when scheduler unset", w.Code)
	}
}

func TestJobGetNotFound(t *testing.T) {
	h, _ := newPanelHandler(t, nil)
	w := doPanel(h, "GET", "/admin/jobs/nope-1", "")
	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", w.Code)
	}
}

func TestJobRegistryLifecycle(t *testing.T) {
	reg := newJobRegistry()
	j := reg.start("checkin")
	if j.State != jobRunning {
		t.Fatalf("new job state = %q, want running", j.State)
	}
	if !reg.running("checkin") {
		t.Error("running(checkin) = false right after start")
	}
	reg.addResults(j, jobResultRow{UID: "u1", Kind: "ok"})
	reg.finish(j, jobDone, nil)
	if reg.running("checkin") {
		t.Error("running(checkin) = true after finish")
	}
	got, ok := reg.get(j.ID)
	if !ok {
		t.Fatal("get after finish returned not-found")
	}
	if got.State != jobDone || len(got.Results) != 1 {
		t.Errorf("got state=%q results=%d, want done/1", got.State, len(got.Results))
	}
	// finish 幂等：重复调用不覆盖终态与耗时。
	before := got.Finished
	reg.finish(j, jobFailed, nil)
	again, _ := reg.get(j.ID)
	if again.State != jobDone {
		t.Errorf("second finish changed state to %q, want done (idempotent)", again.State)
	}
	if !again.Finished.Equal(before) {
		t.Error("second finish changed Finished timestamp")
	}
}

func TestJobRegistrySnapshotIsCopy(t *testing.T) {
	reg := newJobRegistry()
	j := reg.start("travel")
	reg.addResults(j, jobResultRow{UID: "u1"})
	got, _ := reg.get(j.ID)
	got.Results[0].UID = "mutated"
	again, _ := reg.get(j.ID)
	if again.Results[0].UID != "u1" {
		t.Error("registry results mutated through snapshot")
	}
}

func TestJobRegistryEvictionKeepsRunning(t *testing.T) {
	reg := newJobRegistry()
	// 起一个长时间运行的任务，再塞满并超过容量。
	running := reg.start("checkin")
	for i := 0; i < jobHistoryCap+10; i++ {
		done := reg.start("travel")
		reg.finish(done, jobDone, nil)
	}
	if _, ok := reg.get(running.ID); !ok {
		t.Error("running job was evicted; panels would see a 404 mid-poll")
	}
	if n := len(reg.list()); n > jobHistoryCap {
		t.Errorf("registry holds %d jobs, want <= %d", n, jobHistoryCap)
	}
}

func TestJobRegistryListOrder(t *testing.T) {
	reg := newJobRegistry()
	first := reg.start("checkin")
	reg.finish(first, jobDone, nil)
	time.Sleep(2 * time.Millisecond)
	second := reg.start("travel")
	reg.finish(second, jobDone, nil)

	list := reg.list()
	if len(list) != 2 {
		t.Fatalf("list len = %d, want 2", len(list))
	}
	if list[0].ID != second.ID {
		t.Errorf("list[0] = %s, want newest (%s) first", list[0].ID, second.ID)
	}
}

func TestListenPortParsing(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{":7863", 7863},
		{"127.0.0.1:8080", 8080},
		{"0.0.0.0:80", 80},
		{"bogus", 7863},
		{":0", 7863},
		{":99999", 7863},
		{"", 7863},
	}
	for _, c := range cases {
		if got := listenPort(c.in); got != c.want {
			t.Errorf("listenPort(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestIsPrivateV4(t *testing.T) {
	private := []string{"10.0.0.1", "192.168.1.10", "172.16.0.1", "172.31.255.254"}
	public := []string{"8.8.8.8", "172.32.0.1", "172.15.0.1", "192.169.0.1"}
	for _, s := range private {
		if !isPrivateV4(parseIP4(t, s)) {
			t.Errorf("isPrivateV4(%s) = false, want true", s)
		}
	}
	for _, s := range public {
		if isPrivateV4(parseIP4(t, s)) {
			t.Errorf("isPrivateV4(%s) = true, want false", s)
		}
	}
}

func TestParseIntStrict(t *testing.T) {
	if n, err := parseIntStrict("42"); err != nil || n != 42 {
		t.Errorf("parseIntStrict(42) = (%d, %v)", n, err)
	}
	if n, err := parseIntStrict(" -7 "); err != nil || n != -7 {
		t.Errorf("parseIntStrict(-7) = (%d, %v)", n, err)
	}
	for _, bad := range []string{"", "abc", "1x", "+"} {
		if _, err := parseIntStrict(bad); err == nil {
			t.Errorf("parseIntStrict(%q) succeeded, want error", bad)
		}
	}
}

func TestItoa(t *testing.T) {
	cases := map[int]string{0: "0", 1: "1", 7863: "7863", -5: "-5", 65535: "65535"}
	for in, want := range cases {
		if got := itoa(in); got != want {
			t.Errorf("itoa(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestValidLoginUID(t *testing.T) {
	ok := []string{"abc", "A1-b_2", "550e8400-e29b-41d4-a716-446655440000"}
	bad := []string{"", "../etc/passwd", "a/b", "a\\b", "a b", strings.Repeat("x", 65)}
	for _, s := range ok {
		if !validLoginUID(s) {
			t.Errorf("validLoginUID(%q) = false, want true", s)
		}
	}
	for _, s := range bad {
		if validLoginUID(s) {
			t.Errorf("validLoginUID(%q) = true, want false", s)
		}
	}
}

func TestShortState(t *testing.T) {
	if got := shortState("0123456789abcdef"); got != "01234567" {
		t.Errorf("shortState = %q, want 01234567", got)
	}
	if got := shortState("abc"); got != "abc" {
		t.Errorf("shortState(short) = %q, want abc", got)
	}
}

func TestAdminRequiredAuth(t *testing.T) {
	h, _ := newPanelHandler(t, nil)
	// 不带密钥的请求必须 401（面板端点全部在鉴权面内）。
	r := httptest.NewRequest("GET", "/admin/overview", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated /admin/overview = %d, want 401", w.Code)
	}
}

func TestAdminDisabledRoutesAre404(t *testing.T) {
	// AdminEnabled=false 时 /admin/* 一律 404（不暴露管理面存在）。
	p := pool.New("")
	h := NewHandler(Config{Pool: p, APIKey: "test-key", AdminEnabled: false})
	r := httptest.NewRequest("GET", "/admin/overview", nil)
	r.Header.Set("Authorization", "Bearer test-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Errorf("admin-disabled /admin/overview = %d, want 404", w.Code)
	}
}

func TestConfigSaveRequiresConfigPath(t *testing.T) {
	h, _ := newPanelHandler(t, nil) // ConfigPath 为空
	w := doPanel(h, "POST", "/admin/config", `{"listen":":9000"}`)
	if w.Code != http.StatusNotImplemented {
		t.Errorf("status = %d, want 501 when config_path unset", w.Code)
	}
}

func TestConfigSaveRejectsNonWhitelist(t *testing.T) {
	h, _ := newPanelHandler(t, nil)
	// 建一个真实存在的 config.json：端点先读后合并（读失败是 500，会掩盖 400 语义）。
	cfgPath := t.TempDir() + "/config.json"
	if err := os.WriteFile(cfgPath, []byte(`{"listen":":7863","api_key":"test-key"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h.cfg.ConfigPath = cfgPath
	// 空体 → 400。
	if w := doPanel(h, "POST", "/admin/config", ""); w.Code != http.StatusBadRequest {
		t.Errorf("empty body status = %d, want 400", w.Code)
	}
	// 合法 JSON 但无白名单键 → 400（明确告知可写键）。
	w := doPanel(h, "POST", "/admin/config", `{"api_key":"hacked"}`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("non-whitelist status = %d, want 400; body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "writable") {
		t.Error("400 body should list the writable keys")
	}
	// 原文件必须未被改写（api_key 不在白名单，不能被面板改掉）。
	after, _ := os.ReadFile(cfgPath)
	if !strings.Contains(string(after), "test-key") {
		t.Error("api_key was overwritten despite not being whitelisted")
	}
}

func TestConfigSaveWritesWhitelistedKey(t *testing.T) {
	h, _ := newPanelHandler(t, nil)
	cfgPath := t.TempDir() + "/config.json"
	if err := os.WriteFile(cfgPath, []byte(`{"listen":":7863","api_key":"test-key"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h.cfg.ConfigPath = cfgPath

	w := doPanel(h, "POST", "/admin/config", `{"listen":":9000"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	var got map[string]any
	json.Unmarshal(w.Body.Bytes(), &got)
	if got["restart"] != true {
		t.Error("restart flag missing: panel must tell the user a restart is needed")
	}
	after, _ := os.ReadFile(cfgPath)
	var doc map[string]any
	if err := json.Unmarshal(after, &doc); err != nil {
		t.Fatalf("written config is not valid JSON: %v", err)
	}
	if doc["listen"] != ":9000" {
		t.Errorf("listen = %v, want :9000", doc["listen"])
	}
	// 非白名单键必须保留原值（合并语义，不是整体覆写）。
	if doc["api_key"] != "test-key" {
		t.Errorf("api_key = %v, want preserved test-key", doc["api_key"])
	}
}

func TestConfigSavePreservesUnknownKeys(t *testing.T) {
	// 配置文件里含网关未来版本才认识的键时，面板保存不得把它们抹掉
	// （整体覆写会让升级后的配置被移动端悄悄降级）。
	h, _ := newPanelHandler(t, nil)
	cfgPath := t.TempDir() + "/config.json"
	if err := os.WriteFile(cfgPath,
		[]byte(`{"listen":":7863","future_key":{"x":1},"api_key":"test-key"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h.cfg.ConfigPath = cfgPath
	if w := doPanel(h, "POST", "/admin/config", `{"listen":":8000"}`); w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	after, _ := os.ReadFile(cfgPath)
	if !strings.Contains(string(after), "future_key") {
		t.Error("unknown config key was dropped by panel save")
	}
}

// TestConfigExposesRotate 模型轮转配置透出到 GET /admin/config（2.31）。
//
// 为什么必须测「读」：面板的模型轮转卡读的是 /admin/config 的 rotate 段。
// 若后端只支持写（白名单有 "rotate"）而不透出，用户打开设置页永远看到空配置，
// 会以为没生效 → 反复重配甚至乱改。这是「写读不对称」的典型坑。
func TestConfigExposesRotate(t *testing.T) {
	h, _ := newPanelHandler(t, nil)
	h.cfg.Rotate = RotateConfig{
		Enabled:  true,
		Name:     "轮转",
		Models:   []string{"cn:glm-4.6", "global:gpt-5.4"},
		Strategy: "random",
	}
	w := doPanel(h, "GET", "/admin/config", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var view panelConfigView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if !view.Rotate.Enabled {
		t.Error("rotate.enabled not exposed")
	}
	if view.Rotate.Name != "轮转" {
		t.Errorf("rotate.name = %q, want 轮转", view.Rotate.Name)
	}
	if len(view.Rotate.Models) != 2 || view.Rotate.Models[1] != "global:gpt-5.4" {
		t.Errorf("rotate.models = %v", view.Rotate.Models)
	}
	if view.Rotate.Strategy != "random" {
		t.Errorf("rotate.strategy = %q, want random", view.Rotate.Strategy)
	}
	// JSON 键名必须是 config.json 同形的（面板直接回写这一整段）。
	if !strings.Contains(w.Body.String(), `"rotate"`) {
		t.Error("response must carry a top-level \"rotate\" key")
	}
}

// TestConfigSaveRotateRoundTrip 面板写入 rotate 段后可被读回（形状闭环，2.31）。
//
// 端到端形状校验：面板用 Json.raw 构造的嵌套对象 → adminConfigSave 合并 →
// 文件里是**对象**（不是被引号包住的字符串）→ 再次 GET 能读回同形结构。
// 单测 adminConfigSave 只验 200 会漏掉「写成字符串」这类形状错误。
func TestConfigSaveRotateRoundTrip(t *testing.T) {
	h, _ := newPanelHandler(t, nil)
	cfgPath := t.TempDir() + "/config.json"
	if err := os.WriteFile(cfgPath, []byte(`{"listen":":7863"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h.cfg.ConfigPath = cfgPath

	body := `{"rotate":{"enabled":true,"name":"轮转","models":["cn:a","trae:b"],"strategy":"round_robin"}}`
	if w := doPanel(h, "POST", "/admin/config", body); w.Code != http.StatusOK {
		t.Fatalf("save status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	// 落盘必须是 JSON 对象（rotate 的值是 {...} 而非 "{...}" 字符串）。
	after, _ := os.ReadFile(cfgPath)
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(after, &doc); err != nil {
		t.Fatalf("written config invalid: %v", err)
	}
	var rot RotateConfig
	if err := json.Unmarshal(doc["rotate"], &rot); err != nil {
		t.Fatalf("rotate is not an object: %v (raw=%s)", err, doc["rotate"])
	}
	if !rot.Enabled || rot.Name != "轮转" || len(rot.Models) != 2 {
		t.Errorf("round-trip lost data: %+v", rot)
	}
	// listen 等非 rotate 键保留（合并语义）。
	if !strings.Contains(string(after), ":7863") {
		t.Error("unrelated key dropped on rotate save")
	}
}

func TestRandomAPIKeyShape(t *testing.T) {
	k := randomAPIKey()
	if !strings.HasPrefix(k, "wb2h-") {
		t.Errorf("key %q lacks wb2h- prefix", k)
	}
	if len(k) != len("wb2h-")+32 {
		t.Errorf("key len = %d, want %d", len(k), len("wb2h-")+32)
	}
	// 两次生成必须不同（熵源正常）。
	if k == randomAPIKey() {
		t.Error("two generated keys are identical; entropy source is broken")
	}
}

// ── 账号详情必须透出 domain（只读诊断）────────────────────────────────────────

// TestAccountDetailExposesDomain 账号详情接口必须返回 domain 字段。
//
// 为什么必须透出：realm 是我们**算出来的结论**，domain 是上游下发的**事实值**。
// 「有国际版账号却用不了国际版 / 读不到余额」这类故障，根因正是二者冲突
// （如 domain=codebuddy.ai 却被判 realm=cn）—— 看不到 domain 就只能靠猜。
// 本项目已在同类问题上因缺观测连续误判过两轮（见 oauth 回调打空的排查教训），
// 这条就是那个教训的直接产物。
//
// 不修会怎样：下次再出 realm 判定类问题，仍然只能盲猜、逐个版本让用户真机试。
func TestAccountDetailExposesDomain(t *testing.T) {
	h, p := newPanelHandler(t, logring.NewRing(10))
	p.Add(testAuth("u1", "cn"))

	w := doPanel(h, "GET", "/admin/accounts/u1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v (body=%s)", err, w.Body.String())
	}
	if _, ok := body["realm"]; !ok {
		t.Error("账号详情缺少 realm 字段（既有契约，不得退化）")
	}
	if _, ok := body["domain"]; !ok {
		t.Error("账号详情缺少 domain 字段 —— 路由判定偏差时无法自证（缺判据只能盲猜）")
	}
	t.Log(">>> 账号详情同时透出 realm（结论）与 domain（事实依据）")
}

// TestConfigExposesPromptReinforce 面板配置视图透出末尾重申开关（2.39）。
//
// 面板需要显示"当前是否开了重申"，否则用户改完看不出状态（同 2.32 rotate
// 的"写读不对称"教训：能写不能读 → 用户以为没生效反复重配）。
func TestConfigExposesPromptReinforce(t *testing.T) {
	h, _ := newPanelHandler(t, nil)

	// 未开启：false。
	if w := doPanel(h, "GET", "/admin/config", ""); w.Code == 200 {
		var view panelConfigView
		json.Unmarshal(w.Body.Bytes(), &view)
		if view.PromptReinforce {
			t.Error("reinforce 未配置却报 true")
		}
		if !strings.Contains(w.Body.String(), `"prompt_reinforce"`) {
			t.Error("响应应含 prompt_reinforce 键")
		}
	}

	// 注入 ReinforceText（模拟已开启）→ true。
	h.cfg.ReinforceText = "规则重申"
	w := doPanel(h, "GET", "/admin/config", "")
	var view panelConfigView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if !view.PromptReinforce {
		t.Error("ReinforceText 非空时应报 prompt_reinforce=true")
	}
}

// ── 两级筛选（平台 → 区域）的 realm 多值支持（3.45）────────────────────────

// TestAccountsFilterMultiRealm 一次接口调用要能拿回多个 realm 的账号。
//
// ★ 锚在**接口行为**上，不是 parseRealmFilter 的返回值：面板账号页改成
// 「一级平台 → 二级区域」后，二级停在「全部区域」时客户端发的是
// ?realm=cn,global。断言的是「列表里同时出现两个域的号 + count/total 口径正确」。
// 只测解析函数抓不住「解析对了但 handler 没接上」这类回归。
func TestAccountsFilterMultiRealm(t *testing.T) {
	h, p := newPanelHandler(t, nil)
	p.Add(testAuth("cn1", "cn"))
	p.Add(testAuth("gl1", "global"))
	p.Add(testAuth("cd1", "codearts"))

	w := doPanel(h, "GET", "/admin/accounts?realm=cn,global", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	var got struct {
		Accounts []map[string]any `json:"accounts"`
		Count    int              `json:"count"`
		Total    int              `json:"total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Count != 2 || got.Total != 3 {
		t.Errorf("count/total = %d/%d, want 2/3", got.Count, got.Total)
	}
	seen := map[string]bool{}
	for _, a := range got.Accounts {
		if uid, _ := a["uid"].(string); uid != "" {
			seen[uid] = true
		}
	}
	if !seen["cn1"] || !seen["gl1"] {
		t.Errorf("realm=cn,global 漏号：%v（多值必须两个域都返回）", seen)
	}
	if seen["cd1"] {
		t.Error("realm=cn,global 混进了 codearts 的号")
	}
}

// TestAccountsFilterAllIsNoFilter realm=all / 空 与不带参数三者等价（全量）。
//
// 这是客户端一级选「全部」时唯一会发的值；若把 "all" 当成真实的域去比较，
// 列表会永远为空（而 total 非 0）—— 用户看到「共 7 个账号」却一张卡也没。
func TestAccountsFilterAllIsNoFilter(t *testing.T) {
	h, p := newPanelHandler(t, nil)
	p.Add(testAuth("cn1", "cn"))
	p.Add(testAuth("mc1", "monkeycode-intl"))

	for _, path := range []string{
		"/admin/accounts",
		"/admin/accounts?realm=all",
		"/admin/accounts?realm=",
	} {
		w := doPanel(h, "GET", path, "")
		if w.Code != http.StatusOK {
			t.Fatalf("%s status = %d", path, w.Code)
		}
		var got struct {
			Count int `json:"count"`
			Total int `json:"total"`
		}
		json.Unmarshal(w.Body.Bytes(), &got)
		if got.Count != 2 || got.Total != 2 {
			t.Errorf("%s count/total = %d/%d, want 2/2", path, got.Count, got.Total)
		}
	}
}

// TestAccountsFilterRegionSeparatesMonkeycode 两个区域互不串门。
//
// 国内（monkeycode / .com）与国际（monkeycode-intl / .net）是同一平台的
// 两个站点，模型清单、余额、额度政策都不同。若判定退化成同一个值，用户会在
// 「国内」筛选里看到国际号，余额还读的是另一站的数。
func TestAccountsFilterRegionSeparatesMonkeycode(t *testing.T) {
	h, p := newPanelHandler(t, nil)
	p.Add(testAuth("mc-cn", "monkeycode"))
	p.Add(testAuth("mc-intl", "monkeycode-intl"))

	for _, tc := range []struct{ realm, want string }{
		{"monkeycode", "mc-cn"},
		{"monkeycode-intl", "mc-intl"},
	} {
		w := doPanel(h, "GET", "/admin/accounts?realm="+tc.realm, "")
		var got struct {
			Accounts []map[string]any `json:"accounts"`
		}
		json.Unmarshal(w.Body.Bytes(), &got)
		if len(got.Accounts) != 1 {
			t.Fatalf("realm=%s 返回 %d 个号，want 1", tc.realm, len(got.Accounts))
		}
		if uid, _ := got.Accounts[0]["uid"].(string); uid != tc.want {
			t.Errorf("realm=%s 命中的是 %q，want %q（国内/国际不得串）", tc.realm, uid, tc.want)
		}
	}
}

// ── realm 枚举完备性 ────────────────────────────────────────────────────────

// TestAllRealmsEnumeratedEverywhere 已知 realm 必须在**每个**枚举点都被登记。
//
// ★ 这条不是某个域的事，是「加域漏改」的通用回归锚。realm 名字在本工程里散落在
// 6 个枚举点（模型前缀解析、轮转前缀、realm_totals、两处 realm_servable、
// pool 并发上限），历史上每加一个域都会漏掉其中几处，而症状各不相同：
//
//	· 漏 realm_totals   → 面板域卡片恒显示 0，用户以为「没配号」（trae/qoder 事故）
//	· 漏 realm_servable → 域状态灯恒判「无可用」，明明有号却像挂了
//	· 漏 resolve_model 前缀 → 「monkeycode-intl:x」被当成 cn 域模型，请求永远
//	  打到错误的账号池（最贵的一种：不报错，只是悄悄选错号）
//
// 所以这里直接遍历全部已知 realm，逐个断言每个枚举点都认识它。
func TestAllRealmsEnumeratedEverywhere(t *testing.T) {
	realms := []string{"cn", "global", "codearts", "trae", "qoder", "qoder-intl", "minimax",
		"monkeycode", "monkeycode-intl"}

	// ① 模型前缀解析（resolveModel 与 realmOfModel 必须给出同一个域）
	for _, r := range realms {
		if got, bare := resolveModel(r + ":m1"); got != r || bare != "m1" {
			t.Errorf("resolveModel(%q:m1) = (%q,%q)，want (%q,m1)", r, got, bare, r)
		}
		if got := realmOfModel(r + ":m1"); got != r {
			t.Errorf("realmOfModel(%q:m1) = %q，want %q", r, got, r)
		}
	}

	h, _ := newPanelHandler(t, nil)

	// ② /admin/overview 的 realm_totals
	totals := h.realmTotals()
	for _, r := range realms {
		if _, ok := totals[r]; !ok {
			t.Errorf("/admin/overview realm_totals 缺 %q（该域卡片会恒显示 0）", r)
		}
	}

	// ③ /healthz 与 /admin/overview 的 realm_servable
	checkServable := func(endpoint string, got map[string]bool) {
		for _, r := range realms {
			if _, ok := got[r]; !ok {
				t.Errorf("%s realm_servable 缺 %q（该域状态灯恒判不可服务）", endpoint, r)
			}
		}
	}
	w := doPanel(h, "GET", "/healthz", "")
	// 空池时 /healthz 按设计返回 503（「还没配账号」不该被判健康）；
	// 这条用例只关心响应体里的域键表，所以 200/503 都算正常。
	if w.Code != http.StatusOK && w.Code != http.StatusServiceUnavailable {
		t.Fatalf("/healthz status = %d", w.Code)
	}
	var hz struct {
		RealmServable map[string]bool `json:"realm_servable"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &hz); err != nil {
		t.Fatalf("decode /healthz: %v", err)
	}
	checkServable("/healthz", hz.RealmServable)

	w = doPanel(h, "GET", "/admin/overview", "")
	var ov struct {
		RealmServable map[string]bool `json:"realm_servable"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
		t.Fatalf("decode /admin/overview: %v", err)
	}
	checkServable("/admin/overview", ov.RealmServable)
}
