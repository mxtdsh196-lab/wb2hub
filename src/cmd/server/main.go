// main.go workbuddy2api 入口：加载配置、构建 pool、起调度器与 HTTP 服务。
package main

import (
	"context"
	"flag"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"workbuddy2api/internal/alert"
	"workbuddy2api/internal/androiddns"
	"workbuddy2api/internal/androidtls"
	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/codearts"
	"workbuddy2api/internal/logring"
	"workbuddy2api/internal/pool"
	"workbuddy2api/internal/scheduler"
	"workbuddy2api/internal/server"
	"workbuddy2api/internal/session"
	"workbuddy2api/internal/upstream"
)

// modelJSONPath 由 state.json 路径推导 model.json 路径（同目录同名换缀）：
// 两者同为数据目录持久化物（Docker ./data volume），配套而非各自配置。
// state 路径为空（纯内存测试形态）→ 空 = 禁用 model.json 落盘（内存 + 种子仍可用）。
func modelJSONPath(stateFile string) string {
	if stateFile == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(stateFile), "model.json")
}

// serverVersion 面板展示的版本号（对齐 APK 的 versionName）。
//
// ★ 必须与 apk-src/build.sh、AndroidManifest.xml、build-all.sh 的 VERSION 同步 ★
// 曾经长期停在 "2.0.0"（2.0 → 2.31 一路没跟），于是「设置页显示 2.0.0、APK 是 2.31」
// 自相矛盾——排查版本相关问题时这会把人和 AI 一起带偏（"看的是不是同一个版本？"）。
// 改版本号时四处一起改：build-all.sh / apk-src/build.sh / AndroidManifest.xml / 这里。
const serverVersion = "3.87"

// logRingCap 日志环形缓冲容量：手机面板只需看最近日志，500 行足够定位问题，
// 同时保证常驻内存可控（每行几十字节，总量几十 KB）。
const logRingCap = 500

// logRing 进程级日志环。在 main 最前面装到 log 包的 MultiWriter 上，
// 后续所有 log.Printf 都会镜像一份供 /admin/logs 拉取。
var logRing = logring.NewRing(logRingCap)

// listenPortOf 从 listen 配置（":7863" / "127.0.0.1:7863"）解析端口；失败回 7863。
func listenPortOf(listen string) int {
	i := strings.LastIndex(listen, ":")
	if i < 0 {
		return 7863
	}
	n, err := strconv.Atoi(listen[i+1:])
	if err != nil || n <= 0 || n > 65535 {
		return 7863
	}
	return n
}

// watchClockJump每10秒打一次时间点；相邻间隔超过30秒说明这一轮心跳被推迟了。
//
// 为什么这是"被卡住"最好的取证方式：
// 进程被 App Freezer冻住时，**所有** goroutine（包括本 ticker、日志写入、HTTP处理）
// 一起停摆，冻结期间不可能写出任何日志；恢复后能看到的第一个现象就是时间大跳变。
// 所以这条 WARN既证明"卡过"，也给出了卡了多久（跳变秒数）。
//
// 日志进 logRing，面板「日志」页直接能看到，不需要连电脑。
func watchClockJump() {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	last := time.Now()
	for range tick.C {
		now := time.Now()
		gap := now.Sub(last)
		last = now
		if gap > 30*time.Second {
			log.Printf("WARN: [stall]时间跳变 %s ——心跳被推迟，进程期间可能被冻结/深度限流（打开面板即恢复）",
				gap.Round(time.Second))
		}
	}
}

