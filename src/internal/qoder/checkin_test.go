package qoder

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// campaignJSON 构造一条 campaign 项。
func campaignJSON(action, status, id string, endAt int64, amount float64, hasAmount bool) string {
	benefit := `{}`
	if hasAmount {
		benefit = `{"kind":"CREDITS","amount":` + trimNum(amount) + `}`
	}
	return `{"actionType":"` + action + `","claimStatus":"` + status + `",` +
		`"campaignId":"` + id + `","endAt":` + trimNum(float64(endAt)) + `,"benefit":` + benefit + `}`
}

func trimNum(f float64) string {
	if f == float64(int64(f)) {
		return itoa64(int64(f))
	}
	return strings.TrimRight(strings.TrimRight(fmtFloat(f), "0"), ".")
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}

func fmtFloat(f float64) string {
	// 简单十进制渲染（测试向量只用一位小数/整数）。
	i := int64(f)
	frac := int64((f - float64(i)) * 10)
	if frac < 0 {
		frac = -frac
	}
	return itoa64(i) + "." + itoa64(frac)
}

// ── 活动筛选 ──────────────────────────────────────────────────────────

// ★ TestParseCampaignsOnlyClaimBenefit 只认 CLAIM_BENEFIT。
//
// VIEW_DETAILS 之类展示位的 claimStatus 也是 CLAIMABLE —— 不筛 actionType
// 会去领错活动（参考实现明确记录）。
func TestParseCampaignsOnlyClaimBenefit(t *testing.T) {
	raw := []byte(`{"campaigns":[` +
		campaignJSON("VIEW_DETAILS", ClaimStatusClaimable, "view-1", 0, 0, false) + `,` +
		campaignJSON(ActionClaimBenefit, ClaimStatusClaimable, "real-1", 1794000000, 100, true) +
		`]}`)
	st := parseCampaigns(raw)
	if !st.Active {
		t.Fatal("应有签到活动")
	}
	if st.CampaignID != "real-1" {
		t.Errorf("CampaignID=%q want real-1（不能选中展示位活动）", st.CampaignID)
	}
	if st.TodayCheckedIn {
		t.Error("有 CLAIMABLE 项时不应判已签")
	}
}

// ★ TestParseCampaignsClaimedButClaimableNotCheckedIn 已有 CLAIMED 但存在
// CLAIMABLE → 今日**仍可领**，不能判已签（否则会漏签）。
func TestParseCampaignsClaimedButClaimableNotCheckedIn(t *testing.T) {
	raw := []byte(`{"campaigns":[` +
		campaignJSON(ActionClaimBenefit, ClaimStatusClaimed, "old", 1793900000, 100, true) + `,` +
		campaignJSON(ActionClaimBenefit, ClaimStatusClaimable, "new", 1794000000, 100, true) +
		`]}`)
	st := parseCampaigns(raw)
	if st.TodayCheckedIn {
		t.Error("存在 CLAIMABLE 说明今日仍可领，不应判已签")
	}
	if st.CampaignID != "new" {
		t.Errorf("应选中可领的那个: %q", st.CampaignID)
	}
}

// TestParseCampaignsAllClaimed 全部 CLAIMED → 今日已签。
func TestParseCampaignsAllClaimed(t *testing.T) {
	raw := []byte(`{"campaigns":[` +
		campaignJSON(ActionClaimBenefit, ClaimStatusClaimed, "c1", 1794000000, 100, true) + `]}`)
	st := parseCampaigns(raw)
	if !st.TodayCheckedIn {
		t.Error("全部 CLAIMED 应判已签")
	}
	if st.CampaignID != "" {
		t.Errorf("已签时不应有可领 id: %q", st.CampaignID)
	}
}

