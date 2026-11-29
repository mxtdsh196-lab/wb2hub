package trae

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// ── ParseCred：auth 凭据段 → Cred 快照 ────────────────────────────────

// TestParseCredOK 正常段解析出全部字段。
func TestParseCredOK(t *testing.T) {
	raw := []byte(`{"jwt":"J1","uid":"u1","machine_id":"m1","device_id":"d1"}`)
	c, ok := ParseCred(raw)
	if !ok {
		t.Fatal("正常段应解析成功")
	}
	if c.JWT != "J1" || c.UID != "u1" || c.MachineID != "m1" || c.DeviceID != "d1" {
		t.Fatalf("字段解析错误: %+v", c)
	}
}

// TestParseCredRejectsMissingJWT 无 JWT = 不可用（拿零值 JWT 打上游必然 401）。
func TestParseCredRejectsMissingJWT(t *testing.T) {
	if _, ok := ParseCred([]byte(`{"uid":"u1"}`)); ok {
		t.Error("无 jwt 应判不可用")
	}
	if _, ok := ParseCred([]byte(`{"jwt":"   "}`)); ok {
		t.Error("空白 jwt 应判不可用")
	}
}

// TestNewDeviceIDIs16Digits 设备号必须是 16 位十进制、首位非 0。
//
// ★ 锁 2.37 真缺陷：早期用 randomHex(16)（32 位十六进制，形如
// `20cfac2a5ece08023e350d13f8e156ed`）→ claim **恒定**回
// 9074「当前参与用户太多」。真实客户端 TraeWeb 注释直指成因：
// 「16 位十进制设备号。用 GUID/UUID 会触发 9074 风控。」
// 实测换成 16 位十进制后同一账号立即 code:0 success、checked_in false→true。
//
// 这条断言必须同时覆盖**位数**与**字符集**：只查长度会漏掉"32 位 hex 也够长"，
// 只查字符集（都是字母数字）会漏掉 hex 里的 a-f。
func TestNewDeviceIDIs16Digits(t *testing.T) {
	for i := 0; i < 200; i++ {
		id, err := NewDeviceID()
		if err != nil {
			t.Fatalf("NewDeviceID: %v", err)
		}
		if len(id) != deviceIDDigits {
			t.Fatalf("长度=%d(%q) want %d", len(id), id, deviceIDDigits)
		}
		for j := 0; j < len(id); j++ {
			if id[j] < '0' || id[j] > '9' {
				t.Fatalf("含非十进制字符 %q（%q）—— hex 里的 a-f 会触发 9074", id[j], id)
			}
		}
		if id[0] == '0' {
			t.Fatalf("首位不得为 0（上游会当无效/吞前导零）：%q", id)
		}
	}
}

// TestNewDeviceIDVaries 相邻两次调用应不同（避免所有账号共用一个设备号被关联风控）。
func TestNewDeviceIDVaries(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		id, err := NewDeviceID()
		if err != nil {
			t.Fatal(err)
		}
		if seen[id] {
			t.Fatalf("重复设备号 %q（50 次内碰撞，熵不足）", id)
		}
		seen[id] = true
	}
}

// TestParseCredRejectsEmptyAndBad 空段与坏 JSON 都判不可用（不 panic）。
func TestParseCredRejectsEmptyAndBad(t *testing.T) {
	if _, ok := ParseCred(nil); ok {
		t.Error("nil 段应判不可用")
	}
	if _, ok := ParseCred([]byte{}); ok {
		t.Error("空段应判不可用")
	}
	if _, ok := ParseCred([]byte(`{bad`)); ok {
		t.Error("坏 JSON 应判不可用")
	}
}

