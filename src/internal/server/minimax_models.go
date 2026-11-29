// minimax_models.go MiniMax域的模型名单。
//
// ──为什么是静态表而不是探测 ──────────────────────────────────────────
//
// 上游确实有 `GET /minimax-cloud/api/v1/config`会下发模型能力（model_id /
// context_limit / effort_options / supported_variants），但：
//
// 1.它需要一次带三签名的上游请求，而 `/v1/models`是**免鉴权高频**接口
// （App每次进模型广场都拉），把一次上游往返挂在这条路径上会拖慢首屏；
// 2.目前只有2个模型，变化频率远低于「探测代码的维护成本」。
//
// 所以这里用**实测值**静态表（2026-11-25从 config端点读 +真机跑通），
// 与 trae同策略，并在条目上标 `minimax_source:"static"`，
// 排障时一眼看出它不是探测来的。
//
// ──能力字段为什么只标这两个 ─────────────────────────────────────────
//
// 只标**实测确认**的：
//
//	· context_length：M3.1-Flash实测 context_window_tokens=1000000
//	  （注意：config里 context_limit=512000，但 context_window_options含
//	  1000000，实测按1000000生效）；M3为400000。
//	· supports_tool_call / supports_reasoning：**不标**。上游消息体是单条
//	  content字符串、没有 tools字段，网关这一侧也还没有工具通道，
//	  标了就是骗客户端（同 trae4模型不声明思考档位的理由）。
package server

// minimaxStaticModels MiniMax Code域静态模型名单（实测值）。
var minimaxStaticModels = []struct {
	// ID上游 model_id原文（建会话时进 `model.model_id`，也是模型名前缀后的部分）。
	ID string
	// ContextLength上下文窗口（token）。
	ContextLength int64
	// EffortOptions上游声明的思考档位（仅展示用，当前未接线到请求）。
	EffortOptions []string
}{
	{
		//主力模型：agent默认跑的就是它（实测 effort_options最全）。
		ID:            "MiniMax-M3.1-Flash",
		ContextLength: 1000000,
		EffortOptions: []string{"default", "low", "medium", "high", "xhigh", "max"},
	},
	{
		ID:            "MiniMax-M3",
		ContextLength: 400000,
	},
}

// minimaxModelByID按 model_id找静态条目（找不到返回 nil）。
//
// 用途：把 `minimax:<model>`解析成真实 model_id时校验；未知模型名不该
// 静默透传给上游（上游会回 base_resp400「服务器繁忙」，那种错误看不出是
// "模型名错了"，排障成本高）。
func minimaxModelByID(id string) *struct {
	ID            string
	ContextLength int64
	EffortOptions []string
} {
	for i := range minimaxStaticModels {
		if minimaxStaticModels[i].ID == id {
			return &minimaxStaticModels[i]
		}
	}
	return nil
}
