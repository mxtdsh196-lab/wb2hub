// realm_trae_test.go Trae 域可达性 + 落盘读取回归（2.31）。
//
// 背景与 codearts（realm_codearts_test.go）同型：Trae 是第 4 个 realm，其身份
// 由「realm 标识」或「trae 凭据段」判定。这条链路上曾同时存在**四个**静默失效点，
// 每一个都会让「登录成功」的账号变得完全不可用（且不报错）：
//
//  1. realmLocked 无 trae 分支 → 账号被判成 cn；
//  2. SetRealmForLogin 不收 trae → 落盘 realm 为空；
//  3. BackfillRealm 不豁免 trae → 空 realm 被推断成 cn 并永久落盘；
//  4. Parse/SaveAtomic 不认 trae 段 → 凭据段读写双丢，重启后 TraeRaw()=nil。
//
// 因此这里既测内存判定，也测**真实落盘往返**（SaveAtomic → LoadDir），
// 防止"调用点写对了但序列化丢了"这类只在磁盘上才暴露的缺陷。
package auth

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// traeSeg 一个最小可用的 trae 凭据段。
func traeSeg() []byte {
	return []byte(`{"jwt":"JWT123","uid":"t1","machine_id":"m1","device_id":"d1"}`)
}

// TestRealmTraeFromStoredField 持久化标识为 trae 时必须原样返回。
func TestRealmTraeFromStoredField(t *testing.T) {
	a := &Auth{UID: "t1", realm: "trae"}
	if got := a.Realm(); got != "trae" {
		t.Fatalf("Realm() = %q, want trae（Trae 域将不可达）", got)
	}
	if got := a.RealmStored(); got != "trae" {
		t.Errorf("RealmStored() = %q, want trae", got)
	}
	if a.IsGlobal() {
		t.Error("IsGlobal() = true for a trae account")
	}
	if a.IsWorkBuddyRealm() {
		t.Error("IsWorkBuddyRealm() = true for a trae account（CN 任务会误打 WorkBuddy 上游）")
	}
}

// TestRealmTraeFromCredential trae 凭据段存在且标识为空时，仍判 trae。
func TestRealmTraeFromCredential(t *testing.T) {
	a := &Auth{UID: "t2", trae: traeSeg()}
	if got := a.Realm(); got != "trae" {
		t.Errorf("Realm() = %q, want trae（凭证段即身份，不靠 domain 猜）", got)
	}
}

// TestRealmTraeWithHostileDomain trae 判定优先于 cn 化的 domain（trae.cn）。
//
// trae 账号的 domain 是 "trae.cn" —— 若判定漏了 trae 分支，它会一路落到
// isGlobalDomain=false → cn，于是 Trae JWT 被当作 WorkBuddy token 使用。
func TestRealmTraeWithHostileDomain(t *testing.T) {
	a := &Auth{UID: "t3", trae: traeSeg(), Domain: "trae.cn"}
	if got := a.Realm(); got != "trae" {
		t.Errorf("Realm() = %q, want trae（带 trae 段即 trae，不被 trae.cn 带偏成 cn）", got)
	}
}

// TestRealmTraeSurvivesGlobalEscapeHatch 逃生门（纯 CN 锁定）不得改写 trae。
func TestRealmTraeSurvivesGlobalEscapeHatch(t *testing.T) {
	old := globalEnabled.Load()
	SetGlobalEnabled(false)
	defer SetGlobalEnabled(old)

	a := &Auth{UID: "t4", realm: "trae"}
	if got := a.Realm(); got != "trae" {
		t.Errorf("Realm() = %q under escape hatch, want trae", got)
	}
}

// TestSetRealmForLoginAcceptsTrae 这是被修的真实缺陷 #2：
// SetRealmForLogin 早期只收 cn/global，传 "trae" 被静默忽略。
func TestSetRealmForLoginAcceptsTrae(t *testing.T) {
	a := &Auth{UID: "t5"}
	a.SetRealmForLogin("trae")
	if got := a.RealmStored(); got != "trae" {
		t.Fatalf("SetRealmForLogin(\"trae\") 未生效：stored=%q —— "+
			"登录落盘的 trae 账号会 realm 为空，随后被 backfill 成 cn", got)
	}
}

// TestSetRealmForLoginStillRejectsGarbage 白名单扩容不得放开垃圾值。
func TestSetRealmForLoginStillRejectsGarbage(t *testing.T) {
	for _, bad := range []string{"codearts", "", "  ", "TRAE", "cn2"} {
		a := &Auth{UID: "t6"}
		a.SetRealmForLogin(bad)
		if got := a.RealmStored(); got != "" {
			t.Errorf("SetRealmForLogin(%q) 不该写入标识，却得到 %q", bad, got)
		}
	}
}

