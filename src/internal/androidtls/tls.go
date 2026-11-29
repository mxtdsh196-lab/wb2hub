// Package androidtls 修复「静态编译的 Go 程序在 Android 上 TLS 握手失败」。
//
// ── 症状 ────────────────────────────────────────────────────────────
//
// 账号余额刷新 / 登录 / 聊天全部失败，界面上是：
//
//	Post "https://www.codebuddy.cn/v2/billing/meter/get-user-resource":
//	    tls: failed to verify certificate: x509: certificate signed by unknown authority
//
// 注意这条错误**只有在 DNS 修好之后才会出现** —— 解析不了域名时根本走不到 TLS。
// 所以它是「DNS 修复」的下游暴露，不是新引入的问题（2.21 修）。
//
// ── 根因 ────────────────────────────────────────────────────────────
//
// 本二进制是 CGO_ENABLED=0 纯静态链接的，**没有内置任何 CA 证书**
// （实测：二进制里字符串 "BEGIN CERTIFICATE" 出现 0 次）。
// Go 因此在运行期调 crypto/x509.loadSystemRoots() 去读**系统**证书，
// 它只认这几个 Linux 传统路径：
//
//	/etc/ssl/certs/ca-certificates.crt      /etc/pki/tls/certs/ca-bundle.crt
//	/etc/ssl/ca-bundle.pem                  /etc/pki/tls/cacert.pem
//	/etc/ssl/cert.pem                       /etc/ssl/certs/（目录扫描）
//
// **而在 Android 上这些路径一个都不存在。** Android 的 CA 存在：
//
//	/system/etc/security/cacerts/     系统根证书（按 subject hash 命名的散文件，如 9aef356c.0）
//	/data/misc/keychain/cacerts-added/ 用户手动安装的证书（同上格式）
//
// 这是 Android 特有的布局：每个文件是一张 **DER 编码**的证书，文件名是
// `openssl x509 -subject_hash_old` 的结果 + ".0"。Go 的 loadSystemRoots
// 完全不认识这个目录，于是根证书池为空 → 所有 HTTPS 目标都验证失败。
//
// （这与 androiddns 是**同一类问题**：Go 静态二进制假设了一个标准 Linux 用户态，
//  而 Android 的对应设施布局不同且路径不通用。两张修复各自独立、都要装。）
//
// ── 修法 ────────────────────────────────────────────────────────────
//
// Install() 扫描上述两个 Android 目录，把 DER 证书转成 PEM 聚合成一个
// CertPool，赋给 crypto/tls.Config.RootCAs 的默认值来源。
//
// 为什么不用 Setenv("SSL_CERT_FILE")：Go 的 loadSystemRoots 在**首次调用时**
// 就缓存结果（systemRootsPool 是 sync.Once 语义的包级变量），若之前有任何一次
// HTTPS 已经触发过加载，后续再设环境变量也不会重读。显式构造 CertPool 并挂到
// 每个 Transport 上才是确定的。
//
// 为什么挂在 Transport 而不是改全局默认：Go 没有"全局默认 RootCAs"的公开
// 设置入口（http.DefaultTransport 只是其中一个实例）。本项目所有出站都经
// upstream.newTransport() 构造，在那里注入是单点且可控的。
package androidtls

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"log"
)

// androidCertDirs Android 的 CA 目录（按优先级）。
//
// 顺序有讲究：系统根证书在前（可信基线），用户手动安装的在后。
// 两者格式相同（DER 散文件 + hash 文件名），合并进同一个池。
var androidCertDirs = []string{
	"/system/etc/security/cacerts",
	"/data/misc/keychain/cacerts-added",
	"/apex/com.android.conscrypt/cacerts", // Android 14+ 部分机型把系统 CA 挪到 APEX
}

// 测试注入点（生产恒为默认实现）。
var (
	statFn  = os.Stat
	readDir = os.ReadDir
	readFile = os.ReadFile
)

// poolOnce / systemPool 惰性构造，全进程只做一次。
//
// 为什么缓存：目录扫描 + 140+ 张 DER 解析（每张约 1KB）合计约几毫秒，
// 对每次请求都做是浪费；而 CA 集合在进程生命周期内基本不变。
var (
	poolOnce   sync.Once
	systemPool *x509.CertPool
	loadedN    int
)

