// realm_codearts_test.go codearts 域可达性回归（历史缺陷防护）。
//
// 背景：realmLocked() 早期版本没有 codearts 分支，realm=codearts 的账号会被固定
// 降级成 "cn"。后果是**整个 CodeArts 能力静默失效**——model 前缀路由
// （codearts:xxx）、账号池分域计数、codearts 签到筛选（admin_codearts.go 的
// `st.Realm != "codearts"` 判断）全部收不到任何账号，且不报错。
//
// 这类缺陷的特征是"编译器与测试全绿但功能不可达"，因此用显式断言锁死：
// 任何后续改动若再让 Realm() 丢掉 codearts，这些用例立即变红。
package auth

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRealmCodeartsFromStoredField 持久化标识为 codearts 时必须原样返回。
func TestRealmCodeartsFromStoredField(t *testing.T) {
	a := &Auth{UID: "ca1", realm: "codearts"}
	if got := a.Realm(); got != "codearts" {
		t.Fatalf("Realm() = %q, want codearts (CodeArts 域将不可达)", got)
	}
	if got := a.RealmStored(); got != "codearts" {
		t.Errorf("RealmStored() = %q, want codearts", got)
	}
	if a.IsGlobal() {
		t.Error("IsGlobal() = true for a codearts account")
	}
}

// TestRealmCodeartsFromCredential codearts 凭证段存在且标识为空时，仍判 codearts。
func TestRealmCodeartsFromCredential(t *testing.T) {
	a := &Auth{UID: "ca2", codearts: []byte(`{"access_key_id":"AK","secret_access_key":"SK"}`)}
	if got := a.Realm(); got != "codearts" {
		t.Errorf("Realm() = %q, want codearts (凭证段即身份，不靠 domain 猜)", got)
	}
}

// TestRealmCodeartsSurvivesGlobalEscapeHatch 逃生门（纯 CN 锁定）不得改写 codearts。
//
// 逃生门语义是「不路由国际版」，而 codearts 是华为云域——把它一并降级成 cn
// 会让纯 CN 部署下的 CodeArts 账号被误当成 CN 账号去请求腾讯上游。
func TestRealmCodeartsSurvivesGlobalEscapeHatch(t *testing.T) {
	old := globalEnabled.Load()
	SetGlobalEnabled(false)
	defer SetGlobalEnabled(old)

	a := &Auth{UID: "ca3", realm: "codearts"}
	if got := a.Realm(); got != "codearts" {
		t.Errorf("Realm() = %q under escape hatch, want codearts", got)
	}
}

// TestRealmCodeartsWithHostileDomain codearts 标识优先于任何 domain 推断。
func TestRealmCodeartsWithHostileDomain(t *testing.T) {
	a := &Auth{UID: "ca4", realm: "codearts", Domain: "workbuddy.ai"}
	if got := a.Realm(); got != "codearts" {
		t.Errorf("Realm() = %q, want codearts (显式标识优先于 domain 推断)", got)
	}
}

// TestRealmCodeartsRoundTripThroughDisk codearts 标识经落盘/重载后保持。
//
// ★ 这里刻意不给 AccessToken：产品代码（codearts.SaveAuthFile 与所有
// realm=codearts 的写入路径）都不写该字段。旧版塞一个 "tok" 让它通过校验，
// 结果掩盖了"真实落盘文件读不回来"的缺陷（见文件末尾的长注释）。
func TestRealmCodeartsRoundTripThroughDisk(t *testing.T) {
	dir := t.TempDir()
	a := &Auth{
		UID: "ca5", realm: "codearts",
		codearts: []byte(`{"access_key_id":"AKID","secret_access_key":"SEC"}`),
	}
	a.FilePath = filepath.Join(dir, "workbuddy-codearts-ca5.json")
	if err := a.SaveAtomic(); err != nil {
		t.Fatalf("SaveAtomic: %v", err)
	}
	auths, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(auths) != 1 {
		t.Fatalf("LoadDir returned %d accounts, want 1", len(auths))
	}
	if got := auths[0].Realm(); got != "codearts" {
		t.Errorf("reloaded Realm() = %q, want codearts", got)
	}
}

