// diag.go — 排障日志（2.84）：把"调不通"的每一种成因都变成一句可读的日志。
//
// 设计原则（踩过的坑）：
//  1. **只记可判定的证据，不记猜测**。每条都带具体数字/前缀/来源，
//     让看日志的人能直接对照，而不需要再问一轮。
//  2. **绝不落完整密钥**。日志会被导出 CSV 并分享出去，
//     只记「前 4 + 后 4 + 长度」——足够识别是哪一把，不足以还原。
//  3. **启动期就把关键事实打全**（监听地址/密钥长度/路由清单），
//     因为最多的问题源于"连的不是这个服务"或"密钥格式不对"，
//     而这些在请求日志里看不出来。
//
// 覆盖的成因（对应实际遇到过的两类 401）：
//   A. 客户端连错端点     → startupBanner 打本地与局域网 IP + 完整 base_url
//   B. 密钥格式不对/被池覆盖 → appUserAuth 打 scheme/前缀族/长度/主键对照
//   C. 打到别家的服务      → notFound 打"你访问了本机不存在的路径"+ 期望路径
//   D. 服务没起来          → panic 兜底 + 启动失败日志
package server

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// authScheme 归纳 Authorization 头的形态（只回 scheme 名，绝不回密钥）。
//
// 这一项专治"忘写 Bearer"：客户端把裸密钥直接填进头里时，scheme 会显示
// 「无scheme前缀」—— 与"密钥真的错了"一眼可分，省掉一轮猜。
func authScheme(authz string) string {
	authz = strings.TrimSpace(authz)
	if authz == "" {
		return "无Authorization头（客户端没发凭据）"
	}
	if i := strings.IndexAny(authz, " \t"); i > 0 {
		s := authz[:i]
		if strings.EqualFold(s, "Bearer") {
			return "Bearer（格式正确）"
		}
		return "非Bearer（" + s + "）⚠️ 必须是 Bearer"
	}
	return "无scheme前缀 ⚠️ 缺 'Bearer '"
}

// keyFamily 归纳密钥的"族"——只看前缀形态，绝不看内容。
//
// 为什么这一项最有价值：本网关签发的密钥是 wb2h-<32hex>（37 字符）。
// 若收到 sk- 开头，说明客户端填的是别家（OpenAI 惯例）的密钥；
// 若收到 wb2k- 开头，说明是把"附加 key"当主 key 用了。
// 这三种在客户端界面上长得一模一样，只有前缀能区分。
func keyFamily(k string) string {
	if k == "" {
		return "空"
	}
	switch {
	case strings.HasPrefix(k, "wb2h-"):
		return "wb2h-主密钥"
	case strings.HasPrefix(k, "wb2k-"):
		return "wb2k-附加密钥"
	case strings.HasPrefix(k, "sk-"):
		return "sk-（非本网关格式，别家中转/OpenAI）"
	case strings.HasPrefix(k, "Bearer"):
		return "含Bearer字样（多半是把整个头塞进了密钥框）"
	}
	// 判断是否像纯十六进制（可能漏了 wb2h- 前缀）
	hexOnly := true
	for _, r := range k {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			hexOnly = false
			break
		}
	}
	if hexOnly && len(k) >= 16 {
		return "纯十六进制（可能漏了 wb2h- 前缀）"
	}
	return "未知前缀"
}

// keyShape 生成一段可直接对照的密钥指纹。
//
// 输出形如：wb2h-********3637 len=37 族=wb2h-主密钥
// 用户把它和自己的输入框并排看，能立刻判断"是不是同一把"。
func keyShape(k string) string {
	if k == "" {
		return "（空） len=0 族=空"
	}
	return fmt.Sprintf("%s len=%d 族=%s", maskKey(k), len(k), keyFamily(k))
}

