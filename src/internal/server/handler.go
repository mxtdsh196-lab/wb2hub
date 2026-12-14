// Package server 暴露 OpenAI 兼容 HTTP 接口，内部驱动 pool 挑号 + upstream 转发。
package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/logfmt"
	"workbuddy2api/internal/logring"
	"workbuddy2api/internal/openaicompat"
	"workbuddy2api/internal/pool"
	rl "workbuddy2api/internal/realm"
	"workbuddy2api/internal/prompt"
	"workbuddy2api/internal/qoder"
	"workbuddy2api/internal/scheduler"
	"workbuddy2api/internal/session"
	"workbuddy2api/internal/lobsterai"
	"workbuddy2api/internal/upstream"
	"workbuddy2api/internal/xiaohuanxiong"
)

// Config handler 依赖。
type Config struct {
	Pool      *pool.Pool
	Upstream  *upstream.Client
	APIKey    string // 空 = 不鉴权
	MaxRotate int    // 单请求最多换号次数，默认 3
	// Session 会话粘性路由器（可选；nil = 关闭粘性，纯 Pick 轮换）。
	Session *session.Router
	// StickyCount 返回当前粘性会话绑定数（供 /status）；nil 时报告 0。
	StickyCount func() int

	// TaskLedger 任务执行台账的只读视图（2.28 从上游移植）：供 /status 的
	// task_ledger 段与 /metrics 的 wb2api_task_* 一族。nil = 未接线，
	// 两处都不含任务维度（零回归）。
	//
	// 用窄接口而非直接依赖 internal/scheduler：server 包不反向 import scheduler。
	// 台账的数据结构与存储放在 internal/taskledger，两包都只依赖它，不产生环；
	// 测试可注入假台账，不必起真调度器。
	TaskLedger TaskLedgerReader
	// StickyStats 返回粘性路由的累计计数（供 /status 的 sticky_stats）；nil 时不输出该键。
	//
	// 用途（2.20）：粘性绑定只在请求**成功后**建立，账号池不稳时 sticky_sessions 会
	// 恒为 0。有了计数就能区分成因：assigned 恒 0 = 从未成功过；assigned 高而
	// unbound 也高 = 能绑上但立刻被解绑。没有它，面板上只有一个 0，无从判断。
	StickyStats func() session.Stats
	// StickyBindings 返回粘性绑定明细（供 /status 的 sticky_bindings）；nil 时不输出该键。
	//
	// 为什么要有明细而不只是个数（2.20 加）：用户报"不同对话没分到不同账号"时，
	// 只有个数字完全无法判断成因——是没绑上、绑错号、还是绑了但号不可用被解绑。
	// 明细能让运维直接看到「会话X → 账号Y，还剩多少秒过期」。
	StickyBindings func() []session.BindView
	// RedisMode 观测字段（"upstash" / "noop"），供 /status 透出。
	RedisMode    string
	SoftCooldown time.Duration // 429/限流文案软冷却基数，默认 600s（连续触发指数退避，封顶 soft_rate_max）
	RefreshSkew  time.Duration // token 提前刷新窗口，默认 10m

	// PromptMode "passthrough"（默认，透传客户端原始 system）/ "custom"（网关替换）。
	PromptMode string
	// PromptText custom 模式下注入的系统提示词文本（来自 config.PromptText）。
	PromptText string
	// ReinforceText 非空时，在 messages **末尾**追加一条 system 重申该文本
	// （prompt.reinforce=true，见 internal/prompt.Reinforce）。空 = 不重申。
	ReinforceText string
	// PromptFile 当前 prompt.file 路径（仅用于面板回显：面板改 prompt 段时
	// 需带上它整体写回，否则会丢）。空 = 用内置提示词。
	PromptFile string

	// GlobalEnabled global realm 路由开关（config global.enabled，缺省 true）。
	// handler 侧第三道闸（与 main 注入 auth 开关、upstream.GlobalEnabled 呼应）：
	// false（显式逃生门）时即便 auth realm=global 也不提供 global: 模型名
	// （modelList 不列 global 名单）。
	GlobalEnabled bool

	// TraeEnabled trae realm 路由开关（config trae.enabled，缺省 true）。
	// handler 侧闸：为 false 时 modelList 不列 trae: 名单、主循环不把请求
	// 路由到 trae 分支（同 GlobalEnabled 的三道闸风格，作排障逃生门用）。
	TraeEnabled bool

	// QoderEnabled qoder realm路由开关（config qoder.enabled，缺省 true）。
	// handler侧闸：为 false时 modelList不列 qoder:名单、主循环不把请求
	//路由到 qoder分支（同 TraeEnabled风格，作排障逃生门用）。
	QoderEnabled bool

	// MinimaxEnabled minimax realm路由开关（config minimax.enabled，缺省 true）。
	// handler侧闸：为 false时 modelList不列 minimax:名单、主循环不把请求
	//路由到 minimax分支（同 QoderEnabled风格，作排障逃生门用）。
	MinimaxEnabled bool

// MonkeycodeEnabled monkeycode realm路由开关（config monkeycode.enabled，缺省 true）。
	// handler侧闸：为 false时不列 monkeycode:名单、不路由该域请求。
	MonkeycodeEnabled bool

	// OpenAICompat 通用 OpenAI 兼容上游实例（3.73）。
	//
	// 每个实例 = 一个 realm + 一个模型前缀。空/nil = 该能力未启用。
	//
	// 为什么是「实例列表」而不是单个配置：一个网关同时接多家兼容平台是
	// 正常需求（LobsterAI 跑主力 + TokenRouter 做备用），而它们的协议完全
	// 相同，只是 base_url 与 key 不同 —— 用列表天然支持，无需再开新字段。
	OpenAICompat []openaicompat.Instance

	// Images 图片接口配置（3.47）：/v1/images/* 反代到 chatgpt2api。
	// 上游不可用时只影响图片路由，不影响 chat。
	Images ImagesConfig

	// Rotate 模型轮转配置（config rotate 段）。Enabled=false 时全链路 no-op：
	// 虚拟模型不进 /v1/models、chat 也不做替换。
	//
	// 2.63 起「跨域聚合」已并入此段（原来单独的 aggregate 段废弃）：同一个虚拟名
	// 背后可挂任意跨域候选，策略选 health 即按域健康度做跨域故障转移。
	Rotate RotateConfig

	// Fallback 模型降级链（config fallback 段，2.67）。主模型在池里无可用账号时，
	// 按链切到备选模型。Enabled=false 时全链路 no-op（零回归）。
	Fallback FallbackConfig

	// AdminEnabled 运维管理端点开关（config admin.enabled，默认 false）。
	// 关闭时 /admin/* 一律 404（而非 403——不向外暴露"这里存在管理面"）。
	AdminEnabled bool

	// ── 手机面板扩展（WB2Hub）────────────────────────────────────────────
	//
	// Scheduler 调度器（一键运维入口：签到/旅行/活跃/保活/开学季/夜猫子）。
	// nil = 面板的任务端点返回 501（单机测试形态可不注入）。
	Scheduler *scheduler.Scheduler
	// LogRing 日志环形缓冲（GET /admin/logs 数据源）。nil = 日志端点返回空集。
	LogRing *logring.Ring
	// ConfigPath config.json 路径，POST /admin/config 写回用。空 = 配置页只读。
	ConfigPath string
	// AuthDir 凭证目录（账号移除时同步删 <dir>/workbuddy*.json）。空 = 只出池不删文件。
	AuthDir string
	// Version 面板展示的版本号（透出给 GET /admin/overview）。
	Version string
	// Started 进程启动时刻，用于计算 uptime_sec。
	Started time.Time
	// Jobs 任务结果注册表（面板轮询 GET /admin/jobs/{id}）。nil = 惰性构造。
	Jobs *jobRegistry
	// SharePort 对外分享（LAN）时使用的监听端口，供 /admin/share/status 拼 URL。
	SharePort int
	// Listen / StateFile / StickyEnabled 面板展示用的只读配置回显
	// （GET /admin/config）。空值/零值不报错——面板照常渲染，只是字段为空。
	Listen        string
	StateFile     string
	StickyEnabled bool
}

// ImagesConfig 图片接口上游（与 cmd/server/config.go 的同名结构对应，
// 但这里是 server 包自己的类型 —— 避免 server 反向依赖 cmd 包）。
type ImagesConfig struct {
	Enabled  bool
	Upstream string
	APIKey   string
	// AppKey 上游管理密钥（/v1/admin/* 校验它，不是 APIKey）。
	AppKey string
}

// notFoundCooldown 上游 404 的固定短冷却时长。
// 与 SoftCooldown 分流的原因：404 是上游**偶发**路径缺失，不是"本账号在限流"，
// 若共用 soft_rate（600s 起 + 指数升级），一次偶发 404 会把好账号罚 10 分钟并逐次加倍。
// 故固定 60s 防雪崩即可，不随 soft_rate 配置、也不参与软退避指数。
const notFoundCooldown = 60 * time.Second

// wafCooldownBase WAF 403 软冷却基数（任务书 P0-1 建议 60s 起；抖动 ±25% 后落
// [45s,75s]，实际进入 CooldownSoftRate 后再按 softStreak 指数、封顶 soft_rate_max）。
// 与 SoftCooldown 分流的原因：WAF 403 是 IP/指纹维频控（WAF 403 报告 §6），信号比
// 429「账号级限流」轻（账号本身健康、直连 200 实证），但比 404 重（带粘性会连环）；
// 60s 级的快速避让已足够让频控窗口滑过，指数升级由 CooldownSoftRate 既有机制接管。
// 抖动复用 backoff.go jitterDur（单一来源，不重复造轮子）。
const wafCooldownBase = 60 * time.Second

// ServiceName 网关身份标识。经 /healthz 响应体 service 字段与 X-Service 头同时透出：
// 宿主（如 workbuddy-switch 托管网关子进程）探测同端口的旧服务/其他服务时，对方即使
// 返回 2xx 也不带本标识，宿主据此可识别"假成功"。
const ServiceName = "workbuddy2api"

// dumpReqMinBytes WB2A_DUMP_REQ 调试落盘的"大请求"固定阈值（4MB）。原判断是
// 「超过 max_body_mb 上限一半」，max_body_mb 移除后改为固定值，语义不变：
// 小探针（{"input":"hi"} 之类）不落盘，避免覆盖真正要看的对话请求。

// dumpReqPath 返回调试落盘的**可写**路径。
//
// ★ 为什么不能写死：原实现硬编码 "/app/data/last_request.json"，那是 Docker
// 镜像里的路径。在 APK（Android）上 /app/data 根本不存在，os.WriteFile 必
// 报 ENOENT，只在日志里留一行 "ERR: [server] dump req"。也就是说：真机上
// 想抓一个“≥4MB 的上游指纹请求”时，这个开关等于没有 —— 而它存在的原因
// 恰恰就是为了排查那类请求。
//
// 优先级：
//
//	① WB2A_DUMP_DIR 环境变量（手动指定目录，方便把文件放到能拿走的位置）
//	② os.TempDir()（Android 上就是 App 的 cacheDir，一定可写）
//
// 文件名固定 last_request.json，保择覆盖语义与原来一致。
func dumpReqPath() string {
	if d := strings.TrimSpace(os.Getenv("WB2A_DUMP_DIR")); d != "" {
		return filepath.Join(d, "last_request.json")
	}
	return filepath.Join(os.TempDir(), "last_request.json")
}

const dumpReqMinBytes = 4 << 20

// Handler 主路由。
type Handler struct {
	cfg     Config
	mux     *http.ServeMux
	degrade degradeGate
	// wafIP WAF IP 级拦截状态机（fail-fast，wafip.go）：短窗多号 WAF 403 →
	// 激活期轮转遇 WAF 403 直接终止（不放大请求量）。进程内状态、重启清零。
	wafIP wafIPGate
	// jobsOnce 惰性构造任务注册表（Config.Jobs 未注入时的测试/单机形态兜底）。
	jobsOnce sync.Once
	// rotate 模型轮转计数器（2.31，见 rotate.go）。进程内状态、重启归零。
	rotate rotor
	// mu 保护运行期可变的 cfg 字段（当前仅 APIKey：adminShareRotate 会改写，
	// 而 withAuth 在**每个请求**上读它——无锁读写是真实数据竞争）。
	// 用 RWMutex 而非 Mutex：读路径（每请求鉴权）远多于写路径（偶尔轮换）。
	mu sync.RWMutex
}

// NewHandler 构建 handler。
func NewHandler(cfg Config) *Handler {
	//3.28:额度账本记账钩子。
	//
	//为什么在这里注入：qoder/trae/codearts各有自己的 handler，
	//3.21建账本时只给 cn/global记了（那两处调用已删），
	//导致这三个域的用量从来没进过账本 ——模型广场里它们的额度条一直是空的。
	//现在统一在 chatStat.done()里记账（唯一公共汇合点，覆盖五个域、
	//流式与非流式、成功与错误全路径），这里只把 Pool交出去。
	if cfg.Pool != nil {
		pool := cfg.Pool
		quotaUsageHook = func(uid, bareModel string, tokens int64) {
			pool.NoteQuotaUsage(uid, bareModel, tokens)
		}
	}

	//3.28:注入 qoder的 credit_rate查表，供额度面板区分免费/计费模型。
	//
	//数据源是 /v1/models的 price_factor（上游原字段），实测 dfmodel与
	//qfmodel为0（免费档，限每日次数），smodel高达8（最贵）。
	pool.SetCreditRateLookup(func(realm, model string) (float64, bool) {
		if realm != pool.QoderRealm {
			return 0, false
		}
		mi, ok := qoderModelInfoFrom(qoderModelInfos(), model)
		if !ok || !mi.HasCreditRate {
			return 0, false
		}
		return mi.CreditRate, true
	})
	if cfg.MaxRotate <= 0 {
		cfg.MaxRotate = 3
	}
	if cfg.SoftCooldown <= 0 {
		cfg.SoftCooldown = 600 * time.Second // 软限流基数（连续触发按指数退避放大）
	}
	if cfg.RefreshSkew <= 0 {
		cfg.RefreshSkew = 10 * time.Minute
	}
	if cfg.PromptMode == "" {
		cfg.PromptMode = "passthrough" // 缺省 passthrough：透传客户端原始 system
	}
	h := &Handler{cfg: cfg, mux: http.NewServeMux()}
	// ★ 用户面（2.67 多 key）：/v1/chat/completions 与 /v1/models 走 withUserAuth ——
	// 主 key 或任一附加 key 都能用，附加 key 受配额/限速/模型白名单约束。
	// 其余 /v1/stats、/status、/admin/* 等仍是 withAuth（**只认主 key**）：
	// 附加 key 是发出去给别人用的，绝不能拿到运维面（见 withUserAuth 注释）。
	h.mux.HandleFunc("POST /v1/chat/completions", h.withUserAuth(h.chatCompletions))
	h.mux.HandleFunc("GET /v1/models", h.withUserAuth(h.models))
	// 图片接口（3.47）：反代到 chatgpt2api（ChatGPT 网页版）。
	// 三个路由必须一起接：上游返回的图 URL 指向 /v1/files/…，只代 POST 会让取图 404。
	h.mux.HandleFunc("POST /v1/images/generations", h.withUserAuth(h.imagesProxy))
	h.mux.HandleFunc("POST /v1/images/edits", h.withUserAuth(h.imagesProxy))
	h.mux.HandleFunc("GET /v1/files/", h.withUserAuth(h.imagesProxy))
	// 图片上游的管理接口（token 池）：面板/shell 过不去8080，由网关代出去。
	h.mux.HandleFunc("GET /admin/images/tokens", h.withAuth(h.imagesAdminProxy))
	h.mux.HandleFunc("POST /admin/images/tokens", h.withAuth(h.imagesAdminProxy))
	h.mux.HandleFunc("DELETE /admin/images/tokens", h.withAuth(h.imagesAdminProxy))
	h.mux.HandleFunc("GET /status", h.withAuth(h.status))
	h.mux.HandleFunc("GET /v1/stats", h.withAuth(h.stats))
	h.mux.HandleFunc("POST /v1/stats/reset", h.withAuth(h.statsReset))
	// Prometheus 指标端点（2.28 从上游移植）。
	//
	// 与 /status、/v1/stats 同走 withAuth（空 api_key = 不鉴权）：Prometheus 抓取端
	// 支持 authorization/bearer_token 配置，带鉴权不影响标准抓取链路。
	//
	// ★ 与上游的取舍差异：上游用 config metrics.enabled 条件注册（默认关闭，理由是
	// "不向未鉴权探测暴露端点"）。本项目**不引入该开关**，直接注册 —— 因为它已经
	// 全程受 api_key 保护（与 /status 同级），而条件注册会多一个"面板上看着有、
	// 实际没开"的排障面。少一个开关，少一处配错。
	h.mux.HandleFunc("GET /metrics", h.withAuth(h.promMetrics))
	// 运维管理端点（默认关闭，config admin.enabled 开启后生效）。
	// 路径用 {uid} 通配而非查询参数：uid 是账号身份，放进路径便于审计与直观。
	// 条件注册而非 handler 内 404（设计 supplement §2.3）：未注册的路由对未鉴权
	// 探测回 mux 默认纯文本 404、对 GET 探测无 405+Allow 头，与真 404 完全不可
	// 区分——路由一旦注册，"带 key 得 401 / GET 得 405 / JSON 信封 404" 三者都会
	// 暴露管理面存在。
	if cfg.AdminEnabled {
		h.mux.HandleFunc("POST /admin/accounts/{uid}/disable", h.withAuth(h.adminAccountDisable))
		h.mux.HandleFunc("POST /admin/accounts/{uid}/enable", h.withAuth(h.adminAccountEnable))
		h.mux.HandleFunc("POST /admin/accounts/{uid}/revive", h.withAuth(h.adminAccountRevive))
		// codearts 管理端点（WB2Hub 扩展）：登录启动/状态轮询/每日签到/模型列表。
		registerCodeartsAdminRoutes(h)
		// 手机面板（WB2Hub）：观测类 + 运维类 + 登录向导。
		registerPanelRoutes(h)
		registerOpsRoutes(h)
		registerLoginRoutes(h)
		// 多 API Key 管理（2.67）：只认主 key（withAuth），附加 key 拿不到。
	}
	h.mux.HandleFunc("GET /healthz", h.healthz)
	// C5（2.86）：一键体检（需要鉴权 —— 它会暴露账号数与密钥状态）。
	h.mux.HandleFunc("GET /admin/healthcheck", h.withAuth(h.adminHealthCheck))
	// ★ 2.84：兜底 404 也要留痕。
	//
	// 为什么这条重要：客户端"连错服务"或"base_url 填成完整端点"都落到这里，
	// 但默认的 mux 只会静默回 404，用户在客户端上看到的是"连接失败"，
	// 与我们毫无关系的一条线索就丢了。加上日志后，两个问题立刻可分：
	//   · 日志里有 [路径不存在] → 请求到了本服务，是路径拼错
	//   · 日志里**没有**此行     → 请求根本没到本服务（端口被占/没启动/防火墙）
	h.mux.HandleFunc("/", logNotFound)
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

func (h *Handler) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// APIKey 经 RLock 读取：adminShareRotate 会在运行期改写它（WB2Hub 面板
		// 轮换密钥），裸读会与写方构成数据竞争（-race 可见）。
		h.mu.RLock()
		key := h.cfg.APIKey
		h.mu.RUnlock()
		if key != "" {
			authz := r.Header.Get("Authorization")
			// 常量时间比较（发现 7）：!= 短路时序随前缀长度变化，公网暴露下
			// 理论上可逐字节探测 key 前缀；ConstantTimeCompare 消除该信号。
			provided := strings.TrimPrefix(authz, "Bearer ")
			if !strings.HasPrefix(authz, "Bearer ") ||
				subtle.ConstantTimeCompare([]byte(provided), []byte(key)) != 1 {
				reason := "管理端点：密钥不匹配"
				if !strings.HasPrefix(authz, "Bearer ") {
					reason = "缺少 Bearer 前缀（Authorization 头必须写成 'Bearer <key>'）"
				}
				rid := requestID(w, r)
				hint := logAuthFailure(r, rid, authz, provided, key, r.URL.Path, reason)
				writeOpenAIErrorHint(w, http.StatusUnauthorized, "invalid_api_key",
					"missing or invalid API key", hint)
				return
			}
			logAuthSuccess(r, provided, key, r.URL.Path)
		}
		next(w, r)
	}
}

