package androiddns

import (
	"testing"
)

// TestParseServersAppendsPort 裸 IP 必须补上 :53，否则 UDP dial 会失败。
func TestParseServersAppendsPort(t *testing.T) {
	got := parseServers("192.168.1.1, 8.8.8.8")
	if len(got) != 2 || got[0] != "192.168.1.1:53" || got[1] != "8.8.8.8:53" {
		t.Fatalf("补端口失败: %v", got)
	}
}

// TestParseServersDropsLoopback 回环地址必须剔除。
//
// 这是本包存在的理由：Android 上没有进程在回环 53 端口提供 DNS，把 ::1 / 127.0.0.1
// 放进列表等于没修 —— 宿主或系统属性偶尔就会给出这种值，不能让它从后门溜回来。
func TestParseServersDropsLoopback(t *testing.T) {
	for _, raw := range []string{"::1", "[::1]:53", "127.0.0.1", "127.0.0.1:53"} {
		if got := parseServers(raw); len(got) != 0 {
			t.Fatalf("回环地址 %q 未被剔除: %v", raw, got)
		}
	}
	// 混合列表只保留合法项
	got := parseServers("::1,192.168.1.1,127.0.0.1:53")
	if len(got) != 1 || got[0] != "192.168.1.1:53" {
		t.Fatalf("混合列表过滤错误: %v", got)
	}
}

// TestParseServersEmpty 空输入返回空切片（调用方据此回落到兜底）。
func TestParseServersEmpty(t *testing.T) {
	for _, raw := range []string{"", " , , ", ","} {
		if got := parseServers(raw); len(got) != 0 {
			t.Fatalf("空输入 %q 应返回空，实际 %v", raw, got)
		}
	}
}

// ★ 此处原有一条 TestInstallIsNoopOnNonAndroid，2.20 已删除。
//
// 它断言"非 Android 平台不替换默认解析器"，用 `net.DefaultResolver != before` 判定，
// 而 go test 跑在 linux 上 —— 于是它**正好在确认那个 bug 的行为**（Install 因
// runtime.GOOS!="android" 直接 return，什么都不做），测试与缺陷同向、永远绿。
//
// 现有等价且正确的覆盖，见 android_runtime_test.go：
//   - TestInstallKeepsResolverOnPlainLinux —— "不该动时不动"（真正的非 Android）
//   - TestInstallActivatesOnInjectedDNSWithoutAndroidGOOS —— "该生效时生效"（主锚点）
//
// 不要再把"非 Android 什么都不做"写成无条件契约：判据是**运行期特征**，
// 不是编译目标平台。删掉本条的理由就写在这里，防止后人"看着像丢了覆盖"而加回来。
