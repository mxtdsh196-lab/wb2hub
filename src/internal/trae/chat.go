// chat.go Trae 对话链路：请求体改写（OpenAI → SOLO）、错误分类、SSE 解析。
//
// ── 契约来源 ──────────────────────────────────────────────────────
//
// 逐个函数移植自 MIT 许可的 trae2api-web：
//
//	· PrepareBody   ← internal/upstream/payload.go
//	· Classify      ← internal/upstream/client.go（ErrKind 分类）
//	· ParseSOLOLine ← internal/upstream/solosse.go
//
// 移植原则：**逐字对齐语义，不自行"优化"**。这些改写规则（content 转数组、
// parameters 转字符串、tool_choice 归一）都是上游 Go struct 的硬性要求，
// 少一条就是 400。原仓库注释标注「SPEC §4.4 / §4.3 / §4.6，实测」。
package trae

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// ── 错误分类 ──────────────────────────────────────────────────────────

// ErrKind 错误类别。pool 据此决定冷却时长（移植自上游 SPEC §4.3）。
type ErrKind int

const (
	ErrNone        ErrKind = iota
	ErrPlanLimit           // 1005 + plan → 权益不足（硬冷却 12h）
	ErrSoftRate            // 429 → 短冷却 60s
	ErrSessionDead         // 401 → 凭证失效，禁用账号
	ErrNotFound            // 404 → 短冷却，不累计错误计数
	ErrServer              // 5xx
	ErrClient              // 其他 4xx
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
	Kind   ErrKind
	Status int
	Msg    string
}

func (e *Error) Error() string {
	// ★ HTTP 200 不打印状态码（2.35 修的真实缺陷）：本包里 Status==200 只出现在
	// **业务层拒绝**（HTTP 200 + body 里的业务码，见 checkinClaimOnce）。200 是"成功"
	// 码，把它当错误信息展示出来只会让人以为"接口/网络搞错了" —— 用户正是因此问过
	// "怎么还是 200，是不是接口搞错了"。（前一版把 Status 补成 200 是为了修 `http 0`，
	// 但那等于用一个**成功码**去替掉一个**假故障码**，方向反了：真正该做的是这类拒绝
	// 压根不该打印状态码。）
	//
	// 非 200 一律打印：那才是"HTTP 层出问题"的信号（400/401/403/404/429/5xx），
	// 对排查有实义。
	if e.Status == http.StatusOK {
		return fmt.Sprintf("trae upstream %s: %s", e.Kind, e.Msg)
	}
	return fmt.Sprintf("trae upstream %s (http %d): %s", e.Kind, e.Status, e.Msg)
}

// Classify 按 HTTP 状态码 + 响应体判定错误类别。
//
// 顺序有意：1005 判定放在状态码之前 —— 上游可能用 200/400 携带 1005，
// 只按状态码会误判成成功或普通客户端错误，进而**罚错账号**。
// （主网关 2.24 那个 11133 误罚就是同类问题的前车之鉴。）
func Classify(status int, body string) ErrKind {
	lower := strings.ToLower(body)

	// 1005 plan 权益不足：可能出现在任何状态码下。
	if strings.Contains(body, `"code":1005`) ||
		(strings.Contains(body, "1005") && strings.Contains(lower, "plan")) {
		return ErrPlanLimit
	}

	if status == http.StatusUnauthorized {
		// 上游的 401 一律视为凭证失效（无需再挑 marker）。
		// 原实现先扫 marker 再落同一个返回值，等价于直接返回，此处保留语义、去掉冗余。
		return ErrSessionDead
	}
	if status == http.StatusTooManyRequests {
		return ErrSoftRate
	}
	if status == http.StatusNotFound {
		return ErrNotFound
	}
	if status >= 500 {
		return ErrServer
	}
	if status >= 400 {
		return ErrClient
	}
	return ErrNone
}

// ── 请求体改写（OpenAI → SOLO）───────────────────────────────────────

// DefaultModel 默认模型（原仓库实测可用；模型为空时回落）。
const DefaultModel = "glm-5.2"

