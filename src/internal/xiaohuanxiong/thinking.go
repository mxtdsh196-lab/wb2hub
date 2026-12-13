package xiaohuanxiong

// thinking.go思考语义转译（3.86）。
//
// ──它解决什么 ──
//
// Operit与 WorkBuddy域用的是同一套思考语义（见 internal/upstream/thinking.go）：
//
//入站：thinking:{type:"enabled"} + reasoning_effort:"high"
//出站请求体：网关注入上述两个字段
//响应：reasoning_content
//
//而小浣熊的思考是「模型级默认档」：catalog里每个模型带
// params.raccoon_thinking = {supported, can_disable, display_levels, default_level}。
//大多数模型 default_level="level_1"（默认开），少数（deepseek-flash /
// qwen4-max / sensenova-lite）default_level="off"（默认关）。
//
//所以网关需要一个转译层：把客户端的「开/关/档位」意图翻成小浣熊认的字段，
//而不是让用户自己猜参数。
//
// ──安全红线（这是本文件最重要的约束）──
//
//实测过的教训：向小浣熊发**它没声明过的字段**会被判定为「非官方客户端」，
//返回200109并把账号临时封禁数小时（不可提前恢复）。所以我只做两件事：
//
//1.只在模型 can_disable=true（用户可切换）时才改动请求；
// can_disable=false说明这个模型的思考是强制的，乱改反而异常。
//2.档位值**只能**取自该模型自己的 display_levels
// （level_1/level_3/level_5），绝不发明新值（不写 high/max之类）。
//
//换句话说：转译只在「上游已经声明支持的范围」内做映射，不试探。

import (
 "encoding/json"
 "strings"
)

// effortToLevel把 OpenAI风格的 effort映射到上游声明的档位序列。
//
// levels是按上游声明顺序（由低到高）排好的候选值。
// effort为空或无法识别 →返回空串（表示「不指定档位」，交给上游默认）。
func effortToLevel(effort string, levels []string) string {
 if len(levels) ==0 {
 return ""
 }
 e := strings.ToLower(strings.TrimSpace(effort))
 if e == "" {
 return ""
 }
 //先把 effort归一到0..1的强度，再按 levels长度取索引。
 //
 //为什么用归一而不是写死映射表：上游不同模型的档位数不一样
 //（minimax有5档，deepseek只有3档），写死映射必然漏。
 var frac float64
 switch e {
 case "minimal", "min", "lowest":
 frac =0
 case "low":
 frac =0.25
 case "medium", "mid", "normal":
 frac =0.5
 case "high":
 frac =0.75
 case "max", "maximum", "highest", "xhigh":
 frac =1
 default:
 //已经是上游的档位值（如 "level_3"）：直接用，但必须在上游声明里。
 for _, lv := range levels {
 if strings.EqualFold(lv, effort) {
 return lv
 }
 }
 return ""
 }
 idx := int(frac * float64(len(levels)-1) +0.5)
 if idx <0 {
 idx =0
 }
 if idx >= len(levels) {
 idx = len(levels) -1
 }
 return levels[idx]
}

// thinkingIntent从请求体里读出客户端的思考意图。
//
//语义与 WorkBuddy一致（internal/upstream/thinking.go）：
//
//thinking.type == "enabled"或存在 effort →开
//thinking.type == "disabled" →关
//都没有 →未表态（返回空串，不动请求）
func thinkingIntent(obj map[string]any) (intent string, effort string) {
 if th, ok := obj["thinking"].(map[string]any); ok {
 if t, _ := th["type"].(string); strings.TrimSpace(t) != "" {
 intent = strings.ToLower(strings.TrimSpace(t))
 }
 }
 // effort：snake优先，camel兜底（与 upstream.ensureDeepSeekEffort同口径）。
 if e, ok := obj["reasoning_effort"].(string); ok && strings.TrimSpace(e) != "" {
 effort = strings.TrimSpace(e)
 } else if e, ok := obj["reasoningEffort"].(string); ok && strings.TrimSpace(e) != "" {
 effort = strings.TrimSpace(e)
 } else if r, ok := obj["reasoning"].(map[string]any); ok {
 if e, _ := r["effort"].(string); strings.TrimSpace(e) != "" {
 effort = strings.TrimSpace(e)
 }
 }
 //有 effort但没显式 type →视为开（官方 isThinkingEnabled判据）。
 if intent == "" && effort != "" {
 intent = "enabled"
 }
 return intent, effort
}

// ApplyThinking把客户端的思考意图转译进请求体（只在安全范围内）。
//
// m是该模型的目录元数据（含 can_disable / display_levels / default_level）。
//返回改写后的 body；无需改写时原样返回。
func ApplyThinking(body []byte, m Model) []byte {
 if len(body) ==0 {
 return body
 }
 var obj map[string]any
 if err := json.Unmarshal(body, &obj); err != nil {
 return body
 }
 intent, effort := thinkingIntent(obj)
 if intent == "" && effort == "" {
 return body //客户端未表态：完全不动
 }

 //红线1：模型不支持思考 /用户不可切换 →不动。
 if !m.Reasoning && !m.ThinkingCanDisable {
 return body
 }
 if !m.ThinkingCanDisable {
 //思考强制开启：如果客户端要关，我们也做不到，保持原样让上游按默认处理。
 return body
 }

 switch intent {
 case "disabled":
 //关思考：带上游的 off语义（如果它声明了 off，就用 off；否则交给上游默认）。
 obj["thinking"] = map[string]any{"type": "disabled"}
 delete(obj, "reasoning_effort")
 delete(obj, "reasoningEffort")
 case "enabled":
 lvl := effortToLevel(effort, m.ThinkingLevels)
 th := map[string]any{"type": "enabled"}
 if lvl != "" {
 th["level"] = lvl
 obj["reasoning_effort"] = lvl
 }
 obj["thinking"] = th
 default:
 return body
 }
 out, err := json.Marshal(obj)
 if err != nil {
 return body
 }
 return out
}
