package xiaohuanxiong

// chat.go 对话转发（3.77）。
//
// ── 这一层几乎是纯透传，但有三个必须动的地方 ───────────────────────
//
//  1. **强制 stream**：上游 /llm/v2 是原生 SSE 流。传 stream:false 时上游
//     行为未文档化（参考实现也只走流式），而本项目主链路本来就是流式，所以
//     一律置 true 更稳。
//
//  2. **model 必须原样透传**：不做任何别名映射。用户看到的模型名就是
//     上游 model_catalog 里的 model_name（sn-minimax-m4 等），改了就对不上。
//
//  3. **不动 tools / tool_choice**：这是本域真正的价值 —— 小浣熊是标准
//     OpenAI 协议，工具调用**能穿透**（与 minimax 的 agent 黑盒相反）。
//     body 里任何不认识的字段也原样带过去，不重建 body。
//
// ── 为什么不复用 openaicompat.Chat ─────────────────────────────────
//
// 那个函数的模型名前缀处理、UA/头构造都按"通用平台"设计。这里的头是**固定**
// 的三客户端信息（不带就全盘 400），且错误分类要按小浣熊的五个码走，所以
// 单独一份更清楚，也避免改通用通道时误伤本域。

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"sort"
	"time"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"workbuddy2api/internal/sserelay"
)

// ChatRequest 对话请求（只取要动的字段，其余原样透传）。
//
// 用 json.RawMessage 存整个 body，改写时只替换 model / stream 两个键，
// 其它字段一个都不动 —— 包括我们不认识的。
type ChatRequest struct {
	// Raw 原始 body（调用方已读好的）。
	Raw []byte
}

// ChatResult 对话结果元信息（内容已经写进调用方的 writer）。
type ChatResult struct {
	// Status HTTP 状态。
	Status int
	// Usage 上游返回的 usage（可能为 nil）。
	Usage json.RawMessage
	// Model 上游回显的模型名。
	Model string
	// Reason 首帧 finish_reason（用于判断是否被内容过滤）。
	Reason string
}

// Chat 转发一次对话。
//
// 返回的 (body, err)：body 是上游响应流，调用方负责 Close。
// 非 200 时 body 已被读完并转成 Error，调用方拿 err 做错误分类。
func (c *Client) Chat(ctx context.Context, token string, rawBody []byte) (io.ReadCloser, *ChatResult, error) {
	if strings.TrimSpace(token) == "" {
		return nil, nil, fmt.Errorf("没有可用账号（token 为空）")
	}
	body, err := patchChatBody(rawBody)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, PathChatV2, bytes.NewReader(body))
	if err != nil {
		return nil, nil, fmt.Errorf("new request: %w", err)
	}
	// ★必须用 Accept: text/event-stream —— 传 application/json 时上游会回非
	// 流式 JSON，但它的非流式路径实测不稳（且本项目主链路是流式）。
	h := c.headers(token, "", "")
	h.Set("Accept", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	for k, vs := range h {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := c.hc().Do(req)
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		code, _, msg := envelope(raw)
		return nil, nil, &Error{
			Status: resp.StatusCode, Code: code, Message: msg, Raw: string(raw),
		}
	}
	return resp.Body, &ChatResult{Status: resp.StatusCode}, nil
}

// patchChatBody 只改 model 与 stream 两个键，其余原样保留。
//
// ── 为什么用 map[string]json.RawMessage 而不是强类型结构体 ──────────
//
// 强类型结构体重新 Marshal 会**丢掉不认识的字段**（比如未来的 reasoning、
// modalities、prompt_cache_key）。上游一升级，用户配的高级参数就静默失效。
// 走 RawMessage 能保证「我没理解的字段也原封不动到达上游」。
func patchChatBody(raw []byte) ([]byte, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("请求体为空")
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("请求体不是合法 JSON 对象: %w", err)
	}
	if _, ok := m["model"]; !ok {
		return nil, fmt.Errorf("请求缺少 model 字段")
	}
	// 强制流式
	m["stream"] = json.RawMessage("true")
	return json.Marshal(m)
}

