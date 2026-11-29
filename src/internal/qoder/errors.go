// errors.go Qoder 上游错误分类。
//
// 与 trae 的 ErrKind 同族，但**分类依据不同**：参考实现明确记录
// 「Qoder 没有观测到 CB/TRAE 那套 1005/6004/11102 业务码」—— 它在**流内**用
// 信封里的 `statusCodeValue` 表达 HTTP 状态语义，故按状态码分类。
package qoder

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// ErrKind 错误类别（pool 据此决定冷却时长）。
type ErrKind int

const (
	ErrNone        ErrKind = iota
	ErrPlanLimit           // 配额/权益不足（硬冷却）
	ErrSoftRate            // 429 → 短冷却
	ErrSessionDead         // 401/403 → 凭证失效，需重新登录
	ErrNotFound            // 404 → 短冷却，不累计
	ErrServer              // 5xx
	ErrClient              // 其它 4xx
)

func (k ErrKind) String() string {
	switch k {
	case ErrPlanLimit:
		return "plan_limit"
	case ErrSoftRate:
		return "soft_rate"
	case ErrSessionDead:
		return "session_dead"
	case ErrNotFound:
		return "not_found"
	case ErrServer:
		return "server"
	case ErrClient:
		return "client"
	default:
		return "none"
	}
}

// Error 带分类的上游错误。
type Error struct {
	Kind    ErrKind
	Status  int
	Message string
}

func (e *Error) Error() string {
	// 与 trae 同款：**HTTP 200 不打印状态码** —— 200 只出现在"业务层拒绝"，
	// 把成功码当错误信息展示会让人误判为"接口/网络搞错了"。
	if e.Status == http.StatusOK {
		return fmt.Sprintf("qoder upstream %s: %s", e.Kind, e.Message)
	}
	return fmt.Sprintf("qoder upstream %s (http %d): %s", e.Kind, e.Status, e.Message)
}

// classifyStatus 按 HTTP 状态码分类。
func classifyStatus(status int) ErrKind {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		// 401/403：Qoder 的 403 也常是"签名/凭证无效"而非限流，按需重新登录处理。
		return ErrSessionDead
	case status == http.StatusTooManyRequests:
		return ErrSoftRate
	case status == http.StatusNotFound:
		return ErrNotFound
	case status >= 500:
		return ErrServer
	case status >= 400:
		return ErrClient
	}
	return ErrNone
}

// nodeFailureMarkers 上游把**自身节点执行故障**也包成 400 的标记。
//
// 参考实现注释：`[FAIL]node:… msg:Execution failed` 这类是上游节点问题，
// 不是我们的请求错 —— 归为模型级瞬时故障（可重试换号），不能罚账号。
var nodeFailureMarkers = []string{"[FAIL]node:", "Execution failed"}

// ClassifyBody 结合状态码与响应体判定错误类别。
//
// 顺序有意：节点故障标记判定**先于**状态码 —— 它虽然包成 400，但性质是
// 上游瞬时故障，按 4xx 处理会误罚账号（同 trae 的 1005 判定先于状态码）。
func ClassifyBody(status int, body string) ErrKind {
	for _, m := range nodeFailureMarkers {
		if strings.Contains(body, m) {
			return ErrServer // 瞬时故障：可换号重试，不罚
		}
	}
	// 配额类文案（大小写不敏感）。
	lower := strings.ToLower(body)
	for _, m := range []string{"quota", "insufficient", "credit", "limit exceeded", "exceeded"} {
		if strings.Contains(lower, m) && status >= 400 {
			return ErrPlanLimit
		}
	}
	// ★ 3.12：403 在 qoder 上**不止一种含义**，不能一律判 session dead。
	//
	// 实测 + 上游协议文档（github broken-air/qoder2api-skill references/
	// qoder-protocol.md，「网关行为」节）：
	//
	//	403 code 10605  → p3(免费)模型排队忙，带 retryAfterSeconds/waitTime
	//	403 code 103    → request_id 重复（重放保护），换新 UUID 重试即可
	//	403 code 105    → "Login expired"
	//
	// 而 105 也不等于「凭证死了」。实测（2026-10-24，wslim / 01a144d0）：
	//
	//	- 判死时刻前后，同一 access_token 读积分 /api/v2/quota/usage 完全正常
	//	  （ok:true, credits:846）—— 说明 Bearer 那一层是活的；
	//	- revive 后连打 6 次对话全部成功 —— 说明不是持续失效，是**偶发**；
	//	- 面板显示的 "12153 session dead" 是 WorkBuddy 的错误码，qoder 域
	//	  根本不产 12153（grep 确认），真实错误是 code=105。
	//
	// 读积分走裸 Authorization: Bearer，对话走 COSY 全套签名（cosy-key /
	// cosy-machinetoken / cosy-date / DPoP）。105 拒绝的是 COSY 会话层，
	// 而那一层会自己恢复。把它计入 sessionDeadFails 并连判 3 次就永久
	// disabled，等于用偶发抖动换一个号的死刑。
	//
	// 处置：105 归 ErrServer（瞬时故障：换号重试，不计入判死）。
	// 真正的凭证失效仍走 ErrSessionDead —— 那种情况下刷新/重登才有意义。
	if status == http.StatusForbidden {
		switch qoderCode(body) {
		case "105":
			return ErrServer // Login expired：COSY 会话抖动，可自愈
		case "103", "10605":
			return ErrServer // 重放保护 / 排队忙：换号或换 UUID 重试
		}
	}
	return classifyStatus(status)
}

// qoderCode 从错误体里取顶层 `code` 字段（qoder 用字符串数字，如 "105"）。
//
// 宽容解析：不是合法 JSON、或 code 缺失/非字符串，一律返回 ""（交给
// classifyStatus 的兜底判断），不因为解析失败而改变分类。
func qoderCode(body string) string {
	var probe struct {
		Code json.RawMessage `json:"code"`
	}
	if err := json.Unmarshal([]byte(body), &probe); err != nil || len(probe.Code) == 0 {
		return ""
	}
	// code 可能是 "105"（字符串）或 105（数字），两种都认。
	s := strings.Trim(string(probe.Code), `"`)
	return strings.TrimSpace(s)
}

// Retryable 该错误是否值得换号重试。
//
// 会话失效/配额不足换号无意义（换号也一样）；限流与服务端故障值得重试。
func Retryable(k ErrKind) bool {
	switch k {
	case ErrSoftRate, ErrServer, ErrNotFound:
		return true
	}
	return false
}

// Penalize 该错误是否应计入账号连败/冷却。
//
// ★ 与 trae 同纪律：**不罚"不是账号的错"**。
//   - ErrNone/ErrClient：请求本身的问题，不是账号坏；
//   - ErrPlanLimit：账号权益不足是**状态**不是故障（罚了也不会变好，只会误伤）。
//
// 只有真实的账号侧故障（会话失效、服务端持续 5xx）才计。
func Penalize(k ErrKind) bool {
	switch k {
	case ErrServer, ErrSessionDead:
		return true
	}
	return false
}