// Loaded 返回上次（或首次）加载的证书数量。供日志与测试断言。
//
// 这个数字必须 > 0。若为 0，说明两个 Android CA 目录都没读到 ——
// 要么不在 Android 上（此时本就不该调用 Install），要么 SELinux 拦了读取。
func Loaded() int {
	poolOnce.Do(doLoad)
	return loadedN
}

// Install 在 Android 上把系统 CA 装进 Go 的根证书池，返回可直接用于
// tls.Config.RootCAs 的池。非 Android（或读不到任何证书）时返回 nil，
// 调用方据此保持 Go 默认行为 —— **零回归**。
//
// 返回值语义：
//   - nil  → 用 Go 默认（Linux 桌面 / 测试环境）
//   - 非 nil → 用这个池（Android）
func Install() *x509.CertPool {
	poolOnce.Do(doLoad)
	return systemPool
}

// RootCAs 是 Install 的便捷包装，供 Transport 直接挂载。
// 与 Install 同一语义（可在多处调用，只会加载一次）。
func RootCAs() *x509.CertPool {
	return Install()
}

func doLoad() {
	// 非 Android 环境：不介入，保持 Go 默认（避免劫持 Linux 上的正常验证）。
	if !isAndroidRuntime() {
		return
	}

	pool := x509.NewCertPool()
	// 先装宿主显式指定的（最强信号，定向兜底），再扫系统目录。
	n := loadExtra(pool)
	for _, dir := range androidCertDirs {
		n += loadDir(pool, dir)
	}
	loadedN = n

	if n == 0 {
		// 这是**必须报警**的情况：在 Android 上却一张证书都没读到。
		// 后果是所有 HTTPS 失败（certificate signed by unknown authority）。
		// 保持 systemPool=nil 让 Go 用自己的逻辑（虽然注定也失败），
		// 但把原因打进日志，避免又变成"面板上只剩一句看不懂的话"。
		log.Printf("androidtls: 警告：在 Android 上未读到任何系统 CA 证书，"+
			"HTTPS 将全部失败。检查 SELinux 是否拦截读取 %v", androidCertDirs)
		return
	}

	systemPool = pool
	log.Printf("androidtls: 已加载 %d 张系统 CA 证书（来源 %v）", n, androidCertDirs)
}

// loadDir 把 dir 下的证书聚合进 pool，返回成功加载的张数。
//
// 目录里是 Android 的散文件格式：每文件一张 DER 证书，文件名形如
// "9aef356c.0"。**不是** PEM，所以不能直接喂给 AppendCertsFromPEM。
// 这里逐个读、按需转 PEM 再追加（AppendCertsFromPEM 是唯一公开入口）。
//
// 容错：单个文件坏掉只跳过它，不影响其余 —— 系统目录里混入非证书文件
// （或未来格式变化）不该让整条链路挂掉。
func loadDir(pool *x509.CertPool, dir string) int {
	if st, err := statFn(dir); err != nil || !st.IsDir() {
		return 0
	}
	ents, err := readDir(dir)
	if err != nil {
		return 0
	}

	n := 0
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		// 跳过明确的非证书文件（Android 目录里通常是纯 hash.0，但别赌）。
		if strings.HasSuffix(name, ".txt") || strings.HasPrefix(name, ".") {
			continue
		}
		raw, err := readFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		if appendCertBytes(pool, raw) {
			n++
		}
	}
	return n
}

// appendCertBytes 把可能是 DER 或 PEM 的一段字节追加进池，返回是否成功。
//
// 为什么要判两种编码：Android 系统目录是 DER，但用户可能手工往
// /data/misc/keychain/cacerts-added/ 放 PEM（某些刷机工具这么干）。
// 两种都接受，判定顺序：先试 DER（严格，不会误判），再试 PEM。
func appendCertBytes(pool *x509.CertPool, raw []byte) bool {
	if len(raw) == 0 {
		return false
	}

	// ① PEM 形态：先剥块。AppendCertsFromPEM 内部也只认 PEM，
	//    所以要把 PEM 直接交给它（不能走 DER 分支）。
	if block, _ := pem.Decode(raw); block != nil {
		return pool.AppendCertsFromPEM(raw)
	}

	// ② DER 形态：解析确认是合法证书后再转 PEM 追加。
	//    直接 AppendCertsFromPEM(raw) 对 DER 会失败（没有 PEM 头），
	//    所以必须在这里转一次。
	if _, err := x509.ParseCertificate(raw); err != nil {
		return false
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: raw})
	if pemBytes == nil {
		return false
	}
	return pool.AppendCertsFromPEM(pemBytes)
}

