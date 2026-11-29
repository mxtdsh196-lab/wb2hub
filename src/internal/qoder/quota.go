// quota.go Qoder 积分读取（`/api/v2/quota/usage`）。
//
// ── 为什么必须读 `addOnQuota`（2.42 修的真缺陷）────────────────────────
//
// 上游把积分分成多个桶：
//
//	userQuota  —— 订阅自带额度（Free 号恒 0）
//	addOnQuota —— **附加额度**：签到、活动、赠送全在这里（Free 号的主要余额）
//	orgResourcePackage / dedicatedResourcePackages —— 组织/专属包
//
// 早期实现只读 `userQuota`，于是 **Free 号明明有几百积分（签到攒的）却显示 0/未接入**。
// 上游实测（mo-n/dsh-provider-qoder#27）：Free 号 `userQuota=0` 但
// `addOnQuota.total=2600`。故这里把所有桶求和，总可用 = 各桶 remaining 之和。
//
// ── 为什么对国际版要带 UMID 头（2.42）────────────────────────────────
//
// 国际版 openapi 对业务端点做设备风控，缺 `Cosy-MachineToken/Code/Type`
// 会被降级（签到活动不下发）。quota 本身不强制，但带上更稳且与签到一致。
package qoder

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

// Quota 账号积分快照（多桶求和后的中立形态）。
type Quota struct {
	// Total/Used/Remaining 各桶求和（userQuota + addOnQuota + 组织/专属包）。
	Total     float64
	Used      float64
	Remaining float64
	// UserType 上游的用户类型（personal_standard / personal_professional_trial …）。
	UserType string
	// PlanTier plan_tier_name（Free / Pro Trial / Pro …）——来自 plan 接口时才有。
	PlanTier string
	// Buckets 各桶明细（调试/展示用；键为桶名）。
	Buckets map[string]float64
	// HasQuota 是否至少有一个桶给了数值（false = 上游没给任何桶，区别于"0 积分"）。
	HasQuota bool
}

// FetchQuota 读取 `/api/v2/quota/usage` 并归一到 Quota（各桶求和）。
//
// hasRisk 为 true 时附带 UMID 风控头（国际版用；见 umid.go）。CN 域传 false 即可。
func FetchQuota(ctx context.Context, hc *http.Client, cred Credential) (*Quota, error) {
	headers := BuildOpenAPIHeaders(cred)
	// 国际版：带上 UMID 三件套（与签到同一套设备指纹，避免"两个设备身份"）。
	if cred.Realm == "intl" {
		applyUMIDHeaders(headers, cred)
	}
	raw, err := openAPIRequestH(ctx, hc, cred, http.MethodGet, EpQuota, "", "", headers, "")
	if err != nil {
		return nil, err
	}
	return parseQuota(raw), nil
}

// parseQuota `/api/v2/quota/usage` 响应 → Quota。
//
// 容错：响应可能被信封包一层（`body` 是 JSON 字符串）；各桶缺失按不参与求和处理
// （不把缺失当 0 —— "上游没给"与"给 0"是两回事）。
func parseQuota(raw []byte) *Quota {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return &Quota{}
	}
	if b, ok := doc["body"].(string); ok && b != "" {
		var inner map[string]any
		if json.Unmarshal([]byte(b), &inner) == nil {
			doc = inner
		}
	}
	q := &Quota{Buckets: map[string]float64{}}
	if ut, ok := doc["userType"].(string); ok {
		q.UserType = ut
	}
	// 各桶求和：键名来自上游实测（userQuota / addOnQuota / orgResourcePackage …）。
	bucketKeys := []string{"userQuota", "addOnQuota", "orgResourcePackage"}
	for _, k := range bucketKeys {
		b, ok := doc[k].(map[string]any)
		if !ok {
			continue
		}
		total := asFloatV(b["total"])
		used := asFloatV(b["used"])
		remaining := asFloatV(b["remaining"])
		// 三个维度任一非零即视为该桶"给了数值"。
		if total == 0 && used == 0 && remaining == 0 {
			continue
		}
		q.Total += total
		q.Used += used
		q.Remaining += remaining
		q.Buckets[k] = remaining
		q.HasQuota = true
	}
	// dedicatedResourcePackages 是数组（专属包），单独遍历求和。
	//
	// ★ 3.08：判据必须是「该元素**真的给了数值**」，不能只看「元素是 map」。
	//
	// 原实现：
	//
	//	if m, ok := it.(map[string]any); ok {
	//		sumRemain += asFloatV(m["remaining"])
	//		got = true            // ← 只要元素是 map 就置 true
	//	}
	//
	// 于是「上游返回了数组、但每个元素都没有 remaining 字段（或为 0）」时
	// HasQuota 也被置 true —— 而 HasQuota 的语义是「上游至少给了一个桶的数值」。
	// 它一旦为真，调用方（qoder_checkin.go 的余额查询）就走不到那句
	// `balance_error: "该账号上游未返回任何积分额度"`，于是：
	//   本来该报「上游没给额度」的账号，变成静默显示 credits: 0。
	// 运维看到的就是「这号真没额度」而不是「上游数据缺失」—— 观测信息丢失，
	// 而这正是当初引入 HasQuota 要区分的两种情况（见 Quota.HasQuota 注释）。
	if arr, ok := doc["dedicatedResourcePackages"].([]any); ok {
		var sumRemain float64
		got := false
		for _, it := range arr {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			rem, okNum := asFloat(m["remaining"])
			if !okNum {
				continue // 没给数值：不参与求和，也不算「给了桶」
			}
			sumRemain += rem
			got = true
		}
		if got {
			q.Remaining += sumRemain
			q.Buckets["dedicatedResourcePackages"] = sumRemain
			q.HasQuota = true
		}
	}
	return q
}

// asFloatV any → float64（缺失/非数值回 0）。
func asFloatV(v any) float64 {
	f, _ := asFloat(v)
	return f
}

// FetchPlanTier 读取 `/api/v2/user/plan` 的 plan_tier_name（Free / Pro Trial …）。
//
// 用于把"为何签不到"讲清楚：Free 号无签到资格，Pro Trial 才有（CN 域）。
// 失败返回空串（不影响调用方，plan 只是展示增强）。
func FetchPlanTier(ctx context.Context, hc *http.Client, cred Credential) string {
	headers := BuildOpenAPIHeaders(cred)
	if cred.Realm == "intl" {
		applyUMIDHeaders(headers, cred)
	}
	raw, err := openAPIRequestH(ctx, hc, cred, http.MethodGet, EpPlan, "", "", headers, "")
	if err != nil {
		return ""
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	if b, ok := doc["body"].(string); ok && b != "" {
		var inner map[string]any
		if json.Unmarshal([]byte(b), &inner) == nil {
			doc = inner
		}
	}
	s, _ := doc["plan_tier_name"].(string)
	return strings.TrimSpace(s)
}
