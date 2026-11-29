// checkin.go Trae 签到 + 积分查询。
//
// ── 流程（移植自 trae2api-web internal/scheduler/scheduler.go: RunCheckinNow）──
//
//	CheckinStatus → 未签到则 CheckinClaim → 之后查 EntUsage
//
// 原实现有三点值得保留的语义：
//  1. **签到失败也继续查积分** —— 积分恢复即可解冻账号（CheckinStatus 报"已签到"
//     是常态，不该因此跳过解冻）。
//  2. **"已签到"是幂等成功，不是错误** —— 与主网关的 IsAlreadyCheckin 同口径；
//     若把它当失败，账号会天天被记一次错误、最终被误降权。
//  3. **冷却中的账号也要签** —— 签到的目的之一就是解冻它们，故不按 healthy 过滤。
package trae

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// CheckinStatus 签到状态。
//
// ★ 刻意**不**含 Credits 字段（2.34 修的真实缺陷）：上游 status 响应里的 `credits`
// 是**签到奖励量（本次签到能领多少）**，不是账号余额。实测三个 Trae 账号：
//
//	uid …698 / …680：status credits=100, extra_credits=100，而 ent_usage 余额是 4500
//	uid …792（免费号）：status credits=100, extra_credits=100，而 ent_usage 余额是 **0**
//
// —— `credits` 恒定 100，与余额（4500 / 0）毫无相关。早期实现把它当"当前可用积分"
// 写回账号池，于是面板对 0 余额的免费号显示「当前积分：100」，而同一面板的「余额」
// 又说 0 —— **两个数字自相矛盾**，用户看到的"没修好"正是这个。
//
// 余额的唯一权威来源是 EntUsage（见 QueryEntUsage）。若将来要把"签到可得多少"
// 透给 UI，请另立显式命名（如 GrantCredits），不要复用 Credits 这个已被占用的语义。
type CheckinStatus struct {
	// CheckedIn 今天是否已签到。
	CheckedIn bool
	// Enabled 该账号是否有签到资格（上游可关闭某账号的签到活动）。
	Enabled bool
}

// parseStatus 从上游 status 响应解析签到状态。
//
// 字段名多组别名尝试：这类"活动类"接口各期命名不一致（snake/camel 混用），
// 硬编码单一键名会在上游改版时**静默失效**（返回 false 而非报错，表现为
// "签到被跳过"）。宁可多试几个键，也不假设只有一种拼法。
//
// 注意这里**不解析 credits**（它是奖励量而非余额，见 CheckinStatus 注释）。
func parseStatus(doc map[string]any) CheckinStatus {
	st := CheckinStatus{Enabled: true} // 默认有资格（缺失该字段时不阻断签到）
	if v, ok := doc["checked_in"].(bool); ok {
		st.CheckedIn = v
	} else if v, ok := doc["checkedIn"].(bool); ok {
		st.CheckedIn = v
	} else if v, ok := doc["is_checked_in"].(bool); ok {
		st.CheckedIn = v
	}
	if v, ok := doc["enable"].(bool); ok {
		st.Enabled = v
	} else if v, ok := doc["enabled"].(bool); ok {
		st.Enabled = v
	}
	return st
}

// ugBase 签到/积分请求的 base URL。生产恒为 UgHost；测试可临时覆盖以打本地假上游
// （与 scheduler 的 wakeupGraceDelayNanos 同族的测试接缝）。签到链路是"没有真实
// 账号就无法端到端验证"的功能，只能在测试里对着假上游跑通编排逻辑（已签到不 claim、
// 积分查询独立、claim 幂等成功），故留这个接缝。
var ugBase = UgHost

// checkinBase 返回签到/积分的 base URL（恒非空）。
func checkinBase() string { return ugBase }

// oauthBase 返回换 token / 取用户信息（ExchangeToken / GetUserInfo）的 base URL。
//
// 与 ugBase 同款测试接缝：OAuthHost 是编译期常量，测试要用 httptest 假上游验证
// 「Result 嵌套解析」这类只在结构上出错、不在网络上出错的逻辑，必须有可覆盖的入口。
// 生产恒为 OAuthHost（api.trae.com.cn）。
var oauthBaseURL = OAuthHost

