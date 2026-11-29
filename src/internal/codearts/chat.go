package codearts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"workbuddy2api/internal/auth"
)

// maasTypeBenefitModels benefit（免费额度）模型：chat 请求必须携带
// maas_type: benefit 头且参与 SDK-HMAC-SHA256 签名，否则后端返回
// InferHub.002002009.404 "model is not registered"（对齐上游 llm-adapter.ts）。
var maasTypeBenefitModels = map[string]bool{"glm-5.3-flash": true}

// CodeArts 静态模型兜底表（上游动态拉取失败时 /v1/models 回落，不编造字段）。
var defaultModels = []string{
	"GLM-5.2", "GLM-5.1", "GLM-5",
	"glm-5.3-flash",
	"openpangu-2.0-flash", "openpangu-2.0-pro",
	"deepseek-v4-flash", "deepseek-v4-pro",
}

// 模型上下文窗口（最大合并请求+响应 token 数，对齐上游 CONTEXT_WINDOWS）。
var contextWindows = map[string]int64{
	"GLM-5.2":           202752,
	"glm-5.3-flash":     1048576,
	"deepseek-v4-flash": 1048576,
	"deepseek-v4-pro":   1048576,
}

// Queue 状态响应（/api/v1/queue/status）。
type QueueStatus struct {
	Status        string `json:"status"`         // waiting / working / error / queue_full
	QueuePosition int64  `json:"queuePosition"`  // 排队位置
	Message       string `json:"message"`
}

// chatPayload 构造 CodeArts chat/completions 请求体（对齐上游 stream() body）：
// model/messages/stream/prompt_cache_key/include/reasoning_summary/tool_stream/max_tokens。
func chatPayload(body []byte, model string) ([]byte, error) {
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return nil, fmt.Errorf("codearts: parse request body: %w", err)
	}
	obj["model"] = model
	obj["stream"] = true
	// max_tokens：显式传入优先，未设置默认 65536（上游参考实现 e2e 实测：
	// 65536 可用，131072 反而触发空流被后端拒绝）。
	if _, ok := obj["max_tokens"]; !ok {
		obj["max_tokens"] = 65536
	}
	// prompt_cache_key 让服务端启用前缀缓存并在 usage 中返回 cached_tokens。
	if _, ok := obj["prompt_cache_key"]; !ok {
		obj["prompt_cache_key"] = newSessionID()
	}
	// include/reasoning_summary 对齐 Rust 端 CodeArtsExtraFields：
	// 让服务端返回加密 reasoning 内容与摘要。
	if _, ok := obj["include"]; !ok {
		obj["include"] = []string{"reasoning.encrypted_content"}
	}
	if _, ok := obj["reasoning_summary"]; !ok {
		obj["reasoning_summary"] = "auto"
	}
	// tool_stream=true 让后端将超大工具调用参数分段流式传输。
	if _, ok := obj["tool_stream"]; !ok {
		obj["tool_stream"] = true
	}
	return json.Marshal(obj)
}

// newSessionID 随机 32 位十六进制会话 ID（prompt_cache_key 用）。
func newSessionID() string {
	buf := make([]byte, 16)
	randRead(buf)
	return hexEncode(buf)
}

// isAuthError 判断 HTTP 错误是否表示凭据已失效（APIG.0602 / 401 / 403），
// 可通过 refresh_token 续期后重试。
func isAuthError(status int, body string) bool {
	if status == 401 || status == 403 {
		return true
	}
	return strings.Contains(body, "APIG.0602") ||
		strings.Contains(body, "invalid token") ||
		strings.Contains(body, "token expired") ||
		strings.Contains(body, "token is invalid")
}

// isQueueError 判断 HTTP 400 错误体是否表示 CodeArts 并发排队限流（TM.00001041 等）。
func isQueueError(status int, body string) bool {
	if status != 400 {
		return false
	}
	return strings.Contains(body, "TM.00001041") ||
		strings.Contains(body, "peak usage") ||
		strings.Contains(body, "try again after") ||
		strings.Contains(body, "peak hours") ||
		strings.Contains(body, "high demand") ||
		strings.Contains(body, "too many requests")
}

// isSseQueueErrorCode 判断 SSE 流内 error_code 是否属于可重试的排队/限流错误
//（CodeArts 以 HTTP 200 + SSE 内嵌 error_code 返回这类错误，如
// InferHub.ModelArts.81111.429 TPM 超限）。
// 导出面：server 层 SSE 消费用；包内 isSseQueueErrorCode 同义。
func IsSseQueueErrorCode(code string) bool {
	return code == "TM.00001041" ||
		strings.Contains(code, "81111") ||
		strings.Contains(code, "TPM") ||
		strings.Contains(code, "429") ||
		strings.Contains(code, "rate limit") ||
		strings.Contains(code, "rate_limit") ||
		strings.Contains(code, "too many requests") ||
		strings.Contains(code, "排队") ||
		strings.Contains(code, "限流")
}

// QueryQueueStatus 查询排队状态端点（TM.00001041 / 排队限流后调用）。
// 端点不可达/解析失败返回 nil（调用方按原错误分类处理，不拖成排队等待）。
func (m *Manager) QueryQueueStatus(ctx context.Context, c *Credential, model string) *QueueStatus {
	if !c.Usable() {
		return nil
	}
	url := QueueStatusBase + "?model=" + model
	resp, err := m.signedRequest(ctx, "GET", url, c, nil, snapHeaders(), nil)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var st QueueStatus
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return nil
	}
	return &st
}

