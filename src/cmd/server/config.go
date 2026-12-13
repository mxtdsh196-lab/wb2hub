// config.go 加载 JSON 配置 + 环境变量覆盖。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"time"

	"workbuddy2api/internal/config"
	"workbuddy2api/internal/openaicompat"
	"workbuddy2api/internal/prompt"
)

// Config 顶层配置。
type Config struct {
	// Images 图片接口（3.47）：把 /v1/images/* 反代到 chatgpt2api。
	//
	// 上游是「ChatGPT 网页版 → OpenAI 图片接口」的转换层（含 Sentinel PoW 求解、
	// 图片落盘缓存）。网关只做转发 + 鉴权换名，不重复实现。
	Images ImagesConfig `json:"images"`
	// Proxy 出站代理（如 http://127.0.0.1:7890），空 = 直连。
	//
	// 用途：Clash / mihomo 的「系统代理」只改 HTTP_PROXY 环境变量，而本网关是
	// 原生 TCP + 自建 Transport，**不读**环境变量 —— 所以必须在这里显式填它的
	// 混合端口。这样只影响网关自己的请求，其它 App 完全不受影响（不必开 TUN）。
	// 注意：填了之后国内域名也会先到代理，由 Clash 按规则决定直连还是走节点。
	Proxy string `json:"proxy"`
	Listen    string `json:"listen"`     // ":7863"
	APIKey    string `json:"api_key"`    // 空 = 不鉴权
	AuthDir   string `json:"auth_dir"`   // ./auths
	StateFile string `json:"state_file"` // ./data/state.json

	Server struct{} `json:"server"` // 已退役段：max_body_mb 移除后无字段；旧配置该段下任意键因 JSON 未知字段而自然忽略

	Cooldown struct {
		// hard_credit / err_threshold / err_cooldown 三个历史键已退役：
		// 硬冷却固定为次日 04:00（CooldownUntilTomorrow4AM），连续错误语义并入熔断器。
		// 旧 config 中的这些键因 JSON 未知字段而自然忽略，不报错。
		SoftRate string `json:"soft_rate"` // "600s"，软限流冷却基数
		// SoftRateMax 软冷却指数退避的封顶，默认 "24h"。
		//
		// ★3.87：2h → 24h。这个值同时是「上游明示时长的截断帽」
		// （pool.cappedSoftUntilLocked 用它算 cap），所以 2h 会把
		// 「明日 00:00 重置」截成 2 小时，然后每隔 2 小时撞一次墙。
		// 与 internal/pool.defaultSoftRateMax 保持一致。
		// 空值回落默认，非法值报错（处理风格同 soft_rate）。
		SoftRateMax string `json:"soft_rate_max"` // "24h"
	} `json:"cooldown"`

	Schedule config.Schedule `json:"schedule"`

	// Admin 运维管理端点开关（issue #138/#118）。默认**关闭**：管理能力默认不暴露，
	// 避免「开了网关就等于开了账号管理面」。开启后
	// /admin/accounts/{uid}/{disable,enable,revive} 可用；鉴权与 /status 同源
	// （withAuth + 同一个 api_key，不另立管理密钥）。
	Admin struct {
		Enabled bool `json:"enabled"` // 默认 false
	} `json:"admin"`

	// Alerting 可用性阈值告警（2.28 从上游移植）。缺省全关：Enabled=false 时
	// 不起 goroutine、不发任何 HTTP，行为零变化。
	//
	// 设计边界（同上游）：只读健康快照 → 越界 POST 到运维自备 webhook，
	// **从不调用上游**；边沿触发 + 迟滞防抖，持续越界不刷屏。
	Alerting struct {
		Enabled    bool   `json:"enabled"`
		WebhookURL string `json:"webhook_url"`
		// Secret 非空时对 body 做 HMAC-SHA256 签名，写入 X-WB2A-Signature 头，
		// 接收端可校验来源。
		Secret string `json:"secret"`
		// IntervalSeconds 评估周期，默认 30。
		IntervalSeconds int `json:"interval_seconds"`
		// TimeoutSeconds webhook 请求超时，默认 5；投递超时不阻塞主流程。
		TimeoutSeconds int `json:"timeout_seconds"`
		// StartupGraceSeconds 启动宽限（避开 auths 尚未 sync 的 0 健康态），默认 30。
		StartupGraceSeconds int `json:"startup_grace_seconds"`
		// MinHealthyCN / MinHealthyGlobal realm 最低可接受健康账号数：**低于**该值告警。
		// 0 = 关闭该规则 —— global 默认 0：纯 CN 部署没有 global 账号，
		// 若默认开启会常驻误报。
		MinHealthyCN     int `json:"min_healthy_cn"`
		MinHealthyGlobal int `json:"min_healthy_global"`
		// RecoverHealthy 恢复阈值（迟滞上沿），应 > MinHealthy*；默认 1。
		RecoverHealthy int `json:"recover_healthy"`
		// BreakerThreshold 熔断中账号数阈值；0 = 关闭该规则。
		BreakerThreshold int `json:"breaker_threshold"`
		// ForTicks / ClearTicks 连续满足多少拍才触发/解除（防抖），默认 2/2。
		ForTicks   int `json:"for_ticks"`
		ClearTicks int `json:"clear_ticks"`
		// SendResolve 恢复时是否也发一条 event=resolve 通知，默认 false。
		SendResolve bool `json:"send_resolve"`
	} `json:"alerting"`

	Global struct {
		// Enabled global realm 路由开关。缺省 true：Realm() 正常把 realm=global/
		// domain=workbuddy.ai 的账号判为 global 并路由 global base/路径。
		// 显式 "enabled": false 关闭（逃生门，纯 CN 锁定：即便 auth 写了 realm=global
		// 也不路由，auth.Realm() 双保险的第一道闸）。纯 CN 部署行为不变：CN 账号
		// 恒判 cn，global base 只在 realm=global 的账号上被使用。
		Enabled bool `json:"enabled"`
		// ChatBase / BillingBase 国际版上游 base 覆盖；空 = 回落内置默认
		// https://www.workbuddy.ai（D5，internal/upstream.defaultGlobalBase）。
		ChatBase    string `json:"chat_base"`
		BillingBase string `json:"billing_base"`
	} `json:"global"`

	// Rotate 模型轮转（2.31）：把用户自选的多个模型聚合成一个**虚拟模型名**，
	// 客户端请求该名时按策略在候选间轮转。候选可含 realm 前缀（cn:/global:/trae:）。
	//
	// 用途：客户端（Operit）只能选一个模型名，但用户想让请求在多个模型间分摊
	// （避开单模型限额、或偏好不同模型）。网关侧做轮转，客户端无感。
	Rotate struct {
		// Enabled 是否启用（缺省 false：不启用，/v1/models 不列该虚拟模型）。
		Enabled bool `json:"enabled"`
		// Name 虚拟模型名（客户端请求它即触发轮转）。缺省 "rotate"。
		// 裸名（不带 realm 前缀）——它本身不是真实上游模型。
		Name string `json:"name"`
		// Models 候选真实模型列表，可含 realm 前缀（如 "cn:glm-4.6"、"trae:Doubao-Seed-2.1-Pro"）。
		// 轮转轮到的那个直接作为本次请求的真实模型（前缀由 resolveModel 正常剥离）。
		Models []string `json:"models"`
		// Strategy 轮转策略："round_robin"（缺省，按序循环）/ "random"（随机）。
		Strategy string `json:"strategy"`
	} `json:"rotate"`

	// Fallback 模型降级链（2.67）：给主模型配备选，主模型在池里**无可用账号**时
	// 自动切到备选（对客户端透明）。覆盖"某模型全池不可用"这个最常见场景；
	// 不覆盖"打到上游后中途失败再换模型"（见 internal/server/fallback.go 的取舍说明）。
	Fallback struct {
		// Enabled 开关（缺省 false：零回归）。
		Enabled bool `json:"enabled"`
		// Chains 主模型 → 备选列表（按优先级）。键与值都可用带前缀或裸名。
		Chains map[string][]string `json:"chains,omitempty"`
	} `json:"fallback"`

	Trae struct {
		// Enabled trae realm 路由开关。缺省 true：realm=trae 的账号走 Trae 上游
		// （Cloud-IDE-JWT 头 + SOLO 请求体改写 + 自有 SSE 格式），/v1/models 列出
		// trae: 前缀模型。显式 "enabled": false 关闭（逃生门：不列模型、不路由）。
		//
		// 为什么默认开：无 trae 账号时该域自然为空（realm_totals.trae.healthy=0），
		// 列出静态模型名单不影响既有 CN/global 行为；关闭开关只为排障用。
		Enabled bool `json:"enabled"`
	} `json:"trae"`

	Qoder struct {
		// Enabled qoder realm路由开关。缺省 true：realm=qoder的账号走 Qoder上游
		// （COSY签名 +信封式 SSE +自定义 Base64请求体），/v1/models列出
		// qoder:前缀模型。显式 "enabled": false关闭（逃生门：不列模型、不路由）。
		//
		//为什么默认开：无 qoder账号时该域自然为空（realm_totals.qoder.healthy=0），
		//不影响既有 CN/global行为；关闭开关只为排障用。
		Enabled bool `json:"enabled"`
	} `json:"qoder"`

	Minimax struct {
		// Enabled minimax realm路由开关。缺省 true：realm=minimax的账号走
		// MiniMax Code上游（三签名 +建会话 + agent-stream域 SSE），/v1/models
		//列出 minimax:前缀模型。显式 "enabled": false关闭（逃生门）。
		//
		//为什么默认开：无 minimax账号时该域自然为空
		// （realm_totals.minimax.healthy=0），不影响既有 CN/global行为。
		Enabled bool `json:"enabled"`
	} `json:"minimax"`

	Monkeycode struct {
		// Enabled monkeycode realm路由开关。缺省 true：realm=monkeycode的账号走
		// MonkeyCode上游（Cookie认证 +建任务 + WebSocket事件流），/v1/models
		//列出 monkeycode:前缀模型（从上游目录动态拉取，不硬编码）。
		//
		//为什么默认开：无该域账号时自然为空，不影响既有行为。
		Enabled bool `json:"enabled"`
	} `json:"monkeycode"`

	// OpenAICompat 通用 OpenAI 兼容上游（3.73）。
	//
	// ── 这是什么 ──────────────────────────────────────────────────────
	//
	// 一个**可配置**的渠道：填 base_url + 导入 API Key，就能把任意
	// OpenAI 兼容平台（LobsterAI / Loomy / TokenRouter / OpenRouter /
	// 各类 one-api 站）接进模型广场与账号池。
	//
	// ── 为什么值得单开一个段而不是又写一家 ────────────────────────────
	//
	// 项目已有 9 个 realm 都是一家一写（2500-4900 行），而这些都是标准
	// OpenAI 协议 —— 再写第四家就是纯重复。更关键的是：**minimax 域拿不到
	// tool_calls**（agent 黑盒，工具在它自己容器里跑），而 OpenAI 兼容上游
	// 天然支持 tools，这条通道正好补上那个缺口。
	//
	// ── 不预置任何平台配置 ────────────────────────────────────────────
	//
	// 刻意留空：各平台的风控策略随时变（LobsterAI 明确写着「勿通过第三方
	// 反向代理」并会回 40302 TEMP_RESTRICTED），预置配置等于把用户往坑里带。
	// 要接哪家，自己填 URL + Key。
	OpenAICompat struct {
		// Enabled 总开关。缺省 false：没配实例时本来也没作用，但显式关掉
		// 能让「我明明配了为什么不生效」这类问题一眼可查。
		Enabled bool `json:"enabled"`
		// Instances 实例列表。每个实例 = 一个 realm + 一个模型前缀。
		Instances []openaicompat.Instance `json:"instances"`
	} `json:"openai_compat"`

	Upstream struct {
		// TimeoutSeconds 短 RPC（refresh/checkin/balance/FetchModels）总时长上限，默认 120。
		TimeoutSeconds int `json:"timeout_seconds"`
		// HeaderTimeoutSeconds 聊天 SSE 首字节前（响应头）上限；<=0 回落 TimeoutSeconds。
		HeaderTimeoutSeconds int `json:"header_timeout_seconds"`
		// IdleTimeoutSeconds 聊天 SSE 流中空闲上限（活跃吐数据续命不掐）；<=0 回落默认 300。
		IdleTimeoutSeconds int `json:"idle_timeout_seconds"`
		// UserAgent 出站 User-Agent 显式覆盖（非空时全路径生效，优先于默认三段式）。
		// 全部出站请求生效：chat/refresh/checkin/balance/report/travel/FetchModels。
		// issue #42 深挖：官网「使用端」列基于出站请求 UA 的服务端归因，官方 WorkBuddy
		// 桌面 UA 为 `WorkBuddy/<version>`。默认值已对齐官方（A 段变更），用户仍可配完全
		// 自定义值改写。
		UserAgent string `json:"user_agent"`
		// ClientVersion WorkBuddy 客户端版本段（出站 UA 的 `WorkBuddy/<ver>` 与白名单
		// 头组 X-IDE-Version 的取值）。空 = 内置默认（对齐官方 5.5.4 分发包）；
		// 显式配置（如升级后的桌面包版本）则随配置走。
		ClientVersion string `json:"client_version"`
		// CliVersion 出站 UA 中 `CLI/<ver>` 段的版本。空 = 内置默认（对齐官方内置 CLI
		// 2.165.0）；显式配置则随配置走。
		CliVersion string `json:"cli_version"`
		// OmitCodeBuddyRequest 为 true 时不发 X-CodeBuddy-Request 头。
		//
		// ──为什么做成开关而不是直接删 ─────────────────────────────
		// 我们的注释写它是「官方客户端风控闸门头，所有 API 请求必带」（D1），
		// 而同源的 dsh-workbuddy-panel 分支说新版官方客户端不再发这个头、要去掉。
		// 两个逆向结论直接矛盾，必须靠 A/B 实测决定，不能凭任一方说法改。
		// 留成开关后：默认仍发（保持现状零回归），排障时可单独关掉对比。
		OmitCodeBuddyRequest bool `json:"omit_codebuddy_request"`

		// DeviceToken 设备风控 Token（X-Device-Token 头）全局兜底。
		// 容器内无桌面端 Turing SDK，这是把外部生成的 token 注入的入口；空 = 不注入。
		// 每号覆盖优先级：auths 文件 device_token > 本全局值 > DeviceTokenFile（文件兜底）。
		DeviceToken string `json:"device_token"`
		// DeviceTokenFile 宿主落盘的 device token 文件路径（可选，空 = 不读文件）。
		// 读取频率限 5 分钟一次缓存，>1KB 或读失败则忽略（优雅降级不注入）。
		DeviceTokenFile string `json:"device_token_file"`
		// ClientName 用量归属头 X-Product/X-IDE-Name/X-IDE-Type 的取值。
		// 空（缺省）= "WorkBuddy"：伪造官方桌面端指纹（X-IDE-* 四头 + X-Agent-Purpose，
		// 上游用量归因不再出现 client/agentPurpose 为空的网关特征）。
		// 显式配 "SaaS" 还原旧行为（仅 X-Product="SaaS"，不设 X-IDE-*）。
		ClientName string `json:"client_name"`
		// PassthroughIP 是否透传客户端 IP（X-Forwarded-For/X-Real-IP 首段）给上游。
		// 缺省 false（反代安全边界：不把内网/代理 IP 暴露给上游）；true 才透传。
		PassthroughIP bool `json:"passthrough_ip"`
	} `json:"upstream"`

	Features struct {
		// SanitizeBlacklistFingerprints 出站请求体黑名单指纹脱敏（默认 true；false 完全还原）。
		SanitizeBlacklistFingerprints bool `json:"sanitize_blacklist_fingerprints"`
	} `json:"features"`

	Prompt struct {
		// Mode passthrough（默认）= 透传客户端原始 system（降级重试仍会切到 Degraded）；
		// custom = 网关用自有系统提示词替换客户端 system/developer（显式配置仍可覆盖回替换）；
		// append = 两者并用：开头连续 system/developer 块后插网关 system，既有消息逐字不动（issue #129）。
		Mode string `json:"mode"` // "custom" / "append" / "passthrough"
		// File 提示词文件路径；空 = 内置默认 defaultprompt.md；
		// 路径非空但不可读 → 启动报错（fail fast，避免静默回落到内置默认）。
		File string `json:"file"`
		// Reinforce 末尾重申开关（2.39）。true 时在 messages **末尾**追加一条
		// system 消息重申"网关规则始终优先"（见 internal/prompt.Reinforce）。
		//
		// 动机：LLM 有近因偏好，而 Rewrite/Append 把网关提示词放在**开头** ——
		// 客户端把角色卡写在靠后的 user 消息时，那段人设反而"更近"，
		// 表现为"custom 设了但 AI 老违反指令"。末尾重申补偿这个位置劣势。
		// 缺省 false（opt-in：不改默认行为，用户要更强约束才显式打开）。
		//
		// ⚠️ 它**不能**保证模型一定听话（prompt 无强制力），只是把规则放到最近处。
		Reinforce bool `json:"reinforce"`
		// ReinforceFile 重申文案文件路径；空 = 内置 reminder.md。
		// 同 File：路径非空但不可读 → 启动报错（fail fast）。
		ReinforceFile string `json:"reinforce_file"`
	} `json:"prompt"`

	// PromptText 解析后的系统提示词文本（custom/append 模式使用）。
	PromptText string `json:"-"`
	// ReinforceText 解析后的末尾重申文案（prompt.reinforce=true 时使用）。
	ReinforceText string `json:"-"`

	Upstash struct {
		URL   string `json:"url"`   // 空 = 纯内存模式；支持完整 rediss:// URL 或 https://xxx.upstash.io host
		Token string `json:"token"` // url 非完整连接串时用于组装 rediss://default:<token>@<host>:6379
	} `json:"upstash"`

	Pool struct {
		MaxInFlight        int    `json:"max_in_flight"`        // 单账号最大在途请求数，0 = 不限
		MaxInFlightGlobal  int    `json:"max_in_flight_global"` // global 域单账号在途上限（WAF 403 风控分档），0 = 回落 max_in_flight
		BreakerThreshold   int    `json:"breaker_threshold"`    // 连续失败次数触发熔断，默认 3
		BreakerCooldown    string `json:"breaker_cooldown"`     // 基础熔断时长，默认 "30m"
		BreakerCooldownMax string `json:"breaker_cooldown_max"` // 指数退避封顶，默认 "6h"
		// 连败降权（issue #114「累计错误率高/连续失败 N 次的账号移出候选池一段时间」）：
		// ErrClient/传输层这类「不罚号」失败连续计数，达阈临时出池。与冷却/熔断
		// 并存取更长者不叠加。默认 5 次 / 10m。
		DegradeThreshold   int     `json:"degrade_threshold"`    // 连败次数触发降权，默认 5
		DegradeCooldown    string  `json:"degrade_cooldown"`     // 降权时长（固定，非指数退避），默认 "10m"
		DegradeCooldownMax string  `json:"degrade_cooldown_max"` // 降权时长的上限钳制，默认 "2h"（仅当 cooldown 超该值才钳制）
		IdleWeightPerHour  float64 `json:"idle_weight_per_hour"` // 闲置补偿：每小时未用 +0.5 权重
		IdleWeightMax      float64 `json:"idle_weight_max"`      // 闲置补偿封顶，默认 5.0
		// ExpiringSoon 快过期积分窗口（如 "168h"=7天）：签到查余额时，到期时间在此窗口内
		// 的积分被标记为"快过期"，选号优先消耗（issue:积分过期）。空/0 = 禁用分桶。
		ExpiringSoon string `json:"expiring_soon"`
		// CostExploreInterval costTier 条件探索窗口（issue #136 方案 a′）：tier 0
		// 垄断层存在且 tier 1 有成员时，距上次探索 ≥ 窗口则本次 pick 生效层切
		// tier 1-only（探索=搭车改道，零新增上游请求；成功即毕业，失败走既有
		// 错误策略）。默认 "30m"（≤48 次/天/模型）；"0" 关停（完全回到现状行为）；
		// 空值回落默认。
		CostExploreInterval string `json:"cost_explore_interval"`
	} `json:"pool"`
	// Quota额度上限策略（3.27，见 internal/pool/quota_limit.go）。
	//
	//缺省 fixed +200M/号：这是用户实测的 CodeBuddy每账号额度
	// （5个号合计约900M～1B）。dynamic用最近 N次429的参考值取平均，
	//但只在容差外才采信（容差内视为测量误差，仍用 base）。manual直接覆盖。
	Quota struct {
		Mode      string `json:"mode"`      // "fixed"(默认) / "dynamic" / "manual"
		Base      int64  `json:"base"`      //单号基准额度，0/空 =200M
		Tolerance int64  `json:"tolerance"` //容差，0 =10M；显式 -1 =无容差
		Manual    int64  `json:"manual"`    // mode=manual时生效，<=0 =回落 base
		Samples   int    `json:"samples"`   //动态模式取最近几次429，0 =5
	} `json:"quota"`

	SessionSticky struct {
		Enabled    bool   `json:"enabled"`     // 默认 true
		TTL        string `json:"ttl"`         // 会话绑定 TTL，默认 "12h"
		GCInterval string `json:"gc_interval"` // 会话 GC 周期，默认 "5m"
		// BindFile 粘性绑定的本地落盘路径；空 = 由 state_file 同目录推导
		// （data/binds.json）。手机端没有 Upstash，靠这个文件跨进程重启保粘性。
		BindFile string `json:"bind_file"`
	} `json:"session_sticky"`

	// 解析后
	SoftRateDur         time.Duration `json:"-"`
	SoftRateMaxDur      time.Duration `json:"-"`
	BreakerCooldownDur  time.Duration `json:"-"`
	BreakerCooldownMaxD time.Duration `json:"-"`
	DegradeCooldownDur  time.Duration `json:"-"`
	DegradeCooldownMaxD time.Duration `json:"-"`
	SessionTTL          time.Duration `json:"-"`
	SessionGCInterval   time.Duration `json:"-"`
	ExpiringSoonDur     time.Duration `json:"-"`
	// CostExploreIntervalDur 解析后的 costTier 探索窗口（issue #136）；0 = 关停。
	CostExploreIntervalDur time.Duration `json:"-"`
}

