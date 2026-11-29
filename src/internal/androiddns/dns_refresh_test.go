// dns_refresh_test.go 「切网后 DNS 静默失效」的回归测试。
//
// 真机现象（用户截图，2026-09-22）：
//
//	保活失败：refresh token: Post "https://www.workbuddy.ai/v2/plugin/auth/token/refresh":
//	dial tcp: lookup www.workbuddy.ai on [::1]:53: read udp
//	10.21.200.185:60321->192.168.1.1:53: i/o timeout
//
// 而用户当时**用的是 5G**（截图状态栏），192.168.1.1 是家里的 WiFi 路由器。
// 10.21.200.185 是 5G 侧的本机地址 —— 拿 5G 的地址去问 WiFi 网段的 DNS，
// 跨网段必然超时，且永远重试不回来。
//
// 根因：DNS 服务器列表是**启动那一刻一次性捕获**的。
//
//	GatewayService 在 pb.start() 时把 systemDnsServers() 写进环境变量
//	WB2A_DNS_SERVERS，androiddns.Install() 读一次、构造 Dial 闭包捕获该切片。
//	进程一旦跑起来，这份列表再也不会更新。
//
// 而 dns.go 的注释自己就写明了这个约束：
//
//	「切网后由宿主重启本进程刷新」
//
// 问题在于**这一步没有任何人实现**：GatewayService 里没有任何
// ConnectivityManager.registerDefaultNetworkCallback / onAvailable 回调去重启网关。
// 于是 WiFi→5G（或反向）切换后，网关会抱着旧网段的 DNS 死磕到底。
//
// 这类缺陷的恶劣之处是**静默**：面板上只有一句「保活失败」，账号质量看起来
// 完全正常（截图里那个号 96 次 100% 成功、连续失败 1），极易被误判成账号问题。
package androiddns

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestServersAreHotSwappable 服务器列表必须支持热替换，且 Dial 每次都读最新值。
//
// 这是本文件的核心断言。当前实现把 servers 切片捕获进 Dial 闭包，
// 之后再改任何全局状态都不会影响已在用的 resolver —— 切网即失联。
//
// 断言方式：构造 resolver 后替换列表，检查 resolver 实际尝试的服务器列表
// 是否跟着变。用 dialProbe 记录，不真发网络包。
func TestServersAreHotSwappable(t *testing.T) {
	cleanup := withTestGetprop(map[string]string{"net.dns1": "192.168.1.1"})
	defer cleanup()

	// 阶段一：模拟启动时注入 WiFi DNS
	swapServersForTest([]string{"192.168.1.1:53"})
	if got := probeDial(); len(got) == 0 || got[0] != "192.168.1.1:53" {
		t.Fatalf("初始 Dial 应尝试 192.168.1.1:53，实际 %v", got)
	}

	// 阶段二：模拟切网 —— 列表更新为 5G 的 DNS。
	// 关键：**不重建 resolver**，模拟"进程已经跑起来了"。
	// probeDial 驱动的是生产的 resolverDial，所以这一步真的在考验
	// "生产 Dial 是否每次都现取列表"。
	swapServersForTest([]string{"10.128.0.1:53"})

	got := probeDial()
	if len(got) == 0 {
		t.Fatal("Dial 没有尝试任何服务器")
	}
	if got[0] == "192.168.1.1:53" {
		t.Fatalf("切网后 Dial 仍在用启动时的旧 DNS %q ——\n"+
			"DNS 列表是启动快照、进程内永不更新，WiFi↔5G 切换后网关会一直\n"+
			"拿旧网段的路由器地址去解析（跨网段必然超时），且没有任何自救路径。\n"+
			"实际尝试列表: %v", got[0], got)
	}
	if got[0] != "10.128.0.1:53" {
		t.Fatalf("切网后 Dial 应优先使用新 DNS 10.128.0.1:53，实际 %v", got)
	}
}

