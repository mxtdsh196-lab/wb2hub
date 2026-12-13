package xiaohuanxiong

// models.go 模型目录：探测 + 缓存 + 静态兜底（3.77）。
//
// ── 这一套是项目里第三次落地同一个模式 ──────────────────────────────
//
// global_models.go（3.61）、qoder（3.62）、minimax（3.68）都是这个结构：
// 成功 1h / 失败 5min 负缓存 / **失败保留旧值不清空** / 过期先返旧值再后台刷。
// 3.72 那次「模型广场整域消失」就是失败时把缓存清空造成的 —— 一次网络抖动
// 被放大成用户可见的 5 分钟故障。这里照抄那套，不再踩第三次。

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// modelsTTL 成功缓存时长。
	modelsTTL = time.Hour
	// modelsFailCooldown 失败后的负缓存时长（期间不回源，但有旧值就返旧值）。
	modelsFailCooldown = 5 * time.Minute
	// modelsProbeTimeout 单次探测超时。
	modelsProbeTimeout = 8 * time.Second
)

// Model 模型目录里的一项。
//
// 只留网关真正需要的字段：id 进模型列表、name 给人看、其余用于面板展示。
type Model struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Context  int    `json:"context,omitempty"`
	Output   int    `json:"output,omitempty"`
	Reasoning bool  `json:"reasoning,omitempty"`
	Images   bool   `json:"images,omitempty"`
	// Default 该模型是所属分类的默认模型。
	Default bool `json:"default,omitempty"`

	// ★3.83：以下字段从上游 model_catalog 的原始数据透出，
	// 面板据此渲染工具/倍率/计费标签。
	//
	// Tools：上游 tags 里含 tool/function 类关键词，或 api_protocol=="chat"。
	// ★实测（2026-12-12）：小浣熊的对话接口**真的支持 tool_calls**——
	//   直接打 /llm/v2/chat/completions 带 tools，模型正确返回
	//   finish_reason="tool_calls" + get_weather(city="北京")。
	//   所以标准 chat 协议模型都标 supports_tools=true，
	//   不要再让用户以为它和 minimax 一样是"agent 黑盒、工具不外发"。
	Tools bool `json:"tools,omitempty"`

	// 计费倍率（上游原始值 + 优惠后的实际倍率）。
	// 实测 sn-minimax-m4：billing_multiplier=1，
	// billing_effective_multiplier=0.8（限时优惠）。
	BillingMultiplier        float64 `json:"billing_multiplier,omitempty"`
	BillingEffectiveMultiplier float64 `json:"billing_effective_multiplier,omitempty"`
	BillingStatus            string `json:"billing_status,omitempty"` // "discount" / ...
	BillingNote              string `json:"billing_note,omitempty"`   // "限时优惠"
	BillingCategory          string `json:"billing_category,omitempty"` // "normal"/"lite"

// Tags原始标签（general/office/code/analysis/html/reasoning/vision/...）。
	Tags []string `json:"tags,omitempty"`

	// ThinkingDefault思考的默认档位（"level_1"/"level_3"/"level_5"/"off"）。
	//
	// ★3.84：这个字段解决一个具体的误解——用户看到"deepseek-flash没有思考"，
	//实际它有思考能力，只是 default_level="off"。不显示默认档位的话，
	// "默认关"和"不支持"在界面上长得一模一样。
	ThinkingDefault string `json:"thinking_default,omitempty"`
	// ThinkingCanDisable用户能否切换思考开关。
	ThinkingCanDisable bool `json:"thinking_can_disable,omitempty"`
	// ThinkingLevels上游声明的可选档位值（level_1/level_3/level_5）。
	ThinkingLevels []string `json:"thinking_levels,omitempty"`
}