// TestRealmCNGlobalUnaffected codearts 分支不得影响既有 cn/global 判定（零回归）。
func TestRealmCNGlobalUnaffected(t *testing.T) {
	old := globalEnabled.Load()
	SetGlobalEnabled(true)
	defer SetGlobalEnabled(old)

	cn := &Auth{UID: "n1"}
	if got := cn.Realm(); got != "cn" {
		t.Errorf("plain account Realm() = %q, want cn", got)
	}
	gl := &Auth{UID: "n2", realm: "global"}
	if got := gl.Realm(); got != "global" {
		t.Errorf("global account Realm() = %q, want global", got)
	}
	byDomain := &Auth{UID: "n3", Domain: "www.workbuddy.ai"}
	if got := byDomain.Realm(); got != "global" {
		t.Errorf("global-domain account Realm() = %q, want global", got)
	}
}

// TestRealmCodeartsWithCodeartsPrefixFile 池加载路径：workbuddy-codearts-*.json
// 必须能被 AuthFileGlob 匹配（否则文件根本不会被 LoadDir 读到）。
//
// 这里模拟产品代码的真实落盘形状（无 accessToken、realm 在 auth 段），
// 并额外断言 LoadDir 真的把它解析出来了 —— 只验 glob 匹配会漏掉
// "文件被匹配到但 Parse 拒绝 → 静默跳过"这一层。
func TestRealmCodeartsCredentialFileMatchesGlob(t *testing.T) {
	dir := t.TempDir()
	name := "workbuddy-codearts-1234abcd.json"
	body := `{"auth":{"realm":"codearts"},"account":{"uid":"ca6","nickname":"t"},
	          "codearts":{"access_key_id":"AKID1234","secret_access_key":"SEC"}}`
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := LoadAuthFiles(dir)
	if err != nil {
		t.Fatalf("LoadAuthFiles: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("LoadAuthFiles matched %d files, want 1 (glob %s)", len(files), AuthFileGlob)
	}
	auths, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(auths) != 1 {
		t.Fatalf("LoadDir 加载到 %d 个账号，want 1 —— 文件被 glob 匹配却被 Parse 静默丢弃", len(auths))
	}
	if got := auths[0].Realm(); got != "codearts" {
		t.Errorf("reloaded Realm() = %q, want codearts", got)
	}
}

// ── 2026-09-21 发现的真实缺陷：codearts 落盘文件加载不了 ──────────────────────
//
// ★ 这条测试为什么至关重要（踩坑记录，别删）：
//
// 本文件其余用例都是**手写 JSON** 来构造 codearts 账号，而手写时顺手补了
// "accessToken":"tok"。于是它们验证的是"我手写的文件能不能加载"——
// **不是**"产品代码写出的文件能不能加载"。两者恰好不等价：
//
//	codearts.SaveAuthFile() 写出的 JSON 是
//	  {"uid":..., "nickname":..., "realm":"codearts", "codearts":{...}}
//	**没有 accessToken**；而 Auth.Parse 对空 accessToken 无条件拒绝 →
//	LoadDir 静默跳过 → 华为码道账号**落盘了但池子永远收不到**。
//
// 真机表现：用户在登录向导里粘贴 AK/SK，界面提示"成功"，账号页却空空如也，
// 日志里连一条错误都没有（LoadDir 的跳过是静默的）。这就是"账户还没好"的根因。
//
// 所以这里**不再手写 JSON**，而是走真实链路：Parse → SaveAtomic →
// LoadDir，确保任何一环丢掉 codearts 账号都会立刻变红。
func TestCodeartsAuthFileFromSaveAtomicIsLoadable(t *testing.T) {
	dir := t.TempDir()

	a := &Auth{
		UID:      "codearts-akid1234",
		Nickname: "tester",
		realm:    "codearts",
		codearts: []byte(`{"access_key_id":"AKID1234","secret_access_key":"SEC"}`),
	}
	a.FilePath = filepath.Join(dir, "workbuddy-codearts-akid1234.json")
	if err := a.SaveAtomic(); err != nil {
		t.Fatalf("SaveAtomic: %v", err)
	}

	auths, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(auths) != 1 {
		t.Fatalf("LoadDir returned %d accounts, want 1 —— codearts 落盘文件被静默丢弃："+
			"user 在登录向导里粘贴 AK/SK 后会看到“成功”，但账号池收不到任何账号。", len(auths))
	}
	if got := auths[0].Realm(); got != "codearts" {
		t.Errorf("reloaded Realm() = %q, want codearts", got)
	}
}

// TestParseCodeartsWithoutAccessToken 无 accessToken 但带 codearts 段时必须解析成功。
//
// codearts 域**不使用 accessToken 语义**（认证靠 AK/SK + SDK-HMAC-SHA256 签名），
// 因此强迫该类账号携带一个假的 accessToken 本身就是错的契约。
// 非 codearts 账号仍必须强制 accessToken —— 见 TestParseRequiresAccessTokenForNonCodearts。
func TestParseCodeartsWithoutAccessToken(t *testing.T) {
	raw := []byte(`{
	  "uid": "codearts-abcd1234",
	  "nickname": "tester",
	  "realm": "codearts",
	  "codearts": {"access_key_id":"AKID","secret_access_key":"SEC"}
	}`)
	a, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse(codearts 段无 accessToken) = %v, want nil —— "+
			"codearts 账号不带 accessToken 是正常形态，不该被拒绝", err)
	}
	if got := a.Realm(); got != "codearts" {
		t.Errorf("Realm() = %q, want codearts", got)
	}
}

