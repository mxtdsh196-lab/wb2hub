package lobsterai

// chat.go 对话转发 + 时钟辅助（3.77）。
//
// ── 与 openaicompat.Chat 的差别 ─────────────────────────────────────
//
// 协议一样（都是 POST /chat/completions + Bearer），但这里有三个本域专属
// 约束必须在每次请求上体现：
//
//	· UA 是 LobsterAI/<version>（固定 UA → 40302）
//	· 两个能力头必须带（缺了模型少一个 / 关思考 500）
//	· 响应是**纯 OpenAI 格式**（不像小浣熊有业务信封），所以直接透传
//
// 所以不复用通用通道那份实现 —— 那个是"零平台知识"的，改它会影响所有
// 用户自配的兼容平台。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"workbuddy2api/internal/sserelay"
)

// timeNowUnixNano 抽成函数是为了让测试能替换（幂等键需要可预测）。
var timeNowUnixNano = func() int64 { return time.Now().UnixNano() }

// ChatResult 对话结果元信息。
type ChatResult struct {
	Status int
	Usage  json.RawMessage
	Model  string
	Reason string
}

// Chat 转发一次对话。
//
// 返回 (body, res, err)：body 是上游响应流，调用方负责 Close。
// 非 200 时 body 已读完，err 是 *Error（带状态与上游原文）。
func (c *Client) Chat(ctx context.Context, token string, rawBody []byte) (io.ReadCloser, *ChatResult, error) {
	if strings.TrimSpace(token) == "" {
		return nil, nil, fmt.Errorf("没有可用账号（token 为空）")
	}
	body, err := patchChatBody(rawBody)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, PathChat, bytes.NewReader(body))
	if err != nil {
		return nil, nil, fmt.Errorf("new request: %w", err)
	}
	h := c.headers(token)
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
		code, msg, _, _ := envelope(raw)
		return nil, nil, &Error{Status: resp.StatusCode, Code: code,
			Message: msg, Raw: string(raw)}
	}
	return resp.Body, &ChatResult{Status: resp.StatusCode}, nil
}

// patchChatBody 只改 stream（强制 true），其余字段原样保留。
//
// ── 为什么强制 stream ─────────────────────────────────────────────
//
// 参考实现只走流式，且本域对话端点位于 /api/proxy/v1 —— 那是官方客户端的
// 代理通道，非流式行为未验证。主链路本来就是流式，强制 true 最稳。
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
	m["stream"] = json.RawMessage("true")
	return json.Marshal(m)
}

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

// streamChunk 流里的 chunk（只取我们关心的字段）。
type streamChunk struct {
	Model   string `json:"model"`
	Choices []struct {
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage json.RawMessage `json:"usage"`
	Error *struct {
		Code    any    `json:"code"`
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

// AccumulateResult 从一帧里抽取 usage / model / finish_reason。
func AccumulateResult(res *ChatResult, ev SSEEvent) error {
	if res == nil || ev.Data == "" {
		return nil
	}
	if ev.Data == "[DONE]" {
		return nil
	}
	var ch streamChunk
	if err := json.Unmarshal([]byte(ev.Data), &ch); err != nil {
		return nil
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
		return &Error{Status: 200, Message: ch.Error.Message, Raw: ev.Data}
	}
	return nil
}