// withUserAuth是 /v1/*用户面的鉴权（3.27：只认主 key）。
//
// ──为什么删掉附加密钥（2.67→3.27）──────────────────────────────
//
// 附加 key那套（keys.go / admin_keys.go）实现「给别人发独立密钥，各自
// 设每日额度、限速、模型白名单」。用户从未用过（配置里零条），而它把
// 鉴权路径从一个常量时间比较，扩成一条带锁、带落盘、带跨日清零的快路径。
// 删掉它把 /v1/*的鉴权收回成单一真源：只比对主 key。
//
// 保留：主 key常量时间比较、缺 Bearer前缀的单列报错、鉴权成功/失败日志。
func (h *Handler) withUserAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.mu.RLock()
		master := h.cfg.APIKey
		h.mu.RUnlock()
		if master == "" {
			next(w, r)
			return
		}
		authz := r.Header.Get("Authorization")
		provided := strings.TrimPrefix(authz, "Bearer ")
		if !strings.HasPrefix(authz, "Bearer ") {
			//缺 Bearer前缀是最常见的一类「调不通」，单列原因便于一眼识别。
			rid := requestID(w, r)
			hint := logAuthFailure(r, rid, authz, provided, master, r.URL.Path,
				"缺少 Bearer前缀（Authorization头必须写成 'Bearer <key>'）")
			writeOpenAIErrorHint(w, http.StatusUnauthorized, "invalid_api_key",
				"missing or invalid API key", hint)
			return
		}
		if subtle.ConstantTimeCompare([]byte(provided), []byte(master)) != 1 {
			rid := requestID(w, r)
			hint := logAuthFailure(r, rid, authz, provided, master, r.URL.Path,
				"missing or invalid API key")
			writeOpenAIErrorHint(w, http.StatusUnauthorized, "invalid_api_key",
				"missing or invalid API key", hint)
			return
		}
		logAuthSuccess(r, provided, master, r.URL.Path)
		next(w, r)
	}
}

func (h *Handler) healthz(w http.ResponseWriter, r *http.Request) {
	total, healthy, _, _, _ := h.cfg.Pool.CountsDetailed()
	// 用 ServableNow 判定：healthy>0 但全占满在途时 chat 会 503，探活必须同口径，
	// 否则负载均衡器会把流量持续打进无法受理的实例。
	status := http.StatusOK
	if !h.cfg.Pool.ServableNow() {
		status = http.StatusServiceUnavailable
	}
	// realm_servable 域可服务维度：不改判活语义（存在性探活保持不变），
	// 只新增各域可达性供多域部署运维观察（任一域不可用单独告警）。
	//
	// ★ 单一真源（3.78）：此前这里是**第三份**硬编码域清单 ——
	// /admin/overview 的 realm_servable 与 realmTotals 各有一份，这里又抄了一份。
	// 结果是「加域时漏改其中一处」反复发生：
	//   · 2.41：trae/qoder 漏列 → 面板那两盏灯恒 0
	//   · 3.75：realmTotals 漏 openai-compat → 新渠道不显示
	//   · 3.77：这份漏了 xiaohuanxiong/lobsterai → 面板顶部卡片里看不到新域
	// 现在统一走 allRealms()，加域只改那一处。
	realmServable := h.realmServableMap()
	// 恒无鉴权（负载均衡/编排探活只需 2xx/503 语义），身份靠 service 字段 + X-Service 头双保险。
	w.Header().Set("X-Service", ServiceName)
	writeJSON(w, status, map[string]any{
		"healthy":        healthy,
		"total":          total,
		"service":        ServiceName,
		"realm_servable": realmServable,
		// in_flight（2.29）：全池在途请求数。**不改判活语义**，只给 App 侧一个
		// 「此刻有没有活干」的读数 —— 前台服务据此决定持/放 PARTIAL_WAKE_LOCK。
		//
		// 为什么放在免鉴权的 /healthz：探针每轮都要读它，而 /status 要 Bearer；
		// 为了一个整数去持密钥不值。它也不泄露账号信息（只是个计数）。
		"in_flight": h.cfg.Pool.TotalInFlight(),
	})
}

func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	//3.28:异步预热 qoder模型清单（供额度面板区分免费/计费档）。
	//
	//为什么是异步：/status是读快照的接口，不能因为拉上游模型清单把它拖慢。
	//不预热的话，用户冷启动直接进模型广场会看到 billing=unknown ——
	//因为那份缓存本来只在 /v1/models被调用时填充。
	//
	//用 TryLock防抖：并发 /status时只有一个 goroutine去拉，其余直接跳过。
	if h.cfg.QoderEnabled && len(qoderModelInfos()) == 0 && qoderPrefetchMu.TryLock() {
		go func() {
			defer qoderPrefetchMu.Unlock()
			// 两个域各试一次（没号的那次直接返回 nil，不会白打上游）。
			for _, qrealm := range []string{QoderRealmCN, QoderRealmIntl} {
				if realmHasAccounts(h.cfg.Pool, qrealm) {
					h.fetchQoderModelsFor(qrealm)
				}
			}
		}()
	}
	total, healthy, cooling, disabled, inFlightFull := h.cfg.Pool.CountsDetailed()
	sticky := 0
	if h.cfg.StickyCount != nil {
		sticky = h.cfg.StickyCount()
	}
	// 粘性绑定明细（2.20）：键存在时才输出，nil 时保持零回归（老调用不感知新字段）。
	var stickyBindings []session.BindView
	if h.cfg.StickyBindings != nil {
		stickyBindings = h.cfg.StickyBindings()
	}
	var stickyStats session.Stats
	if h.cfg.StickyStats != nil {
		stickyStats = h.cfg.StickyStats()
	}
	redisMode := h.cfg.RedisMode
	if redisMode == "" {
		redisMode = "noop"
	}
	// cost_explore 探索台账（issue #136 §5 可观测性）：累计探索事件数 + 各
	// (域, 模型) 的最近探索时刻（键 "realm|model"）。与 accounts[].model_costs
	// 行对照即可读出「探索→毕业」全链路（单一事实来源，不做双表示）。零回归只增键。
	exploreEvents, exploreLast := h.cfg.Pool.CostExploreStatus()
	// realm_totals 按域分组的计数汇总（双 realm 并存时运维一眼看到各域可用性）：
	// 只新增字段，既有 total/healthy/cooling/disabled/in_flight_full 汇总键不变（零回归）。
	//
	// ★ 必须列**全部五个域**（2.41 修）：面板「上游域」卡片按 realm_totals 读每个域的
	// healthy 数；此前只给 cn/global，Trae/CodeArts/Qoder 三张卡恒显示 0 —— 即便真有
	// 该域账号在池里也看不到（面板显示 0 = 用户以为"没配号"）。空域返回全 0 对象而非
	// 省略键，与 CN/global 的形状一致，面板无需做"键可能不存在"的判断。
	writeJSON(w, http.StatusOK, map[string]any{
		"accounts":       h.accountsWithSigninPoints(),
		"total":          total,
		"healthy":        healthy,
		"cooling":        cooling,
		"disabled":       disabled,
		"in_flight_full": inFlightFull,
		// realm_totals 域分布（3.79）：统一走 realmTotals()，不再就地硬编码。
		//
		// ★这已经是第四份副本了：realmTotals() / /admin/overview 的 realm_servable /
		// /healthz 的 realm_servable / 这里的 realm_totals，各自抄了一份域清单。
		// 每次加域都要改四处，漏一处就是「面板看不到」或「数字恒 0」。
		// 现在全部收敛到 allRealmNames()，这一处也不再单独维护。
		"realm_totals":    h.realmTotals(),
		"sticky_sessions": sticky,
		"sticky_bindings": stickyBindings,
		"sticky_stats":    stickyStats,
		"redis_mode":      redisMode,
		// cost_explore 事件与 per-model 时间戳（时间值由 encoding/json 写 RFC3339）。
		"cost_explore": map[string]any{
			"events_total": exploreEvents,
			"per_model":    exploreLast,
		},
		// task_ledger 六类任务「最近一轮」结果 + 当日失败重试状态（2.28 移植）。
		// 未接线时不写该键（而非写 null）——老部署与测试的响应形状不变。
		// quota_policy额度上限策略（3.27）：面板据此回显当前分母口径
		//（固定200M /动态平均 /手填），运维不用翻 config.json就能核对。
		"quota_policy": h.cfg.Pool.QuotaPolicy(),
		"task_ledger":  h.taskLedgerStatus(),
	})
}

// countsMapFrom 把 CountsDetailed 五元组编码为 /status realm_totals 的字段对象。
// realmHasAccounts 某域有没有账号（不论健康与否）。
//
// 用途：决定 /v1/models 要不要列这个域的前缀。没号的前缀列出来必然 503，
// 等于给客户端一个假选项。
func realmHasAccounts(p *pool.Pool, realm string) bool {
	total, _, _, _, _ := p.CountsDetailedForRealm(realm)
	return total > 0
}

func countsMapFrom(total, healthy, cooling, disabled, inFlightFull int) map[string]int {
	return map[string]int{
		"total":          total,
		"healthy":        healthy,
		"cooling":        cooling,
		"disabled":       disabled,
		"in_flight_full": inFlightFull,
	}
}

// dynamicModelsCache 动态模型缓存。
var dynamicModelsCache struct {
	sync.RWMutex
	ids      []upstream.ModelInfo
	fetched  time.Time // 最近一次成功拉取时间
	lastFail time.Time // 最近一次拉取失败时间（负缓存）
}

const (
	dynamicModelsTTL        = time.Hour
	modelsFetchFailCooldown = 5 * time.Minute
)

// models 返回模型列表：纯动态（缓存 1h），失败/无号返回空列表（无静态兜底）。
func (h *Handler) models(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   h.modelList(),
	})
}

// WarmModels 预热模型清单缓存（网关启动后异步调用）。
//
// ★ 为什么需要（3.59 实测）：/v1/models 的**冷路径**要同步打上游拉 cn/global
// 等多份清单，实测冷启动 3.01s / 2.57s，而缓存命中后只要 13ms。模型广场首次
// 进入就卡在这两三秒上（用户反馈「显示了，就是有点慢」）。
//
// 启动后先在后台拉一遍，用户第一次点进模型页就直接命中缓存。TTL 1 小时，
// 之后每小时过期那一次仍会慢，但那是低频可接受；冷启动才是每次开关 App 都会踩的。
//
// 失败**不影响任何东西**：内部走的是 fetchDynamicModels 的负缓存逻辑，
// 拉不到就 5 分钟内不重试，不会把错误冒出去、也不会罚账号。
func (h *Handler) WarmModels() {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("WARN: [models] 预热 panic（已忽略）: %v", r)
		}
	}()
	n := len(h.modelList())
	log.Printf("[models] 启动预热完成：%d 个模型（缓存 TTL 1h）", n)
}

// globalModels 国际版（global realm）模型名名单（PLAN §7.2 附录 21 名）——已删。
// 纯动态化后 handler 不再持有任何静态名单：无 global 账号 / 探测失败 → 空列表。

// fmtCreditsPrefix 从上游 credits 原文提取倍率并格式化为 "[x0.05 credit]"。
// 上游格式不统一："x0.05 credits" / "x0.29" / "x0.00 credits" 等，
// 统一提取 x数字 部分，去 "credits" 后缀。
func fmtCreditsPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	// 去掉 "credits" 后缀
	s = strings.TrimSuffix(s, "credits")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return "[" + s + " credit]"
}

// applyModelInfoFields 把上游模型对象全字段（ModelInfo）按「空值省略」写出规则
// 合入 /v1/models 条目：name/description/credits/tags/vendor/能力旗标/
// max_allowed_size/reasoning_effort/reasoning_summary。CN 动态分支与 global
// 探测命中分支共用（两域模型对象同构），保证输出字段集一致。
// 不覆盖 id/object/created/owned_by 及调用方先前写好的基础字段；上游未下发的
// 字段（零值）整体省略——不编造。
func applyModelInfoFields(entry map[string]any, mi upstream.ModelInfo) map[string]any {
	if mi.Name != "" {
		entry["name"] = mi.Name
	}
	if mi.Description != "" {
		// 积分倍率前缀：从 "x0.05 credits" / "x0.29" 等格式提取纯数字，
		// 统一为 "[x0.05 credit]" 前缀拼入 description，方便下游面板直接展示。
		if mi.Credits != "" {
			entry["description"] = fmtCreditsPrefix(mi.Credits) + " " + mi.Description
		} else {
			entry["description"] = mi.Description // descriptionZh 中文描述
		}
	}
	if mi.Credits != "" {
		entry["credits"] = mi.Credits // 积分倍率原文（如 "x0.05"），仅展示
	}
	if len(mi.Tags) > 0 {
		entry["tags"] = mi.Tags
	}
	if mi.Vendor != "" {
		entry["vendor"] = mi.Vendor
	}
	if mi.IsDefault {
		entry["is_default"] = true
	}
	if mi.SupportsImages {
		entry["supports_images"] = true // 多模态能力透出
	}
	if mi.SupportsReasoning {
		entry["supports_reasoning"] = true
	}
	if mi.SupportsToolCall {
		entry["supports_tool_call"] = true
	}
	if mi.OnlyReasoning {
		entry["only_reasoning"] = true
	}
	if mi.MaxAllowedSize > 0 {
		entry["max_allowed_size"] = mi.MaxAllowedSize
	}
	if mi.ReasoningEffort != "" {
		entry["reasoning_effort"] = mi.ReasoningEffort
	}
	if mi.ReasoningSummary != "" {
		entry["reasoning_summary"] = mi.ReasoningSummary
	}
	return entry
}

