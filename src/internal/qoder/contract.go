// Package qoder 实现 Qoder（阿里 AI 编程 IDE）作为第 5 个上游域。
//
// ── 为什么是 realm 而不是独立进程（沿用 trae/codearts 模式）────────────
//
// 与 cn/global/codearts/trae 平级：同一进程、同一账号池、同一调度器、
// 同一 /v1 入口。新增 internal/qoder/ 提供「Qoder 上游怎么打」的契约，
// server 层负责 realm 分流。
//
// ── 契约来源（MIT 许可，逐字移植）────────────────────────────────────
//
// 参考 RobbsLuo/Coding2API 的 src/provider/qoder/（auth/credential/client/
// cosy/events，MIT）。其注释本身标注逆向自官方桌面/CLI 客户端，含实测取证
// （如 client_id 被授权页判"参数无效"的 issue #3）。
//
// ── Qoder 与其它四域的**本质差别**（务必先读，否则会写错）───────────
//
//  1. **不是普通 Bearer**：推理/模型接口要 `Authorization: Bearer COSY.<payload>.<md5>`
//     —— 一套自研签名协议（自定义 Base64 + RSA 包裹 AES 会话密钥 + MD5 签名串）。
//  2. **请求体不是 JSON**：是"自定义 Base64 变体"的字符串（见 qoderEncode）。
//  3. **登录是设备码 PKCE poll**：授权 URL 给用户在浏览器打开，后端轮询
//     deviceToken/poll，**HTTP 404/202 表示"还没授权"而不是错误**。
//  4. 双区域：cn（qoder.com.cn / qoder.cn）与 intl（qoder.sh），**签名只覆盖
//     path、不含 query**，所以 gateway → api1/api2/api3 换主机不影响签名有效性。
package qoder

import (
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"time"
)

// ── 区域配置 ──────────────────────────────────────────────────────────

// RealmConfig 一个区域的上游地址与登录参数。
type RealmConfig struct {
	Name             string
	OpenAPI          string // 业务接口（userinfo/quota/checkin）
	Gateway          string // 推理网关（COSY 签名）
	Website          string // 授权页
	ClientID         string
	Domain           string // 官方客户端落盘目录名（找 machine_id 用）
	UserAgent        string
	GatewayFallbacks []string
	SendClientID     bool
	SendRedirectURI  bool
	NonceDashed      bool
}

// ★ 这些值逐字取自参考实现（其注释标注取自官方 CN CLI @qodercn-ai/qoderclicn@1.1.32，
// 并附 issue #3 取证：旧 website + 旧 client_id 会被授权页判"参数无效"）。勿改。
var realmConfigs = map[string]RealmConfig{
	"cn": {
		Name:      "国内版",
		OpenAPI:   "https://openapi.qoder.com.cn",
		Gateway:   "https://gateway.qoder.com.cn",
		Website:   "https://qoder.cn",
		ClientID:  "e883ade2-e6e3-4d6d-adf7-f92ceff5fdcb",
		Domain:    "qoder.com.cn",
		UserAgent: "QoderWork/1.1.64",
		// 官方 CN CLI 的授权链接**不带** redirect_uri；带上会被授权页拒绝。
		SendRedirectURI: false,
		NonceDashed:     true,
	},
	"intl": {
		Name:             "国际版",
		OpenAPI:          "https://openapi.qoder.sh",
		Gateway:          "https://api1.qoder.sh",
		Website:          "https://qoder.com",
		ClientID:         "e883ade2-e6e3-4d6d-adf7-f92ceff5fdcb",
		Domain:           "qoder.com",
		UserAgent:        "Qoder/1.1.64",
		GatewayFallbacks: []string{"https://api2.qoder.sh", "https://api3.qoder.sh"},
		SendRedirectURI:  false,
		NonceDashed:      false,
	},
}

// DefaultRealm 默认区域（国内版）。
const DefaultRealm = "cn"

// GetRealmConfig 取区域配置；未知区域回落默认。
func GetRealmConfig(realm string) RealmConfig {
	if c, ok := realmConfigs[realm]; ok {
		return c
	}
	return realmConfigs[DefaultRealm]
}