// ImagesConfig 图片接口上游配置。
type ImagesConfig struct {
	// Enabled 总开关（缺省 true）。
	Enabled bool `json:"enabled"`
	// Upstream 上游地址，缺省 http://127.0.0.1:18090（同机 chatgpt2api）。
	Upstream string `json:"upstream"`
	// APIKey 上游的 **业务** 密钥（其 config [app] api_key），不是管理密钥 app_key。
	APIKey string `json:"api_key"`
	// AppKey 上游的 **管理** 密钥（其 config [app] app_key），给 /v1/admin/* 用。
	// 缺省 chatgpt2api。与 APIKey 不是同一个东西：上游 /v1/images/* 校验 api_key，
	// /v1/admin/* 校验 app_key。合并成一个字段会让 token 池管理恒 401。
	AppKey string `json:"app_key"`
}

// Default 默认配置。
func Default() *Config {
	c := &Config{
		Listen:    ":7863",
		APIKey:    "",
		AuthDir:   "./auths",
		StateFile: "./data/state.json",
	}
	c.Cooldown.SoftRate = "600s"
	c.Cooldown.SoftRateMax = "24h"
	// 排程段默认值由 internal/config 集中维护（cmd/server 与 cmd/activity 共用，
	// 消除 issue #49 的默认值漂移）。
	c.Schedule = config.DefaultSchedule()
	c.Upstream.TimeoutSeconds = 120
	// HeaderTimeoutSeconds/IdleTimeoutSeconds 默认 0（未设置态），回落见 normalize()。
	c.Upstream.HeaderTimeoutSeconds = 0
	c.Upstream.IdleTimeoutSeconds = 0
	// Global.Enabled 缺省 true（纯 CN 行为不变：CN 账号恒判 cn，global base 不被使用）；
	// ChatBase/BillingBase 缺省空（回落内置默认）。
	c.Global.Enabled = true
	// Trae.Enabled 缺省 true（无 trae 账号时该域自然为空，不改变既有行为；
	// 显式 false 为排障逃生门：不列 trae 模型、不路由 trae 请求）。
	c.Trae.Enabled = true
	// Qoder.Enabled 缺省 true（同 trae：无 qoder 账号时该域自然为空，
	// 显式 false 为排障逃生门：不列 qoder 模型、不路由 qoder 请求）。
	c.Qoder.Enabled = true
	// Minimax.Enabled缺省 true（同 qoder：无 minimax账号时该域自然为空，
	//显式 false为排障逃生门：不列 minimax模型、不路由 minimax请求）。
	c.Minimax.Enabled = true
	// Monkeycode.Enabled缺省 true（同 minimax：无该域账号时自然为空，
	//显式 false为排障逃生门：不列 monkeycode模型、不路由该域请求）。
	c.Monkeycode.Enabled = true
	// Images 缺省：默认启用，上游指向本机 18090（chatgpt2api）。
	// 没装 chatgpt2api 时它会返回 502 并提示「上游不可用」，不影响其它域。
	// 缺省启用：图片路由是独立功能，上游没起时只让 /v1/images/* 回 502，
// 不影响 chat。想彻底关掉就把这一段注释掉或把 Enabled 写死 false。
c.Images.Enabled = true
if c.Images.Upstream == "" {
		c.Images.Upstream = "http://127.0.0.1:18090"
	// ★ 业务密钥（/v1/images/*）——必须与 ImageUpstream.API_KEY 一致。
	// 它不是管理密钥（app_key）：上游 /v1/images/* 与 /v1/admin/* 是两套校验，
	// 传错会被上游 401，而网关侧只看到 EOF，极难定位。
	}
	if c.Images.APIKey == "" {
		c.Images.APIKey = "wb2hub-images"
	}
	if c.Images.AppKey == "" {
		c.Images.AppKey = "chatgpt2api"
	}
	// Rotate缺省：不启用（Enabled=false）。启用后 Name缺省 "rotate"、Strategy缺省
	// "round_robin" 在 normalize 里补（此处只保证零值可读）。
	if c.Rotate.Name == "" {
		c.Rotate.Name = "rotate"
	}
	if c.Rotate.Strategy == "" {
		c.Rotate.Strategy = "round_robin"
	}
	// 出站指纹默认伪造官方 WorkBuddy 桌面端：UA 三段式 + X-IDE-* 头组
	// （upstream.Client 的 attributionClientName 空值也回落 WorkBuddy，双保险）；
	// 显式 client_name="SaaS" 还原旧行为。
	c.Upstream.ClientName = "WorkBuddy"
	c.Features.SanitizeBlacklistFingerprints = true
	c.Prompt.Mode = "passthrough" // 缺省 passthrough：默认透传客户端原始 system；显式配置 custom 仍可覆盖回替换
	c.Pool.MaxInFlight = 3
	// MaxInFlightGlobal 缺省 2：global 域 WAF 风控更紧，压低单号并发（WAF 403
	// 修复 P1-1）；0/负数 normalize 回落。显式 0 需配 -1 之外的方式关闭分档
	// ——这里约定 0 = 未设置回落默认 2（与 max_in_flight 的 0=不限语义不同，
	// 分档键的 0 没有合理语义，回退分档默认最稳）。
	c.Pool.MaxInFlightGlobal = 2
	c.Pool.BreakerThreshold = 3
	c.Pool.BreakerCooldown = "30m"
	c.Pool.BreakerCooldownMax = "6h"
	c.Pool.DegradeThreshold = 5
	c.Pool.DegradeCooldown = "10m"
	c.Pool.DegradeCooldownMax = "2h"
	c.Pool.IdleWeightPerHour = 0.5
	c.Pool.IdleWeightMax = 5.0
	c.Pool.ExpiringSoon = "168h" // 快过期窗口默认 7 天：官方活动奖励积分多在两周内过期
	// costTier 探索默认 30m（issue #136：垄断破除 + 搭车改道零新增请求）；"0" 关停。
	c.Pool.CostExploreInterval = "30m"
	c.SessionSticky.Enabled = true
	// TTL 12h（原 30m）：绑定语义是「空闲超时」而非「存活上限」——每次命中都
	// 滚动续期（见 session.touch），所以只要对话还在用，绑定不会因 TTL 到期而丢。
	// 30m 的问题是：离开半小时回来接着同一个对话，就会换号，上游 prompt cache
	// 前缀白攒。放宽到 12h 后「还在用 → 恒同号；不用了 → 自然释放」。
	c.SessionSticky.TTL = "12h"
	c.SessionSticky.GCInterval = "5m"
	// 可用性告警缺省值（2.28 移植）：默认**关闭**，开了才有行为。
	// 阈值语义：MinHealthy* 是"低于它才告警"，0 = 关闭该规则。
	// global 缺省 0 是刻意的 —— 纯 CN 部署没有 global 账号，默认开启会常驻误报。
	c.Alerting.Enabled = false
	c.Alerting.IntervalSeconds = 30
	c.Alerting.TimeoutSeconds = 5
	c.Alerting.StartupGraceSeconds = 30
	c.Alerting.MinHealthyCN = 1
	c.Alerting.MinHealthyGlobal = 0
	c.Alerting.RecoverHealthy = 1
	c.Alerting.BreakerThreshold = 0
	c.Alerting.ForTicks = 2
	c.Alerting.ClearTicks = 2
	return c
}