// ── 运行期 Android 判定 ───────────────────────────────────────────────
//
// 与 androiddns.isAndroidRuntime 同源（那里有详细的"为什么不能用
// runtime.GOOS"血泪说明）。这里刻意**独立实现**而非互相 import：
//   - 两个包的职责完全不同（DNS vs TLS），不该有依赖关系；
//   - 各自保留自己的判定，任一处调整不会意外影响另一处；
//   - 代价是十几行重复，换来的是"改一个不会炸另一个"。
//
// ★ 判据必须是**运行期**的。runtime.GOOS 是编译期常量，GOOS=linux 编出的
// 二进制在 Android 上恒为 "linux" —— androiddns 就因此整整一版没生效过。
func isAndroidRuntime() bool {
	if os.Getenv(EnvKeyCertFile) != "" {
		return true
	}
	if isAndroidAppDir(os.Getenv("TMPDIR")) {
		return true
	}
	if isAndroidAppDir(os.Getenv("HOME")) {
		return true
	}
	if strings.Contains(os.Getenv("PATH"), "/system/bin") {
		return true
	}
	_, err := statFn("/system/bin/getprop")
	return err == nil
}

// EnvKeyCertFile 宿主可用它直接指定一个额外的证书文件（PEM 或 DER 拼接）。
// 非空时被视为"明确在 Android 上"的最强信号，与 androiddns.EnvKey 对称。
const EnvKeyCertFile = "WB2A_CA_FILE"

var androidAppDirPrefixes = []string{"/data/data/", "/data/user/"}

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

// ExtraFile 读取宿主指定的额外证书文件并合并进池。
// 调用时机：doLoad 内，在扫描目录之前 —— 宿主显式给的优先。
//
// 这个入口的用途：某些定制 ROM 把 CA 放在非常规位置，宿主（GatewayService）
// 可以用 WB2A_CA_FILE 直接指过去，不必改本包的目录表。
func extraFile() string {
	return os.Getenv(EnvKeyCertFile)
}

// loadExtra 读取 WB2A_CA_FILE 指向的文件（PEM 或 DER），返回加载张数。
func loadExtra(pool *x509.CertPool) int {
	p := extraFile()
	if p == "" {
		return 0
	}
	raw, err := readFile(p)
	if err != nil {
		log.Printf("androidtls: 读取 %s=%s 失败：%v", EnvKeyCertFile, p, err)
		return 0
	}
	if appendCertBytes(pool, raw) {
		return 1
	}
	log.Printf("androidtls: %s=%s 内容不是可识别的证书（PEM/DER 均不匹配）",
		EnvKeyCertFile, p)
	return 0
}

// 确保 tls 被引用（Install 的返回值就是给 tls.Config.RootCAs 用的；
// 这里保留 import 以便将来加基础配置时不用改 import 块）。
var _ = tls.Config{}

