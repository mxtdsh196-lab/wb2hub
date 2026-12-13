// admin_panel.go 手机面板的观测类端点：总览、账号列表、日志、配置、分享。
//
// 与 admin.go（账号停用/恢复/复活）和 admin_codearts.go（CodeArts 登录/签到）分工：
// 本文件只做「读」与「配置」，所有会改变账号状态或触发上游请求的操作在 admin_ops.go。
//
// 设计约束（对齐既有 admin 面）：
//   - 全部走 withAuth（cfg.APIKey 同源），路由按 cfg.AdminEnabled 条件注册——
//     关闭时 404 而非 403，不向外暴露管理面存在；
//   - 响应结构面向手机面板的竖屏单列布局：扁平、少嵌套、直接可渲染；
//   - 聚合口径与 /healthz、/status 单一来源（CountsDetailed / ServableForRealm），
//     不在面板侧另算一套，避免两侧数字漂移。
package server

import (
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"workbuddy2api/internal/logfmt"
	"workbuddy2api/internal/logring"
	"workbuddy2api/internal/pool"
)

// uptimeSec 进程已运行秒数（Started 为零值时返回 0，不支持 uptime 的形态不编造）。
func (h *Handler) uptimeSec() int64 {
	if h.cfg.Started.IsZero() {
		return 0
	}
	d := time.Since(h.cfg.Started)
	if d < 0 {
		return 0
	}
	return int64(d.Seconds())
}

// allRealmNames 所有内置域的 **单一真源**（3.78）。
//
// ── 为什么必须只有这一处 ────────────────────────────────────────────
//
// 「加一个新域」要同步改的地方曾经有四份硬编码清单，结果每次都漏一处：
//
//	· 2.41：realmTotals / realm_servable 漏 trae/qoder → 面板两盏灯恒 0
//	· 3.75：realmTotals 漏 openai-compat → 用户配好的新渠道不显示
//	· 3.77：/healthz 那份漏 xiaohuanxiong/lobsterai → 面板顶部看不到新域
//
// 三次都是同一个缺陷形态：**域清单被复制到多处，改一处忘另一处**。
// 现在统一从这里取，加域只改这一个 slice。
//
// 顺序即面板展示顺序：先核心域（cn/global），再按引入时间排。
// 改顺序不影响功能，但会让面板卡片跳位，非必要不动。
func allRealmNames() []string {
	return []string{
		"cn", "global", "codearts", "trae", "qoder", "qoder-intl",
		"minimax", "monkeycode", "monkeycode-intl",
		"xiaohuanxiong", "lobsterai",
	}
}

// realmServableMap 各域可服务性（/healthz 与 /admin/overview 共用）。
func (h *Handler) realmServableMap() map[string]bool {
	out := make(map[string]bool, len(allRealmNames())+2)
	for _, r := range allRealmNames() {
		out[r] = h.cfg.Pool.ServableForRealm(r)
	}
	// openai-compat 实例是配置里动态的（3.76）：与 realmTotals 同一理由必须补上，
	// 否则用户自配渠道的灯永远读不到 servable、恒判不可服务。
	for _, in := range h.cfg.OpenAICompat {
		if _, ok := out[in.Name]; ok {
			continue // 防御：撞名时不覆盖内置域
		}
		out[in.Name] = h.cfg.Pool.ServableForRealm(in.Name)
	}
	return out
}

