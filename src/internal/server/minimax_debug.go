package server

// minimax_debug.go —— **临时诊断端点**（3.67 加入，验证完应删除）。
//
// 为什么需要它：minimax 域的 msg_content 只能带纯文本，而我们要判断「能否在
// 这个域上做 OpenAI 工具通道」。实测发现 MiniMax-M3.1-Flash 是个 **agent**
// （自己会联网搜索、自己执行），不是裸 LLM —— 所以要查它有哪些能力开关。
//
// 为什么不写在正式代码里：这是一次性排查工具，长期留着会扩大攻击面（虽然
// 要 admin 鉴权）且没人维护。查完就删，结论写进注释。
//
// ★ 只读：三个端点全是 GET/建会话，不改任何账号状态、不消耗积分。

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"workbuddy2api/internal/minimax"
)

// adminDebugMinimaxProbe GET /admin/debug/minimax/{uid}/{what}
//
// what ∈ {agents, config, session}
//
// 返回上游**原始响应体**（不解析），因为我们的结构体只声明了部分字段，
// 「能不能关工具」的答案很可能在被丢掉的字段里。
func (h *Handler) adminDebugMinimaxProbe(w http.ResponseWriter, r *http.Request) {
	uid, ok := adminUID(w, r)
	if !ok {
		return
	}
	what := r.PathValue("what")
	acct := h.cfg.Pool.AuthByUID(uid)
	if acct == nil {
		writeOpenAIError(w, http.StatusNotFound, "not_found", "account not found: "+uid)
		return
	}
	cred, credOK := minimaxCredOf(acct)
	if !credOK {
		writeOpenAIError(w, http.StatusBadRequest, "bad_credential",
			"minimax 凭据段不可用（需重新登录）")
		return
	}

	ctx := r.Context()
	cli := &minimax.Client{}

	switch what {
	case "agents":
		// FetchAgents 会解析成 []Agent（只保留 5 个字段）。这里要原始体，
		// 所以走同一套签名但自己做一次裸调用。
		raw, err := cli.DebugRaw(ctx, cred, cred.AgentHost(), minimax.PathAgentList, "")
		writeDebugRaw(w, uid, "agents", raw, err)

	case "config":
		raw, err := cli.DebugRaw(ctx, cred, cred.AgentHost(), minimax.PathConfig, "")
		writeDebugRaw(w, uid, "config", raw, err)

	case "credit":
		// 余额原始响应。排查「余额有 10158 但 chat 报 50110」：要看全字段，
		// 尤其是 daily_login_gift_credit_remaining（chat 可能只认它）。
		raw, err := cli.DebugRaw(ctx, cred, cred.AgentHost(), minimax.PathCredit, "{}")
		writeDebugRaw(w, uid, "credit", raw, err)

	case "session":
		// 建会话要 agent_id：先拉一次列表，挑默认 agent（与生产同口径）。
		list, err := cli.FetchAgents(ctx, cred)
		if err != nil {
			writeOpenAIError(w, http.StatusBadGateway, "upstream_error",
				"fetch agents: "+err.Error())
			return
		}
		// 3.67 探测：允许用 ?role=chat 指定 agent 角色，默认仍走 PickAgent。
		agent, picked := minimax.PickAgent(list)
		if want := r.URL.Query().Get("role"); want != "" {
			for _, cand := range list {
				if cand.AgentRole == want && cand.Name != "" {
					agent, picked = cand, true
					break
				}
			}
		}
		if !picked {
			writeOpenAIError(w, http.StatusBadGateway, "no_agent",
				"该账号下没有可用 agent")
			return
		}
		// 建会话是 POST，body 与生产 CreateSession 逐字一致（worktreeMode=false
		// + model 对象）。要看的就是**上游对这个 body 的完整响应**。
		bodyObj := map[string]any{
			"agent_id":     agent.Name,
			"worktreeMode": false,
			"model":        map[string]any{"model_id": "MiniMax-M3.1-Flash"},
		}
		bodyBytes, _ := json.Marshal(bodyObj)
		path := "/minimax-cloud/api/v1/agent/" + agent.Name + "/session"
		raw, err := cli.DebugRaw(ctx, cred, cred.AgentHost(), path, string(bodyBytes))
		writeDebugRaw(w, uid, "session(agent="+agent.Name+", display="+agent.DisplayName+")", raw, err)

	case "say":
		// 3.70 诊断：用指定 agent 角色**真正发一条消息**，返回上游原始输出。
		//
		// 为什么要这个分支：光看建会话响应判断不了「这个 agent 会不会自己在
		// 沙箱里执行」。必须真发一条「要求执行动作」的消息，看它回的是
		// 普通文本（自己干了）还是我们要求的标记（愿意交给我们干）。
		//
		// 参数：?role=chat|mavis|... &msg=<内容> &model=MiniMax-M3.1-Flash
		list, err := cli.FetchAgents(ctx, cred)
		if err != nil {
			writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "fetch agents: "+err.Error())
			return
		}
		agent, picked := minimax.PickAgent(list)
		if want := r.URL.Query().Get("role"); want != "" {
			for _, cand := range list {
				if cand.AgentRole == want && cand.Name != "" {
					agent, picked = cand, true
					break
				}
			}
		}
		if !picked {
			writeOpenAIError(w, http.StatusBadGateway, "no_agent", "该账号下没有可用 agent")
			return
		}
		msg := r.URL.Query().Get("msg")
		if strings.TrimSpace(msg) == "" {
			writeOpenAIError(w, http.StatusBadRequest, "bad_request", "缺 msg 参数")
			return
		}
		model := r.URL.Query().Get("model")
		if model == "" {
			model = "MiniMax-M3.1-Flash"
		}
		// 只为探测：临时换 AgentID，不写任何持久化状态。
		probeCred := cred
		probeCred.AgentID = agent.Name
		sid, err := cli.CreateSession(ctx, probeCred, agent.Name, model)
		if err != nil {
			writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "create session: "+err.Error())
			return
		}
		var buf strings.Builder
		res, err := cli.SendMessage(ctx, probeCred, sid, msg,
			func(txt string) { buf.WriteString(txt) })
		out := map[string]any{
			"uid":        uid,
			"agent_role": agent.AgentRole,
			"agent_name": agent.Name,
			"session":    sid,
			"prompt":     msg,
			"output":     buf.String(),
		}
		if err != nil {
			out["error"] = err.Error()
		}
		if res != nil {
			out["used"] = res.Used
			out["size"] = res.Size
			out["chunks"] = res.Chunks
			// 3.71 诊断：本回合有没有收到过疑似工具调用的帧。
			// 这一个布尔值直接决定 minimax 工具通道走哪条路。
			out["saw_tool_frame"] = res.SawToolFrame
		}
		writeJSON(w, http.StatusOK, out)

	default:
		writeOpenAIError(w, http.StatusBadRequest, "bad_request",
			"what 必须是 agents / config / session / say，收到: "+what)
	}
}

// writeDebugRaw 把上游原始响应连同诊断元信息一起返回。
func writeDebugRaw(w http.ResponseWriter, uid, what string, raw []byte, err error) {
	out := map[string]any{
		"uid":  uid,
		"what": what,
		"at":   time.Now().Format(time.RFC3339),
	}
	if err != nil {
		out["error"] = err.Error()
	}
	// raw 原样给：即使解析失败也要能看到上游到底说了什么。
	out["raw_len"] = len(raw)
	out["raw"] = string(raw)
	writeJSON(w, http.StatusOK, out)
}
