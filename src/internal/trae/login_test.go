package trae

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

// ── BuildLoginURL ─────────────────────────────────────────────────────

// TestBuildLoginURLParams 锁住登录 URL 的参数集。
//
// 这些参数名/值是**实测拼出来的**（原仓库注明"复刻 login.sh"），少一个或
// 改一个值都可能让登录页直接拒绝。故逐个断言，防止"顺手清理"掉看起来
// 冗余的项（如 x_device_id 与 device_id 并存）。
func TestBuildLoginURLParams(t *testing.T) {
	const mid = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" // hex32
	const did = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const cb = "http://127.0.0.1:18080/authorize"

	raw := BuildLoginURL(mid, did, cb)
	if !strings.HasPrefix(raw, ConsoleHost+"/authorization?") {
		t.Fatalf("登录 URL 前缀错误: %s", raw)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("生成的 URL 无法解析: %v", err)
	}
	q := u.Query()

	must := map[string]string{
		"login_version":  "1",
		"auth_from":      "solo",
		"login_channel":  "native_ide",
		"plugin_version": "2.3.62834",
		"auth_type":      "local",
		"client_id":      ClientID,
		"redirect":       "0",
		"machine_id":     mid,
		"device_id":      did,
		"x_device_id":    did, // 与 device_id 并存是刻意的
		"x_machine_id":   mid,
		"x_device_brand": "PC",
		"x_device_type":  "PC",
		"x_os_version":   "1.0",
		"x_app_version":  IdeVersion,
		"x_app_type":     "stable",
	}
	for k, want := range must {
		if got := q.Get(k); got != want {
			t.Errorf("%s=%q，应为 %q", k, got, want)
		}
	}
	if got := q.Get("auth_callback_url"); got != cb {
		t.Errorf("auth_callback_url=%q，应为 %q", got, cb)
	}
	if got := q.Get("login_trace_id"); got != machineTraceID(mid, did) {
		t.Errorf("login_trace_id=%q，应为 machineTraceID 的产物", got)
	}
}

// TestMachineTraceIDStable 同一对 id 必须派生出同一个 trace。
//
// 回调只用 trace 反查 pending；若每次不同，登录发起与回调就对不上，
// 表现为"回调进来了但找不到 pending"。
func TestMachineTraceIDStable(t *testing.T) {
	a := machineTraceID("x1234567890abcdef", "y1234567890abcdef")
	b := machineTraceID("x1234567890abcdef", "y1234567890abcdef")
	if a != b {
		t.Fatalf("同一输入产生了不同 trace: %q vs %q", a, b)
	}
	if len(a) != 16 {
		t.Errorf("trace 长度=%d，应为 16", len(a))
	}
	// 不同输入应产生不同 trace（避免两个 pending 撞同一个 trace）
	c := machineTraceID("x1234567890abcdee", "y1234567890abcdef")
	if a == c {
		t.Error("不同输入产生了相同 trace")
	}
}

// TestMachineTraceIDShortInput 短输入也产出定长 16 位 hex，不 panic。
//
// 改 FNV 后不再靠"左侧补 0"凑长度 —— 哈希天然定长，任意长度输入都得到
// 16 字符，且不会因输入短而退化（原实现在输入为空时产出全 0 的 trace）。
func TestMachineTraceIDShortInput(t *testing.T) {
	got := machineTraceID("ab", "cd")
	if len(got) != 16 {
		t.Fatalf("长度=%d，应为 16（%q）", len(got), got)
	}
	if got == "0000000000000000" {
		t.Error("短输入不应退化成全 0（那会让所有短输入撞同一个 trace）")
	}
	// 空输入也应有非退化产物
	if empty := machineTraceID("", ""); empty == "0000000000000000" {
		t.Error("空输入不应产出全 0 trace")
	}
}

// ── ParseCallback ─────────────────────────────────────────────────────

// TestParseCallbackRefreshTokenPriority query.refreshToken 优先。
func TestParseCallbackRefreshTokenPriority(t *testing.T) {
	raw := "http://127.0.0.1:18080/authorize?refreshToken=RT1" +
		"&userInfo=%7B%22UserID%22%3A%22u1%22%2C%22ScreenName%22%3A%22nick1%22%2C%22TenantID%22%3A%22t1%22%7D"
	info, err := ParseCallback(raw)
	if err != nil {
		t.Fatal(err)
	}
	if info.RefreshToken != "RT1" {
		t.Errorf("RefreshToken=%q", info.RefreshToken)
	}
	if info.UID != "u1" || info.Nickname != "nick1" || info.EnterpriseID != "t1" {
		t.Errorf("userInfo 解析错误: %+v", info)
	}
}

// TestParseCallbackFallbackToUserJwt refreshToken 缺失时回退 userJwt。
func TestParseCallbackFallbackToUserJwt(t *testing.T) {
	raw := "http://127.0.0.1:18080/authorize?userJwt=" +
		url.QueryEscape(`{"RefreshToken":"RT2","Token":"AT2"}`)
	info, err := ParseCallback(raw)
	if err != nil {
		t.Fatal(err)
	}
	if info.RefreshToken != "RT2" {
		t.Errorf("应回退到 userJwt.RefreshToken，得到 %q", info.RefreshToken)
	}
}

