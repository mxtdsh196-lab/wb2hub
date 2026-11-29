package monkeycode

// chat.go对话链路：建任务/续轮 → WebSocket读事件 →回调文本。
//
// ──两条入口（都已在2026-11-27实测）──────────────────────────────────
//
//	Chat      ：建新 task（体里带 content），WS mode=develop 读一轮
//	NewRound ：**复用同一个 task**，WS mode=new 然后上行 user-input 读一轮
//
//★为什么要 NewRound：实测同一 task 第二轮 `used` 只从35576涨到35588（+12），
//说明上游保留了上下文——不必每轮重传全文，省掉每轮约3.5万token（system+工具说明）。
//代价：task 有生命周期（public_host的 resource.life=1800s），要由调用方做 TTL+失效回退。
//
// ──事件形态────────────────────────────────────────────────────────
//
//帧是 text JSON：{"type":"task-running","data":"<base64(JSON)>","kind":"acp_event","seq":N}
//解码后：
//
//	update.sessionUpdate=agent_message_chunk → update.content.text ←正文
//	update.sessionUpdate=usage_update → used / size
//	update.sessionUpdate=llm_call_retry → message 可能含「模型不存在或无权访问」
//	update.sessionUpdate=available_commands_update / 其它 → 忽略
//
//终止：``{"exit_code":0,"message":"completed"}``（正常）或 task-error（失败）。
//
// ──上行（官方手机端格式）──────────────────────────────────────────
//
//	{type:"user-input", data: base64(JSON({content: base64(text), attachments: []}))}
//
// 注意 content **套了两层 base64**；写错任何一层，服务端都只是静默不响应。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// StreamResult一次回合的产物。
type StreamResult struct {
	// TaskID本回合所属任务（续轮时与上一轮相同）。
	TaskID string
	// Text拼接出的完整回复。
	Text string
	// Chunks文本块数。
	Chunks int
	// Used/Size上游上报的用量（size=上下文窗口）。
	Used int
	Size int
	// Thought 思考链（agent_thought_chunk 累积）。
	//
	// 上游会把模型的推理过程单独作为一类事件推下来（实测有内容，不是空串）。
	// 之前只取正文事件，等于把推理丢了 —— 客户端就看不到“模型在怎么想”。
	Thought string
}

// Chat建任务并读一轮。
func (c *Client) Chat(ctx context.Context, cred Credential, modelID, imageID, prompt string, onText func(string), onThought func(string)) (*StreamResult, error) {
	taskID, err := c.CreateTask(ctx, cred, modelID, imageID, prompt)
	if err != nil {
		// 任务槽被占（10811）：先停掉在跑的任务再试一次。
		// 网关的流一旦断开，上游任务不会自动结束，不清就会永久10811。
		var me *Error
		if errors.As(err, &me) && me.Kind == ErrTaskBusy {
			if n := c.ClearTaskSlot(ctx, cred); n > 0 {
				taskID, err = c.CreateTask(ctx, cred, modelID, imageID, prompt)
			}
		}
		if err != nil {
			return nil, err
		}
	}
	return c.dialAndPump(ctx, cred, taskID, "develop", "", onText, onThought)
}

// NewRound在同一 task 上开新一轮（复用上游上下文）。
func (c *Client) NewRound(ctx context.Context, cred Credential, taskID, text string, onText func(string), onThought func(string)) (*StreamResult, error) {
	if strings.TrimSpace(taskID) == "" {
		return nil, fmt.Errorf("monkeycode: NewRound需要 taskID")
	}
	return c.dialAndPump(ctx, cred, taskID, "new", text, onText, onThought)
}

// SendUserInput按官方手机端格式上行一条用户消息。
func SendUserInput(ws *WSConn, text string) error {
	inner, err := json.Marshal(map[string]any{
		"content":     base64.StdEncoding.EncodeToString([]byte(text)),
		"attachments": []any{},
	})
	if err != nil {
		return err
	}
	msg, err := json.Marshal(map[string]any{
		"type": "user-input",
		"data": base64.StdEncoding.EncodeToString(inner),
	})
	if err != nil {
		return err
	}
	return ws.WriteText(string(msg))
}

