package qoder

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// ── quota 多桶求和（2.42：Free 号积分在 addOnQuota）────────────────────

// TestParseQuotaReadsAddOnQuota Free 号 userQuota=0 但 addOnQuota 有值 —— 必须求和。
//
// ★ 锁 2.42 真缺陷：早期只读 userQuota → Free 号明明攒了 2600 积分却显示 0。
// 上游实测（mo-n/dsh-provider-qoder#27）Free 号 userQuota 全 0、addOnQuota.total=2600。
func TestParseQuotaReadsAddOnQuota(t *testing.T) {
	raw := []byte(`{
	  "userType":"personal_standard",
	  "userQuota":{"total":0,"used":0,"remaining":0},
	  "addOnQuota":{"total":2600,"used":688,"remaining":1912},
	  "isQuotaExceeded":false
	}`)
	q := parseQuota(raw)
	if !q.HasQuota {
		t.Fatal("addOnQuota 有值 → HasQuota 应为 true")
	}
	if q.Remaining != 1912 {
		t.Errorf("Remaining=%v want 1912（addOnQuota.remaining 必须计入）", q.Remaining)
	}
	if q.Total != 2600 {
		t.Errorf("Total=%v want 2600", q.Total)
	}
	if q.Buckets["addOnQuota"] != 1912 {
		t.Errorf("buckets 应含 addOnQuota=1912: %v", q.Buckets)
	}
}

// TestParseQuotaSumsAllBuckets 多桶求和（userQuota + addOnQuota）。
func TestParseQuotaSumsAllBuckets(t *testing.T) {
	raw := []byte(`{
	  "userQuota":{"total":300,"used":100,"remaining":200},
	  "addOnQuota":{"total":100,"used":0,"remaining":100}
	}`)
	q := parseQuota(raw)
	if q.Remaining != 300 {
		t.Errorf("Remaining=%v want 300（200+100）", q.Remaining)
	}
	if q.Total != 400 {
		t.Errorf("Total=%v want 400", q.Total)
	}
}

// TestParseQuotaNoBucketIsNotZero 上游完全不给桶 → HasQuota=false（区别于"0 积分"）。
func TestParseQuotaNoBucketIsNotZero(t *testing.T) {
	q := parseQuota([]byte(`{"userType":"personal_standard"}`))
	if q.HasQuota {
		t.Error("无任何桶时 HasQuota 应为 false（'不知道'≠'0'）")
	}
	if q.Remaining != 0 {
		t.Errorf("无桶时 Remaining 归零: %v", q.Remaining)
	}
}

// TestParseQuotaZeroBucketIsZero 桶存在但为 0 → HasQuota 仍 false（三值全 0 视为"没给"）。
func TestParseQuotaZeroBucketIsZero(t *testing.T) {
	q := parseQuota([]byte(`{"userQuota":{"total":0,"used":0,"remaining":0}}`))
	if q.HasQuota {
		t.Error("全 0 桶视为未提供，HasQuota=false")
	}
}

// TestParseQuotaEnvelope 响应被信封包一层（body 是 JSON 字符串）也能解析。
func TestParseQuotaEnvelope(t *testing.T) {
	inner := `{"userQuota":{"total":10,"used":0,"remaining":10}}`
	raw, _ := json.Marshal(map[string]any{"body": inner})
	q := parseQuota(raw)
	if q.Remaining != 10 {
		t.Errorf("信封内 body 应被解出: %v", q.Remaining)
	}
}

// ── UMID 头注入（国际版）──────────────────────────────────────────────

// TestFetchQuotaIntlSendsUMIDHeaders 国际版 quota 请求必须带 Cosy-Machine* 头。
//
// ★ 锁 2.42：国际版业务端点做设备风控，缺 UMID 会被降级。
func TestFetchQuotaIntlSendsUMIDHeaders(t *testing.T) {
	var got map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = map[string]string{
			"token": r.Header.Get("Cosy-MachineToken"),
			"code":  r.Header.Get("Cosy-MachineCode"),
			"type":  r.Header.Get("Cosy-MachineType"),
			"os":    r.Header.Get("Cosy-MachineOS"),
		}
		io.WriteString(w, `{"userQuota":{"remaining":5}}`)
	}))
	defer srv.Close()

	old := realmConfigs["intl"]
	realmConfigs["intl"] = RealmConfig{OpenAPI: srv.URL, Gateway: srv.URL, Website: "https://w", ClientID: "c"}
	defer func() { realmConfigs["intl"] = old }()

	// 预置 UMID 缓存（避免测试里真的打 alibabachengdun）。
	umidCache.Store("intl-uid", &umidCacheEntry{identity: UMIDIdentity{
		MachineID: "mid", MachineHostname: "h", MachineOS: "x86_64_linux",
		MachineToken: "tok", MachineType: "tp", MachineCode: "cd",
	}})
	defer umidCache.Delete("intl-uid")

	_, err := FetchQuota(context.Background(), srv.Client(), Credential{UID: "intl-uid", AccessToken: "t", Realm: "intl"})
	if err != nil {
		t.Fatalf("FetchQuota: %v", err)
	}
	// 断言"带了三件套"（非空）——不强等于预置值：真实 UMID 调用会生成新 token，
	// 那也是正确的（本测试要证明的是"国际版必须注入 UMID 头"这件事）。
	if got["token"] == "" || got["code"] == "" || got["type"] == "" {
		t.Errorf("国际版必须带 UMID 三件套，实际: %v", got)
	}
	if got["os"] == "" {
		t.Errorf("国际版应带 Cosy-MachineOS，实际: %v", got)
	}
}

