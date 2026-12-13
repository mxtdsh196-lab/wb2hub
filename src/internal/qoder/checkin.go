// checkin.go Qoder 每日签到（**活动制 campaign** 为主，旧 daily-check-in 为回退）。
//
// ── 为什么以 campaigns 为主（参考实现实测）──────────────────────────────
//
// 2026-10 起上游把每日签到改造成通用 campaign。旧的
// `/sash/api/v1/me/daily-check-in/status` 在当前国内版返回 `status: DISABLED`
// —— **等于永远不发奖**。故以 `/sash/api/v1/me/campaigns` 为准。
//
// 查询/领取都必须带 `Cosy-ClientType: 10`，否则上游**静默**返回空活动列表
// （HTTP 200 `{"campaigns":[]}`，看似"活动未开放"实则被降级）。
//
// ── 为什么还要保留旧接口回退（2.41 补）────────────────────────────────
//
// campaigns 接口在**部分区域不存在**（国际版 qoder.sh 实测返回 404/405/410）。
// 那不是错误，而是"该区域没这套接口"；此时应回退旧 daily-check-in 流程，
// 否则国际版账号签到直接失败。参考实现 q_client.py:343 逐字如此：
// 「活动制接口本身不可用（404/405/410）时才整体回退旧的 daily-check-in 流程，
//
//	避免上游彻底下线旧接口后签到直接失败」。
//
// ── 窗口语义（最容易搞错，会直接导致"不能自动签到"）────────────────────
//
// 上游每日 **10:00（UTC+8）** 轮换签到 campaign：当前窗口 10:00 → 次日 09:59。
// 因此：
//   - `endAt` 是**下一轮开放的时刻**，签到任务的封账应按它（而非本地自然日）；
//   - 若按自然日封账，凌晨 00:00 那轮看到的仍是上一轮窗口且已 CLAIMED，
//     会把**整天**封掉，新窗口 10:00 出现后不再签 —— 表现就是"Qoder 不能自动
//     签到，只能人工点"。
package qoder

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
)

// Campaign 一个活动项（只取我们关心的字段）。
type Campaign struct {
	ActionType  string
	ClaimStatus string
	CampaignID  string
	EndAt       int64
	Amount      float64
	HasAmount   bool
}

// CheckinStatus 签到状态（中立）。
type CheckinStatus struct {
	// Active 是否有签到类活动（false = 未开放/未登录，调用方不应重试）。
	Active bool
	// TodayCheckedIn 今日是否已领。
	TodayCheckedIn bool
	// TodayCredit 今日可领/已领积分；hasAmount 为 false 时该值无意义
	// （上游没给，不应展示为 0 —— "0 积分"与"不知道"是两回事）。
	TodayCredit float64
	// WindowEnd 本窗口结束（= 下一轮开放时刻，epoch 秒；0 = 未知）。
	WindowEnd int64
	// CampaignID 当前可领活动的 id（空 = 无可领）。
	//
	// ★ 保留单值字段仅为兼容旧调用方；新逻辑请用 CampaignIDs（2.42 起上游可能
	// 同时下发**多个** CLAIM_BENEFIT 活动，只领第一个会漏）。
	CampaignID string
	// CampaignIDs 全部可领（CLAIM_BENEFIT + CLAIMABLE）活动 id，按上游顺序。
	// 上游确实会一次给多个可领活动（实测：签到 + 其他活动），必须逐个领完。
	CampaignIDs []string
	// Legacy 本状态来自旧 daily-check-in 接口（campaigns 在该区域不可用时的回退）。
	// 影响领取路径：Legacy=true 时 Claim 应打旧端点、不传 campaignID。
	Legacy bool

	// hasAmount TodayCredit 是否来自上游。
	hasAmount bool
}

// HasAmount TodayCredit 是否来自上游（false = 未知，不应展示为 0）。
func (s *CheckinStatus) HasAmount() bool { return s.hasAmount }

// ClaimResult 一次领取的结果。
type ClaimResult struct {
	Already   bool    // 幂等已领（replayed / 同一自然人已领 / 旧接口 ALREADY_CLAIMED）
	Credit    float64 // 本次发放积分
	HasCredit bool
	// Failed 旧接口 claim 明确失败（success=false）。活动制 claim 用 BLOCKED 表达，
	// 不置此位（由 Already 或 error 承载）。调用方据此判 fail。
	Failed bool
	// FailReason 失败原因（旧接口 error 字段）。
	FailReason string
}

