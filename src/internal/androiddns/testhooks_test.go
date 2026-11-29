// testhooks_test.go 生产代码的**测试可见入口**。
//
// 单独一个 _test.go 文件，而不是散落在 dns.go 里：
// 这些符号只在测试构建中出现，生产二进制里不存在 —— 既避免污染生产 API，
// 也不给"被别处误用"留机会（同包内 _test.go 可见性足够测试使用）。
//
// ★ 最重要的一条纪律（踩坑记录，别删）：
//
//	测试必须驱动**生产的那一个函数**（resolverDial / Install 里挂的那个），
//	绝不能另写一份"看起来一样"的复制品来断言。
//
//	本文件第一版的 testResolver.dialServers 自己调 loadServers()，看着与
//	生产闭包一致，实际上绕开了生产代码的解引用点。反向注入验证时暴露了后果：
//	把生产的 `dialFirstReachable(ctx, loadServers())` 改回启动快照，
//	测试**依然是绿的** —— 它测的是复制品，不是产品代码。
//
//	现在的 probeDial 直接调 resolverDial()，与 Install 挂进 net.DefaultResolver
//	的是同一个函数。生产改坏，测试必红。
package androiddns

import (
	"context"
	"errors"
	"net"
	"os"
)

// errProbeFail probe 模式的固定错误（模拟"该服务器不可达"）。
var errProbeFail = errors.New("probe: unreachable")

// withTestGetprop 注入固定映射的 getprop。
func withTestGetprop(m map[string]string) func() {
	return withTestGetpropFunc(func(k string) string { return m[k] })
}

// withTestGetpropFunc 注入 getprop 实现，返回还原函数。
func withTestGetpropFunc(f func(string) string) func() {
	prev := getpropFunc
	getpropFunc = f
	return func() { getpropFunc = prev }
}

// probeDial 驱动**生产 resolverDial**，记录它依次尝试过的服务器。
//
// 用 probeHook 把"真实 UDP 建连"替换为记录动作 + 返回不可达，
// 于是所有候选都会被走一遍，seen 即为完整候选列表 —— 不发任何真实网络包。
func probeDial() []string {
	var seen []string
	prev := probeHook
	probeHook = func(server string) error {
		seen = append(seen, server)
		return errProbeFail
	}
	defer func() { probeHook = prev }()

	_, _ = resolverDial(context.Background(), "udp", "127.0.0.1:53")
	return seen
}

// probeDialFirstReachable 同 probeDial，但直接指定列表（不走全局状态）。
//
// 用于测"公共 DNS 兜底"这类与全局列表无关的契约。
func probeDialFirstReachable(list []string) []string {
	var seen []string
	prev := probeHook
	probeHook = func(server string) error {
		seen = append(seen, server)
		return errProbeFail
	}
	defer func() { probeHook = prev }()

	_, _ = dialFirstReachable(context.Background(), list)
	return seen
}

// swapServersForTest 直接替换全局列表（模拟后台刷新或宿主注入变化）。
func swapServersForTest(list []string) {
	if len(list) == 0 {
		servers.Store([]string(nil))
		return
	}
	servers.Store(append([]string(nil), list...))
}

// loadServersForTest 读全局列表（并发安全测试用）。
func loadServersForTest() []string { return loadServers() }

// ── 环境变量读写（测试用）──────────────────────────────────────────────
//
// 为什么包一层而不是直接 os.Setenv：android_runtime_test.go 需要在用例间
// 精确置位/清除多个环境变量并还原，这里集中提供，避免每个用例各写一遍。

func lookupEnv(k string) (string, bool) { return os.LookupEnv(k) }
func setEnv(k, v string)                 { _ = os.Setenv(k, v) }
func unsetEnv(k string)                  { _ = os.Unsetenv(k) }

// ── net.DefaultResolver 读写（测试用）─────────────────────────────────

func netDefaultResolver() *net.Resolver { return net.DefaultResolver }
func setNetDefaultResolver(r *net.Resolver) {
	net.DefaultResolver = r
}