// ★ TestParseCampaignsWindowEndIsMax 窗口结束取**最晚**的 endAt
// （多个窗口并存时以最后一个为准 → 下一轮开放时刻）。
func TestParseCampaignsWindowEndIsMax(t *testing.T) {
	raw := []byte(`{"campaigns":[` +
		campaignJSON(ActionClaimBenefit, ClaimStatusClaimed, "a", 1794000000, 0, false) + `,` +
		campaignJSON(ActionClaimBenefit, ClaimStatusClaimable, "b", 1794100000, 0, false) +
		`]}`)
	st := parseCampaigns(raw)
	if st.WindowEnd != 1794100000 {
		t.Errorf("WindowEnd=%d want 1794100000（取最晚）", st.WindowEnd)
	}
}

// TestParseCampaignsNoCheckinActivity 无签到类活动 → Active=false（不重试）。
func TestParseCampaignsNoCheckinActivity(t *testing.T) {
	for _, raw := range []string{
		`{"campaigns":[]}`,
		`{}`, // campaigns 缺失
		`{"campaigns":[` + campaignJSON("VIEW_DETAILS", ClaimStatusClaimable, "v", 0, 0, false) + `]}`,
	} {
		st := parseCampaigns([]byte(raw))
		if st.Active {
			t.Errorf("无签到活动应 Active=false: %s", clipText(raw, 60))
		}
	}
}

// TestParseCampaignsMissingIDIgnored campaignId 为空无法构造 claim URL → 忽略该项。
func TestParseCampaignsMissingIDIgnored(t *testing.T) {
	raw := []byte(`{"campaigns":[{"actionType":"CLAIM_BENEFIT","claimStatus":"CLAIMABLE","campaignId":""}]}`)
	st := parseCampaigns(raw)
	if st.Active {
		t.Error("无 id 的项应被忽略（否则会拼出坏 URL）")
	}
}

// TestParseCampaignsAmountOnlyCredits 非 CREDITS 的 benefit 不计入积分。
func TestParseCampaignsAmountOnlyCredits(t *testing.T) {
	raw := []byte(`{"campaigns":[{"actionType":"CLAIM_BENEFIT","claimStatus":"CLAIMABLE",` +
		`"campaignId":"c","benefit":{"kind":"COUPON","amount":99}}]}`)
	st := parseCampaigns(raw)
	if st.HasAmount() {
		t.Error("非 CREDITS 奖励不应计为积分")
	}
	// benefit 无 kind 时按 CREDITS 处理（实测 claim 响应如此）。
	raw2 := []byte(`{"campaigns":[{"actionType":"CLAIM_BENEFIT","claimStatus":"CLAIMABLE",` +
		`"campaignId":"c","benefit":{"amount":50}}]}`)
	st2 := parseCampaigns(raw2)
	if !st2.HasAmount() || st2.TodayCredit != 50 {
		t.Errorf("无 kind 应按 CREDITS: hasAmount=%v amount=%v", st2.HasAmount(), st2.TodayCredit)
	}
}

// ── claim 结果归一 ────────────────────────────────────────────────────

// ★ TestParseClaimResultAlreadyVariants 两种"已领"都必须归为成功
// （replayed / 同一自然人已领），否则会每轮重试永远失败。
func TestParseClaimResultAlreadyVariants(t *testing.T) {
	a := parseClaimResult([]byte(`{"replayed":true}`))
	if !a.Already {
		t.Error("replayed=true 应归为已领")
	}
	b := parseClaimResult([]byte(`{"status":"BLOCKED","failureCode":"SAME_PERSON_ALREADY_CLAIMED"}`))
	if !b.Already {
		t.Error("同一自然人已领应归为已领（否则永远重试）")
	}
	// BLOCKED 但原因是别的 → 不算已领（是真失败）。
	c := parseClaimResult([]byte(`{"status":"BLOCKED","failureCode":"OTHER"}`))
	if c.Already {
		t.Error("其它 BLOCKED 不应归为已领")
	}
}