// staticModels 冷启动兜底名单。
//
// 来源：2026-12-12 实测 /llm/v2/model_catalog 返回的 visible=true 项。
// **不要收录 visible=false 的三项**（raccoon-090dd3 / raccoon-19b265 /
// raccoon-405a1c）——它们能调通，但上游在 UI 里隐藏了，说明不希望外部直接使用。
// 真需要时改这条注释并加进来即可，但默认尊重上游意图。
var staticModels = []Model{
	{ID: "sn-sensenova-6-8-flash", Name: "SenseNova-6.8-Flash", Context:256000, Output:63999, Reasoning: true, Images: true, Tools: true, ThinkingDefault: "level_1"},
	{ID: "sn-sensenova-6-8-flash-lite", Name: "SenseNova-6.8-Flash-Lite", Context:256000, Output:63999, Reasoning: true, Images: true, Tools: true, ThinkingDefault: "off", ThinkingCanDisable: true},
	{ID: "sn-qwen4-max", Name: "Qwen4-Max", Context:262144, Output:65536, Reasoning: true, Tools: true, ThinkingDefault: "off", ThinkingCanDisable: true},
	{ID: "sn-minimax-m4", Name: "MiniMax-M4", Context:262144, Output:65536, Reasoning: true, Tools: true, ThinkingDefault: "level_1"},
	{ID: "sn-glm-5-3", Name: "GLM-5.3", Context:262144, Output:65536, Reasoning: true, Tools: true, ThinkingDefault: "level_1"},
	{ID: "sn-glm-5-3-flash", Name: "GLM-5.3-Flash", Context:262144, Output:65536, Tools: true, ThinkingDefault: "level_1"},
	{ID: "sn-kimi-k3-1-pro", Name: "Kimi-K3.1-Pro", Context:262144, Output:65536, Reasoning: true, Tools: true, ThinkingDefault: "level_1"},
	{ID: "sn-deepseek-v4-1-flash-1017", Name: "DeepSeek-V4.1-Flash-1017", Context:262144, Output:65536, Reasoning: true, Tools: true, ThinkingDefault: "off", ThinkingCanDisable: true},
}

// StaticModelIDs 静态名单的 id 列表（给配置/面板用）。
func StaticModelIDs() []string {
	out := make([]string, 0, len(staticModels))
	for _, m := range staticModels {
		out = append(out, m.ID)
	}
	return out
}

// IsKnownModel 报告 id 是否在静态名单里。
//
// 用途：用户手填一个模型名时先本地校验，省一次 400。**不用于拦截** ——
// 上游随时可能上新模型，这里只做"疑似拼错"的提示。
func IsKnownModel(id string) bool {
	for _, m := range staticModels {
		if m.ID == id {
			return true
		}
	}
	return false
}

// catalogWire /llm/v2/model_catalog 的响应结构。
//
// 与 OpenAI 的 {"data":[{"id":...}]} 完全不同，是
// {"data":{"categories":[{"type":"chat","models":[{"model_name":...}]}]}}。
// 这也是为什么不能直接用 openaicompat 的 parseModelIDs。
// ★3.83 修正：c.call 已经用 envelope() 剥掉了外层 {"code","message","data"}，
// 所以这里拿到的是 **data 内部**（即 {"categories":[...]}），
// 不是完整的 {"data":{"categories":...}}。
//
// 之前的结构体多包了一层 Data，导致 parseCatalog 永远解出 0 个模型，
// 日志里表现为「model_catalog 里没解析出任何模型」。
// 实测上游原始响应确实是 {"biz_code","code","message","data":{...}}，
// 但那是**未剥壳**的样子；网关内部走到 parseCatalog 时已经剥过了。
type catalogWire struct {
	Categories []struct {
			Type          string            `json:"type"`
			DefaultModel  string            `json:"default_model"`
			DefaultModels map[string]string `json:"default_models"`
			Models        []struct {
				ModelName          string `json:"model_name"`
				Description        string `json:"description"`
				DisplayDescription string `json:"display_description"`
				Visible            *bool  `json:"visible"`
				APIProtocol        string `json:"api_protocol"`
				BillingCategory          string   `json:"billing_category"`
				Tags                     []string `json:"tags"`
				BillingMultiplier        float64  `json:"billing_multiplier"`
				BillingEffectiveMultiplier float64 `json:"billing_effective_multiplier"`
				BillingStatus            string   `json:"billing_status"`
				BillingStatusNote        string   `json:"billing_status_note"`
				Params             struct {
					RaccoonThinking struct {
						Supported bool `json:"supported"`
						// DisplayLevels上游声明的可选档位（[{value,label}]）。
						// **只允许从这里取值**：不猜 upstream认什么值，避免被判非官方客户端。
						DisplayLevels []struct {
							Value string `json:"value"`
							Label string `json:"label"`
						} `json:"display_levels"`
						// ★3.84：默认思考档位（"level_1"/"level_3"/"level_5"/"off"）。
						//
						//为什么必须透出这个字段：有些模型**默认不思考**，
						//实测 sn-deepseek-v4-1-flash-1017是 default_level="off"，
						//面板上看起来就像"这个模型没有思考能力"，其实它有。
						//把默认档位显示出来，用户一眼能看出"是没开，不是没有"。
						DefaultLevel string `json:"default_level"`
						// CanDisable用户能否关掉思考。can_disable=false表示默认档位
						//就是强制值（关不掉）；true表示有两态。
						CanDisable bool `json:"can_disable"`
					} `json:"raccoon_thinking"`
				} `json:"params"`
			} `json:"models"`
	} `json:"categories"`
}