// 强制 stream 时上游可能仍要求 stream_options 才有 usage；
// 这里不强行加 —— 加了反而可能被老版本上游拒绝（unknown field）。
// 需要 usage 时由调用方自己在 body 里带上。

// SSEEvent / ReadSSE 兼容别名（3.83）。
//
// 实现已统一到 internal/sserelay：此前本包有一份逐字相同的
// bufio.Scanner 实现，与 lobsterai / server 各一份，改一处忘两处。
// 保留别名是为了让 server 侧调用点不用改。
type SSEEvent = sserelay.Event

// ReadSSE 逐事件读 SSE（委托给 sserelay.Read）。
func ReadSSE(r io.Reader, fn func(SSEEvent) error) error {
	return sserelay.Read(r, fn)
}

type streamChunk struct {
	Model   string `json:"model"`
	Choices []struct {
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage json.RawMessage `json:"usage"`
	// 上游错误有时以 data 帧返回而不是 HTTP 码。
	Error *struct {
		Code    any    `json:"code"`
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

// AccumulateResult 从 SSE 流里抽取 usage / model / finish_reason。
//
// 调用方在读流的过程中每帧调一次；返回值会被合并进 *ChatResult。
func AccumulateResult(res *ChatResult, ev SSEEvent) error {
	if res == nil || ev.Data == "" {
		return nil
	}
	if ev.Data == "[DONE]" {
		return nil
	}
	var ch streamChunk
	if err := json.Unmarshal([]byte(ev.Data), &ch); err != nil {
		return nil // 非 JSON 帧直接跳过，不打断流
	}
	if ch.Model != "" {
		res.Model = ch.Model
	}
	if len(ch.Usage) > 0 && string(ch.Usage) != "null" {
		res.Usage = ch.Usage
	}
	for _, c := range ch.Choices {
		if c.FinishReason != "" {
			res.Reason = c.FinishReason
		}
	}
	if ch.Error != nil {
		return &Error{Status: 200, Code: ch.Error.Code, Message: ch.Error.Message, Raw: ev.Data}
	}
	return nil
}

// Usage 归一化后的用量（面板展示用）。
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	// CachedTokens 命中缓存的 prompt token（部分上游给）。
	CachedTokens int `json:"cached_tokens,omitempty"`
	// ReasoningTokens 思考消耗（部分上游给）。
	ReasoningTokens int `json:"reasoning_tokens,omitempty"`
}

// ParseUsage 从上游 usage 里抽字段。
//
// 上游三种写法都见过：顶层 / prompt_tokens_details 里 / completion_tokens_details 里。
// 抽不到就返回零值，不报错 —— usage 只是展示，不该影响主链路。
func ParseUsage(raw json.RawMessage) *Usage {
	if len(raw) == 0 {
		return nil
	}
	var w struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
		PromptDetails    struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
		CompletionDetails struct {
			ReasoningTokens int `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
		// 小浣熊自己也有一套驼峰命名（points 相关），容错读一下。
		CachedTokensSnake int `json:"cache_read_input_tokens"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil
	}
	u := &Usage{
		PromptTokens:     w.PromptTokens,
		CompletionTokens: w.CompletionTokens,
		TotalTokens:      w.TotalTokens,
		CachedTokens:     w.PromptDetails.CachedTokens,
		ReasoningTokens:  w.CompletionDetails.ReasoningTokens,
	}
	if u.CachedTokens == 0 {
		u.CachedTokens = w.CachedTokensSnake
	}
	if u.TotalTokens == 0 {
		u.TotalTokens = u.PromptTokens + u.CompletionTokens
	}
	return u
}

// newIdempotencyKey 生成一个幂等键（首登奖励不需要，但留着给未来用）。
func newIdempotencyKey(prefix string) string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
	}
	return prefix + "-" + hex.EncodeToString(b)
}

// SortedDetail 把 Detail map 排成稳定顺序（面板显示用）。
func SortedDetail(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+m[k])
	}
	return out
}