// TestParseClaimResultCredit 解析发放积分。
func TestParseClaimResultCredit(t *testing.T) {
	r := parseClaimResult([]byte(`{"benefit":{"amount":100}}`))
	if !r.HasCredit || r.Credit != 100 {
		t.Errorf("应解析出 100 积分: %+v", r)
	}
	r2 := parseClaimResult([]byte(`{"benefit":{"kind":"COUPON","amount":5}}`))
	if r2.HasCredit {
		t.Error("非 CREDITS 不应算积分")
	}
}

// ── HTTP 层：Cosy-ClientType 必须带 ───────────────────────────────────

// ★ TestFetchCheckinStatusSendsClientType 签到接口**必须**带 Cosy-ClientType: 10。
//
// 缺它上游静默返回空活动列表（HTTP 200），表现为"活动未开放"—— 这条断言
// 防止把"被降级"误读成"没活动"。
func TestFetchCheckinStatusSendsClientType(t *testing.T) {
	var gotCT string
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCT = r.Header.Get("Cosy-ClientType")
		gotAuth = r.Header.Get("Authorization")
		io.WriteString(w, `{"campaigns":[`+campaignJSON(ActionClaimBenefit, ClaimStatusClaimable, "x", 1, 100, true)+`]}`)
	}))
	defer srv.Close()
	old := realmConfigs["cn"]
	realmConfigs["cn"] = RealmConfig{OpenAPI: srv.URL, Gateway: srv.URL, Website: "https://w", ClientID: "c"}
	defer func() { realmConfigs["cn"] = old }()

	st, err := FetchCheckinStatus(context.Background(), srv.Client(),
		Credential{UID: "u", AccessToken: "tok", Realm: "cn"})
	if err != nil {
		t.Fatalf("FetchCheckinStatus: %v", err)
	}
	if gotCT != CosyClientTypeCampaign {
		t.Errorf("Cosy-ClientType=%q want %q（缺它上游静默降级）", gotCT, CosyClientTypeCampaign)
	}
	if gotAuth != "Bearer tok" {
		t.Errorf("Authorization=%q（openapi 是纯 Bearer）", gotAuth)
	}
	if !st.Active || st.CampaignID != "x" {
		t.Errorf("状态解析错: %+v", st)
	}
}

// TestClaimCheckinBuildsClaimURL claim 请求打到 /campaigns/{id}/claim。
func TestClaimCheckinBuildsClaimURL(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		io.WriteString(w, `{"benefit":{"amount":100}}`)
	}))
	defer srv.Close()
	old := realmConfigs["cn"]
	realmConfigs["cn"] = RealmConfig{OpenAPI: srv.URL, Gateway: srv.URL, Website: "https://w", ClientID: "c"}
	defer func() { realmConfigs["cn"] = old }()

	r, err := ClaimCheckin(context.Background(), srv.Client(),
		Credential{UID: "u", AccessToken: "t", Realm: "cn"}, "cid-123")
	if err != nil {
		t.Fatalf("ClaimCheckin: %v", err)
	}
	if !strings.HasSuffix(gotPath, "/cid-123/claim") {
		t.Errorf("claim 路径=%q", gotPath)
	}
	if !r.HasCredit || r.Credit != 100 {
		t.Errorf("credits=%+v", r)
	}
}

// TestClaimCheckinEmptyIDErrors 空 campaignID 直接报错（不猜 URL）。
func TestClaimCheckinEmptyIDErrors(t *testing.T) {
	if _, err := ClaimCheckin(context.Background(), http.DefaultClient,
		Credential{UID: "u", AccessToken: "t", Realm: "cn"}, ""); err == nil {
		t.Error("空 campaignID 应报错")
	}
}