// TestNormalizeDeviceIDFixesLegacyHex 存量 32 位 hex 设备号必须被归一成合法形态。
//
// ★ 锁 2.37 的实际用户场景：已登录的账号 device_id 是早期 randomHex 生成的
// 32 位 hex（如 `20cfac2a5ece08023e350d13f8e156ed`），签到恒 9074。
// 实测 claim 不要求 device_id 与登录一致（任意新的 16 位十进制都能成功），
// 故可发送前就地归一 —— 用户**不必重新登录**即可恢复签到。
func TestNormalizeDeviceIDFixesLegacyHex(t *testing.T) {
	legacy := "20cfac2a5ece08023e350d13f8e156ed" // 真实存量值
	got := normalizeDeviceID(legacy)
	if got == legacy {
		t.Fatal("hex 设备号未被归一（存量账号签到仍会 9074）")
	}
	if !isDecimalDeviceID(got) {
		t.Errorf("归一结果不合法: %q（应 16 位十进制、首位非 0）", got)
	}
	// 稳定性：同一原值每次都得到同一修正值（设备号不应在账号生命周期内跳变）。
	if second := normalizeDeviceID(legacy); second != got {
		t.Errorf("归一不稳定：%q vs %q（会导致设备号每次请求都变）", got, second)
	}
	// 不同原值应得到不同修正值（否则所有存量账号共用一个设备号）。
	if other := normalizeDeviceID("deadbeefdeadbeefdeadbeefdeadbeef"); other == got {
		t.Errorf("不同原值归一成同一值 %q（设备号撞车会招关联风控）", got)
	}
}

// TestNormalizeDeviceIDKeepsValid 已是合法形态时原样返回（幂等）。
func TestNormalizeDeviceIDKeepsValid(t *testing.T) {
	valid := "1234567890123456"
	if got := normalizeDeviceID(valid); got != valid {
		t.Errorf("合法设备号被改动: %q → %q", valid, got)
	}
	// 首位 0 的 16 位十进制不算合法（上游会当无效），必须被归一。
	if got := normalizeDeviceID("0123456789012345"); got == "0123456789012345" {
		t.Error("首位为 0 的设备号应被归一（不是合法形态）")
	}
}

// TestUgHeadersSendsNormalizedDeviceID 签到请求头里的 device_id 必须是归一后的值。
//
// 端到端锚：直接把"旧 hex 设备号"喂进 UgHeaders，看**真正发出去的**请求头。
// 只看 normalizeDeviceID 单测会漏掉"函数写对了但没接到请求头上"这种接线错误。
func TestUgHeadersSendsNormalizedDeviceID(t *testing.T) {
	req, _ := http.NewRequest("POST", "https://x/y", nil)
	UgHeaders(req, Cred{JWT: "j", DeviceID: "20cfac2a5ece08023e350d13f8e156ed"})
	got := req.Header.Get("X-Device-Id")
	if !isDecimalDeviceID(got) {
		t.Errorf("请求头里的 X-Device-Id=%q 不是合法形态（仍是 hex？）", got)
	}
}

// ── Checkin：status → claim → 积分 ────────────────────────────────────

// checkinUpstream 假签到上游：三端点可配置，并统计各端点命中次数。
type checkinUpstream struct {
	statusBody string
	claimBody  string
	claimCode  int // 0 = 200
	usageBody  string
	usageCode  int // 0 = 200

	// claimBodies 按调用序返回的 claim 响应（用于重试测试）；非空时覆盖 claimBody。
	claimBodies []string

	claimCalls atomic.Int32
	usageCalls atomic.Int32
}

func (u *checkinUpstream) start(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/checkin_credits/status"):
			w.Write([]byte(u.statusBody))
		case strings.HasSuffix(r.URL.Path, "/checkin_credits/claim"):
			n := u.claimCalls.Add(1)
			if u.claimCode != 0 {
				w.WriteHeader(u.claimCode)
			}
			if len(u.claimBodies) > 0 {
				idx := int(n) - 1
				if idx >= len(u.claimBodies) {
					idx = len(u.claimBodies) - 1 // 超出后固定用最后一个
				}
				w.Write([]byte(u.claimBodies[idx]))
				return
			}
			w.Write([]byte(u.claimBody))
		case strings.HasSuffix(r.URL.Path, "/ide_user_ent_usage"):
			u.usageCalls.Add(1)
			if u.usageCode != 0 {
				w.WriteHeader(u.usageCode)
			}
			w.Write([]byte(u.usageBody))
		default:
			http.Error(w, "not found", 404)
		}
	}))
	t.Cleanup(srv.Close)

	// 覆盖签到 base 指向假上游；测试结束还原（包级 var，串行测试安全）。
	old := ugBase
	ugBase = srv.URL
	t.Cleanup(func() { ugBase = old })
}