// TestParseRequiresAccessTokenForNonCodearts 防回归：豁免只针对 codearts 段。
//
// 去掉 accessToken 校验时最容易犯的错是"顺手把校验整个删了"，那会让 cn/global
// 的残缺凭证文件也被当成合法账号进池 —— 症状是莫名其妙的 401 和空 token 请求，
// 比原缺陷更难查。因此必须有一条测试钉死"非 codearts 仍然强制 accessToken"。
func TestParseRequiresAccessTokenForNonCodearts(t *testing.T) {
	raw := []byte(`{"uid":"plain1","realm":"cn"}`)
	if _, err := Parse(raw); err == nil {
		t.Fatal("Parse(无 accessToken 且无 codearts 段) = nil, want error —— " +
			"accessToken 豁免必须只针对 codearts 域，否则残缺的 cn/global 凭证会进池")
	}
}

// ── 2026-09-24 发现的真实缺陷：LoadDir 把无 realm 的 codearts 文件污染成 cn ──────

// TestBackfillRealmSkipsCodeartsAccounts BackfillRealm 必须豁免 codearts 账号。
//
// ★ 缺陷是怎样出现的（触发路径，别删）：
//
// BackfillRealm 的职责是"给 realm 为空的旧文件补标识"，推断依据是 domain。
// 但 codearts 域**不使用 domain 判定**——它的身份来自 codearts 凭证段
// （realmLocked 第一条分支）。于是对一条 realm 为空、domain 也为空的 codearts
// 文件，BackfillRealm 会算出 "cn" 并 SaveAtomic 落盘，把文件写成
// 「realm=cn + codearts 凭证段」的自相矛盾状态。
//
// 触发它不需要任何异常操作：手工导入一条不带 realm 的 codearts 条目
// （而手机端手工导入 AK/SK 是**唯一可行**的 CodeArts 接入方式，因为华为云门户
// 在移动浏览器上根本不渲染，见 admin_codearts.go 的注释），落盘后第一次
// LoadDir 就会把这个噪音值写进文件。且因为 BackfillRealm 只在 realm **为空**时
// 才动，写成 cn 之后它再也不会被自己纠正。
//
// 这是"能跑但脏"的缺陷：Realm() 因凭证段优先仍返回 codearts，所以功能上
// 看不出来；但文件内容与语义不符，任何按 realm 字段做直接判断的下游
// （运维脚本、导出/导入的 realm 复算）都会被带偏。
func TestBackfillRealmSkipsCodeartsAccounts(t *testing.T) {
	a := &Auth{
		UID:      "codearts-nobf",
		codearts: []byte(`{"access_key_id":"AKID","secret_access_key":"SEC"}`),
	}
	changed, r := a.BackfillRealm()
	if changed {
		t.Fatalf("BackfillRealm 不该改写 codearts 账号（realm 被写成 %q）——"+
			"codearts 的身份来自凭证段，按 domain 推断出的 cn 是噪音值", r)
	}
	if r != "codearts" {
		t.Errorf("返回的 realm = %q, want codearts", r)
	}
	if got := a.RealmStored(); got != "" {
		t.Fatalf("持久化标识被写成了 %q，应为空（无变更）", got)
	}
}

