// android_runtime_test.go 运行期 Android 探测的回归锚点（2.20）。
//
// ── 这个文件存在的理由（血泪教训，改之前先读）────────────────────────────
//
// 2.19 及以前，androiddns.Install() 首行是：
//
//	if runtime.GOOS != "android" { return }
//
// runtime.GOOS 是**编译期常量**，回答"编译目标平台"，不是"现在跑在哪"。
// 本项目的网关二进制以 GOOS=linux 交叉编译（Android 内核即 Linux），于是把它
// 装到 Android 上跑时 runtime.GOOS 返回 "linux"，Install() 每次都从第一行 return
// ——**整个 DNS 修复从未生效过一次**，真机上表现为余额刷新失败、
// `lookup www.codebuddy.cn on [::1]:53: connection refused`。
//
// ★ 为什么当时测试全绿却漏掉了它：
//
//	旧测试 TestInstallIsNoopOnNonAndroid 断言"非 Android 平台不替换默认解析器"，
//	而 go test 跑在 linux 上 → 它**正好在确认那个 bug 的行为**。测试与缺陷同向，
//	于是永远是绿的。这是"测试写成了对现状的描述，而不是对契约的断言"的经典翻车。
//
// 现在的契约是：**判据必须是运行期可观测的 Android 特征**，而不是编译期标签。
// 下面每条用例都对着这个契约，而不是对着某个具体实现。
package androiddns

import (
	"strings"
	"testing"
)

// clearAndroidEnv 清掉所有可能让 isAndroidRuntime 命中的环境变量，返回还原函数。
//
// 必须清干净的 4 个来源（与 isAndroidRuntime 的判据一一对应）：
// WB2A_DNS_SERVERS / TMPDIR / HOME / PATH —— 否则 CI 环境里恰好设了某个值
// 就会让"预期 false"的用例假绿。
func clearAndroidEnv(t *testing.T) func() {
	t.Helper()
	keys := []string{EnvKey, "TMPDIR", "HOME", "PATH"}
	saved := map[string]string{}
	present := map[string]bool{}
	for _, k := range keys {
		v, ok := lookupEnv(k)
		saved[k], present[k] = v, ok
		unsetEnv(k)
	}
	return func() {
		for _, k := range keys {
			if present[k] {
				setEnv(k, saved[k])
			} else {
				unsetEnv(k)
			}
		}
	}
}

// TestIsAndroidRuntimeFalseOnPlainLinux 无任何 Android 特征时不得认定 Android。
//
// 这是"不帮倒忙"的底线：Docker/服务器上 resolv.conf 是正常的，
// 无条件替换 net.DefaultResolver 会把本来没问题的环境改坏。
func TestIsAndroidRuntimeFalseOnPlainLinux(t *testing.T) {
	restore := clearAndroidEnv(t)
	defer restore()
	// 探针也置为"不存在"，隔离掉跑测试的机器上恰好有 /system/bin/getprop 的可能。
	prev := androidFSProbe
	androidFSProbe = func(string) bool { return false }
	defer func() { androidFSProbe = prev }()

	if isAndroidRuntime() {
		t.Fatal("纯 Linux 环境（无 Android 特征）不应被判定为 Android")
	}
}

// TestIsAndroidRuntimeTrueOnHostDNSInjection 宿主注入 WB2A_DNS_SERVERS → 认定 Android。
//
// 这是最强信号，也是本包服务的**目标场景本体**：宿主能拿到系统 DNS 才会注入。
// ★ 这条用例在旧实现下必红（旧实现只看 runtime.GOOS，与注入无关）——
// 它就是"2.20 修了什么"的直接证据。
func TestIsAndroidRuntimeTrueOnHostDNSInjection(t *testing.T) {
	restore := clearAndroidEnv(t)
	defer restore()
	setEnv(EnvKey, "192.168.1.1:53")

	if !isAndroidRuntime() {
		t.Fatal("宿主已注入 WB2A_DNS_SERVERS，应认定 Android（宿主明确意图声明）")
	}
}