// GatewayHosts 推理用的网关主机候选（主选 + 官方故障切换）。
//
// ★ 签名只覆盖 path、不含 host，所以在这些主机之间切换**签名依然有效**
// —— 这是官方客户端 api1/api2/api3 容灾能工作的前提（见 SignPath）。
func GatewayHosts(realm string) []string {
	c := GetRealmConfig(realm)
	out := make([]string, 0, 1+len(c.GatewayFallbacks))
	out = append(out, c.Gateway)
	out = append(out, c.GatewayFallbacks...)
	return out
}

// ── 端点 ──────────────────────────────────────────────────────────────

const (
	// openapi 业务端点（纯 Bearer，无 COSY 签名）。
	EpDevicePoll    = "/api/v1/deviceToken/poll"
	EpDeviceRefresh = "/api/v1/deviceToken/refresh"
	EpUserInfo      = "/api/v1/userinfo"
	EpQuota         = "/api/v2/quota/usage"
	EpPlan          = "/api/v2/user/plan"
	// 签到：2026-10 起上游把每日签到改造成**通用 campaign**。旧的
	// daily-check-in 在当前国内版返回 status:DISABLED（永远不发奖），故以
	// campaigns 为准。查询/领取都必须带 Cosy-ClientType: 10，否则上游**静默**
	// 返回空列表（HTTP 200 {"campaigns":[]}，看似"活动未开放"实则被降级）。
	EpCheckinStatus = "/sash/api/v1/me/daily-check-in/status"
	EpCheckinClaim  = "/sash/api/v1/me/daily-check-in/claim"
	EpCampaigns     = "/sash/api/v1/me/campaigns"

	// 推理网关端点（COSY 签名；path 进签名、query 不进）。
	EpChatPath = "/algo/api/v2/service/pro/sse/agent_chat_generation"
	EpChat     = EpChatPath + "?FetchKeys=llm_model_result&AgentId=agent_common&Encode=1"
	EpModels   = "/algo/api/v2/model/list?Encode=1"
)

// CosyClientTypeCampaign 活动制签到要求的 Cosy-ClientType（缺它上游静默降级）。
const CosyClientTypeCampaign = "10"

// CheckinUnavailableStatuses 签到接口"本区域不存在"的 HTTP 状态码。
//
// 活动制 campaigns 接口在这些码下**不是错误**，而是"该区域没这套接口"——
// 国际版（qoder.sh）实测如此（参考实现 q_client.py:396 明写）。
// 命中时回退旧的 daily-check-in 流程（见 checkin.go 的 FetchCheckinStatus）。
var CheckinUnavailableStatuses = map[int]bool{404: true, 405: true, 410: true}

// ClaimAlreadyClaimed 旧 daily-check-in claim 响应里"已领"的语义标记。
//
// 旧接口用 `result == "ALREADY_CLAIMED"`（或 HTTP 409）表达"今日已领"，
// 与新接口的 replayed / SAME_PERSON_ALREADY_CLAIMED 不同 —— 两者都必须
// 归一为**成功**（否则每轮重试永远失败）。
const ClaimAlreadyClaimed = "ALREADY_CLAIMED"

// 活动制签到的语义标记（实测国内版 2026-10）。
const (
	ActionClaimBenefit   = "CLAIM_BENEFIT" // 只有它才可领奖励
	ClaimStatusClaimable = "CLAIMABLE"
	ClaimStatusClaimed   = "CLAIMED"
	ClaimStatusBlocked   = "BLOCKED"
	ClaimBlockedSameUser = "SAME_PERSON_ALREADY_CLAIMED"
	CheckinActivityName  = "Qoder 每日签到"
)

// ── 客户端常量 ────────────────────────────────────────────────────────

// ★ 这些是上游风控识别的依据，逐字取自参考实现（逆向自官方客户端）。勿改。
const (
	CosyVersion     = "1.1.64"
	CosyClientType  = "5"
	CosyClientIP    = "169.254.198.161" // 官方客户端的链路本地占位地址
	LoginVersion    = "v2"
	ClientUA        = "Go-http-client/2.0"
	DefaultUserType = "personal_professional_trial"

	// ServerPublicKeyPEM 服务端 RSA 公钥（逆向自官方客户端；只用于包裹会话 AES 密钥）。
	ServerPublicKeyPEM = `-----BEGIN PUBLIC KEY-----
MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQDA8iMH5c02LilrsERw9t6Pv5Nc
4k6Pz1EaDicBMpdpxKduSZu5OANqUq8er4GM95omAGIOPOh+Nx0spthYA2BqGz+l
6HRkPJ7S236FZz73In/KVuLnwI8JJ2CbuJap8kvheCCZpmAWpb/cPx/3Vr/J6I17
XcW+ML9FoCI6AOvOzwIDAQAB
-----END PUBLIC KEY-----`
)