// ── 状态查询 ──────────────────────────────────────────────────────────

// FetchCheckinStatus 查询签到状态：优先活动制 campaigns，区域无此接口时回退旧接口。
//
// ★ 回退语义（2.41 补，逐字对齐参考实现 q_client.py:408-420）：
// campaigns 接口返回 404/405/410 时**不是错误**，而是"该区域没这套接口"
// （国际版 qoder.sh 实测如此）。此时回退旧 daily-check-in/status；
// 旧接口同样不可用 → 返回 Active=false 的"未开放"状态（调用方不重试）。
// 非"不存在"类错误（如 401/500）照常上抛，不掩盖真故障。
func FetchCheckinStatus(ctx context.Context, hc *http.Client, cred Credential) (*CheckinStatus, error) {
	body, err := fetchCampaignsRaw(ctx, hc, cred)
	if err != nil {
		var ue *Error
		// 只有"接口不存在"才回退；其余（鉴权/服务端故障）如实上抛。
		if !asQoderError(err, &ue) || !CheckinUnavailableStatuses[ue.Status] {
			return nil, err
		}
		return fetchLegacyCheckinStatus(ctx, hc, cred)
	}
	// ★ 诊断（3.60）：把上游 campaigns 原始 body 打出来。
	//
	// 为什么需要：`Active=false` 有**两种完全不同的成因**——
	//   a) 上游真没有 CLAIM_BENEFIT 活动（活动结束，正常态）；
	//   b) 缺头/被降级，上游静默返回空列表或只有 VIEW_DETAILS（我们有 bug）。
	// 两者在 CheckinStatus 里长得一模一样，不打原始 body 无法区分。
	// 只用 clipText 截断，不含 token（body 里没有凭证）。
	log.Printf("[qoder] campaigns raw (realm=%s, %d bytes): %s",
		cred.Realm, len(body), clipText(string(body), 700))
	return parseCampaigns(body), nil
}

// fetchCampaignsRaw 拉活动列表（带 forceRefresh + 国际版 UMID 头）。
//
// ★ 两个都必须（2.42 实测）：
//   - `?forceRefresh=true`：官方客户端每次签到都用它强制拉实时活动；不带可能拿到
//     上一期缓存 → 把"上一期已领"误判成"今天已领"（aimod-cc/agent2api#265 根因）。
//   - 国际版 UMID 头：缺 Cosy-MachineToken/Code/Type 时上游**不下发** CLAIM_BENEFIT
//     活动（只给 VIEW_DETAILS 广告位）——这就是"国际版签不到"的真根因。
func fetchCampaignsRaw(ctx context.Context, hc *http.Client, cred Credential) ([]byte, error) {
	headers := BuildOpenAPIHeaders(cred)
	if cred.Realm == "intl" {
		applyUMIDHeaders(headers, cred)
	}
	return openAPIRequestH(ctx, hc, cred, http.MethodGet,
		EpCampaigns, CosyClientTypeCampaign, "", headers, "forceRefresh=true")
}

// fetchLegacyCheckinStatus 旧 `daily-check-in/status`（campaigns 不可用时的回退）。
//
// 旧接口同样不可用（404/405/410）→ 返回 `Active=false` 的"本区域未开放"状态，
// **不是错误**：该区域就是没有签到活动，报错会让调用方误判为"签到失败"。
func fetchLegacyCheckinStatus(ctx context.Context, hc *http.Client, cred Credential) (*CheckinStatus, error) {
	body, err := openAPIGet(ctx, hc, cred, EpCheckinStatus, "")
	if err != nil {
		var ue *Error
		if asQoderError(err, &ue) && CheckinUnavailableStatuses[ue.Status] {
			return &CheckinStatus{Active: false, Legacy: true}, nil
		}
		return nil, err
	}
	st := parseLegacyCheckinStatus(body)
	st.Legacy = true
	return st, nil
}