func oauthBase() string { return oauthBaseURL }

// CheckinStatus 查询签到状态。
func CheckinStatusQuery(ctx context.Context, cred Cred) (*CheckinStatus, error) {
	req, err := NewJSONRequest(ctx, http.MethodPost, checkinBase(), EpCheckinStatus, nil,
		func(r *http.Request) { UgHeaders(r, cred) })
	if err != nil {
		return nil, err
	}
	resp, err := ShortHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &Error{Kind: classifyStatus(resp.StatusCode), Status: resp.StatusCode,
			Msg: "trae checkin status failed"}
	}
	var doc map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return nil, err
	}
	// 兼容 {data:{...}} 包装
	if inner, ok := doc["data"].(map[string]any); ok {
		doc = inner
	}
	st := parseStatus(doc)
	return &st, nil
}

// CheckinClaim 执行签到。
//
// 返回 (alreadyCheckedIn, err)：
//   - alreadyCheckedIn=true 表示上游回"今天已签到" —— **这是成功**，不是错误。
//   - err 只是真正的失败（网络/5xx/业务错误码）。
//
// 为什么要把"已签到"单独标出来：调度器据此记 already 而非 fail，
// 避免把幂等成功计入连败（主网关 2.24 的 11133 误罚就是"把正常业务
// 当成账号故障"的同类教训）。
//
// ★ 业务错误码必须检查（2.31 修的真实缺陷）：上游用 **HTTP 200 + body 里的 code**
// 表达业务失败。实测 claim 返回 `{"code":9004,"message":"The submitted order
// parameters are incorrect..."}` + HTTP 200 —— 早期本函数只看 HTTP 码与"已签到"文案，
// 于是 9004 被当成**成功**（调度器日志 `err=<nil>`、面板显示"签到成功"，实际什么都没领到）。
// 这是"谎报成功"，比报错更糟。
//
// 重试语义：上游对"参与人数过多"回 9074（可重试），本函数带退避重试几次，
// 避免正点撞车就白跳一天。其余错误不重试（见 checkinClaimOnce）。
const (
	// claimRetryMax 最多尝试次数（含首次）。9074 是"稍后再试"，非账号问题。
	claimRetryMax = 3
)

// claimRetryBaseDelay 退避基数（每次翻倍：d, 2d）。
//
// 用包级 var 而非 const：测试要把它调成毫秒级，否则 9074 重试测试会真等 6 秒
// （与 scheduler 的 travelAccountDelay「测试可置 0」同口径）。
var claimRetryBaseDelay = 2 * time.Second

func CheckinClaim(ctx context.Context, cred Cred) (bool, error) {
	var lastErr error
	for attempt := 0; attempt < claimRetryMax; attempt++ {
		if attempt > 0 {
			// 线性加倍退避：2s, 4s。ctx 取消立即放弃（优雅停机）。
			d := claimRetryBaseDelay << (attempt - 1)
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(d):
			}
		}
		already, err, retryable := checkinClaimOnce(ctx, cred)
		if err == nil {
			return already, nil
		}
		lastErr = err
		if !retryable {
			return false, err
		}
	}
	return false, lastErr
}

