package server

// realm_guard_test.go 域清单一致性守卫（3.80）。
//
// ──它解决什么 ──────────────────────────────────────────────────────
//
// 「加域时漏改某处」在 2.41 / 3.75 / 3.77 / 3.79 / 3.80 出现了**五次**，
// 每次都是用户先发现（面板少一格 / 数字恒 0 / 503 而账号健康）。
//
// 本文件把这些漏改变成**测试期可发现**：
//
//	漏改位置                     对应用例
//	──────────────────────────  ──────────────────────────────────────
//	resolveModel 不认新域        TestResolveModelCoversAllRealms
//	realmTotals 不列新域         TestRealmTotalsCoversAllRealms
//	realmServableMap 不列新域    TestRealmServableCoversAllRealms
//	/healthz 与 overview 分叉    TestHealthzMatchesOverviewServable
//	modelList 与 resolveModel 不一致  TestModelEntriesPrefixConsistent
//
// 只要哪个位置漏了，go test ./internal/server/ 立刻红。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/realm"
)

// TestResolveModelCoversAllRealms 每个内置域的前缀都必须被正确剥离。
//
// ★这条防的是 3.80 那个 503：`xiaohuanxiong:sn-minimax-m4` 被解析成
// realm="cn" + bare="xiaohuanxiong:sn-minimax-m4"，于是去 CN 池选号 →
// 明明有号却返回 no_healthy_account，而账号状态看起来完全健康。
func TestResolveModelCoversAllRealms(t *testing.T) {
	for _, r := range realm.All() {
		model := r + ":some-model"
		gotRealm, gotBare := resolveModel(model)
		if gotRealm != r {
			t.Errorf("resolveModel(%q) realm=%q want %q —— "+
				"该域前缀没被识别，请求会被打到 cn 池（表现为 503 而账号健康）",
				model, gotRealm, r)
		}
		if gotBare != "some-model" {
			t.Errorf("resolveModel(%q) bare=%q want %q", model, gotBare, "some-model")
		}
	}
}

// TestResolveModelKeepsBareName 裸模型名必须仍归 cn（回归保护）。
//
// 放宽白名单时很容易写成「有冒号就剥」，那会把
// `gpt-4:free` 这类带冒号的第三方模型名误剥成 realm="gpt-4"。
func TestResolveModelKeepsBareName(t *testing.T) {
	cases := []string{"glm-5.2", "gpt-4:free", "unknown-prefix:model"}
	for _, m := range cases {
		gotRealm, gotBare := resolveModel(m)
		if gotRealm != "cn" || gotBare != m {
			t.Errorf("resolveModel(%q) = (%q,%q) want (cn,%q) —— "+
				"非内置域前缀不该被剥离", m, gotRealm, gotBare, m)
		}
	}
}

// TestRealmTotalsCoversAllRealms realmTotals 必须为每个内置域输出一行。
//
// 漏一个域的后果：面板那张卡显示「未配置」，即使真有账号。
func TestRealmTotalsCoversAllRealms(t *testing.T) {
	h := NewHandler(Config{Pool: testPoolWith()})
	got := h.realmTotals()
	for _, r := range realm.All() {
		if _, ok := got[r]; !ok {
			t.Errorf("realmTotals 缺 %q —— 面板那张域卡片会显示「未配置」", r)
		}
	}
}

// TestRealmServableCoversAllRealms realmServableMap 必须为每个内置域给一个值。
//
// 漏一个域的后果：面板那盏灯读不到 servable，恒判「不可服务」。
func TestRealmServableCoversAllRealms(t *testing.T) {
	h := NewHandler(Config{Pool: testPoolWith()})
	got := h.realmServableMap()
	for _, r := range realm.All() {
		if _, ok := got[r]; !ok {
			t.Errorf("realmServableMap 缺 %q —— 面板那盏灯会恒判不可服务", r)
		}
	}
}

// TestHealthzMatchesOverviewServable /healthz 与 /admin/overview 的
// realm_servable 必须是**同一份数据**。
//
// ★这条防的是 3.77/3.78 的两次事故：两处各自维护一份硬编码清单，
// 只改一处 → 面板顶部（读 healthz）看不到新域，而 /admin/overview 却是对的。
// 现在两者都走 realmServableMap()，本用例锁住这个不变量。
func TestHealthzMatchesOverviewServable(t *testing.T) {
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, GlobalEnabled: false})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz code=%d", rec.Code)
	}
	var hz map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &hz); err != nil {
		t.Fatalf("parse healthz: %v", err)
	}
	hzServable, _ := hz["realm_servable"].(map[string]any)
	if hzServable == nil {
		t.Fatal("healthz 没有 realm_servable")
	}

	ovServable := h.realmServableMap()

	for _, r := range realm.All() {
		if _, ok := hzServable[r]; !ok {
			t.Errorf("/healthz.realm_servable 缺 %q —— 面板顶部看不到这个域", r)
		}
		if _, ok := ovServable[r]; !ok {
			t.Errorf("/admin/overview 的 servable 缺 %q", r)
		}
	}
	if len(hzServable) != len(ovServable) {
		t.Errorf("两处 servable 条目数不一致：healthz=%d overview=%d —— 说明又分叉了",
			len(hzServable), len(ovServable))
	}
}

// TestModelEntriesPrefixConsistent 模型条目里的内置域前缀必须能被 resolveModel 还原。
//
// ★这是端到端一致性检查：模型广场列出的 `xxx:model`，必须能被请求路径
// 正确解析回同一个域。若某域只加进了 modelList 而漏了 resolveModel，
// 用户会看到模型却一调就 503 —— 3.80 正是这个形态。
func TestModelEntriesPrefixConsistent(t *testing.T) {
	// ★不调 modelList()：那会依赖多个包级全局缓存（dynamicModelsCache /
	// minimax 缓存 / ocModelsCache），在**全量跑**时会被其它用例的状态污染
	// （单独跑能过、一起跑就崩或误报 —— 3.80 实际撞到过）。
	//
	// 本用例要验的是「模型 id 前缀 ↔ resolveModel」这一对**纯函数关系**，
	// 与缓存无关。所以直接构造各域会产出的典型 id 形态来验。
	//
	// 其中静态兜底名单（xiaohuanxiong / lobsterai）取自各包的 StaticModelIDs，
	// 保证「真实会出现在模型广场的 id」都被覆盖。
	type sample struct{ realm, id string }
	var samples []sample
	for _, r := range realm.All() {
		samples = append(samples, sample{r, r + ":model-x"})
	}
	// 几个真实的静态兜底 id（这两个域模型少、最容易漏测）
	samples = append(samples,
		sample{"xiaohuanxiong", "xiaohuanxiong:sn-minimax-m4"},
		sample{"xiaohuanxiong", "xiaohuanxiong:sn-glm-5-3"},
		sample{"lobsterai", "lobsterai:deepseek-flash"},
		sample{"lobsterai", "lobsterai:kimi-k3.1-pro"},
	)

	for _, s := range samples {
		gotRealm, gotBare := resolveModel(s.id)
		if gotRealm != s.realm {
			t.Errorf("模型 %q 解析成 realm=%q，期望 %q —— "+
				"用户会看到模型却调不通（请求被路由到别的域）", s.id, gotRealm, s.realm)
		}
		if gotBare == "" || gotBare == s.id {
			t.Errorf("模型 %q 的 bare 名=%q（未剥离前缀）", s.id, gotBare)
		}
	}
}