// parseLegacyCheckinStatus 旧 `/daily-check-in/status` 响应 → CheckinStatus。
//
// 字段（参考实现 q_events.py:checkin_status_from）：status ∈ {CLAIMABLE, CLAIMED, …}、
// rewardCredits、lastClaimedAt。`active = status ∈ {CLAIMABLE, CLAIMED}`。
//
// ★ 与活动制的差异：旧接口**不提供**窗口结束时刻（无 endAt），故 WindowEnd 恒 0
// （调用方按"无窗口信息"处理，不退化为错误）。
func parseLegacyCheckinStatus(raw []byte) *CheckinStatus {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return &CheckinStatus{}
	}
	if b, ok := doc["body"].(string); ok && b != "" {
		var inner map[string]any
		if json.Unmarshal([]byte(b), &inner) == nil {
			doc = inner
		}
	}
	status, _ := doc["status"].(string)
	st := &CheckinStatus{}
	if status != ClaimStatusClaimable && status != ClaimStatusClaimed {
		// DISABLED / 空 / 其它：无签到活动（"活动未开放"，调用方不重试）。
		return st
	}
	st.Active = true
	st.TodayCheckedIn = status == ClaimStatusClaimed
	if amt, ok := asFloat(doc["rewardCredits"]); ok {
		st.TodayCredit, st.hasAmount = amt, true
	}
	return st
}

// parseCampaigns `/me/campaigns` 响应 → CheckinStatus。
//
// 三条判定（逐字对照参考实现，每条都防一个具体误判）：
//  1. 只认 `actionType == CLAIM_BENEFIT`：`VIEW_DETAILS` 之类**展示位**的
//     claimStatus 也是 CLAIMABLE，不筛 actionType 会去领错活动；
//  2. `today_checked_in = claimed && !claimable`：若同时存在可领项，说明今日
//     仍可领（即使另有历史 CLAIMED 项），不能判已签；
//  3. 无签到类活动 → `active=false`（调用方据此不重试，避免无意义轮询）。
func parseCampaigns(raw []byte) *CheckinStatus {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return &CheckinStatus{}
	}
	// 兼容信封包装。
	if b, ok := doc["body"].(string); ok && b != "" {
		var inner map[string]any
		if json.Unmarshal([]byte(b), &inner) == nil {
			if _, has := inner["campaigns"]; has {
				doc = inner
			}
		}
	}
	list, _ := doc["campaigns"].([]any)
	items := make([]map[string]any, 0, len(list))
	for _, it := range list {
		if m, ok := it.(map[string]any); ok {
			items = append(items, m)
		}
	}
	checkin := filterCampaigns(items)
	if len(checkin) == 0 {
		return &CheckinStatus{Active: false}
	}
	st := &CheckinStatus{Active: true}
	claimed, claimable := false, false
	for _, it := range checkin {
		switch campaignStatus(it) {
		case ClaimStatusClaimed:
			claimed = true
		case ClaimStatusClaimable:
			claimable = true
		}
		// ★ 收集**全部**可领活动 id（不只第一个）：上游可能同时下发多个
		// CLAIM_BENEFIT 活动，只领第一个会漏掉其余（2.42 实测）。
		if campaignStatus(it) == ClaimStatusClaimable {
			if id, _ := it["campaignId"].(string); id != "" {
				st.CampaignIDs = append(st.CampaignIDs, id)
				if st.CampaignID == "" {
					st.CampaignID = id
				}
			}
		}
		if amt, ok := campaignAmount(it); ok && !st.hasAmount {
			st.TodayCredit, st.hasAmount = amt, true
		}
		if end := campaignEnd(it); end > st.WindowEnd {
			st.WindowEnd = end
		}
	}
	st.TodayCheckedIn = claimed && !claimable
	return st
}

// filterCampaigns 只保留 `actionType == CLAIM_BENEFIT` 且 campaignId 可用的项。
func filterCampaigns(items []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		if campaignAction(it) != ActionClaimBenefit {
			continue
		}
		if id, _ := it["campaignId"].(string); id == "" {
			continue // 无 id 无法构造 claim URL
		}
		out = append(out, it)
	}
	return out
}

func campaignAction(it map[string]any) string {
	s, _ := it["actionType"].(string)
	return s
}

func campaignStatus(it map[string]any) string {
	s, _ := it["claimStatus"].(string)
	return s
}