// realmTotals 各 realm 的分组计数（面板首页的域分布卡片）。
//
// 五个域固定全列（cn/global/codearts/trae/qoder）：即使某域 0 账号也输出零值行，
// 面板无需判断字段是否存在即可稳定渲染。
func (h *Handler) realmTotals() map[string]map[string]int {
	// ★ 必须列**全部五个域**（2.41 修真实缺陷）：面板「上游域」卡片按本方法的结果
	// 读每个域的 healthy 数。此前只列 cn/global/codearts，**漏了 trae 与 qoder** ——
	// 于是即便池里真有 trae/qoder 账号，面板那两盏灯也恒显示 0，用户以为"没配上"。
	// （CodeArts 是被 2.31 之前的某次改动补进去的；trae/qoder 加域时漏了这一处。）
out := make(map[string]map[string]int,10)
	// ★3.78：域清单统一取自 allRealmNames()，不再就地硬编码。
	for _, realm := range allRealmNames() {
		out[realm] = countsMapFrom(h.cfg.Pool.CountsDetailedForRealm(realm))
	}
	// ★3.76：openai-compat实例是**配置里动态的**（lobsterai / tokenrouter /任意），
	//加不进上面的硬编码列表 ——必须在这里遍历配置补上。
	//
	//为什么必须补：不补的话，即使用户配好了实例、导入了账号、模型广场也能看到
	//前缀，面板「上游域」卡片**依然不显示这个域**，用户会以为没配上。
	//这与2.41修的「trae/qoder漏列导致两盏灯恒0」是同一个缺陷形态
	// （见上方注释），只是这次来源于动态配置而不是新增内置域。
	//
	//用 add而不是直接赋值：配置里若与内置域名撞名，启动校验已经会
	// log.Fatalf（见 ValidateOpenAICompat），走到这里不会重复。
	for _, in := range h.cfg.OpenAICompat {
		if _, ok := out[in.Name]; ok {
			continue //防御：撞名时不覆盖内置域的统计
		}
		out[in.Name] = countsMapFrom(h.cfg.Pool.CountsDetailedForRealm(in.Name))
	}
	return out
}

// adminOverview GET /admin/overview — 面板首页的一次性聚合快照。
func (h *Handler) adminOverview(w http.ResponseWriter, r *http.Request) {
	total, healthy, cooling, disabled, inFlightFull := h.cfg.Pool.CountsDetailed()
	sticky := 0
	if h.cfg.StickyCount != nil {
		sticky = h.cfg.StickyCount()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":         h.cfg.Version,
		"uptime_sec":      h.uptimeSec(),
		"service":         ServiceName,
		"total":           total,
		"healthy":         healthy,
		"cooling":         cooling,
		"disabled":        disabled,
		"in_flight_full":  inFlightFull,
		"sticky_sessions": sticky,
		"realm_totals":    h.realmTotals(),
		// realm_servable 与 /healthz 同口径（域可服务性），面板首页据此给域状态灯。
		// ★ 同 realmTotals：必须列全五个域（2.41 修）—— 漏 trae/qoder 会让面板那两盏
		// 灯读不到 servable、恒判 false（显示"不可服务"）。
		"realm_servable":        h.realmServableMap(),
		"accounts": h.cfg.Pool.List(),
	})
}