// TestBackfillRealmSkipsTrae BackfillRealm 必须豁免 trae 账号（被修的真实缺陷 #3）。
//
// 若不豁免：空 realm + domain=trae.cn 的 trae 文件会被写成 realm=cn 并**永久**
// 落盘（BackfillRealm 只在 realm 为空时动，写成 cn 后不再自愈），realmLocked
// 终判 cn，Trae 域静默失效。
func TestBackfillRealmSkipsTrae(t *testing.T) {
	a := &Auth{UID: "t7", Domain: "trae.cn", trae: traeSeg()}
	changed, r := a.BackfillRealm()
	if changed {
		t.Fatalf("BackfillRealm 不该改写 trae 账号（realm 被写成 %q）", r)
	}
	if r != "trae" {
		t.Errorf("返回 realm = %q, want trae", r)
	}
	if got := a.RealmStored(); got != "" {
		t.Errorf("持久化标识被写成 %q，应为空（无变更）", got)
	}
}

// TestParseTraeSegment 被修的真实缺陷 #4a：Parse 早期不解析 trae 段。
func TestParseTraeSegment(t *testing.T) {
	raw := []byte(`{
	  "auth": {"accessToken":"JWT123","refreshToken":"RT","realm":"trae","domain":"trae.cn"},
	  "account": {"uid":"t8","nickname":"字节号"},
	  "trae": {"jwt":"JWT123","uid":"t8","machine_id":"m1","device_id":"d1"}
	}`)
	a, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse(trae): %v", err)
	}
	if got := a.TraeRaw(); len(got) == 0 {
		t.Fatalf("TraeRaw() 为空 —— Parse 丢弃了 trae 段（重启后聊天必然 ErrSessionDead）")
	}
	if got := a.Realm(); got != "trae" {
		t.Errorf("Realm() = %q, want trae", got)
	}
}

// TestParseTraeSegmentFlat 扁平形手写导入同样要解析 trae 段。
func TestParseTraeSegmentFlat(t *testing.T) {
	raw := []byte(`{"uid":"t9","accessToken":"JWT123","realm":"trae","domain":"trae.cn",
	  "trae":{"jwt":"JWT123","uid":"t9","machine_id":"m1","device_id":"d1"}}`)
	a, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse(flat trae): %v", err)
	}
	if len(a.TraeRaw()) == 0 {
		t.Fatal("扁平形 trae 段未被解析")
	}
}

// TestTraeSaveAtomicRoundTrip 被修的真实缺陷 #4b：SaveAtomic 早期不写 trae 段。
//
// 走真实链路 SaveAtomic → LoadDir，确保任何一环丢掉 trae 段都立即变红 ——
// 这是"登录成功但重启后账号失效"的根因。
func TestTraeSaveAtomicRoundTrip(t *testing.T) {
	dir := t.TempDir()
	a := &Auth{
		UID:          "t10",
		Nickname:     "字节号",
		AccessToken:  "JWT123",
		RefreshToken: "RT",
		ExpiresAt:    9999999999,
		Domain:       "trae.cn",
		realm:        "trae",
		trae:         traeSeg(),
	}
	a.FilePath = filepath.Join(dir, "workbuddy-t10.json")
	if err := a.SaveAtomic(); err != nil {
		t.Fatalf("SaveAtomic: %v", err)
	}

	// 文件里必须真的有 trae 段。
	body, err := os.ReadFile(a.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"trae"`) {
		t.Fatalf("落盘文件缺少 trae 段 —— SaveAtomic 丢弃了凭据：\n%s", body)
	}

	auths, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(auths) != 1 {
		t.Fatalf("LoadDir 加载到 %d 个账号，want 1", len(auths))
	}
	b := auths[0]
	if got := b.Realm(); got != "trae" {
		t.Errorf("reloaded Realm() = %q, want trae", got)
	}
	if len(b.TraeRaw()) == 0 {
		t.Fatal("reloaded TraeRaw() 为空 —— trae 段落盘往返丢失（重启即失效）")
	}
}

// TestLoadDirDoesNotPolluteTraeFileWithCN 端到端：登录落盘的 trae 文件经 LoadDir
// 后，磁盘上的 realm 不得被写成 cn。
func TestLoadDirDoesNotPolluteTraeFileWithCN(t *testing.T) {
	dir := t.TempDir()
	// 模拟早期 SetRealmForLogin 不收 trae 时落盘出的形态：有 trae 段、realm 缺省。
	body := `{"auth":{"accessToken":"JWT123","domain":"trae.cn"},
	          "account":{"uid":"t11"},
	          "trae":{"jwt":"JWT123","uid":"t11","machine_id":"m","device_id":"d"}}`
	fp := filepath.Join(dir, "workbuddy-t11.json")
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
	if got := auths[0].Realm(); got != "trae" {
		t.Fatalf("Realm() = %q, want trae", got)
	}

	after, err := os.ReadFile(fp)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(after), `"realm": "cn"`) ||
		strings.Contains(string(after), `"realm":"cn"`) {
		t.Fatalf("LoadDir 把 trae 文件的 realm 污染成了 cn（永不自愈）：\n%s", after)
	}
}