// TestFetchCheckinStatusIntlSendsUMIDAndForceRefresh 国际版 campaigns 请求
// 必须同时带 UMID 头 + forceRefresh=true。
func TestFetchCheckinStatusIntlSendsUMIDAndForceRefresh(t *testing.T) {
	var gotToken, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get("Cosy-MachineToken")
		gotQuery = r.URL.RawQuery
		io.WriteString(w, `{"campaigns":[]}`)
	}))
	defer srv.Close()

	old := realmConfigs["intl"]
	realmConfigs["intl"] = RealmConfig{OpenAPI: srv.URL, Gateway: srv.URL, Website: "https://w", ClientID: "c"}
	defer func() { realmConfigs["intl"] = old }()

	umidCache.Store("intl-uid2", &umidCacheEntry{identity: UMIDIdentity{
		MachineID: "m", MachineOS: "x86_64_linux", MachineToken: "TOK2", MachineType: "t", MachineCode: "c",
	}})
	defer umidCache.Delete("intl-uid2")

	_, err := FetchCheckinStatus(context.Background(), srv.Client(),
		Credential{UID: "intl-uid2", AccessToken: "t", Realm: "intl"})
	if err != nil {
		t.Fatalf("FetchCheckinStatus: %v", err)
	}
	if gotToken == "" {
		t.Errorf("国际版 campaigns 应带 UMID token（非空），实际 %q", gotToken)
	}
	if !strings.Contains(gotQuery, "forceRefresh=true") {
		t.Errorf("campaigns 必须带 forceRefresh=true，实际 query=%q", gotQuery)
	}
}

// TestFetchCheckinStatusCNDoesNotSendUMID CN 域不需要 UMID（带了也无害，但确认不强制）。
func TestFetchCheckinStatusCNDoesNotSendUMID(t *testing.T) {
	var gotToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get("Cosy-MachineToken")
		io.WriteString(w, `{"campaigns":[]}`)
	}))
	defer srv.Close()
	old := realmConfigs["cn"]
	realmConfigs["cn"] = RealmConfig{OpenAPI: srv.URL, Gateway: srv.URL, Website: "https://w", ClientID: "c"}
	defer func() { realmConfigs["cn"] = old }()

	if _, err := FetchCheckinStatus(context.Background(), srv.Client(),
		Credential{UID: "cn-uid", AccessToken: "t", Realm: "cn"}); err != nil {
		t.Fatalf("err: %v", err)
	}
	if gotToken != "" {
		t.Errorf("CN 域不该注入 UMID（无凭据来源），实际 %q", gotToken)
	}
}

// TestClaimCheckinSendsUMIDAndOrigin 国际版 claim 必须带 UMID + Origin。
//
// ★ 锁 2.42 实测：claim 缺 UMID 时上游回 409 "campaign is not available for
// claim"（能查到活动却领不到）。
func TestClaimCheckinSendsUMIDAndOrigin(t *testing.T) {
	var gotToken, gotOrigin string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get("Cosy-MachineToken")
		gotOrigin = r.Header.Get("Origin")
		io.WriteString(w, `{"benefit":{"amount":100}}`)
	}))
	defer srv.Close()
	old := realmConfigs["intl"]
	realmConfigs["intl"] = RealmConfig{OpenAPI: srv.URL, Gateway: srv.URL, Website: "https://w", ClientID: "c"}
	defer func() { realmConfigs["intl"] = old }()

	umidCache.Store("intl-claim", &umidCacheEntry{identity: UMIDIdentity{
		MachineID: "m", MachineOS: "x86_64_linux", MachineToken: "CTOK", MachineType: "t", MachineCode: "c",
	}})
	defer umidCache.Delete("intl-claim")

	if _, err := ClaimCheckin(context.Background(), srv.Client(),
		Credential{UID: "intl-claim", AccessToken: "t", Realm: "intl"}, "cid1"); err != nil {
		t.Fatalf("ClaimCheckin: %v", err)
	}
	if gotToken == "" {
		t.Error("国际版 claim 必须带 UMID token（缺则上游 409）")
	}
	if gotOrigin == "" {
		t.Error("claim 必须带 Origin 头")
	}
}