// PrepareBody 把 OpenAI 格式的对话请求体改写为 SOLO 上游格式。
//
// 输入：{model, messages, stream, tools, tool_choice, ...}
// 输出：{messages, function:"solo_work_lite", stream:true,
//
//	config_name:<model>, model:<model>, tools/tool_choice(归一)}
//
// 无法解析时**原样返回**（与主网关的 prepareBody 同契约：坏 body 不二次错误化）。
func PrepareBody(src []byte) []byte {
	if len(src) == 0 {
		return src
	}
	var obj map[string]any
	if err := json.Unmarshal(src, &obj); err != nil {
		return src
	}

	// 规则 2/4：stream 强制 true；function 固定。
	obj["stream"] = true
	obj["function"] = Function

	// ★ 3.11：trae 域**不加** tool 配对清理 —— 实测它不需要。
	//
	// 我一开始顺手把 upstream.RepairToolPairing 也接进了这里，结果
	// TestPrepareBodyToolCallsFunctionToFunctionCall 立刻变红：那条测试用的是
	// 「assistant 带 tool_calls、但没有对应 tool 结果」的数据，而 cleanup 会把
	// 无结果的 tool_call 当孤儿删掉 → 测试断言拿不到 tool_calls → panic。
	//
	// 那条测试的失败不是测试写错了，而是**暴露了加清理是错的**。实测确认：
	//
	//	trae 域 + 孤儿 tool 消息 → 上游正常返回（"Hi! I'm ready to help…"）
	//	cn   域 + 同一条消息   → 被 cleanup 剔除后正常
	//	qoder 域 + 同一条消息  → 上游 400 "Messages with role 'tool' must be
	//	                          a response to a preceding message with 'tool_calls'"
	//
	// 也就是说：只有 qoder 上游严格校验配对。trae 容忍不完整配对，此时强行
	// 清理反而会**删掉客户端合法持有的上下文**（比如 tool 结果还没回来的中间态、
	// 或客户端刻意保留的 tool_call 供后续补结果）。
	//
	// 结论：清理只加在真正需要它的域（qoder）。不要因为"顺手"就跨域统一 ——
	// 统一的前提是各上游行为一致，而这里并不一致。

	// 规则 1（+ assistant tool_calls 转换）。
	if msgs, ok := obj["messages"].([]any); ok {
		for _, mi := range msgs {
			m, ok := mi.(map[string]any)
			if !ok {
				continue
			}
			role, _ := m["role"].(string)

			// assistant 的 tool_calls：function → function_call，且 name 为空者剔除。
			if role == "assistant" {
				if tcs, ok := m["tool_calls"].([]any); ok {
					kept := make([]any, 0, len(tcs))
					for _, tci := range tcs {
						tc, ok := tci.(map[string]any)
						if !ok {
							continue
						}
						if fn, ok := tc["function"].(map[string]any); ok {
							tc["function_call"] = fn
							delete(tc, "function")
						}
						if fc, ok := tc["function_call"].(map[string]any); ok {
							name, _ := fc["name"].(string)
							if strings.TrimSpace(name) == "" {
								continue // 上游 FunctionCall.Name 必填
							}
						}
						kept = append(kept, tc)
					}
					if len(kept) == 0 {
						delete(m, "tool_calls")
					} else {
						m["tool_calls"] = kept
					}
				}
			}

			// content：字符串 → [{"type":"text","text":...}]；数组透传。
			content, present := m["content"]
			if !present || content == nil {
				continue // 纯 tool_calls 的 assistant 消息：跳过 content 改写
			}
			if c, ok := content.(string); ok {
				m["content"] = []any{map[string]any{"type": "text", "text": c}}
			}
		}
	}

	// 规则 3：model → config_name + model。
	model, _ := obj["model"].(string)
	model = strings.TrimSpace(model)
	if model == "" {
		model = DefaultModel
	}
	obj["config_name"] = model
	obj["model"] = model

	normalizeToolChoice(obj)
	normalizeTools(obj)

	out, err := json.Marshal(obj)
	if err != nil {
		return src
	}
	return out
}

// normalizeToolChoice 把 OpenAI tool_choice 归一到上游要求的**字符串**。
//
//	"none" / {type:none}                          → 删 tool_choice + 删 tools/functions
//	{type:auto} / {type:required}                 → "auto" / "required"
//	{type:function, function:{name:x}}            → "x"
//	其他对象                                      → 删
func normalizeToolChoice(obj map[string]any) {
	suppress := func() {
		delete(obj, "tools")
		delete(obj, "functions")
	}
	tc, present := obj["tool_choice"]
	if !present {
		return
	}
	switch v := tc.(type) {
	case string:
		if strings.EqualFold(strings.TrimSpace(v), "none") {
			delete(obj, "tool_choice")
			suppress()
		}
	case map[string]any:
		typ := strings.ToLower(strings.TrimSpace(strOf(v["type"])))
		switch typ {
		case "none":
			delete(obj, "tool_choice")
			suppress()
		case "auto", "required":
			obj["tool_choice"] = typ
		case "function":
			name := ""
			if fn, ok := v["function"].(map[string]any); ok {
				name = strOf(fn["name"])
			}
			if name == "" {
				name = strOf(v["name"])
			}
			if name = strings.TrimSpace(name); name != "" {
				obj["tool_choice"] = name
			} else {
				obj["tool_choice"] = "auto"
			}
		default:
			delete(obj, "tool_choice")
		}
	default:
		delete(obj, "tool_choice")
	}
}