// parseRealmFilter 解析 ?realm= 的取值（3.45）。
//
//	空串 / "all"      → nil（不过滤，全量）
//	"cn,global"       → {"cn":true,"global":true}
//
// ★ 为什么要支持逗号多值：账号页改成「一级平台 → 二级区域」两级筛选后，
// 选中某个平台而二级停在「全部区域」时，必须把该平台下**所有** realm 一次拉回
// （WorkBuddy 家族是 cn+global，MonkeyCode 是 monkeycode+monkeycode-intl）。
//
// 也可以让客户端发全量再本地合并，但那样 count/total 要客户端重算，
// 「筛选出 N / M 个账号」的口径就会出现第二份实现 —— 过滤只留服务端一处。
func parseRealmFilter(v string) map[string]bool {
	v = strings.TrimSpace(v)
	if v == "" || v == "all" {
		return nil
	}
	out := make(map[string]bool, 2)
	for _, part := range strings.Split(v, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out[p] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// adminAccounts GET /admin/accounts?realm=&q= — 账号列表（面板账号页）。
//
// 过滤在服务端做：手机端列表可能上百条，传全量再前端筛会浪费移动网络流量。
// 2.61：每条附 `weight`（三因子选号权重，只读）——面板显示"为什么常选它"。
func (h *Handler) adminAccounts(w http.ResponseWriter, r *http.Request) {
	realm := strings.TrimSpace(r.URL.Query().Get("realm"))
	realms := parseRealmFilter(realm)
	query := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	list := h.cfg.Pool.List()
	out := make([]pool.Status, 0, len(list))
	for _, st := range list {
		if realms != nil && !realms[st.Realm] {
			continue
		}
		// 搜索覆盖昵称与 uid：两者都是运维辨认账号的入口。
		if query != "" &&
			!strings.Contains(strings.ToLower(st.Nickname), query) &&
			!strings.Contains(strings.ToLower(st.UID), query) {
			continue
		}
		out = append(out, st)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"accounts": out,
		"count":    len(out),
		"total":    len(list),
		// weights：uid → 三因子权重（2.61）。单独放顶层 map 而非塞进 Status，
		// 避免改动 pool.Status 结构（它被多处消费）。只读、按需消费。
		"weights": h.poolWeights(out),
	})
}

// poolWeights 批量取账号权重（uid → weight）；取不到的省略（不编造）。
func (h *Handler) poolWeights(list []pool.Status) map[string]float64 {
	out := make(map[string]float64, len(list))
	for _, st := range list {
		if w := h.cfg.Pool.WeightOfEntry(st.UID); w >= 0 {
			out[st.UID] = w
		}
	}
	return out
}

// adminAccountGet GET /admin/accounts/{uid} — 单账号详情（面板展开卡片）。
func (h *Handler) adminAccountGet(w http.ResponseWriter, r *http.Request) {
	uid, ok := adminUID(w, r)
	if !ok {
		return
	}
	st, found := h.cfg.Pool.Status(uid)
	if !found {
		writeOpenAIError(w, http.StatusNotFound, "not_found", "account not found: "+uid)
		return
	}
	resp := map[string]any{"account": st, "label": logfmt.Label(uid, st.Nickname)}
	// realm 与凭证可用性：面板据此决定展示哪些操作按钮（如 codearts 才有签到领取）。
	if a := h.cfg.Pool.AuthByUID(uid); a != nil {
		resp["realm"] = a.Realm()
		resp["has_file"] = a.FilePath != ""
		// domain（只读诊断）：路由判定的**原始依据**——realm 是我们算出来的结论，
		// domain 是上游下发的事实值。二者冲突时（如 realm=cn 但 domain 属国际版家族）
		// domain 才是判据。过去不透出，导致「有国际版账号却用不了国际版」这类问题
		// 只能靠猜 —— 缺的就是这一行。
		resp["domain"] = a.DomainValue()
	}
	writeJSON(w, http.StatusOK, resp)
}

// adminLogs GET /admin/logs?since=&ch=&limit= — 日志增量拉取（面板日志视图）。
//
// 手机端用 2s 轮询而非 WebSocket：纯 Android SDK 无 WS 客户端，
// 而日志天然是「拉」模型，轮询完全够用且省电（切后台即停）。
func (h *Handler) adminLogs(w http.ResponseWriter, r *http.Request) {
	if h.cfg.LogRing == nil {
		// 未注入日志环（单机/测试形态）→ 返回空集而非 501：
		// 面板日志页照常渲染"暂无日志"，不弹错误。
		writeJSON(w, http.StatusOK, map[string]any{"entries": []logring.LogEntry{}, "next": 0})
		return
	}
	since := 0
	if v := strings.TrimSpace(r.URL.Query().Get("since")); v != "" {
		if n, err := parseIntStrict(v); err == nil {
			since = n
		}
	}
	ch := strings.TrimSpace(r.URL.Query().Get("ch"))
	if ch != "" && ch != logring.ChChat && ch != logring.ChTask && ch != logring.ChSys {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "ch must be chat|task|sys")
		return
	}
	entries, next := h.cfg.LogRing.SnapshotSince(since, ch)
	// ★ 服务端检索（2.67，F）：q=关键词（大小写不敏感子串）、only_err=只要错误行。
	//
	// ★ 为什么在**服务端**过滤而不是把全量丢给 App 过滤：日志环上限 40000 行，
	// 全量传一次在手机上既慢又占内存；且 App 侧过滤还要自己解析每行格式。
	// 服务端过滤后只回命中的行，逻辑集中在一处（App 只负责展示）。
	//
	// limit 语义不变（截断返回、不动 next 游标）。
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	onlyErr := r.URL.Query().Get("only_err") == "1"
	if q != "" || onlyErr {
		filtered := entries[:0]
		for _, e := range entries {
			if q != "" && !strings.Contains(strings.ToLower(e.Text), q) {
				continue
			}
			if onlyErr && !looksLikeError(e.Text) {
				continue
			}
			filtered = append(filtered, e)
		}
		entries = filtered
	}
	// limit 只截断返回，不影响 next 游标语义：面板下次仍从 next 继续，
	// 被截掉的行在后续轮询中自然补齐（环有界，最多丢最旧，不会卡住）。
	if limit := parseLimit(r.URL.Query().Get("limit"), 0); limit > 0 && len(entries) > limit {
		entries = entries[len(entries)-limit:] // 保留最新 limit 条
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries, "next": next})
}