// keyMismatchHint 在长度/前缀与主密钥明显不符时，给出一句人话结论。
//
// 只做**能确定的**判断，不含糊其辞：
//   · 长度不同 → 一定不是同一把（常量时间比较只会全等）
//   · 族不同   → 一定不是本网关签发
//
// 长度相同且族相同时**不下结论**（可能对也可能错），避免误导。
func keyMismatchHint(provided, master string) string {
	if master == "" {
		return ""
	}
	if provided == "" {
		return "客户端没带密钥"
	}
	pf, mf := keyFamily(provided), keyFamily(master)
	if pf != mf {
		return fmt.Sprintf("密钥族不同：客户端是「%s」，本网关是「%s」——这不是同一个服务签发的密钥", pf, mf)
	}
	if len(provided) != len(master) {
		return fmt.Sprintf("长度不同：客户端 %d 字符，本网关 %d 字符——位数都对不上，一定不是同一把（常见于手抄漏字、或从截图 OCR 复制）",
			len(provided), len(master))
	}
	return "" // 同族同长：不下结论
}

// ── 重复抑制（同一成因的日志不要刷屏，logring 只有 500 行）─────────────

const (
	diagWindow = 10 * time.Second
	diagMaxKey = 256
)

var diag struct {
	sync.Mutex
	last       map[string]time.Time
	suppressed map[string]int
}

func diagInit() {
	diag.last = make(map[string]time.Time)
	diag.suppressed = make(map[string]int)
}

func init() {
	// 包级初始化：diag.last / suppressed 必须在任何 logAuthFailure 之前就绪，
	// 否则读到 nil map 会 panic（nil map 读是安全的，但下面会**写**）。
	diagInit()
}

// diagThrottled 决定这次要不要真的写日志；返回被省略的次数（>0 时附在行尾）。
func diagThrottled(slot string) (write bool, hidden int) {
	now := time.Now()
	diag.Lock()
	defer diag.Unlock()
	if t, ok := diag.last[slot]; ok && now.Sub(t) < diagWindow {
		diag.suppressed[slot]++
		return false, 0
	}
	hidden = diag.suppressed[slot]
	diag.suppressed[slot] = 0
	diag.last[slot] = now
	if len(diag.last) > diagMaxKey {
		for k, t := range diag.last {
			if now.Sub(t) > time.Minute {
				delete(diag.last, k)
				delete(diag.suppressed, k)
			}
		}
	}
	return true, hidden
}

// remoteHost 取来源 IP（去掉端口）。
func remoteHost(r *http.Request) string {
	if r == nil {
		return "?"
	}
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

// ── 启动期：把"到底该连哪里、密钥长什么样"一次说清 ─────────────────────

// StartupBanner 打印排障横幅（导出给 cmd/server 用）。
//
// 存在理由：大量"连不上"其实是**客户端填错了地址**——
//   · 填 127.0.0.1 但网关在另一台机器上（127.0.0.1 永远是客户端自己）
//   · 填 局域网 IP 但网关只监听 127.0.0.1（外机连不进来）
//   · 漏了 /v1，或把 /v1/chat/completions 整段填进"自定义端点"
//
// 这三种在界面上都表现为"连接失败/401"，没有任何提示能区分。
// 这里把**监听地址 + 可用 IP 列表 + 完整 base_url + 密钥指纹**一次性打出来，
// 用户截图发过来就能定位，不用再让人跑命令。
func StartupBanner(listen string, apiKeySet bool, masterKey string) {
	log.Printf("════ 排障信息（以下内容可直接截图给开发者）════")
	log.Printf("[监听] %s", listen)

	// 从监听地址推导"哪些 IP 可达"。
	// 硬编码 127.0.0.1 时明确警告：外机一定连不上。
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		host, port = listen, "7863"
	}
	switch host {
	case "", "0.0.0.0", "::":
		log.Printf("[可达范围] 全部网卡（局域网内其它设备可连）")
	case "127.0.0.1", "localhost", "::1":
		log.Printf("[可达范围] ⚠️ 仅本机（127.0.0.1 指客户端自己！其它设备连不上，需把 listen 改成 0.0.0.0:%s）", port)
	default:
		log.Printf("[可达范围] 仅绑定 %s", host)
	}

	// 列出本机 IPv4，用户直接照抄。
	if ips := localIPv4s(); len(ips) > 0 {
		for _, ip := range ips {
			log.Printf("[可用地址] http://%s:%s/v1", ip, port)
		}
	}
	log.Printf("[可用地址] http://127.0.0.1:%s/v1 （仅当客户端就在本机时可用）", port)

	// 密钥形态：用户能据此判断客户端该填什么。
	if apiKeySet {
		log.Printf("[密钥] 已启用。本网关签发格式 = wb2h- + 32 位十六进制 = 37 字符")
		log.Printf("[密钥] 当前主密钥指纹：%s", keyShape(masterKey))
		log.Printf("[密钥] ⚠️ 客户端必须填上面这一把**完整 37 字符**；sk- 开头的是别家密钥，不通用")
	} else {
		log.Printf("[密钥] ⚠️ 未设置（api_key 为空 = 任何请求都不鉴权）。远程暴露时极危险，建议立刻设置")
	}
	log.Printf("══════════════════════════════════════════════")
}