// TestOpenAPIHTTPErrorClassified 401 → ErrSessionDead。
func TestOpenAPIHTTPErrorClassified(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"message":"unauthorized"}`)
	}))
	defer srv.Close()
	old := realmConfigs["cn"]
	realmConfigs["cn"] = RealmConfig{OpenAPI: srv.URL, Gateway: srv.URL, Website: "https://w", ClientID: "c"}
	defer func() { realmConfigs["cn"] = old }()

	_, err := FetchCheckinStatus(context.Background(), srv.Client(),
		Credential{UID: "u", AccessToken: "t", Realm: "cn"})
	e, ok := err.(*Error)
	if !ok || e.Kind != ErrSessionDead {
		t.Errorf("401 应归 ErrSessionDead: %v", err)
	}
}

// ── 旧接口回退（campaigns 在某区域不可用）──────────────────────────────

func withRealmServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	old := realmConfigs["cn"]
	realmConfigs["cn"] = RealmConfig{OpenAPI: srv.URL, Gateway: srv.URL, Website: "https://w", ClientID: "c"}
	t.Cleanup(func() { realmConfigs["cn"] = old })
	return srv
}

// TestFetchCheckinStatusFallsBackToLegacy campaigns 返回 404 时回退旧 daily-check-in。
//
// ★ 锁参考实现语义（q_client.py:412-419）：国际版 qoder.sh 没有 campaigns 接口
// （404/405/410），那是"本区域没这套接口"而不是错误 —— 必须回退旧接口，
// 否则国际版账号签到直接失败。
func TestFetchCheckinStatusFallsBackToLegacy(t *testing.T) {
	var hitCampaign, hitLegacy bool
	srv := withRealmServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/campaigns"):
			hitCampaign = true
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"not found"}`)
		case strings.Contains(r.URL.Path, "/daily-check-in/status"):
			hitLegacy = true
			io.WriteString(w, `{"status":"CLAIMABLE","rewardCredits":50}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	st, err := FetchCheckinStatus(context.Background(), srv.Client(),
		Credential{UID: "u", AccessToken: "tok", Realm: "cn"})
	if err != nil {
		t.Fatalf("应回退而非报错: %v", err)
	}
	if !hitCampaign || !hitLegacy {
		t.Fatalf("应先打 campaigns 再回退 legacy: campaign=%v legacy=%v", hitCampaign, hitLegacy)
	}
	if !st.Legacy {
		t.Error("回退来的状态应标 Legacy=true")
	}
	if !st.Active || st.TodayCheckedIn {
		t.Errorf("状态解析错: %+v", st)
	}
	if !st.HasAmount() || st.TodayCredit != 50 {
		t.Errorf("旧接口 rewardCredits 应解析出来: %+v", st)
	}
}

// TestFetchCheckinStatusNoFallbackOnAuthError 401 不得触发回退（不掩盖真故障）。
func TestFetchCheckinStatusNoFallbackOnAuthError(t *testing.T) {
	var hitLegacy bool
	srv := withRealmServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/daily-check-in") {
			hitLegacy = true
		}
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"message":"unauthorized"}`)
	})
	_, err := FetchCheckinStatus(context.Background(), srv.Client(),
		Credential{UID: "u", AccessToken: "t", Realm: "cn"})
	e, ok := err.(*Error)
	if !ok || e.Kind != ErrSessionDead {
		t.Errorf("401 应上抛 ErrSessionDead，实际: %v", err)
	}
	if hitLegacy {
		t.Error("401 不是'接口不存在'，不该回退旧接口")
	}
}