// ── 自定义 Base64 变体（Qoder 专用）──────────────────────────────────
//
// 标准 base64 → 尾/中/首三段轮转 → 自定义字母表映射 → '=' 换成 '$'。
// 服务端按同一变换还原。**请求体必须用它编码**，发 JSON 不会被解析。
var (
	qoderStdAlphabet    = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	qoderCustomAlphabet = "_doRTgHZBKcGVjlvpC,@aFSx#DPuNJme&i*MzLOEn)sUrthbf%Y^w.(kIQyXqWA!"
	qoderPad            = "$"

	encTable [256]byte
	decTable [256]byte
)

func init() {
	// 编码表：std(含 '=') → custom(含 '$') 的字节映射。
	for i := 0; i < len(qoderStdAlphabet); i++ {
		encTable[qoderStdAlphabet[i]] = qoderCustomAlphabet[i]
	}
	encTable['='] = qoderPad[0]
	// 解码表：反向。
	for i := 0; i < len(qoderCustomAlphabet); i++ {
		decTable[qoderCustomAlphabet[i]] = qoderStdAlphabet[i]
	}
	decTable[qoderPad[0]] = '='
}

// QoderEncode 明文 → Qoder 自定义 Base64 变体（出站请求体格式）。
func QoderEncode(plain []byte) string {
	std := base64.StdEncoding.EncodeToString(plain)
	size := len(std)
	head := size / 3
	// R = S[n-a:] + S[a:n-a] + S[:a]
	rearranged := std[size-head:] + std[head:size-head] + std[:head]
	out := make([]byte, len(rearranged))
	for i := 0; i < len(rearranged); i++ {
		out[i] = encTable[rearranged[i]]
	}
	return string(out)
}

// QoderDecode QoderEncode 的逆运算（测试/调试用）。
//
// 正向 R = S[n-a:] + S[a:n-a] + S[:a]，逆向 S = R3 + R2 + R1。
func QoderDecode(encoded string) ([]byte, error) {
	std := make([]byte, len(encoded))
	for i := 0; i < len(encoded); i++ {
		c := decTable[encoded[i]]
		if c == 0 {
			return nil, fmt.Errorf("qoder decode: 非法字符 %q", encoded[i])
		}
		std[i] = c
	}
	size := len(std)
	head := size / 3
	// r1 = R[:a] 实际是 S 的尾部；按逆向重排。
	r1, r2, r3 := std[:head], std[head:size-head], std[size-head:]
	return base64.StdEncoding.DecodeString(string(r3) + string(r2) + string(r1))
}

// ── 签名 ──────────────────────────────────────────────────────────────

// SignPath 签名路径：URL 的 path，**去掉 /algo 前缀**（query 不参与签名）。
//
// ★ 这一点是"国际版 api1/api2/api3 之间切主机不影响签名有效性"的原因。
func SignPath(rawURL string) string {
	p := rawURL
	if i := indexByte(p, '?'); i >= 0 {
		p = p[:i]
	}
	// 去 scheme://host，保留 path。
	if i := indexStr(p, "://"); i >= 0 {
		p = p[i+3:]
		if j := indexByte(p, '/'); j >= 0 {
			p = p[j:]
		} else {
			p = "/"
		}
	}
	if p == "" {
		p = "/"
	}
	if len(p) >= 5 && p[:5] == "/algo" {
		p = p[5:]
	}
	if p == "" {
		p = "/"
	}
	return p
}

// CosySignature md5(payload_b64 \n cosy_key \n date \n body \n path) 十六进制。
func CosySignature(payloadB64, cosyKey, date, body, path string) string {
	raw := payloadB64 + "\n" + cosyKey + "\n" + date + "\n" + body + "\n" + path
	sum := md5.Sum([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// ── 小工具（避免为几处字符串操作引入 strings 依赖之外的东西）──────────

func indexByte(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}

func indexStr(s, sub string) int {
	n, m := len(s), len(sub)
	if m == 0 {
		return 0
	}
	for i := 0; i+m <= n; i++ {
		if s[i:i+m] == sub {
			return i
		}
	}
	return -1
}

// nowUnix 当前 Unix 秒（抽出来便于测试注入时间）。
var nowUnix = func() int64 { return time.Now().Unix() }