// TestIsAndroidRuntimeTrueOnAppPrivateDirs TMPDIR / HOME 落在 app 私有目录 → 认定 Android。
//
// 为什么信这两个变量：GatewayService 对 TMPDIR/HOME 是**无条件**注入
// （env.put("TMPDIR", getCacheDir())），不像 PATH 那样带"为空才设"的条件。
// 覆盖两种数据根形态：/data/data/<pkg>（常规）与 /data/user/<uid>/<pkg>（多用户）。
func TestIsAndroidRuntimeTrueOnAppPrivateDirs(t *testing.T) {
	cases := []struct {
		name, value string
	}{
		{"TMPDIR 常规形态", "/data/data/com.wb2hub.app/cache"},
		{"TMPDIR 多用户形态", "/data/user/0/com.wb2hub.app/cache"},
		{"HOME 常规形态", "/data/data/com.wb2hub.app/files"},
		{"HOME 多用户形态", "/data/user/10/com.example.other/files"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, key := range []string{"TMPDIR", "HOME"} {
				restore := clearAndroidEnv(t)
				setEnv(key, tc.value)
				got := isAndroidRuntime()
				restore()
				if !got {
					t.Fatalf("%s=%q 应认定 Android", key, tc.value)
				}
			}
		})
	}
}

// TestIsAndroidRuntimeTrueOnSystemBinPath PATH 含 /system/bin → 认定 Android。
//
// 宿主注入的是 /system/bin:/vendor/bin:/system/xbin，Android 专属路径集。
// 注意该注入带"PATH 为空才设"的条件，所以这条是**加分项**而非唯一判据 ——
// 用例只断言"含 /system/bin 即认定"，不依赖它一定被注入。
func TestIsAndroidRuntimeTrueOnSystemBinPath(t *testing.T) {
	restore := clearAndroidEnv(t)
	defer restore()
	setEnv("PATH", "/system/bin:/vendor/bin:/system/xbin")

	if !isAndroidRuntime() {
		t.Fatal("PATH 含 /system/bin 应认定 Android")
	}
}

// TestIsAndroidRuntimeTrueOnGetpropProbe getprop 探针命中 → 认定 Android。
//
// 覆盖"宿主没注入任何环境变量、但确实是 Android"的场景（例如被别的宿主集成
// 而没补 DNS）。这条保证 DNS 修复不会因为缺少宿主配合而彻底失效。
func TestIsAndroidRuntimeTrueOnGetpropProbe(t *testing.T) {
	restore := clearAndroidEnv(t)
	defer restore()
	prev := androidFSProbe
	androidFSProbe = func(p string) bool { return p == "/system/bin/getprop" }
	defer func() { androidFSProbe = prev }()

	if !isAndroidRuntime() {
		t.Fatal("/system/bin/getprop 存在应认定 Android")
	}
}

// TestIsAndroidAppDirEdgeCases 目录判据的边界：空串、近似前缀、大小写。
//
// 空串必须恒 false —— 未注入时 os.Getenv 返回 ""，若判据写成 HasPrefix(p,"")
// 恒真，整台机器都会被误判成 Android。
func TestIsAndroidAppDirEdgeCases(t *testing.T) {
	yes := []string{
		"/data/data/com.a/cache",
		"/data/user/0/com.a/cache",
		"/data/data/",
	}
	no := []string{
		"",
		"/tmp",
		"/data",             // 前缀不完整
		"/data/other/x",     // 不是 app 数据根
		"/tmp/data/data/x",  // 前缀不在开头
		"/DATA/DATA/com/x",  // 大小写敏感（Android 路径恒小写）
	}
	for _, p := range yes {
		if !isAndroidAppDir(p) {
			t.Errorf("isAndroidAppDir(%q) = false，应为 true", p)
		}
	}
	for _, p := range no {
		if isAndroidAppDir(p) {
			t.Errorf("isAndroidAppDir(%q) = true，应为 false", p)
		}
	}
}