// NewTransport 构造一个**已挂好 Android 根证书池**的 http.Transport。
//
// ── 为什么要有这个统一入口（2.27）──────────────────────────────────
// 项目里散落着若干"自己 new 一个 http.Client"的地方（登录向导、CodeArts
// 登录/刷新、CLI 小工具）。每一处只要写成裸 `&http.Client{...}`，就会用
// Go 默认 transport —— 而默认 transport 的根证书池在 Android 上是**空的**
// （静态二进制无内置 CA，Go 只认 Linux 传统路径），于是那些路径全部报
// "certificate signed by unknown authority"。
//
// 这个缺陷**逐个修不可靠**：2.21 修了 upstream.newTransport，2.26/2.27 才发现
// 登录链路漏了 —— 同一类问题在三个包各犯一次。与其继续打补丁，不如给一个
// 权威构造函数，让"新代码要发 HTTPS"有一个显然正确的选择。
//
// 语义与 upstream.newTransport() 对齐（禁 h2 + TLS 握手超时），但**不复用**它：
// upstream 依赖 androidtls，反向引用会成环；此处只做 TLS 相关的最小正确集。
// 建连超时等加固由调用方按场景自定（登录是交互式短流程，与长流式 chat 不同）。
// 出站代理（Clash / mihomo 的混合端口）。
//
// 为什么必须显式配：Clash 的「系统代理」只改 HTTP_PROXY 环境变量，
// 而 Go 的原生 net.Dial 与自建 Transport 不读环境变量 —— 网关的请求
// 根本不经过 Clash（表现：Clash 开着，网关还是连不上）。
//
// 两条路：① Clash 开 TUN 接管全部流量（整机 VPN，会显示钥匙图标）；
// ② 网关把请求显式发到 Clash 的混合端口（这里，只影响网关，
//    仍由 Clash 按规则分流：国内 host 它直连，出海才走节点）。
//
// 配置：config.json 顶层 proxy，如 http://127.0.0.1:7890（默认空 = 直连）。
var (
	proxyMu  sync.RWMutex
	proxyRaw string
)

// SetProxy 设置出站代理（空串 = 直连）。启动时调一次。
func SetProxy(raw string) {
	raw = strings.TrimSpace(raw)
	// ★ 带可用性探测：代理端口没在听（Clash 没开/被杀）时照直走代理
	// 会让**所有**出站请求都挂（连国内域名都挂，因为请求先发给一个死端口）。
	// 所以先 dial 一下：连得上才启用，连不上退回直连并留日志。
	if raw != "" && !proxyReachable(raw) {
		log.Printf("WARN: 出站代理 %s 不可达（Clash 未启动？），本次退回直连", raw)
		raw = ""
	}
	proxyMu.Lock()
	proxyRaw = raw
	proxyMu.Unlock()
}

// proxyReachable 探测代理端口是否在听（1 秒超时，本机足够）。
func proxyReachable(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	host := u.Host
	if !strings.Contains(host, ":") {
		if u.Scheme == "https" {
			host += ":443"
		} else {
			host += ":80"
		}
	}
	c, err := net.DialTimeout("tcp", host, time.Second)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// ProxyAddr 报告当前生效的代理（日志/诊断用）。
func ProxyAddr() string {
	proxyMu.RLock()
	defer proxyMu.RUnlock()
	return proxyRaw
}

// proxyFunc 转成 Transport.Proxy 需要的函数；nil = 直连。
//
// 配置写错（解析不出 host）时当作直连而不报错：代理是逃生门，
// 不该因为它写错就让网关起不来。
func proxyFunc() func(*http.Request) (*url.URL, error) {
	proxyMu.RLock()
	raw := proxyRaw
	proxyMu.RUnlock()
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil
	}
	return http.ProxyURL(u)
}

func NewTransport() *http.Transport {
	return &http.Transport{
		Proxy: proxyFunc(),
		// 空 TLSNextProto（非 nil）真正禁 h2：nil 表示"让标准库注入默认 h2 映射"。
		TLSNextProto: make(map[string]func(string, *tls.Conn) http.RoundTripper),
		TLSClientConfig: &tls.Config{
			// nil（非 Android）→ Go 默认根证书，零回归；非 nil（Android）→ 聚合池。
			RootCAs: Install(),
			// 证书验证**始终开启**。这里绝不允许 InsecureSkipVerify ——
			// 走这些 client 的请求携带账号 access_token。
		},
		TLSHandshakeTimeout: 10 * time.Second,
	}
}

// NewClient 构造一个已挂 Android 根证书池的 http.Client。
// timeout <= 0 表示不设总时长（长流式场景由调用方自行约束）。
// jar 可为 nil（不需要 cookie 时）。
func NewClient(timeout time.Duration, jar http.CookieJar) *http.Client {
	return &http.Client{Timeout: timeout, Jar: jar, Transport: NewTransport()}
}
