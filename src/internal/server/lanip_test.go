// lanip_test.go lanIPs 的宿主注入路径（2.90）。
//
// 背景：Android 对非系统应用屏蔽了底层网卡枚举，Go 的 net.Interfaces()
// 在 app 进程里拿不到网卡 → /admin/share/status 的 lan_ips 恒为 null →
// 面板「接入地址」卡永远空白。宿主 GatewayService 用 Android API 取到 IP
// 后经 WB2A_LAN_IP 注入，本文件锁定这条链路。
//
// ★★ 两条测试设计教训（都很硬，写下来以免重犯）
//
// 教训 1：**别用开发机自己的 IP 当 fixture**。
//   第一版用 "192.168.1.50" 注入，而开发机恰好就是 192.168.1.50。
//   「读注入值」和「枚举真实网卡」得到同样的结果 → 反向注入（把注入逻辑
//   删掉）测试依然全绿，完全没有区分力。
//   改用 RFC5737 的 TEST-NET-1（192.0.2.0/24）—— 这个网段永远不会出现在
//   真实网卡上，所以「结果里出现它」就只可能是注入生效。
//
// 教训 2：**别让单元测试碰 net.Interfaces()**。
//   实测该调用在本环境（aarch64 + proot + Android）会阻塞数分钟，
//   把整个 server 包拖到 600s 超时。
//   所以实现里把探测抽成 var localIPProbe，测试替换它；
//   测试永远不触达真实系统调用。
package server

import (
	"os"
	"testing"
)

// testIP 文档专用地址（RFC5737 TEST-NET-1），绝不可能出现在真实网卡上。
const testIP = "192.0.2.77"

// stubIface 替换网卡枚举，并返回一个「未被调用」的哨兵。
//
// 返回的 *bool 让调用方断言「注入生效时压根不该枚举」——
// 这条断言本身就是性能契约：已经知道答案还去调会阻塞的系统调用是 bug。
func stubIface(t *testing.T, ret []string) *bool {
	t.Helper()
	called := false
	old := localIPProbe
	localIPProbe = func() []string {
		called = true
		return ret
	}
	t.Cleanup(func() { localIPProbe = old })
	return &called
}

// TestLanIPsPrefersInjected 注入值必须生效且排第一。
func TestLanIPsPrefersInjected(t *testing.T) {
	stubIface(t, nil)
	t.Setenv(EnvLanIP, testIP)

	got := lanIPs()
	if len(got) == 0 {
		t.Fatal("lanIPs() 返回空，注入值未生效")
	}
	if got[0] != testIP {
		t.Fatalf("lanIPs()[0] = %q, want %q", got[0], testIP)
	}
}

// TestLanIPsInjectionSkipsEnumeration 注入有效时不得调用网卡枚举。
//
// 为什么不只是「性能优化」：net.Interfaces() 在本环境会阻塞数分钟。
// 若这里回退成「注入 + 枚举都做」，线上每次打开面板都可能卡住，
// 而测试如果只断言值相等就抓不到这个回归。
func TestLanIPsInjectionSkipsEnumeration(t *testing.T) {
	called := stubIface(t, []string{"10.0.0.9"})
	t.Setenv(EnvLanIP, testIP)

	got := lanIPs()
	if *called {
		t.Fatal("注入有效时仍调用了网卡枚举 —— net.Interfaces() 会阻塞数分钟，必须避免")
	}
	if len(got) != 1 || got[0] != testIP {
		t.Fatalf("lanIPs() = %v, want [%s]", got, testIP)
	}
}

// TestLanIPsFallsBackWhenNoInjection 没有注入时回落到枚举。
func TestLanIPsFallsBackWhenNoInjection(t *testing.T) {
	stubIface(t, []string{"10.0.0.9"})
	os.Unsetenv(EnvLanIP)

	got := lanIPs()
	if len(got) != 1 || got[0] != "10.0.0.9" {
		t.Fatalf("lanIPs() = %v, want [10.0.0.9]（应回落到枚举）", got)
	}
}

// TestLanIPsInvalidInjectionFallsBack 非法注入值不得进入结果，且要回落。
//
// 若返回垃圾字符串，面板会拼成 "垃圾:7863" 展示，比空着更糟 —— 用户会照着试。
func TestLanIPsInvalidInjectionFallsBack(t *testing.T) {
	for _, bad := range []string{"not-an-ip", "999.1.1.1", "::1", "1.2.3"} {
		stubIface(t, []string{"10.0.0.9"})
		t.Setenv(EnvLanIP, bad)

		got := lanIPs()
		for _, s := range got {
			if s == bad {
				t.Fatalf("注入 %q 时该值进入了结果：%v", bad, got)
			}
			if s == "" {
				t.Fatalf("注入 %q 时结果含空字符串：%v", bad, got)
			}
		}
		if len(got) == 0 || got[0] != "10.0.0.9" {
			t.Fatalf("注入 %q 后未回落到枚举：%v", bad, got)
		}
	}
}

// TestLanIPsNormalizesInjection 带空白的注入要归一化成干净 IP。
func TestLanIPsNormalizesInjection(t *testing.T) {
	stubIface(t, nil)
	t.Setenv(EnvLanIP, "  "+testIP+"  ")

	got := lanIPs()
	if len(got) == 0 || got[0] != testIP {
		t.Fatalf("lanIPs() = %v, want 首项为规范化后的 %q", got, testIP)
	}
}

// TestLanIPsInjectionBeatsEnumerationAtSameValue 注入优先于枚举。
//
// 这一条专门锁住「无视注入、永远枚举」这个回归 ——
// 那正是 2.89 的 bug 形态（在 Android app 进程里枚举恒为空）。
//
// 让枚举返回一个合法地址 B，注入一个不同的合法地址 A，
// 结果必须是 A。若实现退化成「忽略注入」，就会得到 B 而变红。
func TestLanIPsInjectionBeatsEnumerationAtSameValue(t *testing.T) {
	const enumIP = "10.0.0.9"
	stubIface(t, []string{enumIP})
	t.Setenv(EnvLanIP, testIP)

	got := lanIPs()
	if len(got) == 0 || got[0] != testIP {
		t.Fatalf("lanIPs() = %v, want 首项 %q（注入必须优先于枚举 %q）", got, testIP, enumIP)
	}
	for _, s := range got {
		if s == enumIP {
			t.Fatalf("lanIPs() = %v 含枚举值 %q —— 注入生效时不该再走枚举", got, enumIP)
		}
	}
}

// TestLanIPsTrimsWhitespaceOnlyInjection 纯空白视为「没注入」。
func TestLanIPsTrimsWhitespaceOnlyInjection(t *testing.T) {
	called := stubIface(t, []string{"10.0.0.9"})
	t.Setenv(EnvLanIP, "   ")

	got := lanIPs()
	if !*called {
		t.Fatal("纯空白注入应视为未注入并回落枚举")
	}
	if len(got) != 1 || got[0] != "10.0.0.9" {
		t.Fatalf("lanIPs() = %v, want [10.0.0.9]", got)
	}
}