func campaignEnd(it map[string]any) int64 {
	return NormalizeExpire(asInt64(it["endAt"]))
}

// campaignAmount 活动 `benefit.amount`（CREDITS 类）；非 CREDITS/非数值 None。
//
// `kind` 缺失按 CREDITS 处理（claim 响应的 benefit 实测只含 amount，不带 kind）；
// `kind` 明确非 CREDITS 时返回 false，不把其它奖励当积分。
func campaignAmount(it map[string]any) (float64, bool) {
	b, ok := it["benefit"].(map[string]any)
	if !ok {
		return 0, false
	}
	return benefitCredit(b)
}

func benefitCredit(b map[string]any) (float64, bool) {
	if kind, ok := b["kind"].(string); ok && kind != "" && kind != "CREDITS" {
		return 0, false
	}
	return asFloat(b["amount"])
}

// ── 领取 ──────────────────────────────────────────────────────────────

// EpCampaignClaimPath 领取路径模板（{id} 由调用方替换）。
//
// ★ 为什么是模板常量而不是 `strings.ReplaceAll(EpCampaigns, ...)`：
// EpCampaigns 里**没有**占位符，对它 ReplaceAll 等于什么都没做 ——
// 会把 claim 打到列表端点（实测症状：路径变成 /campaigns/claim，缺 id）。
// 单独的模板常量让"必须替换 id"这件事在类型层面就成立。
const EpCampaignClaimPath = "/sash/api/v1/me/campaigns/{campaign_id}/claim"

// ClaimCheckin 领取签到奖励（活动制 campaign）。
//
// campaignID 来自 FetchCheckinStatus 的 CampaignID（空则报错，不猜 URL）。
//
// ★ claim 也必须带**完整头**（2.42 实测）：除 Cosy-ClientType 外还要
//   - 国际版 UMID 三件套（与查询同一设备身份，否则上游判"campaign is not
//     available for claim" 409 —— 只查不改看似能查到活动、一领就被拒）；
//   - `Origin`（防跨站，官方客户端会带；缺了某些区域会被拒）。
func ClaimCheckin(ctx context.Context, hc *http.Client, cred Credential, campaignID string) (*ClaimResult, error) {
	if strings.TrimSpace(campaignID) == "" {
		return nil, fmt.Errorf("qoder checkin: 无 campaign id（今日可能已领或活动未开放）")
	}
	path := strings.Replace(EpCampaignClaimPath, "{campaign_id}", campaignID, 1)
	headers := BuildOpenAPIHeaders(cred)
	headers["Content-Type"] = "application/json"
	headers["Origin"] = GetRealmConfig(cred.Realm).OpenAPI
	if cred.Realm == "intl" {
		applyUMIDHeaders(headers, cred)
	}
	raw, err := openAPIRequestH(ctx, hc, cred, http.MethodPost,
		path, CosyClientTypeCampaign, "{}", headers, "")
	if err != nil {
		return nil, err
	}
	return parseClaimResult(raw), nil
}

// ClaimFor 按状态来源选择领取路径：活动制走 ClaimCheckin，旧接口回退走 ClaimLegacyCheckin。
//
// 把"用哪条 claim"与"状态来自哪条"绑定在一个函数里，避免调用方各自判断
// status.Legacy 而漂移（活动制与旧接口的 claim 响应语义不同，判错会误报成功/失败）。
//
// ★ 只领**第一个**可领活动（兼容旧语义）。要全领用 ClaimAllFor。
func ClaimFor(ctx context.Context, hc *http.Client, cred Credential, status *CheckinStatus) (*ClaimResult, error) {
	if status == nil {
		return nil, fmt.Errorf("qoder checkin: 无签到状态")
	}
	if status.Legacy {
		return ClaimLegacyCheckin(ctx, hc, cred)
	}
	return ClaimCheckin(ctx, hc, cred, status.CampaignID)
}

// ClaimBatchResult 多活动领取的汇总结果。
type ClaimBatchResult struct {
	// Total 尝试领取的活动数。
	Total int
	// Claimed 真正领到的数量。
	Claimed int
	// Already 归一为"已领"的数量（replayed / 同自然人已领）。
	Already int
	// Credit 全部领取累计的积分（仅统计上游给了 amount 的）。
	Credit float64
	// HasCredit 是否至少一个活动给了 amount。
	HasCredit bool
	// FirstErr 第一个失败（用于排查）；全成功为 nil。
	FirstErr error
}