// TestDeriveUMIDCodesShape 派生出的 machineType/Code 形状正确（16+2=18 位）。
func TestDeriveUMIDCodesShape(t *testing.T) {
	c := deriveUMIDCodes("some-token", 91, 0)
	if len(c.MachineType) != 18 {
		t.Errorf("machineType 应 18 字符: %q (%d)", c.MachineType, len(c.MachineType))
	}
	if len(c.MachineCode) != 18 {
		t.Errorf("machineCode 应 18 字符: %q (%d)", c.MachineCode, len(c.MachineCode))
	}
	if c.MachineType == c.MachineCode {
		t.Error("type 与 code 不该相同")
	}
}

// TestUUIDV5Stable UUIDv5 对同输入稳定（账号设备指纹必须稳定，否则风控）。
func TestUUIDV5Stable(t *testing.T) {
	a := uuidV5("uid#0")
	b := uuidV5("uid#0")
	c := uuidV5("uid#1")
	if a != b {
		t.Errorf("同输入应同值: %s vs %s", a, b)
	}
	if a == c {
		t.Error("不同输入应不同值")
	}
	if len(a) != 36 {
		t.Errorf("UUID 应 36 字符: %s", a)
	}
}

// TestXXH64MatchesKnownVector xxh64 对已知向量正确（对齐标准实现）。
func TestXXH64MatchesKnownVector(t *testing.T) {
	// 标准 XXH64(seed=0) 已知值：空串与 "a"。
	if got := xxh64Sum(nil); got != 0xef46db3751d8e999 {
		t.Errorf("xxh64(empty)=%016x want ef46db3751d8e999", got)
	}
}

// ── 多可领活动遍历（2.42）────────────────────────────────────────────

// TestParseCampaignsCollectsAllClaimable 多可领活动都要收进 CampaignIDs（不只第一个）。
//
// ★ 锁 2.42：上游可能一次下发多个 CLAIM_BENEFIT，只领第一个会漏。
func TestParseCampaignsCollectsAllClaimable(t *testing.T) {
	raw := []byte(`{"campaigns":[` +
		campaignJSON(ActionClaimBenefit, ClaimStatusClaimable, "id-A", 100, 100, true) + `,` +
		campaignJSON(ActionClaimBenefit, ClaimStatusClaimable, "id-B", 200, 50, true) + `,` +
		campaignJSON(ActionClaimBenefit, ClaimStatusClaimed, "id-C", 300, 100, true) + `]}`)
	st := parseCampaigns(raw)
	if len(st.CampaignIDs) != 2 {
		t.Fatalf("应收集 2 个可领 id，实际 %v", st.CampaignIDs)
	}
	if st.CampaignIDs[0] != "id-A" || st.CampaignIDs[1] != "id-B" {
		t.Errorf("顺序应保持上游序: %v", st.CampaignIDs)
	}
	if st.CampaignID != "id-A" {
		t.Errorf("CampaignID 应取第一个可领: %q", st.CampaignID)
	}
}

// TestClaimAllForClaimsEveryCampaign 逐个领取全部可领活动，累计积分。
func TestClaimAllForClaimsEveryCampaign(t *testing.T) {
	var claimed int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claimed++
		io.WriteString(w, `{"benefit":{"amount":100}}`)
	}))
	defer srv.Close()
	old := realmConfigs["cn"]
	realmConfigs["cn"] = RealmConfig{OpenAPI: srv.URL, Gateway: srv.URL, Website: "https://w", ClientID: "c"}
	defer func() { realmConfigs["cn"] = old }()

	st := &CheckinStatus{Active: true, CampaignIDs: []string{"c1", "c2", "c3"}}
	batch, err := ClaimAllFor(context.Background(), srv.Client(),
		Credential{UID: "u", AccessToken: "t", Realm: "cn"}, st)
	if err != nil {
		t.Fatalf("ClaimAllFor: %v", err)
	}
	if batch.Total != 3 || batch.Claimed != 3 {
		t.Errorf("应领 3 个: total=%d claimed=%d", batch.Total, batch.Claimed)
	}
	if batch.Credit != 300 {
		t.Errorf("累计积分应 300: %v", batch.Credit)
	}
	if claimed != 3 {
		t.Errorf("应打 3 次 claim: %d", claimed)
	}
}

// TestClaimAllForPartialSuccess 部分失败仍算成功（能领的领到）。
func TestClaimAllForPartialSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/c1/claim") {
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"errorCode":"X"}`)
			return
		}
		io.WriteString(w, `{"benefit":{"amount":100}}`)
	}))
	defer srv.Close()
	old := realmConfigs["cn"]
	realmConfigs["cn"] = RealmConfig{OpenAPI: srv.URL, Gateway: srv.URL, Website: "https://w", ClientID: "c"}
	defer func() { realmConfigs["cn"] = old }()

	st := &CheckinStatus{Active: true, CampaignIDs: []string{"c1", "c2"}}
	batch, err := ClaimAllFor(context.Background(), srv.Client(),
		Credential{UID: "u", AccessToken: "t", Realm: "cn"}, st)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !batch.OK() {
		t.Error("一个领到就应 OK（部分成功算成功）")
	}
	if batch.Claimed != 1 {
		t.Errorf("应领到 1 个: %d", batch.Claimed)
	}
	if batch.FirstErr == nil {
		t.Error("应记录第一个失败")
	}
}
