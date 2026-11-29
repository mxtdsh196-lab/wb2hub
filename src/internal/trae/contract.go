// Package trae 实现 Trae（字节 AI IDE）作为第四个上游域。
//
// ── 为什么是第四个 realm 而不是独立进程（2.31 决策）───────────────────
//
// 原方案（2.30）是把 trae2api 的二进制作为独立进程由前台服务托管。已推翻，
// 理由：两个进程 = 双份内存 + 双份端口/日志/升级面 + 面板无法统一账号池。
// 现在照 internal/codearts 的模式把它做成 realm="trae"，与 cn/global/codearts
// 平级：同一进程、同一账号池、同一调度器、同一 /v1 入口。
//
// ── 契约来源 ──────────────────────────────────────────────────────
//
// 本文件的常量与请求头**逐字取自** MIT 许可的 trae2api-web 仓库源码
// （internal/upstream/constants.go 与 headers.go，2026-10-06 取自主分支），
// 原文注释标注「来自实测，禁止改动」—— 这些魔数（AppID/IdeVersion/
// DeviceBrand 等）是上游风控识别的依据，改动会导致请求被拒。
//
// 留档：docs 见工作区 _trae_ref/trae_contract.md。
package trae

import (
	"crypto/rand"
	"hash/fnv"
	"net/http"
	"strings"
)

// ── 设备号生成 ────────────────────────────────────────────────────────

// deviceIDDigits device_id 的十进制位数（16）。
const deviceIDDigits = 16

// NewDeviceID 生成 **16 位十进制** 设备号。
//
// ★★ 必须 16 位十进制，绝不能用 hex/uuid ★★（2.37 修的真实缺陷）
//
// 这是签到能不能成功的关键，来自真实客户端 TraeWeb 3.8.0（assets/lib/trae.js）
// 的逐字实现与注释：
//
//	/** 16 位十进制设备号。用 GUID/UUID 会触发 9074 风控。 */
//	function randomDeviceId() {
//	  let s = '';
//	  for (let i = 0; i < 16; i++) s += Math.floor(Math.random() * 10);
//	  return s[0] === '0' ? '1' + s.slice(1) : s;   // 首位不能为 0
//	}
//
// 我们早期用 randomHex(16)（32 位十六进制），claim **恒定**返回
// 9074「当前参与用户太多，请稍后再试」。实测对照（同一账号、同一 JWT、同一时刻）：
//
//	32 位 hex  device_id → 9074（换任意随机 hex 仍是 9074）
//	16 位十进制 device_id → {"code":0,"message":"success"}，且 status 由
//	                        checked_in:false 变为 checked_in:true
//
// 也就是说：**9074 从来不是"用户太多"**，是上游对"设备号格式像 GUID/UUID"的
// 风控拒签。这条排除了此前所有猜测（请求头组合、region、body、路径、重试时机、
// 账号资格）——那些实验全部返回 9074，因为问题根本不在那里。
//
// 首位取 1 而非 0：上游把首位 0 的看作无效/前导零被吞（真实客户端同款处理）。
func NewDeviceID() (string, error) {
	b := make([]byte, deviceIDDigits)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	var sb strings.Builder
	sb.Grow(deviceIDDigits)
	for i, v := range b {
		d := byte('0' + v%10) // 0..9，均匀
		if i == 0 && d == '0' {
			d = '1' // 首位不能为 0
		}
		sb.WriteByte(d)
	}
	return sb.String(), nil
}

const (
	// AgentHost 对话与模型列表（Trae 的 agent 服务）。
	AgentHost = "https://trae-api-cn.mchost.guru"
	// UgHost 签到 / 积分（ug = user growth）。
	UgHost = "https://api.trae.cn"
	// OAuthHost 换取访问令牌。
	OAuthHost = "https://api.trae.com.cn"
	// ConsoleHost 控制台（登录页所在域）。
	ConsoleHost = "https://www.trae.cn"
)

// ── 端点 ──────────────────────────────────────────────────────────────

const (
	EpChat          = "/api/agent/v3/llm_utils_chat"
	EpModels        = "/api/ide/v1/get_detail_param"
	EpExchange      = "/cloudide/api/v3/trae/oauth/ExchangeToken"
	EpUserInfo      = "/cloudide/api/v3/trae/GetUserInfo"
	EpCheckinStatus = "/trae/api/v2/ug/checkin_credits/status"
	EpCheckinClaim  = "/trae/api/v2/ug/checkin_credits/claim"
	EpEntUsage      = "/trae/api/v2/pay/ide_user_ent_usage"
)