// usageJSON 构造权威形态的 ent_usage 响应：额度在 user_entitlement_pack_list 里逐包聚合。
//
// ★ 这条 helper 的形态**必须**与 trae2api-web client.go 的 EntUsage 一致 ——
// 早期测试用的是顶层 `{"remain":N}`（凭空猜的），于是实现也跟着写错，真机上
// OK 恒 false、账号永远无法靠签到积分解冻。测试与实现同源于错契约 = 双盲。
func usageJSON(limit, used int64) string {
	return fmt.Sprintf(`{"user_entitlement_pack_list":[{"entitlement_base_info":{"quota":{"credits_limit":%d}},"usage":{"credits_amount":%d}}]}`, limit, used)
}

// TestCheckinNotCheckedInClaims 未签到 → claim 一次 + 查积分。
func TestCheckinNotCheckedInClaims(t *testing.T) {
	u := &checkinUpstream{
		statusBody: `{"checked_in":false}`,
		claimBody:  `{"code":0,"msg":"ok"}`,
		usageBody:  usageJSON(200, 100), // remain = 200-100 = 100
	}
	u.start(t)

	res, err := Checkin(context.Background(), Cred{JWT: "j"})
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if u.claimCalls.Load() != 1 {
		t.Errorf("claim calls=%d want 1", u.claimCalls.Load())
	}
	if res.AlreadyCheckedIn || !res.Claimed {
		t.Errorf("应为本次签到成功: %+v", res)
	}
	if !res.CheckedCredits || res.Credits != 100 {
		t.Errorf("积分应回填 100: %+v", res)
	}
}

// TestCheckinAlreadyCheckedInSkipsClaim 已签到 → **不 claim**，但仍查积分（解冻用）。
//
// 这是本流程最容易被"顺手优化"掉的一条：已签到还去 claim 是多余的上游写。
func TestCheckinAlreadyCheckedInSkipsClaim(t *testing.T) {
	u := &checkinUpstream{
		statusBody: `{"checked_in":true}`,
		claimBody:  `{"code":0}`,
		usageBody:  usageJSON(100, 58), // remain = 100-58 = 42
	}
	u.start(t)

	res, err := Checkin(context.Background(), Cred{JWT: "j"})
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if u.claimCalls.Load() != 0 {
		t.Errorf("已签到不应调 claim，实际 %d 次", u.claimCalls.Load())
	}
	if !res.AlreadyCheckedIn {
		t.Error("应标记 already")
	}
	if !res.CheckedCredits || res.Credits != 42 {
		t.Errorf("已签到仍应查积分: %+v", res)
	}
}

// TestCheckinClaimAlreadyIsSuccess claim 回"已签到" → 幂等成功，不是失败。
func TestCheckinClaimAlreadyIsSuccess(t *testing.T) {
	u := &checkinUpstream{
		statusBody: `{"checked_in":false}`, // status 说没签，claim 却说已签（上游不一致的常见态）
		claimBody:  `{"msg":"今天已签到"}`,
		usageBody:  usageJSON(10, 7), // remain = 3
	}
	u.start(t)

	res, err := Checkin(context.Background(), Cred{JWT: "j"})
	if err != nil {
		t.Fatalf("幂等成功不该报错: %v", err)
	}
	if !res.AlreadyCheckedIn {
		t.Error("claim 回已签到应标记 already")
	}
}

// TestCheckinClaimHTTPErrorIsError claim 真失败（5xx）→ 返回错误。
func TestCheckinClaimHTTPErrorIsError(t *testing.T) {
	u := &checkinUpstream{
		statusBody: `{"checked_in":false}`,
		claimBody:  `boom`,
		claimCode:  500,
		usageBody:  usageJSON(10, 9), // remain = 1
	}
	u.start(t)

	if _, err := Checkin(context.Background(), Cred{JWT: "j"}); err == nil {
		t.Error("claim 500 应返回错误")
	}
}