// checkinClaimOnce 单次 claim 尝试。返回值 (already, err, retryable)。
// retryable 仅在**上游明确表示"稍后再试"（9074）**时为 true —— 其余错误不重试
// （重试解决不了：凭证失效/参数错/风控拒）。
func checkinClaimOnce(ctx context.Context, cred Cred) (bool, error, bool) {
	req, err := NewJSONRequest(ctx, http.MethodPost, checkinBase(), EpCheckinClaim, []byte("{}"),
		func(r *http.Request) { UgHeaders(r, cred) })
	if err != nil {
		return false, err, false
	}
	resp, err := ShortHTTPClient().Do(req)
	if err != nil {
		return false, err, false
	}
	defer resp.Body.Close()

	body := new(bytes.Buffer)
	_, _ = body.ReadFrom(resp.Body)
	text := body.String()

	// "已签到"判定先于状态码/业务码：它是幂等成功，无论哪种包装都是成功。
	if isAlreadyCheckedIn(text) {
		return true, nil, false
	}
	if resp.StatusCode != http.StatusOK {
		return false, &Error{Kind: classifyStatus(resp.StatusCode), Status: resp.StatusCode,
			Msg: "trae checkin claim failed: " + clipText(text, 200)}, false
	}
	// HTTP 200：检查业务码。缺 code 字段（或 code==0）视为成功。
	if code, msg, ok := businessError(text); ok {
		retryable := code == codeTooManyUsers
		// Status 仍填 200（语义为真），但 Error() 对 200 不再打印状态码 ——
		// 这类"业务层拒绝"打印 200 只会误导（见 chat.go 的 Error() 注释）。
		// 拒绝性质在 body 的业务码里：9074=参与用户太多（可重试）/ 9090=活动暂不可用 /
		// 9004=参数错（设备头缺失）等，文案已足够定位。
		// 另注：Kind 用 ErrServer 是「可重试的临时拒绝」口径；
		// 本路径的 ErrKind 不参与 pool 罚号（签到失败不罚号），仅作日志分类。
		return false, &Error{Kind: ErrServer, Status: http.StatusOK,
			Msg: fmt.Sprintf("trae checkin claim rejected: code=%d msg=%s", code, msg)},
			retryable
	}
	return false, nil, false
}

// codeTooManyUsers 上游"当前参与用户太多，请稍后再试"（2.31 实测）。
// 这是**可重试**的限流类错误（区别于 9004=设备头缺失等参数错）。
//
// ★ 实测补充（2.33，三个真实账号直打上游）：
//   - enable=true 的号 claim 恒回 9074（多次、跨分钟都是同一个码）——
//     所以「参与用户太多」稳定拒签是**上游侧风控口径**，不是我们重试能解决的；
//     本包只保证"有界重试 + 如实上报"，不去猜上游何时放行。
//   - enable=false 的号 claim 回 **9090「活动暂不可用」** —— 该号本就不该被 claim
//     （已由 Checkin 的 enable 门控拦住）。9090 因此通常只在 enable 在 status 与
//     claim 之间翻转的竞态下才出现，按普通失败处理即可。
const codeTooManyUsers = 9074