// TestLoadDirDoesNotPolluteCodeartsFileWithCN 端到端：手工导入的 codearts 文件
// 经 LoadDir 后，磁盘上的 realm 不得被写成 cn。
//
// 上一条测的是 BackfillRealm 的返回值，这一条测的是**文件实际内容**——
// 两者缺一不可：BackfillRealm 修好了但 LoadDir 若改用别的方式补 realm，
// 前者仍会绿而磁盘依旧被污染。
func TestLoadDirDoesNotPolluteCodeartsFileWithCN(t *testing.T) {
	dir := t.TempDir()
	// 模拟用户手工粘贴的条目：只有凭证段，auth.realm 缺省。
	body := `{"account":{"uid":"codearts-nobf2"},
	          "codearts":{"access_key_id":"AKID2","secret_access_key":"SEC2"}}`
	fp := filepath.Join(dir, "workbuddy-codearts-nobf2.json")
	if err := os.WriteFile(fp, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	auths, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(auths) != 1 {
		t.Fatalf("LoadDir 加载到 %d 个账号，want 1", len(auths))
	}
	if got := auths[0].Realm(); got != "codearts" {
		t.Fatalf("Realm() = %q, want codearts", got)
	}

	// 关键断言：文件内容里不能出现 realm=cn。
	after, err := os.ReadFile(fp)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(after), `"realm": "cn"`) ||
		strings.Contains(string(after), `"realm":"cn"`) {
		t.Fatalf("LoadDir 把 codearts 文件的 realm 污染成了 cn —— "+
			"codearts 身份来自凭证段，落盘 realm=cn 是自相矛盾且永不自愈：\n%s", after)
	}
	// 重新读回也必须仍是 codearts（污染若已发生，此处会因 realm 字段被覆盖而出问题）。
	again, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("二次 LoadDir: %v", err)
	}
	if len(again) != 1 || again[0].Realm() != "codearts" {
		t.Fatalf("二次加载后 realm = %v, want codearts", again)
	}
}

// TestBackfillRealmStillFillsNonCodearts 豁免不得扩大：普通账号仍要补标识。
//
// 修"codearts 被误补"最容易顺手把整个 backfill 关掉，那会让存量旧文件
// 永远缺 realm（Realm() 靠 domain 回落能跑，但 realm 字段的迁移语义就废了）。
// 故必须钉死普通账号的 backfill 行为不变。
func TestBackfillRealmStillFillsNonCodearts(t *testing.T) {
	cases := []struct {
		name   string
		domain string
		want   string
	}{
		{"国际版域名", "www.workbuddy.ai", "global"},
		{"国内版域名", "copilot.tencent.com", "cn"},
		{"无域名", "", "cn"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &Auth{UID: "plain-" + tc.name, Domain: tc.domain, AccessToken: "tok"}
			changed, r := a.BackfillRealm()
			if !changed {
				t.Fatalf("普通账号应被补标识（domain=%q）", tc.domain)
			}
			if r != tc.want || a.RealmStored() != tc.want {
				t.Fatalf("realm = %q / stored %q, want %q", r, a.RealmStored(), tc.want)
			}
		})
	}
}
