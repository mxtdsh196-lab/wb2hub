package codearts

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// CodeArts 积分（「每日签到得积分」活动）。移植自上游 codearts-credits.ts：
//
//	账户/套餐  GET  {snapEngineUrl}/snap-manager/v1/statistics/plugin
//	活动列表   GET  {snapEngineUrl}/v1/ops/delivery?channel=IDE
//	领取       POST {snapEngineUrl}/v1/ops/claim   { campaignId, channel: 'IDE' }
//	确认       POST {snapEngineUrl}/v1/ops/confirm { campaignId }
//
// 「每日签到」在活动列表里的 type 是 USER_LOGIN（邀请/新人/学生认证不属于签到，
// 不能混领）。本协议无幂等键、无服务端「今天已签到」业务码，幂等保护靠
// 活动列表的 claimable / status 预检。

// CLAIMED_STATUSES 活动 status 中「已领取/已确认/已核销」的取值。
var claimedStatuses = []string{"CLAIMED", "CONFIRMED", "CONSUMED"}

// ClaimOutcome 一次签到领取的结果。
type ClaimOutcome struct {
	Kind    string `json:"kind"`    // claimed / already-claimed / inactive / failed
	Credit  int64  `json:"credit"`
	Streak  int    `json:"streak_days"` // CodeArts 无连续签到概念，恒 0
	Message string `json:"message,omitempty"`
}

// snapActivity 活动列表中的一项（只保留签到所需字段）。
type snapActivity struct {
	CampaignID string // ⚠️ 服务端下发的是数字（实测 campaignId=1），读标识符类字段统一转字符串
	Type       string
	Title      string
	Claimable  bool
	Status     string // 不可领取时可能为 null
	Amount     int64  // 字段名是 benefitAmount（实测 1000），不是 amount
}

// readIdentifier 标识符类字段统一成字符串（兼容数字与字符串两种形态）。
// 用只接受字符串的读取去读 campaignId 会得到空串 → 领取被判 failed。
func readIdentifier(m map[string]any, key string) string {
	switch v := m[key].(type) {
	case string:
		return v
	case float64:
		return fmt.Sprintf("%d", int64(v))
	default:
		return ""
	}
}

// readString / readBool / readNumber JSON 安全读取辅助（对齐上游同款）。
func readString(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func readBool(m map[string]any, key string) bool {
	switch v := m[key].(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true")
	default:
		return false
	}
}

func readNumber(m map[string]any, key string) int64 {
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case string:
		var n int64
		if _, err := fmt.Sscanf(strings.TrimSpace(v), "%d", &n); err == nil {
			return n
		}
	}
	return 0
}

// parseActivity 解析活动列表条目。
func parseActivity(m map[string]any) snapActivity {
	return snapActivity{
		CampaignID: readIdentifier(m, "campaignId"),
		Type:       readString(m, "type"),
		Title:      readString(m, "title"),
		Claimable:  readBool(m, "claimable"),
		Status:     readString(m, "status"),
		Amount:     readNumber(m, "benefitAmount"),
	}
}

