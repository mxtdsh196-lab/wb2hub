// Package androiddns 修复「静态编译的 Go 程序在 Android 上 DNS 解析失效」。
//
// 症状（真机实测）：
//
//	dial tcp: lookup www.workbuddy.ai on [::1]:53: read udp [::1]:55333->[::1]:53: connection refused
//
// 根因：本项目为免 NDK 依赖，用 CGO_ENABLED=0 静态编译。此时 Go 只能使用**纯 Go
// DNS 解析器**，而它只认 /etc/resolv.conf。Android 的 DNS 由 netd 经 netlink 下发，
// **并不维护 /etc/resolv.conf** —— 解析不到配置时 Go 回落到默认服务器，真机上就
// 表现成往本机回环 [::1]:53 发查询、被拒绝，于是所有出站域名解析全挂：
// 登录拿不到 device code、账号池刷新失败、任务全废，而面板只看到一句 connection refused。
//
// 修法：显式告诉 Go 该用哪些 DNS 服务器。取值优先级：
//  1. 环境变量 WB2A_DNS_SERVERS（宿主 Android 面板通过 ConnectivityManager 注入当前
//     网络的真实 DNS，最准；切网后由宿主重启本进程刷新）
//  2. getprop net.dns1 / net.dns2（Android 系统属性，宿主没注入时的自主兜底）
//  3. 公共 DNS（前两条都拿不到时才用，避免直接退化成坏的默认值）
//
// 只在 GOOS=android 生效：本网关同样以 Docker/服务器形态部署，那里的
// /etc/resolv.conf 是正常的，无条件替换 net.DefaultResolver 会帮倒忙。
//
// ── 2026-09-22 修正：切网后 DNS 静默失效 ────────────────────────────────
//
// 真机现象（用户截图）：
//
//	保活失败：dial tcp: lookup www.workbuddy.ai on [::1]:53: read udp
//	10.21.200.185:60321->192.168.1.1:53: i/o timeout
//
// 用户当时用的是 **5G**，而 192.168.1.1 是家里的 WiFi 路由器 —— 拿 5G 侧的本机
// 地址（10.21.200.185）去问 WiFi 网段的 DNS，跨网段必然超时。
//
// 根因：服务器列表是**启动那一刻一次性捕获**的，Dial 闭包持有该切片的引用，
// 进程跑起来后再也不更新。而上面第 1 条注释里写的「切网后由宿主重启本进程刷新」
// ——**这一步没有任何人实现**（GatewayService 里没有注册网络回调去重启网关）。
//
// 修法（进程内自救，不依赖宿主）：
//   - 服务器列表改为**原子可热替换**，Dial 每次查询都读最新值；
//   - 后台 goroutine 周期性重跑 resolveServers()（读 getprop），变化即替换；
//   - 追加热替换后，**自动把公共 DNS 追加为候选尾部**作为兜底 ——
//     旧网段 DNS 不可达时至少还有能用的，这是"切网后完全丧失解析能力"的根治。
package androiddns

