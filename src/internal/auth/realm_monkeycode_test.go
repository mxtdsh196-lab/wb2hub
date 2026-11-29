package auth

// realm_monkeycode_test.go MonkeyCode 双站点的 realm 归属。
//
// 锚点：同一平台的两个站（.com / .net）是**两个域** —— 模型清单、余额单位、
// 额度政策都不同。归属站错不会报错，只会静默选错号；而 "monkeycode-intl:"
// 前缀的模型会因该域一个号都没有而恒定 503「无可用账户」。
// 这个文件就是堵这条失效链的。

import "testing"

const (
	mcSegCN   = `{"base":"https://monkeycode-ai.com","cookie":"monkeycode_ai_session=a"}`
	mcSegIntl = `{"base":"https://monkeycode-ai.net","cookie":"monkeycode_ai_session=b"}`
)

// TestRepairMonkeycodeRealmByBase 存量账号按凭据里的 base 纠正到正确站点。
//
// 判据必须是 base（导入时实际请求的站点，事实值），不是 realm 字符串（推断结论）。
// 历史上两个号都在拆域前导入，realm 一律是 "monkeycode"，于是国际站的号留在
// 国内域里。
func TestRepairMonkeycodeRealmByBase(t *testing.T) {
	cases := []struct{ name, seg, realm, want string }{
		{"intl 站被写进国内域", mcSegIntl, "monkeycode", "monkeycode-intl"},
		{"国内站被写进国际域", mcSegCN, "monkeycode-intl", "monkeycode"},
		{"realm 为空", mcSegIntl, "", "monkeycode-intl"},
	}
	for _, c := range cases {
		a := &Auth{UID: "mc-" + c.name, realm: c.realm}
		a.SetMonkeycodeRaw([]byte(c.seg))
		if !a.RepairMonkeycodeRealm() {
			t.Fatalf("%s：应当判定需要修复", c.name)
		}
		if got := a.RealmStored(); got != c.want {
			t.Errorf("%s：修复后 realm=%q，want %q", c.name, got, c.want)
		}
		if a.RepairMonkeycodeRealm() {
			t.Errorf("%s：已正确时不应再报告修复（幂等）", c.name)
		}
	}
}

// TestRepairMonkeycodeRealmNoSegment 无 monkeycode 段时绝不能改 realm。
//
// 反向保护：修复函数若不加“有没有段”的前置判断，就会把普通 CN 账号改成
// monkeycode，等于把整池账号打乱。
func TestRepairMonkeycodeRealmNoSegment(t *testing.T) {
	a := &Auth{UID: "cn-1", realm: "cn"}
	if a.RepairMonkeycodeRealm() {
		t.Fatal("无 monkeycode 段却报告修复：会误改其它域的账号")
	}
	if got := a.RealmStored(); got != "cn" {
		t.Fatalf("realm 被改成了 %q，应当保持 cn", got)
	}
}

// TestRealmMonkeycodeIntlNotDowngraded 国际站的号必须真的判成 intl 域。
func TestRealmMonkeycodeIntlNotDowngraded(t *testing.T) {
	raw := []byte(`{"auth":{"realm":"monkeycode-intl"},"account":{"uid":"mc-x"},"monkeycode":` + mcSegIntl + `}`)
	a, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := a.Realm(); got != "monkeycode-intl" {
		t.Fatalf("Realm()=%q want monkeycode-intl（被降级会让国际模型打到空域）", got)
	}
}