// TestFetchCheckinStatusLegacyUnavailableIsInactive 新旧接口都不可用 → Active=false（非错误）。
func TestFetchCheckinStatusLegacyUnavailableIsInactive(t *testing.T) {
	srv := withRealmServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{}`)
	})
	st, err := FetchCheckinStatus(context.Background(), srv.Client(),
		Credential{UID: "u", AccessToken: "t", Realm: "cn"})
	if err != nil {
		t.Fatalf("两条接口都不可用应是'未开放'而非错误: %v", err)
	}
	if st.Active {
		t.Errorf("应 Active=false: %+v", st)
	}
}

// TestParseLegacyCheckinStatusDisabledIsInactive 旧接口 DISABLED → Active=false。
func TestParseLegacyCheckinStatusDisabledIsInactive(t *testing.T) {
	st := parseLegacyCheckinStatus([]byte(`{"status":"DISABLED"}`))
	if st.Active {
		t.Errorf("DISABLED 应是未开放: %+v", st)
	}
	st2 := parseLegacyCheckinStatus([]byte(`{"status":"CLAIMED"}`))
	if !st2.Active || !st2.TodayCheckedIn {
		t.Errorf("CLAIMED 应是已签: %+v", st2)
	}
}

// TestClaimLegacyCheckinAlreadyClaimed 旧接口 ALREADY_CLAIMED（200 或 409）归一为已领。
func TestClaimLegacyCheckinAlreadyClaimed(t *testing.T) {
	// 200 + result=ALREADY_CLAIMED
	srv := withRealmServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"result":"ALREADY_CLAIMED"}`)
	})
	r, err := ClaimLegacyCheckin(context.Background(), srv.Client(),
		Credential{UID: "u", AccessToken: "t", Realm: "cn"})
	if err != nil || !r.Already {
		t.Errorf("ALREADY_CLAIMED 应归一为已领: r=%+v err=%v", r, err)
	}

	// 409
	srv2 := withRealmServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"result":"ALREADY_CLAIMED"}`)
	})
	r2, err2 := ClaimLegacyCheckin(context.Background(), srv2.Client(),
		Credential{UID: "u", AccessToken: "t", Realm: "cn"})
	if err2 != nil || !r2.Already {
		t.Errorf("409 应归一为已领: r=%+v err=%v", r2, err2)
	}
}

// TestClaimLegacyCheckinSuccessWithReward 旧接口成功 + rewardCredits。
func TestClaimLegacyCheckinSuccessWithReward(t *testing.T) {
	srv := withRealmServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != EpCheckinClaim {
			t.Errorf("旧 claim 应打固定端点，实际 %s", r.URL.Path)
		}
		if r.Header.Get("Cosy-ClientType") != "" {
			t.Error("旧 claim 不该带 Cosy-ClientType")
		}
		io.WriteString(w, `{"success":true,"rewardCredits":100}`)
	})
	r, err := ClaimLegacyCheckin(context.Background(), srv.Client(),
		Credential{UID: "u", AccessToken: "t", Realm: "cn"})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if r.Already || r.Failed || !r.HasCredit || r.Credit != 100 {
		t.Errorf("成功领取解析错: %+v", r)
	}
}

// TestClaimForRoutesByLegacy Legacy=true 走旧 claim，false 走 campaign claim。
func TestClaimForRoutesByLegacy(t *testing.T) {
	var gotPath string
	srv := withRealmServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		io.WriteString(w, `{"success":true,"rewardCredits":10}`)
	})
	// Legacy → 旧端点
	if _, err := ClaimFor(context.Background(), srv.Client(),
		Credential{UID: "u", AccessToken: "t", Realm: "cn"},
		&CheckinStatus{Legacy: true}); err != nil {
		t.Fatalf("legacy claim: %v", err)
	}
	if gotPath != EpCheckinClaim {
		t.Errorf("Legacy=true 应打 %s，实际 %s", EpCheckinClaim, gotPath)
	}
	// 非 Legacy → campaign 端点（带 id）
	if _, err := ClaimFor(context.Background(), srv.Client(),
		Credential{UID: "u", AccessToken: "t", Realm: "cn"},
		&CheckinStatus{CampaignID: "abc"}); err != nil {
		t.Fatalf("campaign claim: %v", err)
	}
	if !strings.HasSuffix(gotPath, "/abc/claim") {
		t.Errorf("非 Legacy 应打 campaigns/{id}/claim，实际 %s", gotPath)
	}
}