// parseCatalog 从 model_catalog 响应里抽模型。
//
// includeHidden=false 时跳过 visible=false 项（默认）。只看 api_protocol=="chat"
// 的分类 —— office/v3 那类原生流不走这里。
func parseCatalog(raw []byte, includeHidden bool) ([]Model, error) {
	var w catalogWire
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, fmt.Errorf("parse model_catalog: %w", err)
	}
	out := make([]Model, 0, 16)
	for _, cat := range w.Categories {
		if t := strings.TrimSpace(cat.Type); t != "" && t != "chat" {
			continue
		}
		defaults := map[string]bool{}
		if d := strings.TrimSpace(cat.DefaultModel); d != "" {
			defaults[d] = true
		}
		for _, v := range cat.DefaultModels {
			if s := strings.TrimSpace(v); s != "" {
				defaults[s] = true
			}
		}
		for _, m := range cat.Models {
			id := strings.TrimSpace(m.ModelName)
			if id == "" {
				continue
			}
			if !includeHidden && m.Visible != nil && !*m.Visible {
				continue
			}
			name := strings.TrimSpace(m.Description)
			if name == "" {
				name = id
			}
			model := Model{
				ID: id,
				Name: name,
				Reasoning: m.Params.RaccoonThinking.Supported,
				Default: defaults[id],
				Tools: true, //实测标准 OpenAI协议，tool_calls原样穿透
				BillingMultiplier: m.BillingMultiplier,
				BillingEffectiveMultiplier: m.BillingEffectiveMultiplier,
				BillingStatus: m.BillingStatus,
				BillingNote: m.BillingStatusNote,
				BillingCategory: m.BillingCategory,
				Tags: m.Tags,
				ThinkingDefault: m.Params.RaccoonThinking.DefaultLevel,
				ThinkingLevels: func() []string {
					ls := make([]string,0, len(m.Params.RaccoonThinking.DisplayLevels))
					for _, lv := range m.Params.RaccoonThinking.DisplayLevels {
						if v := strings.TrimSpace(lv.Value); v != "" {
							ls = append(ls, v)
						}
					}
					return ls
				}(),
				ThinkingCanDisable: m.Params.RaccoonThinking.CanDisable,
			}
			// 视觉能力从 tags 判定（上游没有独立的 vision 布尔字段）。
			for _, tag := range m.Tags {
				t := strings.ToLower(strings.TrimSpace(tag))
				if t == "vision" || t == "image" || t == "multimodal" {
					model.Images = true
				}
			}
			out = append(out, model)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("model_catalog 里没解析出任何模型（body 前 200 字：%s）", truncate(string(raw), 200))
	}
	return out, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// modelCache 进程级模型缓存。
//
// 单账号探测即可：模型目录是**账号级**的（不同套餐可能不同），但同一实例内
// 各账号的目录实测一致；按 uid 缓存会让缓存命中率极低而收益为零。
type modelCache struct {
	mu       sync.Mutex
	models   []Model
	at       time.Time
	failAt   time.Time
	lastErr  string
	inflight bool
}

var (
	modelCacheMu sync.Mutex
	modelCaches  = map[string]*modelCache{} // key: instance name（本域固定 "xiaohuanxiong"）
)

func cacheFor(name string) *modelCache {
	modelCacheMu.Lock()
	defer modelCacheMu.Unlock()
	c := modelCaches[name]
	if c == nil {
		c = &modelCache{}
		modelCaches[name] = c
	}
	return c
}

// resetModelCache 清掉某实例的缓存（测试用）。
//
// ★包级全局缓存在测试里会串味：同一进程跑多个用例时，前一个用例塞进去的
// 模型会被后一个看到。测试开头调这个。
func resetModelCache(name string) {
	modelCacheMu.Lock()
	defer modelCacheMu.Unlock()
	delete(modelCaches, name)
}

// CachedModels 取模型列表（可能触发一次探测）。
//
// 返回 (models, source)，source ∈ {"probe","cache","static"}。
//
// 失败语义（照 3.72 的教训）：
//   - 有旧值 → 返旧值 + "cache"，**绝不返空**
//   - 没旧值 → 返静态表 + "static"
//   - 任何失败都打 WARN（不打日志会让整域消失且无法排查）
func (c *Client) CachedModels(ctx context.Context, token string) ([]Model, string) {
	cache := cacheFor("xiaohuanxiong")
	now := c.now()

	cache.mu.Lock()
	// 命中成功缓存
	if len(cache.models) > 0 && now.Sub(cache.at) < modelsTTL {
		out := append([]Model(nil), cache.models...)
		cache.mu.Unlock()
		return out, "cache"
	}
	// 负缓存期内：有旧值返旧值，没旧值返静态表
	if !cache.failAt.IsZero() && now.Sub(cache.failAt) < modelsFailCooldown {
		old := append([]Model(nil), cache.models...)
		err := cache.lastErr
		cache.mu.Unlock()
		if len(old) > 0 {
			return old, "cache"
		}
		if err != "" {
			log.Printf("WARN: [xiaohuanxiong] 模型探测处于负缓存期（%s），暂用静态表", err)
		}
		return append([]Model(nil), staticModels...), "static"
	}
	if cache.inflight {
		old := append([]Model(nil), cache.models...)
		cache.mu.Unlock()
		if len(old) > 0 {
			return old, "cache"
		}
		return append([]Model(nil), staticModels...), "static"
	}
	cache.inflight = true
	cache.mu.Unlock()

	models, err := c.probeModels(ctx, token)

	cache.mu.Lock()
	cache.inflight = false
	if err != nil {
		cache.failAt = now
		cache.lastErr = err.Error()
		old := append([]Model(nil), cache.models...)
		cache.mu.Unlock()
		// ★失败**不覆盖** cache.models —— 一次抖动不该清空目录
		log.Printf("WARN: [xiaohuanxiong] 模型探测失败（保留旧值 %d 个）：%v", len(old), err)
		if len(old) > 0 {
			return old, "cache"
		}
		return append([]Model(nil), staticModels...), "static"
	}
	cache.models = models
	cache.at = now
	cache.failAt = time.Time{}
	cache.lastErr = ""
	out := append([]Model(nil), models...)
	cache.mu.Unlock()
	log.Printf("[xiaohuanxiong] 模型探测成功：%d 个", len(out))
	return out, "probe"
}

// ResetModelProbeCooldown 清掉探测负缓存，让下一次 CachedModels 立刻回源（3.83）。
//
// ──为什么需要它 ────────────────────────────────────────────────────
//
// CachedModels 在探测失败后会记 5 分钟负缓存（避免把上游打成筛子）。
// 但这个负缓存有个明显的坏场景：**网关刚启动时池里没有该域账号**，
// 探测必然失败（token 为空） → 记负缓存 → 用户随后导入账号，
// 5 分钟内模型列表仍是静态兜底，面板看起来像"新账号没生效"。
//
// 实测撞到过：3 个账号都导入成功、余额也读得出，但模型广场的
// xhx_source 一直是 static，supports_tools 也是 false（静态表没有该字段）。
//
// 所以在「账号状态发生变化」的时机（导入成功 / 余额读成功）主动清一次，
// 让探测能立刻反映真实目录。
func ResetModelProbeCooldown() {
	c := cacheFor("xiaohuanxiong")
	c.mu.Lock()
	c.failAt = time.Time{}
	c.lastErr = ""
	c.mu.Unlock()
}
func (c *Client) probeModels(ctx context.Context, token string) ([]Model, error) {
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("没有可用账号（token 为空）")
	}
	pctx, cancel := context.WithTimeout(ctx, modelsProbeTimeout)
	defer cancel()
	data, err := c.call(pctx, http.MethodGet, PathCatalog, token, "", "", nil)
	if err != nil {
		return nil, err
	}
	return parseCatalog(data, false)
}
