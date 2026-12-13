package lobsterai

// checkin.go 每日签到三步链 + 账号摘要（3.77）。
//
// ── 为什么是三步而不是一步 ─────────────────────────────────────────
//
// 参考实现实测确认：服务端把签到做成「活动（activity）」驱动，客户端不能
// 直接 POST "我要签到"，必须：
//
//	① GET /api/client-activities/slot?placement=desktop_sidebar&platform=win32
//	   → 拿到当前活动码（activityCode）与版本号（configRevision）
//	② GET /api/client-activities/{code}/context?configRevision=<rev>
//	   → 拿到这次活动的最新状态（可能含更新的 revision）
//	③ POST /api/client-activities/{code}/actions/check_in
//	   body {configRevision, idempotencyKey, payload:{}}
//
// 直接跳第③步会被拒：**configRevision 是必填**，缺了上游报"活动不存在"，
// 看起来像路径错了，实际是少了一个参数。这是本文件存在的主要理由。
//
// ── 活动码不要硬编码 ───────────────────────────────────────────────
//
// 服务端通过 slot 决定"现在跑哪个活动"。硬编码等于活动一换就失效。
// 这里优先用 slot 返回的；只有 slot 失败时才退到兜底常量。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Activity 一个签到活动。
type Activity struct {
	// Code 活动码（check_in 路径要用）。
	Code string
	// Revision 配置版本号（check_in body 必填）。
	Revision string
	// Title 展示名。
	Title string
	// State 槽位状态（"available" / "claimed" / ...）。
	State string
}

// FetchActivitySlot 第一步：问服务端「当前该签哪个活动」。
//
// placement 固定 desktop_sidebar、platform 固定 win32 —— 与官方客户端一致。
// 换成别的值会拿到空槽（服务端按 placement 下发不同活动）。
func (c *Client) FetchActivitySlot(ctx context.Context, token string) (*Activity, error) {
	u := withQuery(PathActivitySlot,
		"placement", CheckinPlacement,
		"clientVersion", c.version(),
		"containerApiVersion", "2",
		"platform", "win32",
	)
	data, err := c.call(ctx, http.MethodGet, u, token, nil)
	if err != nil {
		return nil, err
	}
	// 响应形如 {slotState, activity:{code, configRevision, title, ...}}
	var w struct {
		SlotState string `json:"slotState"`
		Activity  struct {
			Code           string `json:"code"`
			ActivityCode   string `json:"activityCode"`
			ConfigRevision any    `json:"configRevision"`
			Title          string `json:"title"`
			Name           string `json:"name"`
		} `json:"activity"`
	}
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, fmt.Errorf("parse activity slot: %w", err)
	}
	a := &Activity{State: strings.TrimSpace(w.SlotState)}
	a.Code = strings.TrimSpace(w.Activity.Code)
	if a.Code == "" {
		a.Code = strings.TrimSpace(w.Activity.ActivityCode)
	}
	a.Revision = anyToString(w.Activity.ConfigRevision)
	a.Title = strings.TrimSpace(w.Activity.Title)
	if a.Title == "" {
		a.Title = strings.TrimSpace(w.Activity.Name)
	}
	if a.Code == "" {
		return nil, fmt.Errorf("slot 里没有活动码（slotState=%q）", w.SlotState)
	}
	return a, nil
}

// FetchActivityContext 第二步：读活动当前状态。
//
// configRevision 必填：缺了上游会拒（看似"活动不存在"）。
// 返回值里可能有**更新的 revision**，第三步要用它而不是第一步的。
func (c *Client) FetchActivityContext(ctx context.Context, token string, a *Activity) (string, error) {
	if a == nil || a.Code == "" {
		return "", fmt.Errorf("缺少活动码")
	}
	rev := strings.TrimSpace(a.Revision)
	if rev == "" {
		return "", fmt.Errorf("缺少签到活动版本号（configRevision），请先刷新签到活动")
	}
	u := withQuery(PathActivityContext+url.PathEscape(a.Code)+"/context",
		"configRevision", rev)
	data, err := c.call(ctx, http.MethodGet, u, token, nil)
	if err != nil {
		return "", err
	}
	// 容错找新版 revision
	var m map[string]any
	_ = json.Unmarshal(data, &m)
	newRev := rev
	for _, k := range []string{"configRevision", "revision", "activityRevision"} {
		if v, ok := m[k]; ok {
			if s := anyToString(v); s != "" {
				newRev = s
				break
			}
		}
	}
	return newRev, nil
}

// CheckinResult 签到结果。
type CheckinResult struct {
	// OK 本次调用成功（不代表"今天刚领"，看 Granted）。
	OK bool
	// Granted 本次真的领到了奖励。
	Granted bool
	// Already 今天已经领过。
	Already bool
	// Message 上游原文或我们的说明。
	Message string
	// Activity 使用的活动码（排查用）。
	Activity string
	// Raw 上游原始返回。
	Raw string
}