// modelList 动态获取模型列表并包装成 OpenAI 格式（含 context_length）。
// CN 模型输出统一加 "cn:" 前缀（gateway 路由协议，与 resolveModel 对称）。
// 纯动态：动态拉取失败/无号 → 该域空列表，无静态兜底；
// global.enabled=false（显式逃生门）时只列 CN（global 名单不出现）。
func (h *Handler) modelList() []map[string]any {
	out := make([]map[string]any, 0)
	for _, mi := range h.fetchDynamicModels() {
		entry := map[string]any{
			"id":       "cn:" + mi.ID,
			"object":   "model",
			"created":  1753600000,
			"owned_by": "workbuddy",
		}
		// context_length / max_output_tokens 四级查找（upstream.context_catalog +
		// model_catalog）：上游动态值（maxInputTokens/maxOutputTokens）权威 → 静态
		// 种子表 → model.json 本地缓存 → models.dev 按需拉取（异步不阻塞本次响应，
		// 拉到后写 model.json 供下次命中）→ 1M 兜底 / max_output_tokens 省略。
		// 上游零值不再透出假 131072（误导 Codex/ZCode 等按 context_length 提前
		// 截断、白白丢上下文）。
		entry["context_length"] = upstream.ContextWindowListingV4(mi.ID, mi.ContextWindow, h.cfg.Upstream.HTTP)
		if mo, ok := upstream.MaxOutputTokensListingV4(mi.ID, mi.MaxTokens, h.cfg.Upstream.HTTP); ok {
			entry["max_output_tokens"] = mo
		}
		// 上游模型对象全字段透出（name/描述/标签/倍率/能力旗标等，空值省略）。
		entry = applyModelInfoFields(entry, mi)
		// P0：effort 能力透出——远端 supportedEfforts 权威，缺失落到 CN 静态兜底表
		// （issue #84 客户端可发现档位，不再盲传）。无档位→省略字段（非空数组）。
		if efforts, def := upstream.EffortListing("cn", mi.ID, mi.Efforts, mi.DefaultEffort); efforts != nil {
			entry["reasoning_supported_efforts"] = efforts
			if def != "" {
				entry["reasoning_default_effort"] = def
			}
		}
		out = append(out, entry)
	}
	// global 模型名单：仅 GlobalEnabled=true 时列出（逃生门）。
	// 名单 = 探测结果（fetchGlobalModels 纯动态，失败/无号 → 空）；无 global 账号时
	// 空名单且零上游调用。
	if h.cfg.GlobalEnabled {
		// global 域 effort 能力三级查找：探测下发桶（权威）→ 静态兜底表 → 省略。
		// 先 fetchGlobalModels（内部探测并落 effort 桶），再按 id 取快照。
		globalIDs, globalAccount := h.fetchGlobalModels()
		// 探测对象形态的全字段条目（与 fetchGlobalModels 共享同一次探测缓存）：
		// 命中 id 才透出富字段；窄表/失败 → nil，按裸 ID 条目输出（不编造字段）。
		// globalAccount 为 nil（无 global 号）时返回 nil，跳过富字段映射。
		globalInfos := map[string]upstream.ModelInfo{}
		for _, mi := range h.cfg.Upstream.FetchGlobalModelInfos(globalAccount) {
			globalInfos[mi.ID] = mi
		}
		globalEfforts, globalDefaults := h.cfg.Upstream.GlobalEffortSnapshot()
		for _, id := range globalIDs {
			entry := map[string]any{
				"id":       "global:" + id,
				"object":   "model",
				"created":  1753600000,
				"owned_by": "workbuddy",
			}
			// context_length / max_output_tokens 四级查找（upstream.model_catalog，
			// 与 CN 动态分支同口径）：探测富条目真实值权威 → 静态种子表 →
			// model.json 缓存 → models.dev 按需拉取（异步）→ 1M 兜底/省略。
			// 裸 ID 条目（窄表探测）也经种子表补齐，不再裸 131072。
			var remoteCtx, remoteOut int64
			if mi, ok := globalInfos[id]; ok {
				entry = applyModelInfoFields(entry, mi)
				remoteCtx, remoteOut = mi.ContextWindow, mi.MaxTokens
			}
			entry["context_length"] = upstream.ContextWindowListingV4(id, remoteCtx, h.cfg.Upstream.HTTP)
			if mo, ok := upstream.MaxOutputTokensListingV4(id, remoteOut, h.cfg.Upstream.HTTP); ok {
				entry["max_output_tokens"] = mo
			}
			if efforts, def := upstream.EffortListing("global", id, globalEfforts[id], globalDefaults[id]); efforts != nil {
				entry["reasoning_supported_efforts"] = efforts
				if def != "" {
					entry["reasoning_default_effort"] = def
				}
			}
			out = append(out, entry)
		}
	}
	// Trae 域模型（2.31）：与 CN/global 同一 `/v1/models` 出口，前缀 `trae:`。
	//
	// 为什么名单是**静态**的而非探测：Trae 的模型列表来自
	// `EpModels = /api/ide/v1/get_detail_param`，需要一次带凭证的上游请求。
	// 该接口尚未完整验证（只在反编译产物里见过），此时去做动态探测会引入
	// "未验证的调用路径"—— 宁可先列已知可用的几个（实测自 trae2api 的
	// /v1/models 响应），标出 source=static；等探测验证过再改成动态。
	//
	// ⚠️ 阶段说明：这四个 id 来自对 libtrae2api.so 的 /v1/models 实测输出，
	// 是**它的**模型名；我们直连 Trae 上游时是否同名同义**尚未验证**。
	// 故这里额外输出 `trae_source:"static"`，便于排障时一眼看出它不是探测来的。
	if h.cfg.TraeEnabled {
		for _, sm := range traeStaticModels {
			entry := map[string]any{
				"id":             "trae:" + sm.ID,
				"object":         "model",
				"created":        1753600000,
				"owned_by":       "trae",
				"context_length": sm.ContextLength,
				"trae_source":    "static",
			}
			// ★ 3.04：能力字段按**实测**标注，不按模型家族推测。
			//
			// 每个值都来自 2026-10-24 对本网关 trae 域的直接实测，证据见
			// traeStaticModels 的字段注释。此前这里一个能力字段都没有，
			// 导致模型广场把这四个模型全部显示为"不支持工具/推理/图片"。
			//
			// 注意 DeepSeek-V4-Flash-Official 的 supports_images **是 false**：
			// 实测它把 base64 当纯文本读，自己回"图片数据不完整"。
			// 同族不等于同能力，所以这里逐个标而不是整批标。
			if sm.SupportsImages {
				entry["supports_images"] = true
			}
			if sm.SupportsReasoning {
				entry["supports_reasoning"] = true
			}
			if sm.SupportsToolCall {
				entry["supports_tool_call"] = true
			}
			out = append(out, entry)
		}
	}
	// Qoder 域模型（WB2Hub 扩展）：与 CN/global/trae 同一 /v1/models 出口。
	//
	// 3.45：两个站拆成两个域后前缀也分两套（qoder: / qoder-intl:）。
	// **只在该域真有账号时才列** —— 没有号的前缀列出来必然 503，是假的可用性。
	// 清单为动态探测（带 COSY 签名打 {gateway}/algo/api/v2/model/list），
	// 两个域各拉各的缓存：两站的模型集合不同，混用会让人选到打不通的名字。
	if h.cfg.QoderEnabled {
		for _, qrealm := range []string{QoderRealmCN, QoderRealmIntl} {
			if !realmHasAccounts(h.cfg.Pool, qrealm) {
				continue
			}
			for _, mi := range h.fetchQoderModelsFor(qrealm) {
				entry := map[string]any{
					"id":           qrealm + ":" + mi.ID,
					"object":       "model",
					"created":      1753600000,
					"owned_by":     qrealm,
					"qoder_source": "dynamic",
				}
				if mi.Name != "" {
					entry["name"] = mi.Name
				}
				if mi.HasCreditRate {
					entry["credit_rate"] = mi.CreditRate
				}
				if mi.MaxInputTokens > 0 {
					entry["context_length"] = mi.MaxInputTokens
				}
				if mi.SupportsImages {
					entry["supports_images"] = true
				}
				// 3.02：上游不下发 supportsToolCall，但实测所有模型都支持（tools 验证过）。
				entry["supports_tool_call"] = true
				// 3.37：档位对所有 qoder 模型声明（上游 is_reasoning 旗标不可信）。
				if mi.SupportsReasoning {
					entry["supports_reasoning"] = true
				}
				if efforts, def := qoder.EffortListing(); efforts != nil {
					entry["reasoning_supported_efforts"] = efforts
					entry["reasoning_default_effort"] = def
				}
				out = append(out, entry)
			}
		}
	}
	// Minimax域模型（WB2Hub扩展）：与 CN/global/trae/qoder同一 `/v1/models`出口，
	//前缀 `minimax:`。名单为静态表（理由见 minimax_models.go），失败/无号不影响
	//列出——与 trae同策略：模型是协议能力，不是"当前有没有号"的函数。
	if h.cfg.MinimaxEnabled {
		out = append(out, h.minimaxModelEntries()...)
	}
	// xiaohuanxiong / lobsterai（3.77）：与 minimax 同策略 —— 探测 + 缓存 + 静态兜底。
	//
	// 为什么复用同一套模式而不是各写一份：这三个域的模型目录都是「上游随时
	// 增减、探测可能失败」的形态，3.72 那次「整域消失」的教训对它们同样适用。
	//
	// 为什么放在 openai_compat 之前：内置域优先展示，用户自配渠道排后面。
	out = append(out, h.xhxModelEntries()...)
	out = append(out, h.lobModelEntries()...)
	// OpenAI 兼容上游（3.73）：每个实例一段前缀。
	//
	// 为什么放在 minimax 之后：这些是**用户自己配的**渠道，优先级低于内置域。
	// 顺序不影响功能，只影响模型广场里的展示位置。
	//
	// 为什么用 ocModelEntries 而不是内联：它封装了缓存 + stale-while-error
	// + 静态兜底三件事，内联会让 modelList 变长且难测。
	for i := range h.cfg.OpenAICompat {
		out = append(out, h.ocModelEntries(context.Background(), &h.cfg.OpenAICompat[i])...)
	}

	// 图片模型（3.47）：走 /v1/images/* 反代到 chatgpt2api，**不是 pool 里的账号**。
	// 所以它的 owned_by 是 images 而不是某个 realm，模型页据此分到「图片」分支。
	if h.cfg.Images.Enabled {
		out = append(out, map[string]any{
			"id":                        "gpt-image-1",
			"object":                    "model",
			"created":                   1753600000,
			"owned_by":                  "images",
			"name":                      "GPT-Image",
			"supports_image_generation": true,
		})
	}
	//MonkeyCode域模型（WB2Hub扩展）：从上游目录**动态**拉（两站清单不同，
	//CN8个basic / INTL4个），不硬编码。没有该域账号或目录拉取失败 →不列。
	//
	//这里带3秒上限：/v1/models是高频接口，不能被一次上游往返拖住；
	//目录结果在 server层缓存60秒（见 mcCatalog），所以只有首轮会真的等。
	if h.cfg.MonkeycodeEnabled {
		// 3.45：两个域**并行**拉目录。串行时首屏要等两轮上游往返（每轮上限 3s），
		// 模型广场打开明显发顿；并行后总耗时 ≈ 较慢的那个域。
		// 结果按 realms 顺序拼回，保证 /v1/models 条目顺序稳定（客户端会缓存顺序）。
		mcRealms := []string{"monkeycode", "monkeycode-intl"}
		mcParts := make([][]map[string]any, len(mcRealms))
		var mcWG sync.WaitGroup
		for i, rlm := range mcRealms {
			acct := h.cfg.Pool.PickExcludingForRealm(nil, "", rlm)
			if acct == nil {
				continue
			}
			mcWG.Add(1)
			go func(idx int, a *auth.Auth) {
				defer mcWG.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				mcParts[idx] = h.mcModelEntries(ctx, a)
			}(i, acct)
		}
		mcWG.Wait()
		for _, part := range mcParts {
			out = append(out, part...)
		}
	}
	//模型轮转虚拟模型（2.31）：启用且有候选时列一条 id=rotate.name的条目，
	//客户端选它即在候选间轮转。禁用/无候选 →不列（rotateModelEntries返回 nil）。
	out = append(out, rotateModelEntries(h.cfg.Rotate)...)
	return out
}

// xhxModelEntries 小浣熊域模型条目（`xiaohuanxiong:` 前缀）。
//
// 数据来源见 xiaohuanxiong.CachedModels：探测 1h 缓存 + 失败保留旧值 + 静态兜底。
// `xhx_source` 透出来源，排障时一眼区分 probe/cache/static。
//
// 为什么要从池里挑一个账号：模型目录是**账号级**的（需要 Bearer），
// 没号时用静态表（模型是协议能力，不是"当前有没有号"的函数）。
func (h *Handler) xhxModelEntries() []map[string]any {
	var token string
	if a := h.cfg.Pool.PickExcludingForRealm(nil, "", "xiaohuanxiong"); a != nil {
		if c, ok := xhxCredOf(a); ok {
			token = c.AccessToken
		}
	}
	// ★3.83：8s 而不是 3s。探测首轮含 TLS 握手 + 三条客户端头，
	// 实测 0.36s 能回，但冷启动/弱网时 3s 会误判失败并记负缓存。
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	client := &xiaohuanxiong.Client{}
	models, source := client.CachedModels(ctx, token)
	out := make([]map[string]any, 0, len(models))
	for _, m := range models {
		entry := map[string]any{
			"id":       "xiaohuanxiong:" + m.ID,
			"object":   "model",
			"created":  1753600000,
			"owned_by": "xiaohuanxiong",
			"name":     m.Name,
			"xhx_source": source,
		}
		if m.Context > 0 {
			entry["context_length"] = m.Context
		}
		if m.Output > 0 {
			entry["max_output_tokens"] = m.Output
		}
		if m.Reasoning {
			entry["supports_reasoning"] = true
		}
		if m.Images {
			entry["supports_images"] = true
		}
		if m.Default {
			entry["is_default"] = true
		}
		// ★3.83：工具 / 倍率 / 计费 / 标签透出给模型广场。
		// 实测小浣熊 tool_calls 能穿透（get_weather 已验证），
		// 统一标 supports_tools，不再让用户误以为它像 minimax 那样没有工具。
		entry["supports_tools"] = m.Tools
		if m.BillingMultiplier > 0 {
			entry["billing_multiplier"] = m.BillingMultiplier
		}
		if m.BillingEffectiveMultiplier > 0 {
			entry["billing_effective_multiplier"] = m.BillingEffectiveMultiplier
		}
		if m.BillingStatus != "" {
			entry["billing_status"] = m.BillingStatus
		}
		if m.BillingNote != "" {
			entry["billing_note"] = m.BillingNote
		}
		if m.BillingCategory != "" {
			entry["billing_category"] = m.BillingCategory
		}
if len(m.Tags) >0 {
			entry["tags"] = m.Tags
		}
		// ★3.84：思考默认档位。让用户能区分"默认关"与"不支持"。
		if m.ThinkingDefault != "" {
			entry["thinking_default"] = m.ThinkingDefault
		}
		if m.ThinkingCanDisable {
			entry["thinking_can_disable"] = true
		}
		out = append(out, entry)
	}
	return out
}