// TestCheckinClaimBusinessErrorNotSwallowed 业务错误码（HTTP 200 + code≠0）必须报错。
//
// ★ 锁 2.31 真缺陷：上游用 `HTTP 200 + {"code":9004,...}` 表达失败，早期只看 HTTP 码
// → 9004 被当成"签到成功"（调度器 err=<nil>、面板谎报成功）。这是"谎报成功"，比报错更糟。
func TestCheckinClaimBusinessErrorNotSwallowed(t *testing.T) {
	u := &checkinUpstream{
		statusBody: `{"checked_in":false,"enable":true}`,
		// 9004：设备头缺失类参数错（非可重试）。
		claimBody: `{"code":9004,"message":"The submitted order parameters are incorrect"}`,
		usageBody: usageJSON(10, 9),
	}
	u.start(t)

	res, err := Checkin(context.Background(), Cred{JWT: "j"})
	if err == nil {
		t.Fatalf("HTTP 200 + code=9004 必须报错，实际 res=%+v（谎报成功）", res)
	}
	if !strings.Contains(err.Error(), "9004") {
		t.Errorf("错误信息应含业务码 9004，实际：%v", err)
	}
}

// TestCheckinClaimBusinessErrorOmitsHTTPStatus 业务层拒绝**不得**在文案里出现状态码。
//
// 演进史（三轮才收敛，值得留痕）：
//  1. 最初构造 Error 忘了填 Status → 零值被打印成 `http 0`，像"没连上上游"。
//  2. 修法是把 Status 补成 200 → 文案变成 `http 200`，但 200 是**成功码**，
//     用户看到"签到失败 + http 200"直接问"是不是接口搞错了"。用一个成功码去替
//     一个假故障码，方向反了。
//  3. 正解：这类拒绝压根**不该打印状态码** —— 拒绝性质在 body 的业务码里（9074/9090/…）。
//     见 chat.go 的 Error()（Status==200 时不打印）。
//
// 断言用**用户可见的 Error() 字符串**（面板/日志吃到什么就钉什么）。
func TestCheckinClaimBusinessErrorOmitsHTTPStatus(t *testing.T) {
	u := &checkinUpstream{
		statusBody: `{"checked_in":false,"enable":true}`,
		claimBody:  `{"code":9074,"message":"当前参与用户太多，请稍后再试"}`,
		usageBody:  usageJSON(10, 9),
	}
	u.start(t)

	_, err := Checkin(context.Background(), Cred{JWT: "j"})
	if err == nil {
		t.Fatal("9074 一直失败应报错")
	}
	msg := err.Error()
	if strings.Contains(msg, "http 0") {
		t.Errorf("不得出现 http 0（那是漏填 Status 的假故障码）：%s", msg)
	}
	if strings.Contains(msg, "http 200") {
		t.Errorf("业务层拒绝不得打印 http 200（成功码当错误信息会误导）：%s", msg)
	}
	// 业务码与原始 message 必须保留 —— 那才是有用的诊断信息。
	if !strings.Contains(msg, "9074") || !strings.Contains(msg, "参与用户太多") {
		t.Errorf("应保留业务码与上游原文：%s", msg)
	}
	// 字段仍是 200（语义为真）；被改的只是**展示**。
	var te *Error
	if !errors.As(err, &te) {
		t.Fatalf("错误应为 *trae.Error，实际 %T", err)
	}
	if te.Status != http.StatusOK {
		t.Errorf("Error.Status = %d, want 200（语义上上游确实应答成功）", te.Status)
	}
}

// TestTraeErrorPrintsRealHTTPFailures 非 200 的 HTTP 失败**必须**打印状态码。
//
// 与上一条互为正反面：401/403/404/429/5xx 才是"HTTP 层出问题"，对排查有实义，
// 不能因为"业务错误不打印"就把它们也一起吞掉。
func TestTraeErrorPrintsRealHTTPFailures(t *testing.T) {
	cases := []struct {
		status int
		want   string
	}{
		{http.StatusUnauthorized, "http 401"},
		{http.StatusForbidden, "http 403"},
		{http.StatusTooManyRequests, "http 429"},
		{http.StatusInternalServerError, "http 500"},
	}
	for _, c := range cases {
		e := &Error{Kind: ErrClient, Status: c.status, Msg: "boom"}
		if !strings.Contains(e.Error(), c.want) {
			t.Errorf("status=%d 应打印 %q，实际 %q", c.status, c.want, e.Error())
		}
	}
}

