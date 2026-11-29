package auth

// realm_qoder_test.go Qoder 双站点的 realm 归属（3.45 拆域）。
//
// 锚点：Qoder 国内站（qoder.com.cn / api 走 openapi.qoder.com.cn）与国际站
// （qoder.com / api1.qoder.sh）是**两个域**，COSY 签名域、模型清单、额度政策都不同。
// 拆域之后，归属站错会表现为：`qoder-intl:` 模型解析到空域 → 恒定 503「无可用账户」，
// 或者国际号被当国内号使（请求签名域不匹配 → 上游 4xx）。

import "testing"

const (
	qoderSegCN   = `{"access_token":"at-cn","refresh_token":"rt-cn","uid":"q-cn","realm":"cn"}`
	qoderSegIntl = `{"access_token":"at-intl","refresh_token":"rt-intl","uid":"q-intl","realm":"intl"}`
)

// TestRealmQoderSplitByCredential 凭据段里的站点决定域，压过 auth.realm 字符串。
//
// ★ 为什么必须是凭据优先：国内站的 domain 是 qoder.com.cn，按 .cn 后缀推断会得到
// cn；一旦 realm 落盘成 qoder（拆域前的旧值）或 cn，就再也不会按站点重新判定。
// 凭据里的 realm 是设备码登录时按实际站点写入的**事实值**。
func TestRealmQoderSplitByCredential(t *testing.T) {
	cases := []struct{ name, seg, realmWant string }{
		{"国际站 → qoder-intl", qoderSegIntl, "qoder-intl"},
		{"国内站 → qoder", qoderSegCN, "qoder"},
	}
	for _, c := range cases {
		// 故意把落盘 realm 写成拆域前的旧值 "qoder"，验证凭据优先。
		raw := []byte(`{"auth":{"realm":"qoder"},"account":{"uid":"q-1"},"qoder":` + c.seg + `}`)
		a, err := Parse(raw)
		if err != nil {
			t.Fatalf("%s：Parse: %v", c.name, err)
		}
		if got := a.Realm(); got != c.realmWant {
			t.Errorf("%s：Realm()=%q，want %q", c.name, got, c.realmWant)
		}
	}
}

// TestRepairQoderRealm 存量账号按凭据站点纠正，且幂等。
func TestRepairQoderRealm(t *testing.T) {
	a := &Auth{UID: "q-2", realm: "qoder"}
	a.SetQoderRaw([]byte(qoderSegIntl))
	if !a.RepairQoderRealm() {
		t.Fatal("凭据是 intl、realm 是 qoder：应判定需要修复")
	}
	if got := a.RealmStored(); got != "qoder-intl" {
		t.Fatalf("修复后 realm=%q，want qoder-intl", got)
	}
	if a.RepairQoderRealm() {
		t.Error("已正确时不应再报告修复（幂等）")
	}
}

// TestRepairQoderRealmNoSegment 无 qoder 段时不得改 realm（反向保护）。
func TestRepairQoderRealmNoSegment(t *testing.T) {
	a := &Auth{UID: "cn-1", realm: "cn"}
	if a.RepairQoderRealm() {
		t.Fatal("无 qoder 段却报告修复：会误改其它域的账号")
	}
	if got := a.RealmStored(); got != "cn" {
		t.Fatalf("realm 被改成了 %q，应当保持 cn", got)
	}
}