// Load 从文件读，再用 WB2A_* env 覆盖。
func Load(path string) (*Config, error) {
 c := Default()
 if path != "" {
 raw, err := os.ReadFile(path)
 if err != nil {
 return nil, fmt.Errorf("read config: %w", err)
 }
 if err := json.Unmarshal(raw, c); err != nil {
 return nil, fmt.Errorf("parse config: %w", err)
 }
 }
 // ★3.76：openai-compat预置实例。
 //
 //判据用 `Instances == nil`（而不是 len==0）——这两者能区分「用户没写
 //这个键」和「用户显式写了空数组」：
 // · JSON里没有该键 → nil →装预置实例
 // · `"instances": []` →非 nil空切片 → **尊重用户意图，不装**
 //
 //这样用户想彻底关掉时写一个空数组就行，不会被预置配置"粘"回来。
 // （同一原因这里不判 Enabled：预置时一并置 true，否则装了也不生效。）
 if c.OpenAICompat.Instances == nil {
 //直接给字段赋值，不构造匿名结构体 ——Config.OpenAICompat是内联匿名
 // struct类型，另写一个"相同形状"的匿名 struct在 Go里是**不同类型**，
 //不能赋值（编译报错）。这里逐个字段写反而最稳。
 c.OpenAICompat.Enabled = true
 c.OpenAICompat.Instances = []openaicompat.Instance{defaultLobsterAI()}
 }
 applyEnv(c)
 if err := c.normalize(); err != nil {
 return nil, err
 }
 return c, nil
}