// TestCheckinClaimTooManyUsersRetries 9074（参与用户太多）应重试，最终成功则返回成功。
func TestCheckinClaimTooManyUsersRetries(t *testing.T) {
	oldD := claimRetryBaseDelay
	claimRetryBaseDelay = time.Millisecond // 别真等 6 秒
	t.Cleanup(func() { claimRetryBaseDelay = oldD })

	u := &checkinUpstream{
		statusBody: `{"checked_in":false,"enable":true}`,
		claimBodies: []string{
			`{"code":9074,"message":"当前参与用户太多，请稍后再试"}`,
			`{"code":9074,"message":"当前参与用户太多，请稍后再试"}`,
			`{"code":0,"message":"success"}`, // 第三次成功
		},
		usageBody: usageJSON(10, 9),
	}
	u.start(t)

	res, err := Checkin(context.Background(), Cred{JWT: "j"})
	if err != nil {
		t.Fatalf("9074 退避重试后应成功: %v", err)
	}
	if !res.Claimed {
		t.Errorf("应记为已签到: %+v", res)
	}
	if got := u.claimCalls.Load(); got != 3 {
		t.Errorf("claim 调用次数=%d want 3（前两次 9074 重试）", got)
	}
}

// TestCheckinClaimTooManyUsersExhausts 9074 一直失败时，重试次数用完即报错（不无限重试）。
func TestCheckinClaimTooManyUsersExhausts(t *testing.T) {
	oldD := claimRetryBaseDelay
	claimRetryBaseDelay = time.Millisecond
	t.Cleanup(func() { claimRetryBaseDelay = oldD })

	u := &checkinUpstream{
		statusBody:  `{"checked_in":false,"enable":true}`,
		claimBodies: []string{`{"code":9074,"message":"当前参与用户太多，请稍后再试"}`},
		usageBody:   usageJSON(10, 9),
	}
	u.start(t)

	if _, err := Checkin(context.Background(), Cred{JWT: "j"}); err == nil {
		t.Fatal("9074 一直失败应最终报错")
	}
	if got := u.claimCalls.Load(); got != claimRetryMax {
		t.Errorf("claim 调用次数=%d want %d（有界重试）", got, claimRetryMax)
	}
}

// TestCheckinSkippedWhenDisabled enable=false 时不 claim（无意义的上游写）。
func TestCheckinSkippedWhenDisabled(t *testing.T) {
	u := &checkinUpstream{
		statusBody: `{"checked_in":false,"enable":false,"credits":100}`,
		claimBody:  `{"code":0}`,
		usageBody:  usageJSON(10, 9),
	}
	u.start(t)

	res, err := Checkin(context.Background(), Cred{JWT: "j"})
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if !res.Skipped {
		t.Errorf("enable=false 应记 skipped: %+v", res)
	}
	if u.claimCalls.Load() != 0 {
		t.Errorf("enable=false 不该调 claim，实际 %d 次（无意义的上游写）", u.claimCalls.Load())
	}
	// ★ 余额必须来自 ent_usage（此处 10-9=1），**不能**是 status 的 credits=100。
	// 这条锁 2.34 真缺陷：早期 skipped 分支直接 `res.Credits = st.Credits`，
	// 把"签到奖励量（恒 100）"当余额，于是 0 余额的免费号被显示成「当前积分：100」。
	if !res.CheckedCredits || res.Credits != 1 {
		t.Errorf("余额应取 ent_usage 的 1，而非 status 的 credits=100：%+v", res)
	}
}

// TestCheckinSkippedQueriesEntUsageEvenWhenDisabled enable=false 也要查真实余额。
//
// 与上一条互补：上面钉"取的是 ent_usage 的值"，这条钉"确实发了 ent_usage 请求"
// （早期 skipped 分支**跳过**了积分查询，只拿 status 的值 —— 请求次数为 0）。
func TestCheckinSkippedQueriesEntUsageEvenWhenDisabled(t *testing.T) {
	u := &checkinUpstream{
		statusBody: `{"checked_in":false,"enable":false,"credits":100}`,
		usageBody:  `{"user_entitlement_pack_list":[{"entitlement_base_info":{"quota":{}}}]}`,
	}
	u.start(t)

	res, err := Checkin(context.Background(), Cred{JWT: "j"})
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if u.usageCalls.Load() != 1 {
		t.Errorf("enable=false 也应查一次 ent_usage（余额权威源），实际 %d 次", u.usageCalls.Load())
	}
	// 免费号：有包但无 credits_limit → 余额不可解析，CheckedCredits=false（不是 100）。
	if res.CheckedCredits {
		t.Errorf("无额度包不该判为查到余额：%+v", res)
	}
}