import (
	"context"
	"log"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// EnvKey 宿主注入 DNS 服务器列表的环境变量（逗号分隔，形如 "192.168.1.1:53,8.8.8.8:53"）。
const EnvKey = "WB2A_DNS_SERVERS"

// fallbackServers 兜底公共 DNS（国内优先，最后才是 8.8.8.8）。
var fallbackServers = []string{"223.5.5.5:53", "119.29.29.29:53", "8.8.8.8:53"}

// dnsDialTimeout 单次 DNS 查询的连接超时（UDP，无响应时应快速换下一个服务器）。
//
// 从 3s 收到 1.2s：UDP 查询无响应时不会得到"明确失败"，只会干等满该时长。
// 切网后列表里可能残留多个已不可达的服务器，3s × N 会让每个出站请求都先卡几秒
// （用户侧表现为「保活失败」「调用莫名卡住」）。公共 DNS 正常在 100ms 内回包，
// 1.2s 已远超必要，且能把切网后的恢复时间压到可接受范围。
const dnsDialTimeout = 1200 * time.Millisecond

// refreshInterval 后台重解析周期。切网后最长等该时长即恢复。
//
// 取 30s：DNS 变化不是秒级事件，而重解析要 fork getprop（有成本），
// 30s 在"切网后快速恢复"与"不做无谓 fork"之间取平衡。
const refreshInterval = 30 * time.Second

// servers 当前生效的 DNS 服务器列表（原子热替换）。
//
// ★ 为什么要用 atomic.Value 而不是普通切片：后台刷新 goroutine 会替换列表，
// 而每个出站请求的 Dial 都在读它。普通切片会有数据竞争，且可能读到撕裂的切片
// （写入一半被读走）—— 那会让 resolver 拿到畸形的地址串。
var servers atomic.Value // []string

// getpropFunc 读 Android 系统属性的入口（测试可注入替换）。
var getpropFunc = realGetprop

// refreshOnce 保证后台刷新 goroutine 只起一个。
var refreshOnce sync.Once

// stopping 停止后台刷新（测试用；生产进程生命周期内不停止）。
var stopCh = make(chan struct{})

// isAndroidRuntime 报告"当前进程是否跑在 Android 上"（运行期探测，非编译期常量）。
//
// 为什么不看 runtime.GOOS：那是编译期常量，GOOS=linux 编出的二进制在 Android 上
// 也自称 "linux"——见 Install 的注释块（这正是 2.20 修的那个 bug）。
//
// 判据按"可靠度从高到低"依次尝试，任一命中即认定 Android：
//
//  1. WB2A_DNS_SERVERS 已注入 —— 宿主的**明确意图声明**，最强信号。
//     宿主（GatewayService）在能拿到系统 DNS 时才注入它，注入即表示"我是 Android
//     宿主，这是你要用的 DNS"。这一条同时也是本包存在的理由，优先采信。
//
//  2. TMPDIR 指向 Android app 私有目录 —— 宿主**无条件**注入（GatewayService 里
//     env.put("TMPDIR", getCacheDir())，不像 PATH 那样带"为空才设"的条件），
//     典型形态 /data/data/<pkg>/cache 或 /data/user/0/<pkg>/cache。
//     Docker/服务器上 TMPDIR 要么未设（回落 /tmp），要么是 /tmp 类路径，不会命中。
//
//  3. /system/bin/getprop 可执行 —— Android 的**系统级标志物**。用它是因为
//     它比"目录存在"更能代表真实 Android（某些镜像会有 /system 空目录）。
//
// 为什么不做成"多信号投票"：这三条各自都足够特异（Docker 里三条同时误中的概率
// 可忽略），而投票会把逻辑复杂化、且难以在测试里精确覆盖每个组合。按优先级取
// 第一个命中，语义清晰可测。
//
// 为什么不用 runtime.GOOS 作为**任一**分支条件：那会让 GOOS=linux 的构建永远
// 走不到 Android 分支（就是本次要修的 bug）。运行期事实优先于编译期标签。
//
// androidFSProbe 是测试注入点（生产恒为默认实现），让测试能模拟"有/没有
// /system/bin/getprop"两种环境，而不必真的去造那个路径。
var androidFSProbe = defaultAndroidFSProbe

// defaultAndroidFSProbe 报告 path 是否为一个存在的目录/文件。
func defaultAndroidFSProbe(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// androidAppDirPrefixes Android app 数据根前缀。Android 侧的数据目录固定是这两个
// 前缀之一（后者是多用户 / 工作资料形态）：
//
//	/data/data/<pkg>/...
//	/data/user/<uid>/<pkg>/...
//
// 只认前缀而不认具体包名：本网关也可能被别的宿主集成（改包名），
// 绑死 "com.wb2hub.app" 会让那种部署静默失去 DNS 修复。
var androidAppDirPrefixes = []string{"/data/data/", "/data/user/"}

func isAndroidRuntime() bool {
	// ① 宿主明确注入了 DNS → 直接认定（最强信号，且正是本包服务的目标场景）。
	if os.Getenv(EnvKey) != "" {
		return true
	}
	// ② TMPDIR 落在 Android app 私有目录 → 认定。
	if isAndroidAppDir(os.Getenv("TMPDIR")) {
		return true
	}
	// ③ HOME 同口径兜底（宿主对 HOME 也是无条件注入，与 TMPDIR 同源）。
	if isAndroidAppDir(os.Getenv("HOME")) {
		return true
	}
	// ④ PATH 已被宿主补成 Android 形态 → 认定。
	//
	// GatewayService 注入 /system/bin:/vendor/bin:/system/xbin，这是 Android 专属
	// 路径集，Docker / 服务器不会有。注意该注入带"PATH 为空才设"的条件，所以它
	// 只是**加分项**而非唯一判据（环境里本就有 PATH 时不会命中，落到 ⑤）。
	if strings.Contains(os.Getenv("PATH"), "/system/bin") {
		return true
	}
	// ⑤ /system/bin/getprop 存在 → Android 系统标志物。
	//
	// 只探存在性、不真执行：我们只要"这是不是 Android"这一个比特，执行有 fork 成本。
	// 真实 Android 上一定有它（init 靠它读属性）。
	return androidFSProbe("/system/bin/getprop")
}

// isAndroidAppDir 判断 p 是否形如 Android app 私有目录（见 appDirPrefixes 注释）。
// 空串恒 false（未注入时不误判）。
func isAndroidAppDir(p string) bool {
	if p == "" {
		return false
	}
	for _, pre := range androidAppDirPrefixes {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return false
}

// Install 在 Android 上替换默认解析器。非 Android 直接返回（保持系统行为）。
//
// ★★ 判据是**运行期 Android 特征探测**，不是 runtime.GOOS（2.20 修复，勿改回去）。
//
// 血泪教训：本函数此前首行是 `if runtime.GOOS != "android" { return }`，而
// `runtime.GOOS` 是**编译期常量**，回答的是"编译目标平台"，不是"现在跑在哪"。
// 本项目的网关二进制以 `GOOS=linux` 交叉编译（见构建说明：Android 内核即 Linux，
// CGO_ENABLED=0 纯静态链接不依赖 libc），于是把它装到 Android 上跑时，
// `runtime.GOOS` 返回的是 **"linux"**，Install() 每次都从第一行直接 return ——
// **整个 DNS 修复从未生效过一次**。
//
// 症状与设计本意完全一致，因而极难发现：
//
//	dial tcp: lookup www.codebuddy.cn on [::1]:53: read udp ...: connection refused
//	→ 余额刷新失败 / 账号刷新失败 / 任务全废，面板只看到一句英文 connection refused
//
// 而且它极隐蔽：代码、注释、测试都齐全（内部逻辑测试全绿），坏的只是**入口门禁**。
// 连带掩盖：HANDOVER.md 当时记的构建命令是 GOOS=android，与实际不符，
// 于是"文档说该生效、代码看着也对"，没人怀疑门禁。
//
// 修法：改用 isAndroidRuntime() 做运行期探测（见其注释）。这样无论二进制以
// GOOS=linux 还是 android 编译，只要真的跑在 Android 上就生效；反之在
// Docker/服务器上（无 Android 特征）保持系统行为，不会帮倒忙。
func Install() {
	if !isAndroidRuntime() {
		return
	}
	initial := resolveServers()
	if len(initial) == 0 {
		return
	}
	servers.Store(initial)

	if os.Getenv(EnvKey) == "" && len(fromSystemProps()) == 0 {
		log.Printf("androiddns: no system DNS found, using public fallback %v", initial)
	} else {
		log.Printf("androiddns: using DNS servers %v", initial)
	}

	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		// Go 会传入它自己挑的服务器地址，这里一律忽略，改用我们认定的列表 ——
		// 否则又会去连那个不存在的 [::1]:53。
		//
		// ★ 走 resolverDial（而不是在内联闭包里直接写逻辑）：这样 `go test`
		// 能驱动**与生产完全同一条代码路径**。此前把逻辑内联在闭包里，
		// 测试只能另写一份"看起来一样"的实现（testResolver.dialServers）——
		// 结果测试测的是那份复制品，生产闭包里就算退回启动快照也照样pass。
		// 反向注入实测确认过这个陷阱：把 dialFirstReachable(ctx, loadServers())
		// 改回启动快照，内联版测试仍然是绿的。
		Dial: resolverDial,
	}

	// 后台周期重解析：宿主没实现"切网重启网关"，进程自己救自己。
	refreshOnce.Do(func() { go refreshLoop() })
}

// resolverDial 是 net.Resolver.Dial 的实现体（独立函数以便测试直接驱动）。
//
// 它**必须**用 loadServers() 取当前列表，而不是任何形式的启动快照 ——
// 这是「切网后自动恢复」的全部机制所在。
func resolverDial(ctx context.Context, network, address string) (net.Conn, error) {
	return dialFirstReachable(ctx, loadServers())
}

// dialFirstReachable 依次尝试列表中的服务器，返回第一个连上的连接。
//
// ★ 末尾自动追加公共 DNS：这是"切网后完全丧失解析能力"的根治。
//
//	场景：启动时在 WiFi（DNS=192.168.1.1），随后切到 5G —— 路由器地址跨网段
//	不可达。若列表里只有它，所有解析都会超时，网关彻底哑掉，而公共 DNS 此时
//	完全可用。追加为**尾部候选**：正常时前面的服务器先命中（不影响正确性、
//	不改变首选解析器），只有前面全失败才会走到它。
func dialFirstReachable(ctx context.Context, list []string) (net.Conn, error) {
	d := &net.Dialer{Timeout: dnsDialTimeout}
	var lastErr error
	for _, s := range withPublicFallback(list) {
		if probeHook != nil {
			// 测试注入：把"真实建连"替换为可观测的探测，避免真发 UDP 包。
			if err := probeHook(s); err != nil {
				lastErr = err
				continue
			}
			return fakeConn{}, nil
		}
		c, err := d.DialContext(ctx, "udp", s)
		if err == nil {
			return c, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = &dnsError{msg: "no dns server available"}
	}
	return nil, lastErr
}

// probeHook 测试注入点：非 nil 时替代真实 UDP dial（生产恒为 nil，零开销）。
var probeHook func(server string) error

// fakeConn 测试用占位连接（probeHook 命中时返回，不会被真正使用）。
type fakeConn struct{ net.Conn }

func (fakeConn) Close() error { return nil }

// withPublicFallback 在原列表尾部追加尚未包含的公共 DNS。
//
// 去重是必要的：若宿主/属性本身就给的是公共 DNS（常见于某些 ROM），
// 再追加一遍只是让每次查询多试一次相同的地址，白白拉长失败路径。
func withPublicFallback(list []string) []string {
	if len(list) == 0 {
		return fallbackServers
	}
	out := make([]string, 0, len(list)+len(fallbackServers))
	out = append(out, list...)
	seen := make(map[string]bool, len(list))
	for _, s := range list {
		seen[s] = true
	}
	for _, s := range fallbackServers {
		if !seen[s] {
			out = append(out, s)
		}
	}
	return out
}

// loadServers 读当前生效的服务器列表（无锁读；atomic.Value 保证可见性）。
func loadServers() []string {
	v := servers.Load()
	if v == nil {
		return nil
	}
	return v.([]string)
}

// refreshLoop 周期性重解析 DNS 并热替换（仅在列表真的变化时写，避免无谓唤醒）。
func refreshLoop() {
	t := time.NewTicker(refreshInterval)
	defer t.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-t.C:
			next := resolveServers()
			if len(next) == 0 || sameServers(next, loadServers()) {
				continue
			}
			servers.Store(next)
			log.Printf("androiddns: DNS servers changed, now %v", next)
		}
	}
}

// sameServers 判断两个列表是否逐项相同（顺序敏感：优先级有意义）。
func sameServers(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// errNoServer 服务器列表为空时的占位错误（正常路径到达不了）。
var errNoServer = &dnsError{msg: "no dns server available"}

type dnsError struct{ msg string }

func (e *dnsError) Error() string { return e.msg }

// resolveServers 按优先级确定 DNS 服务器列表（都已带 :53）。
func resolveServers() []string {
	if s := parseServers(os.Getenv(EnvKey)); len(s) > 0 {
		return s
	}
	// ★ 这里的判据同样必须是运行期的（2.20 修复）：此前用 `runtime.GOOS == "android"`，
	// 而 GOOS=linux 编出的二进制在 Android 上恒为 "linux" —— 于是"读 getprop 兜底"
	// 这条路径**永远不会执行**，即使 Install() 的门禁修好了，没有宿主注入 DNS 时
	// 也只能退化到公共 DNS，读不到系统真实 DNS。与 Install 的门禁是同一个病。
	//
	// fromSystemProps 本身在所有平台都可安全调用（getpropFunc 找不到命令时返回空串），
	// 真正的区分点只是"要不要去问"——Android 上值得问，Docker 上白问一次。
	if isAndroidRuntime() {
		if s := fromSystemProps(); len(s) > 0 {
			return s
		}
	}
	return fallbackServers
}

// fromSystemProps 从 Android 系统属性读 DNS（net.dns1 / net.dns2）。
//
// 单独抽出（而不是内联在 resolveServers 里）的理由：这是**切网后进程内自救的
// 唯一信息源** —— 网关拿不到 ConnectivityManager 回调，只能定期读属性。
// 把它独立成函数，才能在任何平台上直接测试「属性变了 → 解析结果跟着变」，
// 而不被平台判断挡在门外（平台判断是**部署形态**问题，
// 与"读到属性后如何处理"是两个正交关注点，不该耦合在一个不可测的分支里）。
func fromSystemProps() []string {
	return parseServers(getpropFunc("net.dns1") + "," + getpropFunc("net.dns2"))
}

// parseServers 解析逗号分隔列表，补齐默认端口、剔除空项与非法的 ::1 回环。
//
// 为什么要剔除回环：宿主或系统属性偶尔会给出 ::1 / 127.0.0.1，而 Android 上并没有
// 进程在回环 53 端口提供 DNS —— 这正是本包要修的那个默认值，不能让它从后门溜回来。
func parseServers(raw string) []string {
	out := make([]string, 0, 4)
	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if strings.HasPrefix(p, "127.0.0.1") || strings.HasPrefix(p, "[::1]") || p == "::1" {
			continue
		}
		if !strings.Contains(p, ":") {
			p += ":53"
		}
		out = append(out, p)
	}
	return out
}

// realGetprop 读 Android 系统属性（/system/bin/getprop）。失败返回空串。
func realGetprop(key string) string {
	out, err := exec.Command("getprop", key).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