// TestInstallActivatesOnInjectedDNSWithoutAndroidGOOS 核心回归：**非 android 编译**下
//
//	只要环境像 Android，Install 就必须真的替换解析器。
//
// 这是 2.20 的**主锚点**：它同时锁定"判据是运行期的"与"替换确实发生"两件事。
// 旧实现（runtime.GOOS 门禁）下此用例必红 —— 无论跑测试的机器是什么系统，
// 因为 os.Getenv 注入的 EnvKey 在旧实现里根本不被看。
//
// 注意：本用例会**真的改写 net.DefaultResolver**，所以必须还原，
// 否则后续用例（以及同包其他测试）会用到被替换的解析器。
func TestInstallActivatesOnInjectedDNSWithoutAndroidGOOS(t *testing.T) {
	restoreEnv := clearAndroidEnv(t)
	defer restoreEnv()
	setEnv(EnvKey, "223.5.5.5:53,119.29.29.29:53")

	before := netDefaultResolver()

	Install()

	after := netDefaultResolver()
	if after == before {
		t.Fatal("宿主已注入 DNS，Install() 必须替换 net.DefaultResolver —— " +
			"未替换说明门禁仍是编译期判据（GOOS=linux 的构建在 Android 上永远不会生效）")
	}
	// 还原，避免污染同包其他用例。
	setNetDefaultResolver(before)
}

// TestInstallKeepsResolverOnPlainLinux 反向：纯 Linux 上 Install 不得替换解析器。
//
// 与 TestInstallActivatesOnInjectedDNSWithoutAndroidGOOS 构成一对，
// 同时锁定"该生效时生效"与"不该动时不动"。
func TestInstallKeepsResolverOnPlainLinux(t *testing.T) {
	restoreEnv := clearAndroidEnv(t)
	defer restoreEnv()
	prev := androidFSProbe
	androidFSProbe = func(string) bool { return false }
	defer func() { androidFSProbe = prev }()

	before := netDefaultResolver()
	Install()
	if netDefaultResolver() != before {
		t.Fatal("纯 Linux（无 Android 特征）不应替换默认解析器 —— " +
			"无条件替换会把 Docker/服务器上本来正常的 DNS 改坏")
	}
}

// TestResolveServersPrefersSystemPropsOnAndroid resolveServers 的 getprop 兜底
// 在 Android 环境下必须可达（2.20 第二处 GOOS 门禁的回归）。
//
// 旧实现在这里也有 runtime.GOOS 判断：即使 Install 的门禁修好了，
// 宿主没注入 DNS 时也读不到系统真实 DNS，只能退化到公共 DNS。
func TestResolveServersPrefersSystemPropsOnAndroid(t *testing.T) {
	restoreEnv := clearAndroidEnv(t)
	defer restoreEnv()
	// 不注入 EnvKey：走"读 getprop"分支（正是被旧门禁挡掉的那条）。
	setEnv("TMPDIR", "/data/data/com.wb2hub.app/cache")

	restoreGetprop := withTestGetprop(map[string]string{
		"net.dns1": "192.168.1.1",
		"net.dns2": "192.168.1.2",
	})
	defer restoreGetprop()

	got := resolveServers()
	if len(got) != 2 || got[0] != "192.168.1.1:53" || got[1] != "192.168.1.2:53" {
		t.Fatalf("Android 环境下应读到系统属性 DNS，实际 %v —— "+
			"若为公共 DNS 列表，说明 getprop 分支被平台门禁挡掉了", got)
	}
}

// TestResolveServersFallsBackOnPlainLinux 反向：纯 Linux 不读 getprop，直接公共 DNS。
func TestResolveServersFallsBackOnPlainLinux(t *testing.T) {
	restoreEnv := clearAndroidEnv(t)
	defer restoreEnv()
	prev := androidFSProbe
	androidFSProbe = func(string) bool { return false }
	defer func() { androidFSProbe = prev }()

	// 即使 getprop 能返回东西，非 Android 也不该采信（避免 Docker 里 fork 无谓进程）。
	restoreGetprop := withTestGetprop(map[string]string{"net.dns1": "10.0.0.1"})
	defer restoreGetprop()

	got := resolveServers()
	for _, s := range got {
		if strings.HasPrefix(s, "10.0.0.1") {
			t.Fatalf("纯 Linux 不应采信 getprop 结果，实际 %v", got)
		}
	}
}