// looksLikeError 粗判一行日志是否是"错误"（供日志检索的"只看错误"开关）。
//
// 用关键词而非日志级别：本项目的日志是自由文本（log.Printf），没有结构化级别字段。
// 覆盖：err/error/fail/失败/错误/warn/timeout/refused/EOF/RST/11133 等常见形态。
// **宁可多收不可漏收**（这是给人看的筛选，不是需要用来自动决策的判据）。
func looksLikeError(text string) bool {
	t := strings.ToLower(text)
	for _, kw := range []string{
		"error", "err:", "fail", "失败", "错误", "warn",
		"timeout", "timed out", "refused", "reset", "eof",
		"abort", "unavailable", "denied", "panic",
	} {
		if strings.Contains(t, kw) {
			return true
		}
	}
	return false
}

// parseLimit 解析 limit 查询参数（无效/非正 → 返回 def）。
func parseLimit(s string, def int) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return def
	}
	n, err := parseIntStrict(s)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

// ── 配置 ────────────────────────────────────────────────────────────────────

// panelConfigView 面板可见的配置视图（白名单）。
//
// 为什么不直接回 config.json 全量：配置里含 api_key 与 device_token 等敏感值，
// 手机面板只需展示运维关心的少数项。密钥一律掩码，真值只能由 rotate 端点重写。
type panelConfigView struct {
	Listen       string `json:"listen"`
	APIKeyMasked string `json:"api_key_masked"`
	HasAPIKey    bool   `json:"has_api_key"`
	AuthDir      string `json:"auth_dir"`
	StateFile    string `json:"state_file"`
	AdminEnabled bool   `json:"admin_enabled"`
	GlobalEnable bool   `json:"global_enabled"`
	StickyOn     bool   `json:"session_sticky_enabled"`
	PromptMode   string `json:"prompt_mode"`
	// PromptReinforce 末尾重申是否开启（2.39，prompt.reinforce）。
	// 面板据此显示当前状态（只读；改它走 POST /admin/config 的 prompt 段）。
	PromptReinforce bool `json:"prompt_reinforce"`
	// PromptFile 提示词文件路径（2.39 补）。
	//
	// ★ 为什么必须透出：面板改 prompt.mode / prompt.reinforce 时，写回的是**整个
	// prompt 对象**（adminConfigSave 按顶层键整体替换）。若面板不知道 file，
	// 写回就会把用户配的 prompt.file 悄悄抹掉 —— 这是 2.30 起就潜伏的隐患
	// （2.39 加重申开关时才发现：多一个字段就多一次丢文件的机会）。
	PromptFile string `json:"prompt_file"`
	Version    string `json:"version"`
	ConfigPath string `json:"config_path"`
	// Rotate 模型轮转配置（2.31）。
	//
	// 必须透出：面板的「模型轮转」卡要显示**当前**候选与虚拟名。只写不读的话，
	// 用户进设置页看到的是空配置，会以为没生效而重复配置（更糟：以为配错了去乱改）。
	// 复用 RotateConfig 而非另立 DTO，保证读写同形（见 rotate.go 的类型注释）。
	Rotate RotateConfig `json:"rotate"`
}

// maskKey 掩码密钥：保留首 4 位与末 4 位，中间以 * 填充。
// 短于 12 位时全掩码（保留前 4 位会泄露过多信息）。
func maskKey(k string) string {
	if k == "" {
		return ""
	}
	if len(k) <= 12 {
		return strings.Repeat("*", len(k))
	}
	return k[:4] + strings.Repeat("*", 8) + k[len(k)-4:]
}

// adminConfigGet GET /admin/config — 配置只读视图。
func (h *Handler) adminConfigGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, panelConfigView{
		Listen:          h.cfg.Listen,
		APIKeyMasked:    maskKey(h.cfg.APIKey),
		HasAPIKey:       h.cfg.APIKey != "",
		AuthDir:         h.cfg.AuthDir,
		StateFile:       h.cfg.StateFile,
		AdminEnabled:    h.cfg.AdminEnabled,
		GlobalEnable:    h.cfg.GlobalEnabled,
		StickyOn:        h.cfg.StickyEnabled,
		PromptMode:      h.cfg.PromptMode,
		PromptReinforce: h.cfg.ReinforceText != "",
		PromptFile:      h.cfg.PromptFile,
		Version:         h.cfg.Version,
		ConfigPath:      h.cfg.ConfigPath,
		Rotate:          h.cfg.Rotate,
	})
}

