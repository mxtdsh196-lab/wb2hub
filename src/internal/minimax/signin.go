package minimax

// signin.go每日签到与积分。
//
//上游语义（实测2026-11-25）：
//
//	GET /minimax-cloud/api/v1/signin/status →{data:{scene,days:[{day_no,points,status,...}]}}
//	POST /minimax-cloud/api/v1/signin/claim body={} →{data:{claim_result,day_no,points,claim_id,panel}}
//
// status：1=未领3=已领
// claim_result：1=首次领取成功2=今天已领（幂等，不是错误）
//
// ★签到的 query与聊天**不是同一套**（见 query.go）：多 op_ticket、无 region、
// browser_language=en-US。所以这里必须用 signin=true构造请求，走
// newSignedRequest(..., signin=true)。
//
// ★积分用完当天就调不动模型：聊天会返回50110 insufficient balance，
//所以「签到」不是锦上添花，而是本域可用性的前置条件。

import (
	"context"
	"encoding/json"
	"fmt"
)

// SigninDay七日循环中的一格。
type SigninDay struct {
	DayNo  int `json:"day_no"`
	Points int `json:"points"`
	// Status1=未领3=已领（实测）
	Status  int  `json:"status"`
	IsToday bool `json:"is_today"`
	// BonusPoints本期额外加码（第4/7天常为1000，此项为额外部分）
	BonusPoints int `json:"bonus_points"`
}

// SigninPanel签到面板。
type SigninPanel struct {
	Scene int         `json:"scene"`
	Days  []SigninDay `json:"days"`
}

// Today返回今天对应的那一格（找不到返回 nil）。
func (p SigninPanel) Today() *SigninDay {
	for i := range p.Days {
		if p.Days[i].IsToday {
			return &p.Days[i]
		}
	}
	return nil
}

// ClaimedToday今天是否已领。
//
// 判据用 status==3（已领），不靠 claim_result：后者只在领取动作时才有值。
func (p SigninPanel) ClaimedToday() bool {
	d := p.Today()
	return d != nil && d.Status == SigninDayClaimed
}

// FetchSigninStatus读签到面板。
func (c *Client) FetchSigninStatus(ctx context.Context, cred Credential) (*SigninPanel, error) {
	req, err := c.newSignedRequest(ctx, cred, cred.AgentHost(), PathSigninStatus, "", true)
	if err != nil {
		return nil, err
	}
	resp, err := c.hc().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := readAllLimited(resp.Body, 1<<20)
	if resp.StatusCode >= 400 {
		return nil, &Error{Kind: ClassifyHTTP(resp.StatusCode, string(raw)), Status: resp.StatusCode, Msg: truncate(string(raw), 200)}
	}
	var wrap struct {
		Data SigninPanel `json:"data"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return nil, fmt.Errorf("minimax:签到状态响应非 JSON: %s", truncate(string(raw), 160))
	}
	return &wrap.Data, nil
}

// ClaimResult一次签到的结果。
type ClaimResult struct {
	ClaimID string `json:"claim_id"`
	// Result1=首次成功2=今天已领
	Result     int         `json:"claim_result"`
	DayNo      int         `json:"day_no"`
	Points     int         `json:"points"`
	ExpireAtMs int64       `json:"expire_at_ms"`
	Panel      SigninPanel `json:"panel"`
}

// AlreadyClaimed今天是否已领过（幂等结果）。
func (r ClaimResult) AlreadyClaimed() bool { return r.Result == SigninClaimDuplicate }

// ClaimSignin执行签到。
//
// 幂等：已领过时上游返回 claim_result=2而非报错，调用方据此视为成功。
func (c *Client) ClaimSignin(ctx context.Context, cred Credential) (*ClaimResult, error) {
	// body固定 "{}"（2字节），参与两个摘要，不能写成多行或多空格。
	const body = "{}"
	req, err := c.newSignedRequest(ctx, cred, cred.AgentHost(), PathSigninClaim, body, true)
	if err != nil {
		return nil, err
	}
	resp, err := c.hc().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := readAllLimited(resp.Body, 1<<20)
	if resp.StatusCode >= 400 {
		return nil, &Error{Kind: ClassifyHTTP(resp.StatusCode, string(raw)), Status: resp.StatusCode, Msg: truncate(string(raw), 200)}
	}
	var wrap struct {
		Data     ClaimResult `json:"data"`
		BaseResp struct {
			StatusCode int    `json:"status_code"`
			StatusMsg  string `json:"status_msg"`
		} `json:"base_resp"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return nil, fmt.Errorf("minimax:签到响应非 JSON: %s", truncate(string(raw), 160))
	}
	if wrap.BaseResp.StatusCode != 0 {
		return nil, fmt.Errorf("minimax:签到失败 base_resp=%d %s", wrap.BaseResp.StatusCode, wrap.BaseResp.StatusMsg)
	}
	r := wrap.Data
	// expiring_at_ms在 data顶层也可能缺失；此处只做兜底展示，不影响判定。
	return &r, nil
}

// EnsureSignedIn先查状态，未领则领。
//
// 为什么不是无条件 claim：claim是写操作，虽然幂等，但每天每个账号都打一次
// 写接口没有意义；先读状态能省掉绝大多数写请求，也让「今天已领」这件事
// 在日志里一目了然。
//
// 返回（本次是否真的领取了积分,面板, error）。
func (c *Client) EnsureSignedIn(ctx context.Context, cred Credential) (bool, *SigninPanel, error) {
	p, err := c.FetchSigninStatus(ctx, cred)
	if err != nil {
		return false, nil, err
	}
	if p.ClaimedToday() {
		return false, p, nil
	}
	r, err := c.ClaimSignin(ctx, cred)
	if err != nil {
		return false, p, err
	}
	if r.Panel.Days != nil {
		p = &r.Panel
	}
	// claim_result=2（已领）说明我们与另一个执行者撞车了，也算成功但不计新增。
	return r.Result == SigninClaimOK, p, nil
}