// chatRaw SSE事件（对齐上游 consumeSse解析目标）。
//
// ★3.18：新增 Usage字段。
//
//此前这里连 usage都没有，于是 codearts域在 metrics里**完全不存在**——
//既无 token也无 credit也无"请求了几次"的痕迹（daily[].by_model里
//连这个 key都不会出现）。面板"模型用量"永远看不到 codearts，
//看起来像"没用过"，实际是"从来没记"。
//
//codearts是 OpenAI兼容上游（text/finish_reason都是 OpenAI字段名），
//所以 usage也按 OpenAI的字段名解。缺失时保持 nil，不当成0。
type chatRaw struct {
	Text string `json:"text"`
	ErrorCode string `json:"error_code"`
	ErrorMsg string `json:"error_msg"`
	FinishReason string `json:"finish_reason"`
	Usage *chatUsage `json:"usage,omitempty"`
}

// chatUsage codearts上游的 usage（OpenAI字段名）。
type chatUsage struct {
	PromptTokens int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens int `json:"total_tokens"`
	PromptCacheHitTokens int `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens int `json:"prompt_cache_miss_tokens"`
}

// ChatStream 发起 chat/completions 请求并返回 SSE 流原始 reader。
// 返回 (reader, status, respBody, err)：200 时 reader 为 SSE 流（调用方
// 自行按 chatRaw 结构解析 text/error_code 事件）；非 200 时 respBody 为错误体。
//
// 排队/限流处理（对齐上游 runner.rs 策略）：调用方检测到排队信号后延迟重试，
// 本方法只负责单次请求，不做内部重试循环（重试决策权在 server 层，保持
// 轮转/换号语义统一）。
func (m *Manager) ChatStream(ctx context.Context, c *Credential, body []byte, model string) (io.ReadCloser, int, []byte, error) {
	if !c.Usable() {
		return nil, 0, nil, fmt.Errorf("codearts: credential not usable (re-login required)")
	}
	payload, err := chatPayload(body, model)
	if err != nil {
		return nil, 0, nil, err
	}
	chatURL := ChatAPIBase + "/chat/completions"
	// maas_type: benefit 头参与签名（glm-5.3-flash 必需）。
	extra := map[string]string{}
	if maasTypeBenefitModels[strings.ToLower(model)] {
		extra["maas_type"] = "benefit"
	}
	headers, err := SignRequestHuawei(c.AccessKeyID, c.SecretAccessKey, c.SecurityToken, "POST", chatURL, payload, extra)
	if err != nil {
		return nil, 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", chatURL, bytes.NewReader(payload))
	if err != nil {
		return nil, 0, nil, err
	}
	for k, v := range headers {
		if k != "Host" {
			req.Header[k] = v
		}
	}
	// 签名后追加（不参与签名计算）：对齐上游 attributionHeaders + lang。
	// Chat-Id/Session-Id 每请求新生成（上游同款：crypto.randomUUID 去连字符）。
	req.Header.Set("Chat-Id", newSessionID())
	req.Header.Set("Session-Id", newSessionID())
	req.Header.Set("lang", "en")
	req.Header.Set("Accept", "text/event-stream")

	resp, err := m.HTTP.Do(req)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("codearts: chat transport: %w", err)
	}
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		errBody, _ := io.ReadAll(resp.Body)
		return nil, resp.StatusCode, errBody, fmt.Errorf("codearts: chat HTTP %d", resp.StatusCode)
	}
	return resp.Body, resp.StatusCode, nil, nil
}

// ChatQueueRetryable 报告 chat 错误是否应进入排队重试流程（供 server 层调用）：
// TM.00001041 / 排队限流文案 / SSE 内排队错误码。
func ChatQueueRetryable(status int, body string) bool {
	return isQueueError(status, body)
}

// ChatAuthRetryable 报告 chat 错误是否应先刷新凭据再重试（供 server 层调用）。
func ChatAuthRetryable(status int, body string) bool {
	return isAuthError(status, body)
}

// ParseSseEvent 解析单个 SSE 事件的 chatRaw 结构（text/error_code）。
// 事件形如 data: {"text":"...","error_code":"..."}；空事件返回零值。
func ParseSseEvent(data []byte) chatRaw {
	var ev chatRaw
	_ = json.Unmarshal(data, &ev)
	return ev
}

// UsageOf解析一帧 SSE的 usage（3.18）。
//
//为什么单独导出而不是让 server层直接读 chatRaw：chatRaw是包私有的，
//跨包拿不到字段。而这个包对外只承诺"给原始 reader、由调用方解析"
//（见 ChatStream注释），所以这里补一个最小的解析入口，不动既有契约。
//
//返回 (prompt, completion, cacheHit, cacheMiss, ok)：
// ok=false表示这帧**没有** usage（不是"usage为0"）——调用方据此保持
//聊天统计的 toks<0哨兵，不把"没观测到"写成"测得0"。
func UsageOf(data []byte) (prompt, completion, cacheHit, cacheMiss int, ok bool) {
	var ev struct {
		Usage *chatUsage `json:"usage"`
	}
	if json.Unmarshal(data, &ev) != nil || ev.Usage == nil {
		return 0,0,0,0, false
	}
	return ev.Usage.PromptTokens, ev.Usage.CompletionTokens,
		ev.Usage.PromptCacheHitTokens, ev.Usage.PromptCacheMissTokens, true
}

// isAuthRealmAlias 编译期对齐（Realm()==codearts 的账号才走本包认证链）。
// 供测试与接线校验引用；生产在 server 层按 resolveModel realm 分流。
func isAuthRealmAlias(a *auth.Auth) bool { return a.Realm() == "codearts" }