// lobModelEntries LobsterAI 域模型条目（`lobsterai:` 前缀）。
func (h *Handler) lobModelEntries() []map[string]any {
	var token string
	if a := h.cfg.Pool.PickExcludingForRealm(nil, "", "lobsterai"); a != nil {
		if c, ok := lobCredOf(a); ok {
			token = c.AccessToken
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	client := &lobsterai.Client{}
	models, source := client.CachedModels(ctx, token)
	out := make([]map[string]any, 0, len(models))
	for _, m := range models {
		entry := map[string]any{
			"id":         "lobsterai:" + m.ID,
			"object":     "model",
			"created":    1753600000,
			"owned_by":   "lobsterai",
			"name":       m.Name,
			"lob_source": source,
		}
		if m.Context > 0 {
			entry["context_length"] = m.Context
		}
		if m.MaxTokens > 0 {
			entry["max_output_tokens"] = m.MaxTokens
		}
		if m.Reasoning {
			entry["supports_reasoning"] = true
		}
		if m.Images {
			entry["supports_images"] = true
		}
		if m.Busy {
			entry["busy"] = true
		}
		if m.CostMultiplier > 0 {
			entry["cost_multiplier"] = m.CostMultiplier
		}
		out = append(out, entry)
	}
	return out
}

// minimaxModelEntries MiniMax域模型条目（`minimax:`前缀）。
//
// ★ 3.68：从「纯静态表」改为「探测 + 缓存，静态表兜底」（实现见
// minimax_models.go 的 minimaxCachedModels）。`minimax_source` 字段透出
// 数据来源，排障时一眼区分：
//
//	probe  探测来的（最新）
//	cache  探测缓存（1h 内，或已过期但后台正在刷新 —— stale-while-revalidate）
//	static 静态兜底（从没探到过，或池里没有 minimax 账号）
//
// 为什么这个函数要接收 *Handler：探测需要从池里挑一个账号来签名。
// 与 trae 的纯静态名单不同，这是有状态的查询。
func (h *Handler) minimaxModelEntries() []map[string]any {
	models, source := h.minimaxCachedModels()
	out := make([]map[string]any, 0, len(models))
	for _, m := range models {
		entry := map[string]any{
			"id":             "minimax:" + m.ID,
			"object":         "model",
			"created":        1753600000,
			"owned_by":       "minimax",
			"context_length": m.ContextLength,
			"minimax_source": source,
		}
		if len(m.EffortOptions) > 0 {
			// 与 global/cn 同口径：把上游声明的思考档位透出，客户端据此渲染下拉。
			entry["effort_options"] = m.EffortOptions
		}
// ★3.89：透出模型可用状态（available / upgrade）。
// upgrade=需要订阅才能用，选了会报 50110 insufficient balance
// ——而账号其实有积分。不显示这个，用户完全看不出为什么调不通。
if m.AccessState != "" {
entry["access_state"] = m.AccessState
if m.AccessState != "available" {
entry["model_available"] = false
}
}
		out = append(out, entry)
	}
	return out
}

// traeStaticModels Trae 域的静态模型名单（见 modelList 里的阶段说明）。
//
// 值取自 libtrae2api.so 的 /v1/models 实测输出 —— **未经我们直连验证**，
// 故仅在 TraeEnabled 时列出，并带 trae_source:"static" 标记。
//
// ★ 能力字段（3.04 补）：2026-10-24 对本网关 trae 域逐个实测填充。
// 每个模型单独测，不按家族推测 —— 因为实测真的出现了同族不一致
// （DeepSeek-V4-Flash-Official 不支持图片，而同批其它三个支持）。
//
//	模型                          tools  reasoning  images  视觉实测输出
//	Doubao-Seed-2.1-Pro            ✅      ✅       ✅    认出 B站+浮动窗+购物广告
//	Doubao-Seed-2.1-Turbo          ✅      ✅       ✅    认出 B站评论区+JD双11广告
//	seed-code-pro-0430             ✅      ✅       ✅    认出 B站+浮动代码窗
//	DeepSeek-V4-Flash-Official     ✅      ✅       ❌    把 base64 当文本，自称"数据不完整"
//
// 判据说明：
//   - tools：带 get_weather 工具发问，看 finish_reason=="tool_calls" 且 message.tool_calls 非空
//   - reasoning：message.reasoning_content 非空
//   - images：给一张真实截图（base64 data URL），看模型是否说出画面内容
//
// 若将来上游换了模型或改了能力，这些标记会失真。失真时的表现是"面板标支持、
// 实际调用报错"或反之 —— 所以要改就先重跑上面三个判据，别凭猜测。
// ★3.38：ContextLength逐模型实测，**不再四个模型共用131072**。
//
// 旧值131072（128K）的来源查无实据：注释写「见 _trae_ref/trae_contract.md」，
// 但那份文档只记录了端点名，明确声明「未实测的部分明确标注」，**没有这个数字**。
// 而 `EpModels = /api/ide/v1/get_detail_param`全仓库只有定义、从未被调用过。
//
// 实测方法（2026-11-19，大海捞针）：在 N字符填充里藏一个7位数字，
// 要求模型只回该数字。命中 =输入真的完整到达模型（不是「返回200就算成功」）。
// 判定「超限」用上游自己的报错 `4026 context length has exceeded the maximum limit`。
//
//	模型 ~260k tok ~600k tok ~667k tok官方标称
//	Doubao-Seed-2.1-Pro ✅260389 ✅600389 ✅667068256K
//	Doubao-Seed-2.1-Turbo ✅260389 ❌4026 ❌4026256K
//	seed-code-pro-0430 ✅ ✅ ✅667068未查到
//	DeepSeek-V4-Flash-Official ✅ ✅ ✅6670881M（官方）
//
// 取值原则：**不超限 +留余量**。Turbo实测260k过、28万超限，取官方标称256K；
// 其余三个实测600k+通过，统一取512K。DeepSeek官方虽标称1M，但实测只验到667k，不按未验证的标称值填。
// Turbo与 Pro同为 Seed-2.1却差一倍多，说明「同系列共用一个值」本身就是错的。
//
// 注意：max_output_tokens仍未透出（cn/global都有），因为这批模型的实际输出上限
// 尚未实测出来，不编造。
var traeStaticModels = []struct {
	ID                string
	ContextLength     int64
	SupportsToolCall  bool
	SupportsReasoning bool
	SupportsImages    bool
}{
	{"Doubao-Seed-2.1-Pro", 524288, true, true, true},
	{"Doubao-Seed-2.1-Turbo", 260000, true, true, true},
	{"seed-code-pro-0430", 524288, true, true, true},
	// 唯一的 images=false：实测它读不到图，见上表。
	{"DeepSeek-V4-Flash-Official", 524288, true, true, false},
}

// fetchGlobalModels 返回 global 模型名单（纯动态探测结果）及被探测账号。
// 与 fetchDynamicModels（CN 侧）同语义不同归位：缓存/失败回落封在 upstream.FetchGlobalModels
// （内部 1h + 5min 负缓存）。本方法只负责"何时探测"：
//   - 池中无 global 账号 → 空名单 + nil 账号（不发起上游调用）；
//   - 有 global 账号 → 单账号 Pick（global 域谓词），交 upstream 探测。
//
// 返回的 acct 供调用方在同一账号上取富 ModelInfo（FetchGlobalModelInfos 与
// FetchGlobalModels 共享缓存，不会触发第二次上游探测）。
// GlobalEnabled=false 时 modelList 已不进入本分支（逃生门在调用方 gate）。
func (h *Handler) fetchGlobalModels() ([]string, *auth.Auth) {
	acct := h.cfg.Pool.PickExcludingForRealm(nil, "", "global")
	if acct == nil {
		return nil, nil
	}
	return h.cfg.Upstream.FetchGlobalModels(acct), acct
}

// rewriteModel 把 outbound chat body 的 model 字段替换为 bare（保留其余字段原样）。
// 仅当 bare != 原 model 时由 chatCompletions 调用；body 不可解析时原样返回（不二次错误化）。
func rewriteModel(body []byte, bare string) []byte {
	if len(body) == 0 || bare == "" {
		return body
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return body
	}
	if cur, ok := obj["model"].(string); !ok || cur == bare {
		return body
	}
	obj["model"] = bare
	out, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return out
}

// fetchDynamicModels 从池中任一健康 CN 账号拉模型列表（含 contextWindow/maxTokens），缓存 1h。
// 拉取失败记录时间戳进入 5min 负缓存，冷却期内直接返回 nil（纯动态，无静态表兜底），
// 避免反复打上游。
// 只从 CN realm 账号拉取（PickExcludingForRealm(nil,"","cn")）：全局账号的模型列表
// 未必与 CN 一致，动态模型表只服务 CN 前缀（global 走独立探测）。
func (h *Handler) fetchDynamicModels() []upstream.ModelInfo {
	dynamicModelsCache.RLock()
	if len(dynamicModelsCache.ids) > 0 && time.Since(dynamicModelsCache.fetched) < dynamicModelsTTL {
		out := dynamicModelsCache.ids
		dynamicModelsCache.RUnlock()
		return out
	}
	// 失败负缓存：冷却期内不再请求上游。
	if !dynamicModelsCache.lastFail.IsZero() && time.Since(dynamicModelsCache.lastFail) < modelsFetchFailCooldown {
		dynamicModelsCache.RUnlock()
		return nil
	}
	dynamicModelsCache.RUnlock()

	acct := h.cfg.Pool.PickExcludingForRealm(nil, "", "cn")
	if acct == nil {
		return nil
	}
	infos, err := h.cfg.Upstream.FetchModels(acct)
	if err != nil || len(infos) == 0 {
		// 拉取失败只进负缓存（5min lastFail），不 NoteError（P1-6/发现 6）：
		// NoteError 喂的是 chat 熔断器，models 端点偶发 5xx 跨界惩罚 chat 通道
		// 健康的账号；models 拉取失败 ≠ 账号 chat 不可用。
		dynamicModelsCache.Lock()
		dynamicModelsCache.lastFail = time.Now()
		dynamicModelsCache.Unlock()
		return nil
	}
	dynamicModelsCache.Lock()
	dynamicModelsCache.ids = infos
	dynamicModelsCache.fetched = time.Now()
	dynamicModelsCache.lastFail = time.Time{} // 成功则清空负缓存
	dynamicModelsCache.Unlock()
	return infos
}

// fetchQoderModels 从池中任一健康 qoder 账号拉模型列表，缓存 1h。
//
// 与 CN/global 的动态探测同构：失败/无号 → nil（纯动态，无静态兜底），
// 失败进 5min 负缓存避免反复打上游。拉取失败**不 NoteError**（models 端点偶发
// 5xx 不该跨界惩罚 chat 通道，与 fetchDynamicModels 同纪律）。
func (h *Handler) fetchQoderModelsFor(realm string) []qoder.ModelInfo {
	qoderModelsCache.RLock()
	e := qoderModelsCache.byRealm[realm]
	qoderModelsCache.RUnlock()
	if e != nil {
		if len(e.ids) > 0 && time.Since(e.fetched) < dynamicModelsTTL {
			return e.ids
		}
		if !e.lastFail.IsZero() && time.Since(e.lastFail) < modelsFetchFailCooldown {
			// ★ 3.72：冷却期内**返回旧值**而不是 nil。
			//
			// 原来这里直接 return nil，一次网络抖动就会让 qoder 域在接下来
			// 5 分钟里从模型广场消失（实测 2026-12-11 15:59：global 探测 EOF，
			// qoder(15) + qoder-intl(18) 一起消失，而 15 秒后上游就恢复了）。
			// 模型上下线是低频事件，给旧值远比给空值合理。
			if len(e.ids) > 0 {
				return e.ids
			}
			return nil
		}
	}

	acct := h.cfg.Pool.PickExcludingForRealm(nil, "", realm)
	if acct == nil {
		return nil
	}
	cred, ok := qoderCredOf(acct)
	if !ok {
		return nil
	}
	infos, err := qoder.FetchModels(context.Background(), qoder.ShortHTTPClient(), cred)

	qoderModelsCache.Lock()
	defer qoderModelsCache.Unlock()
	ne := qoderModelsCache.byRealm[realm]
	if ne == nil {
		ne = &qoderModelsEntry{}
		qoderModelsCache.byRealm[realm] = ne
	}
	if err != nil || len(infos) == 0 {
		ne.lastFail = time.Now()
		return nil
	}
	ne.ids = infos
	ne.fetched = time.Now()
	ne.lastFail = time.Time{}
	return infos
}

// fetchQoderModels 国内站的模型清单（保留旧名，供不关心区域的调用点用）。
func (h *Handler) fetchQoderModels() []qoder.ModelInfo { return h.fetchQoderModelsFor(QoderRealmCN) }

// qoder 两个域的 realm 名（与 auth 的 realm 字符串一致）。
const (
	QoderRealmCN   = "qoder"
	QoderRealmIntl = "qoder-intl"
)

// qoder 模型清单缓存：**按域分开**（3.45）。
//
// 为什么不能共用一个：两站的模型清单不同（qoder.com.cn vs qoder.sh）。
// 共用时国际域的 qoder-intl: 列表会显示成国内站的模型名，请求打到国际号上
// 必然「模型不存在」—— 看着有模型，实际一个都用不了。
var qoderModelsCache = struct {
	sync.RWMutex
	byRealm map[string]*qoderModelsEntry
}{byRealm: map[string]*qoderModelsEntry{}}

type qoderModelsEntry struct {
	ids      []qoder.ModelInfo
	fetched  time.Time
	lastFail time.Time
}

func (h *Handler) chatCompletions(w http.ResponseWriter, r *http.Request) {
	// B4（2.86）：本请求的追踪 ID。
	// 必须在任何写操作之前拿（见 requestID 注释：头已发出就改不了）。
	// 同时写进响应头 X-Request-Id，客户端报错截图能直接对上日志行。
	reqID := requestID(w, r)
	// 请求体无大小上限（max_body_mb 已移除）：完整读入，超限类问题交由上游自然返回
	// 错误（其响应经既有错误分类链路透出，信息量更大）。#41 的截断防御语义保留在
	// 读错误路径——移除预拦截后，截断只可能来自客户端自己断流，读 body 出错就地 400，
	// 不把半截 JSON 喂上游 unmarshal 报 unexpected EOF 冤枉罚号。
	body, err := io.ReadAll(r.Body)
	if err != nil {
		log.Printf("WARN: [server] req=%s 读请求体失败: %v", reqID, err)
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "read body: "+err.Error())
		return
	}
	// 调试开关：设置 WB2A_DUMP_REQ 即把上游侧收到的原始请求体落盘，供离线二分定位指纹命中行。
	// 仅在排查上游指纹拦截时开启；不设置时零开销、不落盘。
	// 只落"大请求"（≥4MB 固定阈值，原 max_body_mb/2 语义的接替）：小探针
	// （{"input":"hi"} 之类）会覆盖掉真正要看的对话请求。
	if os.Getenv("WB2A_DUMP_REQ") != "" && len(body) >= dumpReqMinBytes {
		if err := os.WriteFile(dumpReqPath(), body, 0o600); err != nil {
			log.Printf("ERR: [server] dump req: %v", err)
		}
	}
	var peek struct {
		Stream bool   `json:"stream"`
		Model  string `json:"model"`
	}
	_ = json.Unmarshal(body, &peek)

	// 模型轮转 / 跨域聚合（2.31 / 2.63 合并）：若请求的是虚拟模型名（config rotate.name），
	// 替换为按策略选中的真实模型名（含可能的 realm 前缀）。替换后 peek.Model 同步更新，
	// 后续路由/选号/粘性/账本全按真实名走 —— 对下游完全透明。
	//
	// ★ 必须在 resolveModel 之前：resolveModel 要按**真实**前缀剥 realm。同时注入
	// ServableForRealm 作为域探针，供 strategy=health（跨域故障转移）使用。
	//
	// 为什么合并安全：这里只做"虚拟名 → 带前缀真实名"的映射，产物是一个普通带前缀
	// 模型名，之后完全走既有链路（resolveModel → 按 realm 选号）。故不会出现跨域账号
	// 被选中，realm_isolation 的不变量（前缀↔账号域一致）原样成立。
	if nb, ok := applyRotate(body, peek.Model, h.cfg.Rotate, &h.rotate,
		h.cfg.Pool.ServableForRealm); ok {
		body = nb
		var rep struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &rep)
		if rep.Model != "" {
			peek.Model = rep.Model
		}
	}

	// realm 前缀解析（D6）：model 名可能带 "[realm:]" 前缀。剥出 realm + bareModel，
	// bareModel 用于选号/粘性/账本/出站 body 重写（前缀是网关侧路由协议，上游只认裸名）。
	// 裸名 → ("cn", 原串)，CN 现状零回归。
	realm, bareModel := resolveModel(peek.Model)

	// ★ 模型降级链（2.67）：主模型在池里**完全没有可用账号**时，按配置切到备选模型。
	// 这是"进入上游之前"的前置判定（见 fallback.go 的边界说明）——不改变换号循环。
	//
	// 只在**确实一个可用账号都没有**时才降级：有号但恰好本轮全在冷却/占满属于
	// 瞬态，交给既有选号/退避处理更合适（过早降级会把偶发抖动放大成模型切换）。
	if h.cfg.Fallback.active() {
		origModel := peek.Model
		probe := func(m string) bool {
			r, bare := resolveModel(m)
			return len(h.cfg.Pool.AvailableUIDsForModelRealm(bare, r)) > 0
		}
		if chosen := h.cfg.Fallback.pickAvailable(peek.Model, probe); chosen != "" &&
			chosen != peek.Model {
			// 改 body 的 model 字段 + 同步 peek/realm/bareModel（下游全按新模型走）。
			body = rewriteModel(body, chosen)
			peek.Model = chosen
			realm, bareModel = resolveModel(chosen)
			log.Printf("[server] 模型降级：%s → %s（主模型无可用账号）", origModel, chosen)
		}
	}

	// 请求级统计：出口即打一行表格日志（任何路径都会走到）。
	st := newChatStat(time.Now(), body, peek.Stream)
	defer st.done()

	tried := map[string]bool{}
	var lastErr error

	// 会话粘性：从请求体提取会话键并解析绑定号（找不到/无效则 stickyUID 为空，走普通轮换）。
	// 按模型解析：同一个会话可能换模型，绑定号若在当前模型上被 6004 限额（对其他模型
	// 仍可用），必须重分配——否则会被钉在这个号上反复失败。
	// 提取与下方会话头族的聚合键共用同一结果，故**不受粘性开关影响**：粘性未启用
	// （Session==nil）时聚合键仍应是会话级，而不是退化成轮级。
	sessKey := session.ExtractKey(body)
	// stickyKey 是**粘性专用**键，与 sessKey（会话头族聚合用）分开：
	// sessKey 为空时（OpenAI 兼容客户端——dsh / Codex 等既无 conversationId 也无
	// metadata）用首条 user 消息派生会话级 fallback 键，使粘性仍能生效。
	// 不能直接改 sessKey：那会连带改变上游头族 RequestIDForKey 的聚合语义
	// （会话级 vs 轮级兜底），属于另一条链路的契约。
	stickyKey := sessKey
	if stickyKey == "" {
		stickyKey = session.StickyFallbackKey(body)
	}
	stickyUID := ""
	if h.cfg.Session != nil && stickyKey != "" {
		// 传给 ResolveForModel 的是**完整**模型名（peek.Model，含 realm 前缀）。
		// 粘性命中校验走 injected AvailableForModel 闭包 → 闭包内部 resolveModel 剥前缀
		// 得 realm+bare，再按 realm 过滤可用集合。若传已剥前缀的 bareModel，闭包对裸名
		// 恒剥出 realm=cn，跨 realm 粘性会话会被错误钉回 CN 集合；完整前缀才能让
		// 闭包正确过滤到 global 集合（见 cmd/server/wiring.go realmAwareAvailableForModel）。
		// 模型名也参与成本账本与选号过滤，不能用 "-" 占位污染模型键。
		if uid, ok := h.cfg.Session.ResolveForModel(stickyKey, peek.Model); ok {
			stickyUID = uid
		}
	}

	// 轮级兜底聚合键：无会话键的客户端（OpenAI 兼容协议——dsh / Codex / Cherry
	// Studio 等请求体里既无 conversationId 也无 metadata）sessKey 恒空，会话头族的
	// 聚合主键此前只能逐请求新生成，agent 多轮在上游用量明细里仍是一条请求一条记录。
	// 这里按 body 里最后一条 user 消息派生轮级键（同轮内所有上游调用同键）。
	// 必须在下方 prompt.Rewrite / rewriteModel 之前取——改写会动 messages 内容。
	turnKey := ""
	if sessKey == "" {
		turnKey = session.TurnKey(body)
	}

	// gateway_hint 判定所需的请求形态（image_url part）：在改写前取（与 turnKey
	// 同理）。11133「模型不支持图片」指向的前提。
	reqHasImage := hasImagePart(body)

	// 在途租约：成功选中即占名额；函数出口（含成功 return 与 panic）统一释放。
	var heldUID string
	defer func() {
		if heldUID != "" {
			h.cfg.Pool.Release(heldUID)
		}
	}()
	releaseHeld := func() {
		if heldUID != "" {
			h.cfg.Pool.Release(heldUID)
			heldUID = ""
		}
	}
	// unbindSticky 解绑当前会话粘性号（stickyUID 非空时）。供「粘性号不可用/被抢」与 fail 共用。
	// 幂等：stickyUID 已空则空操作；不会误解绑其他轮的绑定。仅当 Session != nil 时 stickyUID 才会非空。
	unbindSticky := func() {
		if stickyUID != "" {
			h.cfg.Session.Unbind(stickyKey)
			stickyUID = ""
		}
	}
	// fail 在轮转失败分支统一：释放租约 + 若失败号正是粘性号则解绑（下次请求重新分配）。
	fail := func(uid string) {
		releaseHeld()
		if stickyUID != "" && uid == stickyUID {
			unbindSticky()
		}
	}

	// 系统提示词改写（出站前、轮转前；每个请求一次）。
	//   - custom：用自有提示词替换客户端 system/developer（从源头消灭 system 指纹误报）。
	//   - append：开头连续 system/developer 块后插自有提示词，既有消息逐字不动
	//     （客户端项目规范/工具约定与网关提示词并用，issue #129）。
	//   - passthrough + 降级期：换 Degraded 中性提示词直达，不再先撞 400。
	//   - passthrough / append 非降级期：透传客户端原始 system（append 则再插一条网关 system）。
	// 降级裁决：append 在降级期退化为 replace（Rewrite(Degraded)）——append 带
	// 指纹原文重试是确定性再撞墙，replace 是一次性最小抢救（issue #129 设计 §4）。
	degradedApplied := false
	if h.cfg.PromptMode == "custom" && h.cfg.PromptText != "" {
		body = prompt.Rewrite(body, h.cfg.PromptText)
	} else if h.cfg.PromptMode == "append" && h.cfg.PromptText != "" && !h.degrade.Active() {
		body = prompt.Append(body, h.cfg.PromptText)
	} else if (h.cfg.PromptMode == "passthrough" || h.cfg.PromptMode == "append") && h.degrade.Active() {
		body = prompt.Rewrite(body, prompt.Degraded)
		degradedApplied = true
	}

	// 末尾重申（2.40，opt-in）：把中性提醒**拼进"开头 system 块"的末尾**（不新增消息）。
	//
	// ★ v1（2.39）是"在 messages 末尾**新增一条 system**" —— 真机实测被模型当
	// **提示注入**抵抗（"这不是我的系统规则…是夹带进来的"），还会把推理打进输出。
	// 原因：末尾 system 是分布外形态 + "优先级高于用户指令"是注入特征。
	// v2 只把系统提示词写长一点，消息条数/角色序列不变，形态在分布内。
	//
	// 位置：必须在"开头 system 决定"（Rewrite/Append）**之后** ——
	// custom 下 Rewrite 会先放好网关提示词，拼接才落在它末尾。
	//
	// 只在非降级态拼接：降级态已换成极简中性提示词，再钉规则与降级意图相悖。
	if h.cfg.ReinforceText != "" && !degradedApplied {
		body, _ = prompt.Reinforce(body, h.cfg.ReinforceText)
	}

	// outbound model 名重写为 bareModel（D6）：realm 前缀是网关侧路由协议，
	// 上游不认前缀（global 账号也请求裸模型名）。裸名时 bareModel==peek.Model 恒等。
	if bareModel != peek.Model {
		body = rewriteModel(body, bareModel)
	}

	// 会话头族（issue #35）：后台按 X-Conversation-Request-ID 聚合请求，官方客户端
	// 一次 user send 内所有 tool call/重试/换号复用同一个 ID。**双形态并存**（均对齐
	// 官方）：带 conversationId 的客户端为**会话级**（对齐官方云链路 lfConvReqId 的
	// 服务端下发后复用形态，跨轮同键）；无会话键的客户端为**轮级**（对齐官方桌面
	// CLI / 排队链路的 queueRequestId 形态，同轮内复用、换 user 消息换键）。此处
	// **轮转循环外**生成一次，循环内每次出站原样复用 → 换号/重试/降级全部同 ID，
	// 后台不再碎片化（此前网关一个都不发，上游按 HTTP 请求逐条记账，同一对话几十
	// 上百个 RequestID）。
	//   - conversationID：body 提取（透传客户端原值，缺省空串——不伪造，见
	//     ResolveConversationID；官方后台不校验一致，空会话则不建立聚合键）；
	//   - conversationRequestID：入站 X-Conversation-Request-ID 透传优先（客户端已
	//     有自己的对话轮 ID 则以客户端为准），否则按粘性 key 进程内稳定生成（同会话
	//     恒同值）；粘性 key 也为空时走轮级兜底（session.TurnKey/TurnRequestID），
	//     无 user 消息时退化成本请求级 NewMessageID——轮转内捕获一次即共享；
	//   - messageID 在 ChatHeaders 内每条消息生成（消息级独立，无需外部可见）。
	chatMeta := upstream.ChatMeta{ConversationID: session.ResolveConversationID(body)}
	if v := r.Header.Get("X-Conversation-Request-ID"); v != "" {
		chatMeta.ConversationRequestID = v
	} else if sessKey != "" {
		chatMeta.ConversationRequestID = session.RequestIDForKey(sessKey)
	} else {
		// 无会话键客户端：轮级兜底——同轮内 tool call 多轮 / 换号重试 / 降级重发
		// 共享同键，用户发下一条消息自动换键。
		chatMeta.ConversationRequestID = session.TurnRequestID(turnKey)
	}
	// ★ 兜底 X-Conversation-ID（2.42 修的真实缺陷）：官方客户端**总会**带这个头，
	// 而上游（尤其 global/workbuddy.ai）用它做**渠道校验**——缺失时偶发回
	// `11-128 conversation id missing / 渠道校验失败`，表现为"本来好的请求突然被拒"。
	//
	// 为什么此前不发（注释写的"透传优先，不伪造"）：怕误导后台建错会话。但**不发**
	// 的代价是触发风控拒答，比"派生一个稳定 ID"更差。这里改为：客户端没给时，**按
	// 会话键稳定派生**（同会话恒同值 —— 不制造碎片会话，也满足上游"必须有"的校验）。
	// 派生源优先 sessKey（真实会话），其次 turnKey（轮级），都空则留空（极端情况）。
	if chatMeta.ConversationID == "" {
		if sessKey != "" {
			chatMeta.ConversationID = session.RequestIDForKey("conv:" + sessKey)
		} else if turnKey != "" {
			chatMeta.ConversationID = session.RequestIDForKey("conv-turn:" + turnKey)
		}
	}
	chatMeta.TraceID = r.Header.Get("X-Trace-ID")

	for i := 0; i < h.cfg.MaxRotate; i++ {
		// 选号：粘性号优先（PickByUIDForModel 已校验该模型可用性 + 在途未满），否则普通轮换。
		var acct *auth.Auth
		if stickyUID != "" {
			acct = h.cfg.Pool.PickByUIDForModel(stickyUID, bareModel)
			if acct == nil || (realm != "" && acct.Realm() != realm) {
				// 粘性号在当前模型不可用（冷却/占满/该模型被 6004 限额）或 realm 不符 → 解绑。
				//
				// ★★ 必须**同时**把 acct 置 nil（2.20 修复，勿删）。
				//
				// unbindSticky() 只清 stickyUID 与持久绑定，**不碰 acct**。若这里只解绑
				// 而不置 nil，紧接着的 `if acct == nil` 判据为假 → 跳过下面的 realm 感知
				// 重选 → 直接拿这个 **realm 不符的号**出站。
				//
				// 症状：会话先以 cn 模型绑定某 CN 号，之后改用 global 模型请求时，
				// 解绑发生了（绑定看着被清掉）但请求**仍然打到 CN 号**上 ——
				// 国际版请求被 CN 账号服务，用户拿到错误的模型/计费记到错误的域。
				// 反向注入验证抓到过：删掉这里的 acct = nil，realm 隔离用例精确变红。
				unbindSticky()
				acct = nil
			}
		}
		if acct == nil {
			// 模型感知 + realm 感知选号：模型非空时启用 6004 模型级冷却豁免
			// （healthyForModel），realm 谓词过滤跨域账号。
			acct = h.cfg.Pool.PickExcludingForRealm(tried, bareModel, realm)
		}
		if acct == nil {
			st.status = http.StatusServiceUnavailable
			break
		}
		st.uid = acct.UID
		// 同步昵称：请求流水行只写 uid8 时无法直观看是哪一号，昵称随本次选号带入日志行。
		st.nick = acct.Nickname
		tried[acct.UID] = true

		// 占用在途名额：Pick 已跳过满额账号，此处 CAS 兜底并发抢名额的竞态。
		if !h.cfg.Pool.Acquire(acct.UID) {
			// 若被抢的正是粘性号，立即解绑并回落普通轮换，避免下一轮仍撞同一个
			// 满载粘性号再浪费一次粘性命中往返（语义与 fail()/粘性命中-nil 的解绑一致）。
			if stickyUID != "" && acct.UID == stickyUID {
				unbindSticky()
			}
			if !rotateBackoff(i, r.Context()) {
				// 客户端已断连：换号重试无意义，终止轮转走末端错误透传。
				break
			}
			continue // 最后一个名额被并发抢走 → 换号
		}
		heldUID = acct.UID

		// ── trae 域分流（2.31）：realm=="trae" 的请求走 Trae 上游契约
		// （Cloud-IDE-JWT 头 + SOLO 请求体改写 + 自有 SSE 格式）。与 codearts
		// 同为"独立凭据域"，复用同一账号池/粘性/冷却账本，故处理结构与下面
		// codearts 分支逐行同构 —— 便于两处一起读、避免分叉出不同的错误策略。
		//
		// 差异：Trae 上游**恒为流式**（PrepareBody 强制 stream=true），非流式
		// 客户端由 traeAggregate 聚合回 JSON，所以这里要把客户端意图传进去。
		if realm == "trae" {
			// 用 peek.Stream（不是 st.stream —— chatStat 里那个字段叫 mode，
			// 是给人看的字符串；布尔判据在 peek 上）。
			twrote, terr := h.traeChat(r.Context(), w, acct, body, bareModel, peek.Stream, st)
			if terr == nil {
				h.cfg.Pool.NoteSuccess(acct.UID)
				h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
				if stickyKey != "" && h.cfg.Session != nil {
					h.cfg.Session.Bind(stickyKey, acct.UID)
				}
				st.status = http.StatusOK
				return
			}
			var tuerr *upstream.Error
			if errors.As(terr, &tuerr) {
				lastErr = tuerr
				h.applyErrorPolicy(acct.UID, tuerr.Kind, tuerr.Msg, bareModel, tuerr)
				fail(acct.UID)
				// ★ 已向客户端写过字节 → 不能再换号重放（否则客户端收到拼接流）。
				if twrote {
					st.status = http.StatusBadGateway
					return
				}
				if !rotateBackoff(i, r.Context()) {
					break
				}
				continue
			}
			// 传输层错误：连败兜底（与 codearts 分支同口径）。
			st.status = http.StatusServiceUnavailable
			lastErr = terr
			h.cfg.Pool.NoteFailures(acct.UID)
			fail(acct.UID)
			// 同上：已写过字节就不再重放。
			if twrote {
				st.status = http.StatusBadGateway
				return
			}
			if !rotateBackoff(i, r.Context()) {
				break
			}
			continue
		}

		// ── qoder 域分流（WB2Hub 扩展）：realm=="qoder" 的请求走 Qoder 上游契约
		// （COSY 签名 + 信封式 SSE + 自定义 Base64 请求体）。与 trae 同为"独立凭据域"，
		// 复用同一账号池/粘性/冷却账本，处理结构与 trae 分支逐行同构 —— 便于两处一起读、
		// 避免分叉出不同的错误策略。
		//
		// 差异：Qoder 上游**恒为流式**（BuildChatBody 强制 stream=true），非流式
		// 客户端由 qoderSink 聚合回 JSON，所以这里要把客户端意图传进去。
		if realm == "qoder" || realm == "qoder-intl" {
			qerr := h.qoderChat(r.Context(), w, acct, body, bareModel, peek.Stream, st)
			if qerr == nil {
				h.cfg.Pool.NoteSuccess(acct.UID)
				h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
				if stickyKey != "" && h.cfg.Session != nil {
					h.cfg.Session.Bind(stickyKey, acct.UID)
				}
				st.status = http.StatusOK
				return
			}
			var querr *upstream.Error
			if errors.As(qerr, &querr) {
				lastErr = querr
				h.applyErrorPolicy(acct.UID, querr.Kind, querr.Msg, bareModel, querr)
				fail(acct.UID)
				if !rotateBackoff(i, r.Context()) {
					break
				}
				continue
			}
			// 传输层错误：连败兜底（与 trae 分支同口径）。
			st.status = http.StatusServiceUnavailable
			lastErr = qerr
			h.cfg.Pool.NoteFailures(acct.UID)
			fail(acct.UID)
			if !rotateBackoff(i, r.Context()) {
				break
			}
			continue
		}

		// ── monkeycode域分流（WB2Hub扩展）：realm=="monkeycode"的请求走
		//「建任务 + WebSocket」上游契约。与其它独立凭据域同构：同池、同粘性、
		//同冷却账本；差别是一次只能跑一个任务（pool已把该域并发上限锁成1）。
		if realm == "monkeycode" || realm == "monkeycode-intl" {
			mcerr := h.monkeycodeChat(r.Context(), w, acct, body, bareModel, peek.Stream, st)
			if mcerr == nil {
				h.cfg.Pool.NoteSuccess(acct.UID)
				h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
				if stickyKey != "" && h.cfg.Session != nil {
					h.cfg.Session.Bind(stickyKey, acct.UID)
				}
				st.status = http.StatusOK
				return
			}
			var mcuer *upstream.Error
			if errors.As(mcerr, &mcuer) {
				lastErr = mcuer
				h.applyErrorPolicy(acct.UID, mcuer.Kind, mcuer.Msg, bareModel, mcuer)
				fail(acct.UID)
				if !rotateBackoff(i, r.Context()) {
					break
				}
				continue
			}
			st.status = http.StatusServiceUnavailable
			lastErr = mcerr
			h.cfg.Pool.NoteFailures(acct.UID)
			fail(acct.UID)
			if !rotateBackoff(i, r.Context()) {
				break
			}
			continue
		}

		// ── OpenAI 兼容上游分流（3.73）──
		//
		// ★ 必须放在所有**字面量 realm 比较之前**：这里的 realm 是配置里的
		// 动态实例名（lobsterai / tokenrouter / 任意），不可能穷举进 switch。
		// 用「查配置」判断，命中即走通用透传路径。
		//
		// 处理结构与 minimax/codearts 逐行同构（成功记账 + 粘性绑定 / 分类错误
		// 走 applyErrorPolicy + 换号 / 传输层走连败兜底），避免分叉出不同的错误策略。
		// ★3.85：内置域优先。
		//
		//3.76预置的 compat实例里有个叫 lobsterai的，与3.77的内置域**同名**。
		//不先排除内置域的话，`lobsterai:xxx`会被 compat接管，走到
		// ocCredOf读不到 API Key，报「凭据里没有 API Key」——
		//而账号其实是内置域格式导入的（cookie鉴权）。
		if rl.IsBuiltin(realm) {
			// 内置域：跳过 compat分流，交给下面按 realm字面量的分支。
		} else if in := h.ocInstanceByName(realm); in != nil {
			ocerr := h.ocChat(r.Context(), w, acct, in, body, peek.Stream)
			if ocerr == nil {
				h.cfg.Pool.NoteSuccess(acct.UID)
				h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
				if stickyKey != "" && h.cfg.Session != nil {
					h.cfg.Session.Bind(stickyKey, acct.UID)
				}
				st.status = http.StatusOK
				return
			}
			var oue *upstream.Error
			if errors.As(ocerr, &oue) {
				lastErr = oue
				h.applyErrorPolicy(acct.UID, oue.Kind, oue.Msg, bareModel, oue)
				fail(acct.UID)
				if !rotateBackoff(i, r.Context()) {
					break
				}
				continue
			}
			// 传输层错误：连败兜底（与 minimax/codearts 同口径）。
			st.status = http.StatusServiceUnavailable
			lastErr = ocerr
			h.cfg.Pool.NoteFailures(acct.UID)
			fail(acct.UID)
			if !rotateBackoff(i, r.Context()) {
				break
			}
			continue
		}
		// ── minimax域分流（WB2Hub扩展）：realm=="minimax"的请求走 MiniMax Code上游契约
		//（三签名 +建会话 + agent-stream域 SSE）。与 trae/qoder同为"独立凭据域"，
		//复用同一账号池/粘性/冷却账本，处理结构与它们逐行同构 ——便于几处一起读、
		//避免分叉出不同的错误策略。
		//
		//差异：MiniMax是**两段式**（先建会话再发消息），且"HTTP200不等于成功"
		//（积分不足走流内错误帧），这两点都在 minimaxChat内消化。
		if realm == "minimax" {
			merr := h.minimaxChat(r.Context(), w, acct, body, bareModel, peek.Stream, st)
			if merr == nil {
				h.cfg.Pool.NoteSuccess(acct.UID)
				h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
				if stickyKey != "" && h.cfg.Session != nil {
					h.cfg.Session.Bind(stickyKey, acct.UID)
				}
				st.status = http.StatusOK
				return
			}
			var muerr *upstream.Error
			if errors.As(merr, &muerr) {
				lastErr = muerr
				h.applyErrorPolicy(acct.UID, muerr.Kind, muerr.Msg, bareModel, muerr)
				fail(acct.UID)
				if !rotateBackoff(i, r.Context()) {
					break
				}
				continue
			}
			//传输层错误：连败兜底（与 qoder分支同口径）。
			st.status = http.StatusServiceUnavailable
			lastErr = merr
			h.cfg.Pool.NoteFailures(acct.UID)
			fail(acct.UID)
			if !rotateBackoff(i, r.Context()) {
				break
			}
			continue
		}

		// ── xiaohuanxiong / lobsterai 域分流（3.77）────────────────────────
		//
		// 这两个域与 minimax 结构同构（同一账号池 / 粘性 / 冷却账本），
		// 但有一个**关键优势**：它们是标准 OpenAI 协议，工具调用能穿透
		// （minimax 是 agent 黑盒，拿不到 tool_calls）。
		//
		// 差异点全部在各自包里：
		//   · 小浣熊：三客户端头 + 业务信封 + refresh 后要 iam/confirm
		//   · LobsterAI：动态 UA + 两能力头 + 五字段续期
		if realm == "xiaohuanxiong" || realm == "lobsterai" {
			var derr error
			if realm == "xiaohuanxiong" {
				derr = h.xhxChat(r.Context(), w, acct, body, bareModel, peek.Stream, st)
			} else {
				derr = h.lobChat(r.Context(), w, acct, body, bareModel, peek.Stream, st)
			}
			if derr == nil {
				h.cfg.Pool.NoteSuccess(acct.UID)
				h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
				if stickyKey != "" && h.cfg.Session != nil {
					h.cfg.Session.Bind(stickyKey, acct.UID)
				}
				st.status = http.StatusOK
				return
			}
			var duerr *upstream.Error
			if errors.As(derr, &duerr) {
				lastErr = duerr
				h.applyErrorPolicy(acct.UID, duerr.Kind, duerr.Msg, bareModel, duerr)
				fail(acct.UID)
				if !rotateBackoff(i, r.Context()) {
					break
				}
				continue
			}
			// 传输层错误：连败兜底（与 minimax/qoder 分支同口径）。
			st.status = http.StatusServiceUnavailable
			lastErr = derr
			h.cfg.Pool.NoteFailures(acct.UID)
			fail(acct.UID)
			if !rotateBackoff(i, r.Context()) {
				break
			}
			continue
		}
		// ── codearts域分流（WB2Hub扩展）：realm=="codearts"的请求由
		// codearts.Manager 认证链（AK/SK/SecurityToken 签名）处理，与
		// WorkBuddy token 链正交。全链路（含排队/鉴权重试）在 codeartsChat
		// 内完成；成功时流已透传，失败返回 *upstream.Error 走统一冷却/换号。
		if realm == "codearts" {
			cerr := h.codeartsChat(r.Context(), w, acct, body, bareModel, st)
			if cerr == nil {
				h.cfg.Pool.NoteSuccess(acct.UID)
				h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
				if stickyKey != "" && h.cfg.Session != nil {
					h.cfg.Session.Bind(stickyKey, acct.UID)
				}
				st.status = http.StatusOK
				return
			}
			var cuerr *upstream.Error
			if errors.As(cerr, &cuerr) {
				// 与主循环同口径：分类错误 → 记账 + 换号；传输层 → 连败兜底。
				if cuerr.Kind == upstream.ErrServer && cuerr.Msg == "" && cuerr.Status > 0 {
					// 防御：ErrServer 且无 msg 时按本地 Classify 兜底重判。
					//
					// 原来这里是个空 if：注释声称会兜底，实际什么也没做。后果是
					// codearts 侧若把一个 429/401 误包成「ErrServer + 空 msg」，
					// applyErrorPolicy 会按 ErrServer 喂熔断计数——真正的限流/欠费
					// 反而把账号熔断掉。用 Status 重跑一次 Classify 修正 Kind。
					if k := upstream.Classify(cuerr.Status, ""); k != upstream.ErrServer {
						cuerr.Kind = k
					}
				}
				lastErr = cuerr
				h.applyErrorPolicy(acct.UID, cuerr.Kind, cuerr.Msg, bareModel, cuerr)
				fail(acct.UID)
				if !rotateBackoff(i, r.Context()) {
					break
				}
				continue
			}
			// 传输层错误：连败兜底（与主循环 terr 分支同口径）。
			st.status = http.StatusServiceUnavailable
			lastErr = cerr
			h.cfg.Pool.NoteFailures(acct.UID)
			fail(acct.UID)
			if !rotateBackoff(i, r.Context()) {
				break
			}
			continue
		}

		// token 临近过期 → 先 refresh（失败冷却换号）
		if acct.NeedsRefresh(h.cfg.RefreshSkew) {
			if err := h.cfg.Upstream.RefreshToken(acct); err != nil {
				lastErr = err
				var ue *upstream.Error
				switch {
				case errors.As(err, &ue) && ue.Kind == upstream.ErrSessionDead:
					// 12153 一次失败不杀号（临时触发会误杀）：与 scheduler keepalive/checkin
					// 同口径走连续计数，达到 sessionDeadThreshold 才禁用。
					h.cfg.Pool.NoteSessionDead(acct.UID)
				case errors.As(err, &ue) && ue.Kind == upstream.ErrLocalFault:
					// ★ 3.01：本地故障（refresh 成功但落盘失败）——**不罚账号**。
					//
					// 这是「本地的问题，不是账号的问题」，绝不能喂 NoteError。
					// 原因：NoteError 喂的是熔断计数，连续 3 次熔断 30 分钟，
					// retryCount 指数放大到封顶 6 小时、**且持久化**。一次磁盘满
					// 或 IO 抖动就能把健康账号熔掉，还会越熔越久、重启不忘。
					//
					// 而且此刻内存里的新 token 是有效的：本次请求可以照常用它继续，
					// 只是"重启后会退回旧 RT"这个风险需要日志能看见（入口已打）。
					log.Printf("WARN: [server] refresh persist failed acct=%s（本地故障，不罚号，继续用内存新 token）",
						logfmt.Label(acct.UID, acct.Nickname))
				default:
					h.cfg.Pool.NoteError(acct.UID)
				}
				fail(acct.UID)
				if !rotateBackoff(i, r.Context()) {
					break // ctx 取消：终止轮转（refresh 失败换号退避，WAF P0-2）
				}
				continue
			}
			// ★ 3.00：落盘已搬到 upstream.RefreshToken 内部（成功后立刻写，
			// 不让"内存有新 token、磁盘还是已作废旧 RT"的窗口存在）。
			// 落盘失败会作为 error 返回、走上面的失败分支；成功走到这里即已落盘。
		}
		// 客户端 IP 透传（仅 PassthroughIP 开启）：按请求取首段作为参数传入 ChatStream，
		// 不再读写共享字段——并发请求各自携带独立 IP，互不串扰（issue：ClientIP 竞态）。
		var clientIP string
		if h.cfg.Upstream.PassthroughIP {
			clientIP = upstream.ExtractClientIP(r)
		}
		// 传 r.Context()：客户端断连/请求取消立即中断在途上游调用并释放租约，
		// 不再让"幽灵请求"占满账号在途名额直到 IdleTimeout。
		rc, status, respBody, terr := h.cfg.Upstream.ChatStreamContext(r.Context(), acct, body, clientIP, chatMeta)
		// 分类信封一次成型：upstream 已在错误路径返回 *upstream.Error（Kind +
		// Retry-After 头解析，见 ChatStreamContext 注释）。传输层错误（非 *Error）走
		// 抖动换号分支；防御分支（terr 为 nil 但 status>=400，如 ErrNone 兜底）回落
		// 本地 Classify，双保险不改变语义。
		var uerr *upstream.Error
		if errors.As(terr, &uerr) {
			status = uerr.Status
		}
		if uerr == nil && terr != nil {
			// 网络层抖动：只换号，不喂熔断计数（传输层错误对连续失败连坐熔断过于严苛）。
			// 连败兜底（issue #114）：喂连败计数——连不上上游是「不知道原因的失败」，
			// 连败 N 次临时出池，单次/偶发不罚（NoteFailures 内部达阈才动作）。
			// 上游 client 已打 transport error 日志。
			st.status = http.StatusServiceUnavailable
			lastErr = terr
			h.cfg.Pool.NoteFailures(acct.UID)
			fail(acct.UID)
			if !rotateBackoff(i, r.Context()) {
				break // ctx 取消：终止轮转（传输层错误换号退避，WAF P0-2）
			}
			continue
		}
		if status >= 400 {
			st.status = status
			var kind upstream.ErrKind
			if uerr != nil {
				kind = uerr.Kind
			} else {
				kind = upstream.Classify(status, string(respBody))
				uerr = &upstream.Error{Kind: kind, Status: status, Msg: string(respBody)}
			}
			// 内容拦截误报（passthrough/append 模式首遇）：判定为 system 指纹误报，
			// 触发降级到次日 00:00 CST，换 Degraded 中性提示词同请求内重试（append
			// 降级重试同样退化为 replace——原文在场只会确定性再撞 400）。
			// 第二次仍被拦（用户内容本身触发审核）→ 回内容防火墙错误（见下分支）。
			// 内容问题非账号问题：applyErrorPolicy 不罚账号（见 ErrContentBlocked 分支）。
			if kind == upstream.ErrContentBlocked && (h.cfg.PromptMode == "passthrough" || h.cfg.PromptMode == "append") && !degradedApplied {
				h.degrade.Trigger()
				body = prompt.Rewrite(body, prompt.Degraded)
				degradedApplied = true
				delete(tried, acct.UID) // 单账号池也能拿到重试机会（降级重试占一次名额）
				releaseHeld()
				log.Printf("WARN: [server] content-blocked (likely fingerprint false positive) -> degraded prompt retry")
				continue
			}
			if kind == upstream.ErrContentBlocked {
				// 内容命中网关内容防火墙：立即回客户端，**不轮转**——换任何账号都会撞同一
				// 审核，轮转纯属浪费时间。不罚账号（ErrContentBlocked 分支无冷却/熔断/NoteError）。
				// error-passthrough：message 装上游 body 原文（code/msg/requestId 原样，
				// 任务书授权上游错误码/账号语义对客户端可见），不再改写成网关固定文案。
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					// 空 body 兜底：无上游原文可透传，保留可读分类文案（不编造原文）。
					msg = "content blocked by upstream content firewall"
				}
				writeOpenAIErrorHint(w, http.StatusBadRequest, "content_blocked", msg,
					h.hintOf(upstream.ErrContentBlocked, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				return
			}
			// 11115「prompt is too long」：立即透传上游原文回客户端，**不罚号不轮转**
			// ——上下文超限是请求的问题（同一 body 换任何号都超限，白扔健康号配额；
			// 与 WAF IP fail-fast 同哲学：确定与账号无关的错误直接终止轮转）。
			// applyErrorPolicy ErrPromptTooLong 分支零动作（不冷却/不熔断/不 NoteError，
			// 不喂连败），fail 只释放租约。error-passthrough：message 装上游 body 原文
			// （code/msg/requestId 原样，含真实 token 数与上限值——上游原文是最有价值
			// 的错误信息，客户端必须看到，禁止固定词覆盖）。
			if kind == upstream.ErrPromptTooLong {
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				writeOpenAIErrorHint(w, http.StatusBadRequest, "prompt_too_long", promptTooLongMessage(string(respBody)),
					h.hintOf(upstream.ErrPromptTooLong, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				return
			}
			// lastErr 携带完整 body（uerr.Msg 在 upstream 侧截断 200 字符，透传语义
			// 5755fe3 要求原文全量）+ Kind/RetryAfter（末端映射与冷却时长共用）。
			lastErr = &upstream.Error{Kind: kind, Status: status, Msg: string(respBody), RetryAfter: uerr.RetryAfter}
			h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
			fail(acct.UID)
			// WAF IP 级 fail-fast（优先于 rotateBackoff 退避——IP 级拦截时退避无意义，
			// 任务书设计纪律）：该次 WAF 403 喂入 IP 级状态机，若激活（短窗多号命中，
			// IP 被拦而非账号）则立即终止轮转——继续换号只会把请求放大 MaxRotate 倍
			// 打同一出口 IP，加重风控。账号级软冷却已在上方 applyErrorPolicy 照常记账
			// （单号偶发 403 仍冷却），IP 级状态只改变「是否继续轮转」——协同不叠加。
			if kind == upstream.ErrWafBlock && h.wafIP.noteWaf(acct.UID) {
				break
			}
			if !rotateBackoff(i, r.Context()) {
				break // ctx 取消：终止轮转（分类错误换号退避，WAF P0-2）
			}
			continue
		}
		h.cfg.Pool.NoteSuccess(acct.UID)
		// 11102 负缓存清命：该账号该模型实测成功，立即解除避让（不必等 TTL 到期）。
		// BlockModelClear 按 "11102" reason 前缀识别，只清 11102 条目、不碰 6004 独立冷却。
		h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
		// 粘性跟随最终成功号：本轮成功的账号成为该会话的粘性绑定（覆盖旧绑定）。
		// 若 sticky 号失败、轮换到别的号成功，这里把会话重绑到新号，多轮对话下一跳不再随机抽。
		if stickyKey != "" && h.cfg.Session != nil {
			h.cfg.Session.Bind(stickyKey, acct.UID)
		}
		if peek.Stream {
			// 流式：透传结束后立即关闭上游 body，避免 defer 在轮转场景下堆积 fd。
			st.status = http.StatusOK
			stats := newChatStatsReaderSince(rc, st.start)
			// gateway_hint（SSE）：成功状态 200 已开流，中途 error 帧透传时附加
			// hint 字段（hintFn 惰性求值——正常流零开销，只有真撞到 error 帧才
			// 组装请求上下文做判定）。
			sErr := upstream.StreamHint(w, stats, upstream.FrameHintFunc(func() upstream.HintContext {
				return h.hintContext(bareModel, reqHasImage)
			}))
			if upstream.IsEmptyStreamError(sErr) {
				// 上游 200 但空流（0 有效帧）：StreamHint 已写 error 帧 + [DONE]
				// 兜底（HTTP 头已发出只能 200），但这是上游缺陷不是成功——日志/
				// 状态收敛到 502 观测，与非流式 Aggregate 空流→502 upstream_parse
				// 同语义（此前 `_ =` 吞错把失败流记成 200，运维看到假成功）。
				// 只认 IsEmptyStreamError：客户端断连的写失败不误标（人已走，
				// 502 观测没有意义）。
				st.status = http.StatusBadGateway
				log.Printf("WARN: [server] stream acct=%s model=%s: empty upstream stream (200+0 frames)", logfmt.Label(acct.UID, acct.Nickname), bareModel)
			}
			st.ttfb = stats.TTFB()
			// usage 缺失时保留 chatStat.toks 的 -1 哨兵（观测缺失 → 显示 "-"），
			// 不写入零值——否则「没观测到 usage」被伪造成「测得 0 token」，
			// 与非流式走 completionTokens 返回 -1 的口径不一致。
			toks, hasUsage := stats.Tokens()
			if hasUsage {
				st.toks = toks
			}
			// metrics 采集：token 三段 + 缓存三段 + 真实扣费（供 /v1/stats）。
			// 与成本账本同源同口径（都读末帧 usage），故此处一并带出，避免二次解析。
			st.hasUsage = hasUsage
			st.prompt = stats.PromptTokens()
			st.cacheHit, st.cacheMiss, st.cacheWr = stats.CacheTokens()
			if credit, ok := stats.Credit(); ok {
				st.credit = credit
				st.hasCredit = true
			}
			// 成本账本：末帧 usage 带 credit 与 token 总数时记录实测单价，
			// 供下次选号把免费/便宜的号排在前面。
			if credit, ok := stats.Credit(); ok {
				h.cfg.Pool.NoteModelCost(acct.UID, bareModel, credit, stats.TotalTokens())
			} else if hasUsage {
				// R9(c) 防护观测：usage 存在但 credit 缺失（如 global SSE 末帧未带 credit）。
				// 不算合法成本观测（缺失≠0），仅记一条 WARN 协助排障，绝不写入账本。
				log.Printf("WARN: [server] stream usage without credit acct=%s model=%s (no cost observation)", logfmt.Label(acct.UID, acct.Nickname), bareModel)
			}
			rc.Close()
			return
		}
		resp, err := upstream.Aggregate(rc)
		rc.Close()
		if err != nil {
			// 上游流解析失败：客户端还没看到任何输出，回 502 并告知原因。
			writeOpenAIError(w, http.StatusBadGateway, "upstream_parse", err.Error())
			st.status = http.StatusBadGateway
			return
		}
		writeJSON(w, http.StatusOK, resp)
		st.status = http.StatusOK
		st.toks = completionTokens(resp)
		// 成本账本（非流式）：从聚合响应的 usage 取 credit 与 token 总数。
		if credit, total, ok := usageCreditTotal(resp); ok {
			h.cfg.Pool.NoteModelCost(acct.UID, bareModel, credit, total)
		}
		//非流式 usage归一化：把聚合响应里的 token回填进 chatStat。
		//
		//它是 st.hasUsage的设置点之一（流式那条在 chatStatsReader里）。
		//done()靠 hasUsage决定记不记账 ——没有这次调用，非流式请求永远不会
		//进额度账本与 metrics。
		fillStatFromUsage(st, resp)
		return
	}
	// 末端错误透传（error-passthrough）：上游返回的错误原样透传，不再规范化成固定文案。
	//
	// 背景：此前把上游原始错误文本统一改写，防账号 UID / 上游内部错误码（11128 / 12153 /
	// 6004 后台措辞）泄露——但副作用是客户端看不到真实错误，根本没法排查上游问题。
	// 任务书规定上游错误码/账号语义**允许**泄露给客户端（有意为之），排查必须看到原文。
	//
	//   - 上游返回（*upstream.Error）→ error.message 装**上游 body 原文**（code/msg/
	//     requestId 原样保留，如 {"code":6004,"msg":"…","requestId":"…"}）。HTTP 状态码
	//     按 OpenAI 兼容口径映射类别：ErrSoftRate → 429（限流语义、客户端应等待重试），
	//     其余保持 503（网关侧无健康账号可用）。业务 code 取本地分类可读名
	//     （rate_limit_exceeded / no_healthy_account）。
	//   - 本地调度类错误（无可用账号 acct==nil、传输层抖动、非上游返回的 lastErr）
	//     → 保留自有文案 no_healthy_account（本地错误没有上游原文可透传，不编造）。
	status := http.StatusServiceUnavailable
	code := "no_healthy_account"
	msg := "all accounts are temporarily unavailable, please retry later"
	// gateway_hint（末端透传）：上游错误按 Kind + 原文 + 请求形态判定（11133/11135
	// 在 hint 层自带形态判定，ErrClient 家族也能带上 hint）；本地调度类错误
	// （无上游原文）固定 no_healthy_account hint。
	hint := upstream.NoHealthyAccountHint()
	var ue *upstream.Error
	if errors.As(lastErr, &ue) {
		hint = h.hintOf(ue.Kind, ue.Msg, bareModel, reqHasImage, ue)
		switch ue.Kind {
		case upstream.ErrSoftRate:
			status = http.StatusTooManyRequests
			code = "rate_limit_exceeded"
			msg = "rate limited: all accounts are cooling down, please wait a moment and try again"
		case upstream.ErrWafBlock:
			if h.wafIP.active() {
				// IP 级拦截措辞（fail-fast 终止路径）：空 body 时给出明确可读文案——
				// 网关出口 IP 被 WAF 拦截、轮转已止损、窗口 X 秒后自动解除。客户端
				// 提前重试无意义（换号不换 IP）；有上游原文时原文优先（下方统一）。
				code = "waf_ip_blocked"
				msg = "waf ip-level block: upstream firewall is blocking the gateway IP, rotation stopped; retry after the block window expires"
			}
		}
		if s := strings.TrimSpace(ue.Msg); s != "" {
			// 上游原文优先：透传 code/msg/requestId，不拼接本地前缀。
			msg = s
		}
	}
	writeOpenAIErrorHint(w, status, code, msg, hint)
	st.status = status
}

// promptTooLongMessage 11115 透传 message：上游 body 原文（含真实 token 数/
// 上限值/requestId，客户端自行排查）；空 body 兜底为可读分类短文案（不编造原文）。
func promptTooLongMessage(body string) string {
	if strings.TrimSpace(body) == "" {
		return "prompt is too long"
	}
	return body
}

// rotateBackoff 轮转间指数退避 + 抖动（WAF 403 修复 P0-2，报告 §6）：
// 第 i 次轮转失败（continue 换号前）等待 backoffAfter(i)（500ms·2^i 封顶 8s，
// ±25% 抖动），ctx 取消（客户端断连/优雅停机）返回 false——调用方立即终止轮转
// （客户端已走，换号重试无意义）。退避是「换号前歇一下」让上游频控窗口滑过；
// 正常单号请求（首次成功）不经过本函数，零开销。
func rotateBackoff(i int, ctx context.Context) bool {
	d := backoffAfter(i)
	if d <= 0 {
		return ctx.Err() == nil
	}
	if !sleepCtx(ctx, d) {
		log.Printf("WARN: [server] rotate backoff aborted: ctx cancelled")
		return false
	}
	return true
}

// applyErrorPolicy 按错误分类对账号施加冷却/禁用/熔断策略（最终版状态机）。
// kind 是唯一权威分类（来自 upstream.Classify / ChatStreamContext 的 *Error 信封），
// 此处不再按原始 status 二次判断。仅在 chatCompletions 轮转循环内调用：内容拦截
// 会立即 400 返回，其余种类 continue 换号（continue 前由 rotateBackoff 退避）。
//
// 九条路径，各司其职：
//   - ErrHardCredit → CooldownUntilTomorrow4AM：即时硬冷却到次日 04:00（等签到恢复）。
//   - ErrSoftRate → 优先对齐上游重置墙钟（带「将在 … 重置」时 6004 走模型级豁免、
//     非 6004 走账号级，均不指数堆加）；无重置时间才走有界退避（soft_rate 基数起、
//     softStreak 翻倍、封顶 soft_rate_max，冷却中兜底探测不翻倍）。P1-2 后冷却时长
//     优先采信 Retry-After 头（uerr.RetryAfter，body 文案墙钟之外的头形态来源）。
//   - ErrWafBlock → 账号级软冷却（WAF 403 修复 P0-1）：**不 Disable**——WAF 403 是
//     IP/指纹维频控信号（报告 §6：双账号 403 后账号本身健康），罚过即走、到期自愈。
//     时长优先 Retry-After 头（P1-2）；缺失按 wafCooldownBase(60s) 起 · 2^softStreak
//     封顶 soft_rate_max 的既有 CooldownSoftRate 有界退避（比 429 的 soft_rate 严：
//     基数小但响应快；WAF 信号带 IP 级粘性故指数升级保底存在）。基数经 jitterDur
//     抖动（复用 backoff.go 单一抖动来源，防多账号同相位冷却到期再聚团）。
//   - ErrNotFound → Cooldown(CoolSoft, notFoundCooldown 固定 60s)：短冷却防雪崩，不随 soft_rate 退避。
//   - ErrSessionDead → NoteSessionDead 连续计数（2.97 统一）：单次不杀号，连续
//     pool.SessionDeadThreshold()（3）次才 Disable。此前这里是一次 Disable，与
//     scheduler 签到/保活、handler 主循环 refresh 失败分支的连续计数语义**互相矛盾**
//     —— 同一错误三套口径。2.97 起三处统一，理由见 session_dead_bare401_test.go
//     与 TestChatSessionDeadCountsTowardDisable 的注释（P0-1：一次失败即禁用曾把
//     13 个健康号误判成死号）。
//   - ErrContentBlocked → 不罚账号（无冷却/熔断/NoteError）；passthrough 首遇触发
//     降级重试，最终仍拦则回 400 content_blocked（防火墙文案，不含账号/错误码）。
//   - ErrBadParams → 不罚账号（无冷却/熔断/NoteError，同 ErrContentBlocked 待遇），但仍轮转。
//   - ErrPromptTooLong → 11115「prompt is too long」：请求的问题不是账号的问题
//     （同一 body 换任何号都超限）。零动作（不冷却/不熔断/不 NoteError、不喂连败，
//     同 ErrContentBlocked 待遇），chatCompletions 已直接透传原文返回不轮转——
//     该分支只为文档完备，不指望走到换号路径。
//   - ErrServer → NoteError：喂单一连续失败计数器 fails + 累计错误 errTotal，
//     达到 breakerThreshold 触发熔断（指数退避）。
//   - ErrModelBlocked → BlockModelBackoff：(账号, 模型) 11102 负缓存避让（复用 modelCooldowns
//     机制，Until=指数退避 TTL，选号侧 healthyForModel 避开，切模型即可用）。
//   - 其他（default：ErrClient/ErrNone）→ 只换号不罚（防雪崩），不喂熔断；ErrClient
//     额外喂连败计数（NoteFailures，issue #114）：未知 4xx 连败 N 次临时出池——
//     「不知道原因的兜底」，与冷却「知道原因的惩罚」并存取更长者不叠加（health
//     或门；带权威分类的错误不喂连败，防重复计罚）。ErrNone 零防御路径不喂。
//
// body 仅在 ErrSoftRate 分支用于识别上游 6004 模型级限流并解析重置时间；model 为请求
// 携带的模型名（触发 6004 时记录以便后续切模型豁免）。uerr 是 ChatStreamContext 返回的
// 分类信封（可携带 RetryAfter，P1-2）；零值/防御路径下为 nil，冷却时长回落既有计算。
//
// 恢复出口：CoolSoft/CoolHard 各自到期自动恢复；熔断按其指数退避截止到期；
// 成功（NoteSuccess）清 fails/熔断；签到解冻（ReenableIfCredits→reviveCoolingLocked）只清冷却，不动熔断。
func (h *Handler) applyErrorPolicy(uid string, kind upstream.ErrKind, body, model string, uerr *upstream.Error) {
	// ★ 2.99：入口统一留痕（覆盖**所有**分支）。
	//
	// 此前只有 ErrSessionDead 分支打日志，其余（429 / 402 / WAF / 404 / 11140 /
	// 连败降权）全部静默 —— 冷却到期自动解除、reason 字段还会被下次写入覆盖，
	// 事后无从追溯。「账号为什么冷却了」只能靠手动打上游 /keepalive 反推，
	// 2.97 那轮排障就是这么绕的。
	//
	// 为什么放在入口而不是每个 case 里各打一条：
	//   ① 一处覆盖全部分支，新增分类不会漏；
	//   ② 各 case 的日志容易随重构漂移（改了策略忘了改日志），入口不会；
	//   ③ 字段口径统一（kind / model / body 摘要），便于 grep 与横向对比。
	//
	// 日志只记 kind 与 body 前 240 字符（压成单行）：完整原文仍在 lastErr 与
	// 客户端错误体里，日志要的是「能定位」，不是「存全文」。
	// ErrNone 是防御路径（status>=400 但分类成功），零动作且高频，不记以免刷屏。
	if kind != upstream.ErrNone {
		log.Printf("WARN: [server] error_policy acct=%s kind=%s model=%s body=%s",
			logfmt.Label(uid, ""), kind.String(), model, oneLine(body, 1200))
	}

	switch kind {
	case upstream.ErrHardCredit:
		// 402 + 余额关键词即积分耗尽：同步冷却到次日 04:00（签到任务 09/21 点恢复），
		// 不需要异步核查（冗余）。立即换号。
		h.cfg.Pool.CooldownUntilTomorrow4AM(uid, "余额不足")
	case upstream.ErrSoftRate:
		// 统一对齐上游重置时间（重构核心）：只要 body 带「将在 … 重置」，无论业务
		// code 是 6004 还是 11140 rate-limiting 等形态，都精确冷却到该墙钟、绝不
		// softStreak 指数堆加。
		//   - 模型级（6004）→ CooldownSoftForModel：写 modelCooldowns[model]，切模型
		//     豁免（既有 issue #31 语义）。
		//   - 账号级（非 6004）→ CooldownSoftRate：写账号级 until，不产生模型豁免
		//     （普通账号级限流不该因切模型绕过）。
		if resetAt, ok := upstream.ParseRateReset(body); ok {
			if upstream.IsModelRateLimit(body) {
				// ★3.21：撞 6004 = 这个 (账号,模型) 的额度到底了。
				// 把此刻的窗口已用量记为实测上限 —— 这是**唯一**能拿到分母的时机
				// （上游从不公布额度数值，只在超限时告诉你"超了"）。
				// 放在冷却之前：定标不依赖冷却是否成功。
				h.cfg.Pool.NoteQuotaLimit(uid, model, resetAt)
				h.cfg.Pool.CooldownSoftForModel(uid, h.cfg.SoftCooldown, resetAt, model, "6004 model rate limit")
				return
			}
			// ★3.28：不是6004但仍是**模型级**限流的域（如 codearts的滑动窗口），
			//同样要把这次撞墙记进 (账号,模型)账本 ——只是没有6004那种「参考值」语义。
			//判据用域的维度契约而不是业务码：codearts官方明确「按模型独立计算」，
			//它撞了就是该模型用完了。
			//
			//账号级限流的域（qoder）**不记** ——那不是额度，是频率。记进去会让
			//用户以为换个模型就好了（实际没用，得换账号）。
			if pool.DimensionForRealm(h.cfg.Pool.RealmOf(uid)) == pool.DimModel {
				h.cfg.Pool.NoteQuotaLimit(uid, model, resetAt)
			}
			h.cfg.Pool.CooldownSoftRate(uid, h.cfg.SoftCooldown, resetAt, "429 rate limit")
			return
		}
		// P1-2：body 无重置文案但带 Retry-After 头 → 冷却到该时刻（不做指数堆加，
		// 与重置墙钟同一对齐语义）。头优先于「有界退避」，但**低于** body 重置文案
		// （上方已 return）——文案是上游更权威的口径（WAF 403 报告 §2.1：intl CLI
		// 同序，Retry-After 也只在无重置文案时兜底）。
		if uerr != nil && uerr.RetryAfter > 0 {
			h.cfg.Pool.CooldownSoftRate(uid, h.cfg.SoftCooldown, time.Now().Add(uerr.RetryAfter), "429 rate limit (retry-after)")
			return
		}
		// 无重置时间 → 账号级有界退避（soft_rate 基数起、softStreak 翻倍、封顶
		// soft_rate_max）；已在冷却中的兜底探测不翻倍（见 CooldownSoftRate）。
		h.cfg.Pool.CooldownSoftRate(uid, h.cfg.SoftCooldown, time.Time{}, "429 rate limit")
	case upstream.ErrWafBlock:
		// P0-1：WAF 403（无业务信封拦截形态）。软冷却复用 CooldownSoftRate 家族
		// （不新建平行冷却系统）：基数 wafCooldownBase（60s，抖动后落 [45s,75s]）、
		// softStreak 指数升级、封顶 soft_rate_max、冷却中兜底探测不翻倍——全部继承
		// 既有语义。Retry-After 头优先（P1-2，WAF 拦截页可能带该头）。不 Disable。
		if uerr != nil && uerr.RetryAfter > 0 {
			h.cfg.Pool.CooldownSoftRate(uid, jitterDur(wafCooldownBase), time.Now().Add(uerr.RetryAfter), "waf 403 block (retry-after)")
			return
		}
		h.cfg.Pool.CooldownSoftRate(uid, jitterDur(wafCooldownBase), time.Time{}, "waf 403 block")
	case upstream.ErrSessionDead:
		// 判死走**连续计数**（阈值 3），单次不杀号——与 scheduler 签到/保活、
		// 主循环 refresh 失败分支同一口径（2.97 统一，此前这里是一次 Disable）。
		//
		// 入口已有统一 error_policy 日志，这里补的是**本分支特有**的结果字段：
		// NoteSessionDead 返回是否达阈禁用，「计数中」与「已摘出池」必须能区分，
		// 否则看日志只知道「出了个 session_dead」，不知道这次有没有真杀号。
		// 阈值取自 pool.SessionDeadThreshold()，避免日志里的 3 与代码漂移。
		//
		// ★ 3.12：reason 用**上游原文里的 code**，不再一律写死 "12153 session dead"。
		//
		// 12153 是 WorkBuddy 的错误码。qoder 域根本不产它 —— 用户看到 qoder 号
		// 被禁、理由写 12153，去翻 WorkBuddy 文档，排查方向直接跑偏。那次实测
		// 真实错误是 {"code":"105","message":"Login expired"}。
		//
		// sessionDeadReasonOf 在 body 里找不到 code 时回落 sessionDeadReason，
		// 所以 WorkBuddy 路径的文案保持不变。
		disabled := h.cfg.Pool.NoteSessionDeadReason(uid, sessionDeadReasonOf(body))
		log.Printf("WARN: [server] session_dead acct=%s model=%s disabled=%v threshold=%d reason=%s",
			logfmt.Label(uid, ""), model, disabled, pool.SessionDeadThreshold(), sessionDeadReasonOf(body))
	case upstream.ErrNotFound:
		// 404 短冷却（软冷却），防雪崩。固定 notFoundCooldown，不随 soft_rate 退避：
		// 偶发路径缺失不是限流信号，不该按限流惩罚升级。
		h.cfg.Pool.Cooldown(uid, pool.CoolSoft, notFoundCooldown, "upstream 404")
	case upstream.ErrAccountFault:
		// 账号级授权/配额故障按 msg 分野（口径与 Classify 的 accountFaultMarkers 一致）：
		//   - "request illegal"（code 11140）→ 账号级**授权封禁**：软冷却到期也不会自动
		//     恢复（需重新 OAuth 登录），到期后重新选号只会再撞 403 浪费一次轮换——
		//     硬禁用（Disable），不再参与选号。/status 以 disabled + disabled_reason 呈现。
		//   - 14017（trial not activated）→ register 未完成，补完 register 后可能自愈，
		//     **保持软冷却**（禁用会让用户补完 register 后仍无法用）。
		// 两条路径对坏号都立刻换号（同一请求轮转出池），只是后续可恢复性不同。
		// 大小写不敏感（与 Classify 的 marker 匹配同口径）。
		if strings.Contains(strings.ToLower(body), "request illegal") {
			h.cfg.Pool.Disable(uid, "account banned by upstream (11140 request illegal), re-login required")
			return
		}
		h.cfg.Pool.Cooldown(uid, pool.CoolSoft, h.cfg.SoftCooldown, "account fault (14017)")
		// ★ 14017 自愈：global 账号「trial 未激活」很可能是**还没领过一次性 trial
		// 加油包**（POST /billing/ide/trial）。声称的有效 remedial 动作是让用户
		// 「退出账号重新登录」，但真正的注册体是这个 trial 端点 —— 网关能代做。
		//
		// 为什么值得在这里补，而不是只提示用户重登：
		//   ClaimTrial 幂等（14051 = 已领过，视成功），对后续请求无副作用；
		//   一旦领到，账号立刻可用，不必让用户跑去官方 App 重登。
		//   这是「国际版用不了」最容易被误判成网关故障的一个成因 —— 路由全对、
		//   模型列表也列得出来（global: 前缀），唯独发请求被 14017 挡住。
		//
		// 节流：每个账号在 trialHealCooldown 内只试一次，避免每次失败都打一次注册接口。
		h.tryHealTrialAccount(uid, "14017")
	case upstream.ErrServer:
		// 5xx 上游故障：Classify 已把 ≥500 判为 ErrServer，在此喂熔断计数（不再手写 status>=500）。
		h.cfg.Pool.NoteError(uid)
	case upstream.ErrContentBlocked:
		// 内容策略拦截：内容问题非账号问题，不罚账号（无冷却/熔断/NoteError）。
		// passthrough 首遇由 chatCompletions 内降级重试处理；最终仍拦则回 400
		// content_blocked（防火墙文案），不再轮转、不暴露账号/冷却/错误码。
	case upstream.ErrPromptTooLong:
		// 11115「prompt is too long」：请求的问题不是账号的问题（同一 body 换任何
		// 号都超限）。零动作（不冷却/不熔断/不 NoteError，同 ErrContentBlocked
		// 待遇），chatCompletions 已直接透传原文返回不轮转——该分支只为文档完备，
		// 不指望走到换号路径。
	case upstream.ErrBadParams:
		// 请求体解析失败（400 + Unmarshal chat params failed / 11101）：发给上游的 body
		// 有问题（网关截断已由 413 消灭，剩余为客户端畸形 JSON）。换了账号照样 400，
		// 不罚账号（无冷却/熔断/NoteError，同 ErrContentBlocked 待遇）；但**仍然轮转**
		// ——不同账号可能有不同的模型权限，值得换号再试一次。
	case upstream.ErrModelBlocked:
		// 11102「该后端无此模型」：(账号, 模型) 负缓存避让。复用 modelCooldowns 机制
		// （与 6004 同域），写 modelCooldowns[model]，Until 为指数退避 TTL（6h 起、封顶
		// 24h）。选号侧 healthyForModel 对该账号自动避开该模型；切模型/切账号即可用。
		// 立即换号（本轮 continue），该账号该模型冷却，下次选号避开。
		h.cfg.Pool.BlockModelBackoff(uid, model, upstream.ModelBlockReason)
	case upstream.ErrLocalFault:
		// ★ 3.01：本地故障（目前只有 refresh 成功但落盘失败）——**零动作**。
		//
		// 这是「请求/本地的问题，不是账号的问题」，与 ErrContentBlocked /
		// ErrPromptTooLong / ErrBadParams 同一待遇：不冷却、不熔断、不 NoteError、
		// 不喂连败。账号的上游凭证其实刚刷新成功，完全可用。
		//
		// 为什么必须显式列出这个 case：若不列，会掉进 default → NoteFailures
		// （连败降权）或（在主循环那条路上）NoteError（熔断）。一次磁盘写失败
		// 就能把健康账号判成坏号，而且熔断状态会持久化、越熔越久、重启不忘。
		//
		// 日志已在函数入口统一打出（kind=local_fault），这里不再重复。
	default:
		// 其余（ErrClient/ErrNone）：只换号不罚（防雪崩），不喂熔断。
		// ErrClient（未知 4xx）喂连败计数（issue #114）：连续 N 次该形态失败 →
		// 账号临时出池（NoteFailures 达阈降权），单次/偶发不罚（不误伤）。ErrNone
		// 到这里属防御路径（status>=400 但分类成功），语义不明不喂。
		if kind == upstream.ErrClient {
			h.cfg.Pool.NoteFailures(uid)
		}
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// sessionDeadReasonOf 从上游错误体里取 code，拼成可读的禁用原因。
//
// ★ 3.12：面板此前一律显示 "12153 session dead"（pool.sessionDeadReason 常量），
// 而 12153 是 **WorkBuddy** 的错误码 —— qoder 域不产它。用户看到 qoder 账号
// 被禁、理由写 12153，会去翻 WorkBuddy 文档，排查方向直接跑偏。
//
// 实测那次真实错误是 {"code":"105","message":"Login expired"}（HTTP 403）。
//
// 取值规则：
//   - body 里有 code → "<code> <message>"（message 取不到就只写 code）
//   - 取不到 code   → 返回 ""，由 NoteSessionDeadReason 回落默认文案
//     （WorkBuddy 路径保持 "12153 session dead" 不变）
//
// code 可能是字符串 "105" 或数字 105，两种都认。
func sessionDeadReasonOf(body string) string {
	var probe struct {
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
		Msg     string          `json:"msg"`
	}
	if err := json.Unmarshal([]byte(body), &probe); err != nil || len(probe.Code) == 0 {
		return ""
	}
	code := strings.Trim(strings.TrimSpace(string(probe.Code)), `"`)
	if code == "" {
		return ""
	}
	msg := strings.TrimSpace(probe.Message)
	if msg == "" {
		msg = strings.TrimSpace(probe.Msg)
	}
	if msg == "" {
		return code + " session dead"
	}
	// 压成单行，避免把上游多行文案带进 /status 的 reason 字段。
	return code + " " + oneLine(msg, 120)
}

func writeOpenAIError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": msg,
			"type":    "api_error",
			"code":    code,
		},
	})
}

// writeOpenAIErrorHint 同 writeOpenAIError，另在 error 对象上附加
// error.gateway_hint（hint 为空串时不带字段——未覆盖形态不编造）。
// message 仍是上游原文透传（hint 只做并列补充，绝不替换/包装 message）。
func writeOpenAIErrorHint(w http.ResponseWriter, status int, code, msg, hint string) {
	if hint == "" {
		writeOpenAIError(w, status, code, msg)
		return
	}
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message":      msg,
			"type":         "api_error",
			"code":         code,
			"gateway_hint": hint,
		},
	})
}