// defaultOpenAICompat预置的 openai-compat实例（3.76）。
//
 // ──为什么预置 ──────────────────────────────────────────────
 //
 //用户明确要「把可以自动续期的域加上去」。空白配置意味着他得先手工
 //查一堆端点才知道怎么填 ——预置一份能跑的配置，他只要导入 API Key。
 //
 // ──预置了什么 ──────────────────────────────────────────────
 //
 //	LobsterAI（有道龙虾）：250积分 +每日100（30天有效），有 refresh端点。
 //
 //端点与协议细节来源：GitHub ThedoRap/free-riding-agent的
 // accounts/providers/lobsterai.js（该实现已跑通并记录了官方客户端观测值）。
 //
 // ──必须知道的限制（预置≠可用） ──────────────────────────────
 //
 //1. **没有 API Key就完全不能用**。预置的只是"怎么连"，不是"有额度"。
 //2. LobsterAI上游明确反第三方转接（固定 UA会回40302
 // TEMP_RESTRICTED「勿通过第三方反向代理或插件转接」）。所以这里
 //配了 ua_template + client_version_url伪装官方客户端形态，
 //但**风控随时可能升级**，失败时面板会如实报错。
 //3. refresh必须回传 uuid/firstKeyfrom/latestKeyfrom（登录时客户端
 //生成），所以 RefreshExtra已配好 ——导入时这三个字段必须一起给，
 //缺了导入端点会明确拒绝（不会给你一个"到期就废"的账号）。
 //
 // ──为什么只预置 LobsterAI ──────────────────────────────────
 //
 //小浣熊（商汤）也有 refresh，但公开实现里只有 chat端点
 // （xiaohuanxiong.com/api/web/llm/v2/chat/completions）**没有** models
 //与 refresh端点。编一个 URL进去等于给用户一个看起来配好、实际必失败
 //的域 ——那比不预置更糟。等拿到真实 key实测出端点再补。
 // defaultLobsterAI有道龙虾的预置配置。
 //
 //每个字段的来源都在注释里标明，便于上游变更时定位要改哪一行。
 func defaultLobsterAI() openaicompat.Instance {
 const base = "https://lobsterai-server.youdao.com"
 return openaicompat.Instance{
 Name: "lobsterai",
 BaseURL: base + "/api/proxy/v1/chat/completions",
 //模型列表：GET /api/models/available（Bearer）。
 ModelsURL: base + "/api/models/available",
 //续期：POST /api/auth/refresh（无 Bearer，只带 refresh_token +下面三个字段）。
 RefreshURL: base + "/api/auth/refresh",
 // ★这三个字段是续期的硬要求：登录时客户端生成、续期原样回传。
 //缺任何一个 →续期失败 →用户只能重登。参考实现把它标注为
 // 「最容易漏掉的地方」。
 RefreshExtra: []string{"uuid", "firstKeyfrom", "latestKeyfrom"},
 // ★不带这两个能力头会分别出问题：
 // ·缺 kimi-k3-agentic-v1 →模型列表只回25个（少 kimi-k3）
 // ·缺 thinking-level-control-v1 → reasoning_effort:"off"直接500
 ExtraHeaders: map[string]string{
 "X-LobsterAI-Client-Capabilities": "kimi-k3-agentic-v1,thinking-level-control-v1",
 },
 // ★ UA必须带**动态版本号**：固定 UA（如 LobsterAI/0.1.0）会触发
 //40302 TEMP_RESTRICTED。官方客户端与 opencode-lobster-auth实测都用
 // LobsterAI/<实时版本号>，版本号从下面这个第三方接口拉。
 UATemplate: "LobsterAI/{version}",
 ClientVersionURL: "https://api-overmind.youdao.com/openapi/get/luna/hardware/lobsterai/prod/update",
 //拉不到版本号时的兜底值（2026-11-22实测的最后一个已知值）。
 FallbackClientVersion: "2026.11.20",
 // chat端点只支持 SSE：上游对 stream:false的行为未验证，
 //参考实现也只走流式。强制 stream:true避免拿到半截响应。
 ForceStream: true,
 TimeoutSec:30,
 }
 }

