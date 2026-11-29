// Package minimax MiniMax Code（agent.minimax.io / agent.minimax.cn）上游客户端。
//
// 协议来源：官方开源 CLI（github.com/MiniMax-AI/minimax-code，MIT）的 oauth-core /
// agent-runtime包，加上对真实上游的逐项实测（2026-11-25全链路200）。
//
// 与其它域的关键差异：
//
// - **认证走 OAuth Bearer**，不是 query里的 token。实测四变体对照：query里放
// access_token /放 JWT /完全不放，只要 Authorization头正确，三者都200。
// 所以这里只用 Bearer，URL里不带 token（少一处泄漏面）。
//
// - **每个请求必须签名**：x-timestamp / x-signature / yy三个头，缺一个就是
// 空 body的401——与「token失效」不可区分，排障时极易误判。
//
// - **query参数顺序是协议的一部分**：yy是对完整 URL做的 MD5，重排即失效。
// 因此参数按字面量数组拼接，绝不用 url.Values（它按键排序）。
//
// - **聊天与签到的 query不是同一套**：聊天21项；签到签名21项、请求20项
// （多 op_ticket、少 region），且签到要求签名 URL含 op_ticket=undefined而
// 实际请求不含。两套都**不带 access_token**（实测放不放都200）。
package minimax

// 上游主机。两套域名分工明确，**不可互换**：
//
//	agent.minimax.cn —— userinfo / agent列表 / config /建会话 /签到
//	agent-stream.minimax.cn ——发消息（SSE）
//
// 把发消息发到 agent域上也能通，但那是另一个入口：能回话、不挂渲染工具。
const (
	HostAgentCN  = "https://agent.minimax.cn"
	HostStreamCN = "https://agent-stream.minimax.cn"

	HostAgentIntl  = "https://agent.minimax.io"
	HostStreamIntl = "https://agent-stream.minimax.io"
)

// OAuth端点（account域）。
const (
	HostAccountCN   = "https://account.minimax.cn"
	HostAccountIntl = "https://account.minimax.io"

	PathDeviceCode = "/oauth2/device/code"
	PathToken      = "/oauth2/token"
	PathRevoke     = "/oauth2/revoke"
)

// OAuth客户端参数（官方 CLI公开常量）。
const (
	OAuthClientID = "mcode-public"
	OAuthScope    = "agent.default"
	OAuthAudience = "agent-backend"

	// GrantTypeDeviceCode RFC8628设备码授权。
	GrantTypeDeviceCode = "urn:ietf:params:oauth:grant-type:device_code"
	GrantTypeRefresh    = "refresh_token"
)

// 业务端点。
const (
	PathUserInfo   = "/v1/api/user/info"
	PathAgentList  = "/minimax-cloud/api/v1/agent"
	PathConfig     = "/minimax-cloud/api/v1/config"
	PathSessionFmt = "/minimax-cloud/api/v1/agent/%s/session" // %s = agent_id
	PathMessageFmt = "/minimax-cloud/api/v1/session/%s/message"

	PathSigninStatus = "/minimax-cloud/api/v1/signin/status"
	PathSigninClaim  = "/minimax-cloud/api/v1/signin/claim"
	PathCredit       = "/matrix/api/v1/commerce/get_membership_info"
)

// signatureSalt前端 bundle里硬编码的静态盐。
//
// 它是**协议常量而非密钥**：随前端一起下发，任何浏览器都能读到。上游若更换，
// 本包所有请求会立刻400/401，届时需要重新从前端 bundle提取。
const signatureSalt = "I*7Cf%WZ#S&%1RlZJ&C2"

// signatureSuffix拼在 yy摘要末尾的固定串。
const signatureSuffix = "ooui"

// 签到相关状态值（实测语义）。
const (
	SigninDayUnclaimed = 1 //未领
	SigninDayClaimed   = 3 //已领

	SigninClaimOK        = 1 //首次领取成功
	SigninClaimDuplicate = 2 //今天已领（幂等，不是错误）
)

// ErrKind错误类别。与 qoder/trae同族，pool据此决定冷却策略。
type ErrKind int

const (
	ErrNone ErrKind = iota
	// ErrHardCredit积分不足（50110 insufficient balance）→长冷却到次日。
	//这是本域最常见的「正常失败」：免费账号每天签到得400分，用完当天就没额度。
	ErrHardCredit
	ErrSoftRate    //429 →短冷却
	ErrSessionDead //401/403且能确认是凭证问题 →需重新授权
	ErrServer      //5xx
	ErrClient      //其它4xx（参数/签名错误）
)

func (k ErrKind) String() string {
	switch k {
	case ErrHardCredit:
		return "hard_credit"
	case ErrSoftRate:
		return "soft_rate"
	case ErrSessionDead:
		return "session_dead"
	case ErrServer:
		return "server"
	case ErrClient:
		return "client"
	default:
		return "none"
	}
}

// 上游错误码（实测）。
const (
	// CodeCreditsExhausted50110：积分不足。出现在 SSE的 agent_message.msg_content里，
	//形如 "50110:insufficient balance (1008)"，HTTP状态仍是200。
	CodeCreditsExhausted = 50110

	// StatusCodeSessionExpired业务信封里的会话过期码。
	StatusCodeSessionExpired = 1022100011
)