// ClaimAllFor 领取该账号**全部**可领活动（活动制多个 CLAIM_BENEFIT 逐个领）。
//
// ★ 为什么需要（2.42）：上游可能一次下发多个可领活动（签到 + 其他活动），
// 官方客户端会把每个都领掉；只领第一个会漏。旧接口（Legacy）只有单个，走 ClaimFor。
//
// 语义：**部分成功也算成功**（已经领到的那些作数），只有"一个都没成且全失败"
// 才算失败 —— 与"签到"这个动作的用户预期一致（能领的尽量领）。
func ClaimAllFor(ctx context.Context, hc *http.Client, cred Credential, status *CheckinStatus) (*ClaimBatchResult, error) {
	if status == nil {
		return nil, fmt.Errorf("qoder checkin: 无签到状态")
	}
	out := &ClaimBatchResult{}
	// 旧接口：单次领取，不遍历。
	if status.Legacy {
		out.Total = 1
		res, err := ClaimLegacyCheckin(ctx, hc, cred)
		if err != nil {
			out.FirstErr = err
			return out, nil
		}
		out.classify(res)
		return out, nil
	}
	ids := status.CampaignIDs
	if len(ids) == 0 && status.CampaignID != "" {
		ids = []string{status.CampaignID}
	}
	out.Total = len(ids)
	for _, id := range ids {
		res, err := ClaimCheckin(ctx, hc, cred, id)
		if err != nil {
			if out.FirstErr == nil {
				out.FirstErr = err
			}
			continue
		}
		out.classify(res)
	}
	return out, nil
}

// classify 把一个 ClaimResult 计入汇总。
func (b *ClaimBatchResult) classify(res *ClaimResult) {
	if res == nil {
		return
	}
	if res.Already {
		b.Already++
		return
	}
	if res.Failed {
		return
	}
	b.Claimed++
	if res.HasCredit {
		b.Credit += res.Credit
		b.HasCredit = true
	}
}

// OK 是否有任何进展（领到或已领）—— 调用方据此判"签到成功"。
func (b *ClaimBatchResult) OK() bool { return b.Claimed > 0 || b.Already > 0 }

// ClaimLegacyCheckin 领取旧 daily-check-in 奖励（campaigns 在该区域不可用时的回退）。
//
// 与活动制 claim 的差异：路径固定、不带 campaignID、不带 Cosy-ClientType；
// "已领"的判据也不同（HTTP 409 或 `result == "ALREADY_CLAIMED"`）。
func ClaimLegacyCheckin(ctx context.Context, hc *http.Client, cred Credential) (*ClaimResult, error) {
	raw, err := openAPIPost(ctx, hc, cred, EpCheckinClaim, "", "{}")
	if err != nil {
		var ue *Error
		// 409 / 报文含 ALREADY_CLAIMED：并发或重复领取 → 归一为"今日已签到"，不是失败。
		if asQoderError(err, &ue) &&
			(ue.Status == http.StatusConflict || strings.Contains(ue.Message, ClaimAlreadyClaimed)) {
			return &ClaimResult{Already: true}, nil
		}
		return nil, err
	}
	return parseLegacyClaimResult(raw), nil
}

// parseLegacyClaimResult 旧 daily-check-in/claim 响应 → 结果。
//
// 两种"已领"归一为成功：`result == "ALREADY_CLAIMED"`；`success == false` 是真失败
// （由 HasError 表达，调用方据此判 fail）。
func parseLegacyClaimResult(raw []byte) *ClaimResult {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return &ClaimResult{}
	}
	if b, ok := doc["body"].(string); ok && b != "" {
		var inner map[string]any
		if json.Unmarshal([]byte(b), &inner) == nil {
			doc = inner
		}
	}
	res := &ClaimResult{}
	if r, _ := doc["result"].(string); r == ClaimAlreadyClaimed {
		res.Already = true
	}
	if b, ok := doc["success"].(bool); ok && !b {
		res.Failed = true
		res.FailReason, _ = doc["error"].(string)
	}
	if amt, ok := asFloat(doc["rewardCredits"]); ok {
		res.Credit, res.HasCredit = amt, true
	}
	return res
}