// dialAndPump连 WS（mode=new 时先上行 text），读到回合结束。
func (c *Client) dialAndPump(ctx context.Context, cred Credential, taskID, mode, text string, onText func(string), onThought func(string)) (*StreamResult, error) {
	wsURL := strings.Replace(strings.Replace(cred.BaseOrDefault(), "https://", "wss://", 1), "http://", "ws://", 1) +
		EpTasksStream + "?id=" + taskID + "&mode=" + mode
	ws, err := DialWS(ctx, wsURL, map[string]string{"Cookie": cred.Cookie})
	if err != nil {
		// 连不上流：尽力停掉任务，避免占槽。
		_ = c.StopTask(context.WithoutCancel(ctx), cred, taskID)
		return nil, err
	}
	defer ws.Close()
	if mode == "new" && text != "" {
		if err := SendUserInput(ws, text); err != nil {
			return nil, err
		}
	}
	return c.pump(ws, taskID, onText, onThought)
}

// pump消费事件直到 exit_code / task-error / 断流。
func (c *Client) pump(ws *WSConn, taskID string, onText func(string), onThought func(string)) (*StreamResult, error) {
	res := &StreamResult{TaskID: taskID}
	const idle = 240 * time.Second
	for {
		_ = ws.SetDeadline(time.Now().Add(idle))
		op, payload, rerr := ws.ReadMessage()
		if rerr != nil {
			if strings.Contains(rerr.Error(), "closed by peer") {
				if res.Chunks > 0 {
					return res, nil
				}
				return res, &Error{Kind: ErrServer, Msg: "ws closed before any text"}
			}
			return res, rerr
		}
		if op != 0x1 {
			continue
		}
		var ev struct {
			Type string `json:"type"`
			Data string `json:"data"`
		}
		if json.Unmarshal(payload, &ev) != nil || ev.Data == "" {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(ev.Data)
		if err != nil {
			continue
		}
		var p struct {
			Update struct {
				SessionUpdate string `json:"sessionUpdate"`
				Content       struct {
					Text string `json:"text"`
				} `json:"content"`
				Used    int    `json:"used"`
				Size    int    `json:"size"`
				Message string `json:"message"`
			} `json:"update"`
			Details  string `json:"details"`
			Message  string `json:"message"`
			ExitCode *int   `json:"exit_code"`
		}
		if json.Unmarshal(raw, &p) != nil {
			continue
		}
		switch p.Update.SessionUpdate {
		case "agent_thought_chunk":
			// 思考链：**单独累积并实时回调**，不混进正文（混进去会污染回答）。
			if p.Update.Content.Text != "" {
				res.Thought += p.Update.Content.Text
				if onThought != nil {
					onThought(p.Update.Content.Text)
				}
			}
		case "agent_message_chunk":
			if p.Update.Content.Text != "" {
				res.Text += p.Update.Content.Text
				res.Chunks++
				if onText != nil {
					onText(p.Update.Content.Text)
				}
			}
		case "usage_update":
			res.Used = p.Update.Used
			res.Size = p.Update.Size
		case "llm_call_retry":
			if strings.Contains(p.Update.Message, "模型不存在") || strings.Contains(p.Update.Message, "not_found") {
				return res, &Error{Kind: ErrModelNotAllowed, Msg: p.Update.Message}
			}
		}
		if p.ExitCode != nil {
			if *p.ExitCode == 0 {
				return res, nil
			}
			return res, &Error{Kind: ErrServer, Msg: "task exit=" + itoa(*p.ExitCode) + " " + p.Message}
		}
		if ev.Type == "task-error" {
			msg := p.Details
			if msg == "" {
				msg = p.Message
			}
			kind := ErrServer
			low := strings.ToLower(msg)
			switch {
			case strings.Contains(low, "insufficient credits") || strings.Contains(low, "payment required"):
				kind = ErrNoCredit
			case strings.Contains(low, "模型不存在"):
				kind = ErrModelNotAllowed
			}
			return res, &Error{Kind: kind, Msg: msg}
		}
	}
}

// UsableModels从模型目录里筛出本账号真能跑的那一档。
//
// 判据：basic档只认 `monkeycode-basic/`前缀（实测传其它模型会在流内报
// 「模型不存在或无权访问」）。is_hidden的剔除（与前端一致）。
func UsableModels(all []Model, plan string) []Model {
	out := make([]Model, 0, len(all))
	for _, m := range all {
		if m.IsHidden || m.ID == "" {
			continue
		}
		if plan == "basic" && !strings.HasPrefix(m.Name, "monkeycode-basic/") {
			continue
		}
		out = append(out, m)
	}
	return out
}