// ── 客户端身份常量（★ 实测值，勿改）───────────────────────────────────
//
// 这些值构成"我们看起来像官方 Trae IDE"这件事。上游很可能拿它们做风控，
// 任何一处改动都可能让请求被识别为非官方客户端。故集中在此、注释标注。

const (
	ClientID       = "en1oxy7wnw8j9n"
	AppID          = "6eefa01c-1036-4c7e-9ca5-d891f63bfcd8"
	IdeVersion     = "0.1.52"
	IdeVersionCode = "20260811"
	DeviceBrand    = "83DG"
	OSVersion      = "Windows 11 Pro"
	// Function 上游要求的固定功能标识（对话请求体必带）。
	Function = "solo_work_lite"
)

// ClientUA 对话/签到统一 UA（上游按 "Trae/<版本>" 识别）。
const ClientUA = "Trae/" + IdeVersion

// Cred 一次 Trae 请求所需的账号凭证快照。
//
// 为什么不直接用 auth.Auth：本包刻意不依赖 internal/auth —— 凭证如何落盘、
// 如何加锁是 auth 的事；本包只关心"发请求要带什么"。用一个纯数据快照解耦，
// 也让本包可单测（不需要构造完整 Auth）。
type Cred struct {
	// JWT 访问令牌（Trae 用 Cloud-IDE-JWT 前缀，不是 Bearer）。
	JWT string
	// UID 账号标识（X-Uid 头）。
	UID string
	// MachineID / DeviceID 设备指纹（登录时随机生成并持久化，后续请求必须一致）。
	MachineID string
	DeviceID  string

	// RefreshToken 续期凭证（2.96 新增）。
	//
	// ★ 为什么必须存：Trae 的 access JWT **有硬过期**，过期后上游返回
	// 401 + code=1001（"not able to authenticate you"）。登录回调本来就会
	// 下发 RefreshToken，Exchange() 也早已实现能换新 token —— 但早期版本
	// 只把 JWT 写进 trae 凭证段，**把 RefreshToken 与 ExpiresAt 扔了**。
	// 结果：JWT 一到期，账号必然失效，只能人工重新登录。
	// 实测症状：账号 credits 还在（5121）、consecutive_fails=0、不冷却，
	// 但 last_success 停在几天前 —— 网关压根不知道它已经废了。
	//
	// 空值 = 旧凭证（2.96 之前登录的），只能靠重新登录补齐。
	RefreshToken string
	// ExpiresAt access JWT 的到期时间（Unix 秒）。0 = 未知（旧凭证）。
	//
	// 0 时**不做提前续期**：没有到期时间就不知道何时该续，
	// 编造一个时刻会导致过早或过晚续期，都不如等 401 再处理。
	ExpiresAt int64
}

// ── 请求头（三套，按上游域分）────────────────────────────────────────

// SOLOHeaders 设置对话与模型列表所需的头（AgentHost）。
//
// 三条 token 头并存是上游要求（Authorization / X-Cloudide-Token / X-Ide-Token
// 带同一个 JWT），不是冗余 —— 逐字对齐 headers.go。
func SOLOHeaders(req *http.Request, c Cred, stream bool) {
	req.Header.Set("Content-Type", "application/json")
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	req.Header.Set("User-Agent", ClientUA)

	req.Header.Set("Authorization", "Cloud-IDE-JWT "+c.JWT)
	req.Header.Set("X-Cloudide-Token", c.JWT)
	req.Header.Set("X-Ide-Token", c.JWT)

	if c.UID != "" {
		req.Header.Set("X-Uid", c.UID)
	}
	req.Header.Set("X-App-Id", AppID)
	req.Header.Set("X-App-Version", "default")
	req.Header.Set("X-Ide-Version", IdeVersion)
	req.Header.Set("X-Ide-Version-Code", IdeVersionCode)
	req.Header.Set("X-App-Version-Code", IdeVersionCode)
	req.Header.Set("X-Ide-Version-Type", "stable")
	req.Header.Set("X-Device-Type", "windows")
	req.Header.Set("X-OS-Version", OSVersion)
	req.Header.Set("X-Device-Brand", DeviceBrand)
	req.Header.Set("Request-Traffic-Type", "prod")
	if c.MachineID != "" {
		req.Header.Set("X-Machine-Id", c.MachineID)
	}
	if c.DeviceID != "" {
		req.Header.Set("X-Device-Id", c.DeviceID)
	}
}