// normalizeTools 把 OpenAI tools 转成上游格式。
//
// 关键差异：上游 `FunctionDefinition.parameters` 是 **string**，OpenAI 是 object
// —— 必须把 parameters 对象序列化成 JSON 字符串。漏这一步上游反序列化直接失败。
func normalizeTools(obj map[string]any) {
	raw, present := obj["tools"]
	if !present {
		return
	}
	list, ok := raw.([]any)
	if !ok || len(list) == 0 {
		return
	}
	out := make([]any, 0, len(list))
	for _, item := range list {
		t, ok := item.(map[string]any)
		if !ok {
			continue
		}
		fn, ok := t["function"].(map[string]any)
		if !ok {
			continue // 缺 function 整体剔除
		}
		if params, ok := fn["parameters"]; ok {
			if paramsMap, isMap := params.(map[string]any); isMap {
				if s, err := json.Marshal(paramsMap); err == nil {
					fn["parameters"] = string(s)
				}
			}
		}
		out = append(out, t)
	}
	if len(out) == 0 {
		delete(obj, "tools")
		return
	}
	obj["tools"] = out
}

func strOf(v any) string {
	s, _ := v.(string)
	return s
}

// ── SSE 解析 ──────────────────────────────────────────────────────────

// Event 单条 SOLO SSE 事件（归一化）。
//
// 上游事件序列（实测）：
//
//	event:metadata     {model, session_id, prompt_completion_id}
//	event:timing_cost  {name:"llm_raw_chat_v2",...}
//	event:output       {response, reasoning_content, tool_calls}   ← ×N，正文增量
//	event:extra_info   （含 reasoning_content 完整版）
//	event:token_usage  {prompt_tokens, completion_tokens, total_tokens, reasoning_tokens}
//	event:done         {finish_reason}
//	event:error        {code, message}
type Event struct {
	Event        string
	Response     string          // output：正文增量
	Reasoning    string          // output：思考链增量
	ToolCalls    json.RawMessage // output：工具调用（null 或对象/数组）
	Usage        map[string]any  // token_usage
	FinishReason string          // done
	ErrorCode    int64           // error
	ErrorMsg     string          // error
}

// StreamError SSE 流内的业务错误（event:error）。
type StreamError struct {
	Code int64
	Msg  string
}

func (e *StreamError) Error() string {
	return fmt.Sprintf("trae solo error code=%d msg=%s", e.Code, e.Msg)
}

// Kind 分类流内错误：1005 → 权益不足，其余归客户端错误。
func (e *StreamError) Kind() ErrKind {
	if e.Code == 1005 {
		return ErrPlanLimit
	}
	return ErrClient
}

// ParseEvent 解析一条事件（eventName 为 `event:` 行值，dataLine 为 `data:` 行值）。
//
// data 为空时返回只有 Event 名的空事件（上游会发无 data 的控制事件）。
// JSON 解析失败返回 error —— 由调用方决定是跳过还是中断（原实现返回 err）。
func ParseEvent(eventName, dataLine string) (*Event, error) {
	ev := &Event{Event: strings.TrimSpace(eventName)}
	if dataLine == "" {
		return ev, nil
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(dataLine), &raw); err != nil {
		return nil, err
	}
	switch ev.Event {
	case "output":
		ev.Response = strOf(raw["response"])
		ev.Reasoning = strOf(raw["reasoning_content"])
		if tc, ok := raw["tool_calls"]; ok {
			if b, err := json.Marshal(tc); err == nil {
				ev.ToolCalls = b
			}
		}
	case "token_usage":
		ev.Usage = raw
	case "done":
		ev.FinishReason = strOf(raw["finish_reason"])
	case "error":
		ev.ErrorCode = int64Of(raw["code"])
		ev.ErrorMsg = strOf(raw["message"])
	}
	return ev, nil
}

func int64Of(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case json.Number:
		i, _ := n.Int64()
		return i
	}
	return 0
}