func applyEnv(c *Config) {
	if v := os.Getenv("WB2A_LISTEN"); v != "" {
		c.Listen = v
	}
	if v := os.Getenv("WB2A_API_KEY"); v != "" {
		c.APIKey = v
	}
	if v := os.Getenv("WB2A_AUTH_DIR"); v != "" {
		c.AuthDir = v
	}
	if v := os.Getenv("WB2A_STATE_FILE"); v != "" {
		c.StateFile = v
	}
	if v := os.Getenv("WB2A_SOFT_RATE"); v != "" {
		c.Cooldown.SoftRate = v
	}
	if v := os.Getenv("WB2A_SOFT_RATE_MAX"); v != "" {
		c.Cooldown.SoftRateMax = v
	}
	if v := os.Getenv("WB2A_TIMEOUT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.Upstream.TimeoutSeconds = n
		}
	}
	if v := os.Getenv("WB2A_HEADER_TIMEOUT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.Upstream.HeaderTimeoutSeconds = n
		}
	}
	if v := os.Getenv("WB2A_IDLE_TIMEOUT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.Upstream.IdleTimeoutSeconds = n
		}
	}
	if v := os.Getenv("WB2A_USER_AGENT"); v != "" {
		c.Upstream.UserAgent = v
	}
	if v := os.Getenv("WB2A_DEVICE_TOKEN"); v != "" {
		c.Upstream.DeviceToken = v
	}
	if v := os.Getenv("WB2A_DEVICE_TOKEN_FILE"); v != "" {
		c.Upstream.DeviceTokenFile = v
	}
	if v := os.Getenv("WB2A_CLIENT_NAME"); v != "" {
		c.Upstream.ClientName = v
	}
	if v := os.Getenv("WB2A_CLIENT_VERSION"); v != "" {
		c.Upstream.ClientVersion = v
	}
	if v := os.Getenv("WB2A_CLI_VERSION"); v != "" {
		c.Upstream.CliVersion = v
	}
	if v := os.Getenv("WB2A_PASSTHROUGH_IP"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Upstream.PassthroughIP = b
		}
	}
	if v := os.Getenv("WB2A_SANITIZE_FINGERPRINTS"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Features.SanitizeBlacklistFingerprints = b
		}
	}
	if v := os.Getenv("WB2A_PROMPT_MODE"); v != "" {
		c.Prompt.Mode = v
	}
	if v := os.Getenv("WB2A_PROMPT_FILE"); v != "" {
		c.Prompt.File = v
	}
	if v := os.Getenv("WB2A_EXPIRING_SOON"); v != "" {
		c.Pool.ExpiringSoon = v
	}
	if v := os.Getenv("WB2A_ADMIN_ENABLED"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Admin.Enabled = b
		}
	}
}