// ── 分享（公网暴露）─────────────────────────────────────────────────────────

// adminShareStatus GET /admin/share/status — 局域网分享信息。
//
// 手机做反代的价值一半在「让同局域网的其他设备用上」：手机跑网关，
// 电脑/平板连 http://<手机局域网IP>:7863 即可。本端点给出可直接使用的 base URL。
func (h *Handler) adminShareStatus(w http.ResponseWriter, r *http.Request) {
	port := h.cfg.SharePort
	if port <= 0 {
		port = listenPort(h.cfg.Listen)
	}
	ips := lanIPs()
	resp := map[string]any{
		"port":           port,
		"lan_ips":        ips,
		"api_key_masked": maskKey(h.cfg.APIKey),
		"has_api_key":    h.cfg.APIKey != "",
		"auth_required":  h.cfg.APIKey != "",
		"models_url":     "",
		"chat_url":       "",
	}
	// 取第一个非回环 IPv4 作为主推地址（面板直接展示，无需用户挑）。
	if len(ips) > 0 {
		base := "http://" + ips[0] + ":" + itoa(port)
		resp["base_url"] = base
		resp["models_url"] = base + "/v1/models"
		resp["chat_url"] = base + "/v1/chat/completions"
	}
	writeJSON(w, http.StatusOK, resp)
}

// listenPort 从 listen 配置（":7863" / "127.0.0.1:7863"）解析端口；解析失败回 7863。
func listenPort(listen string) int {
	i := strings.LastIndex(listen, ":")
	if i < 0 {
		return 7863
	}
	n, err := parseIntStrict(listen[i+1:])
	if err != nil || n <= 0 || n > 65535 {
		return 7863
	}
	return n
}

// EnvLanIP 宿主注入的局域网 IPv4 环境变量名（2.90）。
//
// ★ 为什么需要它：Android 对非系统应用屏蔽了底层网卡枚举，Go 的
// net.Interfaces() 在 app 进程里返回空列表（实测：同一个二进制在 proot 里
// 能枚举到 wlan0=192.168.1.50，在 app 进程里却拿不到）。
// 宿主 GatewayService 用 Android API 取到 IP 后经此变量传入。
//
// 与 WB2A_DNS_SERVERS / WB2A_CA_FILE 同构 —— 本项目第三次用同一模式解决
// "静态编译的 Go 假设了标准 Linux 用户态，而 Android 布局不同"。
const EnvLanIP = "WB2A_LAN_IP"

// localIPProbe 本地探测入口（可替换，供测试注入）。
//
// ★ 为什么要抽成变量：net.Interfaces()/UDP 拨号在本环境
// （aarch64 + proot + Android）可能阻塞数分钟，实测把 server 包
// 拖到过 600s 超时。抽出来之后测试替换它，既快又确定。
var localIPProbe = localIPv4s

// lanIPs 本机非回环 IPv4 地址（优先宿主注入，其次本地探测）。
//
// ★ 2.90 修复的 bug：在 app 进程里 net.Interfaces() 拿不到网卡，
// 本函数原本只用枚举 → 恒返回 nil → /admin/share/status 的 lan_ips
// 永远是 null → 面板「接入地址」卡空白 → "让同局域网其他设备连上来"不可用。
//
// ★★ 关键设计：注入值有效时**立即返回，不再探测**。
//
// 两条理由，都不是风格问题：
//  1. 注入值就是答案。宿主是同一台机器上取的，比网关自己探测更准。
//  2. 探测在本环境会阻塞（见 localIPProbe 注释）。
//     已经知道答案却还去调一个会卡住的路径，等于自找超时。
//
// 没有注入时才回落 localIPv4s() —— 它比纯枚举多一条 UDP 拨号兜底，
// 在 app 沙盒里更可能拿到地址（详见 diag.go 的注释）。
func lanIPs() []string {
	// 注入值先归一化：环境变量是弱契约，可能带空白。
	// 用 ParseIP 而不是字符串比较，顺带保证结果形态统一。
	if raw := strings.TrimSpace(os.Getenv(EnvLanIP)); raw != "" {
		if ip := net.ParseIP(raw); ip != nil && ip.To4() != nil {
			return []string{ip.To4().String()}
		}
		// 注入了但非法：不静默当成空，落日志后继续走探测兜底。
		// 若在这里直接返回 nil，一个写错的环境变量会让面板彻底空白，
		// 而用户完全看不出是配置问题还是取不到地址。
		log.Printf("WARN: [panel] %s=%q 不是合法 IPv4，忽略并回落本地探测", EnvLanIP, raw)
	}
	// 复用启动横幅的那套探测（枚举 + UDP 拨号兜底）。
	//
	// 为什么不自己再写一份：两处若各写一套，就会出现「启动横幅显示
	// 192.168.1.50、面板却显示空」这种自相矛盾 —— 用户据此判断该填哪个地址，
	// 两个地方不一致比都为空更糟。
	return localIPProbe()
}