// UgHeaders 设置签到/积分请求头（UgHost）。
//
// 与 SOLO 的差异：只有 Authorization 一条 token 头，且带 X-User-Region: CN。
//
// ★ DeviceID 必须是 **16 位十进制**（2.37 修的真实缺陷，见 NewDeviceID）。
// 早期用 32 位十六进制（randomHex(16)），导致 claim **恒定**回
// 9074「当前参与用户太多，请稍后再试」—— 文案是假的，真相是风控按设备号格式识别。
// 换成 16 位十进制后立即签到成功（实测 checked_in false→true）。
//
// ★ X-Machine-Id 不需要带（2.37 实测校正）：真实客户端（TraeWeb lib/trae.js
// 的 bizHeaders）只发 x-device-id，且我们实测该头有/无对结果无影响。
// 历史误解留档：2.31 曾以为"补上 X-Machine-Id 才能把 9004 变成 9074"，
// 实际 9004 只是"没带 device 号"（缺参数），9074 才是"设备号格式被判风控"——
// 两者都不是我们当时以为的意思。保留发送（无害），但不再是关键路径。
func UgHeaders(req *http.Request, c Cred) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", ClientUA)
	req.Header.Set("Authorization", "Cloud-IDE-JWT "+c.JWT)
	req.Header.Set("X-User-Region", "CN")
	if c.DeviceID != "" {
		// 归一化：存量账号的 32 位 hex 设备号会被风控拒（9074），发送前转成
		// 合法形态（16 位十进制）。详见 normalizeDeviceID。**存量账号无需重登**。
		req.Header.Set("X-Device-Id", normalizeDeviceID(c.DeviceID))
	}
	if c.MachineID != "" {
		req.Header.Set("X-Machine-Id", c.MachineID)
	}
}

// normalizeDeviceID 把任意历史/异常形态的 device_id 归一成"16 位十进制"。
//
// ★ 为什么需要它（2.37）：存量账号的 device_id 是早期 randomHex 生成的 32 位
// 十六进制，签到会被风控拒（9074）。而实测确认 **claim 并不要求 device_id 与登录时
// 一致**（用任意新的 16 位十进制都能签到成功），所以可以在发送前就地归一 ——
// 存量账号**无需重新登录**即可恢复签到，且不改动落盘凭证（不影响 SOLO 对话路径
// 使用原 device_id 的行为）。
//
// 用 FNV 由原值派生而非每次随机：同一账号每次得到**同一个**修正值，避免设备号
// 在账号生命周期内跳变（跳变本身可能是风控信号）。已是合法形态时原样返回。
func normalizeDeviceID(s string) string {
	if isDecimalDeviceID(s) {
		return s
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	h.Write([]byte{0}) // 分隔，避免不同原值哈希碰撞到同一样本
	// 由 64 位哈希铺开成 16 位十进制：每位取不同比特位段，避免规律性。
	var sb strings.Builder
	sb.Grow(deviceIDDigits)
	for i := 0; i < deviceIDDigits; i++ {
		pair := (h.Sum64() >> (uint(i) * 37 % 60)) ^ (h.Sum64() >> (uint(i) * 17 % 61))
		d := byte('0' + (pair>>(uint(i)%8))%10)
		if i == 0 && d == '0' {
			d = '1'
		}
		sb.WriteByte(d)
	}
	return sb.String()
}

// isDecimalDeviceID 判定是否为"16 位十进制且首位非 0"（本包的合法设备号形态）。
func isDecimalDeviceID(s string) bool {
	if len(s) != deviceIDDigits || s[0] == '0' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// OAuthHeaders 设置 ExchangeToken / GetUserInfo 所需的头。
//
// 这两步用的是**临时代码**换 token，不需要带访问令牌，故只有 UA。
func OAuthHeaders(req *http.Request) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", ClientUA)
}

// EpURL 拼出某端点的完整 URL。
func EpURL(host, ep string) string { return host + ep }