// TestParseCallbackAccessTokenOnlyFallback 两个 refreshToken 都没有 → 用 userJwt.Token 当 access。
func TestParseCallbackAccessTokenOnlyFallback(t *testing.T) {
	raw := "http://127.0.0.1:18080/authorize?userJwt=" +
		url.QueryEscape(`{"Token":"AT3","TokenExpireAt":1900000000000}`)
	info, err := ParseCallback(raw)
	if err != nil {
		t.Fatal(err)
	}
	if info.AccessToken != "AT3" {
		t.Errorf("AccessToken=%q", info.AccessToken)
	}
	// 毫秒 → 秒
	if info.ExpiresAt != 1900000000 {
		t.Errorf("ExpiresAt=%d，毫秒应归一成秒", info.ExpiresAt)
	}
}

// TestParseCallbackMissingEverything 什么都没有 → 报错（不能返回空凭证）。
func TestParseCallbackMissingEverything(t *testing.T) {
	if _, err := ParseCallback("http://127.0.0.1:18080/authorize"); err == nil {
		t.Error("无任何凭证时应报错")
	}
	if _, err := ParseCallback(""); err == nil {
		t.Error("空 URL 应报错")
	}
}

// TestParseCallbackDoubleEncoded userInfo 被编码两次也要能解（容错分支）。
func TestParseCallbackDoubleEncoded(t *testing.T) {
	inner := `{"UserID":"u9","ScreenName":"n9"}`
	once := url.QueryEscape(inner)
	twice := url.QueryEscape(once)
	raw := "http://127.0.0.1:18080/authorize?refreshToken=RT&userInfo=" + twice
	info, err := ParseCallback(raw)
	if err != nil {
		t.Fatal(err)
	}
	if info.UID != "u9" {
		t.Errorf("双层编码未容错: UID=%q", info.UID)
	}
}

// ── ExpireAtFromExchange ──────────────────────────────────────────────

// TestExpireAtPrefersAbsolute 有效绝对时刻优先。
func TestExpireAtPrefersAbsolute(t *testing.T) {
	now := time.Unix(1800000000, 0)
	got := ExpireAtFromExchange(1900000000000, 3600, now) // 毫秒绝对
	if got != 1900000000 {
		t.Errorf("got=%d，应取绝对时刻", got)
	}
}

// TestExpireAtFallsBackToDuration 绝对时刻已过期 → 用时长重算。
//
// 注意输入要避开 1e12 这个**边界**：normalizeExpire 判的是 `> 1e12`，
// 正好等于 1e12 的不会被视为毫秒（原实现如此，这里如实锁住该边界）。
func TestExpireAtFallsBackToDuration(t *testing.T) {
	now := time.Unix(1800000000, 0)
	// 1000000000 秒（= 2001 年）< now → 已过期 → 走 duration 分支
	got := ExpireAtFromExchange(1000000000, 3600, now)
	if got != now.Unix()+3600 {
		t.Errorf("got=%d，应用 now+duration=%d", got, now.Unix()+3600)
	}
}

// TestNormalizeExpireBoundary 锁住 1e12 边界行为（毫秒判定用的是严格大于）。
func TestNormalizeExpireBoundary(t *testing.T) {
	// 用 int64 常量而非 1e12：后者是 untyped float，参与除法会变成浮点常量，
	// 与 int64 比较时被拒（"truncated to int64"）。
	const big int64 = 1000000000000
	if got := normalizeExpire(big); got != big {
		t.Errorf("正好 1e12 不应被当作毫秒，得到 %d", got)
	}
	if got := normalizeExpire(big + 1); got != (big+1)/1000 {
		t.Errorf("略大于 1e12 应除以 1000，得到 %d", got)
	}
}

// TestExpireAtUnknownReturnsZero 都没有 → 返回 0（不编造假时刻）。
func TestExpireAtUnknownReturnsZero(t *testing.T) {
	if got := ExpireAtFromExchange(0, 0, time.Now()); got != 0 {
		t.Errorf("got=%d，未知过期应返回 0", got)
	}
}

// ── classifyStatus ────────────────────────────────────────────────────

// TestClassifyStatus 状态码 → ErrKind（无 body 时的简化分类）。
func TestClassifyStatus(t *testing.T) {
	cases := []struct {
		status int
		want   ErrKind
	}{
		{200, ErrNone},
		{401, ErrSessionDead},
		{429, ErrSoftRate},
		{404, ErrNotFound},
		{500, ErrServer},
		{502, ErrServer},
		{400, ErrClient},
	}
	for _, c := range cases {
		if got := classifyStatus(c.status); got != c.want {
			t.Errorf("status=%d → %v，应为 %v", c.status, got, c.want)
		}
	}
}

// ── 与 ErrKind 映射的一致性 ───────────────────────────────────────────

// TestClassifyStatusConsistentWithClassify 两条分类路径对同一状态码必须给同类。
//
// classifyStatus 是"无 body"版本、Classify 是"带 body"版本。若二者对同一
// 状态码给出不同结论，会出现"登录时判会话失效、对话时判客户端错误"这类
// 不一致，排查时极难定位。
func TestClassifyStatusConsistentWithClassify(t *testing.T) {
	for _, st := range []int{200, 400, 401, 404, 429, 500, 503} {
		a := classifyStatus(st)
		b := Classify(st, "")
		if a != b {
			t.Errorf("status=%d: classifyStatus=%v 但 Classify=%v（两条路径必须一致）", st, a, b)
		}
	}
}