// hasImagePart 报告聊天请求体是否携带多模态 image_url part（OpenAI 兼容形态
// messages[].content[] {type:"image_url"}）。畸形/其他形态一律 false（hint 侧
// 宁缺勿滥：判不出带图就不给「模型不支持图片」指向）。
func hasImagePart(body []byte) bool {
	var peek struct {
		Messages []struct {
			Content []struct {
				Type string `json:"type"`
			} `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &peek) != nil {
		return false
	}
	for _, m := range peek.Messages {
		for _, p := range m.Content {
			if p.Type == "image_url" {
				return true
			}
		}
	}
	return false
}

// hintContext 组装 chatCompletions 的 gateway_hint 判定上下文：请求裸模型名 +
// 是否带图 + 模型目录 supports_images 声明（目录未收录 → ModelInCatalog=false，
// 不做「不支持」判定，防查不到误判）。仅错误路径调用（成功请求零开销）。
//
// 目录查询只读既有缓存快照（cachedModelsSnapshot），**不触发上游拉取**：错误路径
// 加一次 FetchModels 网络调用既拖慢错误响应、又污染上游调用语义（错误风暴时放大
// 请求量——与 WAF IP fail-fast 的「不放大请求量」哲学相悖）。缓存冷（最近 1h 未
// 拉过）→ ModelInCatalog=false，11133 退中性 hint（宁缺勿滥，不编造能力事实）。
func (h *Handler) hintContext(bareModel string, hasImage bool) upstream.HintContext {
	ctx := upstream.HintContext{Model: bareModel, HasImage: hasImage}
	if bareModel == "" {
		return ctx
	}
	for _, mi := range cachedModelsSnapshot() {
		if mi.ID == bareModel {
			ctx.ModelInCatalog = true
			ctx.ModelSupportsImages = mi.SupportsImages
			return ctx
		}
	}
	return ctx
}

// cachedModelsSnapshot 只读模型目录缓存（TTL 内快照）；缓存冷/空 → nil。
// 不发起任何上游调用（与 fetchDynamicModels 的差异点，见 hintContext 注释）。
func cachedModelsSnapshot() []upstream.ModelInfo {
	dynamicModelsCache.RLock()
	defer dynamicModelsCache.RUnlock()
	if len(dynamicModelsCache.ids) == 0 || time.Since(dynamicModelsCache.fetched) >= dynamicModelsTTL {
		return nil
	}
	return dynamicModelsCache.ids
}

// hintOf 末端错误透传的统一 hint 入口：kind + 上游原文 + 请求上下文 →
// gateway_hint 文案（upstream.GatewayHint 单一事实来源）。uerr 为 nil 时回落
// body 原文判定（防御路径）。transport 层错误（lastErr 非 *upstream.Error 且
// 上游没回 body）→ 无 hint（不编造）。
func (h *Handler) hintOf(kind upstream.ErrKind, body, bareModel string, hasImage bool, uerr *upstream.Error) string {
	msg := body
	if uerr != nil && uerr.Msg != "" {
		msg = uerr.Msg
	}
	return upstream.GatewayHint(kind, msg, h.hintContext(bareModel, hasImage))
}