// TestParseStatusIgnoresRewardCredits status 的 credits 是**签到奖励量**而非余额，
// 解析层不该把它带进 CheckinStatus（这类"语义错配字段"最容易被顺手复用）。
func TestParseStatusIgnoresRewardCredits(t *testing.T) {
	var doc map[string]any
	_ = json.Unmarshal([]byte(`{"checked_in":false,"enable":true,"credits":100,"extra_credits":100}`), &doc)
	st := parseStatus(doc)
	if !st.Enabled || st.CheckedIn {
		t.Errorf("基本字段解析错误: %+v", st)
	}
	// CheckinStatus 已刻意不含 Credits 字段（编译期即保证）——此测试存在是为了
	// 在**有人想加回 Credits 字段**时给出上下文：那个值不是余额，别复用。
}

// TestCheckinUsageFailureStillSucceeds 积分查询抖动不影响签到成功（CheckedCredits=false）。
//
// 签到本身已达成，不该因积分接口抖动把整轮记成失败 —— 那会触发无意义的当日重试。
func TestCheckinUsageFailureStillSucceeds(t *testing.T) {
	u := &checkinUpstream{
		statusBody: `{"checked_in":false}`,
		claimBody:  `{"code":0}`,
		usageBody:  `boom`,
		usageCode:  500,
	}
	u.start(t)

	res, err := Checkin(context.Background(), Cred{JWT: "j"})
	if err != nil {
		t.Fatalf("积分失败不该让签到报错: %v", err)
	}
	if res.CheckedCredits {
		t.Error("积分查询失败时 CheckedCredits 应为 false")
	}
	if !res.Claimed {
		t.Error("签到本身应仍算成功")
	}
}

// TestParseStatusAliases 状态字段多组别名都能识别（上游改版容错）。
func TestParseStatusAliases(t *testing.T) {
	cases := []struct {
		body        string
		wantChecked bool
	}{
		{`{"checked_in":true}`, true},
		{`{"checkedIn":true}`, true},
		{`{"is_checked_in":true}`, true},
		{`{"checked_in":false}`, false},
		{`{}`, false},
	}
	for _, c := range cases {
		var doc map[string]any
		_ = json.Unmarshal([]byte(c.body), &doc)
		st := parseStatus(doc)
		if st.CheckedIn != c.wantChecked {
			t.Errorf("body=%s → CheckedIn=%v，应为 %v", c.body, st.CheckedIn, c.wantChecked)
		}
	}
}

// TestIsAlreadyCheckedInMarkers 各文案都能判"已签到"（别把幂等成功当失败）。
func TestIsAlreadyCheckedInMarkers(t *testing.T) {
	yes := []string{"already checked in", "already_checked", "今天已签到", "重复签到", "SHA: ALREADYCHECK"}
	for _, s := range yes {
		if !isAlreadyCheckedIn(s) {
			t.Errorf("%q 应判为已签到", s)
		}
	}
	no := []string{"", "ok", "success", "签到成功"}
	for _, s := range no {
		if isAlreadyCheckedIn(s) {
			t.Errorf("%q 不应判为已签到", s)
		}
	}
}