// isLANIface 判断网卡是否属于「同局域网可达」那一类。
//
// 提到包级而不是写成闭包，是为了让测试直接驱动这个判据 ——
// 在测试里复制一份前缀表，测的就是复制品，规则改了也不会红。
func isLANIface(name string) bool {
	n := strings.ToLower(name)
	for _, p := range []string{"wlan", "ap", "eth", "softap", "brwlan", "swlan"} {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	return false
}

// isCellularIface 判断网卡是否蜂窝数据（其地址对同局域网设备不可达）。
//
// ★ 为什么必须单独识别：蜂窝网段也常常是 10.x（私网），
// 光看 IP 段分不出来。只有看接口名才能知道它不可达。
func isCellularIface(name string) bool {
	n := strings.ToLower(name)
	for _, p := range []string{"rmnet", "ccmni", "pdp", "clat", "v4-rmnet", "wwan"} {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	return false
}

// localIPv4s 返回本机非回环 IPv4 地址（用于提示"该填哪个地址"）。
//
// ★★ 排序有实际后果，不是美观问题（2.90 修）：
//
// 第一版最后是 `sort.Strings(out)` —— 按字符串排序。手机同时连 Wi-Fi
// （192.168.1.50）与移动数据（10.7.176.106）时，"10.x" 字符串小于
// "192.x"，于是**蜂窝网地址排到了第一位**。面板取首项展示，
// 结果给用户的是「10.7.176.106:7863」—— 这个地址同局域网的电脑根本连不上，
// 而且它看起来像个正常的私网地址，用户只会以为是自己网络有问题。
//
// 正确判据不是"哪个字符串小"，而是**哪个接口是给局域网用的**：
//   wlan* / ap* / eth*  → 局域网（Wi-Fi / 热点 / 有线）
//   rmnet* / ccmni* / pdp* / clat* → 蜂窝数据，同局域网不可达
//
// 所以这里显式按接口名分类，局域网接口的地址排前面；蜂窝与未知接口排在后面
// （不丢弃：某些设备 USB 网络共享走非常规网卡名，丢了反而更差）。
func localIPv4s() []string {
	var lan, other []string
	seen := make(map[string]bool)
	add := func(dst *[]string, s string) {
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		*dst = append(*dst, s)
	}

	// 按接口名分类（isLANIface / isCellularIface 提到包级，
	// 让测试能直接驱动这两个判据，而不是在测试里复制一份规则）。
	if ifaces, err := net.Interfaces(); err == nil {
		for _, ifc := range ifaces {
			if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, err := ifc.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				ipn, ok := a.(*net.IPNet)
				if !ok || ipn.IP.IsLoopback() || ipn.IP.IsLinkLocalUnicast() {
					continue
				}
				v4 := ipn.IP.To4()
				if v4 == nil {
					continue
				}
				// 蜂窝接口一律判为不可达，即使它的地址恰好是 10.x 私网段。
				if isCellularIface(ifc.Name) {
					add(&other, v4.String())
					continue
				}
				if isLANIface(ifc.Name) {
					add(&lan, v4.String())
				} else {
					add(&other, v4.String())
				}
			}
		}
	}

	// ② UDP "拨号" 技巧（不需要任何权限，且能拿到"默认出口"的地址）。
	//
	// 原理：connect 一个 UDP socket 时内核会为它选一条出口路由，
	// LocalAddr 就是本机在该路由上的地址。全程不发包（UDP connect 是纯本地操作），
	// 对端甚至不必可达。
	//
	// ★ 但默认路由通常走**移动数据**（手机优先蜂窝上网），拿到的就是 10.x
	//   蜂窝地址 —— 局域网连不上。所以这里额外探测「常见家用网关」，
	//   让 Wi-Fi 网段的地址也能被拿到，且归入 lan 组。
	for _, probe := range []string{
		"192.168.1.1:80", // 常见家用网关 → 命中说明有 Wi-Fi/局域网
		"192.168.0.1:80",
		"172.16.0.1:80",
		"8.8.8.8:80", // 默认出口（多半是蜂窝，归 other）
	} {
		c, err := net.Dial("udp", probe)
		if err != nil {
			continue
		}
		if ua, ok := c.LocalAddr().(*net.UDPAddr); ok && ua != nil {
			if v4 := ua.IP.To4(); v4 != nil && !v4.IsLoopback() {
				// 走局域网网关探针拿到的，必是局域网地址。
				if strings.HasPrefix(probe, "192.168") || strings.HasPrefix(probe, "172.16") {
					add(&lan, v4.String())
				} else {
					add(&other, v4.String())
				}
			}
		}
		c.Close()
	}

	sort.Strings(lan)
	sort.Strings(other)
	return append(lan, other...)
}

// ── 请求期：鉴权失败 ─────────────────────────────────────────────────────

// logAuthFailure 记录一次鉴权失败（含"能确定"的结论）。
//
// 与 authlog.go 的 logAuthReject 相比，这里多两件事：
//   · 打**密钥族**（sk- / wb2h- / 纯hex / 空），直接指向"填了别家的密钥"
//   · 打**本地/局域网来源区分**，区分"本机客户端"与"局域网客户端"
//     后者若填错地址（127.0.0.1）也会落到这里，有一个专门提示
func logAuthFailure(r *http.Request, reqID, authz, provided, master, path, reason string) string {
	if r == nil {
		return ""
	}
	ip := remoteHost(r)
	slot := "auth|" + ip + "|" + maskKey(provided) + "|" + path
	if ok, hidden := diagThrottled(slot); !ok {
		// 被节流：日志不写，但 **hint 仍要算出来**返回给调用方 ——
		// 否则客户端在 10s 窗口内的第二次失败就拿不到提示，退化成裸 401。
		return keyMismatchHint(provided, master)
	} else if hidden > 0 {
		// 被省略过的次数在本次一并报出——信息总量不丢，但日志行数受控。
		log.Printf("WARN [鉴权失败] 此前 %d 次同类失败已在 10s 窗口内省略", hidden)
	}

	// 来源归类：便于分辨"本机自测"和"外机接入"。
	where := "局域网/外部"
	if ip == "127.0.0.1" || ip == "::1" {
		where = "本机（这台手机自己）"
	}

	hint := keyMismatchHint(provided, master)

	// ★ 必须是**单行**：DEBUG 页的导出 CSV 是「每行一条记录」，
	//   多行日志会被拆成若干条孤立的 message，全部丢失归属关系
	//   （上一版就是这样：只剩一句 "WARN [鉴权失败] GET /v1/models"，
	//   跟在后面的细目全变成了独立记录，看不出属于哪次请求）。
	line := fmt.Sprintf(
		"WARN [鉴权失败] req=%s %s %s | 来源=%s(%s) | scheme=%s | 客户端=%s | 网关主键=%s | 原因=%s",
		reqID, r.Method, path, where, ip, authScheme(authz), keyShape(provided), keyShape(master), reason)
	if hint != "" {
		line += " | ❗结论=" + hint
	}
	log.Printf("%s", line)

	// ★ 返回值 = 放进 401 响应体的 gateway_hint。
	//
	// 为什么必须做这件事（用户实测痛点）：
	// 提示只写在日志里，用户要在"客户端报错 → 打开面板 → 调试 → 导出 CSV"
	// 这条链路上走四步才能看到原因，实际上没人会这么做 ——
	// 用户反复说"我填的就是正确密钥"却看不到"你发出去的是 sk- 开头"。
	// 写进响应体后，客户端界面上**直接**显示结论，零跳转。
	return hint
}

// logAuthSuccess 记录一次成功鉴权（低频——只在"换了密钥"时有用，故节流更长）。
//
// 为什么记成功：用户改完密钥后，最想知道的是"到底生效了没有"。
// 有一条明确的 SUCCESS 比"没有新的失败"更让人放心。
func logAuthSuccess(r *http.Request, provided, master, path string) {
	if r == nil {
		return
	}
	ip := remoteHost(r)
	// 成功日志按"来源+路径"节流，避免正常流量刷屏。
	slot := "ok|" + ip + "|" + path
	if ok, _ := diagThrottled(slot); !ok {
		return
	}
	fam := keyFamily(provided)
	if provided == "" && master == "" {
		fam = "未配置鉴权（放行）"
	}
	log.Printf("[鉴权通过] %s %s 来源=%s 密钥=%s", r.Method, path, ip, fam)
}

// logNotFound 记录"打到了不存在的路径"。
//
// 这是分辨"连错服务"的关键证据：如果客户端把 /v1 拼成了 /v1/chat/completions
// 再拼一次，或把 base_url 填成了完整端点，就会落到 404。
// 同时也覆盖"7863 被别的进程占用"的情况——那时这条日志根本不会出现，
// 反过来说明"请求根本没到本服务"。
func logNotFound(w http.ResponseWriter, r *http.Request) {
	if r == nil {
		return
	}
	ip := remoteHost(r)
	path := ""
	if r.URL != nil {
		path = r.URL.Path
	}
	slot := "404|" + ip + "|" + path
	if ok, _ := diagThrottled(slot); !ok {
		http.NotFound(w, r)
		return
	}
	// ★ 同样必须是单行（理由见 logAuthFailure）。
	log.Printf("WARN [路径不存在] %s %s 来源=%s | 请求到了本服务但路径不对 —— 常见错法: base_url 填成 http://host:7863/v1/chat/completions（客户端会再拼一次） | 本网关可用: POST /v1/chat/completions · GET /v1/models · GET /status | 若**从未出现本行**而客户端报连接失败 → 请求根本没到本服务（端口被占/没启动）",
		r.Method, path, ip)
	http.NotFound(w, r)
}

// logRequestShape 记录一次性请求形态（仅在鉴权失败时调用，避免正常流量刷屏）。
//
// 目的：区分"客户端发的模型名/端点对不对"。比如 WB2Hub 的虚拟模型是
// "cn:xxx" / "global:xxx" 形式，若客户端发的是 "deepseek-v4.1-flash"
// （漏了 realm 前缀），网关会报模型不存在——那与本条鉴权失败是两回事。
func logRequestShape(r *http.Request, model, endpoint string) {
	if model == "" && endpoint == "" {
		return
	}
	ua := ""
	if r != nil {
		ua = r.Header.Get("User-Agent")
	}
	if len(ua) > 60 {
		ua = ua[:60] + "…"
	}
	log.Printf("     请求形态: model=%q endpoint=%q UA=%q", model, endpoint, ua)
}