// businessError 从响应体提取非 0 的业务错误码。
//
// 上游"活动类"接口用 HTTP 200 + `{"code":N,"message":"..."}` 表达业务失败
// （实测 claim 的 9004）。返回 (code, message, hasError)。
// 解析失败/无 code 字段时视为无业务错误（不误伤）。
func businessError(text string) (int64, string, bool) {
	if text == "" {
		return 0, "", false
	}
	var doc struct {
		Code    *int64 `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		return 0, "", false
	}
	if doc.Code == nil || *doc.Code == 0 {
		return 0, "", false
	}
	return *doc.Code, doc.Message, true
}

// isAlreadyCheckedIn 判定响应是否表示"今天已签到"。
//
// 用宽松匹配而非精确结构：上游各期文案不一（中英混排均出现过），
// 关键是**别把幂等成功当失败**。宁可漏判（当成功处理一次多余 claims）
// 也不要误判成失败 —— 后者会让账号被连续记错、最终误降权。
func isAlreadyCheckedIn(text string) bool {
	if text == "" {
		return false
	}
	lower := strings.ToLower(text)
	markers := []string{
		"already checked",
		"already_checked",
		"alreadycheck",
		"重复签到",
		"已签到",
		"已经签到",
	}
	for _, m := range markers {
		if strings.Contains(lower, strings.ToLower(m)) {
			return true
		}
	}
	return false
}

// EntUsage 查询积分（签到后调用，用于解冻判定）。
type EntUsage struct {
 // Remaining 剩余积分。<=0 表示查不到（调用方不该据此解冻或封禁）。
 Remaining int64
 // Limit 积分总额（所有含额度的权益包之和）。
 //
 // ★3.34：与 Remaining 成对输出，作为面板百分比的分母。
 // 0 = 没有任何包带 credits_limit（免费号只有 enable_solo_* 开关），
 // 此时面板不画百分比 —— 分母未知不等于分母为 0。
 Limit int64
	// OK 是否成功解析出剩余量。
	OK bool
	// Packs 上游返回的权益包数量（无论是否有额度）。
	//
	// ★ 为什么要把这个计数透出来（2.33 修的真实缺陷）：OK=false 有两种**性质截然不同**
	// 的成因，而调用方（面板）需要据此给出不同的解释：
	//   Packs>0 且 OK=false → 上游**正常应答**了，只是该账号的包不含 credits_limit
	//                          （实测：免费号只有 "免费" 包，quota 里只有 enable_solo_* 开关）。
	//                          这是账号的**正常状态**（0 额度），不是故障、更不是网关解析错。
	//   Packs==0             → 上游没下发任何权益包（响应形态异常或账号异常）。
	// 早期只有 OK 一个布尔，面板只能一律说"上游未返回可解析的额度" —— 把上面第一种
	// （"这号就是没有额度"）说成了第二种的语气（"上游返回的东西我看不懂"），
	// 把用户的排查方向引向"网关是不是有 bug"，而真相在该账号自身。与 http 0 同型教训：
	// **错误文案本身是产品接口**，含糊的文案比直接报错更有害。
	Packs int
}

// QueryEntUsage 查积分。
//
// ★ 响应结构（2.31 修，逐字对齐 trae2api-web client.go 的 EntUsage）：
// 额度在 `user_entitlement_pack_list[]` 里**逐包聚合**，不是顶层的单一字段：
//
//	{"user_entitlement_pack_list":[
//	   {"entitlement_base_info":{"quota":{"credits_limit":<总额>}},
//	    "usage":{"credits_amount":<已用>}}, ...]}
//
//	remain = Σ (limit - used)，只统计 limit>0 的包（参考实现同口径）。
//
// 早期实现查顶层 `remain/credits/balance` —— 上游根本不返回这些键，于是 OK 恒 false、
// 账号永远无法靠签到积分解冻（且不报错，静默失效）。
func QueryEntUsage(ctx context.Context, cred Cred) (*EntUsage, error) {
	req, err := NewJSONRequest(ctx, http.MethodPost, checkinBase(), EpEntUsage, []byte("{}"),
		func(r *http.Request) { UgHeaders(r, cred) })
	if err != nil {
		return nil, err
	}
	resp, err := ShortHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, &Error{Kind: classifyStatus(resp.StatusCode), Status: resp.StatusCode,
			Msg: "trae ent-usage failed: " + clipText(string(raw), 300)}
	}
	var doc struct {
		UserEntitlementPackList []struct {
			EntitlementBaseInfo struct {
				Quota struct {
					CreditsLimit int64 `json:"credits_limit"`
				} `json:"quota"`
			} `json:"entitlement_base_info"`
			Usage struct {
				CreditsAmount float64 `json:"credits_amount"`
			} `json:"usage"`
		} `json:"user_entitlement_pack_list"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("trae ent-usage decode: %w（body=%s）", err, clipText(string(raw), 300))
	}
	out := &EntUsage{Packs: len(doc.UserEntitlementPackList)}
 for _, p := range doc.UserEntitlementPackList {
 limit := p.EntitlementBaseInfo.Quota.CreditsLimit
 if limit <=0 {
 continue // 与参考实现同口径：只统计有额度的包
 }
 used := int64(p.Usage.CreditsAmount)
 out.Remaining += limit - used
 // ★3.34：把总额也累加出来。
 //
 // 原来只算 Remaining 就丢掉 limit —— 面板因此永远画不出 trae 的
 // 额度百分比（只有"剩 1899"没有"总共多少"，算不出占用率）。
 // 多个权益包时两者各自累加，剩余/总额仍是同一分母下的比值。
 out.Limit += limit
 out.OK = true
 }
 return out, nil
}

// clipText 截断过长文本，避免把整页 HTML 错误塞进日志/响应。
func clipText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