func (c *Config) normalize() error {
	var err error
	if c.SoftRateDur, err = time.ParseDuration(c.Cooldown.SoftRate); err != nil {
		return fmt.Errorf("cooldown.soft_rate: %w", err)
	}
	// 空值回落默认 24h（Default() 已置值；此兜底覆盖显式 "" 与 Default() 被绕过的场景）。
	// ★3.87：与 defaultSoftRateMax 对齐（原为 2h，会把上游明示的长重置时间截断）。
	if c.Cooldown.SoftRateMax == "" {
		c.Cooldown.SoftRateMax = "24h"
	}
	if c.SoftRateMaxDur, err = time.ParseDuration(c.Cooldown.SoftRateMax); err != nil {
		return fmt.Errorf("cooldown.soft_rate_max: %w", err)
	}
	if c.BreakerCooldownDur, err = time.ParseDuration(c.Pool.BreakerCooldown); err != nil {
		return fmt.Errorf("pool.breaker_cooldown: %w", err)
	}
	if c.BreakerCooldownMaxD, err = time.ParseDuration(c.Pool.BreakerCooldownMax); err != nil {
		return fmt.Errorf("pool.breaker_cooldown_max: %w", err)
	}
	if c.DegradeCooldownDur, err = time.ParseDuration(c.Pool.DegradeCooldown); err != nil {
		return fmt.Errorf("pool.degrade_cooldown: %w", err)
	}
	if c.DegradeCooldownMaxD, err = time.ParseDuration(c.Pool.DegradeCooldownMax); err != nil {
		return fmt.Errorf("pool.degrade_cooldown_max: %w", err)
	}
	if c.SessionTTL, err = time.ParseDuration(c.SessionSticky.TTL); err != nil {
		return fmt.Errorf("session_sticky.ttl: %w", err)
	}
	if c.SessionGCInterval, err = time.ParseDuration(c.SessionSticky.GCInterval); err != nil {
		return fmt.Errorf("session_sticky.gc_interval: %w", err)
	}
	// 粘性绑定落盘路径：显式配置优先，否则由 state_file 同目录推导（data/binds.json）。
	// 与 modelJSONPath 同思路——两者都是数据目录里的配套持久化物，不该各配一份。
	// state_file 为空（纯内存测试形态）→ 空路径 = 不落盘（File store 自己退化为内存）。
	if c.SessionSticky.BindFile == "" && c.StateFile != "" {
		c.SessionSticky.BindFile = filepath.Join(filepath.Dir(c.StateFile), "binds.json")
	}
	if c.Pool.BreakerThreshold <= 0 {
		c.Pool.BreakerThreshold = 3
	}
	// 连败降权参数缺省归一（非法/未设置回落默认，与 breaker_threshold 同风格）。
	if c.Pool.DegradeThreshold <= 0 {
		c.Pool.DegradeThreshold = 5
	}
	if c.Pool.DegradeCooldown == "" {
		c.Pool.DegradeCooldown = "10m"
	}
	if c.Pool.DegradeCooldownMax == "" {
		c.Pool.DegradeCooldownMax = "2h"
	}
	// global 在途分档：0/负数视为未设置回落默认 2（WAF 403 修复 P1-1）。
	if c.Pool.MaxInFlightGlobal <= 0 {
		c.Pool.MaxInFlightGlobal = 2
	}
	if c.Pool.IdleWeightPerHour <= 0 {
		c.Pool.IdleWeightPerHour = 0.5
	}
	if c.Pool.IdleWeightMax <= 0 {
		c.Pool.IdleWeightMax = 5.0
	}
	// 快过期窗口：空值回落默认 168h（Default 已置；此兜底覆盖显式 ""）；显式 "0"/负值 = 禁用分桶。
	if c.Pool.ExpiringSoon == "" {
		c.Pool.ExpiringSoon = "168h"
	}
	if c.ExpiringSoonDur, err = time.ParseDuration(c.Pool.ExpiringSoon); err != nil {
		return fmt.Errorf("pool.expiring_soon: %w", err)
	}
	if c.ExpiringSoonDur < 0 {
		c.ExpiringSoonDur = 0 // 负值视为禁用，避免 upstream 判定窗口反转
	}
	// costTier 探索窗口（issue #136）：空值回落默认 30m（Default 已置；此兜底覆盖
	// 显式 ""）；"0" 是合法值（关停，完全回到现状行为），不回落；负值钳 0 同关停
	// （"−5m" 无合理语义）。
	if c.Pool.CostExploreInterval == "" {
		c.Pool.CostExploreInterval = "30m"
	}
	if c.CostExploreIntervalDur, err = time.ParseDuration(c.Pool.CostExploreInterval); err != nil {
		return fmt.Errorf("pool.cost_explore_interval: %w", err)
	}
	if c.CostExploreIntervalDur < 0 {
		c.CostExploreIntervalDur = 0
	}
	if c.Upstream.TimeoutSeconds <= 0 {
		c.Upstream.TimeoutSeconds = 120
	}
	// header 缺省回落 timeout（保"首字节前换号"既有语义）；idle 缺省走内置大值。
	// 任务书约定：0 一律视为"未设置"走默认，真正的"禁用"留待后续（避免歧义）。
	if c.Upstream.HeaderTimeoutSeconds <= 0 {
		c.Upstream.HeaderTimeoutSeconds = c.Upstream.TimeoutSeconds
	}
	if c.Upstream.IdleTimeoutSeconds <= 0 {
		// 默认 900s（15 分钟，2.50 由 300s 上调）。
		// ★ 为什么上调：推理类模型（DeepSeek-R1 / Qwen-Reasoning 等）会先长时间
		//   "思考"再吐字，思考期间**没有任何 token**。300s 太短，思考超过 5 分钟
		//   就被网关当成"流卡死"掐掉 —— 用户侧正是「思考到一半内容全没了」。
		//   15 分钟覆盖绝大多数长思考；真卡死仍可由传输层读写超时兜底。
		c.Upstream.IdleTimeoutSeconds = 900
	}
	if !strings.HasPrefix(c.Listen, ":") && !strings.Contains(c.Listen, ":") {
		c.Listen = ":" + c.Listen
	}
	// fail-fast（设计 supplement §4.1）：admin.enabled=true 且 api_key 为空 = 未鉴权的
	// mutation 端点（disable/revive 是可用性操作，风险高于 /status 读泄漏），拒绝启动。
	// 校验放 applyEnv 之后：env 覆盖（WB2A_ADMIN_ENABLED / WB2A_API_KEY）与 config
	// 两条入口最终状态一致拦截。
	if c.Admin.Enabled && strings.TrimSpace(c.APIKey) == "" {
		return fmt.Errorf("admin.enabled=true 但 api_key 为空：请设置 api_key 或将 admin.enabled 置 false")
	}
	// 排程段归一（空数组回落默认、ActivityReportCount 归一、小时范围校验）
	// 由 internal/config 统一实现，cmd/server 与 cmd/activity 共用同一份语义。
	//
	// StateFileHint：把 state_file 的目录告诉 Schedule，供它派生 LedgerFile 缺省值
	// （见 Schedule.Normalize）。放在这里赋值是因为只有顶层 Config 知道 state_file。
	c.Schedule.StateFileHint = c.StateFile
	if err := c.Schedule.Normalize(); err != nil {
		return err
	}
	return c.normalizePrompt()
}