func main() {
	//日志镜像：stderr保留（docker/终端可见），同时进环形缓冲供手机面板读取。
	//放在最前面，确保启动早期的日志（配置加载、账号载入）也能被面板看到。
	log.SetOutput(io.MultiWriter(os.Stderr, logRing))

	//内存上限（3.43）：手机端进程退后台时 RSS实测到过193MB，而系统 swap
	//已用11GB/16.7GB ——换页抖动会让后台请求"卡住不出字"。
	//
	// SetMemoryLimit是软上限：Go会把堆压到该值附近，宁可多跑几次 GC也不
	//让 RSS继续涨；SetGCPercent(40)让 GC更积极（默认100）。
	//128MB的依据：网关稳态 RSS实测23~39MB，1M上下文请求峰值约60~80MB，
	//留一倍余量即可；再低会变成 GC抖动，反而拖慢首字节。
	debug.SetGCPercent(40)
	debug.SetMemoryLimit(128 << 20)

	//卡住取证（3.44）：后台被冻结时，进程内所有 goroutine一起停摆，
	//恢复后 time.Since会出现一个大跳变。这里每10秒记一次时间，
	//相邻两次间隔 >30s就打一条 WARN（含跳变秒数）——这是**唯一**能在
	//被冻结后仍然留下的证据（frozen期间写不了任何日志）。
	//
	//为什么不用系统 API判断：ActivityManager.isProcessFreezable之类并不公开，
	//而且冻结/解冻可能不通知应用；时间跳变是跨 ROM都成立的信号。
	go watchClockJump()

	// Android 上必须在任何出站请求之前修好 DNS：纯 Go 解析器读不到 Android 的
	// netd 配置，会把查询发往不存在的 [::1]:53，导致登录/刷新/任务全线失败。
	// 非 Android（Docker/服务器）下本函数是空操作。
	androiddns.Install()

	cfgPath := flag.String("config", "config.json", "path to config json")
	flag.Parse()

	cfg, err := Load(*cfgPath)
	if err != nil {
		// 配置文件不存在时给一次机会用纯默认 + env
		if os.IsNotExist(err) {
			log.Printf("config %s not found, using defaults+env", *cfgPath)
			cfg, err = Load("")
		}
		if err != nil {
			log.Fatalf("load config: %v", err)
		}
	}

	// 出站代理（3.45）：配了就挂到 Transport 上；空则保持直连（零回归）。
	// 必须在 cfg 加载**之后**、任何出站请求之前设置。
	if p := strings.TrimSpace(cfg.Proxy); p != "" {
		androidtls.SetProxy(p)
		log.Printf("出站代理已启用: %s（Clash/mihomo 混合端口）", androidtls.ProxyAddr())
	}

	auths, err := auth.LoadDir(cfg.AuthDir)
	if err != nil {
		log.Fatalf("load auths: %v", err)
	}
	log.Printf("loaded %d account(s) from %s", len(auths), cfg.AuthDir)

	// global realm 路由开关（config global.enabled，缺省 true）：注入 auth 包全局闸。
	// Realm()/IsGlobal() 先过此闸——显式 false 时恒 cn（逃生门：纯 CN 锁定的第一道闸）。
	auth.SetGlobalEnabled(cfg.Global.Enabled)

	// codearts 域（WB2Hub 扩展）：auths 目录注入（凭据落盘路径）+ 凭据域管理器。
	// Realm()=="codearts" 的账号（workbuddy-codearts-*.json）由该管理器负责
	// AK/SK/SecurityToken 刷新与签名出站；nil = 域关闭。
	codearts.SetAuthDir(cfg.AuthDir)
	server.SetCodeartsManager(codearts.NewManager(nil))

	// model.json 本地缓存接线（context_length 四级查找链第 3 级）：数据目录与
	// state.json 同风格（Docker volume 持久化路径 ./data）。首次缺失/损坏自动回落
	// 仓库种子 embed；models.dev 按需拉取成功后原子写回。
	upstream.SetModelCatalogPath(modelJSONPath(cfg.StateFile))

	// 用量账本持久化（2.55）：与 state.json 同目录的 usage.json，跨重启保留每日
	// token 用量（仿 Operit 的 TokenUsageStatistics）。失败不影响启动。
	server.InitUsagePersistence(filepath.Join(filepath.Dir(cfg.StateFile), "usage.json"))
	// 多 API Key（2.67）：与 usage.json 同目录，随 state.json 一起迁移/备份。

	// redisstore 后端选择（三级降级，见 store.go）：Upstash → 本地文件 → Noop。
	// 手机端没有 Upstash，走的就是第二级——绑定落 binds.json，Operit 重启不丢。
	store, redisMode := selectStore(cfg)
	defer func() {
		// 文件后端在进程退出时把最后变更强制落盘（Close 语义与 Upstash 对齐）；
		// 与下方信号路径的 store.Close 幂等，重复调用安全。
		_ = store.Close()
	}()

	p := pool.New(cfg.StateFile)
	defer p.Close() // 进程退出前停后台落盘 goroutine + 最后补一次落盘（FIX-4:goroutine 泄漏）
	p.SetStore(store)
	p.RestoreFromSnapshot() // 择新恢复：Redis 快照比本地新才采用，否则本地优先
	p.SyncToDir(auths)      // 与 auths 目录对齐：新账号加入、已删除文件账号剔除（状态保留）

	// auths 目录热加载：新增凭证文件自动进池，免去「加完账号手动重启网关」。
	// 启动时的 SyncToDir 已建立基线，监听只在后续目录内容变化时触发（见 pool/watch.go）。
	stopWatch := p.StartAuthDirWatch(cfg.AuthDir)
	defer stopWatch()

	// 熔断器 + 在途上限 + 三因子加权调优（从 config 注入，非正值回退默认）。
	p.SetBreaker(cfg.Pool.BreakerThreshold, cfg.BreakerCooldownDur, cfg.BreakerCooldownMaxD)
	// 连败降权（issue #114）：ErrClient/传输层连败 N 次临时出池。
	p.SetDegrade(cfg.Pool.DegradeThreshold, cfg.DegradeCooldownDur, cfg.DegradeCooldownMaxD)
	p.SetMaxInFlight(cfg.Pool.MaxInFlight)
	p.SetMaxInFlightGlobal(cfg.Pool.MaxInFlightGlobal) // global 域在途分档（WAF 403 修复 P1-1，默认 2）
	p.SetSoftRateMax(cfg.SoftRateMaxDur)               // 软冷却指数退避封顶（soft_rate_max，默认 24h）
	p.SetWeights(cfg.Pool.IdleWeightPerHour, cfg.Pool.IdleWeightMax)
	//额度上限策略（3.27）：把 config的 quota段注入池子。空/非法值由
	// pool侧回落到缺省（fixed +200M +容差10M +采样5），不会起不来。
	p.SetQuotaPolicy(
		pool.QuotaMode(cfg.Quota.Mode),
		cfg.Quota.Base, cfg.Quota.Tolerance, cfg.Quota.Manual, cfg.Quota.Samples,
	)
	p.SetCostExploreInterval(cfg.CostExploreIntervalDur) // costTier 探索窗口（issue #136，默认 30m；0 关停）

	// 会话粘性路由（可配关闭）。
	var sessRouter *session.Router
	if cfg.SessionSticky.Enabled {
		sessRouter = session.New(session.Config{
			TTL:        cfg.SessionTTL,
			GCInterval: cfg.SessionGCInterval,
			Store:      store,
			Available:  p.AvailableUIDs,
			// 按模型的可用性口径：绑定号在当前模型被 6004 限额时重分配，
			// 而不是被钉在这个号上反复失败。
			// realm 感知闭包：带前缀模型名按 realm 过滤可用账号（跨 realm 不泄漏，
			// 见 wiring.go）；裸名走 cn（现状零回归）。
			AvailableForModel: realmAwareAvailableForModel(p),
		})
		sessRouter.LoadFromStore() // 启动时从 Redis 恢复粘性（读操作仅此处）
		sessRouter.StartGC()
		defer sessRouter.StopGC()
	}
	sessCount := func() int {
		if sessRouter != nil {
			return sessRouter.Count()
		}
		return 0
	}
	// 粘性绑定明细与累计计数（2.20）：nil 时 handler 不输出对应键（零回归）。
	var sessBindings func() []session.BindView
	var sessStats func() session.Stats
	if sessRouter != nil {
		sessBindings = sessRouter.Bindings
		sessStats = sessRouter.Stats
	}

	up := upstream.New()
	// 短 RPC 总时长上限（refresh/checkin/balance/FetchModels），语义不变。
	up.HTTP.Timeout = time.Duration(cfg.Upstream.TimeoutSeconds) * time.Second
	// 聊天 SSE 首字节前（响应头）上限：cfg 已 normalize（缺省回落 timeout_seconds）。
	up.HeaderTimeout = time.Duration(cfg.Upstream.HeaderTimeoutSeconds) * time.Second
	if tr, ok := up.ChatHTTP.Transport.(*http.Transport); ok {
		tr.ResponseHeaderTimeout = up.HeaderTimeout
	}
	// 聊天 SSE 流中空闲上限（S3 空闲监控读取）。
	up.IdleTimeout = time.Duration(cfg.Upstream.IdleTimeoutSeconds) * time.Second
	up.SanitizeFingerprints = cfg.Features.SanitizeBlacklistFingerprints
	// 出站 UA（A 段）：非空才做显式覆盖，空 = 默认 WorkBuddy 三段式
	// `WorkBuddy/<client_version> WorkBuddy/<client_version> CLI/<cli_version>`。
	up.UserAgent = cfg.Upstream.UserAgent
	// 版本段（upstream.client_version / cli_version）：空 = 各走内置默认。
	up.ClientVersion = cfg.Upstream.ClientVersion
	// A/B 实测开关：参见 config.Upstream.OmitCodeBuddyRequest 注释。
	up.OmitCodeBuddyRequest = cfg.Upstream.OmitCodeBuddyRequest
	// 启动即打一行，让「配置是否真的到了 Client」有独立证据可查。
	// 没有这个，A/B 只能靠上游响应反推，而 A 组和 B 组都可能返回 200。
	log.Printf("[upstream] omit_codebuddy_request=%v（A/B 开关，true=不发 X-CodeBuddy-Request）",
		up.OmitCodeBuddyRequest)

	up.CliVersion = cfg.Upstream.CliVersion
	// 设备风控头（X-Device-Token）全局兜底 + 文件读取路径；空 = 不注入。
	up.DeviceToken = cfg.Upstream.DeviceToken
	up.DeviceTokenFile = cfg.Upstream.DeviceTokenFile
	// 用量归属头（X-Product/X-IDE-*）+ 客户端 IP 透传开关（见 ChatHeaders / handler）。
	up.ClientName = cfg.Upstream.ClientName
	up.PassthroughIP = cfg.Upstream.PassthroughIP
	// global realm 双域路由（config global 段）：base 空回落内置默认 https://www.workbuddy.ai；
	// GlobalEnabled 与 auth 包开关一致（双保险第二道闸在 upstream.globalOn）。
	up.ChatBaseGlobal = cfg.Global.ChatBase
	up.BillingBaseGlobal = cfg.Global.BillingBase
	up.GlobalEnabled = cfg.Global.Enabled

	sch := scheduler.New(scheduler.Config{
		Pool:                p,
		Upstream:            up,
		CheckinHours:        cfg.Schedule.CheckinHours,
		TravelHours:         cfg.Schedule.TravelHours,
		ActivityHours:       cfg.Schedule.ActivityHours,
		KeepaliveHours:      cfg.Schedule.KeepaliveHours,
		SchoolHours:         cfg.Schedule.SchoolHours,
		CatHours:            cfg.Schedule.CatHours,
		ActivityReportCount: cfg.Schedule.ActivityReportCount,
		ExpiringSoonWindow:  cfg.ExpiringSoonDur, // 快过期积分优先消耗（issue:积分过期）
		CheckinDisabled:     !cfg.Schedule.CheckinEnabled,
		TravelDisabled:      !cfg.Schedule.TravelEnabled,
		ActivityDisabled:    !cfg.Schedule.ActivityEnabled,
		KeepaliveDisabled:   !cfg.Schedule.KeepaliveEnabled,
		SchoolDisabled:      !cfg.Schedule.SchoolEnabled,
		CatDisabled:         !cfg.Schedule.CatEnabled,
		// 任务台账 + 当日失败重试（2.28 从上游移植）。
		// LedgerFile 空 = 台账仅内存（重启即失）；RetryDelayMinutes 0 = 关闭重试。
		// 两者都由 config 的 schedule.* 决定，缺省保持"不落盘、不重试"。
		LedgerFile:        cfg.Schedule.LedgerFile,
		RetryDelayMinutes: cfg.Schedule.RetryDelayMinutes,
		RetryMaxPerDay:    cfg.Schedule.RetryMaxPerDay,
		// Trae 签到排程（2.31）：与 CN 签到分开的独立时点（缺省 8 点）。
		// TraeCheckin 注入真正的执行器 —— scheduler 不依赖 internal/trae，
		// 由 server.TraeCheckinAll 承接（它同时依赖 pool 与 trae 契约层）。
		TraeCheckinHours:    cfg.Schedule.TraeCheckinHours,
		TraeCheckinDisabled: !cfg.Schedule.TraeCheckinEnabled,
		TraeCheckin: func(ctx context.Context) (int, int, int, int) {
			return server.TraeCheckinAll(ctx, p)
		},
		// TraeCheckinOne 让主「签到」动作（手动按钮 + 定时 checkin）一并覆盖 trae 账号，
		// 结果并入同一份逐账号回执（此前 trae 被记 "non-workbuddy realm" 跳过）。
		TraeCheckinOne: func(ctx context.Context, a *auth.Auth) scheduler.CheckinOutcome {
			return server.TraeCheckinOne(ctx, p, a)
		},
		// Qoder 签到排程（WB2Hub 扩展）：独立时点（缺省 10 点）。
		// QoderCheckin 注入真正的执行器 —— scheduler 不依赖 internal/qoder，
		// 由 server.QoderCheckinAll 承接。
		QoderCheckinHours:    cfg.Schedule.QoderCheckinHours,
		QoderCheckinDisabled: !cfg.Schedule.QoderCheckinEnabled,
		QoderCheckin: func(ctx context.Context) (int, int, int, int) {
			return server.QoderCheckinAll(ctx, p)
		},
		// QoderCheckinOne让主「签到」动作一并覆盖 qoder账号。
		QoderCheckinOne: func(ctx context.Context, a *auth.Auth) scheduler.CheckinOutcome {
			return server.QoderCheckinOne(ctx, p, a)
		},
		// MinimaxCheckinOne让主「签到」动作一并覆盖 minimax账号。
		//
		// ★不另开排程小时：MiniMax的签到窗口是按自然日刷新，主签到
		// （CheckinHours）已经覆盖；多一个时点只会让"到底哪天签的"更难对账。
		MinimaxCheckinOne: func(ctx context.Context, a *auth.Auth) scheduler.CheckinOutcome {
			return server.MinimaxCheckinOne(ctx, p, a)
		},
		// MonkeycodeCheckinOne：本域是「签到发积分」模式（+100 积分/天 ≈ 50 万 token），
		// 不接进来这个域的每日额度实际是 0。
		MonkeycodeCheckinOne: func(ctx context.Context, a *auth.Auth) scheduler.CheckinOutcome {
			return server.MonkeycodeCheckinOne(ctx, p, a)
		},
		// XiaohuanxiongCheckinOne：小浣熊是**积分制**（对话按 token 扣分），
		// 不签到就没有积分 → 这个域等于不可用。签到链见 xiaohuanxiong.CheckinAll
		// （每日 300 积分 + 桌面/移动双首登奖励）。
		XiaohuanxiongCheckinOne: func(ctx context.Context, a *auth.Auth) scheduler.CheckinOutcome {
			return server.XiaohuanxiongCheckinOne(ctx, p, a)
		},
		// LobsteraiCheckinOne：三步链（slot → context → check_in）。
		// 它的签到是「活动驱动」的，不走 WorkBuddy 那条 daily-checkin。
		LobsteraiCheckinOne: func(ctx context.Context, a *auth.Auth) scheduler.CheckinOutcome {
			return server.LobsteraiCheckinOne(ctx, p, a)
		},
	})
	switch {
	case !cfg.Schedule.TraeCheckinEnabled:
		log.Printf("Trae 签到已禁用（schedule.trae_checkin_enabled=false）")
	default:
		log.Printf("Trae 签到已启用：%v 点（Trae 上游 status→claim→积分）", cfg.Schedule.TraeCheckinHours)
	}
	switch {
	case !cfg.Schedule.QoderCheckinEnabled:
		log.Printf("Qoder 签到已禁用（schedule.qoder_checkin_enabled=false）")
	default:
		log.Printf("Qoder 签到已启用：%v 点（Qoder 上游 campaigns→claim→积分）", cfg.Schedule.QoderCheckinHours)
	}
	switch {
	case !cfg.Schedule.CheckinEnabled:
		log.Printf("签到已禁用（schedule.checkin_enabled=false）")
	default:
		log.Printf("签到已启用：%v 点（签到 + 余额查询解冻）", cfg.Schedule.CheckinHours)
	}
	switch {
	case !cfg.Schedule.TravelEnabled:
		log.Printf("猫猫旅行已禁用（schedule.travel_enabled=false）")
	default:
		log.Printf("猫猫旅行已启用：%v 点（独立排程：领养 / 派出 / 领奖）", cfg.Schedule.TravelHours)
	}
	switch {
	case !cfg.Schedule.ActivityEnabled:
		log.Printf("活跃上报已禁用（schedule.activity_enabled=false）")
	default:
		log.Printf("活跃上报已启用：%v 点（每号 %d 条，点亮连登 + 补满领猫对话门槛）", cfg.Schedule.ActivityHours, cfg.Schedule.ActivityReportCount)
	}
	if !cfg.Schedule.KeepaliveEnabled {
		log.Printf("token 保活已禁用（schedule.keepalive_enabled=false）")
	} else {
		log.Printf("token 保活已启用：%v 点", cfg.Schedule.KeepaliveHours)
	}

	// openai-compat 实例校验（3.73）。
	//
	// 放在启动阶段而不是第一个请求：配置写错（name 含大写、base_url 缺协议、
	// 与内置域撞名）会让整个实例**静默不工作**，用户只会看到「模型广场里没有
	// 我配的那个前缀」，而没有任何运行时信号指向配置。启动即退出 + 明确原因
	// 是唯一不会让人白排查的做法。
	if cfg.OpenAICompat.Enabled {
		if err := server.ValidateOpenAICompat(cfg.OpenAICompat.Instances); err != nil {
			log.Fatalf("openai_compat 配置无效：%v", err)
		}
		for _, in := range cfg.OpenAICompat.Instances {
			// 脱敏：只说名字与端点，不打 key（key 在账号凭据里，不在配置里）。
			log.Printf("openai-compat 实例已启用：%s → %s", in.Name, in.BaseURL)
		}
	} else if len(cfg.OpenAICompat.Instances) > 0 {
		// 配了实例但总开关关着：这是最容易让人误判「我明明配了为什么不生效」
		// 的形态，必须显式提示。
		log.Printf("WARN: openai_compat.enabled=false，%d 个实例配置被忽略（要启用请设 true）",
			len(cfg.OpenAICompat.Instances))
	}
	if !cfg.Schedule.SchoolEnabled {
		log.Printf("开学季任务已禁用（schedule.school_enabled=false）")
	} else {
		log.Printf("开学季任务已启用：%v 点（school_open_day_2026.py ALL --run --yes）", cfg.Schedule.SchoolHours)
	}
	if !cfg.Schedule.CatEnabled {
		log.Printf("夜猫子任务已禁用（schedule.cat_enabled=false）")
	} else {
		log.Printf("夜猫子任务已启用：%v 点（task_runner.py ALL --yes --only black_cat）", cfg.Schedule.CatHours)
	}

	h := server.NewHandler(server.Config{
		Pool:           p,
		Upstream:       up,
		APIKey:         cfg.APIKey,
		Session:        sessRouter,
		StickyCount:    sessCount,
		StickyBindings: sessBindings,
		StickyStats:    sessStats,
		// 任务台账只读视图（2.28 移植）：供 /status 的 task_ledger 段与
		// /metrics 的 wb2api_task_* 一族。*scheduler.Scheduler 结构上即满足
		// server.TaskLedgerReader（Runs + RetryStates），无需适配器。
		TaskLedger:    sch,
		RedisMode:     redisMode,
		SoftCooldown:  cfg.SoftRateDur,
		PromptMode:    cfg.Prompt.Mode,
		PromptText:    cfg.PromptText,
		ReinforceText: cfg.ReinforceText,
		PromptFile:    cfg.Prompt.File,
		// global realm 开关（handler 侧第三道闸：modelList 据此决定是否列 global 名单）。
		GlobalEnabled: cfg.Global.Enabled,
		// trae realm 开关（同风格：modelList 据此决定是否列 trae: 名单）。
		TraeEnabled: cfg.Trae.Enabled,
		// qoder realm开关（同风格：modelList据此决定是否列 qoder:名单）。
		QoderEnabled: cfg.Qoder.Enabled,
		// minimax realm开关（同风格：modelList据此决定是否列 minimax:名单）。
		MinimaxEnabled: cfg.Minimax.Enabled,
		// monkeycode realm开关（同风格：modelList据此决定是否列 monkeycode:名单）。
		MonkeycodeEnabled: cfg.Monkeycode.Enabled,
		// openai-compat 实例列表（3.73）。空 = 该能力未启用。
		//
		// 这里不做校验（校验在 ocValidateInstances，启动时单独调一次并
		// 决定是 fatal 还是 warn）—— 把校验塞进结构体初始化会让错误
		// 只能以 panic 形式出现，而配置写错应该是「打印清楚原因后退出」。
		OpenAICompat: cfg.OpenAICompat.Instances,
		// Images：/v1/images/* 反代到 chatgpt2api（ChatGPT 网页版 → OpenAI 图片接口）。
		Images: server.ImagesConfig{
			Enabled:  cfg.Images.Enabled,
			Upstream: cfg.Images.Upstream,
			APIKey:   cfg.Images.APIKey,
			AppKey:   cfg.Images.AppKey,
		},
		// 模型轮转（2.31；2.63 起含跨域聚合）：虚拟模型名 → 候选间按策略选取。
		// 候选可任意跨域；strategy=health 时按域健康度做跨域故障转移。
		Rotate: server.RotateConfig{
			Enabled:  cfg.Rotate.Enabled,
			Name:     cfg.Rotate.Name,
			Models:   cfg.Rotate.Models,
			Strategy: cfg.Rotate.Strategy,
		},
		// 跨域聚合（2.63）：虚拟模型名 → 多域候选按健康度选域。
		// 模型降级链（2.67）：主模型无可用账号时切备选。
		Fallback: server.FallbackConfig{
			Enabled: cfg.Fallback.Enabled,
			Chains:  cfg.Fallback.Chains,
		},
		// 运维管理端点开关（config admin.enabled，默认 false）。
		AdminEnabled: cfg.Admin.Enabled,

		// ── 手机面板（WB2Hub）──────────────────────────────────────────
		// Scheduler：一键运维入口（签到/旅行/活跃/保活/开学季/夜猫子）。
		Scheduler: sch,
		// LogRing：/admin/logs 数据源（main 开头的 MultiWriter 已把 log 包接进来）。
		LogRing: logRing,
		// ConfigPath / AuthDir：配置写回与登录凭证落盘路径。
		ConfigPath: *cfgPath,
		AuthDir:    cfg.AuthDir,
		// Version / Started：面板展示版本与运行时长。
		Version: serverVersion,
		Started: time.Now(),
		// Listen / StateFile / StickyEnabled：面板配置页的只读回显。
		Listen:        cfg.Listen,
		StateFile:     cfg.StateFile,
		StickyEnabled: cfg.SessionSticky.Enabled,
		// SharePort：局域网分享 URL 的端口（与监听端口同源）。
		SharePort: listenPortOf(cfg.Listen),
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go sch.Run(ctx)

	// 可用性阈值告警（config alerting.enabled，默认关闭；2.28 从上游移植）：
	// 独立 ticker 评估只读健康快照，越界时 POST 到运维自备 webhook。
	// 与请求路径完全隔离，且**从不调用上游**（webhook 是运维自有端点）。
	alertMon := alert.New(alert.Config{
		Enabled:          cfg.Alerting.Enabled,
		WebhookURL:       cfg.Alerting.WebhookURL,
		Secret:           cfg.Alerting.Secret,
		Interval:         time.Duration(cfg.Alerting.IntervalSeconds) * time.Second,
		Timeout:          time.Duration(cfg.Alerting.TimeoutSeconds) * time.Second,
		StartupGrace:     time.Duration(cfg.Alerting.StartupGraceSeconds) * time.Second,
		MinHealthyCN:     cfg.Alerting.MinHealthyCN,
		MinHealthyGlobal: cfg.Alerting.MinHealthyGlobal,
		RecoverHealthy:   cfg.Alerting.RecoverHealthy,
		BreakerThreshold: cfg.Alerting.BreakerThreshold,
		ForTicks:         cfg.Alerting.ForTicks,
		ClearTicks:       cfg.Alerting.ClearTicks,
		SendResolve:      cfg.Alerting.SendResolve,
	}, alertSource{pool: p, h: h})
	go alertMon.Run(ctx)
	defer alertMon.Stop()
	if !cfg.Alerting.Enabled {
		log.Printf("可用性告警已禁用（alerting.enabled=false）")
	} else {
		log.Printf("可用性告警已启用：每 %ds 评估，健康阈值 cn=%d / global=%d（0=关闭该规则），熔断阈值=%d（0=关闭）",
			cfg.Alerting.IntervalSeconds, cfg.Alerting.MinHealthyCN,
			cfg.Alerting.MinHealthyGlobal, cfg.Alerting.BreakerThreshold)
	}

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           h,
		ReadHeaderTimeout: 30 * time.Second,
		// ReadTimeout 覆盖整个请求读取（含 body）：防慢速 body 拖死连接。
		// max_body_mb 已移除（请求体无上限，交由上游自然响应），超大 body 成为
		// 唯一的自然约束：60s 内传不完会得到连接错误（read timeout）而非 413。
		ReadTimeout: 60 * time.Second,
		// IdleTimeout keep-alive 空闲连接回收：配合 ctx 传播（FIX-2）防连接泄漏堆积。
		// 注意：SSE 流式响应期间连接非空闲，不受此项掐断；不设全局 WriteTimeout
		// （长流式生成合法时长可达数分钟，全局 WriteTimeout 会误杀在途 SSE）。
		IdleTimeout: 120 * time.Second,
	}
	go func() {
		<-ctx.Done()
		p.Flush() // 信号触发：先落盘再做优雅停机
		// Flush 已把最后一笔状态快照提交给 Redis（fire-and-forget）；store.Close
		// 等 Upstash 在途/排队写排空再关连接——最后一笔镜像必须写完才退出（发现 4）。
		// Noop 的 Close 是空操作；单写上限 5s × 上限 8，Close 内部另有超时兜底。
		if cErr := store.Close(); cErr != nil {
			log.Printf("WARN: [server] redisstore close: %v", cErr)
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	if cfg.Global.Enabled {
		log.Printf("global realm 已启用（chat_base=%q billing_base=%q，空=默认 workbuddy.ai）",
			cfg.Global.ChatBase, cfg.Global.BillingBase)
	} else {
		log.Printf("global realm 已禁用（config global.enabled=false，纯 CN）")
	}
	log.Printf("workbuddy2api listening on %s (api_key=%v)", cfg.Listen, cfg.APIKey != "")
	// ★ 3.59：模型清单预热。冷启动首次 /v1/models 要同步打上游拉 cn/global
	// 清单（实测 3.01s / 2.57s，热态 13ms），模型广场首次进入会明显卡。
	// 这里后台先拉一遍，用户点进模型页就命中缓存。
	//
	// 延迟 5秒：等监听稳定 + 各域探针跑起来（此时账号池已加载完，
	// 早于此预热可能因网络未就绪而进 5 分钟负缓存，反而更慢）。
	go func() {
		select {
		case <-time.After(5 * time.Second):
			h.WarmModels()
		case <-ctx.Done():
			return // 期间收到停机信号：不预热
		}
	}()
	// ★ 2.84：排障横幅。放在 listen 之后 —— 此时监听已成功，
	// 打出来的地址一定是真的能用（而不是"配置里写了但没绑上"）。
	server.StartupBanner(cfg.Listen, cfg.APIKey != "", cfg.APIKey)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("http: %v", err)
	}
	log.Printf("bye")
}
