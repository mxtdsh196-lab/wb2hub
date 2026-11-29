package minimax

// chat.go对话链路：建会话 +发消息（SSE）。
//
//★两个域名分工不可互换：
//
//	建会话 → agent.minimax.cn
//	发消息 → agent-stream.minimax.cn ←注意是 stream子域
//
//发消息如果打到 agent域上，HTTP仍是200、也真的会回话，但那是**另一个入口**：
//不挂渲染/工具通道。这个差异不会报错，只会在「应该出东西却没有」时才暴露。
//
//SSE事件（实测）：
//
//	type:10 →开始
//	type:"query_collapse_view" →回合元信息
//	type:2 agent_message role=user →回显我方输入
//	type:6 agent_message_chunk →**逐块文本**（msg_content）
//	type:2 agent_message role=assistant finish_reason=error →错误帧
//
//★积分不足长这样（HTTP仍200）：
//
//	{"type":2,"agent_message":{"msg_content":"50110:insufficient balance (1008)",
//	 "finish_reason":"error"}}
//
//所以「HTTP200」不等于成功，必须扫事件体。

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// ErrNoSession建会话返回里没有 session_id。
//
// 上游在 agent_id为空时会返回200 +一个 HTML外壳（SPA catch-all），
// 那种"200但没会话"必须当失败处理，否则后续发消息全是401。
var ErrNoSession = errors.New("minimax:建会话响应里没有 session_id")

// CreateSession为一个回合新建会话。
//
// 一次请求一个会话：网关是无状态的，客户端每轮重发完整历史；复用会话会让
// 互不相关的调用方共享上下文。
//
// ★modelID **不是**顶层字段：上游对 `"model":"x"`(字符串) 直接 400
// （internal error / 请求体解析失败），必须写成对象 `"model":{"model_id":"x"}`。
// 2026-11-25实测：对象形态传**不存在的模型**→ base_resp.status_code=400
// （说明是真字段、有校验）；传 MiniMax-M3 / MiniMax-M3.1-Flash → 0，且两者
// 都能正常回话。modelID 为空表示用 agent 默认模型（不传该键）。
func (c *Client) CreateSession(ctx context.Context, cred Credential, agentID, modelID string) (string, error) {
	if strings.TrimSpace(agentID) == "" {
		return "", errors.New("minimax: agent_id为空（账号未完成 agent探测）")
	}
	bodyObj := map[string]any{
		"agent_id":     agentID,
		"worktreeMode": false,
	}
	if strings.TrimSpace(modelID) != "" {
		bodyObj["model"] = map[string]any{"model_id": modelID}
	}
	body, err := marshalBody(bodyObj)
	if err != nil {
		return "", err
	}
	path := fmt.Sprintf(PathSessionFmt, agentID)
	raw, err := c.doJSON(ctx, cred, cred.AgentHost(), path, body, nil)
	if err != nil {
		return "", err
	}
	var out struct {
		SessionID string `json:"session_id"`
		BaseResp  struct {
			StatusCode int    `json:"status_code"`
			StatusMsg  string `json:"status_msg"`
		} `json:"base_resp"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("minimax:建会话响应非 JSON: %s", truncate(string(raw), 160))
	}
	if strings.TrimSpace(out.SessionID) == "" {
		return "", fmt.Errorf("%w（agent=%s, base_resp=%d %s）", ErrNoSession, agentID, out.BaseResp.StatusCode, out.BaseResp.StatusMsg)
	}
	return out.SessionID, nil
}

// StreamResult一次回合的产物。
type StreamResult struct {
	SessionID string
	Text      string
	// Chunks实际收到的文本块数（0说明上游只发了错误帧）。
	Chunks int
}

// SendMessage发一条消息并消费 SSE。
//
// onChunk每收到一块文本就回调一次（传 nil表示不关心中间过程）。
// 返回的错误可能是：
// - *Error{Kind: ErrHardCredit}积分不足（50110）
// - *Error{Kind: ErrSessionDead}401/403
// -其它上游业务错误
func (c *Client) SendMessage(ctx context.Context, cred Credential, sessionID, content string, onChunk func(string)) (*StreamResult, error) {
	body, err := marshalBody(map[string]any{
		"content":      content,
		"turn_id":      mustUUID(),
		"worktreeMode": false,
	})
	if err != nil {
		return nil, err
	}
	path := fmt.Sprintf(PathMessageFmt, sessionID)
	req, err := c.newSignedRequest(ctx, cred, cred.StreamHost(), path, body, false)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := c.hc().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, &Error{Kind: ClassifyHTTP(resp.StatusCode, string(raw)), Status: resp.StatusCode, Msg: truncate(string(raw), 200)}
	}
	res := &StreamResult{SessionID: sessionID}
	err = consumeSSE(resp.Body, res, onChunk)
	if err != nil {
		return res, err
	}
	if res.Chunks == 0 {
		return res, errors.New("minimax:上游未返回任何文本")
	}
	return res, nil
}

// sseEvent只解我们关心的三个字段。
//
// type是数字或字符串（"query_collapse_view"），故用 any。
type sseEvent struct {
	Type              any `json:"type"`
	AgentMessageChunk *struct {
		MsgContent   string `json:"msg_content"`
		ChunkIndex   int    `json:"chunk_index"`
		FinishReason string `json:"finish_reason"`
	} `json:"agent_message_chunk"`
	AgentMessage *struct {
		MsgContent   string `json:"msg_content"`
		Role         string `json:"role"`
		FinishReason string `json:"finish_reason"`
	} `json:"agent_message"`
}

// consumeSSE逐行解析 SSE。
func consumeSSE(r io.Reader, res *StreamResult, onChunk func(string)) error {
	sc := bufio.NewScanner(r)
	//单块可能较长（长文本一个 chunk上千字节），放宽到1MB。
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			//空行分隔符 /注释（": heartbeat"）
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var ev sseEvent
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			//单帧解析失败不致命：继续读后续帧。
			continue
		}
		if ev.AgentMessageChunk != nil {
			if txt := ev.AgentMessageChunk.MsgContent; txt != "" {
				res.Text += txt
				res.Chunks++
				if onChunk != nil {
					onChunk(txt)
				}
			}
			continue
		}
		if ev.AgentMessage != nil && ev.AgentMessage.Role == "assistant" && ev.AgentMessage.FinishReason == "error" {
			return classifyStreamError(ev.AgentMessage.MsgContent)
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("minimax:读 SSE失败: %w", err)
	}
	return nil
}

// classifyStreamError把流内错误文案变成分类错误。
//
// 实测文案形如 "50110:insufficient balance (1008)"。
func classifyStreamError(msg string) error {
	low := strings.ToLower(msg)
	kind := ErrServer
	switch {
	case strings.Contains(low, "insufficient balance") || strings.Contains(msg, "50110"):
		//积分不足：当天额度用完。冷却到次日签到后可恢复。
		kind = ErrHardCredit
	case strings.Contains(low, "session") && strings.Contains(low, "expire"):
		kind = ErrSessionDead
	case strings.Contains(low, "rate") || strings.Contains(low, "limit"):
		kind = ErrSoftRate
	}
	return &Error{Kind: kind, Msg: msg}
}

// mustUUID生成 uuid4；出错时退化为固定串（极端情况下不阻塞主流程）。
func mustUUID() string {
	if s, err := RandomUUID(); err == nil {
		return s
	}
	return "00000000-0000-4000-8000-000000000000"
}
