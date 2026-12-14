package minimax

// credit.go账号积分余额（本域唯一的"总余额"来源）。
//
// ──端点（2026-11-26实测）───────────────────────────────────────────
//
//	POST /matrix/api/v1/commerce/get_membership_info body={}
//	→200 {"op_credit_summary":{"total_remaining_amount":"771.248",
//	 "purchased_remaining_amount":"0",
//	 "free_remaining_amount":"771.248"},
//	      "daily_login_gift_credit_remaining":0, "plan_name":"", ...}
//
//★两个坑：
//1. **必须 POST**（GET返回404 page not found），body是 `{}`（参与两个摘要）。
//2.金额是**字符串形式的十进制**（"771.248"），不是数字 ——直接用
// json.Unmarshal到 float64会失败，必须按字符串读再解析。
//
//为什么它是"总余额"而不是"本周已领"：签到面板（signin/status）只能看到
//7天里哪天领了，算出来的是"本周领了多少"；真正还剩多少只能问这个端点。
//用户在面板上看到的应该是这个数（领800、用掉28.752、剩771.248）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// CreditBalance账号积分余额（单位：积分，与 WorkBuddy的 credit不同源）。
type CreditBalance struct {
	// Remaining总剩余 = purchased + free（上游原文字段）。
	Remaining float64
	// Purchased付费购买剩余。
	Purchased float64
	// Free免费（签到等）剩余。
	Free float64
	// DailyGift签到礼包剩余（部分账号用，可能为0）。
	DailyGift float64
	// PlanName套餐名（免费号为空串）。
	PlanName string

	// ModelAccess每模型可用状态（3.89）。
	//
	// 上游 get_membership_info的 model_display字段形如
	// {"minimax/MiniMax-M4":{"access_state":"upgrade"}}。
	// access_state=upgrade表示该模型需要订阅才能用；available才是能用。
	//
	// 之前网关不看这个字段，用户选 MiniMax-M4直接收到
	// 50110:insufficient balance —— 而账号有10489积分，纯粹是模型没权限。
	ModelAccess map[string]string
}

// FetchCredit读取账号当前积分余额。
//
// 失败返回 *Error（分类同其它端点）；余额读不到不该阻断聊天，调用方自行降级。
func (c *Client) FetchCredit(ctx context.Context, cred Credential) (*CreditBalance, error) {
	const body = "{}"
	raw, err := c.doJSON(ctx, cred, cred.AgentHost(), PathCredit, body, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		PlanName  string      `json:"plan_name"`
		DailyGift json.Number `json:"daily_login_gift_credit_remaining"`
		Summary   struct {
			Total     string `json:"total_remaining_amount"`
			Purchased string `json:"purchased_remaining_amount"`
			Free      string `json:"free_remaining_amount"`
		} `json:"op_credit_summary"`
		BaseResp struct {
			StatusCode int    `json:"status_code"`
			StatusMsg  string `json:"status_msg"`
		} `json:"base_resp"`
		// ModelDisplay 形如 {"minimax/MiniMax-M4":{"access_state":"upgrade"}}
		ModelDisplay map[string]struct {
			AccessState string `json:"access_state"`
		} `json:"model_display"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("minimax:余额响应非 JSON: %s", truncate(string(raw), 160))
	}
	if out.BaseResp.StatusCode != 0 {
		return nil, fmt.Errorf("minimax:余额查询失败 base_resp=%d %s", out.BaseResp.StatusCode, out.BaseResp.StatusMsg)
	}
	if !strings.Contains(string(raw), "op_credit_summary") {
		// 响应里**没有**余额字段：不能当0处理（0=额度用完，是个很重的结论）。
		return nil, errors.New("minimax:余额响应缺 op_credit_summary")
	}
	access := make(map[string]string, len(out.ModelDisplay))
	for key, v := range out.ModelDisplay {
		id := key
		if i := strings.IndexByte(id, '/'); i >= 0 && i+1 < len(id) {
			id = id[i+1:]
		}
		if st := strings.TrimSpace(v.AccessState); st != "" {
			access[id] = st
		}
	}
	return &CreditBalance{
		Remaining:   parseDec(out.Summary.Total),
		ModelAccess: access,
		Purchased:   parseDec(out.Summary.Purchased),
		Free:        parseDec(out.Summary.Free),
		DailyGift:   parseDec(out.DailyGift.String()),
		PlanName:    out.PlanName,
	}, nil
}

// parseDec把上游的字符串十进制解析成 float64；空串/异常一律0（调用方另有"缺字段"判据）。
func parseDec(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return v
}
