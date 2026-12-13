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
	"log"
	"os"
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
	// Used / Size 上游上报的上下文占用量（size = 上下文窗口上限）。
	//
	// 3.69 补：这两个数一直存在于上游 SSE 的 usage_update 帧里，但 consumeSSE
	// 只认 agent_message_chunk，把它们原样丢掉了 —— 于是 minimax 域从来没有
	// usage 数据，网关输出的 SSE 里连一个 usage 字段都没有（实测确认）。
	// monkeycode 侧早就解析了（见其 chat.go 的 usage_update 分支），这里补平。
	//
	// ★ 只填 total_tokens，不编 prompt/completion 拆分：上游给的就是
	// used/size 两个数，拆不出来。编一个出来会让客户端以为看到了精确计费。
	Used int
	Size int
	// SawToolFrame 本回合是否收到过「疑似工具调用」的帧（3.71 诊断）。
	//
	// 用来回答一个关键问题：上游 agent 内部执行工具时，**协议帧有没有
	// 传给我们**。如果 SawToolFrame 为 true 但解析不出内容，说明键名猜错了，
	// 但至少证明这条路存在；如果恒为 false，说明上游根本不外发工具事件，
	// 提示词/角色切换都救不了，只能换协议（官方 API Key）。
	SawToolFrame bool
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
	// UsageUpdate 上下文占用量（3.69）。上游把 used/size 放在这里，
	// 之前整帧被丢弃。字段名与 monkeycode 侧保持一致（同构便于对比）。
	UsageUpdate *struct {
		Used int `json:"used"`
		Size int `json:"size"`
	} `json:"usage_update"`
	// ★ 3.71：下面这些字段是**为了诊断而声明**的 —— 我们不确定上游到底
	// 用什么键名传工具调用，所以把 ACP 协议里所有可能承载 tool_call 的
	// 形态都声明出来，命中任意一个就说明找到了。
	//
	// 背景：模型自己说 `glob({path,pattern})` 返回 `glob path does not exist`，
	// 证明上游 agent 内部确实在做结构化工具调用。那套协议极可能就在
	// 我们一直丢弃的那些帧里（consumeSSE 原来只认 3 种）。
	//
	// 声明成 map[string]any 而不是具体结构：诊断阶段要的是「原始形状」，
	// 一旦确认了真实键名，再收敛成强类型。
	ToolCall       map[string]any `json:"tool_call"`
	ToolCallUpdate map[string]any `json:"tool_call_update"`
	ToolCalls      []any          `json:"tool_calls"`
	// SessionUpdate ACP 的事件族容器（monkeycode 那边就是
	// {"kind":"acp_event","data":base64(JSON)} 里包 sessionUpdate）。
	SessionUpdate map[string]any `json:"session_update"`
	// Update ACP 规范里事件体的通用键名。
	Update map[string]any `json:"update"`
}

// minimaxSSEDump 报告是否要把每帧原始 payload 打进日志。
//
// 用环境变量而不是配置项：这是一次性排查开关，不该进 config.json
// （会被面板导出、被用户误开）。查到结论后就该删掉整段诊断代码。
//
// 默认关闭的原因：它会把**用户对话全文**写进日志，常开会造成隐私与体积问题。
func minimaxSSEDump() bool {
	return strings.TrimSpace(os.Getenv("WB2HUB_MINIMAX_SSE_DUMP")) == "1"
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
		// ★ 3.71 诊断：把**每一帧的原始 payload** 打到日志（受环境变量控制）。
		//
		// 为什么需要：consumeSSE 目前只认 agent_message_chunk / agent_message /
		// usage_update 三种，其余全部静默丢弃。而实测发现上游 agent **确实**
		// 在内部调用结构化工具（模型自己说 `glob({path,pattern})` 返回
		// `glob path does not exist: /tmp`）—— 那套 tool_call 协议极可能就
		// 藏在我们丢掉的那些帧里。
		//
		// 打开方式：设置环境变量 WB2HUB_MINIMAX_SSE_DUMP=1。
		// 默认关闭：这会把用户对话内容写进日志，不能常开。
		if minimaxSSEDump() {
			log.Printf("[minimax][sse] %s", truncate(payload, 2000))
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
		// 3.69：上下文用量。只记录不打断 —— 这一帧可能出现在任意位置，
		// 丢了它只是少一个统计数，不该让整个回合失败。
		if ev.UsageUpdate != nil {
			res.Used = ev.UsageUpdate.Used
			res.Size = ev.UsageUpdate.Size
		}
		// ★ 3.71 诊断：任何看起来像工具调用的帧，**立刻打日志**（不受环境变量
		// 控制 —— 这是关键证据，命中一次就够，不该因为忘开开关而漏掉）。
		//
		// 判定用「键存在」而不是「值非空」：上游可能发 `"tool_call":null`
		// 表示本回合没有调用，那也是有信息量的（说明键名猜对了）。
		if ev.ToolCall != nil || ev.ToolCallUpdate != nil || ev.ToolCalls != nil ||
			ev.SessionUpdate != nil || ev.Update != nil {
			log.Printf("[minimax][tool-frame] %s", truncate(payload, 3000))
			res.SawToolFrame = true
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