// isPrivateV4 判定 RFC1918 私网地址（10/8、172.16/12、192.168/16）。
//
// 必须先归一化成 4 字节形态再判：net.ParseIP 对 IPv4 返回的是 16 字节
// IPv4-in-IPv6 表示，直接按长度 4 检查会**全部判否**（私网地址一个都识别不出）。
// 注意 172.16/12 的边界：第二字节 16~31，写成 16~32 会把 172.32.0.1 误判为私网。
func isPrivateV4(ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	switch {
	case ip4[0] == 10:
		return true
	case ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31:
		return true
	case ip4[0] == 192 && ip4[1] == 168:
		return true
	}
	return false
}

// ── 小工具 ──────────────────────────────────────────────────────────────────

// parseIntStrict 严格解析十进制整数（前后空白容忍，其余非法即报错）。
// 不用 strconv.Atoi 的直接原因是这里要统一容忍 URL query 里的空白。
func parseIntStrict(s string) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errEmptyNumber
	}
	neg := false
	if s[0] == '-' || s[0] == '+' {
		neg = s[0] == '-'
		s = s[1:]
	}
	if s == "" {
		return 0, errEmptyNumber
	}
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, errBadNumber
		}
		n = n*10 + int(c-'0')
	}
	if neg {
		n = -n
	}
	return n, nil
}

// itoa 十进制整数转字符串（避免为了一个端口号引入 strconv 的额外分支）。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// adminConfigSave POST /admin/config — 写回白名单配置项（api_key 轮换见 adminShareRotate）。
//
// 语义：只接受白名单键，未知键忽略；写盘后提示需重启生效（不假装热生效）。
// 手机端面板的配置页只做这几项开关，避免把网关切到无法启动的状态。
func (h *Handler) adminConfigSave(w http.ResponseWriter, r *http.Request) {
	if h.cfg.ConfigPath == "" {
		writeOpenAIError(w, http.StatusNotImplemented, "config_path_unset",
			"config path not configured; panel config is read-only")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil || len(raw) == 0 {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "empty body")
		return
	}
	var patch map[string]json.RawMessage
	if err := json.Unmarshal(raw, &patch); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "body must be a JSON object")
		return
	}
	// 读现有文件 → 就地合并白名单键 → 原子替换。
	cur, err := os.ReadFile(h.cfg.ConfigPath)
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "config_read_failed", err.Error())
		return
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(cur, &doc); err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "config_parse_failed", err.Error())
		return
	}
	applied := make([]string, 0, len(patch))
	for _, key := range configWhitelist {
		v, ok := patch[key]
		if !ok {
			continue
		}
		doc[key] = v
		applied = append(applied, key)
	}
	if len(applied) == 0 {
		writeOpenAIError(w, http.StatusBadRequest, "no_writable_key",
			"no whitelisted key in body; writable: "+strings.Join(configWhitelist, ", "))
		return
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "config_encode_failed", err.Error())
		return
	}
	if err := writeFileAtomic(h.cfg.ConfigPath, out); err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "config_write_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"applied":  applied,
		"restart":  true,
		"message":  "配置已保存，重启网关后生效",
		"readonly": false,
	})
}