// FetchOpsActivities 查询活动列表。失败返回错误；成功返回数组（可能为空）。
// 与上游取舍一致：把「查不到」与「没有活动」分开，否则网络故障会显示成
// 「活动未开启」，把用户引向错误的排查方向。
func (m *Manager) FetchOpsActivities(ctx context.Context, c *Credential) ([]snapActivity, error) {
	url := SnapEngineURL + SnapOpsDeliveryPath + "?channel=" + SnapOpsChannel
	resp, err := m.signedRequest(ctx, "GET", url, c, nil, snapHeaders(), nil)
	if err != nil {
		return nil, fmt.Errorf("活动列表查询失败：%v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("活动列表查询失败：%s", describeHTTPFailure(resp.StatusCode, string(raw)))
	}
	data, code, msg, ok := snapEnvelope(raw)
	if !ok {
		return nil, fmt.Errorf("活动列表查询失败：%s（业务码 %d）", msg, code)
	}
	items, _ := data["items"].([]any)
	out := make([]snapActivity, 0, len(items))
	for _, it := range items {
		obj, isObj := it.(map[string]any)
		if !isObj {
			continue
		}
		out = append(out, parseActivity(obj))
	}
	return out, nil
}

// FetchAccountInfo 查询账户/套餐信息（statistics/plugin 裸对象形态）。
func (m *Manager) FetchAccountInfo(ctx context.Context, c *Credential) (map[string]any, error) {
	url := SnapEngineURL + SnapPackageInfoPath
	resp, err := m.signedRequest(ctx, "GET", url, c, nil, snapHeaders(), nil)
	if err != nil {
		return nil, fmt.Errorf("账户信息查询失败：%v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("账户信息查询失败：%s", describeHTTPFailure(resp.StatusCode, string(raw)))
	}
	data, code, msg, ok := snapEnvelope(raw)
	if !ok {
		return nil, fmt.Errorf("账户信息查询失败：%s（业务码 %d）", msg, code)
	}
	return data, nil
}

// ClaimDailyCheckin 执行每日签到领取（完整流程，判定顺序对齐上游）：
//
//  1. 查账户类型 —— 查询失败 → failed；非积分账户 → inactive
//  2. 查活动列表 —— 查询失败 → failed；无 USER_LOGIN 活动 → inactive
//  3. 不可领取且状态属已领取态 → already-claimed；其余不可领取 → inactive
//  4. POST /v1/ops/claim —— 失败 → failed
//  5. 响应 id 非空时补 POST /v1/ops/confirm（漏掉积分停在待确认）
//  6. 成功 → claimed
//
// 第 3 步是唯一的幂等保护（协议无幂等键），预检不能省。
func (m *Manager) ClaimDailyCheckin(ctx context.Context, c *Credential) ClaimOutcome {
	// 1. 账户类型预检
	info, err := m.FetchAccountInfo(ctx, c)
	if err != nil {
		return ClaimOutcome{Kind: "failed", Message: err.Error()}
	}
	pkg, _ := info["package"].(map[string]any)
	isCredit := readBool(pkg, "is_credit_package")
	isToken := readBool(pkg, "is_token_package")
	if !isCredit {
		if isToken {
			return ClaimOutcome{Kind: "inactive", Message: "Token 计费账户，不在积分活动范围"}
		}
		return ClaimOutcome{Kind: "inactive", Message: "非积分计费账户，不在积分活动范围"}
	}

	// 2. 活动列表
	activities, err := m.FetchOpsActivities(ctx, c)
	if err != nil {
		return ClaimOutcome{Kind: "failed", Message: err.Error()}
	}
	var activity *snapActivity
	for i := range activities {
		if activities[i].Type == "USER_LOGIN" {
			activity = &activities[i]
			break
		}
	}
	if activity == nil {
		return ClaimOutcome{Kind: "inactive", Message: "未找到每日签到活动"}
	}
	// 3. claimable 预检（唯一幂等保护）
	if !activity.Claimable {
		for _, s := range claimedStatuses {
			if activity.Status == s {
				return ClaimOutcome{Kind: "already-claimed", Message: "今天已领取"}
			}
		}
		return ClaimOutcome{Kind: "inactive", Message: fmt.Sprintf("当前不可领取（status=%s）", activity.Status)}
	}
	if activity.CampaignID == "" {
		return ClaimOutcome{Kind: "failed", Message: "活动缺少 campaignId，无法领取"}
	}

	// 4. 领取
	claimBody, _ := json.Marshal(map[string]any{
		"campaignId": activity.CampaignID,
		"channel":    SnapOpsChannel,
	})
	resp, err := m.signedRequest(ctx, "POST", SnapEngineURL+SnapOpsClaimPath, c, claimBody, snapHeaders(), nil)
	if err != nil {
		return ClaimOutcome{Kind: "failed", Message: fmt.Sprintf("领取请求失败：%v", err)}
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return ClaimOutcome{Kind: "failed", Message: describeHTTPFailure(resp.StatusCode, string(raw))}
	}
	data, code, msg, ok := snapEnvelope(raw)
	if !ok {
		return ClaimOutcome{Kind: "failed", Message: fmt.Sprintf("%s（业务码 %d）", msg, code)}
	}

	// 5. 服务端要求确认时才补 confirm（判据：id 非空）。confirm 失败不判整体失败
	// ——积分已进入待确认态，报 failed 会让用户重复点击。
	if id := readIdentifier(data, "id"); id != "" {
		confirmBody, _ := json.Marshal(map[string]any{"campaignId": activity.CampaignID})
		cResp, cErr := m.signedRequest(ctx, "POST", SnapEngineURL+SnapOpsConfirmPath, c, confirmBody, snapHeaders(), nil)
		if cErr == nil {
			cRaw, _ := io.ReadAll(cResp.Body)
			cResp.Body.Close()
			if cResp.StatusCode != 200 {
				describeHTTPFailure(cResp.StatusCode, string(cRaw)) // 确认异常留日志层
			}
		}
	}

	// 6. 积分取多级回退：领取响应 → 活动条目。两处都没有时如实记 0，不臆造。
	credit := readNumber(data, "benefitAmount")
	if credit == 0 {
		credit = readNumber(data, "credit")
	}
	if credit == 0 {
		credit = readNumber(data, "creditAmount")
	}
	if credit == 0 {
		credit = readNumber(data, "amount")
	}
	if credit == 0 {
		credit = activity.Amount
	}
	return ClaimOutcome{Kind: "claimed", Credit: credit}
}