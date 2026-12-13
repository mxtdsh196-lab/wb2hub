package xiaohuanxiong

// classify.go 错误分级（3.77）。
//
// ── 为什么必须分级 ─────────────────────────────────────────────────
//
// 主循环拿到失败会做三件事之一：换号重试 / 冷却这个号 / 直接返回给用户。
// 判错会把好账号喂进冷却，或把「模型名拼错」当成「账号失效」全池轮一遍。
// 项目历史上踩过两次：413 归 ErrClient 导致 14 个号连续重试（3.70），
// 以及 11140 同时承载「封号」与「模型限流」两种语义（2.x）。
//
// ── 小浣熊的五个语义 ───────────────────────────────────────────────
//
//	auth   200003/200004/HTTP401/AUTH_*  → 凭证失效，标记待重登
//	rate   200108                         → 瞬时并发/频率，短退避（45s）
//	rate   200109 / 「非官方客户端」      → 通道限制，长静默（2h，错峰重探）
//	quota  积分不足                       → 冷却到次日（换号有意义：别的号还有分）
//	model  模型不存在                     → **不换号**（与账号无关）
//	other  其余（5xx/解析失败）           → 记一笔但不处置
//
// rate 的两档必须分开：200108 是「现在人多，等会儿就好」（45s 就够），
// 200109 是「你被判成非官方客户端」（要等窗口过去，2h）。混成一档会让
// 200108 的号白白静默两小时，用户看到的就是「号全废了」。

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// Kind 错误分类（与 upstream.ErrKind 的语义对齐，但不直接依赖那个包，
// 避免本包被 upstream 的改动牵连）。
type Kind int

const (
	// KindOther 与账号关系不明。
	KindOther Kind = iota
	// KindAuth 凭证失效。
	KindAuth
	// KindRate 限流 / 风控（短退避）。
	KindRate
	// KindRateLong 通道限制（长静默）。
	KindRateLong
	// KindQuota 积分 / 余额不足。
	KindQuota
	// KindModel 模型不存在（与账号无关）。
	KindModel
	// KindBadParams 请求体本身有问题（换号无用）。
	KindBadParams
)

func (k Kind) String() string {
	switch k {
	case KindAuth:
		return "auth"
	case KindRate:
		return "rate"
	case KindRateLong:
		return "rate_long"
	case KindQuota:
		return "quota"
	case KindModel:
		return "model"
	case KindBadParams:
		return "bad_params"
	}
	return "other"
}

// Retryable 换号重试**是否可能成功**。
//
// model / bad_params 换号也没用 —— 请求本身有问题。返回 true 会让主循环
// 把整个池子轮一遍，每次都是同样的错，用户看到的是"卡住几十秒然后失败"。
func (k Kind) Retryable() bool {
	switch k {
	case KindAuth, KindRate, KindRateLong, KindQuota:
		return true
	}
	return false
}

// Penalize 是否该给这个账号记一次失败（影响冷却/降权）。
//
// model / bad_params 是**请求**的问题，罚号等于冤枉好号。
func (k Kind) Penalize() bool {
	switch k {
	case KindAuth, KindRate, KindRateLong, KindQuota:
		return true
	}
	return false
}

// Classify 把一次失败归到五类里。
//
// err 可以是 *Error（业务信封）或任意 error（网络层）。
func Classify(err error) Kind {
	if err == nil {
		return KindOther
	}
	var xe *Error
	if !errors.As(err, &xe) {
		// 网络层失败（超时/连接拒绝）：与账号关系不明，记一笔不处置。
		return KindOther
	}
	return classifyParts(xe.Status, xe.Code, xe.Message, xe.Raw)
}