// Checkin 执行完整三步签到。
//
// 三步任一失败都返回 error；但「已领过」不是 error —— 那是正常状态
// （Already=true），否则调度器每天第二次跑就会显示失败。
func (c *Client) Checkin(ctx context.Context, token string) (*CheckinResult, error) {
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("没有可用账号（token 为空）")
	}
	// ① slot
	act, err := c.FetchActivitySlot(ctx, token)
	if err != nil {
		// slot 失败时退到兜底活动码：可能只是活动接口抖动，
		// 而 check_in 本身仍然可用。
		act = &Activity{Code: FallbackCheckinActivity}
	}
	// ② context（拿最新 revision）
	if rev, cerr := c.FetchActivityContext(ctx, token, act); cerr == nil && rev != "" {
		act.Revision = rev
	} else if cerr != nil && act.Revision == "" {
		// context 失败且没 revision：直接报错，不猜。
		// 猜一个 revision 去打 check_in 只会拿到"活动不存在"，白费一次。
		return nil, fmt.Errorf("读签到活动失败：%w", cerr)
	}

	// ③ check_in
	body := map[string]any{
		"configRevision": act.Revision,
		"idempotencyKey": "daily-check-in-" + idempotencySuffix(),
		"payload":        map[string]any{},
	}
	u := PathCheckin + url.PathEscape(act.Code) + "/actions/check_in"
	data, err := c.call(ctx, http.MethodPost, u, token, body)
	if err != nil {
		if isAlreadyChecked(err) {
			return &CheckinResult{OK: true, Already: true,
				Message: "今天已签到", Activity: act.Code}, nil
		}
		return nil, err
	}

	res := &CheckinResult{OK: true, Activity: act.Code, Raw: string(data)}
	var w struct {
		Granted *bool  `json:"granted"`
		State   string `json:"state"`
		Status  string `json:"status"`
		Points  int    `json:"points"`
		Message string `json:"message"`
		Reward  struct {
			Points int `json:"points"`
		} `json:"reward"`
	}
	_ = json.Unmarshal(data, &w)
	res.Message = strings.TrimSpace(w.Message)
	switch {
	case w.Granted != nil:
		res.Granted = *w.Granted
		res.Already = !*w.Granted
	case strings.EqualFold(w.State, "claimed") || strings.EqualFold(w.Status, "claimed"):
		res.Already = true
	default:
		// 上游没明确说：200 且没报错，按成功算（保守：不重复提示"领取失败"）
		res.Granted = true
	}
	if w.Points > 0 {
		res.Message = fmt.Sprintf("+%d 积分", w.Points)
	} else if w.Reward.Points > 0 {
		res.Message = fmt.Sprintf("+%d 积分", w.Reward.Points)
	}
	if res.Message == "" {
		if res.Already {
			res.Message = "今天已签到"
		} else {
			res.Message = "签到成功"
		}
	}
	return res, nil
}

// isAlreadyChecked 识别「今天已经签过」的业务错误。
//
// 上游对重复签到可能回 200 + state=claimed，也可能回业务错误（码或文案）。
// 这里按文案宽松匹配 —— 宁可多认一次 Already，也不要让调度器把
// "已经签过"记成失败（那会让面板天天报红）。
func isAlreadyChecked(err error) bool {
	if err == nil {
		return false
	}
	var le *Error
	if errors.As(err, &le) {
		if le.Code == 40900 || le.Code == 40009 {
			return true
		}
	}
	text := strings.ToLower(err.Error())
	for _, w := range []string{"already", "duplicate", "已领取", "已签到", "已经签到",
		"already claimed", "already checked"} {
		if strings.Contains(text, w) {
			return true
		}
	}
	return false
}

// Profile 账号 / 套餐 / 积分摘要（/api/user/profile-summary）。
type Profile struct {
	Nickname     string
	Credits      int
	TotalCredits int
	UsedCredits  int
	PlanName     string
	PlanExpire   string
	// Raw 原始 JSON。
	Raw string
}

// FetchProfile 读账号摘要。
//
// 字段名上游没文档，所以用「多候选键名 + 数字/字符串容错」的方式抽。
// 抽不到的字段留零值 —— 面板显示"—"比显示错误好。
func (c *Client) FetchProfile(ctx context.Context, token string) (*Profile, error) {
	u := withQuery(PathProfile, "keyfrom", "official")
	data, err := c.call(ctx, http.MethodGet, u, token, nil)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse profile: %w", err)
	}
	// 有些版本把数据包在 user / data 里
	inner := m
	for _, k := range []string{"user", "data", "profile", "account"} {
		if v, ok := m[k]; ok {
			if mm, ok := v.(map[string]any); ok {
				inner = mm
				break
			}
		}
	}
	p := &Profile{Raw: string(data)}
	p.Nickname = firstString(inner, "nickname", "userName", "name", "displayName")
	// ★3.85：实测字段名是 totalCreditsRemaining（**浮点**，如399.9517）。
	//之前只找 totalCredits/totalPoints，所以实测有399积分却显示0。
	//同时接受整型与浮点的多个候选写法。
	p.Credits = firstInt(inner, "totalCreditsRemaining", "credits", "credit", "balance", "points", "remainingCredits")
	p.TotalCredits = firstInt(inner, "totalCredits", "totalCreditsAmount", "totalPoints", "totalCreditsRemaining")
	p.UsedCredits = firstInt(inner, "usedCredits", "usedPoints", "consumedCredits")
	p.PlanName = firstString(inner, "planName", "plan", "vipName", "productName", "subscriptionProvider")
	// creditItems是分档积分（新用户赠送 / 每日登录奖励），面板可据此展示来源。
	p.PlanExpire = firstString(inner, "planExpireAt", "expireAt", "vipExpireAt", "expireTime")
	return p, nil
}

// anyToString 把 any 归一成字符串（数字要避免 "1.0e+07" 这种输出）。
func anyToString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(x)
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	}
	return ""
}

// idempotencySuffix 生成幂等键后缀。
//
// 用时间戳 + 纳秒：上游要求每次 check_in 带唯一 key，重复 key 会被判重放。
// 不用 UUID 是为了少一个依赖（本包不引 crypto/rand 之外的东西）。
func idempotencySuffix() string {
	return strconv.FormatInt(timeNowUnixNano(), 36)
}