// TestQueryEntUsageAggregatesPacks 权威契约：额度在 user_entitlement_pack_list 里
// 逐包聚合，remain = Σ(credits_limit - credits_amount)。
//
// ★ 这条测试的存在理由（2.31 真缺陷复盘）：早期实现对 ent_usage 用的是**凭空猜的**
// 顶层字段名（remain/credits/balance…），而这两条测试当时也用同样的错误形态构造假
// 响应 —— 于是测试与实现**同源于错契约**，双绿却都错。真机上表现为 OK 恒 false、
// 账号永远无法靠签到积分解冻（且不报错）。
//
// 教训：契约类测试的输入形态**必须**取自权威源（此处 trae2api-web client.go 的
// EntUsage），不能由实现反推 —— 否则只是把错误抄了两遍。
func TestQueryEntUsageAggregatesPacks(t *testing.T) {
	// 两个有效包 + 一个 limit<=0 的包（应被跳过，与参考实现同口径）。
	body := `{"user_entitlement_pack_list":[` +
		`{"entitlement_base_info":{"quota":{"credits_limit":100}},"usage":{"credits_amount":30}},` +
		`{"entitlement_base_info":{"quota":{"credits_limit":50}},"usage":{"credits_amount":20}},` +
		`{"entitlement_base_info":{"quota":{"credits_limit":0}},"usage":{"credits_amount":5}}]}`
	u := &checkinUpstream{usageBody: body}
	u.start(t)
	got, err := QueryEntUsage(context.Background(), Cred{JWT: "j"})
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	// (100-30) + (50-20) = 100；limit=0 的包被跳过（不贡献 -(5)）。
	if !got.OK || got.Remaining != 100 {
		t.Fatalf("got=%+v want Remaining=100 OK=true（Σ(limit-used)，跳过 limit<=0 的包）", got)
	}
}

// TestQueryEntUsageEmptyListNotOK 空列表 → OK=false（查不到余额，不该据此解冻/封禁）。
func TestQueryEntUsageEmptyListNotOK(t *testing.T) {
	u := &checkinUpstream{usageBody: `{"user_entitlement_pack_list":[]}`}
	u.start(t)
	got, err := QueryEntUsage(context.Background(), Cred{JWT: "j"})
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if got.OK {
		t.Error("空列表时 OK 应为 false（区别于『查到 0 积分』）")
	}
	// Packs=0 是"上游没下发任何包"，与下面"有包但没额度"必须区分开（2.33）。
	if got.Packs != 0 {
		t.Errorf("空列表 Packs=%d，want 0", got.Packs)
	}
}

// TestQueryEntUsageAllZeroLimitNotOK 全是 limit=0 的包 → OK=false（同参考实现口径）。
func TestQueryEntUsageAllZeroLimitNotOK(t *testing.T) {
	u := &checkinUpstream{usageBody: `{"user_entitlement_pack_list":[{"entitlement_base_info":{"quota":{"credits_limit":0}},"usage":{"credits_amount":5}}]}`}
	u.start(t)
	got, _ := QueryEntUsage(context.Background(), Cred{JWT: "j"})
	if got.OK {
		t.Error("全部包 limit<=0 时 OK 应为 false")
	}
	// 有 1 个包但无额度 → Packs=1（面板据此说"该账号未被分配积分额度"而非"上游返回异常"）。
	if got.Packs != 1 {
		t.Errorf("Packs=%d，want 1", got.Packs)
	}
}

// TestQueryEntUsageFreeAccountNoQuota 真实免费号形态：包在、但 quota 里只有功能开关、
// **没有 credits_limit** → OK=false 且 Packs>0。
//
// ★ 这条测试的输入逐字取自 2.33 对**真实账号**（uid 397404567526792，enable=false）
// 直打 ide_user_ent_usage 的响应 —— 只有 1 个 display_desc="免费" 的包，
// 其 entitlement_base_info.quota 里是 enable_solo_agent/coder/... 开关，
// 没有 credits_limit，且顶层 usage_summary 为 {}（该账号就是 0 积分）。
//
// 为什么必须钉它：旧实现只有一个 OK 布尔，面板只能把这种情况说成
// "上游未返回可解析的额度" —— 把"这号没额度"误述成"网关看不懂上游返回"，
// 把用户引向排查网关（其实没坏）。Packs 字段的存在就是为了让这个区分可表达。
func TestQueryEntUsageFreeAccountNoQuota(t *testing.T) {
	body := `{"is_pay_freshman":true,"usage_summary":{},"user_entitlement_pack_list":[` +
		`{"display_desc":"免费","entitlement_base_info":{"quota":{` +
		`"enable_solo_agent":true,"enable_solo_coder":true,"no_bonus_quota":true}}}]}`
	u := &checkinUpstream{usageBody: body}
	u.start(t)
	got, err := QueryEntUsage(context.Background(), Cred{JWT: "j"})
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if got.OK {
		t.Error("无 credits_limit 的包不该判 OK（额度算不出来）")
	}
	if got.Packs != 1 {
		t.Errorf("Packs=%d want 1（有包但无额度 —— 这是账号正常态，不是上游异常）", got.Packs)
	}
}