func classifyParts(status int, code any, msg, raw string) Kind {
	text := strings.ToLower(msg + " " + raw)
	cs := codeString(code)

	// ── 凭证失效 ──────────────────────────────────────────────────
	if status == http.StatusUnauthorized || cs == "200003" || cs == "200004" {
		return KindAuth
	}
	if strings.Contains(text, "auth_access_token") || strings.Contains(text, "authorization_empty") {
		return KindAuth
	}
	// 业务码是 AUTH_ 开头（如 AUTH_ACCESS_TOKEN_MISSING）。
	if strings.Contains(strings.ToUpper(raw), "AUTH_") {
		return KindAuth
	}

	// ── 通道限制（长静默）──────────────────────────────────────────
	// 200109 = 非官方客户端 / 临时限制使用。要等 2h 窗口。
	if cs == "200109" || strings.Contains(text, "非官方客户端") ||
		strings.Contains(text, "临时限制使用") {
		return KindRateLong
	}

	// ── 限流（短退避）──────────────────────────────────────────────
	// 200108 = 瞬时并发人数多 / 频率高。45s 就够。
	if status == http.StatusTooManyRequests || cs == "200108" ||
		strings.Contains(text, "200108") || strings.Contains(text, "rate limit") ||
		strings.Contains(text, "too many requests") {
		return KindRate
	}

	// ── 积分不足 ──────────────────────────────────────────────────
	if strings.Contains(text, "积分不足") || strings.Contains(text, "余额不足") ||
		strings.Contains(text, "insufficient") || strings.Contains(text, "not enough points") ||
		strings.Contains(text, "points not enough") || strings.Contains(text, "quota") {
		return KindQuota
	}

	// ── 模型不存在 ────────────────────────────────────────────────
	if cs == "100004" || strings.Contains(text, "param model unsupport") {
		return KindModel
	}
	if (status == http.StatusNotFound || status == http.StatusBadRequest) &&
		strings.Contains(text, "model not found") {
		return KindModel
	}

	// ── 请求体本身有问题 ──────────────────────────────────────────
	if status == http.StatusRequestEntityTooLarge ||
		strings.Contains(text, "request entity too large") {
		return KindBadParams
	}
	if cs == "11101" || cs == "11133" {
		return KindBadParams
	}

	// ── 边缘层 403 ────────────────────────────────────────────────
	// 实测：服务器 IP 打 /points/v1/balance 会被 WAF 拦成空 body 403，
	// 而同一 token 的 chat 仍然 200。这种不能判死账号，否则整池误判。
	if status == http.StatusForbidden {
		if strings.Contains(text, "auth") || strings.Contains(text, "token") ||
			strings.Contains(text, "expired") || strings.Contains(text, "凭证") {
			return KindAuth
		}
		return KindOther
	}
	return KindOther
}

// codeString 把 any 型的 code 归一成字符串（数字可能被解析成 float64）。
func codeString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(x)
	case float64:
		// 避免 200108.000000 这种输出
		return strings.TrimSuffix(strings.TrimSuffix(
			jsonNumber(x), ".0"), ".")
	case int:
		return jsonNumber(float64(x))
	case json.Number:
		return x.String()
	}
	return ""
}

func jsonNumber(f float64) string {
	b, err := json.Marshal(f)
	if err != nil {
		return ""
	}
	return string(b)
}

// LongSilence 通道限制的建议静默时长。
//
// 200109 取 2h 左右并**加随机抖动**：全池同一秒醒来会再次被一起判成非官方
// 客户端，形成「每 2 小时集体被拒一次」的怪圈。参考实现在这里用了
// 7200~7800s 的错峰区间，理由一致。
func LongSilence(seed int64) int {
	base := 7200
	jitter := int(seed%601) - 300 // ±300s
	if jitter < 0 {
		jitter = -jitter
	}
	return base + jitter
}

// ShortSilence 限流的建议退避秒数（200108）。
//
// 45s 是参考实现实测出来的：这类限制是"瞬时并发"，不是"惩罚窗口"，
// 退避太久反而让好号闲置。
const ShortSilence = 45
