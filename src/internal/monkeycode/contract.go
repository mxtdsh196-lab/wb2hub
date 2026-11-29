// Package monkeycode MonkeyCode（长亭百智云）上游客户端。
//
// 协议来源：官方后端开源仓库 chaitin/MonkeyCode（5393★）的 Go源码 +
// 2026-11-27对 .com/.net两站的逐项实测。
//
// 与其它域的关键差异：
//
// - **认证是浏览器 Cookie**（`monkeycode_ai_session`），不是 OAuth：服务端
// Redis session、**固定 TTL不滑动、没有 refresh端点**。到期只能重新登录，
// 或用 `POST /api/v1/users/password-login {email,password,captcha_token}`
// 换一个全新会话（线上 captcha_enabled=true，token需解 Cap.js PoW）。
//
// - **对话不是 SSE，而是"建任务 + WebSocket"**：
//
//	POST /api/v1/users/tasks {content,host_id,image_id,model_id,repo,resource,cli_name,task_type}
//	→ task_id → wss /api/v1/users/tasks/stream?id=<tid>&mode=develop
//
// 事件形如 {type,data(base64),kind,seq,timestamp}；正文在
// task-running → update.sessionUpdate=agent_message_chunk → content.text。
//
// - **模型必须先查目录拿 UUID**，且账号只能用自己档位的模型：
// 传无权模型不会报"没有权限"，而是流内 `llm_call_retry:模型不存在或无权访问`。
// 免费/basic账号实测只有 `monkeycode-basic/*`可用（.com8个 / .net4个）。
//
// - **一次只能跑一个任务**：已有 processing任务时再建返回 code=10811，
// 必须先 `PUT /tasks/stop {"id":"..."}`。
package monkeycode

// 两套站点（国内/国际），端点路径相同、域名不同，模型清单与额度政策不同。
const (
	HostCN   = "https://monkeycode-ai.com"
	HostIntl = "https://monkeycode-ai.net"
)

// OAuth/会话相关。
const (
	// CookieName会话 Cookie名（实测两站同名；参考仓库写的 nebula_session是旧名）。
	CookieName = "monkeycode_ai_session"
	// PublicHostID公共主机特殊值：传它由平台挑一台（life上限3小时）。
	PublicHostID = "public_host"
	// CliNameOpenCode CLI（任务创建必填，实测传 opencode正常）。
	CliName = "opencode"
	// TaskTypeDevelop默认任务类型。
	TaskTypeDevelop = "develop"
)

// 端点（全部来自后端源码 +实测）。
const (
	EpStatus          = "/api/v1/users/status"
	EpWallet          = "/api/v1/users/wallet"
	EpCheckin         = "/api/v1/users/wallet/checkin"
	EpTransactions    = "/api/v1/users/wallet/transaction"
	EpSubscription    = "/api/v1/users/subscription"
	EpModelsAvailable = "/api/v1/users/models/available"
	EpImages          = "/api/v1/users/images"
	EpTasks           = "/api/v1/users/tasks"
	EpTasksStop       = "/api/v1/users/tasks/stop"
	EpTasksStream     = "/api/v1/users/tasks/stream"

	// Cap.js PoW验证码（公开端点，无需登录）。
	EpCaptchaChallenge = "/api/v1/public/captcha/challenge"
	EpCaptchaRedeem    = "/api/v1/public/captcha/redeem"

	// EpPasswordLogin用"邮箱+密码+验证码"换全新会话（等效 refresh）。
	EpPasswordLogin = "/api/v1/users/password-login"
)

// 错误码（实测）。
const (
	// CodeTaskBusy已有 processing任务时再建任务。
	CodeTaskBusy = 10811
)

// ErrKind错误类别，与网关其它域同族（server层再映射到 upstream.ErrKind）。
type ErrKind int

const (
	ErrNone ErrKind = iota
	// ErrSessionDead Cookie失效（401/403）。
	ErrSessionDead
	// ErrTaskBusy已有任务在跑（10811）→应 stop后重试。
	ErrTaskBusy
	// ErrNoCredit余额不足（流内 "Payment Required: Insufficient credits"）。
	ErrNoCredit
	// ErrModelNotAllowed模型无权（流内"模型不存在或无权访问"）。
	ErrModelNotAllowed
	ErrSoftRate
	ErrServer
	ErrClient
)

func (k ErrKind) String() string {
	switch k {
	case ErrSessionDead:
		return "session_dead"
	case ErrTaskBusy:
		return "task_busy"
	case ErrNoCredit:
		return "no_credit"
	case ErrModelNotAllowed:
		return "model_not_allowed"
	case ErrSoftRate:
		return "soft_rate"
	case ErrServer:
		return "server"
	case ErrClient:
		return "client"
	default:
		return "none"
	}
}

// Error上游错误。
type Error struct {
	Kind   ErrKind
	Status int
	Msg    string
}

func (e *Error) Error() string {
	return e.Kind.String() + ": " + e.Msg
}