// ParseCred 从 auth 的 trae 凭据段原始 JSON 解析出 Cred。
//
// 放在本包而非 auth：auth 刻意把该段当不透明 json.RawMessage 存着（注释见
// auth.go 的 trae 字段），字段细节归 trae 包管。这样调度器与 server 侧共用
// 同一份解析（原先只在 server/trae_handler.go 里有一份，接线签到会变成两处
// 各自解析同一段 JSON —— 上游改字段名时必漏一处）。
//
// 失败（段缺失/坏 JSON/无 JWT）返回 ok=false：调用方据此跳过/报 session dead，
// 而不是拿零值凭证去打出必然 401 的请求。
func ParseCred(raw []byte) (Cred, bool) {
	if len(raw) == 0 {
		return Cred{}, false
	}
	var doc struct {
		JWT       string `json:"jwt"`
		UID       string `json:"uid"`
		MachineID string `json:"machine_id"`
		DeviceID  string `json:"device_id"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return Cred{}, false
	}
	if strings.TrimSpace(doc.JWT) == "" {
		return Cred{}, false
	}
	return Cred{JWT: doc.JWT, UID: doc.UID, MachineID: doc.MachineID, DeviceID: doc.DeviceID}, true
}

// CheckinResult 一次完整签到流程的汇总结果。
type CheckinResult struct {
	// AlreadyCheckedIn 上游判定"今天已签到"（幂等成功）。
	AlreadyCheckedIn bool
	// Claimed 本次真正执行了签到（非 already）。
	Claimed bool
	// Skipped 该账号签到活动未启用（上游 enable=false）——正常态，非故障。
	// 见 Checkin 的 enable 门控注释。
	Skipped bool
	// Credits 签到后查到的积分；CheckedCredits=false 表示积分查询未成功
	// （不该据此解冻或判定账号故障）。
	Credits        int64
	CheckedCredits bool
}

// Checkin 执行一次完整的 Trae 签到流程（status → 需要则 claim → 查积分）。
//
// 三点刻意的语义（都是"别把正常态当故障"的同类判断）：
//  1. **已签到 / 活动未启用都继续查积分**：CheckinStatus 报"已签到"或 enable=false
//     都是常态，此时仍要查余额来解冻账号。
//  2. **claim 的"已签到"是成功**：由 CheckinClaim 转成 AlreadyCheckedIn=true，不报错。
//  3. **积分查询失败不吞主流程**：claim 成功但 ent_usage 抖动时，仍返回成功结果
//     （只是 CheckedCredits=false）—— 签到本身已达成，不该把整轮记成失败。
//
// ★ enable 门控（2.31 修的真实缺陷）：上游 status 的 `enable=false` 表示**该账号的
// 签到活动未启用**（实测：新注册的"免费"号 `{"checked_in":false,"enable":false,
// "credits":100,...}`）。此时去 claim 是**无意义的上游写**，且这类接口风控敏感。
// 参考实现（trae2api-web scheduler.go:104）的判据是 `if !checkedIn && enable { claim }`，
// 本函数早期漏了 enable 条件、无条件 claim。
//
// 把 enable=false 记成 skipped 而非 fail：这是账号的**正常状态**（免费号没这活动），
// 不是故障。**不计失败**，避免污染当日签到台账与连败判据。
//
// ★ Credits 的权威来源（2.34 修的真实缺陷）：**只有 EntUsage**。早期在 skipped 分支
// 拿 status 的 `credits`（奖励量，恒 100）当余额填进 res.Credits，导致 0 余额的免费号
// 被显示成「当前积分：100」。现在三条分支（已签到 / 未启用 / 正常）**统一**走
// QueryEntUsage，不再有任何一条从 status 取余额的旁路。
func Checkin(ctx context.Context, cred Cred) (*CheckinResult, error) {
	res := &CheckinResult{}

	st, err := CheckinStatusQuery(ctx, cred)
	if err != nil {
		return nil, err
	}
	switch {
	case st != nil && st.CheckedIn:
		res.AlreadyCheckedIn = true
	case st != nil && !st.Enabled:
		// 签到活动未启用：不 claim（无意义的写），如实记为 skipped。
		res.Skipped = true
	default:
		already, cerr := CheckinClaim(ctx, cred)
		if cerr != nil {
			return nil, cerr
		}
		res.AlreadyCheckedIn = already
		res.Claimed = !already
	}

	// 统一查真实余额（不再有"从 status 取"的旁路）：余额恢复即可解冻账号（见头注 1）。
	if usage, uerr := QueryEntUsage(ctx, cred); uerr == nil && usage != nil && usage.OK {
		res.Credits = usage.Remaining
		res.CheckedCredits = true
	}
	return res, nil
}