// normalizePrompt 校验 prompt.mode 并按 file 加载提示词文本（custom/append 模式）。
//
// mode 非法（非 custom/append/passthrough）启动报错，避免静默回落到某一分支；
// custom/append 模式下 file 非空但不可读 → 报错（fail fast），file 空 → 用内置默认
// （两模式共用同一加载路径，PromptText 均非空）。
// passthrough 模式不加载文本（透传客户端原始 system，文本在降级时用 prompt.Degraded）。
func (c *Config) normalizePrompt() error {
	switch m := strings.ToLower(strings.TrimSpace(c.Prompt.Mode)); m {
	case "", "passthrough":
		c.Prompt.Mode = "passthrough" // 缺省 passthrough：默认透传客户端原始 system
	case "custom":
		c.Prompt.Mode = "custom"
	case "append":
		c.Prompt.Mode = "append"
	default:
		return fmt.Errorf("prompt.mode: %q 不是合法值（custom / append / passthrough）", c.Prompt.Mode)
	}
	if c.Prompt.Mode == "custom" || c.Prompt.Mode == "append" {
		text, err := prompt.Load(c.Prompt.Mode, c.Prompt.File)
		if err != nil {
			return err
		}
		c.PromptText = text
	}
	// 末尾重申文案（2.39）：与 mode 正交 —— custom/append/passthrough 都可用。
	if c.Prompt.Reinforce {
		text, err := prompt.Load(prompt.ModeReinforce, c.Prompt.ReinforceFile)
		if err != nil {
			return err
		}
		c.ReinforceText = text
	}
	return nil
}