// configWhitelist 允许面板写回的配置键（顶层键）。
// 刻意不含 api_key / auth_dir / state_file：前者由 rotate 端点专门轮换，
// 后两者改错会让网关找不到凭证与状态，属于"改了就起不来"的键，不开放给移动端。
var configWhitelist = []string{
	"listen",
	"cooldown",
	"schedule",
	"admin",
	"global",
	"features",
	"prompt",
	"pool",
	// quota额度上限策略（3.27）：mode/base/tolerance/manual/samples。
	"quota",
	"session_sticky",
	"upstream",
	"rotate",
	// proxy出站代理（3.46）：面板可写，方便手机端直接填 Clash 混合端口。
	// 写 "" 即关闭（直连）。改完需重启网关生效（与其他配置项同）。
	"proxy",
}

// adminShareRotate POST /admin/share/rotate — 轮换 API Key。
//
// 手机面板暴露到局域网时的核心安全动作：换掉默认 key。
// 新 key 立即写回 config.json 并同步到内存 cfg（当前进程即刻生效新 key，
// 无需重启——旧 key 随即失效，这是轮换的应有语义）。
func (h *Handler) adminShareRotate(w http.ResponseWriter, r *http.Request) {
	newKey := randomAPIKey()
	if newKey == "" {
		// 熵源失败：宁可报错也不发出弱密钥（见 randomAPIKey 注释）。
		writeOpenAIError(w, http.StatusInternalServerError, "entropy_unavailable",
			"could not generate a secure key; refusing to rotate")
		return
	}
	if h.cfg.ConfigPath == "" {
		// 无配置文件也允许轮换：只改内存（进程内生效，重启回到旧值）。
		h.setAPIKey(newKey)
		writeJSON(w, http.StatusOK, map[string]any{
			"api_key": newKey, "persisted": false,
			"message": "已轮换（未持久化：未配置 config_path，重启会回到旧值）",
		})
		return
	}
	cur, err := os.ReadFile(h.cfg.ConfigPath)
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "config_read_failed", err.Error())
		return
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(cur, &doc); err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "config_parse_failed", err.Error())
		return
	}
	kb, _ := json.Marshal(newKey)
	doc["api_key"] = kb
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "config_encode_failed", err.Error())
		return
	}
	if err := writeFileAtomic(h.cfg.ConfigPath, out); err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "config_write_failed", err.Error())
		return
	}
	h.setAPIKey(newKey)
	writeJSON(w, http.StatusOK, map[string]any{
		"api_key": newKey, "persisted": true, "restart": false,
		"message": "已轮换并保存；新密钥立即生效，旧密钥已失效",
	})
}

// setAPIKey 更新 handler 内存中的 API Key（当前进程立即生效）。
func (h *Handler) setAPIKey(k string) {
	h.mu.Lock()
	h.cfg.APIKey = k
	h.mu.Unlock()
}

// adminGatewayRestart POST /admin/gateway/restart — 重启网关进程。
//
// 手机壳（GatewayService）以子进程方式托管网关，进程退出后由其拉起，
// 因此本端点的语义就是「干净退出」：先回响应再退出，避免面板看到连接被掐。
func (h *Handler) adminGatewayRestart(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "网关正在重启，约 3 秒后恢复",
	})
	if f, ok := w.(http.Flusher); ok {
		f.Flush() // 确保响应先于进程退出送达面板
	}
	go func() {
		time.Sleep(300 * time.Millisecond) // 留出响应写出的时间窗
		os.Exit(0)
	}()
}

// registerPanelRoutes 注册手机面板的观测类端点（NewHandler AdminEnabled 时调用）。
func registerPanelRoutes(h *Handler) {
	h.mux.HandleFunc("GET /admin/overview", h.withAuth(h.adminOverview))
	h.mux.HandleFunc("GET /admin/accounts", h.withAuth(h.adminAccounts))
	h.mux.HandleFunc("GET /admin/accounts/{uid}", h.withAuth(h.adminAccountGet))
	h.mux.HandleFunc("GET /admin/logs", h.withAuth(h.adminLogs))
	h.mux.HandleFunc("GET /admin/config", h.withAuth(h.adminConfigGet))
	h.mux.HandleFunc("POST /admin/config", h.withAuth(h.adminConfigSave))
	h.mux.HandleFunc("GET /admin/share/status", h.withAuth(h.adminShareStatus))
	h.mux.HandleFunc("POST /admin/share/rotate", h.withAuth(h.adminShareRotate))
	h.mux.HandleFunc("POST /admin/gateway/restart", h.withAuth(h.adminGatewayRestart))
}