// asQoderError errors.As 的轻量替身（避免为一次判定引入 errors 包样板，与 client.go 同款）。
func asQoderError(err error, target **Error) bool {
	if e, ok := err.(*Error); ok {
		*target = e
		return true
	}
	return false
}

// parseClaimResult claim 响应 → 结果。
//
// 两种"已领"必须归一为**成功**而非失败（否则会每轮重试永远失败）：
//   - `replayed: true`：幂等重放（重复领取）；
//   - `status == BLOCKED` 且 `failureCode == SAME_PERSON_ALREADY_CLAIMED`：
//     同一自然人（实名下不同账号）已领。
func parseClaimResult(raw []byte) *ClaimResult {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return &ClaimResult{}
	}
	if b, ok := doc["body"].(string); ok && b != "" {
		var inner map[string]any
		if json.Unmarshal([]byte(b), &inner) == nil {
			doc = inner
		}
	}
	res := &ClaimResult{}
	if r, ok := doc["replayed"].(bool); ok && r {
		res.Already = true
	}
	if s, _ := doc["status"].(string); s == ClaimStatusBlocked {
		if fc, _ := doc["failureCode"].(string); fc == ClaimBlockedSameUser {
			res.Already = true
		}
	}
	if b, ok := doc["benefit"].(map[string]any); ok {
		if amt, ok := benefitCredit(b); ok {
			res.Credit, res.HasCredit = amt, true
		}
	}
	return res
}

// ── openapi 请求（纯 Bearer + Cosy-ClientType）────────────────────────

// openAPIGet 发一次 openapi GET（带稳定设备头）。
//
// clientType 非空时附加 `Cosy-ClientType` —— 签到类接口**必须**带，
// 否则上游静默返回空列表（HTTP 200，看不出是降级）。
func openAPIGet(ctx context.Context, hc *http.Client, cred Credential, path, clientType string) ([]byte, error) {
	return openAPIRequest(ctx, hc, cred, http.MethodGet, path, clientType, "")
}

func openAPIPost(ctx context.Context, hc *http.Client, cred Credential, path, clientType, body string) ([]byte, error) {
	return openAPIRequest(ctx, hc, cred, http.MethodPost, path, clientType, body)
}

func openAPIRequest(ctx context.Context, hc *http.Client, cred Credential,
	method, path, clientType, body string) ([]byte, error) {

	cfg := GetRealmConfig(cred.Realm)
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, cfg.OpenAPI+path, rdr)
	if err != nil {
		return nil, err
	}
	for k, v := range BuildOpenAPIHeaders(cred) {
		req.Header.Set(k, v)
	}
	if clientType != "" {
		req.Header.Set("Cosy-ClientType", clientType)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, &Error{Kind: ClassifyBody(resp.StatusCode, string(raw)),
			Status: resp.StatusCode, Message: "openapi " + path + " failed: " + clipText(string(raw), 200)}
	}
	return raw, nil
}

// openAPIRequestH 与 openAPIRequest 同，但**由调用方提供完整头表**，并可附查询串。
//
// 为什么需要：签到/quota 的国际版请求要额外附 UMID 风控头（Cosy-Machine*），
// 而 openAPIRequest 内部固定用 BuildOpenAPIHeaders。把"构造头"上提给调用方，
// 避免为每个带 UMID 的调用点各写一遍请求样板（也便于单测直接断言头内容）。
// query 非空时拼到 URL 后（如 campaigns 的 "forceRefresh=true"）。
func openAPIRequestH(ctx context.Context, hc *http.Client, cred Credential,
	method, path, clientType, body string, headers map[string]string, query string) ([]byte, error) {

	cfg := GetRealmConfig(cred.Realm)
	url := cfg.OpenAPI + path
	if query != "" {
		url += "?" + query
	}
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rdr)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if clientType != "" {
		req.Header.Set("Cosy-ClientType", clientType)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, &Error{Kind: ClassifyBody(resp.StatusCode, string(raw)),
			Status: resp.StatusCode, Message: "openapi " + path + " failed: " + clipText(string(raw), 200)}
	}
	return raw, nil
}