// TestFallsBackToPublicDnsWhenAllConfiguredFail 配置的 DNS 全不可达时必须回落公共 DNS。
//
// 为什么这是硬要求：UDP DNS 查询无响应时不会得到"明确失败"，只会一直超时。
// 若列表里只有那个已经离开的网段的 DNS，网关就彻底没有解析能力了 ——
// 而公共 DNS（223.5.5.5 等）此时**完全可用**，没有任何理由不试。
func TestFallsBackToPublicDnsWhenAllConfiguredFail(t *testing.T) {
	cleanup := withTestGetprop(map[string]string{"net.dns1": "192.168.1.1"})
	defer cleanup()

	// 一个必然连不上的地址（RFC5737 文档用地址，不可路由），
	// 且**不含**公共 DNS —— 断言解析器会自己补上。
	seen := probeDialFirstReachable([]string{"203.0.113.99:53"})

	var hasPublic bool
	for _, s := range seen {
		if strings.HasPrefix(s, "223.5.5.5") || strings.HasPrefix(s, "119.29.29.29") {
			hasPublic = true
			break
		}
	}
	if !hasPublic {
		t.Fatalf("配置的 DNS 不可达时没有回落公共 DNS ——\n"+
			"切网后（旧网段 DNS 已不可达）网关将完全丧失解析能力，\n"+
			"所有上游请求卡在 DNS 超时上（表现为「保活失败」「调用莫名卡住」）。\n"+
			"实际尝试列表: %v", seen)
	}
}

// TestDnsDialTimeoutIsShort 单次 DNS 查询超时必须短，否则切网后每个请求都要干等。
//
// 现状 3 秒：UDP 无响应时就是干等满 3 秒，若列表里有多个死服务器还要叠乘。
// 用户看到的「保活失败」背后，是一次或多次 3 秒空转。
func TestDnsDialTimeoutIsShort(t *testing.T) {
	if dnsDialTimeout > 1500*time.Millisecond {
		t.Fatalf("dnsDialTimeout=%v 过长 —— UDP 无响应时会干等满该时长，"+
			"多个死服务器叠加后单次解析可卡好几秒。建议 ≤1.5s。", dnsDialTimeout)
	}
}

// TestRefreshServersPicksUpGetpropChange 周期刷新必须能感知 getprop 变化。
//
// 切网后 Android 会更新 net.dns1/net.dns2 系统属性。网关作为独立进程拿不到
// ConnectivityManager 回调，但**能读 getprop** —— 这是它在进程内自救的唯一途径。
//
// 这里直接测 fromSystemProps（而非 resolveServers）：后者带 runtime.GOOS 判断，
// 在测试机（Linux）上永远走不到 getprop 分支。而"读到属性后如何处理"才是
// 契约所在，"是否读"是部署形态问题 —— 两者正交，不该混在一个不可测的分支里。
func TestRefreshServersPicksUpGetpropChange(t *testing.T) {
	var phase atomic.Int32
	cleanup := withTestGetpropFunc(func(key string) string {
		if key == "net.dns1" {
			if phase.Load() == 0 {
				return "192.168.1.1"
			}
			return "10.128.0.1"
		}
		return ""
	})
	defer cleanup()

	got := fromSystemProps()
	if len(got) == 0 || got[0] != "192.168.1.1:53" {
		t.Fatalf("首次解析应得到 WiFi DNS，实际 %v", got)
	}

	phase.Store(1) // 模拟切网
	got = fromSystemProps()
	if len(got) == 0 || got[0] != "10.128.0.1:53" {
		t.Fatalf("切网后应解析到新 DNS 10.128.0.1:53，实际 %v ——\n"+
			"若解析结果不随 getprop 变化，进程内就没有自救路径，\n"+
			"只能等用户手动重启 App（而面板只会显示「保活失败」，看不出是 DNS）。", got)
	}
}

// TestServersUpdateIsConcurrencySafe 列表热替换必须并发安全。
//
// 后台刷新 goroutine 会改列表，而每个出站请求都在读它 —— 不加保护就是
// 数据竞争（go test -race 能抓到），且可能读到撕裂的切片。
func TestServersUpdateIsConcurrencySafe(t *testing.T) {
	cleanup := withTestGetprop(map[string]string{"net.dns1": "192.168.1.1"})
	defer cleanup()

	var wg sync.WaitGroup
	stop := make(chan struct{})
	var n atomic.Int32

	// 写侧：模拟后台周期刷新
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if n.Add(1)%2 == 0 {
				swapServersForTest([]string{"10.128.0.1:53"})
			} else {
				swapServersForTest([]string{"192.168.1.1:53"})
			}
		}
	}()

	// 读侧：模拟并发出站请求读列表
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				_ = loadServersForTest()
			}
		}()
	}
	time.Sleep(60 * time.Millisecond)
	close(stop)
	wg.Wait()
}
