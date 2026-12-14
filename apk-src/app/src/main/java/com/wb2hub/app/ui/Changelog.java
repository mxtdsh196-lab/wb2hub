// Changelog.java —更新日志数据源（3.13）。
//
// ──为什么要单开一个类而不是写死在 UI里 ────────────────────────────────
//
//更新日志是**唯一需要长期维护的面板内容**：每次发版都要加一条。如果散在
// UI代码里，改一次要碰布局、容易顺手改坏别的东西。这里只放数据，
// View侧完全通用（ChangelogCard渲染单条、ChangelogPage渲染全量与索引）。
//
// ──行内标记（只有两种，不要加第三种）────────────────────────────────
//
// **加粗** →强调色（用于"根因"这类关键词）
// `代码` →等宽（错误码、字段名、方法名）
//
//不引 markdown库：这个文件由我们自己维护，两种标记够用；上解析器会给
// APK加几十 KB，不划算。
//
// ──维护纪律 ────────────────────────────────────────────────────────────
//
//1. **最新的放最上面**（用户打开要看新的）。
//2.一条只写一件事，先说现象/结果，再说原因。别写成 commit message。
//3.修 bug的条目要点出**根因**，不只写"修复了 X" ——这条日志的实际读者
//是下次排查问题的自己（和接手的人），根因比结论值钱。
//4.只写用户能观察到的变化；纯内部重构除非影响行为，否则不写。
//5.日期用发布当天（YYYY-MM-DD）。同一天多版正常，按版本号降序即可。
package com.wb2hub.app.ui;

import java.util.ArrayList;
import java.util.List;

public final class Changelog {

 private Changelog() {}

 /** RECENT_COUNT介绍页展示的最近版本数（其余走历史页）。
 *
 *★3.32：5 →8。原来5版里只有最新一版展开，其余折叠成一行标题，
 *而排查时最常回看的恰恰是**最近三四个版本**的根因（比如「UA为什么改」
 *「那个头到底要不要发」），5条窗口太窄，一有新版本旧的就被挤出去了。
 *折叠行本身只占一行高度，多3版几乎不增加视觉重量。
 */
 public static final int RECENT_COUNT =8;

 /** Entry是一条更新（版本下的一个要点）。 */
 public static final class Entry {
 /**条目正文（含 **粗体** / `代码`行内标记）。 */
 public final String text;
 /**可选标签（修复/新增/优化/安全），null表示不显示。 */
 public final String tag;

 Entry(String text, String tag) {
 this.text = text;
 this.tag = tag;
 }
 }

 /** Version是一段版本日志。 */
 public static final class Version {
 public final String name; // "3.13"
 public final String date; // "2026-10-25"
 /**一句话概述（折叠时也显示，让人不展开就知道这版干了什么）。 */
 public final String summary;
 public final List<Entry> entries;

 Version(String name, String date, String summary, List<Entry> entries) {
 this.name = name;
 this.date = date;
 this.summary = summary;
 this.entries = entries;
 }
 }

 // ──数据（新的在最前）────────────────────────────────────────────────

 private static final List<Version> versions = new ArrayList<>();

 static {
// ══3.89 ════════════════════════════════════════════════════════
	versions.add(new Version("3.89", "2026-12-14",
		"minimax 工具调用实测：短对话可穿透；修长对话稀释与模型权限显示",
		list(
			new Entry("**实测结论：minimax 工具调用本来就能穿透**。带 `tools` 请求 `minimax:MiniMax-M3.1-Flash`，上游正确返回 `finish_reason=tool_calls` + `tool_calls:[{name:get_weather, arguments:{\"city\":\"北京\"}}]`。", "新增"),
			new Entry("**之前测试报 50110 insufficient balance 不是工具问题，是选错模型**：从 `get_membership_info` 的 `model_display` 实测，`MiniMax-M4` / `DeepSeek-Flash` 的 `access_state=\"upgrade\"`（需订阅），`MiniMax-M3` / `MiniMax-M3.1-Flash` 才是 `available`。账号明明有 10489 积分却报余额不足，就是模型没权限，极误导。", "修复"),
			new Entry("**`/v1/models` 新增 `access_state` / `model_available`**：选模型前就能看出哪些要订阅，不再靠 503 猜。`FetchBalance` 解析 `model_display`，去掉 `minimax/` 前缀按 model_id 存表。", "新增"),
			new Entry("**修 minimax 的 credits 不写回池**：余额一直只写面板缓存 `minimaxBalanceStore`，从不调 `Pool.SetCredits`，导致账号卡片恒显示 0、选号权重用不上真实余额。现在模型探测时顺带拉余额并写回池。", "修复"),
			new Entry("**长对话工具防稀释**：工具提示原来只在 prompt 最前面出现一次，对话一长就被历史稀释（表现为「长对话调不出工具」）。新增 `minimax_tools_tail.go`，在 prompt **末尾**追加精简提醒（近因效应）+ 工具名清单，只放一份不放整段大提示，避免 token 浪费。3 条单测覆盖。", "新增")
		)));

	// ══3.88 ════════════════════════════════════════════════════════
	versions.add(new Version("3.88", "2026-12-13",
		"修小浣熊签到：用错接口——setting_info只读状态，真入口是 desktop grant",
		list(
			new Entry("**小浣熊签到之前根本没在发分** ——`Checkin()`调的是 `GET /office/v3/setting_info`，而那只是个**只读**的状态接口（返回 `daily_point_claim.status=claimable/claimed`），调了不会发积分。所以面板一直写「签到已触发（上游未明确回报积分）」，余额一动不动。", "修复"),
			new Entry("**从官方客户端 app.asar里挖到真入口**：`grantDesktopLoginPoints` → `POST /api/web/desktop/v1/login/points/grant`，headers必须带 `X-Client-Platform` + `X-Client-Version: v1.0.38`（**version必须带 v前缀**，客户端做了 `t.startsWith(\"v\")?t:\\`v${t}\\``归一）。返回 `{granted, popup:{points, display_name}}`。", null),
			new Entry("**官方规则原文（i18n）**：「每日积分每天00:00发放，默认当日24:00清零，**当天登录后有效期延长至7天**」——不是手动领，是每天自动发，调这个接口(=登录)才延期。", null),
			new Entry("**`Checkin()`重写**：先读余额 → POST grant →解析 granted/popup.points →读 setting_info拿 status（只做 UI展示）→再读余额做差值交叉校验。`CheckinAll`里那段重复的 `DesktopGrant`删除（同一个端点，第二次必然 granted:false，会把 Detail写成「已领过」误导用户）。", "修复")
		)));

	// ══3.87 ════════════════════════════════════════════════════════
	versions.add(new Version("3.87", "2026-12-13",
		"修 3.78 的 24h 冷却改造静默失效：两处默认值分叉",
		list(
			new Entry("**3.78 把软冷却封顶从 2h 改成 24h，但只改了一半** —— `internal/pool` 的 `defaultSoftRateMax` 常量改成了 24h，而 `cmd/server/config.go` 里 `Default()` 的字面量默认值还是 `\"2h\"`。运行时 `SetSoftRateMax(cfg.SoftRateMaxDur)` 注入的是**配置那份**，所以实际生效一直是 2h，24h 改造从没生效过。", "修复"),
			new Entry("**后果不是报错，是悄悄变差**：这个值同时是「上游明示时长的截断帽」。上游说「明日 00:00 重置」，2h 帽会把它截成 2 小时，于是账号每 2 小时撞一次墙、反复失败，看起来像「号坏了」。", null),
			new Entry("**三处一起对齐到 24h**：`Default()` 的赋值、`normalize()` 的空值兜底、字段注释与 `main.go` 的注入注释。测试里的 3 处 `2h` 断言同步改为 `24h`。", "修复"),
			new Entry("**加了守卫测试防再犯**：新增 `cmd/server/softratemax_consistency_test.go`，把「config 默认值 == pool 常量」变成可强制的断言。导出 `pool.DefaultSoftRateMax()` 供比对。**反向验证过**：把配置改回 2h，测试立刻红并打印两处实际值。", "测试"),
			new Entry("**顺带回答「小浣熊 429 多久」**（代码口径）：`200108`（瞬时并发/频率）→ `KindRate`，起点 `soft_rate=600s`，连续命中指数翻倍，封顶 `soft_rate_max`（现 24h）；`200109`（非官方客户端/临时限制）→ `KindRateLong`，固定静默 2h。若上游 body 带「将在 XX 重置」或 `Retry-After` 头，则**优先按上游给的时间**冷却，不用基数。", null)
		)));

	// ══3.86 ════════════════════════════════════════════════════════
	versions.add(new Version("3.86", "2026-12-13",
		"小浣熊思考语义转译（对齐 WorkBuddy/Operit口径）；实测出平台限制",
		list(
			new Entry("**统一入站思考语义**：Operit/WorkBuddy用 `thinking:{type:\"enabled\"}` + `reasoning_effort`表达思考意图（见 `internal/upstream/thinking.go`）。新增 `internal/xiaohuanxiong/thinking.go`把这套意图转译成小浣熊的字段，用户不用为不同域记两套写法。", "新增"),
			new Entry("**转译只在「上游已声明」的范围内做**（硬红线）：①只在模型 `can_disable=true`时才改写请求；②档位值**只能**取自该模型的 `display_levels`（level_1/3/5），绝不发明 high/max这类上游没声明的值；③客户端没表态 →一字节不改。", null),
			new Entry("**踩过的坑写进注释**：向小浣熊发它没声明过的字段会被判「非官方客户端」，返回 `200109`并封号数小时且不可提前恢复（3.84那次事故）。所以转译是映射，不是试探。", null),
			new Entry("**实测结论（重要）**：小浣熊的思考开关**不通过 API请求参数生效**。对照实验：同样发 `thinking.enabled + reasoning_effort=high`，`sn-minimax-m4`（默认 level_1）返回2帧 `reasoning_content`；`sn-deepseek-v4-1-flash-1017`（默认 off）始终0帧。根因是 catalog里 `raccoon_thinking.managed = true` ——服务端管理的偏好，不是请求级开关。", null),
			new Entry("**所以对默认关的模型（deepseek-flash / qwen4-max / sensenova-lite），网关不假装能开**：转译照常发（安全、不报错），实际思考仍由上游默认决定。模型列表里 `thinking_default=off`才是给用户看的真相 ——「默认关」不是「不支持」。", null),
			new Entry("**响应侧无需转译**：小浣熊与 WorkBuddy都用 `reasoning_content`，且网关是原样透传（3.83），Operit能直接显示思考。", null),
			new Entry("**测试**：`internal/xiaohuanxiong`新增9条转译语义用例，覆盖「未表态不动」「effort→声明档位映射」「can_disable=false一律不动」「不编造 level」「非法 body原样返回」。", "测试")
		)));

	// ══3.85 ════════════════════════════════════════════════════════
	versions.add(new Version("3.85", "2026-12-13",
		"LobsterAI 不再需要电脑：用网易通行证自动换发网页版 session（可无限续期）",
		list(
			new Entry("**没有电脑也能接 LobsterAI 了** ——原先只认桌面客户端的 accessToken（存在 `lobsterai.sqlite` 的 `kv.auth_tokens` 里），没电脑就拿不到。现在支持网页版 cookie：`lobsterai_web_session`。实测它能调全部业务接口（`/api/user/profile-summary`、`/api/models/available`、`/api/proxy/v1/chat/completions` 全部 200）。", "新增"),
			new Entry("**顺带把续期解决了（这才是关键）** ——网页版 session 30 天过期，而 Bearer 的 `/api/auth/refresh` 要 refreshToken（网页版没有）。实测出真正的换发链：①`POST /api/urs/exchange`（带 `NTES_YD_SESS`）拿 DICT_* cookie；②`POST /api/auth/callback`（带全套 cookie，body `{\"source\":\"portal\",\"username\":\"<手机号>\"}`）→ 下发新 `lobsterai_web_session`（Max-Age 2592000）。**只要网易通行证还有效，就能无限续期**，用户只需提供一次。", "新增"),
			new Entry("**两条弯路记录**：①只带 `NTES_YD_SESS` 调 callback 会回「未获取到有道用户信息」，必须先跑 exchange 让它种下 `DICT_*`——这是「只带」与「带全套」两次对比测出来的；②`/api/auth/login` 是 404，`/api/auth/status` 才是探针。", null),
			new Entry("**导入端点新增两个入口**：`urs_cookie`（推荐，自动续期）与 `web_cookie`（现成 session，只能用 30 天）。`ensureLobCredential` 会在过期时自动用存的通行证换新，日志会打「网页版 session 已换发」。", "新增"),
			new Entry("**LobsterAI 的 deepseek-flash 默认开思考**（`thinkingConfig.defaultLevel=\"high\"`，`supportsThinking=true`），而小浣熊的同名模型默认 `off`。同一个模型、两个平台、默认档位相反 —— 之前「小浣熊没有思考」的困惑就来自这里。", null),
			new Entry("**`client.headers()` 支持 cookie 鉴权**：token 以 `ck:` 开头走 `Cookie` 头，否则走 `Authorization: Bearer`。用显式前缀而不是猜字符串形状，因为 web session 是 base64-ish，可能和 JWT 撞车。", "新增"),
			new Entry("**实测验证**：`go run ./cmd/lobprobe '<通行证>'` → `OK / session=Hh2zBR...gdro4Q / expires=2027-01-11 / verify=ACTIVE/198****1739`（换出来的新 session 反向调 `auth/status` 确认为 ACTIVE）。", "测试")
		)));

	// ══3.84 ════════════════════════════════════════════════════════
	versions.add(new Version("3.84", "2026-12-13",
		"思考能力可视化：透出默认思考档位；记录一次风控封号事故",
		list(
			new Entry("**「小浣熊的 deepseek-flash没有思考」** ——它有，只是**默认关着**。实测 `/llm/v2/model_catalog`：`sn-deepseek-v4-1-flash-1017`的 `raccoon_thinking`是 `supported=true` / `can_disable=true` / **`default_level=\"off\"`**；而 `minimax-m4` / `glm-5-3` / `kimi-k3-1-pro` / `sensenova-6-8-flash`都是 `default_level=\"level_1\"`（默认开）。`qwen4-max` / `sensenova-6-8-flash-lite`也默认关。", null),
			new Entry("**验证「开着的模型真的会思考」** ——同一账号直打上游，`sn-minimax-m4`返回了 `reasoning_content`（96字），`sn-deepseek-v4-1-flash-1017`是0字。所以上游的思考通道是通的，差别只在默认档位。", null),
			new Entry("**模型广场透出思考默认档位**：`/v1/models`新增 `thinking_default`（`level_1`/`level_3`/`level_5`/`off`）与 `thinking_can_disable`。静态兜底表也补齐了（原来 `Tools`字段在兜底表里是 false，导致探测失败时「工具」标签消失）。这样「默认关」不会再被误读成「不支持」。", "新增"),
			new Entry("**⚠️一次风控封号事故（重要教训）** ——为了找出开启思考的请求参数名，我试了十几种猜测（`thinking` / `enable_thinking` / `reasoning_effort` / `raccoon_thinking` / `model_params` / `reasoning`等，含 header形式）。上游返回：`{\"code\":200109,\"message\":\"检测到异常调用或非官方客户端访问，账号已临时限制使用，限制将在几小时后自动解除，期间不支持提前恢复\"}` —— **账号8394965被封禁数小时**。", "修复"),
			new Entry("**结论：不要在网关层猜/注入思考参数。**未知字段会被判成非官方客户端，代价是封号几小时，比「没有思考」严重得多。需要思考就用默认开的模型（minimax-m4 / glm-5-3 / kimi-k3-1-pro）。`200109`本来就已归到 `KindRateLong`（静默2h），所以网关不会去反复撞墙、把封禁拖长 ——这块既有实现是对的。", null),
			new Entry("**测试**：`internal/xiaohuanxiong`与 `internal/server`全绿（server用例连跑3轮共129s无失败）。", "测试")
		)));

	// ══3.83 ════════════════════════════════════════════════════════
	versions.add(new Version("3.83", "2026-12-12",
		"修工具调用被网关吃掉（tool_calls 原样透传）；SSE/缓存收敛成单一实现",
		list(
			new Entry("**小浣熊选模型后不返回工具调用** —— 上游**支持**，是网关吃的。实测：直接打上游 `/llm/v2/chat/completions` 带 `tools`，模型正确返回 `finish_reason=\"tool_calls\"` + `get_weather(city=\"北京\")`。但经过网关后客户端只看到空 content —— 因为流转写函数 `openAIDeltas` 只挑 `content`/`reasoning_content` 两个字段，把 `tool_calls` 帧整段丢掉了。", "修复"),
			new Entry("**改成 SSE 原样透传**：这两个域本来就是标准 OpenAI 协议，上游的帧就是客户端要的格式。现在逐行转发每个 `data:` 帧，网关只在旁边「偷看」usage 与 finish_reason 用于记账，不重建、不挑字段。顺带解决「未来上游加新字段被吃掉」这类问题。", "修复"),
			new Entry("**SSE 解析收敛成单一实现**：此前同一段 bufio.Scanner 逻辑散在三处（xiaohuanxiong.ReadSSE / lobsterai.ReadSSE+readSSEImpl / server.relayRawSSE）。现在统一到 `internal/sserelay`，各域只留类型别名转发。改 buffer 大小、心跳处理、DONE 语义只改一处。", null),
			new Entry("**积分缓存收敛成泛型底座**：四个域各有一份逐字相同的 `struct{mu, map}` + Store/Load。现在抽成 `pointsCache[T]`，各域保留自己的 entry 结构与 TTL 策略（「过期仍返回旧值」与「过期当无数据」是业务判断，底座不介入）。", null),
			new Entry("**LobsterAI 余额接口漏写缓存** —— 只调了 `SetCredits`，没调 `lobPointsStore`，导致卡片上 `signin_balance` 恒为空。与小浣熊余额接口是同一处遗漏，一并补上。", "修复"),
			new Entry("**模型元数据补齐**：模型广场现在透出 `supports_tools`（实测小浣熊工具能穿透，不再让用户以为它像 MiniMax 那样没有工具）、`billing_multiplier` / `billing_effective_multiplier`（实测 MiniMax-M4：标价 1、限时优惠 0.8）、`billing_status` / `billing_note` / `tags`。视觉能力改从 `tags` 里的 `vision` 判定（上游没有独立布尔字段）。", "新增"),
			new Entry("**关于\"不反复造轮子\"**：这一轮把 SSE 与积分缓存收掉了。`Model` 结构暂时**没有合并** —— 三个域的字段是不同上游的解析产物（monkeycode 有 `AccessLevel`/`InputPrice`，lobsterai 有 `Busy`），强行并集会丢语义；真正需要统一的是**输出层**，而输出层已经通过同名 `supports_tools`/`billing_*` 对齐了。", null),
			new Entry("**模型广场筛不出小浣熊/LobsterAI** —— `ModelsPage.renderFilters()` 里的域清单是硬编码数组，加域时又漏了。**这是同一份事实的第 9 处副本**（前八处见 internal/realm 注释）。现在补上两个域。", "修复"),
			new Entry("**「工具」能力筛选永远筛出 0 条** —— 前端读的字段名是 `supports_tool_call`，而后端发的是 `supports_tools`，一个不存在的字段。现在两个名字都认。这个 bug 之前被「工具没返回」掩盖着，看着像“真的没有支持工具的模型”。", "修复"),
			new Entry("**模型卡片不显示倍率** —— 后端已经发出 `billing_multiplier`(标价) 与 `billing_effective_multiplier`(优惠后)，但 `ModelFmt.rate()` 只认 `credit_rate`/`credits`，于是小浣熊/LobsterAI 的卡片**根本没有倍率行**。现在识别这两个字段，有优惠时显示「×0.8（原价×1·限时优惠）」——只给 0.8 的话用户看不出是“便宜了”。", "修复"),
			new Entry("**同一处 `supports_tool_call` 错字段有 4 份副本**：筛选判断、卡片标签、详情页「工具调用」行、详情页已显示字段排除表。全部改为两个名字都认。详情页的排除表也补上了 `billing_*` / `tags` / `xhx_source`，避免底部重复吐原始 JSON 键。", "修复"),
			new Entry("**非流式响应也丢了 tool_calls** —— 流式改成原样透传后，非流式仍走旧聚合路径（只抽文本）。实测 `finish_reason=stop` + 空 content。现在单独收集 tool_calls 帧并合并，且修正了分段合并逻辑（上游只有第一帧带 id/name，后续帧只有 arguments 片段 —— 早先按 id 做 key 会把一次调用拆成两条、arguments 被腰斩）。", "修复"),
			new Entry("**model_catalog 解析层级错误（静默 0 模型）** —— `c.call` 已经用 `envelope()` 剥掉了外层 `{code,message,data}`，但 `catalogWire` 还多包了一层 `Data`，于是永远解析出 0 个模型、静默退回静态兜底表。日志里只有一句「没解析出任何模型」。现在修正并加了 5 个解析回归测试（含“不许再包一层”的反证用例）。", "修复"),
			new Entry("**模型探测负缓存卡死新账号** —— 网关启动时池里没账号 → 探测失败（token 为空）→ 记 5 分钟负缓存 → 用户随后导入账号，模型列表仍是静态表，看起来像“新账号没生效”。现在余额读到成功时主动清一次负缓存，探测超时也从 3s 放宽到 8s（冷启动含 TLS 握手）。", "修复"),
			new Entry("**测试**：30 个包 0 FAIL（新增 xiaohuanxiong 解析测试包）。", "测试")
		)));

	// ══ 3.82 ════════════════════════════════════════════════════════
	versions.add(new Version("3.82", "2026-12-12",
		"修小浣熊余额读不到：owner_id 是数字不是字符串",
		list(
			new Entry("**签到成功了，但余额永远是 0** —— 上游 `/points/v1/balance` 的 `owner_id` 字段给的是**数字**（实测 `8394965`），而结构体声明成 `string`，导致整个 Balance 反序列化失败。症状特别迷惑：签到响应里 `ok:true` + `checkin_message:\"签到成功，+300 积分\"`，只有 `balance_error` 里藏着一行 JSON 解析错误，面板上看起来就是「余额 0」。", "修复"),
			new Entry("**改成 json.Number 容错**：上游哪天把 `owner_id` 改成字符串也照样能读。这类「上游给数字还是字符串」的不确定性在小浣熊的其它接口里也见过（`configRevision` 就是数字/字符串两态），所以后续新增字段一律优先用 `json.Number` 或 `any`，不要直接写 `string`。", null),
			new Entry("**实测确认的签到语义**：`GET /office/v3/setting_info` 调一次就发放 300 积分，`business_date_timestamp` 是「领取那天的零点」（东八区）。当天重复调不会重复加分，`status` 一直是 `claimed`。所以「签到」= 调这个接口，不需要登录客户端。", null)
		)));

	// ══ 3.81 ════════════════════════════════════════════════════════
	versions.add(new Version("3.81", "2026-12-12",
		"小浣熊/LobsterAI 单号签到 + 余额显示；答疑：签到与余额的口径",
		list(
			new Entry("**小浣熊签到不是「每天登录」** —— 是 `GET /office/v3/setting_info` 这个接口的**副作用**：服务端按 `business_date` 幂等发放 300 积分。调一次就是签到，重复调无害（已领时 `daily_point_claim.status` = `claimed`）。不需要打开网页、不需要点任何按钮。", null),
			new Entry("**余额是积分制，不是次数制**：对话按 token 扣积分。实测当前账号 6289 分，其中 `daily` 289（**会过期**）、`reward` 6000（不易过期）。所以面板把这三档分列显示 —— 只给总额等于藏起「有多少明天就作废」这个信息。", null),
			new Entry("**单号签到端点没接两个新域** —— `adminAccountCheckin` 里有 6 个域的分支（trae/qoder/minimax/monkeycode/…），但没有 `xiaohuanxiong`/`lobsterai`，于是它们落进「该域不支持单号签到」的拒绝分支。用户点签到只会看到一句拒绝，而账号其实是好的。**这是同一个「加域漏改」错误的第七处**。", "修复"),
			new Entry("**账号卡片的余额恒显示 0** —— `accountsWithSigninPoints` 按 realm 从缓存补 `signin_balance`，但没有这两个域的分支。现在补上：小浣熊给 `signin_balance` + `signin_daily` + `signin_reward` 三个数，LobsterAI 给 `signin_balance`。", "修复"),
			new Entry("**新增两个单号签到端点**（`xhxAccountCheckin` / `lobAccountCheckin`），响应字段与 minimax/monkeycode 对齐：`ok` / `claimed_today` / `checkin_message` / `signin_balance`。小浣熊额外给 `daily` / `reward` / `monthly`。", "新增"),
			new Entry("**缓存口径与既有域一致**：签到动作与余额刷新写缓存，面板读缓存（TTL 30 分钟）。用 `HasBalance` 位区分「从未读到」（显示「—」）与「真的是 0」（额度用完）—— 编一个 0 会被用户读成后者。", null),
			new Entry("**单号签到不碰首登奖励**：首登是账号生命周期里一次性的，由批量签到负责。单号点一次签到去翻首登状态没有意义，还会多两次上游往返。", null)
		)));

	// ══ 3.80 ════════════════════════════════════════════════════════
	versions.add(new Version("3.80", "2026-12-12",
		"结构性改造：域清单收敛成单一真源 + 守卫测试；修小浣熊 503",
		list(
			new Entry("**小浣熊导入成功但一调就 503 `no_healthy_account`** —— 根因是 `resolveModel` 的域白名单漏了 `xiaohuanxiong`/`lobsterai`：`xiaohuanxiong:sn-minimax-m4` 被解析成 `realm=\"cn\"` + `bare=\"xiaohuanxiong:sn-minimax-m4\"`，于是去 CN 池选号，永远选不到。而账号状态看起来完全健康，最难查。", "修复"),
			new Entry("**这不是单个 bug，是同一个错误第六次发生**：2.41（trae/qoder）、3.75（openai-compat）、3.77（healthz）、3.79（status/qoder 合并）、3.80（resolveModel）。每次都是「域清单被复制到多处，改一处忘另一处」。", null),
			new Entry("**新建 `internal/realm` 包作唯一真源**（零依赖）：`builtin` 一个 slice 定义所有内置域，`loginSettable` 定义登录白名单（与 builtin 有刻意的差集 —— codearts 不在其中）。`auth` / `server` / `scheduler` 六处全部改为引用它，加域只改这一个 slice。", "新增"),
			new Entry("**加三重守卫测试，让漏改变成 `go test` 立刻红**：`, realm` 自身形状（无重复/无空/核心域齐全/登录白名单是子集）；`server` 侧每个域都能被 `resolveModel`/`realmTotals`/`realmServableMap` 认到、`/healthz` 与 `/admin/overview` 键集必须一致；`scheduler` 侧每个域都有签到分派。", "测试"),
			new Entry("**签到分派加运行期兜底**：`CheckinAll` 在进入 WorkBuddy 主链前先问「这个域认识吗」，不认识就 skip + WARN。因为「漏加分派」的后果特别隐蔽 —— 新域账号会带着 refreshToken 落进 WorkBuddy 链、被 401 喂成连败后**慢慢被判死**，而不是报错。", "修复"),
			new Entry("**`TestWorkbuddyKindOnlyForCnGlobal` 锁住最危险的一条**：只有 cn/global 允许被标成走 WorkBuddy 主链。万一某域被误标，它的凭据会被真的打到 workbuddy 上游。", null),
			new Entry("**修了一处我自己的测试缺陷**：`TestModelEntriesPrefixConsistent` 原本调 `modelList()`，而那个函数依赖多个包级全局缓存（dynamicModelsCache / minimax / ocModels），全量跑时被其它用例污染 → 单独跑能过、一起跑就崩。改为直接构造 id 样本验纯函数关系。", null)
		)));

	// ══ 3.79 ════════════════════════════════════════════════════════
	versions.add(new Version("3.79", "2026-12-12",
		"修重复显示两张卡；账号页补两个平台药丸",
		list(
			new Entry("**顶部出现两份小浣熊 / LobsterAI** —— 一张中文名（「小浣熊」）、一张英文名（「xiaohuanxiong」）。根因是面板的「已知域」集合（`updateDynRealms` 里的 `known`）没同步加这两个域，于是它们既走了固定卡片、又被当成「未知域」补进动态行，**渲染两次**。", "修复"),
			new Entry("**账号页没有小浣熊 / LobsterAI 筛选药丸** —— 那 7 个药丸同样是硬编码。加了两个固定药丸（不依赖有没有账号，否则导入前看不到入口就无法确认域已接好）。", "修复"),
			new Entry("**`realm_totals` 的第四份副本**：`/admin/status` 里还有一份手抄的域清单（只有 9 个域）。面板首页读的是它，所以顶部卡片既看不到新域、也可能显示过时数字。现已统一走 `realmTotals()`。", "修复"),
			new Entry("**`isBuiltinRealm` 漏两个新域** —— 这个函数决定「哪些 realm 是内置域」。漏了会让 `realmLocked` 把 xiaohuanxiong/lobsterai 当成 openai-compat 的动态实例名处理，后果是账号在池里但域归属不稳定。", "修复"),
			new Entry("**Qoder 卡片显示「无可用」，但实际有国际版账号在跑** —— 卡片只读 `realm=\"qoder\"`，而 Qoder 有**两个区域**（`qoder` / `qoder-intl`）。只有国际版账号时前者恒 false，于是卡片误报「无可用」。而 MonkeyCode 同样是双区域却做了合并，两处口径不一致。现在 Qoder 卡片合并两个区域的 total/healthy/servable 统计。", "修复"),
			new Entry("**面板侧还有两处硬编码域清单**：`updateDynRealms` 的 `known` 集合（漏了就会重复渲染两张卡，这次就是）与平台药丸列表（漏了用户看不到筛选入口）。这两处仍要手工同步 —— 后续考虑让后端出 `/admin/realms` 接口，面板直接渲染，彻底消除这类漏改。", null),
			new Entry("**Screenshot 里的另一个现象**：Qoder 显示「无可用」但总览「冷却中 0」——两者不是同一套统计（总览的 `cooling` 是全池聚合，域卡片的 `healthy` 是逐域算的），所以看起来矛盾，实际各有口径。", null)
		)));

	// ══ 3.78 ════════════════════════════════════════════════════════
	versions.add(new Version("3.78", "2026-12-12",
		"修面板顶部看不到新域；冷却上限放宽到 24 小时",
		list(
			new Entry("**顶部域卡片看不到小浣熊 / LobsterAI** —— 根因是「域清单」被复制成了**三份**硬编码表：`realmTotals`、`/admin/overview` 的 `realm_servable`、`/healthz` 的 `realm_servable`。3.77 只改了两份，漏了 `/healthz` 那一份，于是面板顶部读不到这两个域。", "修复"),
			new Entry("**这不是第一次**：2.41 漏过 trae/qoder（两盏灯恒 0）、3.75 漏过 openai-compat（新渠道不显示）、3.77 漏过这次两个域。同一个缺陷形态重复三次。", null),
			new Entry("**改成单一真源**：新增 `allRealmNames()`，三处全部改为从它取。以后加域只改这一个 slice，不会再漏第四处。openai-compat 的动态实例也统一由 `realmServableMap()` 补齐。", "修复"),
			new Entry("**冷却上限 2 小时 → 24 小时**：此前 `retryAfterSanity`（上游明示时长的截断帽）和 `defaultSoftRateMax`（指数退避封顶）都是 2h。但上游确实存在 24 小时量级的冷却窗口（如「今日额度用尽，明日 00:00 重置」），2h 帽会把它截断，然后每隔 2 小时去撞一次墙。", "修复"),
			new Entry("**上限仍保留**：24h 而不是完全不限 —— 它防的是「抓错数字」（把 token 数、耗时毫秒当成等待时长）。24 小时足够覆盖真实场景，又不会把一个健康号锁一个月。", null),
			new Entry("**指数退避序列也一起放宽**：连续限流时从 600s 起翻倍，原先到 7200s 就停住，现在可以涨到 86400s（24h）才封顶。", null),
			new Entry("**测试**：更新 3 处把旧值写死的断言（默认封顶序列、`SetSoftRateMax(0)`、相对时长上限用例）；新增「24 小时必须放行」「30 小时必须拒绝」两个边界用例。全量 **28 个包 0 FAIL**。", "测试")
		)));

	// ══ 3.77 ════════════════════════════════════════════════════════
	versions.add(new Version("3.77", "2026-12-12",
		"新增商汤小浣熊 + LobsterAI 两个完整域；冷却时长改用上游实际值",
		list(
			new Entry("**新增「商汤小浣熊」域**（xiaohuanxiong.com）：11 个模型（MiniMax-M4 / SenseNova-6.8-Flash / GLM-5.3 / Kimi-K3.1-Pro / Qwen4-Max / DeepSeek-V4.1-Flash 等），标准 OpenAI 协议，**工具调用能穿透**（与 MiniMax 的 agent 黑盒相反）。", "新增"),
			new Entry("**新增「LobsterAI」域**（有道龙虾）：17 个模型，含 kimi-k3.1-pro / glm-5.3 / qwen3.8-max 等。", "新增"),
			new Entry("**两个域的能力对齐其它域**：独立凭据段、自动续期、模型探测+缓存+静态兜底、五类错误分级、每日签到、积分余额。小浣熊签到 = 每日 300 积分 + 桌面/移动双首登奖励；LobsterAI 签到 = 三步活动链（slot → context → check_in）。", null),
			new Entry("**账号导入入口**：账号页「＋ 添加账号」里新增两张平台卡。小浣熊只需贴一个 token（浏览器 Cookie 的 xhx_token）；LobsterAI 贴 token，另可填 4 个续期字段实现自动续期。两者都会**先验证再落盘**，坏号不会进池。", "新增"),
			new Entry("**冷却时长改用上游实际值**：此前只认「将在 X 重置」与「reset at X」两种绝对时刻，上游其它措辞（如「30 秒后重试」「try again in 45s」）全部落到有界退避（600s 起点、指数翻倍）——「上游说等 30 秒」被放大成十几分钟。现在补了相对时长解析，上限 2 小时防误吃数字。", "修复"),
			new Entry("**小浣熊的三个坑已内置**：①必须带 X-Client-Platform / X-Client-Version / X-Raccoon-Language 三个头，不带则模型白名单为空（任何模型都报 `param model unsupport`，看起来像名字拼错）；②HTTP 200 不等于成功，要再看业务信封的 code/biz_code；③签到是 GET 的副作用（`/office/v3/setting_info` 按天幂等），不是 POST。", null),
			new Entry("**LobsterAI 的三个坑已内置**：①UA 必须带动态版本号，固定 UA 会触发 40302 TEMP_RESTRICTED（「勿通过第三方反向代理」）；②必须带两个能力头（缺 kimi-k3-agentic-v1 少一个模型、缺 thinking-level-control-v1 关思考直接 500）；③续期要五个归因字段，缺一个就失败。", null),
			new Entry("**测试**：新增 4 个预置行为测试 + 9 个相对时长解析用例；修正 5 处「全量模型列表」断言（它们把全局列表当单域列表，新增域必然误报）。全量 **30 个包 0 FAIL**。", "测试")
		)));

	// ══3.76 ════════════════════════════════════════════════════════
 versions.add(new Version("3.76", "2026-12-11",
 "面板能看见 openai-compat域了；预置 LobsterAI",
 list(
 new Entry("**用户看到的问题**：面板「上游域」和账号页筛选里都**没有新渠道**。两个原因叠在一起 ——①配置里没有实例（后端根本没这个域）；②面板 UI把9个内置域**写死**了，即使配了也不显示。", "修复"),
 new Entry("**后端补动态域**：`realmTotals()`原来只列9个硬编码 realm，现在遍历 `openai_compat.instances`补上。不补的话，即使用户配好了实例、导入 Key、模型广场也能用，首页那盏域灯**依然不亮** ——与2.41修的「trae/qoder漏列导致两灯恒0」是同一缺陷形态。", "修复"),
 new Entry("**面板动态渲染（两处）**：账号页筛选药丸从 `/admin/accounts`返回的 `realm`字段里发现未知域就补一个（用集合去重，不重建整行以免闪动）；首页「上游域」卡片预留一行动态行，按 `realm_totals`里的未知域填，用内容签名去抖避免1.5s一次的重绘闪烁。", "修复"),
 new Entry("**新增 `Design.REALM_OPENAI_COMPAT()`**：第9个域色（0xFF8E24AA亮紫 /0xFFCE93D8暗紫）。所有 compat实例**共用这一个颜色** ——数量是配置决定的，每实例一色既不可能枚举也没必要区分，用户看标签文字即可。", null),
 new Entry("**预置 LobsterAI（有道龙虾）**：250积分 +每日100（30天有效），**有 refresh端点**。配置里**没写** `openai_compat`键时会自动装预置（老配置升级后直接能看到这个域）；显式写 `\"instances\": []`则不装 ——用 `nil`与空切片区分「没写」和「写了空」，用户想彻底关掉时不会被粘回来。", "新增"),
 new Entry("**LobsterAI的三个坑都已预置好**：① UA必须带**动态版本号**（固定 UA会回40302 TEMP_RESTRICTED「勿通过第三方反向代理」），所以配了 `ua_template` +版本接口 +兜底值；②必须带 `X-LobsterAI-Client-Capabilities`（缺 `kimi-k3-agentic-v1`模型列表少一个、缺 `thinking-level-control-v1`关思考直接500）；③ refresh必须回传 `uuid`/`firstKeyfrom`/`latestKeyfrom`（登录时生成），已配 `refresh_extra`，导入时缺字段会明确拒绝。", null),
 new Entry("**为什么只预置 LobsterAI**：小浣熊（商汤）也有 refresh，但公开实现里只有 chat端点，**没有** models与 refresh端点。编一个 URL进去等于给用户一个看起来配好、实际必失败的域 ——那比不预置更糟。等拿到真实 Key实测出端点再补。", null),
 new Entry("**4个预置行为测试**：没写键→装预置且自带续期能力、显式空数组→不装、用户自配→不追加、预置自身必须通过 `Validate()`（防「内置配置让网关起不来」）。", "测试")
 )));
 versions.add(new Version("3.75", "2026-12-11",
 "openai-compat续期字段真正落盘；端到端集成测试",
 list(
 new Entry("**补上3.73的遗留缺口**：`RefreshExtra`配了但**拿不到值** —— `auth.Auth`没有存放这些字段的地方，等于 LobsterAI那三个必填字段（`uuid`/`firstKeyfrom`/`latestKeyfrom`）无处安放，配了也续期不了。", "修复"),
 new Entry("**做法：给 auth加 `openaicompat`凭据段**（照 trae/qoder/minimax/monkeycode的既有模式，整段原始 JSON存着，字段语义由 server侧解析）。四处一起改：结构体字段 + `OpenAICompatRaw`/`SetOpenAICompatRaw` + `Parse`两处映射（嵌套形/扁平形）+ `SaveAtomic`写回。", null),
 new Entry("**漏任一处都等于没存**：不写 `SaveAtomic` →重启后 extra丢 →续期缺字段 →只能重登。这与3.00修的「内存有新 RT、磁盘是旧的」是同一条不变量（凭据段必须成对落盘）。", null),
 new Entry("**导入时校验必填字段**：配了 `RefreshExtra`的实例，如果导入请求的 `extra`里缺字段 → **拒绝**（400 `missing_extra`），而不是「先收下再说」。理由：缺字段的凭据续期一定失败，收了等于给用户一个「导入成功了但到期就废」的账号。", null),
 new Entry("**新增5个端到端集成测试**（httptest模拟真实上游，走完整 Handler → Client → HTTP链路）：模型探测带前缀、探测失败回静态表、**对话链路验证「前缀被剥 +鉴权头正确 + tools未丢 +流式透传完整」**、非流式透传、**续期验证「extra从 auth段读出 +请求体带全3个字段 +新 key回写」**。", "测试"),
 new Entry("**测试里发现的一个真问题**：`ocModelsCache`是包级全局（生产上正确 ——一个进程一份配置），但测试多用例共用实例名会串味。已在测试里显式清缓存 ——顺带把「首次探测」这条路径也覆盖到了。", null)
 )));
 versions.add(new Version("3.74", "2026-12-11",
 "openai-compat 导入端点：贴一把 Key 就能用",
 list(
 new Entry("**新端点**：`POST /admin/accounts/import-compat`，请求体 `{instance, api_key, refresh_token?, expires_at?, nickname?, uid?}`。一起补齐了「配置写好后怎么把 Key 放进去」这最后一步 —— 之前只能手工写 auth JSON 文件。", "新增"),
 new Entry("**为什么不复用通用导入**：`/admin/accounts/import` 的输入是「导出格式回灌」（`auth.accessToken` + `account.uid` + 各域凭据段），而这里的输入是 `{instance, api_key}` —— 形态完全不同。硬塞进那个 600+ 行的文件会让「导入」这条线的语义变模糊。", null),
 new Entry("**必须校验 instance 已注册**（最重要的一关）：放过它会让账号带着 `realm=lobster` 进池，但 `ocInstanceByName` 返回 nil → **没有任何路由能处理** → 请求永远 503，而账号在面板里看着一切正常。错误信息里会列出「已配置的实例」，用户立刻知道该填什么。", "修复"),
 new Entry("**uid 留空自动生成**：按 `oc-<实例名>-<key 的 12 位哈希>` 生成。用哈希不用随机值是为了**幂等** —— 用户重复点导入（不确定上次成没成）会覆盖同一条记录，而不是在池里堆出多个同 key 账号互相抢请求。", null),
 new Entry("**导入时清该域模型缓存**：新号可能指向不同权限的模型，旧缓存来自别的号，留着会让用户看到不属于这个号的模型。", null),
 new Entry("**没配 `refresh_url` 时明确提示**：「key 过期后需要重新导入」。多数 OpenAI 兼容平台只给长期 Key，用户会默认以为「既然是 key 就不会过期」—— 明确提示能避免「用半年突然不能用，以为是 bug」。", null),
 new Entry("**8 个测试**：未注册实例被拒且不落盘、空 key 被拒、uid 含路径分隔符被拒（挡目录穿越）、正常导入落盘+进池+realm 正确、重复导入幂等、无 refresh 有提示、短哈希稳定且定长、落盘路径在 auth 目录内。", "测试")
 )));
 versions.add(new Version("3.73", "2026-12-11",
 "通用 OpenAI 兼容上游：填 URL + 导入 Key 就能接任意兼容平台",
 list(
 new Entry("**为什么加这个**：项目已有 9 个域都是「一家一写」（2500–4900 行/家），而 LobsterAI、Loomy、TokenRouter、OpenRouter 这些**全是标准 OpenAI 协议**。再写第四家就是纯重复。更关键的是：minimax 域拿不到 `tool_calls`（agent 黑盒），而 OpenAI 兼容上游**天然支持 tools**，这条通道正好补上那个缺口。", "新增"),
 new Entry("**用法**：config.json 里加 `openai_compat` 段，填 `name`（同时是模型前缀与 realm 名）+ `base_url`（完整 chat/completions 地址）+ 可选 `models_url`/`refresh_url`，然后导入 API Key 即可。不预置任何平台配置 —— 各家风控策略随时变，预置等于把用户往坑里带。", null),
 new Entry("**对话是纯透传**：只改 `model`（去掉 `前缀:`）与鉴权头，其余原样转发。上游本来就懂 OpenAI 格式，**少一层转换就少一类 bug** —— tools / 多模态 / response_format 这些结构转一次就可能丢字段。测试里专门用 `unknown_future_field` 钉住这条。", null),
 new Entry("**`RefreshExtra` 配置**：有些平台的续期不是「只带 refresh_token」就够。LobsterAI 必须同时带 `uuid` / `firstKeyfrom` / `latestKeyfrom`（登录时生成，续期原样回传），缺一个就失败 —— 参考实现专门标注为「最容易漏掉的地方」，与本项目踩过的 qoder RT 轮换、minimax device_id 同型。", null),
 new Entry("**UA 走模板 + 动态版本**：LobsterAI 用固定 UA 会触发 **40302 TEMP_RESTRICTED**（原文写着「勿通过第三方反向代理或插件转接」）。模板里的 `{version}` 从官方版本接口拉，拉不到就用兜底值；**绝不发半成品** `LobsterAI/{version}`（会被判为爬虫）。", null),
 new Entry("**接入三处必须同时改**（项目历史上踩过两次）：`realmLocked` 加分支 + `SetRealmForCompat` 设定入口 + 启动校验。漏任一处都会让整域静默降级成 cn。这次新增的是独立入口 `SetRealmForCompat` 而**不动** `SetRealmForLogin` 的白名单 —— 后者是登录防线，测试明确锁定「`cn2` 必须被拒」，放开等于给所有登录路径开「随便写 realm」的口子。", null),
 new Entry("**配置写错启动即退出**：name 含大写、base_url 缺协议、与内置域撞名 → `log.Fatalf` 并打印具体哪个字段错。这些错误在运行时**没有任何信号**，用户只会看到「模型广场里没有我配的前缀」，事后排查成本极高。", null),
 new Entry("**顺带被项目规则拦了一次**：我一开始写了裸 `http.Client`，被 `TestNoBareHTTPClientInProduction` 直接拦下 —— Android 上裸 client 的根证书池是空的，任何 https 请求都会报 `certificate signed by unknown authority`。改用 `androidtls.NewClient` 才对。", "测试")
 )));
 versions.add(new Version("3.72", "2026-12-11",
 "模型探测失败不再清空缓存，网络抖一下不会整域消失",
 list(
 new Entry("**现象**：模型广场又只剩 cn + trae + monkeycode-intl + minimax（66 个），global(33) / qoder(15) / qoder-intl(18) 全没了。而账号面板显示这些域**全部健康**。", "修复"),
 new Entry("**这次日志直接给了答案**（3.65 加的日志起作用了）：`WARN: [models] global 探测失败: Get \"https://www.workbuddy.ai/v3/config\": EOF`。同批 `models.dev` 和 `monkeycode` 目录也在 `context deadline exceeded` —— 是**整体网络抖动**，不是代码 bug。15 秒后 curl 同一个 URL 就是 200。", null),
 new Entry("**真 bug 在这里：失败时把缓存清空了**。`global_models.go` 探测失败走 `names = nil; infos = nil`，于是「一次网络抖动」= 「整域消失 5 分钟」（负缓存期）。用户明明网络已恢复，却要等满 5 分钟才能再看到模型。", "修复"),
 new Entry("**改成 stale-while-error**：探测失败时**保留旧值**，只更新 `lastFail`；负缓存冷却期内也返回旧值而不是空。模型上下线是低频事件，给用户看 5 分钟前的列表完全无害，给空列表却会让人以为账号挂了。", "修复"),
 new Entry("**qoder 同病同治**：`fetchQoderModelsFor` 在冷却期直接 `return nil`，现在有旧值就返回旧值。", "修复"),
 new Entry("**monkeycode 加了只读缓存兜底**：`mcCatalog` 失败时读 `mcCatalogCachedOnly()`，用上一次成功的目录顶上（它只在成功时写缓存，正好拿来兜底）。", "修复"),
 new Entry("**顺带**：`cachedGlobalModels()` 返回前拷贝切片 —— 缓存会被后续探测整体替换，直接把内部切片交给调用方会出现「读到一半变了」。", null)
 )));
// ══3.71 ════════════════════════════════════════════════════════
 versions.add(new Version("3.71", "2026-12-11",
 "查清 minimax 工具调用的真相：上游根本不外发协议帧",
 list(
 new Entry("**决定性实验**：让模型执行工具（glob 找 /tmp 下的 .go 文件），然后检查 `saw_tool_frame` —— 结果是 **False**。模型确实执行了（glob 失败后自己改用 find 兜底），但上游**一个工具协议帧都没发给我们**，只回了 5 个普通文本块。", "调查"),
 new Entry("**这排除了最后一个假设**：我们原来只解析 3 种 SSE 帧（`agent_message_chunk` / `agent_message` / `usage_update`），其余全部静默丢弃，怀疑工具帧藏在被丢的部分里。现在把 ACP 协议里所有可能承载 tool_call 的键名（`tool_call` / `tool_call_update` / `tool_calls` / `session_update` / `update`）都声明并检测，命中即打日志 —— **一次都没命中**。", null),
 new Entry("**结论：minimax 是 agent 黑盒**。工具在它自己的容器里执行，结果只以自然语言回给我们。提示词压制、换 agent 角色（5 个角色全试过，全都有沙箱工具）都拿不到 tool_calls。要工具调用只能换协议（官方 API Key 走标准 `/v1/chat/completions`）。", null),
 new Entry("**保留 `saw_tool_frame` 诊断**：上游如果将来改协议开始外发工具事件，这个布尔值能第一时间发现。", null)
 )));
 versions.add(new Version("3.70", "2026-12-11",
 "长会话 413 不再狂换号；prompt 加长度预算；monkeycode 接 task 复用",
 list(
 new Entry("**用户看到的现象**：minimax 长会话 `usage: 41s（首 41s 生成 29ms）`。41 秒几乎全在首帧，正文只用了 29 毫秒 —— 这不是慢，是**失败重试**。同一时刻日志里连刷 14 条 `413 Request Entity Too Large`。", "修复"),
 new Entry("**根因链**：第 1 轮工具调用返回 100 条 glob 路径 → 全部被拼进第 2 轮 prompt → 超上游 body 上限 → 413 → **而 413 被归进 `ErrClient`，主循环据此换号重试** → 换 14 个号全 413 → 41 秒白等。", "修复"),
 new Entry("**413 改归 `ErrBadParams`**：请求体太大换号完全无用（同一个 body 打到每个号都 413）。归到「请求的问题」后不罚号、不冷却、不喂连败 —— 否则一次超长请求就能把整个池子打成降权。", "修复"),
 new Entry("**prompt 加长度预算**：此前 `minimaxPromptFromBody` 把整段历史无上限拼成纯文本。现在单条截断到 8000 字符（**保留头尾** —— 工具结果的结论常在末尾）、总量上限 48000 字符、从**最新往前**收集（近期上下文更重要）。按 rune 而不是 byte 截断，避免把中文劈成半个 UTF-8 序列。", "修复"),
 new Entry("**消除 `superfluous response.WriteHeader`**：`ensureHead` 会被 `onText` / `onThought` 两个上游回调并发调用，原来的 `if s.wroteHead { return }` 不是原子的。改用 `atomic.CompareAndSwap` 保证只有一个 goroutine 真写头。", "修复"),
 new Entry("**monkeycode 接上 task 复用**（`NewRound`）：每次对话都要 POST /tasks 建任务，上游据此拉起容器/沙箱、启动 agent、加载工具链 —— 实测回一个 \"OK\" 也要 TTFB 45s（对比 cn:deepseek-v4.1-flash 1.04s，43 倍）。现在按「对话级 key → taskID」复用，TTL 25 分钟（上游 resource.life=1800s 留余量），复用失败**静默回退新建**，绝不把错误抛给用户。key 用 `conversation_id` 或首条 user 消息哈希（`firstUserText` 保证同会话恒同键，不会随每轮新消息漂移）。", "优化"),
 new Entry("**新增 minimax agent 角色探测**：`GET /admin/debug/minimax/{uid}/say?role=chat&msg=...`，能真正发一条消息看指定 agent 角色会怎么回。加它的原因：截图里模型说「我在沙箱里自己跑了 glob」—— 证实 minimax 是 **agent 架构**（自带文件/命令/网络），靠提示词禁令压不住它的 system prompt，得先摸清有没有「纯对话无工具」的 agent 角色可用。", "调试")
 )));

 versions.add(new Version("3.69", "2026-12-11",
 "minimax 域终于能调工具了；用量数据补上",
 list(
 new Entry("**根因：minimax 的 `msg_content` 只能带纯文本**。建会话/发消息的 body 里没有 `tools` 字段，OpenAI 的 tools 传上去会被静默丢弃 —— 所以这个域以前等于纯聊天模型，工具能力为零。", "修复"),
 new Entry("**但模型能力在，实测确认**。一开始测「帮我查北京天气」，模型**自己联网搜了**并返回天气结果，完全没输出我们要的标记（TTFB 45s）。改成在 prompt 里禁止它自己执行后，它原样输出 `<tool_call>{...}</tool_call>`，而且 **TTFB 从 45s 降到 3.6s** —— 因为省掉了整个 agent 工具链启动。", null),
 new Entry("**做法：prompt 级工具适配**，复用 monkeycode 那套（`parseOpenAITools` / `mcToolsSystemPrompt` / `parseMCToolCalls`），不新写一套 —— 两域共用一份口径，避免漂移。流程：工具清单编译进 prompt → 模型输出标记 → 网关解析成标准 `tool_calls` 帧。", "新增"),
 new Entry("**为什么不用 base64**：实测证明纯文本 JSON 标记就够，而且可读、省 33% token、出错能容错修复。base64 一个字符错就整段解不出来，没必要。", null),
 new Entry("**只在带 tools 时注入**：纯聊天不注入，保留 agent 自带的联网/执行能力 —— 那是 minimax 的特色。无条件禁止等于把它降级成普通模型。", null),
 new Entry("**解析失败不假装成功**：模型没守住格式时，整段当正文返回给用户，绝不编一个 tool_call 出来（客户端会拿假参数去执行工具，比失败更糟）。", null),
 new Entry("**顺带补上用量数据**：`consumeSSE` 以前只认 `agent_message_chunk`，把上游的 `usage_update` 帧整个丢掉 —— 所以 minimax 域从来没有 usage，网关输出的 SSE 里连一个 usage 字段都没有。现在解析 `used`/`size` 并输出成 OpenAI 标准 `usage` 块（只填 `total_tokens`，不编 prompt/completion 拆分；`size` 用 `minimax_context_size` 透出）。", "优化")
 )));
// ══3.68 ════════════════════════════════════════════════════════
 versions.add(new Version("3.68", "2026-12-11",
 "minimax 模型名单改成探测+缓存，M4 不再看不见",
 list(
 new Entry("**用户发现的问题**：上游 `/config` 早就返回 `MiniMax-M4` 了，我们却只显示 M3.1-Flash 和 M3 —— 静态表漏了新模型，模型广场里根本选不到。", "修复"),
 new Entry("**为什么原来是静态表**：注释里写了两条理由，其中一条已经失效 —— 「只有 2 个模型，变化频率低」在 M4 上线那天就不成立了；另一条「`/v1/models` 是高频接口不能挂上游往返」仍然成立，但解法不是写死，而是**缓存**。", null),
 new Entry("**改成与 global 域同一套策略**：成功缓存 1h / 失败负缓存 5min / 失败**保留旧值不清空** / 缓存过期时先返回旧值再后台异步刷新（stale-while-revalidate）。命中缓存零上游往返，首屏不受影响。", "优化"),
 new Entry("**静态表降级为冷启动兜底**：网关刚起来还没探测过、或池里没有 minimax 账号时，用实测值顶上，模型广场不会是空的。同时把 M4 补进兜底名单。", null),
 new Entry("**没账号不记负缓存**：池里没有 minimax 号时探测起不来，这不算失败 —— 记了会让「刚导入账号」也要等 5 分钟才能探到。凭据段坏同理。", null),
 new Entry("**`minimax_source` 字段透出来源**：`probe`（探测）/ `cache`（缓存）/ `static`（兜底），排障时一眼看出这批数据是哪来的。同时把上游声明的 `effort_options` 思考档位一并透出。", "优化"),
 new Entry("**新增 minimax 上游探测端点（临时）**：`GET /admin/debug/minimax/{uid}/{agents|config|session}`，支持 `?role=chat` 指定 agent 角色。加它的原因是实测发现 `MiniMax-M3.1-Flash` 是个 **agent**（自己会联网搜索并执行），不是裸 LLM —— 要做工具通道得先摸清它有哪些 agent 角色。验证完即删。", "调试")
 )));
// ══3.67 ════════════════════════════════════════════════════════
 versions.add(new Version("3.67", "2026-12-11",
 "global 域不再漏签；refresh 失败分级；minimax 上游探测",
 list(
 new Entry("**global 域每天白漏签 —— 一个门控过期了没人撤**。`CheckinAll` 里写死 `if a.IsGlobal() { skip }`，注释理由是「global 无签到体系/任务中心」。那是当初的事实，但上游后来放开了，门控没跟着撤。手打真实上游验证：`POST www.workbuddy.ai/billing/meter/daily-checkin` → **200，+25 积分**（另外 3 个号回 `10001 今天已签到`）。4 个 global 号天天被跳过。", "修复"),
 new Entry("**为什么只删 checkin 的门控，保留 travel 的**：两个门控当初一起加的，但现在只有 checkin 这一半过期。猫猫旅行是 CN 专属运营活动，global 确实没有 —— 一起删会让 global 去打不存在的端点、白吃 404 并拉高失败率。", null),
 new Entry("**顺带修了测试里的一个隐患**：`gating_test.go` 只设了 `BillingBaseCN`，而 global 号走 `globalBillingBase()`。门控解除后这个测试会拿**真凭据打真上游**（测试看着绿，其实在消耗真账号）。已补 `BillingBaseGlobal` 指向 fake。", "测试"),
 new Entry("**refresh 失败分级**（3.66 的补完）：`IsRefreshRevoked` 判据扩展 —— 除了 `invalid_grant` / `revoked`，还要认 `refresh token is invalid` 与 `offline user session not found`；同时**先排除**网关层拒绝（body 含 `<html>` / `openresty` / `APISIX`）与 5xx / 传输层错误。这四种业务层终态 + 四种暂时失败的边界都写进了 `TestRefreshRevokedClassification`。", "修复"),
 new Entry("**`RefreshFailReason` 提取上游 msg 字段**：之前直接把整段 `{\"code\":12153,\"msg\":\"...\"}` 塞进面板 reason，运维还得自己剥壳。现在优先取信封里的 `msg`/`message`，取不到才回落原文。", "优化"),
 new Entry("**新增 minimax 上游探测端点（临时）**：`GET /admin/debug/minimax/{uid}/{agents|config|session}` 返回上游**原始 JSON**，不经过我们的结构体解析。加它的原因：实测发现 `MiniMax-M3.1-Flash` 是个 **agent**（自己会联网搜索并执行），不是裸 LLM —— 要在它之上做工具通道，得先知道有哪些能力开关，而答案很可能在 `Agent`/`ModelConfig` 结构体丢掉的字段里。验证完即删。", "调试")
 )));
// ══3.66 ════════════════════════════════════════════════════════
 versions.add(new Version("3.66", "2026-12-11",
 "refresh 失败分成「被吊销」和「只是抖动」，保活不再秒杀账号",
 list(
 new Entry("**根因：所有 12153 都被当成了同一种死法**。上游其实给两种完全不同的答复 —— `12153:refresh token is invalid`（token 自然过期）与 `12153:...invalid_grant: refresh token revoked (http 401)`（服务端主动撤销**整条会话链**）。旧代码一律写死成 `12153 session dead`，面板上两者长得一模一样，运维分不清哪些号值得放回去复查、哪些只能人工重登。本轮排障就是在这儿绕了远路。", "修复"),
 new Entry("**更严重的是：网络抖动也会被算进判死计数**。旧逻辑只要 `Kind == ErrSessionDead` 就 `NoteSessionDead` 加一次，而 APISIX 层临时返回的 HTML 401（请求根本没到业务层）、5xx、超时，全都落在这个分支里。连续 3 次就把健康账号摘出池子。上游同源项目 workbuddy2api-hub #92/#94、workbuddy-shift R5-08 都记录过这个坑。", "修复"),
 new Entry("**新增 `IsRefreshRevoked()` 判据**：先排除网关层拒绝（body 含 `<html>` / `openresty` / `APISIX`）与 5xx、传输层错误，再认业务层的四条文案 —— `invalid_grant`、`revoked`、`refresh token is invalid`、`offline user session not found`。只有命中这两类才累计判死计数，其余一律只打一条 WARN。", "修复"),
 new Entry("**保活批量刷新加随机抖动**：`RunKeepaliveNow` 之前是零延迟背靠背刷全池，多个账号在**同一秒**内连续 POST 刷新接口（实测 12-08 16:11:22 两个号同一秒刷新）。上游 #92 用数据钉死过这个形态：25 个号里 15 个被停用，失效 100% 集中在保活批次。现在账号之间插 1.5–3.0s 随机间隔，取随机是因为固定间隔本身就是机器特征。", "优化"),
 new Entry("**判死理由写上游原文**：`disabled_reason` 不再是硬编码常量，而是上游那句原话（并自动剥掉 JSON 外壳取 `msg` 字段）。面板上一眼能看出是「被吊销」还是「session 被踢」。", "优化"),
 new Entry("**三处刷新失败统一走同一分级入口**：保活、签到前预刷新、面板单号保活，此前各写一份判断（面板那处甚至无条件 `NoteSessionDead`，点一次保活遇到抖动就加一次计数）。现在统一到 `noteRefreshFailure`，单一真源。", "修复"),
 new Entry("**验证方式**：拿两个已判死账号的 refreshToken 串行单发请求，实测拿到 `invalid_grant: refresh token revoked`；对照组（RT 已过期的老死号）拿到 `refresh token is invalid`。两种报文都写进 `TestRefreshRevokedClassification` 的表格用例。", "测试")
 )));
// ══3.65 ════════════════════════════════════════════════════════
// ══3.65 ════════════════════════════════════════════════════════
 versions.add(new Version("3.65", "2026-12-11",
 "模型广场整域消失不再无声",
 list(
 new Entry("**现象**：`/v1/models` 从 130 掉到 77，global / monkeycode / monkeycode-intl / qoder-intl 四个域全没了，但账号面板显示这些号**全部健康**，chat 请求打 global 也返回 200 能正常对话。", "修复"),
 new Entry("**根因：探测失败是静默的**。`FetchGlobalModels` 打企业端点拿到 500 时只记 5 分钟负缓存、**一行日志都不打**，直接 `return nil`。于是「上游挂了」和「本来就没有」在日志里长得一样，整域消失却查不到任何线索。", "修复"),
 new Entry("**修复**：所有 `return nil` 分支补 WARN 日志。这一版之后 global 自愈（33 个），日志显示 `global models: enterprise endpoint failed (v3/config only): status 500: <html>` —— 失败是真实存在的，只是以前看不见。", "修复")
 )));
// ══3.64 ════════════════════════════════════════════════════════
 versions.add(new Version("3.64", "2026-12-03",
 "内核开关的显示不再骗人",
 list(
 new Entry("**「每次打开都要关一次」的真因：开关显示读错了源**。设置页原来写的是 `kk == null || kk.isEnabled()` —— Java 的 `||` 会短路，网关服务还没就绪时 `kk` 为 null，`isEnabled()` **根本不会被调用**，整个表达式直接为 true，于是开关被画成「启用」。而内核进程其实没跑（实测 17910 端口不通）。用户看到「启用」，以为自己的关闭没保存，实际是**显示错了**。", "修复"),
 new Entry("**同一个短路还让排查绕了远路**：这一版给 isEnabled 加了日志，但日志一条都没打 —— 正好反证这个方法从没被调用过。以后遇到「加了日志却看不到」，先怀疑「代码根本没走到」。", null),
 new Entry("**改成直接读存储**：开关是持久化状态，与进程无关。服务未就绪时读 `wb2hub_kernel/enabled`（缺省 true），存储里是 false 就显示「关闭」，不再依赖实例是否存在。", "修复"),
 new Entry("**另有两处真的在写 true**：点订阅、加订阅时都无条件 `setEnabled(true)`，等于「只要碰过订阅，内核就被重新打开」。已改为「内核关着就只落订阅、不碰开关」—— 订阅只回答用哪条线路，不回答内核要不要开。", "修复"),
 new Entry("**写盘从 apply() 改成 commit()**：apply 是异步落盘，点完开关立刻杀进程时可能没写进去，重启读回缺省值 true。单键布尔同步写是毫秒级，代价可忽略。", "修复")
 )));

// ══3.63 ════════════════════════════════════════════════════════
 versions.add(new Version("3.63", "2026-12-03",
 "内核开关真正记住选择；外部代理端口可改",
 list(
 new Entry("**「每次打开都要关一次内核」的真因：写盘用了 apply()**。`setEnabled` 原来是 `prefs.edit().putBoolean(...).apply()` —— apply 只把改动排进内存队列、由后台线程异步落盘。用户点完开关立刻杀进程/切后台被系统回收时，这次写入**根本没落盘**，重启读到的还是缺省值 true。改成 `commit()` 同步落盘（单键布尔，毫秒级，代价可忽略）。", "修复"),
 new Entry("**外部代理端口不再写死 7890**。7890 只是 mihomo/Clash 的**默认**混合端口，不是协议规定 —— 用户的 Clash 完全可能开在 7891/7897/1080/2080。原来写死常量的后果是「Clash 明明开着，App 一直说找不到出口」，而错误信息只会说连不上，完全指不到端口这一层。现在设置页有「外部代理端口」可填，存 wb2hub_image/clashPort，缺省仍是 7890（保持既有行为），非法值自动回落。", "新增"),
 new Entry("**端口改动会同步修正已存的代理地址**：如果当前选的是「外部 Clash」，`proxy` 里存的是旧端口地址，只改端口不改它，上游会继续连老地址。现在改端口时一并改掉并重启图片上游。", "修复"),
 new Entry("**内核停止要等进程真退出**：`destroy()` 只是发信号、立即返回，紧接着 start() 会撞上旧进程还占着的端口（症状是「新进程起来了但没监听」，Go 侧报 bind: address already in use 却仍打印 listening）。3.56 在图片上游修过同一处，内核这里漏了。用 waitFor(3s) + destroyForcibly 兜底，避免进程卡死时把探针线程一起挂住。", "修复"),
 new Entry("**加了一行 isEnabled 日志**（仅在值变化时打）：排查「明明关了重启又自己开」时，必须先知道**读到的值是什么** —— 是写入没落盘，还是别处又把它写回 true。不打这一行只能靠猜。", "新增")
 )));

// ══3.62 ════════════════════════════════════════════════════════
 versions.add(new Version("3.62", "2026-12-03",
 "补跑不再每次开机重跑一遍",
 list(
 new Entry("**上一版留下的坑**：3.59 的跨天补跑只负责「把昨天漏的那档跑掉」，但**跑完不记槽位**。于是每次启动都会认为「昨天又漏了」，反复补跑同一档、白打一轮上游。实测证据：`last_slots.keepalive` 一直停在 `2026-11-29|22`，而启动日志里已经出现过「补跑：keepalive 昨日 22:00」。", "修复"),
 new Entry("**为什么不能靠 dispatch 顺手标**：dispatch 里按 `started`（=现在）取 lastDueHour，14:10 启动时 22 点还没到 → 返回 -1 → 不标记。所以补跑结束后显式回填到**昨天那一天**。", "修复"),
 new Entry("**last_slots 上手就能看出两个 bug**：`checkin: 2026-12-03|0`（标记了但 runs 停在 12-01，即 3.61 修的「跑了没跑完」）与 `keepalive: 2026-11-29|22`（补跑不标记，即本版修的）。这正是把它透出到 /status 的价值 —— 两个历史 bug 都是靠这个字段一眼定位的，不再需要翻日志猜。", "优化")
 )));

// ══3.61 ════════════════════════════════════════════════════════
 versions.add(new Version("3.61", "2026-12-03",
 "修「定时签到跑过但没跑完，当天彻底漏签」",
 list(
 new Entry("**真根因：槽位标记在任务之前落盘**。原来 dispatch 的顺序是「先 MarkSlot 落盘 → 再 runTask”。这套在服务器上没问题，在手机上是错的：0 点 timer 一响，MarkSlot 是一笔立刻落盘的小 IO，紧接着的 runTask 要打上游、耗时几十秒；而手机息屏/后台会被系统冻结（本机实测 App Standby bucket=5 NEVER，前台服务也冻）。于是常见序列变成：槽位已标记「跑过」→ 任务冻死没跑完 → 补跑判定认为已签 → **当天永久漏签，而台账看起来一切正常**。", "修复"),
 new Entry("**实测证据（12-03 00:00 那一档）**：`lastSlot[checkin]` 已经是 `2026-12-03|0`（所以 14:10 启动时补跑不补它），而 `runs.checkin` 仍停在 `2026-12-01|manual`（根本没跑完）。两个字段的分歧就是确诊信号 —— 所以这次顺手把 last_slots 也透出到 /status。", "修复"),
 new Entry("**改法**：把 MarkSlot 挪到 runTask 与 recordRun **之后**。代价是「跑成功但落盘失败」时会重复补跑一次，但签到类任务本身幂等（already 分支无害），重复一次的损失远小于整天不签。", "修复"),
 new Entry("**panic 不再静默吞掉整轮**：给 runTask 加 recover，panic 时按失败记账，并且**不标记槽位**（没跑完 ≠ 跑过，必须允许下次补）。原先 panic 会直接崩掉 goroutine，recordRun 与标记全部丢失。", "修复"),
 new Entry("**/status 新增 last_slots**：每类任务最近一次被标记的槽位。runs 只留最近一轮且会被手动轮覆盖，光看它回答不了「今天这档到底跑过没有」；last_slots 才是补跑判定的真值来源。", "新增"),
 new Entry("**注释纠偏**：原注释写「必须在 runTask 之前写，否则与 PlanRetry 叠成双重触发」。这个权衡在服务器语境成立，但漏掉了「手机进程会被冻结、任务做不完」这一整类失败 —— 现在把两边的代价都写进注释，避免以后又有人按旧理由改回去。", "优化")
 )));

// ══3.60 ════════════════════════════════════════════════════════
 versions.add(new Version("3.60", "2026-12-03",
 "查清「Qoder 签到活动未开放」：上游真的撤了签到",
 list(
 new Entry("**加了一行原始返回日志**（`[qoder] campaigns raw`）。因为 `Active=false` 有两种完全不同的成因：上游真没有 CLAIM_BENEFIT 活动（活动结束），或缺头被降级成空列表/只有 VIEW_DETAILS（我们的 bug）。两者在 CheckinStatus 里长得一模一样，不打原始 body 无法区分。", "新增"),
 new Entry("**结论：上游真的撤了每日签到**。实测两个域都只剩一个 `actionType: VIEW_DETAILS` 的推广位 ——「Claim 200 Flova Credits in Qoder. Submit your video for a chance to share a prize pool of up to RMB 100,000.」，即发视频赢奖金活动。国内（qoder.com.cn）与国际（qoder.sh）表现一致。代码只认 CLAIM_BENEFIT 是对的，VIEW_DETAILS 是展示位、不可领取。", "优化"),
 new Entry("**顺带排除了三种误判可能**：① 不是 token 失效——同批 qoder 国内账号当天还在正常对话（last_success=当天）；② 不是缺 Cosy-ClientType——请求已带 10；③ 不是解析漏字段——原始 body 里确实只有那一个活动。", "优化")
 )));

// ══3.59 ════════════════════════════════════════════════════════
 versions.add(new Version("3.59", "2026-12-03",
 "凌晨开机也能补上昨晚的签到",
 list(
 new Entry("**跨天补跑**：runCatchUp 原来只算「今天」的槽位。而手机端的真实场景是「21:00 时 App 没开着，次日 01:19 才开机」——此刻今天的槽位（9/21）全都还没到，旧的 `best < 0` 直接 continue，**昨天 21:00 那档永久丢失**。3.35 只修了「同一天内 9 点签过、21 点前关机」这一半。现在会回头看昨天最后一个槽位有没有漏。", "修复"),
 new Entry("**只补昨天最后一个槽位，不追更早**：签到类任务幂等，但往上追多日只会连打上游（看着像刷量），而补签历史日的收益本来也不存在。首次部署（无任何记录）仍然不补，避免升级后突然冒出一次签到。", "优化"),
 new Entry("**顺手修了时区折算**：构造槽位时刻用的是 CST，但取年月日用的是 `now` 自己的时区。设备时区不是 UTC+8 时会错位一天（构造出「昨天 21:00+08」却按「今天」比）。现在统一 `now.In(cstZone)`。", "修复"),
 new Entry("**实测证据**：3.59 装机启动时，日志出现 `[scheduler] 补跑：keepalive 昨日 22:00 槽位错过（进程当时不在线），立即执行` —— 旧代码在这个场景会直接跳过，不会打这行。", "优化")
 )));

// ══3.58 ════════════════════════════════════════════════════════
 versions.add(new Version("3.58", "2026-11-29",
 "生图彻底通了：EOF 真因是用裸 IP 连",
 list(
 new Entry("**图片生成 EOF 的真正原因：DNS 解析后被换成了裸 IP**。之前为修 DNS 投毒加了一段 DoH：先查 A 记录，再拿 IP 去 dial。但 Clash 的 TUN 是按域名分流的 —— 一旦改成裸 IP，分流规则匹配不上，流量被判 DIRECT，连出去就是被墙，客户端只看到 EOF。对照实测：curl 访问 chatgpt.com 是 200（它自己按域名拨，TUN 能分流），而本进程用 DoH 换 IP 后连同一个站就是 EOF。现在保留原始 host 交给系统/TUN 处理。实测恢复：20.4 秒出图，2.2MB PNG。", "修复"),
 new Entry("**同时排除了两个错误假设**（记下来避免重走）：一是 ALPN，chromeTransport 内部用 http2.Transport.NewClientConn，必须协商成 h2，把它改成只给 http/1.1 会让它直接失败；二是 uTLS 指纹，换成标准 crypto/tls 后照样 EOF。真正的判据只能是「同一请求用不同拨号方式对比」。", "修复"),
 new Entry("**accessToken 可以自动续期**：新增 RefreshBySession()，用登录态 cookie 打官方的 GET /api/auth/session 换新的 accessToken（官方接口，不依赖任何第三方中转）。添加 token 时现在可一并存 session_cookie 与 device_id；生图时取该 token 自己的 cookie/device，不再全局共用一个。", "新增"),
 new Entry("**token 失效不再空等 5 次冷却**：token_revoked 是服务端主动作废，等再久也不会好。现在遇到它先尝试续期，续不上立刻标成 expired（原来 StatusExpired 只有定义、零处设置，死 token 一直显示 active）。面板上能立刻看出哪个号死了。", "修复"),
 new Entry("**修掉管理接口恒 401**：上游把 /v1/images/*（校验 api_key）与 /v1/admin/*（校验 app_key）分给两套密钥，而代码只存了一个 APIKey 并同时用于两者。现在拆出 images.app_key（缺省 chatgpt2api），管理接口单独用它。症状很像「网关自己的 key 配错了」，实际是拿错了上游的钥匙。", "修复"),
 new Entry("**图片生成需要设备能到 chatgpt.com**：内置内核或外部 Clash（TUN 模式）都行，但两者会抢流量，不要同时开。", "优化")
 )));

// ══3.57 ════════════════════════════════════════════════════════
 versions.add(new Version("3.57", "2026-11-29",
 "内核选到坏节点会自己换；探活改「够用就停」省电",
 list(
 new Entry("**失败后先换节点，换不到才重拉订阅**：以前只要连续出站失败就直接热重载（拉订阅+解析+重建，1~3 秒）。但实测那次失败只是「选到了唯一挂掉的那个节点」—— 7 个里 6 个能通，改一个 selector 只要几十毫秒。现在分两级：先换节点，换不到才走重载。电量意义：不再为每次网络抖动付一次订阅拉取的代价。", "优化"),
 new Entry("**自动测速从「全局最快」改成「够用就停」**：旧实现把 7 个节点全探一遍（每个 5 秒上游超时），最坏 80 秒；而这批免费节点延迟差异对聊天/生图根本没区别。现在探到第一个低于 1500ms 的直接返回，其余不碰。", "优化"),
 new Entry("**探测顺序改成「当前节点 → 手动指定 → 其余」**：当前在用的节点本来就在跑，探它成功等于零成本（不用切换、不用重建连接）。", "优化"),
 new Entry("**起因**：观察到「内核端口明明在听、出网却一直超时」—— 旧代码把「端口在听」当成「出口可用」，于是永远卡在那个坏节点上。", "修复")
 )));

// ══3.56 ════════════════════════════════════════════════════════
 versions.add(new Version("3.56", "2026-11-29",
 "修图片上游拿不到代理出口：代理变了会自动重启",
 list(
 new Entry("**真元凶：proxyUrl() 只在进程 exec 那一刻求值一次**。tick() 原来只判断「进程活着就返回」，不看代理是否变了。App 往往比 Clash 先起来：开机自启时 7890 还没监听，子进程拿到空代理，之后 Clash 起来了也不会重启 —— 这就是两次装机后都查不到 PROXY 环境变量的原因。现在记录启动时实际用上的代理，与当前期望不一致就重启。", "修复"),
 new Entry("**空串也算未配置**：老的默认值把 proxy 写成空串，与「用户主动选直连」无法区分，于是一路当成已配置直连。现在 null 与空串都按未配置处理，只有非空的显式值才尊重用户选择。", "修复"),
 new Entry("**探活不再把 401 当「未就绪」**：上游 /v1/models 带 key 才是 200，401 被旧判断归为失败，导致界面永远显示「上游启动中…」，把鉴权问题误报成没起来。现在能回 HTTP 状态就算在监听。", "修复"),
 new Entry("**停止进程要等它真的退出**：只 destroy() 就返回，紧接着重启会撞上旧进程还没释放的端口，Go 侧报 bind: address already in use 却仍打印 listening（新进程活着但没监听）。", "修复"),
 new Entry("**修掉打包脚本吞掉编译错误**：javac 的输出接了 grep | head，整条管道的退出码变成 head 的 0，编译失败也看不见；而判断条件「输出目录是否存在」恒为真（该目录在脚本前面就 mkdir 过了）。实测出现过「括号不平衡却返回成功」。", "修复")
 )));

// ══3.55 ════════════════════════════════════════════════════════
 versions.add(new Version("3.55", "2026-11-29",
 "MonkeyCode 自动重登；内核可热重载配置",
 list(
 new Entry("**MonkeyCode Cookie 失效自动重登**：用 Cap.js 的 PoW 拿到新会话，实测 1.2 秒换出来（原来只能去浏览器重新抓 Cookie）。算法逐字对齐 @cap.js/server 4.0.5：种子用 challenge 返回的 token（不是自选 salt），校验是 sha256(salt+nonce) 以 target 为前缀。三条纪律：已写头不重试 / 只重试一次 / 没存邮箱密码就不试。", "新增"),
 new Entry("**内核配置可热重载**：用 PUT /configs?force=true 把 YAML 内联在 payload 里推过去，实测 204，不重启进程、不断端口。这样就绕过了「内核拉不了 HTTPS 订阅」的问题（它是 CGO_ENABLED=0 静态二进制，Android 上没有根证书池，订阅永远拉不到）。", "新增"),
 new Entry("**出站失败会自动重载**：连续失败 ≥2 次且距上次 >90 秒时触发。90 秒是经验值，更频繁会在「节点真的全挂」时反复拉订阅刷爆上游。", "新增")
 )));

// ══3.54 ════════════════════════════════════════════════════════
 versions.add(new Version("3.54", "2026-11-29",
 "MonkeyCode 会话过期可自动重新登录（解 Cap.js PoW）",
 list(
 new Entry("**MonkeyCode 的 cookie 过期后现在能自愈了**：本域认证是浏览器 Cookie，服务端是 Redis session —— **固定 TTL、不滑动、没有 refresh 端点**，过期除了重新登录没有第二条路。而重新登录被 captcha 拦住（线上 `captcha_enabled=true`）。现在会自动走「取 challenge → 解 PoW → redeem → 密码登录 → 换新 cookie → 落盘 → 重试一次」，实测用死 cookie 换出新会话**只要 1.2 秒**。", "新增"),
 new Entry("**解的是 Cap.js 的 proof-of-work，不是绕验证**：服务端给一道哈希难题（50 个子挑战、难度 3），客户端自己算 nonce 是这套机制的设计意图。实现逐字对齐 `@cap.js/server` 4.0.5 的校验逻辑（种子用 challenge 返回的 token、`sha256(salt+nonce)` 前缀匹配）。", "新增"),
 new Entry("**重登的三条纪律**：① 已向客户端写过字节就不重试（否则会拼出两段输出，与 trae 那条同一个道理）；② 只重试一次（新 cookie 仍 401 说明是账号级问题）；③ 没存邮箱/密码就**不去试**——`ErrReloginNoCredential` 是“永远不可能”，每次失败都白跑一遍 PoW 纯浪费。", "新增"),
 new Entry("**captcha PoW 钉了 5 条用例**：确定性（同种子同 target）、与服务端 `startsWith` 校验口径一致、空 challenge 不 panic、`CanRelogin` 四种组合、只有 `session_dead` 才触发重登（限流/服务端错误不该白跑 PoW）。", "新增"),
 new Entry("**导入账号时请把邮箱和密码一起填上**：只填 Cookie 也能用，但过期后无法自动恢复，只能再到浏览器里重抓一次。已存的账号可以重新导入一次补上（会显示 `can_relogin: true`）。", "说明"))));

// ══3.53 ════════════════════════════════════════════════════════
 versions.add(new Version("3.53", "2026-11-28",
 "修 trae 流式拼接与静默截断；图片反代补 Transport",
 list(
 new Entry("**修掉 trae 流式“两段拼接”**：原来在收到任何数据前就写了 200 头，而上游的业务错误是**走流内 error 事件**下发的（HTTP 仍是 200）。于是链路必然是：写头 → 收到 error → 换号 → 重试再写一次头 → **客户端收到前一段 + 后一段拼接的输出**。现在头推迟到真要写第一帧才提交，并把 `wroteHead` 传回主循环：已写过就如实报错、不再换号重放。", "修复"),
 new Entry("**修掉 trae 静默截断**：`scanner.Buffer` 上限 4MB，单帧超限时 `Scan()` 返回 false —— 原实现把它当成“流自然结束”，补个 DONE 就返回成功，账号还被记一次成功。客户端拿到的是**悄悄断在半句**的回复。流式与聚合两条路径都补了 `scanner.Err()` 检查。", "修复"),
 new Entry("**图片反代补上 Transport**：`imagesProxyTransport()` 一直是死代码（零调用点），反代走的是 `http.DefaultTransport` —— 而 Android 的静态二进制没有根证书池。现在上游是明文所以不炸，一旦把 `images.upstream` 配成 https 就会立刻报 `certificate signed by unknown authority`。", "修复"),
 new Entry("**调试落盘路径可配置**：`WB2A_DUMP_REQ` 原来硬编码 `/app/data/last_request.json`（Docker 镜像路径），在 APK 里那个目录不存在，写必然失败、只在日志留一行 ERR —— 也就是说：真机上想抓一个上游指纹请求时，这个开关**等于没有**。现在默认落到 `os.TempDir()`，可用 `WB2A_DUMP_DIR` 指定目录。", "修复"),
 new Entry("**修掉 `traeOpenStream` 返回已关闭 reader**：非 200 分支 `defer resp.Body.Close()` 之后又 `return resp.Body`，调用方拿到的是已经关掉的 body（现在侥幸无害，但下一个改动一旦想读它就会踩空）。改为返回 nil。", "修复"),
 new Entry("**给上述四条加了反向用例**：故意把守卫删掉时，新增的 7 条用例会**精确变红**并指出缺哪个守卫（已实测）。这类缺陷的共同特点是测试全绿也发现不了 —— 拼接流要在客户端才看得见，静默截断的返回值仍是 nil。", "新增"))));

// ══3.52 ════════════════════════════════════════════════════════
 versions.add(new Version("3.52", "2026-11-28",
 "内核日志可取证；介绍页删掉两个已下线功能的宣传",
 list(
 new Entry("**内核日志挪到可读位置**：以前写到 `getFilesDir()`（`/data/user/0/...`），真机上根本读不出来 —— 包不是 debuggable，`run-as` 用不了；文件级加密下 root 也可能被拦。现在优先写 `/sdcard/Android/data/<包名>/files/kernel-out.log`（不需要任何存储权限，文件管理器直接能看），内部目录仅作兜底；超过 512KB 自动截断，设置页会显示实际路径。为什么必须有这份文件：logcat 对子进程 stdout **会丢**，实测 `logcat -s WB2Hub | grep '[kernel]'` 抓到空而进程明明在跑。", "修复"),
 new Entry("**介绍页删掉「内网穿透」和「附加密钥」**：这两项功能已经下线（`libfrpc.so`/`FrpService.java` 不存在，`/admin/keys` 实测 404），但文案还留着，用户会照着自己配、配不通再回来问 —— 比不写更糟。取而代之补上真实在用的「图片生成」和「内置代理内核」。", "修复"),
 new Entry("**上游域清单补齐**：补上 `qoder-intl:` / `monkeycode:` / `monkeycode-intl:` 三个真实存在的前缀，以及图片模型 `gpt-image-1`。清单里的前缀就是请求里要写的，写漏等于告诉用户“这个域不能用”。", "修复"))));

// ══3.51 ════════════════════════════════════════════════════════
 versions.add(new Version("3.51", "2026-11-28",
 "修节点切换与自动选择：界面显示内核真实节点 + 自动选节点可关",
 list(
 new Entry("**修掉「自动节点显示未选节点」**：`activeNode` 是纯内存态，只在用户点选时赋值，而内核会自己改选择（select 组默认取第一项、自动测速也会改）。现在每次探活成功后都从内核读回 `PROXY.now` 对账，界面显示的就是内核此刻真正在用的那个节点。", "修复"),
 new Entry("**手动切节点不再被误拦**：旧实现在切之前先看 `running` 这个探针缓存位，最长可能落后 5 秒——出现过「内核接口 204 好好的、点节点却提示未就绪」。现在改为当场探一次（2 秒超时）以真实连通性为准。", "修复"),
 new Entry("**切节点失败会说清原因**：以前所有失败都报「该节点不在当前订阅里」，把「内核没起来」也归因成节点问题，用户换多少节点都没用。现在区分内核未就绪 / 内核拒绝(带 HTTP 状态码) / 切换异常，并把失败原因原样展示。", "修复"),
 new Entry("**节点列表以内核为准**：弹窗优先读内核 `PROXY` 组里真实存在的节点名，读不到才退回「现拉订阅+解析」。这样列出来的和真能切过去的是同一批名字。", "优化"),
 new Entry("**新增「自动选节点」总开关**：关掉后内核绝不会自动改动你选的节点，只在你手动点选时才切。为什么要它：免费节点在分钟级轮换，「延迟最低」和「能出图」不是一回事（实测 7 个节点里 2 个延迟正常却到不了 chatgpt），想自己盯一个节点的人被自动改掉会以为是 bug。", "新增"),
 new Entry("**出网方式的三个按钮现在记得住了**：选中态原来靠 `proxy` 反推，而选「内置内核」时 `proxy` 被写成内核端口 `http://127.0.0.1:17910`，与按钮值字面量 `kernel` 永不相等，于是每次重进设置页全都不亮。改用独立的 `egress` 键记录用户选择，`proxy` 只表示「上游要连的地址」。", "修复"),
 new Entry("**「改回自动」改名为「清除固定节点」**，与自动开关职责分开：前者清掉“我固定选了这个”，后者才决定“允许不允许自动换”。两者混在一起时，关掉自动后再点前者会让人以为又自动了。", "优化"))));

// ══3.50 ════════════════════════════════════════════════════════
 versions.add(new Version("3.50", "2026-11-28",
 "修内核永远显示未就绪：判据不一致 + 测速卡死探针",
 list(
 new Entry("**修掉「内核永远未就绪」的根因**：`tick()` 判断的是 `subscribeUrl()`（只返回**第一条**订阅的旧接口），而界面用的是 `activeSub()`。选了第二条订阅时，`tick` 会判成「没配订阅」直接返回，内核永远不起。同一件事只能有一条真源，现已统一按 `activeSub()`。", "修复"),
 new Entry("**自动测速不再占用探针线程**：它要逐个节点发 5 秒超时的探测，7 个节点最坏 35 秒 —— 挂在探针线程上会把网关健康检查、图片上游、通知栏全部卡停，界面表现就是「开了但什么都没就绪」。现在改到独立线程，并加去重标记防止每轮探针都开一个新线程。", "修复"),
 new Entry("**状态行能自己说明问题**：原来只有「就绪 / 未就绪」两档，而进程拉起后要 1~3 秒现拉订阅才监听，这段窗口里被染成警告色、看着像坏了。现在分四档：未启用 / 启动中 / 就绪 / 启动失败（失败带原因）。界面也会每 1.5 秒自动刷新（离开页面即停）。", "优化"),
 new Entry("**文案按实际用途重写**：去掉「前提：设备要能访问 chatgpt.com（国内需代理）」这类要读者自己推演的话；状态行不再把 `http://127.0.0.1:17910` 这种内部端口摆在明面上，改成说清「能不能生图、走的是哪条通道」；上游好了但出网没通时，明确提示是通道的问题而不是上游坏了。", "优化"))));

// ══3.49 ════════════════════════════════════════════════════════
 versions.add(new Version("3.49", "2026-11-28",
 "多订阅 + 手动选节点；图片上游补齐 Android 根证书",
 list(
 new Entry("**订阅可以存多条**：设置页里加、删、选一条生效。为什么需要多条：免费机场的节点域名分钟级轮换，一条常态失效；而且不同机场能否到达 chatgpt 差异很大，留几条并排切比每次重新找订阅快。只拉当前选中的那条，不会因为存了五条就拖慢启动。", "新增"),
 new Entry("**可以手动指定节点**：设置页列出当前订阅的所有节点，点一下即切换并记住。手动选择**优先于自动测速** —— 自动测速只能反映当时连通性，而快的不一定能出图（实测 7 个节点里有 2 个延迟正常但到不了 chatgpt），所以一旦手动选了就一直用它，直到换掉或该节点消失。另有「改回自动」按钮恢复自动选最快。", "新增"),
 new Entry("**修掉图片上游的根证书缺失**：chatgpt2api 是 `CGO_ENABLED=0` 静态二进制，在 Android 上读不到 `/system/etc/security/cacerts`（那里是按 subject hash 命名的 DER 散文件），于是 TLS 校验必然失败，报 `x509: certificate signed by unknown authority` —— 看着像被中间人，实际只是没有根证书。现在会扫三个 CA 目录（含 Android 14+ 的 APEX 路径）聚合成证书池喂给 uTLS；非 Android 环境返回 nil 保持 Go 默认行为。", "修复"),
 new Entry("**修掉两个会让内核一启动就退出的问题**：一是生成的 YAML 漏了 `proxies:` 这个键（只写了缩进的节点行），内核报 `mapping values are not allowed in this context`；二是测速用了 `URLEncoder` 编码节点名，它把空格编成 `+`，而这是**路径段**不是 query，服务端不还原，导致所有节点测速恒为失败。", "修复"))));

// ══3.48 ════════════════════════════════════════════════════════
 versions.add(new Version("3.48", "2026-11-28",
 "内置代理内核：不装 Clash 也能出图，订阅填在设置页",
 list(
 new Entry("**应用内置代理内核**：把裁剪过的 mihomo（34.7MB，只留 vmess/http/socks 拨号）打进 APK，由前台服务托管成常驻子进程，图片上游的出口直接指向它。实测「c2a → 内核 → 日本节点 → chatgpt.com」**20 秒出一张 1402×1122 PNG**，全程不需要装 Clash、也不需要开 VPN。裁剪用 `no_zerotier no_easytier no_tailscale no_fake_tcp with_low_memory` 五个构建标签，47MB → 34.7MB（-26%）。", "新增"),
 new Entry("**设置页可填订阅链接**：内核启动时现拉订阅、只抽 `proxies` 段拼成极简配置（2~5 条规则），启动 4ms。为什么不直接用订阅原文：订阅里带 `GEOIP` 规则会触发 geodata 下载，而设备上 `github.com` 直连不通——**实测复现 3 次**会卡在「Can't find MMDB, start download」再也不动，端口永不监听。", "新增"),
 new Entry("**节点测速与自动选最快**：走内核自带的 `GET /proxies/{name}/delay` 逐节点探测，探测目标就是 `chatgpt.com` 本身（不是 google），避免「延迟很低但打不开目标站」的假阳性。内核起来后自动选一次最快，设置页也有手动按钮。实测一组 7 个节点里 5 个可用，延迟 438~683ms。", "新增"),
 new Entry("**网络出口三选一**：内置内核 / 外部 Clash / 直连。切换时会按「停上游 → 停内核 → 起内核 → 起上游」的顺序重启，避免上游握着到内核的旧连接。", "优化"),
 new Entry("**修掉一个隐蔽的编译陷阱**：图片上游的「走代理」代码曾**没有编译进二进制**（源码改了但产物是旧的），新旧二进制大小完全相同（都是 8323256 字节），只能靠搜符号 `proxy dial` 才能发现。现在这类改动一律用字符串搜二进制验证。症状是明明配了代理却仍在直连投毒 IP，报 `dial tcp ...connection timed out`。", "修复"))));

// ══3.47 ════════════════════════════════════════════════════════
 versions.add(new Version("3.47", "2026-11-28",
 "网关出站代理带自检，面板可直接填 Clash 端口",
 list(
 new Entry("**配了代理但端口不通时自动退回直连**：`proxy` 指向的地址会先 dial 探测一次（1 秒），连不上就打一条 WARN 并退回直连。为什么必须有这一层：如果照直走一个死端口，**所有**出站请求都会失败（连国内域名都失败，因为请求先发给那个不存在的本地端口）—— 用户看到的是“整个网关挂了”，而真相只是“Clash 没开”。", "修复"),
 new Entry("`proxy` 写进面板可写白名单：手机端向 `POST /admin/config` 提交 proxy=http://127.0.0.1:7890 就能让网关的出海请求走 Clash 的混合端口，**不必开 TUN**（其它 App 完全不受影响）。改完重启网关生效。", "新增"),
 new Entry("**新增 `/v1/images/*` 图片接口**：把生图请求反代到 `chatgpt2api`（ChatGPT 网页版 → OpenAI 图片接口），客户端用标准 OpenAI 生图格式即可，同时支持 `/v1/images/edits`（参考图）与 `/v1/files/` 取图。网关只做转发与鉴权换名（客户端 key **绝不**透给上游），上游没起时回 502 并说明原因，不影响 chat。实测免费号 **16 秒**出一张 1280×1280。", "新增"))
 ));

// ══3.46 ════════════════════════════════════════════════════════
 versions.add(new Version("3.46", "2026-11-28",
 "MonkeyCode 可在添加账户里导入 + 网关支持出站代理",
 list(
 new Entry("**MonkeyCode 能在「添加账户」里导入了**：登录向导新增平台卡，选站点（国内 .com / 国际 .net）后粘贴浏览器 Cookie 即可。服务端落盘前会先打一次 `/users/status` 验 Cookie，无效直接拒收 —— 不会把坏号塞进池子。邮箱/密码可选，只用于 Cookie 过期后走 `password-login` + PoW 自动换新会话。", "新增"),
 new Entry("**网关支持出站代理**：`config.json` 顶层 `proxy`（如 `http://127.0.0.1:7890`），配了之后所有出站 HTTPS 都走它。为什么必须显式配：Clash 的「系统代理」只改环境变量，而网关是原生 TCP + 自建 Transport，**不读**环境变量 —— 不配的话 Clash 开着也不生效（现象就是「代理开了但网关还是连不上」）。走混合端口时不必开 TUN，其它 App 完全不受影响。", "新增"),
 new Entry("**内置 VMess 客户端（实验，未对外暴露）**：`internal/vmess`，纯标准库实现 AEAD 与 legacy 两种请求头，KDF 用 v2ray 官方测试向量校验通过（`53e9d7e1…8892`），体积增量 0。**同一组节点用 mihomo 官方实现也是完全相同的失败点**，所以暂不接入任何入口，等参数确认后再开。", null))
 ));

// ══3.45 ════════════════════════════════════════════════════════
 versions.add(new Version("3.45", "2026-11-27",
 "账号页两级筛选 + 上游域紧凑化 + Qoder/MonkeyCode 双域拆分与签到",
 list(
 new Entry("**账号页筛选改成两级：平台 → 区域**。一级是 7 个平台（全部 / WorkBuddy / CodeArts / Trae / Qoder / MiniMax / MonkeyCode），选中 WorkBuddy 或 MonkeyCode 时第二行才出现区域（国内 CodeBuddy / 国际 WorkBuddy；国内 .com / 国际 .net）。单一区域的平台不出第二行 —— 那一行只会是「全部区域 + 孤零零一个选项」，只占地方。", "新增"),
 new Entry("**`/admin/accounts` 支持 `realm` 多值**（`?realm=cn,global`）。两级筛选里二级停在「全部区域」时，要把该平台下所有域一次拉回，否则用户选了一个平台却只能看到一半账号。过滤仍在服务端做，`count/total` 口径不变（不在客户端另做一套）。", "新增"),
 new Entry("**`monkeycode-intl` 成为独立域后，把散在六处的 realm 枚举全部补齐**：模型前缀解析、轮转前缀、`realm_totals`、两处 `realm_servable`。漏前缀的后果最贵 —— `monkeycode-intl:x` 会被解析成 `cn` 域，不报错、只是永远选错号池。新增一条“已知 realm 必须在每个枚举点都登记”的回归用例把它们绑在一起。", "修复"),
 new Entry("**总览「上游域」压高度**：8 个域原本格子 72dp 高、行距 8dp，总占高约 312dp，一张卡几乎一屏。改成 54dp 紧凑格（数值字号 28→18）+ 行距 4dp，总高约 228dp。**格子数、分组、顺序都不变，也不是滑动** —— 只把纵向空白收掉。", "优化"),
 new Entry("**补齐 MonkeyCode 两个域的配色与名称**：国内用橄榄系、国际用同族暗金（同色系不同明度，看得出是同一平台的两个站），域网格、账号卡片徽章、筛选器都能区分。", "新增"),
 new Entry("空池提示文案里 `Qoder` 被重了两次且缺 MiniMax / MonkeyCode —— 改成完整平台清单。", "修复"),
 new Entry("**Qoder 也拆成国内 / 国际两个域**（`qoder` = qoder.com.cn，`qoder-intl` = qoder.com / api1.qoder.sh）。归属按**凭据里的站点**判（设备码登录时写入的事实值），不按域名猜 —— 国内站 domain 是 qoder.com.cn，猜出来必是 cn。两个域的模型清单各自拉取、各自缓存：混用会让人选到另一个站打不通的名字。", "新增"),
 new Entry("**MonkeyCode 签到接进主「签到」动作**：本域是签到发积分模式（+100 积分/天 ≈ 50 万 token），不签等于该域每天额度是 0。验证码是 Cap.js 工作量证明（本地求解 41ms），全自动、无需人参与；已签过的号直接回「今天已签到」不再重复打上游。单号卡片走同一入口。", "新增"),
 new Entry("**存量账号的域归属按凭据自动纠正**：monkeycode 看凭据里的 `base`、qoder 看凭据里的 `realm`，加载时发现与落盘 `realm` 不一致就改并写回（日志留痕 `存量修复: realm A→B`）。这类错归属不会报错、只会静默选错号 —— 拆域前导入的两个 MonkeyCode 号正是因为都落在国内域，才让国际站模型恒定 503。", "修复"),
 new Entry("**「未配置」与「无可用」分开显示**：域格子在该域一个账号都没有时显示「未配置」（中性灰），有号但全冷却/停用才显示「无可用」。8 个域里常年有两三个是空的，混在一起会让总览随时一片告警、真故障反而看不出来。", "优化"),
 new Entry("**MonkeyCode 国际版模型不显示 —— 是两个真 bug**：① 模型前缀写死成 `monkeycode:`，国际站的条目全挂国内前缀，所以 `monkeycode-intl:` 一条都没有（模型广场自然看不到）；② 两个域各列一份同名模型，出现两条**完全相同**的 id。现在前缀取账号自己的域，两站各自 8 / 4 个，无重复。", "修复"),
 new Entry("**MonkeyCode 的工具调用接上了（prompt 级适配）**：它的建任务接口没有 `tools` 字段，工具清单只能写进 prompt。实测（2026-11-28，qwen3.8-flash）模型完全守约定：该用工具时输出一行 `tool_calls` JSON（工具名 + 参数对象），不该用工具时输出空数组；网关据此解析成标准 `tool_calls` 帧（`arguments` 是 JSON 字符串、`finish_reason=tool_calls`）。**解析失败一律退回纯文本，绝不假装调用成功** —— 假的 tool_call 会让客户端去执行不存在的工具，比失败更糟。", "新增"),
 new Entry("**MonkeyCode 卡片显示余额与签到**：余额走 `/wallet`（上游单位 0.001 积分，换算只在服务端做一处），点「余额」不再误打 WorkBuddy 上游。", "新增"),
 new Entry("**MonkeyCode 自动签到接进主「签到」动作**：实测国内号 `+100 积分`、国际号「今天已签到」。本域是签到发积分模式，不签等于每天额度是 0。", "新增"),
 new Entry("**思考链（reasoning_content）透出来了**：上游其实一直有推理 —— 事件是 `agent_thought_chunk`（实测一次提问 6 个 chunk、内容非空），而网关只取正文事件，等于把推理整个丢掉。现在流式走 delta、非流式走 message，模型广场也标「推」。", "修复"),
 new Entry("**模型广场的 MonkeyCode 模型带上能力标签**：`/v1/models` 给全部 basic 模型标 `supports_tool_call` 与 `supports_reasoning`（国内 8 个、国际 4 个）。之前这两个字段都没有，于是一个真能调工具、真有思考链的域在广场里看起来“什么都不支持”。", "修复"),
 new Entry("**模型广场打开变快**：① 上游目录缓存 60 秒→ 10 分钟，并让国内 / 国际两域**并行**拉取（原来串行等两轮）；② 列表改分批渲染 —— 一次只挂 30 张卡，剩下的点「显示更多」。120+ 个模型不再一次性量测，首屏不再发顿。", "优化"))));

// ══3.44 ════════════════════════════════════════════════════════
 versions.add(new Version("3.44", "2026-11-27",
 "接入 MonkeyCode 域 + 卡住取证",
 list(
 new Entry("**新增 `monkeycode:` 域**（长亭百智云 MonkeyCode）。与其它域形态都不同：认证是浏览器 **Cookie**（服务端 Redis session，固定 TTL、无 refresh），对话是**建任务 + WebSocket**（不是 SSE），事件里的 data 还是 **base64(JSON)**、上行 user-input 的 content 又套一层 base64。", "新增"),
 new Entry("**上游一次只能跑一个任务**：已有 processing 任务时再建返回 `code=10811`。所以该域的并发上限在池里锁成 **1**，一个号在跑就换号、全池占满才 503；包内遇 10811 还会自动清槽重试一次（防「流断了但任务没结束」把号永久卡死）。", "新增"),
 new Entry("**模型从上游目录动态拉**（不硬编码）：两站清单不同（CN 8 个、INTL 4 个），且只有 `monkeycode-basic/*` 这一档能跑；传其它模型不报权限错，而是流内回「模型不存在或无权访问」。`/v1/models` 里只列实际可跑的。", "新增"),
 new Entry("**接入方式**：`POST /admin/monkeycode/import {\"base\":\"cn|intl\",\"cookie\":\"monkeycode_ai_session=…\",\"email\":\"…\",\"password\":\"…\"}`。落盘前先打一次 `/users/status` 验 Cookie（无效直接拒收），顺带写一次余额；email/password 可选，只用于 Cookie 失效后自动换新会话。", "新增"),
 new Entry("**卡住取证**：每 10 秒打一次时间点，相邻间隔 >30 秒就写一条 `[stall] 时间跳变 Ns`。进程被 App Freezer 冻住时所有 goroutine 一起停摆、期间写不出任何日志，恢复后的时间跳变是唯一能留下的证据（也给出卡了多久）。日志进面板「日志」页。", "新增"),
 new Entry("同版实测（包级）：一句「只回复两个字」→ 回复「收到」，`used=35576`，扣 10.673 积分；同一 task 续轮第二轮只涨 **12** token（上下文由上游保留，可省掉每轮重传全文）。", null))
 ));

// ══3.43 ═══════════════════════════════════════════════════════════
 versions.add(new Version("3.43", "2026-11-27",
 "新增保活型无障碍服务（系统绑定，提升进程优先级）",
 list(
 new Entry("**新增 `WbAccessibilityService`**：无障碍服务由 system_server 持有 bind 连接 → 进程 importance 从 cached（adj≈200）升到 bound 档，**豁免 App Freezer**，被杀后系统还会自动重新绑定。这是系统给的绑定关系，不是保活黑科技。", "新增"),
 new Entry("**隐私边界**：`canRetrieveWindowContent=false`，`onAccessibilityEvent` 空实现 —— 不读屏、不拦截、不注入。系统设置里显示为「WB2Hub后台守护」，描述写明仅用于提升进程优先级。需在 设置→无障碍 手动开启一次；未开启时服务完全不运行。", "新增"),
 new Entry("**本机实测**（Honor / Android 14）：开启前退后台 adj=200；开启后 `dumpsys accessibility` 的 Bound services 出现该服务，退后台 adj=**100**（VISIBLE 档）。", null),
 new Entry("另记录两条环境因素：系统省电模式开启时会限制 CPU 频率；本进程退后台 RSS 曾达 **193MB**，系统 swap 已用 11GB/16.7GB，换页抖动是后台请求变慢的直接原因。内存治理（GOGC/GOMEMLIMIT）与 SSE 心跳放到下一版。", null))
 ));

// ══3.42 ════════════════════════════════════════════════════════
 versions.add(new Version("3.42", "2026-11-25",
 "修 MiniMax账号被误判成 CodeBuddy（号「消失」的真因）",
 list(
 new Entry("**签到完成后账号在面板上看不到了**。号没丢，是**被归到了错误的域**：落盘的 `auth.realm`是 `cn`，于是面板 MiniMax筛选里看不到它（看着像消失），而主签到还会把它的 token打向 WorkBuddy上游——必然401，然后喂进连败计数。", "修复"),
 new Entry("**根因是三处疏漏串成一条链**（新增一个「独立凭据段」的域时必须同时改三处，我漏了两处）：\n\n① `SetRealmForLogin`的白名单只收 cn/global/trae/qoder →传 `minimax`被**静默忽略**，realm落盘为空；\n② `BackfillRealm`的豁免名单也没有 minimax →下一次启动按 `domain=agent.minimax.cn`推断成 `cn`并持久化；\n③ `realmLocked`是「realm非空优先」→一旦写成 cn，凭据段的兜底分支**永远进不去**。\n\n（trae当年踩的是同型坑，注释里写着，我还是漏了。）", "修复"),
 new Entry("**四处一起修**：白名单补 `minimax`；`BackfillRealm`加 minimax豁免；`realmLocked`改为**凭据段优先**（段是硬证据，没有它根本发不出本域请求；realm字符串是软的、可被推断写错）；新增 `RepairMinimaxRealm`并在 `LoadDir`里对存量文件自愈落盘——**已经装坏的号重启后自动回到 MiniMax域**，不用重新登录。", "修复"),
 new Entry("顺带补两处面板口径：单号「余额」按钮在 MiniMax域改读签到面板（本域没有独立余额端点，积分就是余额），额度维度登记为账号级、单位登记为「无量纲」——积分是上游自有量纲，与 credit不同源，**不折等价积分**。", null),
 new Entry("新增4条回归测试（污染成 cn仍判 minimax / backfill不许改写 /白名单必须收 /自愈且幂等），并做了反向注入验证：把三处改回事故态，对应测试精确变红。", null),
 new Entry("**「卡片自己往下掉」的真因**：不是焦点也不是药丸尺寸——是**空 gap累积**。`render()`每新建一张卡就往 `listBox`里再 `addView`一个 `Ui.gap`间距视图，而回收卡片时只 `removeView(card.root)`，**gap没人删**。于是每切一次筛选 /每轮增量都攒下一批空 gap；过滤到只剩1个号时，那张卡就被前面十几个空 gap顶到页面底部（截图里就是这个现象）。\n\n修法：间距改用**卡片自己的 `bottomMargin`**（跟着卡片走，删卡即删距），并在 render末尾加一层防御——容器只允许装卡片本身，任何残留子视图直接清掉。顺带保留此前的 `setFocusable(false)`与横滑位置恢复（那两条治的是另一件事：点药丸时内容跳一下）。", "修复"),
 new Entry("**「签到不显示领了多少积分」**：回执现在带数字——`签到成功：第2天 +400积分` / `今天已签到：第2天（400积分已入账）`，并同时回 `points`/`day_no`字段；面板读不到面板数据时只退回不带数字的表述，**不编数字**。", "修复"),
 new Entry("**「刷新积分也没有用」+「卡片应该显示总余额」**：MiniMax域没有 credit，池里 `credits`恒为0，而界面只读 `credits` →永远显示0/—。更要紧的是：**它确实有余额端点**（我原以为没有，代码注释都写着「硬造一个 balance端点既不存在也没必要」——那是错的）。\n\n`POST /matrix/api/v1/commerce/get_membership_info {}` → `op_credit_summary.total_remaining_amount=\"771.248\"`。两个坑：**必须 POST**（GET是404 page not found）、金额是**字符串十进制**（直接 Unmarshal到 float64会失败）。\n\n现在卡片显示**积分总余额**（领800、用掉28.752 →显示771）；今日/本周已领只在弹窗里说明构成，避免「已领800」被读成「还能用800」。服务端把最近一次读数缓存进 `/status`（`signin_balance`），首屏就有数，不必等余额轮询轮到它；余额轮询的起点也改成按轮次轮转，避免末尾账号永远轮不到。", "修复"),
 new Entry("顺手核对「自动签到」：本域从一开始就接在主「签到」动作里（`MinimaxCheckinOne`），刚用任务接口实测触发了一轮，回执里是这个账号：`kind=already, message=day=2 points=400 claimed=true` ——也就是说每日签到确实会覆盖它，不需要单独的时点。", null))
 ));

// ══3.41 ════════════════════════════════════════════════════════
 versions.add(new Version("3.41", "2026-11-25",
 "面板接上 MiniMax：上游域卡片 + 筛选栏 + 登录向导",
 list(
 new Entry("**面板只列出 5 个域，缺 MiniMax**——上一版只做了网关侧。补完 8 个文件：\n\n• 总览「上游域」卡片：第 6 格（玫红，与靛蓝/绿/橙/紫/青五色都分得开），正好填上第三行原来留白的位置\n• 账号页筛选药丸：第 7 个（那条横滑栏已经在了，加项即可）\n• 模型页域筛选、调试页前缀识别、设置页前缀说明\n• 登录向导：新增 MiniMax 平台卡（国内站/国际站二选一，理由同 Qoder——选错区域的报错看起来像「账号有问题」）", "新增"),
 new Entry("**用量页新增一域口径**：MiniMax 标「签到积分」而不是「无积分」。它不是没有量纲，而是量纲不同——积分是上游自己的（每天签到 400），与 WorkBuddy 的 credit 不同源，**不折等价积分**（折算会得出一个看着可比、实际没有换算依据的数字）。", null))
 ));

// ══3.40 ════════════════════════════════════════════════════════
 versions.add(new Version("3.40", "2026-11-25",
 "新增 MiniMax 域：签到积分 + OAuth 自动续期",
 list(
 new Entry("**新增第 6 个上游域 `minimax:`**（MiniMax Code）。它比前几个域**更适合长期用**：官方 CLI 完全开源（MIT），协议不用逆向，登录走标准 OAuth 设备码 + PKCE，`refresh_token` 能自动续期——不需要人工重抓 cookie。", "新增"),
 new Entry("**签到是本域的可用性前置条件，不是锦上添花**：免费号只有签到积分（每天 400，第 4/7 天加码 1000，一周 4000，30 天有效）。积分用完当天，聊天接口 HTTP 仍是 200，但流里只回一帧 `50110:insufficient balance`。**实测对比**：签到前 SSE 1681 字节只有错误帧；签到（+400 积分）后 SSE 4001 字节、9 个 chunk，拼出正常回复。唯一变量就是签到。", "新增"),
 new Entry("**每个请求三个签名头，缺一个就是空 body 的 401**：`x-signature = MD5(unix秒 + salt + body)`、`yy = MD5(encodeURIComponent(签名URL) + \"_\" + body + MD5(ms) + \"ooui\")`。`yy` 绑定**完整 URL（含 query）**，所以参数顺序也是协议的一部分——代码里用字面量数组拼 query，绝不用会按键排序的 `url.Values`。", "修复"),
 new Entry("**签到与聊天不是同一套 query**：聊天 21 项（`browser_language=zh-CN`、含 `region=cn`）；签到签名 21 项 / 请求 20 项（`en-US`、无 region、签名串多一个 `op_ticket=undefined`，实际请求里 axios 会把它丢掉）。两套都**不带 access_token**（实测带不带都 200，选不带少一处泄漏面）。", "修复"),
 new Entry("**模型选择在「建会话」这一步，而且字段是对象**：`\"model\":{\"model_id\":\"MiniMax-M3\"}`。传字符串 `\"model\":\"MiniMax-M3\"` 直接 400（请求体解析失败），传 `model_id`/`variant` 顶层字段则被静默忽略（传不存在的值也 200）——用「不存在的模型名」当探针才分清哪一个是真字段。", "修复"),
 new Entry("**发消息必须换域名**：建会话在 `agent.minimax.cn`，发消息在 `agent-stream.minimax.cn`。打到 agent 域也能通，但那是另一个入口（能回话、不挂渲染工具通道），这种差异不报错，只在该出东西却没出时才暴露。", "修复"),
 new Entry("**能力字段只标实测过的**：两个模型（`MiniMax-M3.1-Flash` 上下文 1M、`MiniMax-M3` 400K）都**不声明** `supports_tool_call` / `supports_reasoning`——上游消息体是单条 content 字符串、没有 tools 字段，网关这一侧也还没工具通道，标了就是骗客户端（与 trae 不声明思考档位同一理由）。", null),
 new Entry("注：`refresh_token` 一次性轮换，并发刷新会把账号推进「access 过期 + RT 已废」的死局，所以续期与 qoder 同构——按 UID 单飞 + 等锁后双重检查。签到接入主「签到」动作（不另开时点）；积分单位与 WorkBuddy 的 credit 不同，**不回写**额度账本。", null))
 ));

// ══3.39 ════════════════════════════════════════════════════════
 versions.add(new Version("3.39", "2026-11-23",
 "后台优先级：常驻绑定 + 通知渠道提权",
 list(
 new Entry("**长时间运行后请求变慢、token 卡顿、偶发 TCP 失败**。不是内存泄漏，是**进程优先级太低**导致的换出。\n\n实测数据（`dumpsys activity processes` 的 Proc #0 行）：\n\n• 面板在前台：`fg +50 F/S/FGS` → oom_adj = **50**\n• 面板退后台：oom_adj = **200**\n• 全设备只有本应用一个 `+50`（带前台 Activity 的 App 是 0）\n\n`dumpsys meminfo` 显示本进程 **VmSwap 已达 45MB** —— 内存被换到 swap，每次访问都要 page fault 读回，这就是“越跑越慢”的直接来源。", "修复"),
 new Entry("**根因链条**：面板退后台 → MainActivity `onPause` 解绑服务 → `dumpsys activity services` 里 `bindings=空` → 系统认为“没有客户端要这个服务” → 进程降到 `PROCESS_STATE_CACHED_EMPTY` → 内存紧张时优先换出/杀掉 → **iAware LowMem 杀进程**（`exit-info` 里 `reason=2 SIGNALED`，`description=iAwareF[LowMem](fg-service)`，被杀时 RSS 99~157MB 不等）。", null),
 new Entry("**改动一：新增 `WbApp`（Application）持有常驻绑定**。绑定从“界面生命周期”改挂到“进程生命周期”——Application 活多久连接就活多久，`onServiceDisconnected` 还会自动重绑。这是让系统始终认为“有活跃客户端”的唯一稳定办法（Activity 会被销毁，Application 不会）。", "修复"),
 new Entry("**改动二：`MainActivity.onPause` 不再解绑**。原设计理由是“退到后台还占高优先级等于刻意对抗调度”，但实测把这个理由推翻了：解绑不是让系统“正常调度”，而是**降到比前台服务还低的 200 档**。本应用定位就是常驻网关，面板退后台不等于停止服务。解绑只保留在 `onDestroy`。", "修复"),
 new Entry("**改动三：通知渠道 `IMPORTANCE_LOW` → `IMPORTANCE_DEFAULT`**。渠道重要度是 ROM 判定“这个前台服务值不值得保”的输入之一，LOW 会被理解为“用户不太关心”。同时加 `CATEGORY_SERVICE`（常驻服务语义，避免被当过期通知降权）与 `FOREGROUND_SERVICE_IMMEDIATE`（Android 12+ 默认延迟最多 10s 才显示前台通知，延迟期间进程还没拿到 fg 态）。副作用：升级后系统可能弹一次通知，属预期。", "修复"),
 new Entry("**为什么不用 AlarmManager 心跳兜底**：查过系统配额（`dumpsys alarm`）——`min_interval=1分钟`、`allow_while_idle_quota=72/小时`，而当前 `standby_bucket=5`。经 AOSP 源码核对，**5 是 `STANDBY_BUCKET_EXEMPTED`（豁免档，最好的一档），不是 NEVER（50）**。之前我误读成 NEVER，据此设计的“6 天不拉起”结论是错的。EXEMPTED 下 standby 配额不构成约束，心跳优先级因此调低——先做零成本的优先级修复，观察效果再决定要不要加。", null),
 new Entry("注：这次没动 Go 侧内存。实测普通请求 30 次后 RSS 稳定在 23~29MB（不泄漏），`Net/http` 空闲连接也会回收。内存压力主要来自系统侧其他应用（实测 Operit 自身 1.8GB、B站 929MB、QQ 653MB，本应用仅 69MB 排十名开外）。", null))
 ));

 // ══3.38 ════════════════════════════════════════════════════════
 versions.add(new Version("3.38", "2026-11-19",
 "trae上下文窗口按模型实测修正（128K →最高512K）",
 list(
 new Entry("**trae四个模型的 `context_length`全是同一个131072（128K）**，而且这个数字来路不明。代码注释写着「上游 get_detail_param实测值（见 _trae_ref/trae_contract.md）」，但那份文档只记录了端点名，开头还明确声明「未实测的部分明确标注」——**里面根本没有这个数字**。生成它的 `EpModels = /api/ide/v1/get_detail_param`端点，全仓库只有定义、从未被调用过。", "修复"),
 new Entry("**实测结果：四个模型能力差一倍多，一个数字套四个模型本身就是错的**。用「大海捞针」测（在超长填充里藏一个7位数字，要求模型只回该数字——命中才算输入真的完整到达，不是「返回200就算成功」），超限判定用上游自己的报错 `4026 context length has exceeded the maximum limit`：\n\n• `Doubao-Seed-2.1-Pro`：260k ✅ /600k ✅ /667k ✅\n• `Doubao-Seed-2.1-Turbo`：260k ✅ / **333k ❌4026超限**\n• `seed-code-pro-0430`：260k ✅ /600k ✅ /667k ✅\n• `DeepSeek-V4-Flash-Official`：260k ✅ /600k ✅ /667k ✅\n\n同为 Seed-2.1的 Pro和 Turbo，一个能到667k、一个333k就挂。", null),
 new Entry("**新的取值**（原则：不超限 +留余量）：Pro `524288`(512K)、Turbo `260000`、seed-code-pro `524288`、DeepSeek-V4-Flash `524288`。DeepSeek官方虽标称1M，但实测只验证到667k，**不按未经实测的标称值填**。结构体新增 `ContextLength`字段，渲染处不再硬编码。", "修复"),
 new Entry("**顺带查到的官方数据**：Doubao-Seed-2.1系列官方标称 **256K**（火山引擎、百度百科、字节 Seed页一致）；DeepSeek V4 Pro官方标称 **1M**。这两个数字与实测的差距说明：TRAE客户端里那个「上下文窗口」是**可调配置**，不等于模型能力上限。", null),
 new Entry("**新增6条测试**，其中一条是专门补的输出层测试。起因是发现盲区：前4条只验证「数据表里有各自的值」，但渲染处若退回硬编码 `131072`，数据表测试依然全绿——**反向注入抓不到**。补的 `TestTraeModelListEmitsPerModelContext`直接比对 `modelList()`产出的 JSON，再注入 `131072`就会精确变红。另一条 `TestTraeContextRespectsMeasuredCeiling`在写的时候就抓到了我自己的错：Turbo填262144、DeepSeek填1048576，都超过了实测通过值。", "修复"),
 new Entry("注：trae的思考档位**不做**。实测 `low`/`high`/`max`/`none`/**`foo`**全部返回200，`reasoning_content`长度随机波动（47/86/169/119/70），上游完全忽略这个字段。对比 qoder传 `foo`会报枚举错——给 trae声明档位等于给用户一个假选择器。", null),
 new Entry("注：trae的 `max_output_tokens`仍未透出（cn/global都有）。这批模型的实际输出上限**尚未实测出来**，不编造，留待后续。", null))
 ));

 // ══3.37 ════════════════════════════════════════════════════════
        versions.add(new Version("3.37", "2026-11-15",
                "qoder 域思考档位透出（6 档）+ 出站档位归一化",
                list(
                        new Entry("**Qoder 的模型在 `/v1/models` 里一个思考档位字段都没有**，客户端因此不显示档位选择器。cn 域 49 个模型里 21 个有 `reasoning_supported_efforts`、global 25 个里 22 个有，而 qoder 12 个是 **0 个**，trae 4 个也是 0 个。用户看到的「workbuddy 能调、qoder 不能调」就是这么来的。", "修复"),
                        new Entry("**上游到底支不支持？实测证明它支持，而且是严格校验**。往 qoder 传 `reasoning_effort:\"foo\"` → 上游 provider_error，details 原文 `'reasoning_effort' must…`（枚举校验失败）；`extreme` / `off` / `disabled` 同样全被拒。**被拒本身就证明上游在读这个字段**——静默忽略的接口不会给你报枚举错。", null),
                        new Entry("**合法枚举是 6 档，不是 3 档**。逐值实测全部返回 200：`minimal` / `low` / `medium` / `high` / `xhigh` / `max`。此前界面只显示三档，是因为网关没声明，客户端只能按别的规则猜。默认档取 `high`——不传该字段时实测 `reasoning_content` 长度落在 high 组的区间，且与 cn/global 两个域的产品默认档一致。", null),
                        new Entry("**qoder 关不掉思考**。`off` / `none` / `disabled` 三个值上游一律拒绝（serde 枚举反序列化失败）。对比 cn 域 deepseek：传 `reasoning_effort:\"none\"` 实测思考 token = **0**，是真能关。这是两个域的能力差异，不是配置问题。", null),
                        new Entry("**补上出站归一化**（这一步不是锦上添花）：`normalizeReasoningEffort` 只挂在 cn/global 的 `prepareBody` 上，qoder 路径**完全没有档位归一化**。而 Operit 是按各域规则发档位的——同一份配置在 cn 域发 `none` 正常、切到 qoder 域就 400。新增 `qoder.ClampEffort`：合法值原样、`off`/`none`/`disabled`/`0`/`false` 收敛到最低档 `minimal`（用户意图是少思考，不是报错）、其它未知值回落 `high`。", "修复"),
                        new Entry("**档位表按域分开，不复用 upstream 那张**。`upstream.effortRank` 里 `off` 是 rank 0 的合法档，直接复用会把 `off` 当成合法最低档透传出去，qoder 直接 400。两个域的能力边界不同，各留一张表才是单一真源。", null),
                        new Entry("注：trae 域 4 个模型同样没有档位声明，但它的档位能力**尚未实测**，本轮不编——只有拿到上游真实枚举才写，不按模型家族推测。", null))
        ));

        // ══3.36 ════════════════════════════════════════════════════════
 versions.add(new Version("3.36", "2026-11-12",
 "qoder 流式首包出错时不再提前写头（105 可换号重试）",
 list(
 new Entry("**流式请求遇到 qoder 105 会直接暴露给客户端，且无法换号重试**。Operit 面板走 stream:true，上游偶发返回 `403 code=105 Login expired`。原实现收到 EventError 时**无条件 `ensureHead()`**：HTTP 200 + SSE 头已经发出去，此时网关既改不了状态码、也没法换号重试，只能把上游的 105 原样透给客户端。日志会连刷 `WARN: stream already started, cannot change status`。", "修复"),
 new Entry("修法：`wroteHead == false` 时**不写头**，直接返回 error 让主循环换号重试。关键事实是 `wroteHead` 只在 `ensureHead()` 里置 true，而 `ensureHead()` 只在首次输出时调用——所以 `wroteHead == false` **等价于「一个字节都没发给客户端」**，此时回滚完全安全，客户端甚至不知道第一次尝试失败过。已发过内容（`wroteHead == true`）仍必须就地发错误帧，否则换号会产生两段拼接输出（3.07 codearts 修过同一个坑）。", "修复"),
 new Entry("**105 到底是什么**：代码注释里有实测记录——判死时刻前后，同一 access_token 读积分 `/api/v2/quota/usage` 完全正常（Bearer 层是活的）；revive 后连打 6 次对话全部成功。所以 105 拒绝的是 **COSY 会话层**，那一层会自己恢复，属**偶发抖动**而非凭证失效。因此 105 归 `ErrServer`（换号重试，不计入判死）是对的，不该改成别死。", null),
 new Entry("**用户实测佐证**：同一个号 `01a13b53` 在报 105 之后，用 `stream:false` 打 `/v1/chat/completions` 返回 **HTTP 200 + 正常内容**；余额查询、签到也都成功。→ 号没坏，是流式路径的处理问题。", null),
 new Entry("**503 的提示文案会误导**。原文案是「account-level fault at upstream; **the gateway will rotate or disable this account**」——读起来像「网关会去处理」，但这条 hint 出现在**轮转全部失败之后**：网关早就处理完了，结果就是全挂。实测场景：global 域 4 个号全部返回 `14017 trial not yet activated`，用户看到「网关会轮转」以为在自愈，实际永远好不了。改成陈述最终事实 + 可执行动作：`all accounts hit account-level fault — rotation exhausted; check the upstream message, usually requires re-login or activating the trial on the official client`。", "修复"),
 new Entry("顺带把空池兜底文案也改具体：`no healthy account available in pool; check /status or retry later` → 补上「每个号都被禁用或在冷却」以及「去 /status 看是哪种、是否需要重登」。原文案的问题是池空最常见的两种成因（禁用/冷却）里，前者 retry 永远不会好。", null),
 new Entry("测试改成比对**常量本身**而不是写死的字面量。原实现把提示文案抄进断言里，导致「改文案就得改测试」——而文案是产品接口的一部分（用户直接看到），会经常微调。用 `NoHealthyAccountHint()` 比对，测的是「走哪条分支」，与措辞解耦。", null))
 ));
  
 // ══3.35 ════════════════════════════════════════════════════════
 versions.add(new Version("3.35", "2026-11-12",
 "修复晚上开机不补签：补跑判定只看日期不看槽位",
 list(
 new Entry("**晚上开机不会补签**。签到默认是**双槽位 [9点, 21点]**，但补跑判定写的是「今天有过任何记录 → 不补」。于是「9点签过 → 白天关机 → 22点开机」这条最常见的路径上，21点那次被永久丢弃，当天只签一次。原代码的理由是「进程今天活着，nextWake 会覆盖后续槽位」——**这个理由是错的**：nextWake 只覆盖未来槽位，而 22 点开机时 21 点已经过去了，没人会补它。", "修复"),
 new Entry("修法：按**槽位先后**判断而不是按日期。记 `今天|9` 而目标 21 点 → 9 < 21 且 21 点已过 → 补；记 `今天|21` 而目标 9 点 → 21 >= 9 → 不补（防重复）。同时保留「目标槽位必须已到点」这道闸，否则 12 点开机就会去补 21 点那次。", "修复"),
 new Entry("**为什么旧测试没发现**：原有 `TestSlotMissedFalseWhenTodayRecordedOtherHour` 用的是「21点跑过 → 检查0点」，这个组合在**新旧两种语义下都返回 false**，所以它一直绿着。补跑逻辑真正该守的场景——「早槽位跑过、晚槽位待补」——从来没被覆盖。新增 7 条测试专门盖这块，并做了反向注入验证：把判定改回旧语义，`TestSlotMissedSameDayLaterSlot` 精确变红。", null),
 new Entry("测试还有个坑：`day()` 内部用 `t.In(cstZone)` 取自然日，而第一版测试用 `time.Local` 构造时刻。机器时区不是 CST 时，同一天会被判成不同日，导致 3 条测试假红。改成统一用 `cstZone` 才稳定。", null))
 ));
  
 // ══3.34 ════════════════════════════════════════════════════════
 versions.add(new Version("3.34", "2026-11-08",
 "trae积分额度可显示 + 等价积分不再虚高",
 list(
 new Entry("**等价积分虚高 7.8 倍**。等价积分 = token × 单价，而单价只能从 cn/global 反推——那是唯一「同时给 token 和 credit」的域。但 cn 的 token 是**上游计费依据**（credit 按它线性扣），qoder/trae 的 token 只是用量统计（真实限制是每日次数或积分包），两者没有换算关系。拿 cn 的单价去折 qoder 的 token，得到的不是估算，是凭空造：实测 trae/qoder 合计 338 万 token 被折成 40,748 等价积分，而同期 cn/global 真实积分消耗只有 5,190。现在 qoder/trae/codearts 一律不折算，如实显示「无积分量纲」。", "修复"),
 new Entry("等价积分**不会**写进 credit 字段——credit 是上游原文，必须原样保留；等价积分是派生量，只走 equiv_*。两条线不许交叉。", null),
 new Entry("**trae 的额度条永远是空白**。根因不是没数据：`trae.QueryEntUsage` 走 /ent_usage 端点能拿到真实的剩余积分（实测三个号 1899 / 3300 / 0），但分母丢了——解析时只算 `credits_limit - credits_amount` 存下余额，把 `credits_limit` 本身扔了。没有总额就算不出占用率，界面只能空白。现在 `EntUsage` 同时输出 `Limit`，一路透到 `/status` 的 `credits_limit`，面板按账号累加作为分母。", "修复"),
 new Entry("**trae 被归错计量单位**。原来标成 `UnitRequest`（请求次数），而 `DefaultLimitForRealm` 对它是返回 0 的——于是「有真实积分却按无分母处理」。新增 `UnitCredit` 单位，trae 改用它。注意与 qoder 的区别：qoder 上游**不给**积分余额（`qoder.Usage` 只有 token、无 credits 字段），所以 qoder 仍是 `UnitNone`，不能编。", "修复"),
 new Entry("额度写入改成 `SetCreditsWithLimit` 成对写。只写余额会让面板拿不到分母；传 0 会**清空**旧总额——否则一个号从付费降到免费后，面板会拿陈旧分母画出一个永远填不满的条，比不显示更误导。同时钳制 `credits <= limit`，防止上游活动赠送越界时画出 >100%。", "修复"),
 new Entry("4 条单元测试覆盖成对写入 /越界钳制 /清零 /单位正确，并做了反向注入：去掉 `e.creditsLimit = limit` 与去掉钳制块，测试都精确变红。（第一版注入没生效——锚点里的 tab 与空格不匹配，误判成「测试有效」，重做后才验证到位。）", null))
 ));
  
 // ══3.33 ════════════════════════════════════════════════════════
 versions.add(new Version("3.33", "2026-11-01",
 "qoder自动续期的真根因：签到绕过单飞锁",
 list(
 new Entry("**★签到路径绕过了 qoder的单飞锁（这才是自动续期失败的根因）**。qoder的 refresh token是**一次性轮换**的——换一次旧 RT立刻作废，上游还有反重放（复用已消费的 RT会把整条链作废，账号从此恒401）。但签到路径原来直接裸调 `qoder.Refresh`，只有对话路径有 per-UID锁。签到任务与对话请求并发时，两边各拿同一个旧 RT去换：第一个成功，第二个必然失败，并把账号推进「AT过期 + RT已废、只能重登」的死局。现在把「锁 +等锁后双重检查 +落盘失败仍返回可用凭据」下沉为包级 `qoderRefreshShared`，**对话 /面板签到 /自动签到三条路径共用同一把锁**。", "修复"),
 new Entry("**签到失败却显示「当前积分：-1」**。`-1`不是真实积分，是「本次没拿到余额」的哨兵值，被当成正常值打了出来（3.19修过「字段缺失」那一半，漏了「字段存在且值就是 -1」这一半）。签到因 token过期失败时上游返回的正是这个形态，于是弹窗读起来像积分被扣成负数。现在负数一律按「本次未读取」显示，且不据此做任何「免费号」推断。", "修复"),
 new Entry("**签到失败仍写「签到完成」**。标题在替失败背书——正文的「签到结果」才是 TOKEN_EXPIRE错误串。现在按实际结果分三档：签到失败 /签到（今天已签）/签到完成。", "修复"),
 new Entry("**签到前刷新 token的失败被静默吞掉**。`qoder_checkin.go`两处（面板单号 +自动签到）都用 `if …; err == nil`直接丢弃了 refresh错误，于是「刷新被拒 +旧 token已过期」这种组合只给用户一句 TOKEN_EXPIRE，看不出根因是得重新登录。现在刷新失败会写进结果和日志。", "修复"),
 new Entry("三条路径必须共用同一把锁，这一点有测试守着：`qoder_refresh_shared_test.go`断言同一 uid拿到同一把锁、不同 uid不共用、并发进入时临界区同时只能有1个 goroutine。第二版才有效——第一版临界区只有两次 map操作，反向注入「每次新建锁」时测试仍然绿，因为8个 goroutine抢锁的窗口太短来不及重叠；在临界区里加1ms停留后，「锁失灵」才变成稳定可观测的事件。", null))
 ));
  
 // ══3.32 ════════════════════════════════════════════════════════
 versions.add(new Version("3.32", "2026-10-31",
 "额度分母只算可用账号 + ETA不再虚构 +网关版本号修复",
 list(
 new Entry("**停用账号被算进了分母**。`realmTotal`原来是「该域全部账号数」，但 disabled（永久判死）和 manualDisabled（运维摘除）的号**永远不会消耗额度**，把它们算进「合计上限」会让百分比虚假偏小：cn域6个号里2个停用，等于凭空多出400M上限，界面显示57%（1.2B分母），实际可用只有800M、真实占用85%。改法：分母改用 `acctUsable()`判定后的可用账号数，停用号不参与；账号列表仍列全，停用号标「已停用 /已停用·手动」。", "修复"),
 new Entry("额度弹层的口径现在写明「该域共 N个可用号（另有 M个已停用）」与「单号额度200M × N个可用号（M个停用不计）」，界面上可自行核对，不用猜。", null),
 new Entry("**故意不排除限流中/熔断中/连败降权的号**。这三类是临时态（到点自动回池），排掉会让百分比虚高，比不算更糟。判定只看 `disabled`与 `manual_disabled`两个持久位。", "修复"),
 new Entry("**ETA在无可调度账号时不再瞎算**。「预计还能用7h45m」原先是用窗口历史平均速率推的，但当可用号全在限流（或全停用）时，没有任何号能继续消耗，这个数字纯属虚构。加两道闸：可用账号数为0、或可用号全部在限流 →不推算，文案改为「无可用账号，不估算」/「可用号均在限流，不估算」。", "修复"),
 new Entry("**首页网关版本一直显示2.42**。`cmd/server/main.go`的 `serverVersion`常量硬编码在2.42没跟过版本（源码注释里明明写着「改版本号时四处一起改」，实际长期漏掉这一处）。它与 APK的 versionName是两条独立的数据源，所以面板显示2.42、APK是3.31，排查问题时容易误判「看的是不是同一个版本」。已改为3.32。", "修复"),
 new Entry("介绍页最近版本数5→8（现在是3.33~3.26）。原来5版窗口太窄，一有新版本就会把「UA为什么改」「那个头要不要发」这类常回看的根因挤出去；折叠行只占一行高度，多3版几乎不增加视觉重量。", null),
 new Entry("说明条（「注」）现在紧跟它所解释的那条改动下方，而不是堆在版本末尾——原来堆在最后，读完4条改动才看到口径说明，指代关系容易断。", null))
 ));

 // ══3.31 ════════════════════════════════════════════════════════
  versions.add(new Version("3.31", "2026-10-31",
   "X-CodeBuddy-Request A/B 实测：非必要",
   list(
    new Entry("**实测结论：`X-CodeBuddy-Request` 不是必带闸门**。A组（发头）与 B组（不发头）在 cn域连续3次、global域连续2次、模型列表全部返回200，无403、无风控提示。我们注释里写的「所有 API请求必带（D1）」在当前上游版本上不成立。", "修复"),
    new Entry("**A/B只做一个域不够**：上一轮只测了 cn域单次，命中200就差点下结论。这轮补了 global域（WAF策略本来更严）和连续多次，才能排除「偶发放行」。", "修复"),
    new Entry("**开关是否真生效，必须有独立证据**：A组和 B组都返回200，光看响应分不出差别。加了启动日志 `[upstream] omit_codebuddy_request=...`，确认配置确实到达出站客户端，否则这次 A/B等于自己证明自己。", "修复"),
    new Entry("**发现一条伪测试**：头校验断言原本用 `req.Header[\"X-CodeBuddy-Request\"]` 直接索引 map。Go的 header名会被规范化成 `X-Codebuddy-Request`（CodeBuddy→Codebuddy），所以原样 key永远取不到，断言恒为真。换成 `Get()` 后，反向注入能精确报出 chat/refresh/billing 三条路径。", "修复"),
    new Entry("注：该头**保留默认发出**（与官方客户端一致），开关 `upstream.omit_codebuddy_request` 只用于排障。其余五项对照改动（补三个 Chat头、身份族三头、去 `wb2a-`前缀、三档头族分层）**全部不做** —— 没有找到任何上游校验这些头的证据，而 UA是唯一有硬证据（code=12403）的。", null))
   ));
  
  // ══3.30 ════════════════════════════════════════════════════════
 versions.add(new Version("3.30", "2026-10-30",
  "出站 UA 对齐官方5.9.2",
  list(
   new Entry("**出站 UA版本落后一个代际**：从 WorkBuddy/5.5.4 + CLI/2.137.1更新为 WorkBuddy/5.9.2 + CLI/2.165.0（对齐官方 WorkBuddy Desktop5.9.2分发包）。上游有一条专门的 UA门禁（code=12403，msg=check ua, get coding copilot version error），版本段对不上会被判为非官方客户端。", "修复"),
   new Entry("**登录链路的 UA一直是错的**：`admin_login.go`里硬编码 `WorkBuddy/5.5.4 WorkBuddy/5.5.4 CLI/5.5.4` ——把桌面端版本号复制到了 CLI段，而 CLI是2.x版本号。这可能早就该报错了，只是登录链路的上游校验更松。现已与主链路统一为 `WorkBuddy/5.9.2 WorkBuddy/5.9.2 CLI/2.165.0`。", "修复"),
   new Entry("注：这次只改了 UA，没有动头族。对照同源的另一个优化分支（dsh-workbuddy-panel），它还改了三处我们没做的：①加 `X-Agent-Type` / `X-Agent-Runtime` / `X-Private-Data`三个 Chat头；②`prompt_cache_key`去掉 `wb2a-`前缀改纯32位 hex；③按「主进程 / CLI /渲染进程」三档分层发头。其中「去掉 `X-CodeBuddy-Request`」这一条**我们没跟**——我们的注释写它是「风控闸门头，所有 API请求必带」，两个分支的说法直接矛盾，需要有实测依据才能动。", null))
  ));
 
 // ══3.29 ════════════════════════════════════════════════════════
 versions.add(new Version("3.29", "2026-10-26",
  "额度分母按域区分 + qoder免费/计费分档",
  list(
   new Entry("**额度分母按域区分：qoder/trae 不再套用200M**。五个域的计量单位根本不同：cn/global 是 token、每账号200M（实测）；codearts 是 token、**500万/月**（华为云官方定价页·体验版）；**qoder 不是 token** ——分免费档（不扣积分、限今日对话次数）与计费档（按 credits 扣）；**trae 是请求次数**（国际版10快速+50慢速/月，国内版动态）。所以 qoder/trae 不给 token 分母，只显示已用量。旧版给所有域套200M，于是 qoder 显示「已用3.5M / 额度200M =1.75%」——分子分母来自两个不同的域，那个百分比毫无意义。", "修复"),
   new Entry("**qoder 模型分免费档与计费档，面板按模型区分**。上游 /v1/models 里每个 qoder 模型带 price_factor（我们叫 credit_rate），实测14 个模型：**dfmodel（DeepSeek-Flash）与 qfmodel（Qwen3.8-Flash）=0 → 免费档**，不扣积分、限每日对话次数；其余按积分计费：gfmodel/mmodel0.1、efficient0.3、auto/qmodel_38max/dmodel0.5、kmodel/gmodel0.8、kmodel_latest1、ultimate2、cmodel4、smodel **8（最贵）**。这些数字是上游原字段，比任何公开文档都准。", "新增"),
   new Entry("注：credit_rate 是价目因子不是额度 ——它告诉你「这个模型怎么扣」，但不告诉你还剩多少（上游不公布每档的 credits 总额）。所以面板只拿它做免费/计费分类，不拿它算百分比。模型清单走缓存（/v1/models 填充），/status 顺带异步预热，否则冷启动直接进模型广场会看到 billing=unknown。", null))
  ));
 
 // ══3.28 ══════════════════════════════════════════════════════════
 versions.add(new Version("3.28", "2026-10-25",
 "tok/s修复 +按域区分限流维度",
 list(
 new Entry("**吞吐(tok/s)有假读数**：见过两万多的数值，而真实模型是20~100。两个独立缺陷叠加：" +
 "①分母 `genSecSum`没持久化，而分子 `completion_tokens`持久化了 ——重启后分子还在、分母归零，tok/s恒为0；" +
 "②分母取「总耗时 − TTFB」，流式快返回时只剩几十毫秒，而 token数仍是完整一包 →几千 token ÷0.05s就是假的几万。" +
 "修法：分母一并落盘；单次样本短于100ms直接丢弃不进分母；最后再加一道超过300归零的护栏 ——宁可不给，也不给假数。", "修复"),
 new Entry("**各域的限流维度不一样，之前全按「模型级额度」处理了** ——这是额度面板口径错乱的根源。实际契约：" +
 "· **cn / global** —模型级。429原文明确「可切其它模型继续用」，且上游给确切重置时刻；" +
 "· **codearts** —模型级（官方文档明确「按模型独立计算」），但是 **5小时 +7天双滑动窗口**：整点释放最早一小时、次日00:00释放最早一天，不是到点一次性满血；" +
 "· **qoder** — **账号级**（QPS / RPM /并发会话三重）。换模型**没用**，换账号才有效；重置是逐次给 Retry-After秒数，没有固定钟点；" +
 "· **trae** —混合：配额型是账号级，第三方模型的 RPM透传是模型级，要看具体报错才能分清。", "修复"),
 new Entry("按上表重建记账口径：只有**模型级**的域把撞墙记进 (账号,模型)账本；**账号级**的域（qoder）不记 ——记进去会让人以为换个模型就好了，实际白试。" +
 "另外，之前只有业务码6004才记账，导致 codearts那种「模型级但码不同」的限流一条都没进账本。判据已从「业务码」改成「域维度」。", "修复"),
 new Entry("额度弹层新增一行「限流维度」：账号级的域会明确写「换模型无效」，不再让人照着全局经验乱试。", "优化"),
   new Entry("**qoder / trae / codearts三个域的额度条一直是空的** ——模型广场里只有 workbuddy的模型有。" +
   "根因：建账本时只在 cn/global那两条路径上记了账，这三个域各有独立 handler，" +
   "从来没调过记账函数。它们的用量只在 /v1/stats那一侧有，额度账本是另一条链路。" +
   "修法：把记账收到 chatStat.done() ——那是唯一同时覆盖五个域、" +
   "流式与非流式、成功与错误的公共汇合点。同时删掉 cn/global那两处旧调用（否则会双计）。" +
   "模型名要转成裸名再入账：账本按 (账号,裸名)建键，而请求里是带域前缀的 id，" +
   "不转的话模型广场按 id永远查不到——这和3.25那个键名 bug是同一类坑。" +
   "护栏：没观测到 usage不记账（记0会把「没测到」写成「用了0」）；" +
   "completion_tokens缺失时（-1哨兵）只记 prompt部分，不把负值写进账本。", "修复"),
 new Entry("注：各域的具体阈值（QPS / RPM /每日额度）上游都不公开发布，流传的数字互相矛盾。所以本版只固化**维度**（能否换模型绕过、窗口什么形状），不写死阈值 ——写死一个猜的数比不写更糟。", null))
 ));
 // ══3.27 ══════════════════════════════════════════════════════════
 versions.add(new Version("3.27", "2026-10-25",
  "额度改按每账号200M算 +删除附加密钥与内网穿透",
  list(
  new Entry("**额度上限改成「每账号200M×账号数」，不再靠撞墙反推**。旧的「撞6004那一刻的窗口累计 =上限」被实测证伪三次：" +
   "①某账号在窗口只剩约1小时时撞墙，当时累计只有200多万 →上限被定成2.9M，" +
   "而它真实日用量是千万量级，差30倍 ——截图里「已用量 /合计上限 /100%」" +
   "三个数字互相矛盾，就是这次错误定标的直接后果；" +
   "②另一个账号用了数千万**没撞墙** →真实额度远大于那次定标值；" +
   "③各账号的窗口起点本来就不同（有的快到重置、有的刚开一天），" +
   "累计值根本不可比。现在分母 =单号额度 ×该域账号数，分子 =全账号合计已用。" +
   "两个数口径一致，百分比才敢给。", "修复"),
  new Entry("**窗口边界改成每天中午12:00（UTC+8）**，不再是「首次请求 +24小时滚动」。实测发现不撞429时用量在每天中午12点归零，所以窗口起点取最近的12:00。" +
   "撞了429且上游给了 reset_at时，用那个时刻当窗口终点 ——" +
   "这样「12点之后才触发的429」天然不含12点之前的用量。" +
   "旧口径下每个号各有各的窗口起点，正是「同一模型不同号不可比」的根源。", "修复"),
  new Entry("**新增「额度上限」设置卡**（设置 →高级设置 →额度上限）。三档：" +
   "· **固定**（默认）恒用每账号200M，最稳；" +
   "· **动态调整**取最近5次429参考值的平均，但只在容差外才采信 ——" +
   "落在200M±10M内视为测量误差仍用200M，低于190M直接丢弃" +
   " （那多半是频率限制，不是额度耗尽）；" +
   "· **手动设定**直接填一个数，覆盖前两档。" +
   "容差和采样次数都可改。改完即时生效，不用重启网关。", "新增"),
  new Entry("**额度弹层列出该域全部账号**，没请求过的也显示（用量为0，标「未使用」）；账号列表**单独限高可滑动**（240dp），账号再多也不会把「关闭」按钮顶出屏幕。" +
   "主视觉改成全账号口径的百分比，`已用`与 `合计上限`同口径，" +
   "并多出一行 `单号额度 ×N个号`让你一眼看出分母怎么来的。", "优化"),
  new Entry("**删除「附加密钥」整个功能**。它实现的是「给别人发独立密钥，" +
   "各自设每日额度/限速/模型白名单」。实际部署里从未配置过（零条），" +
   "而它把鉴权路径从一个常量时间比较，扩成一条带锁、带落盘、带跨日清零的快路径。" +
   "删掉后 `/v1/*`的鉴权收回成单一真源：只比对主密钥。" +
   "**注意：若曾发出过密钥，升级后立即失效**。", "删除"),
  new Entry("**删除「内网穿透（frp）」整个功能**。连带删掉 App内的 frpc内核 ——" +
   "它16MB，占包体将近两倍，是唯一需要额外预编译二进制的东西。" +
   "APK从9.5MB降到约3.4MB。构建也不再依赖 `FRPC_SO`环境变量" +
   "（那个变量漏设就静默丢内核，是历史事故来源）。", "删除"),
  new Entry("注：额度数值上游从不公布，200M是**实测推算值**" +
   "（该服务若干账号合计约900M token时触发限额 ⇒平均每号约200M）。" +
   "它不是官方文档数字，所以做成了可改的配置而不是写死的常量。", null)
 )));
 // ══3.26 ══════════════════════════════════════════════════════════
 versions.add(new Version("3.26", "2026-10-25",
 "额度弹层按 M3重排 +补齐漏掉的账号",
 list(
 new Entry("**额度弹层显示不全账号**。两个独立原因：" +
 "① `global:deepseek-v4.1-flash`少列了一个号 —— " +
 "它撞过6004但 `quota_usage`是空的（限流发生在账本上线之前，旧进程没记账）。" +
 "后端修：撞6004时**即使账本不存在也建一条**，把「被限过」这个事实记下来；" +
 "前端也兜一层，从 `rate_limited_models`补齐。", "修复"),
 new Entry("② `cn:deepseek-v4.1-flash`只显示一个号 ——但它**确实只有一个号用过**" +
 "（其余号从没请求过这个模型）。这不是 bug，是数据事实。" +
 "但弹层现在会明说「该域共N个号，其中M个有记录」，不再让人误以为账号丢了。", "修复"),
 new Entry("**弹层界面按 Material Design3重排**（上一版被说「有点丑」）：" +
 "①百分比做成28sp大号数字（其余降为12sp说明），让眼睛有落点 —— " +
 "上一版所有信息一个字号，不知道该看哪；" +
 "②自绘标题（18sp bold）+副标题（域名·账号数），不再用系统弹窗那个偏小的 title；" +
 "③总览用一块带底色的容器分组，M3用色调分层而非纯留白；" +
 "④口径明细改成一行一项、标签定宽78dp，右边缘对齐（原来用 `\\n`拼字符串，行距和缩进都不可控）；" +
 "⑤账号排序：限流中的最前，其余按百分比降序。", "优化"),
 new Entry("**百分比口径修正**：分子只用「已采样」账号的已用量，" +
 "与分母（已采样账号的上限）口径一致。之前混用会算出1523%这种假读数。", "修复"),
 new Entry("注：`realmTotal`记录该域账号总数，弹层据此显示「N个号 ·M个有记录」，" +
 "把「没数据」和「账号丢了」区分开。", null)
 )));

 // ══3.25 ══════════════════════════════════════════════════════════
 versions.add(new Version("3.25", "2026-10-25",
 "额度入口不显示的键名 bug",
 list(
 new Entry("**额度入口一个都不显示**。根因是键名不一致：" +
 "后端 `quota_usage[].model`是**裸名**（`deepseek-v4.1-flash`），" +
 "而模型页的 id是 `global:deepseek-v4.1-flash`。" +
 "拿 id去查裸名建的 map，永远查不到。" +
 "修法：聚合时把账号的 realm拼上去（`realm + \":\" +裸名`），" +
 "与 `/v1/models`的 id格式对齐。", "修复"),
 new Entry("**不能只用裸名做键**：同一个裸名会**跨域重复** ——" +
 "`cn:deepseek-v4.1-flash`和 `global:deepseek-v4.1-flash`是两个独立额度" +
 "（限额是模型级且按域的）。只按裸名聚合会把两个域混成一个数，" +
 "百分比直接失真。必须 `域:裸名`才是唯一键。", "修复"),
 new Entry("注：这个 bug只在**真机上**才暴露 ——单测里没有跨域的模型数据，" +
 "键名对齐与否看不出差别。装机后点开模型页才发现99张卡一个入口都没有。", null)
 )));

 // ══3.24 ══════════════════════════════════════════════════════════
 versions.add(new Version("3.24", "2026-10-25",
 "额度改成蓝字入口 +删账号卡冗余摘要",
 list(
 new Entry("**账号卡片右上角的用量摘要删掉了**。原来在余额下面塞一行" +
 "`deepseek-v4.1-flash限流` / `68%`，问题是：展开区里**已经有**「限额模型」" +
 "和「成本台账」两行说同一件事，卡片头再显示一遍就是三处重复；" +
 "而且它只挑一个模型显示，其余的看不见，反而误导。" +
 "额度统一收到模型页（聚合视角 +可查各账号）。", "修复"),
 new Entry("**额度入口改成和「查看完整参数」一样的蓝字链接**。" +
 "上一版把额度做成独立区块（标题+摘要+进度条+展开），占三四行；" +
 "而99个模型里绝大多数没采样，结果是「大部分卡片额度区块是空的、" +
 "少数有数据的又特别高」，列表节奏全乱。" +
 "改成一行蓝字 `额度68%（1/3号） ›`，点开是弹层。" +
 "视觉与「查看完整参数」一致，用户不用学两套交互。", "优化"),
 new Entry("**上下文改回规格行**。上一版把它挪到卡片标题行右侧（显示成 `1M`），" +
 "但没有「上下文」三个字，看不出是什么数；而且和输出上限/倍率分了两处，" +
 "比较时要上下找。现在规格行恢复 `上下文1M ·输出64K ·0.69`。", "修复"),
 new Entry("**额度详情用弹层而不是卡片内展开**：卡片内展开会把列表撑高，" +
 "展开一个就得滚动才能看到别的模型；弹层是临时视图，看完即走，不影响列表布局。" +
 "弹层内容按「总览 →各账号」排，账号行按已用量降序（谁在吃额度一目了然）。", "优化"),
 new Entry("注：额度入口只在**有账号发过该模型的请求**时才出现；" +
 "没数据的模型不显示这个入口，不占位。", null)
 )));

 // ══3.23 ══════════════════════════════════════════════════════════
 versions.add(new Version("3.23", "2026-10-25",
 "额度聚合搬到模型页 + Free 提示纠错",
 list(
 new Entry("**「Free 版无签到资格」这条提示是错的**，已删。" +
 "实测证据（2.43）：CN Free 号的 campaigns 里**确实有** CLAIM_BENEFIT 活动" +
 "（活动列表里确实有 CLAIM_BENEFIT 项），Free 号能签到。" +
 "签不到的真实原因通常是「今天已领」或「活动未开放」，" +
 "这些在签到结果的 message 里，不在 plan 上。" +
 "旧文案把一个套餐名硬说成资格判断，属于**用代理指标代替事实**。", "修复"),
 new Entry("**额度聚合从账号页搬到模型页**。原来在账号展开区逐模型列用量，" +
 "要回答「这个模型整体还能用多少」得挨个账号展开看；" +
 "几十个账号 × 每个几个模型 = 一堆碎片，拼不出全局。" +
 "现在每个模型卡下方有「本窗口额度」块：一行摘要 + 总进度条，" +
 "点「展开」看各账号明细（按已用量降序，谁在吃额度一目了然）。", "优化"),
 new Entry("**摘要里同时给绝对值而不是只给百分比**：" +
 "「2 个号 · 已用 1.2亿 / 上限 2.9千万（1/2 已采样）· 19:57 恢复」。" +
 "因为分母只覆盖部分账号时百分比会失真 —— 3 个号里只有 1 个采到上限，" +
 "合计百分比就会虚高。给绝对值让用户自己能判断口径。", "新增"),
 new Entry("**总进度条的分子分母口径必须一致**：只累加**已采样**账号的" +
 "已用量作分子、已采样账号的上限作分母。混用（分子用全部账号、分母只用已采样的）" +
 "会算出超过 100% 的假读数。", "修复"),
 new Entry("**ETA 用合计口径重算，不能把各账号的 ETA 相加** ——" +
 "账号是并行消耗的，总剩余时间取决于「总剩余额度 / 总速率」，" +
 "不是各账号剩余时间之和。", "修复"),
 new Entry("**模型卡片标题行右侧直接显示上下文长度**，" +
 "不用点进详情才能比较。只放这一个数：标题行空间有限，" +
 "塞三个会把模型名挤到换行；输出上限和倍率留在下面那行。" +
 "同时删掉规格行里重复的「上下文」——同一个数出现两次会让人怀疑是两个不同的值。", "优化"),
 new Entry("**额度与健康度分开拉、分开判重**：stats 15s 刷新是为了心跳实时性；" +
 "额度一次请求才动一次，60s 足够 —— 15s 拉一遍 /admin/accounts" +
 "（遍历全部账号 + 各自 quota_usage）纯属浪费。" +
 "混在一个指纹里会让任何一边变化都触发全量重绘。", "优化"),
 new Entry("注：额度块只有**发过请求的账号**才会出现。没数据就不显示，" +
 "比显示「已用 0 · 未采样」干净。", null)
 )));

 // ══3.21 ══════════════════════════════════════════════════════════
 versions.add(new Version("3.21", "2026-10-25",
 "单账号限额预测 + 按域汇总 + 性能指标",
 list(
 new Entry("**上游从不公布额度数值**。查遍官网/文档/社区，搜到的「每天 2000 万 /" +
 "4000 万 / 8300 万」互相矛盾，且多数说的是新用户注册赠送总额，不是日额度。" +
 "网关自己的实测数据（**3 个 global 号合计**）：`global:deepseek-v4.1-flash` " +
 "单日用了近亿 token没撞墙、次日更高用量才撞了6004。" +
 "**平均每号约 2824 万 / 3632 万** —— 与你估的 2000 万同一量级。" +
 "但这是平均值不是单号真值（聚合数据分不出各号实际用了多少），" +
 "所以这一版不猜数字，改成**采集 + 撞墙定标**。", "新增"),
 new Entry("**按 (账号, 模型) 建用量账本**。系统原来没有任何按账号的 token 数据：" +
 "`daily[].by_model` 是跨账号聚合（没有账号维度），`model_costs` 只有单价采样数（没有 token 量）。" +
 "新增 `pool/quota_usage.go`：窗口内累计 token/请求数，持久化（重启不清零 ——" +
 "否则进度条从 0 重爬，显示「还能跑 100%」但一请求就 429）。", "新增"),
 new Entry("**上限靠撞墙反推，不靠猜**。上游 429 原文只说「usage exceeds frequency limit」+" +
 "「your usage will reset at …」，**不给额度数值**。所以：撞 6004 那一刻的窗口已用量" +
 "≈ 该 (账号,模型) 的实测上限（是下限，取它作分母偏保守）。" +
 "没撞过就明说「未采样」，**绝不编一个分母**。", "新增"),
 new Entry("**限额是模型级的，不能按账号合并**。上游 429 原文末尾：" +
 "「alternatively, you can switch to the other models to continue using it」——" +
 "A 模型用完可切 B 模型。所以账本必须按 (账号, 模型) 分键。" +
 "不同模型的具体额度是否相同，未采样前无法判断，因此不假设相同。", "新增"),
 new Entry("**恢复时间分两种，必须区分**：`reset_from_upstream=true` 是上游 429 文案里的" +
 "权威时刻（显示「19:57 恢复」）；`false` 是本地按 24h 估的（显示「约 2h13m 后重置」）。" +
 "混在一起显示会让人按估算安排时间，白等。", "新增"),
 new Entry("**消耗速率 + 预计还能撑多久**。光有「已用 68%」没用 ——" +
 "不知道剩下的能撑十分钟还是十小时。按窗口内平均速率算 `burn_per_hour`，" +
 "再推 `eta_sec`。窗口刚开的 5 分钟内不算（elapsed 太小会把速率放大成天文数字）。", "新增"),
 new Entry("**用量页按域汇总**。原来只有「按模型」，20 多个模型混在一起，看不出钱花在哪个域。" +
 "新增按域一行：token + 等价积分 + 占比 + 进度条。" +
 "从 `daily[].by_model` 的 id 前缀切域，不加后端字段（纯前端聚合，无迁移成本）。", "新增"),
 new Entry("**每日预算**。设一个日额度（等价积分），超了「今日用量」变红。" +
 "存本地 SharedPreferences —— 它是个人偏好，不属于网关配置。" +
 "只提示不拦请求（拦请求会让正常任务莫名失败，那是更坏的设计）。", "新增"),
 new Entry("**等价积分换算说明卡**。等价积分是派生量不是真实扣费，" +
 "界面上不解释就是误导。新增可折叠说明卡：定义、当前单价（实时从 `equiv_price` 取）、" +
 "各域口径（cn/global 有 credit、qoder/trae 没有）、怎么读这两个数。", "新增"),
 new Entry("**模型页显示延迟与吞吐**。成功率只回答「能不能用」，「快不快」是另一个维度 ——" +
 "两个模型都 99% 成功、一个首字 300ms 一个 3000ms，选谁完全看这个数。" +
 "数据 stats[] 里本来就有，之前只是没显示。", "新增"),
 new Entry("**对话测试台「重发」**。把最后一条 user 之后的内容砍掉重发 ——" +
 "不砍的话模型看到「我已经答过了」会复读或敷衍，得不到有意义的对比。" +
 "放在测试台而不是日志页：日志环只存摘要（`req={bytes=… msgs=N}`），" +
 "不含原始 body（刻意的隐私设计），日志页做不到真重发。", "新增"),
 new Entry("注：新增的用量账本需要**跑一段时间才有数据**。第一次撞 6004 之前，" +
 "面板只会显示「已用 X · 未采样」，这是如实告知，不是缺陷。", null)
 )));

 // ══3.20 ══════════════════════════════════════════════════════════
 versions.add(new Version("3.20", "2026-10-25",
 "等价积分进天账本",
 list(
 new Entry("**`daily[].by_model`里没有等价积分**：3.19 把等价积分算在" +
 "`noteDailyLocked`**之后**，而天×模型桶正是它写的 —— 于是同一个请求，" +
 "`models[]`里有 `equiv_credit=0.010248`、`by_model`里却恒为 0。" +
 "同一份数据两个视图口径不一致，必有一个是错的。" +
 "改成按「谁读谁之前算」排序：单价观测 → 等价积分 → 落天桶 → 落模型桶。", "修复"),
 new Entry("注：这条是 3.19 的漏，不是新需求 —— 面板的「模型用量」读的正是 " +
 "`by_model`，所以 3.19 装上去后排行里那列等价积分仍然是空的。", null)
 )));

 // ══3.19 ══════════════════════════════════════════════════════════
 versions.add(new Version("3.19", "2026-10-25",
 "保活不再弹积分为-1 +网关起不来",
 list(
 new Entry("**点「Token 保活」弹「当前积分：-1」**。根因不是积分算错：" +
 "保活接口只回 `{ok, uid}`，**本来就没有 credits 字段**；" +
 "而面板用 `Json.num(d,\"credits\",-1)` 把「没这个字段」和「值是 -1」混成一个数，" +
 "再落进 `else` 分支直接打印出来。" +
 "改用 `containsKey` 区分两者：字段缺失 = 本次不显示积分，而不是显示一个负数。", "修复"),
 new Entry("**★网关装上去起不来（进程秒退、无任何日志）**。" +
 "真根因是**我编译 SO 时用错了模式**：" +
 "`-buildmode=c-shared` 生成的是共享库（`e_entry=0`、无 `PT_PHDR`），" +
 "而 GatewayService 是用 `ProcessBuilder` 当**可执行文件**跑它的 —— " +
 "Android 直接报 `Could not find a PHDR: broken executable?`。" +
 "正确命令是 `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags='-s -w'`" +
 "（产物 8.5MB，`e_entry=0x7f070`、含 `PT_PHDR`）。", "修复"),
 new Entry("**为什么这个错误查了那么多轮**：我一直用「直接跑 SO 看它死不死」来判断，" +
 "但 shell 对 `/data/app/` 和 app 私有目录**没有读权限**，那些 `DEAD` 全是权限造成的假象。" +
 "最后靠**逐字节比对 ELF 头**才定位：3.17 是 `entry=0x7f460/phnum=10`，" +
 "3.18 是 `entry=0x0/phnum=8` —— 差的正是 `PT_PHDR` 和 `PT_INTERP`。" +
 "教训：验证要挑一个**不可能被环境干扰**的观测点。", "修复"),
 new Entry("注：3.19 与 3.18 同为 versionCode 121（就地重发），所以从 3.18 升级时" +
 "系统可能提示同版本；数据不受影响。", null)
 )));

 // ══3.18 ══════════════════════════════════════════════════════════
 versions.add(new Version("3.18", "2026-10-25",
 "用量补全四域 +等价积分",
 list(
 new Entry("**模型用量只统计 cn/global，缺 qoder/trae/codearts**。" +
 "根因不在展示层：`daily[].by_model`的入口判据是 `if !hasUsage { return }`，" +
 "而 qoder/trae/codearts各有自己的 sink，**从不回填 hasUsage** ——" +
 "于是这三个域连「当天请求了几次」都记不上，by_model里根本没有它们的 key。" +
 "修法两层：入口判据改成「有任何可记的量就入账」（兜底），" +
 "同时给三个域的 sink补 usage回填（治根因）。", "修复"),
 new Entry("**codearts整条链路对用量完全盲**：`codearts.chatRaw`里连 usage字段都没有，" +
 "SSE帧里的 usage从未被解析。补上 `chatUsage`结构 +导出 `UsageOf`，" +
 "在转发每帧前先抓 usage回填。", "修复"),
 new Entry("**跨域等价计量（等价积分）**。四个上游域的计费口径天生不一致 ——" +
 "cn/global的 usage带 `credit`，qoder/trae **完全没有这个字段**，" +
 "codearts原本连 usage都没解析。于是面板那个「总积分」只反映" +
 "WorkBuddy两域的活动，另外两个域的消耗一律记0 ——看着像「不花钱」，" +
 "实际是「没有这个量纲」。" +
 "新增 `等价积分 = token ×参考单价`作为跨域同量纲，" +
 "**与 credit分列存放、绝不合并**（credit是上游原文，等价积分是派生量）。", "新增"),
 new Entry("**参考单价不靠手填，靠实测反推**。只有 cn/global同时给 token和 credit，" +
 "是唯一能反推单价的域；每来一条这样的观测就更新一次比率。" +
 "样本不足20次时用缺省常数并在响应里标 `estimated`，让面板显示「估」——" +
 "不把估算伪装成实测。", "新增"),
 new Entry("**测试锁的是纪律，不是函数能跑**。9条用例专门抓三件事：" +
 "①无 credit的域不许污染单价样本（否则单价被拉向0，所有域一起偏小且**不报错**）；" +
 "②等价积分不许写进 credit字段；③既无 credit也无 token时保持0而不是伪造0。" +
 "反向注入4条全部精确失败。", "测试"),
 new Entry("**顺带收掉一处重复判据**。单价观测原本两层都判（调用点判 hasCredit、" +
 "内部再判 credit<=0），反向注入时发现**只去掉一层测试不会红** ——另一层兜住了。" +
 "两层并行的后果是「改错一处没有信号」，已收敛为单一真源。", "修复"),
 new Entry("**面板**：总览加「等价」行（与「总积分」并列，注明含无积分域）；" +
 "折线图改用等价积分（原来用 credit，qoder/trae在图上永远是0花费）；" +
 "模型排行对无 credit域单独标等价积分。", "优化"),
 new Entry("注：等价积分是**估算**，用于跨域横向比较；" +
 "它不代表上游真实扣费，真实扣费只在 credit列，且只覆盖 cn/global。", null)
 )));

 // ══3.17 ══════════════════════════════════════════════════════════
 versions.add(new Version("3.17", "2026-10-25",
 "序号跳号 +太浅看不清",
 list(
 new Entry("**序号跳成1、4、6**：原来直接用循环下标当编号，而「注」条目也在同一个循环里 ——" +
 "注不是改动项却占了号，序号就跳了，看着像漏了几条。" +
 "改成**只数正式条目**，注不占号。", "修复"),
 new Entry("**序号太浅**：原来用次要文字色，截图里淡得像几个灰点，根本看不出是编号。" +
 "提到主文字色并加粗 ——序号是结构标记不是装饰，该比正文更容易被扫到。", "优化")
 )));

 // ══3.16 ══════════════════════════════════════════════════════════
 versions.add(new Version("3.16", "2026-10-25",
 "日志排版：编号 +标签去重 +注标记",
 list(
 new Entry("**标签重复贴**：同一个修复的「根因」和「修法」两条各顶一个「修复」药丸，" +
 "看着像乱贴。标签的语义是「这一组条目属于哪类改动」，不是逐条分类 ——" +
 "改成**只在切换时显示一次**，同组共享。", "修复"),
 new Entry("每条加**序号**。一个版本下常有四五条，滚到底回看时很难说" +
 "「我读到第几条了」；序号是最轻的定位手段，不加分割线也不加缩进层级。", "新增"),
 new Entry("没有标签的条目是**补充说明**（为什么这样做 /限制在哪 /踩坑记录），" +
 "原来和正式条目长得一样，分不清哪条是「改了什么」、哪条是「多说一句」。" +
 "现在给它们一个淡色**「注」**前缀，位置固定在最前，一眼能扫出来。", "优化"),
 new Entry("**注条目的文字用次要色**，与正式条目区分 ——不是靠装饰，是靠层级。" +
 "正式条目该是主角。", null)
 )));

 // ══3.15 ══════════════════════════════════════════════════════════
 versions.add(new Version("3.15", "2026-10-25",
 "搜索框被键盘挡住 +补全到102版",
 list(
 new Entry("**根因**：页面没有声明键盘弹出时的窗口调整方式，系统默认只是「把焦点框" +
 "往上推一点」，而搜索框本来就在页面最上方 ——推不动，于是被键盘边缘压住，" +
 "看不见自己在打什么。", "修复"),
 new Entry("修法两层：窗口声明「压缩到键盘上方」，同时焦点落到搜索框时" +
 "把页面滚回顶部（等一帧让键盘动画先让出高度）。" +
 "**只靠前者不够** ——它只压缩布局，不会主动把焦点控件滚进可视区。", "修复"),
 new Entry("**快捷标签的第一个显示成半截**（`qoder`变成`der`）：" +
 "横滑容器把滚动位置留在了中间。每次重建时显式归零到最左。", "修复"),
 new Entry("补全了之前缺失的全部 **42个中间版本**（2.27 /2.32~2.42 /" +
 "2.44~2.60 /2.62 /2.69~2.80 /2.82~2.92等），现在从3.15一路到1.0共102版。" +
 "其中少量是「中间改动、未单独交付」的过渡版本，如实标注，不编内容。", "新增")
 )));

 // ══3.14 ══════════════════════════════════════════════════════════
 versions.add(new Version("3.14", "2026-10-25",
 "更新日志支持搜索 +补全到51版",
 list(
 new Entry("版本索引从「横滑药丸」改成**搜索框**。原设计版本到39个时" +
 "要滑很远才能找到旧版本，而且只能按版本号找 ——想找「qoder那次修复」" +
 "或「夜间模式」时版本号帮不上忙。", "优化"),
 new Entry("一个输入框同时认版本号与关键词：`3.12` / `v3.12` / `qoder` / " +
 "`夜间模式`都能搜。版本号是前缀匹配（`3.1`能命中`3.12`，少打一位也行）。", "新增"),
 new Entry("命中多项时可用「上一条 /下一条」逐个跳，不用反复改搜索词；" +
 "跳过去会自动展开那一版（搜到了却看不见内容等于没搜到）。", "新增"),
 new Entry("搜索框下面给了一排快捷标签（修复 /新增 /优化 /各域 /" +
 "最近版本号），点一下即填 ——既省打字，也提示「能按什么维度找」。", "新增"),
 new Entry("补全了之前缺失的21个版本：2.76 /2.75 /2.73 /2.72 /2.68 /" +
 "2.66 /2.65 /2.64 /2.63 /2.61 /2.60 /2.57等，从别的历史记录里回溯整理。", "新增")
 )));

 versions.add(new Version("3.13", "2026-10-25",
 "更新日志上线",
 list(
 new Entry("新增「更新日志」：介绍页底部展示最近 " + RECENT_COUNT +
 "版，底部按钮进入完整历史。", "新增"),
 new Entry("日志由我自己维护，每次发版补一条。修 bug的条目写清**根因**，" +
 "不写「修复了 X」了事 ——下次排查的人需要的是原因。", null)
 )));

 versions.add(new Version("3.12", "2026-10-24",
 "qoder调工具不再400",
 list(
 new Entry("**根因**：带 `tool_calls`的 assistant消息缺 `content`字段。" +
 "OpenAI协议允许省略 content，qoder私有协议不允许 ——解析不到就不把这条" +
 "消息登记为「可配对的 tool_calls」，后面那条 `role:tool`于是" +
 "「找不到前置调用」。", "修复"),
 new Entry("上游报的 `Messages with role 'tool' must be a response to a " +
 "preceding message with 'tool_calls'`是**误导性文案**：" +
 "说 tool没有前置调用，实际是前置调用的宿主消息缺字段。" +
 "前两版都朝「配对」方向修，怎么修都没用。", null),
 new Entry("孤儿 tool配对清理的判据从「集合」改成「序列」：" +
 "结果出现在调用之前、或同一 id重复两条结果，现在都会被清掉。", "修复"),
 new Entry("qoder上游403不再一律判死。`code`105（Login expired）/" +
 "103（重放保护）/10605（排队忙）归为瞬时故障，换号重试即可；" +
 "只有未知403才算 session失效。", "修复"),
 new Entry("账号被禁用时，原因里带**真实错误码**了。此前一律写 " +
 "`12153 session dead` ——那是 WorkBuddy的码，qoder域根本不产，" +
 "拿它去查文档会跑偏。", "修复"),
 new Entry("流式响应已开始下发后，不再二次写 HTTP头（消除 " +
 "`superfluous response.WriteHeader`日志）。", "修复")
 )));

 versions.add(new Version("3.11", "2026-10-24",
 "qoder域补 tool配对清理",
 list(
 new Entry("qoder出站前补「孤儿 tool_call ↔ tool结果」清理。" +
 "此前这层保护只有 CodeBuddy / WorkBuddy路径有，qoder / Trae都没有。", "修复"),
 new Entry("**注意**：这层清理**不是**3.12那个400的解 —— " +
 "当时误把它当成根因，绕了两轮。保留它是因为它解决另一类真实问题：" +
 "客户端把失败的 tool_calls写进历史却写不回结果，坏历史被每次请求重放。", null),
 new Entry("实测发现三个域对孤儿 tool消息的容忍度不同：qoder严格、" +
 "Trae宽容、cn靠网关清理。所以清理**只加在需要的域**，没有跨域统一。", null)
 )));

 versions.add(new Version("3.10", "2026-10-24",
 "codearts续期不再白做",
 list(
 new Entry("**根因**：`Refresh`只写磁盘、不更新内存，而取凭据读的是内存。" +
 "于是「临近过期 →续期 →重新取凭据」拿到的还是旧票，" +
 "配合上游反重放足以把号刷死。", "修复"),
 new Entry("codearts全局锁改成按账号加锁，不再跨账号串行。", "优化"),
 new Entry("续期错误记录的写入补上锁保护。", "修复")
 )));

 versions.add(new Version("3.09", "2026-10-24",
 "trae工具调用格式修正",
 list(
 new Entry("**根因一**：入站把 `function`改写成 `function_call`适配上游，" +
 "出站一直没转回来 ——客户端读 `tool_calls[i].function.name`永远拿不到。", "修复"),
 new Entry("**根因二**：上游把一次工具调用拆成多帧、元数据只在首帧给。" +
 "非流式取最后一帧导致 name/id全丢；流式每帧原样透传，" +
 "客户端第二帧就拿到空 name。", "修复"),
 new Entry("新增跨帧元数据继承：本帧非空则记住，本帧为空则用记忆回填。" +
 "**name从没给过就留空** ——不编造，宁可让客户端报错也不调错工具。", null)
 )));

 versions.add(new Version("3.08", "2026-10-24",
 "qoder续期与额度判断",
 list(
 new Entry("**根因**：续期函数把「刷新成功但落盘失败」和「刷新失败」混在同一个 " +
 "error里返回。调用方按 `err == nil`判断 →落盘失败时白丢了已经可用的新凭据。", "修复"),
 new Entry("额度解析不再只看元素是不是对象，而要看有没有数值 —— " +
 "数据缺失曾被显示成「0额度」。", "修复")
 )));

 versions.add(new Version("3.07", "2026-10-24",
 "codearts流式四修 + qoder签到解冻",
 list(
 new Entry("流式响应不再在函数开头无条件写200：排队重试会二次写头，" +
 "客户端收到**两段拼接的流**。改成首个数据帧才写。", "修复"),
 new Entry("流读取错误不再被当成「流自然结束」——单帧超上限会被静默截断。", "修复"),
 new Entry("客户端主动取消不再被算成账号失败（此前取消5次就降权）。", "修复"),
 new Entry("响应已开始下发后不再重试。", "修复"),
 new Entry("qoder签到拿到积分后没解冻，导致余额耗尽的号签到了却还在冷却中。", "修复")
 )));

 versions.add(new Version("3.06", "2026-10-24",
 "用量页模型全显示0",
 list(
 new Entry("**根因**：JSON取数字只认小数和字符串，遇到整数类型时静默返回0。" +
 "而聚合路径把计数装箱成整数 →只有这条路全变0。已改为接受所有数字类型。", "修复")
 )));

 versions.add(new Version("3.05", "2026-10-24",
 "判死不再是一辈子",
 list(
 new Entry("**根因**：后台保活任务第一行就跳过已禁用账号 ——" +
 "注释声称的「复活路径」从未实现。一旦被判死，永远不会再尝试刷新。", "修复"),
 new Entry("禁用账号改为限频复查（6小时一次），成功后自动复活。", "新增"),
 new Entry("新增「什么时候被判死」的时间戳，面板和接口都能看到。", "新增"),
 new Entry("重新登录换到新凭据时自动清除禁用状态（用指纹判断，避免启动时误清）。", "修复")
 )));

 versions.add(new Version("3.04", "2026-10-24",
 "trae模型能力字段补全",
 list(
 new Entry("trae模型列表此前只有 id/context_length等六个键，能力字段全无。" +
 "改成带工具调用/推理/图片能力的结构体。", "修复"),
 new Entry("四个模型**逐个实测**，同族能力并不一致：DeepSeek-V4-Flash-Official " +
 "支持工具与推理，但**不支持图片**（把 base64当纯文本）。", null)
 )));

 versions.add(new Version("3.03", "2026-10-24",
 "qoder模型能力字段",
 list(
 new Entry("qoder上游模型列表不下发工具调用能力 →被静默省略 →面板不显示。" +
 "改为无条件输出「支持工具调用」。", "修复")
 )));

 versions.add(new Version("3.02", "2026-10-24",
 "tool_calls被静默吞掉",
 list(
 new Entry("**根因**：两个域的流式事件分发都漏了工具调用分支 ——" +
 "qoder的事件收集器没有对应 case，Trae的聚合器只处理内容/用量/结束。" +
 "结果 `finish_reason`是 `tool_calls`，但 message里没有 `tool_calls`，" +
 "客户端看到「模型像要调工具但什么也没给」。", "修复"),
 new Entry("qoder的工具参数是**分片下发**，必须按索引字符串拼接；" +
 "Trae给的是完整快照，直接覆盖即可。两者不能共用一个函数。", null)
 )));

 versions.add(new Version("3.01", "2026-10-24",
 "凭证导入不校验有效性",
 list(
 new Entry("导入凭证不联网校验有效性 ——这是**刻意为之**：" +
 "无法校验时不阻断导入，坏号由后续请求自然淘汰。", null)
 )));

 versions.add(new Version("3.00", "2026-10-24",
 "续期与过期时间修正",
 list(
 new Entry("**根因**：上游返回的是「有效期秒数」而不是绝对时间戳，" +
 "代码却按绝对时间戳存 →落盘 `expires_at:2026` →" +
 "判过期时恒为真 →每个请求都去刷新 →每次消费一条刷新令牌 →" +
 "自己把自己刷死。", "修复"),
 new Entry("改为只信任落在合理区间内的过期时间，其余等真正401时再刷新。", "修复"),
 new Entry("本版**合并了2.99的全部内容** ——那一版做到一半直接升到3.00，" +
 "没有独立发版。详见下方2.99条目。", null)
 )));

 // ══2.99 ══════════════════════════════════════════════════════════
 //
 // ★这一版**没有独立发版**：工作做到一半就直接升到3.00，改动并入了3.00。
 //保留这一条是因为它做过的三件事**确实落地了**（见3.00的提交），
 //只是没有以「2.99」的名义交付过。不写会让历史缺一块。
 versions.add(new Version("2.99", "2026-10-24",
 "未独立发版（内容并入3.00）：删重复副本 +补冷却日志",
 list(
 new Entry("**删掉一整套重复的入口副本**。项目里有两份 server入口：" +
 "新版440行、旧版329行（停在10-02）。" +
 "旧版还缺一个文件、config与wiring都旧。", "优化"),
 new Entry("**为什么判定可删**：旧版**没有任何独有逻辑** ——" +
 "新版是超集（多出告警/绑定/链路/回落等字段），入口文件的函数集完全一致。" +
 "删前先备份（228K）。", null),
 new Entry("**最硬的证据**：删除前后单独交叉编译出的二进制 **md5完全相同** ——" +
 "它本来就没被编译进去。这比「看起来重复」有力得多。", null),
 new Entry("顺带修了一个守卫白名单：里面有已删除文件的条目，" +
 "留着会让守卫以为存在一个不存在的例外。", "修复"),
 new Entry("包数从33降到25，先确认降幅正好是那7个副本，不是误删了别的。", null),
 new Entry("**给错误处理补冷却日志**。原来只在「会话失效」一个分支打日志，" +
 "其余（限流/余额/拦截/404/连败降权）全部静默 ——" +
 "冷却到期自动解除、原因字段还会被下次写入覆盖，事后无从追溯。", "修复"),
 new Entry("日志放在**函数入口**而不是每个分支各打一条：" +
 "一处覆盖全部分类，新增分类不会漏；各分支的日志容易随重构漂移，入口不会；" +
 "字段口径也统一。", null),
 new Entry("分支内原有的日志保留**特有字段**（是否已禁用/阈值），" +
 "与入口重复的正文部分去掉。", null),
 new Entry("**两条反向注入都精确失败**：删掉入口那行 →所有分类都缺日志；" +
 "改坏条件判断 →覆盖失效。证明测试真能抓。", null)
 )));

 versions.add(new Version("2.98", "2026-10-24",
 "qoder对话路径自动续期",
 list(
 new Entry("补齐四域最后一块：qoder对话前也会检查并续期令牌。", "新增"),
 new Entry("**不能**直接用过期的字段判断 ——上游给的是秒数，落盘值是脏的。" +
 "改为区间校验 +保守余量（10分钟）+按账号加锁 +双重检查。", null)
 )));

 versions.add(new Version("2.97", "2026-10-24",
 "「一用就冷却」真因",
 list(
 new Entry("**根因**：死号的401响应体是网关自己的 HTML错误页，" +
 "里面既没有业务错误码也没有特定文案 →落到通用4xx兜底 →" +
 "被记成「账号客户端错误」→连败降权 →冷却 →到期回池 →" +
 "又用同一个死令牌撞401 →无限循环。", "修复"),
 new Entry("新增判据：401且响应体**不是业务信封**时，直接判会话失效。", "修复"),
 new Entry("同一个错误码此前有三套判罚口径（两处连续计数、一处一次杀号），" +
 "统一为连续计数。", "修复"),
 new Entry("账号状态新增「需重新登录」（红色），与黄色「冷却」区分 ——" +
 "前者要人工干预，后者等它自己好。", "优化")
 )));

 versions.add(new Version("2.96", "2026-10-23",
 "细节修正",
 list(
 new Entry("界面文案与图表边距的一批小修。", "优化")
 )));

 versions.add(new Version("2.95", "2026-10-23",
 "默认提示词换成工程助手版",
 list(
 new Entry("默认提示词从8节精简到5节（验证 /没有不等于没找到 / " +
 "单一真源 /结论 /闭环）。", "优化"),
 new Entry("**注意**：提示词是编译进二进制的，" +
 "**改文件不重新编译就无效且不报错**。", null)
 )));

 versions.add(new Version("2.94", "2026-10-23",
 "日志导出修复",
 list(
 new Entry("**根因**：导出用了一个 Android7+禁止的方式分享文件，" +
 "而异常被一个空的 catch整块吞掉 →用户看到「已导出」却找不到文件。" +
 "从上线起就没生效过。", "修复"),
 new Entry("改为系统文件选择器，取消时如实提示而不是假报成功。", "修复")
 )));

 versions.add(new Version("2.93", "2026-10-23",
 "账号导出导入改为文件",
 list(
 new Entry("导出/导入从剪贴板改成文件（系统文件选择器）——" +
 "**换机场景下剪贴板带不过去**，而换机正是导出功能的核心用途。", "优化"),
 new Entry("导入不限定文件类型：文件管理器常改 MIME，限死会「选不中」。", null)
 )));

 versions.add(new Version("2.92", "2026-10-19",
 "后台被杀的真正原因",
 list(
 new Entry("**根因不是内存泄漏，是系统的清理策略**。查系统的进程退出记录：" +
 "执行者不是 Android自带的内存回收，而是厂商的「iAware」管理服务，" +
 "判据是进程被判为「空状态」。", "修复"),
 new Entry("**诱因**：设备内存15.3GB只剩152MB、交换分区用了8.4GB、8核负载21 ——" +
 "网关自身只占190MB（大户是网易云音乐1.9GB / QQ874MB /其他669MB）。" +
 "所以不是它吃内存，是内存被打满后它按「低优先级」被清掉。", null),
 new Entry("**直接依据**：系统服务列表显示「已请求启动」但**绑定列表为空** ——" +
 "绑定为空就是被判定为可清理的直接原因。修法是让服务返回一个真实绑定对象，" +
 "面板在前台时保持连接（后台保活仍靠前台服务 +唤醒锁）。", "修复"),
 new Entry("**代码层已到极限**：绑定能提高优先级，但内存真打满时仍会被清（只是概率更低）。" +
 "要彻底阻止必须由用户在系统「应用启动管理」里关掉自动管理 ——应用自己做不到。", null),
 new Entry("**一个容易误读的点**：系统进程列表里「空状态」会出现**两次**，" +
 "带时间偏移的那条是**历史记录（旧进程）**，不是当前状态。" +
 "判断当前状态要看优先级分值而不是那一行。", null)
 )));

 versions.add(new Version("2.91", "2026-10-19",
 "接入地址永远为空",
 list(
 new Entry("**现象**：面板「接入地址」卡永远是空的，而启动横幅却能打出正确地址 ——" +
 "**两处各写了一套取值逻辑**，一套能拿到、一套拿不到。用户看到两个数字不一致，" +
 "无从判断该填哪个。", "修复"),
 new Entry("**根因**：Android对非系统应用屏蔽了底层的网卡枚举，而 Go的标准库" +
 "不走 Android的网络管理接口 ——同一台设备上，命令行能看到网卡，" +
 "应用进程里拿不到。", "修复"),
 new Entry("**这是本项目第三例同类问题**。前两例分别是 DNS（Go只认 Linux的配置文件、" +
 "Android由系统下发）和 TLS根证书（Go只认 Linux的证书路径）。" +
 "三例的修法完全同构：**宿主用 Android接口取到值 →经环境变量交给子进程 →" +
 "Go侧优先读它**。", null)
 )));

 versions.add(new Version("2.90", "2026-10-18",
 "2.89的收尾",
 list(
 new Entry("2.89那批修复的验证与收尾补丁。", "修复")
 )));

 versions.add(new Version("2.89", "2026-10-18",
 "夜间模式根因 +一批深层修复",
 list(
 new Entry("**根因**：颜色常量写成了 `static final`，只会在类初始化时求值一次 ——" +
 "切到夜间模式后所有颜色还是白天的。34个颜色常量改为方法，" +
 "588处调用点跟着改。", "修复"),
 new Entry("判断标准不是「代码里有取色函数」，而是「调用点是动态调用」——" +
 "前者看起来对，实际早被编译器固化了。", null),
 new Entry("任务进度恒显示「0个账户」：统计分支的注释写了「补汇总」但**代码漏了**。", "修复"),
 new Entry("构建静默丢了一个 native库，APK从9.4MB掉到3.4MB。" +
 "原因是环境变量没设就静默跳过。已加回落默认值 +校验。", "修复"),
 new Entry("图表左轴裁字（6字符标签被写死的44dp切掉）。改为按实际文本测宽。", "修复"),
 new Entry("新增一键体检：账号 /监听实测 /密钥长度 /磁盘 /进程时长，" +
 "每项带下一步动作。", "新增"),
 new Entry("新增请求溯源 ID：响应头带上8位十六进制，排查时能对上日志。", "新增"),
 new Entry("新增积分成本估算、按「天×模型」用量。", "新增")
 )));

 versions.add(new Version("2.88", "2026-10-18",
 "三个观感问题",
 list(
 new Entry("**「共3个天」**：量词被写成了「个+天」。中文里「天、周」不做可数名词加「个」，" +
 "改成「共3天」「共3周」——量词交给周期类型决定。", "修复"),
 new Entry("**日期区间用连字符**：「10/16-10/18」里的连字符容易读成负号或日期截断，" +
 "改成「10/16 ~10/18」（两侧带空格）。", "修复"),
 new Entry("**折线/柱顶贴边**：柱是圆角、线有宽度，顶值正好贴边会视觉溢出。" +
 "给顶部留12%余量。", "优化")
 )));

 versions.add(new Version("2.87", "2026-10-18",
 "夜间模式真根因修复",
 list(
 new Entry("**这是本项目最容易复发的一个 bug，已经犯过两次**。" +
 "颜色常量写成了「编译期常量」，取色函数只在**类初始化时执行一次**，" +
 "结果存进常量字段。之后所有调用点被编译成「读已固定字段」，" +
 "运行时切换夜间模式完全无效。", "修复"),
 new Entry("**判断标准不是「代码里有取色函数」，而是「调用点是动态调用」** ——" +
 "前者看起来对，实际早被编译器固化了。字节码验证：改前是「读静态字段」，" +
 "改后是「调用静态方法」。", null),
 new Entry("34个颜色常量改为方法、**588处调用点**跨29个文件跟着改。" +
 "只改颜色，**不改尺寸** ——尺寸是真正的编译期常量，改了反而多开销。", "修复"),
 new Entry("**批量脚本必须排除定义行**，否则会把方法定义本身也改坏。" +
 "另外类内部的自引用也要改，否则编译失败。", null)
 )));

 versions.add(new Version("2.86", "2026-10-18",
 "按「天×模型」用量 +积分成本估算",
 list(
 new Entry("用量新增**按天按模型**的细分，能看「某天某个模型用了多少」。", "新增"),
 new Entry("**限制**：这个字段是新增的，历史数据没有 ——必须发新请求才会出现。", null),
 new Entry("新增积分成本估算：按千token折算。**估不出来时返回-1而不是0** ——" +
 "0会被误读成「免费」。", "新增")
 )));

 versions.add(new Version("2.85", "2026-10-18",
 "构建静默丢文件事故",
 list(
 new Entry("**事故**：构建出来的安装包从9.4MB掉到3.4MB，少了一个 native库。" +
 "原因是环境变量没设就**静默跳过**，不报错也不警告。", "修复"),
 new Entry("修法：加回落默认值 +打包后校验。源文件本身也丢失过，从旧包中提取恢复" +
 "并做了格式校验。", "修复")
 )));

 versions.add(new Version("2.84", "2026-10-18",
 "任务进度恒显示0",
 list(
 new Entry("**根因**：统计分支的注释写着「这里要补汇总」，但**代码漏了** ——" +
 "注释描述了意图，实现没跟上。补上汇总逻辑。", "修复"),
 new Entry("顺带修文案：原来写「已处理 N个账户」，实际那个数字是**结果条数**不是账号数，" +
 "改成「已产生 N条结果」。数字对不上会让人怀疑功能坏了。", "修复")
 )));

 versions.add(new Version("2.83", "2026-10-18",
 "密钥额度进度条",
 list(
 new Entry("密钥的每日额度改成进度条：正常绿色、过半橙色、将满红色 ——" +
 "从「事后告知」变成「事前预警」。", "新增"),
 new Entry("**踩坑**：进度条的填充宽度必须在布局完成后才能设 ——" +
 "视图还没测量时宽度是0，直接设会永远是空条。", null),
 new Entry("**限制**：当前没有配置任何附加密钥，所以这个界面实际看不到。", null)
 )));

 versions.add(new Version("2.82", "2026-10-18",
 "请求溯源 ID",
 list(
 new Entry("每个响应带上8位十六进制请求 ID，排查时能直接对上日志。" +
 "鉴权失败时也会记进日志。", "新增"),
 new Entry("新增一键体检：账号 /监听实测 /密钥长度 /磁盘 /进程时长五项，" +
 "每项都给下一步动作。**纪律：只报能测到的事实，不给「总是全绿」** ——" +
 "0个可用账号算失败、1个算警告。", "新增")
 )));

 versions.add(new Version("2.81", "2026-10-17",
 "设计规范校正 +模型详情页",
 list(
 new Entry("按 MD3校正圆角/内边距到4dp网格，触摸区从44dp提到48dp，" +
 "语义色对比度全部实算到 ≥4.5。", "优化"),
 new Entry("自绘图标替代 emoji与排版字符（emoji在不同 ROM上字形不一）。", "优化"),
 new Entry("新增模型参数详情页：点模型卡片进，看该模型全部参数。" +
 "含「原始字段」兜底节 ——网关以后加字段自动出现。", "新增"),
 new Entry("夜间模式的色板索引错位，导致次要文字拿到了背景色（文字隐形）。", "修复")
 )));

 versions.add(new Version("2.80", "2026-10-17",
 "模型参数详情页",
 list(
 new Entry("模型广场卡片底部加「查看完整参数」，点进**独立页面**而不是弹层 ——" +
 "参数有六七组，弹层装不下也翻不动。", "新增"),
 new Entry("页面分组：基本 /规格 /能力 /路由 /本进程用量 /描述 /**原始字段（兜底）**。" +
 "兜底节列出所有未被上面消费的字段 ——网关以后加字段会自动出现，不用改客户端。", "新增")
 )));

 versions.add(new Version("2.79", "2026-10-17",
 "2.78的收尾",
 list(
 new Entry("夜间模式与图标的收尾调整。", "优化")
 )));

 versions.add(new Version("2.78", "2026-10-17",
 "夜间模式首版",
 list(
 new Entry("首次引入真正的夜间配色（此前只是把背景调暗，文字颜色不变）。", "新增"),
 new Entry("**埋下的坑**：颜色写成了编译期常量，导致后面2.87才发现切换无效。" +
 "（这条留在日志里，是因为同类错误在本项目犯过两次。）", null)
 )));

 versions.add(new Version("2.77", "2026-10-17",
 "「介绍」独立成页",
 list(
 new Entry("介绍（应用定位/能力/上游域/接入方式）从设置页底部提出来，" +
 "做成抽屉底部的独立入口 ——设置页是运维面板，介绍是给第一次用的人看的，" +
 "受众与阅读时机不同。", "优化")
 )));

 versions.add(new Version("2.76", "2026-10-17",
 "体积压缩 +图标重做",
 list(
 new Entry("安装体积40MB →33MB（APK12.5MB →9.4MB），功能不减。" +
 "做法是在**打包阶段** strip网关二进制，源码零改动，" +
 "并保留开关可回退。", "优化"),
 new Entry("**为什么不改交叉编译命令**：交付版里跑着的就是这份二进制，" +
 "重编会改它；打包阶段 strip才能做到源码零改动。", null)
 )));

 versions.add(new Version("2.75", "2026-10-17",
 "真夜间模式 +图标",
 list(
 new Entry("夜间模式此前是「假装支持」——切过去只有背景变，文字颜色不变。" +
 "本次重做配色体系。", "修复"),
 new Entry("自绘图标替代 emoji与排版字符（如 ☰ ‹ ›）：" +
 "emoji在不同 ROM上字形不一、不成套。", "优化")
 )));

 versions.add(new Version("2.74", "2026-10-17",
 "体积压缩首版",
 list(
 new Entry("打包阶段剥离调试符号，安装包明显变小，功能不减。" +
 "保留开关可回退 ——万一出问题能立刻恢复。", "优化")
 )));

 versions.add(new Version("2.73", "2026-10-17",
 "用量页重构 +设计规范校正",
 list(
 new Entry("用量页按 Operit的统计页重构：周期切换 /大卡 /四宫格 /" +
 "活跃热力图 /Token构成 /模型排名。", "优化"),
 new Entry("**根因（构建卡两轮）**：DEX转换步骤整包失败并报空指针，" +
 "而报的类**会飘移**（同一份源码分别报三个不同的内部类）→" +
 "据此怀疑自己的内部类写法，白查两轮。" +
 "真实原因是 JDK版本：21的编译器会写出 DEX工具解析不了的属性。" +
 "固定用 JDK17。", "修复")
 )));

 versions.add(new Version("2.72", "2026-10-17",
 "设计规范校正",
 list(
 new Entry("圆角24→16、卡片内边距18→16（对齐4dp网格）、" +
 "触摸区44→48dp（MD3要求 ≥48）。", "优化"),
 new Entry("语义色对比度全部实算到 ≥4.5（此前次要文字只有2.75:1，" +
 "远低于无障碍标准）。", "优化")
 )));

 versions.add(new Version("2.71", "2026-10-17",
 "2.72的中间改动",
 list(
 new Entry("承载2.72设计规范校正的中间改动，未单独交付。", null)
 )));

 versions.add(new Version("2.70", "2026-10-17",
 "2.72的中间改动",
 list(
 new Entry("承载2.72设计规范校正的中间改动，未单独交付。", null)
 )));

 versions.add(new Version("2.69", "2026-10-17",
 "高级设置独立成页",
 list(
 new Entry("把低频运维项（登录浏览器 /模型轮转 /内网穿透 /附加密钥 /外观背景）" +
 "收进「高级设置」页，设置页只留一张入口卡 ——" +
 "**低频项不需要在设置页露出当前值**，那里只解决「用户知道东西在哪」。", "优化")
 )));

 versions.add(new Version("2.68", "2026-10-17",
 "内网穿透 +中转站六功能",
 list(
 new Entry("新增内网穿透：配自己的服务器把网关暴露到公网（可选）。", "新增"),
 new Entry("**设计选择**：应用只做客户端，用户需自备公网服务器 ——" +
 "内置服务端等于让应用开公网端口，安全面不可接受。", null),
 new Entry("APK从6.4MB涨到12.5MB：新增穿透内核（16.7MB未压缩）。" +
 "放 native目录而非 assets —— Android10+只有 native目录下的文件带可执行位。", null)
 )));

 versions.add(new Version("2.67", "2026-10-16",
 "多轮对话测试台 +多密钥",
 list(
 new Entry("对话测试台支持多轮上下文。", "新增"),
 new Entry("新增多 API密钥管理：主密钥之外可发附加密钥，" +
 "各自设每日额度、限速与模型白名单。", "新增")
 )));

 versions.add(new Version("2.66", "2026-10-17",
 "界面审计式提升 +总览快捷运维",
 list(
 new Entry("**先审计再改，不凭感觉**。审计出四个具体问题：" +
 "①涟漪反馈定义了但全工程0处调用（按下去毫无反应）" +
 "②字重手工设置散落27处（同级标题一处粗一处不粗）" +
 "③高度层级仅2处（所有卡片同一层，页面「平」）" +
 "④小字号占绝对多数（满屏小字、层级弱）。", "优化"),
 new Entry("总览页新增「快捷运维」：签到 /保活 /活跃 /清冷却。" +
 "此前总览只有展示没有操作，常用动作要翻到任务页。", "新增")
 )));

 versions.add(new Version("2.65", "2026-10-17",
 "活跃按天保存 +热力图翻页",
 list(
 new Entry("活跃数据按天记录每小时的分布，热力图支持翻页（看历史月份）。", "新增"),
 new Entry("热力图按**真实星期**对齐（列=一周），列顶画月份、格内画日期。", "优化")
 )));

 versions.add(new Version("2.64", "2026-10-17",
 "模型路由界面",
 list(
 new Entry("「模型轮转」改名「模型路由」，编辑器加搜索框 ——" +
 "**已选中的永远列出**，避免「搜了就看不到自己选了啥」。", "优化"),
 new Entry("策略三选一：轮询 /随机 /按域健康度（横向滚动容器防窄屏放不下）。", "新增")
 )));

 versions.add(new Version("2.63", "2026-10-17",
 "跨域聚合并入模型路由（重构）",
 list(
 new Entry("删掉独立的「跨域聚合」段，其「按域健康度选域」能力并入模型路由的" +
 "「按域健康度」策略。合并理由：两者本质相同（一个虚拟名 →一组真实模型），" +
 "只是选取策略不同；合并后候选可**任意跨域组合**，比原聚合更灵活。", "优化")
 )));

 versions.add(new Version("2.62", "2026-10-16",
 "按小时用量 +活跃时段",
 list(
 new Entry("用量新增按小时分桶，支撑24小时热力图（看「几点最活跃」）。", "新增"),
 new Entry("新增「最活跃时段」徽章。", "新增")
 )));

 versions.add(new Version("2.61", "2026-10-16",
 "账号权重暴露 +按小时用量",
 list(
 new Entry("面板显示每个账号的选号权重（由余额比例、快过期加成、" +
 "闲置补偿三个因子算出），复用选号的同一套算法 ——" +
 "不另写一份避免两处漂移。", "新增"),
 new Entry("用量新增按小时分桶，支撑「几点最活跃」的24格热力图。", "新增"),
 new Entry("用量页的图表换成柱状+折线双轴组合图。" +
 "原因：单桶时面积折线会退化成一条横线，没有信息量。", "优化")
 )));

 versions.add(new Version("2.60", "2026-10-16",
 "用量页与模型广场",
 list(
 new Entry("新增用量页：周期切换（日/周/累计）、总量大卡、四宫格、" +
 "活跃热力图、Token构成、模型排名。", "新增"),
 new Entry("新增模型广场页：搜索（名/id/厂商/描述）+域筛选 +能力筛选 +" +
 "按上下文排序，点卡片复制 id。", "新增")
 )));

 versions.add(new Version("2.59", "2026-10-16",
 "2.60的中间改动",
 list(
 new Entry("承载用量页与模型广场的中间改动，未单独交付。", null)
 )));

 versions.add(new Version("2.58", "2026-10-16",
 "日志导出功能",
 list(
 new Entry("新增日志导出功能。", "新增"),
 new Entry("**这个功能从上线起就没生效过** ——它在 Android7+上用了被禁止的文件分享方式，" +
 "而异常被一个空的捕获块整块吞掉。用户看到「已导出」却找不到文件。" +
 "（2.94才真正修好，见那一版。）", null)
 )));

 versions.add(new Version("2.57", "2026-10-16",
 "导航改版 +用量账本持久化",
 list(
 new Entry("导航改为：底部4主项（总览/账号/模型/用量），" +
 "顶栏 ☰打开侧边抽屉（任务/调试/设置）。", "优化"),
 new Entry("用量数据落盘持久化，跨重启保留，自动保留90天。" +
 "此前用量只在内存里，重启就归零。", "新增"),
 new Entry("新增「心跳”记录：每个模型最近50次请求的成败，供面板画成败条。", "新增")
 )));

 versions.add(new Version("2.56", "2026-10-16",
 "2.57的中间改动",
 list(
 new Entry("承载导航改版与用量持久化的中间改动，未单独交付。", null)
 )));

 versions.add(new Version("2.55", "2026-10-16",
 "用量账本 +用量页",
 list(
 new Entry("新增持久化的用量账本：按天记录请求数、各类 token、缓存命中、积分，" +
 "跨重启保留、自动保留90天。此前用量只在内存里，一重启就归零。", "新增"),
 new Entry("新增用量页：周期切换（日/周/累计）、总量大卡、四宫格、" +
 "活跃热力图、Token构成、模型累计排名。", "新增"),
 new Entry("新增三个自绘图表组件：带轴面积图 /柱状图 /日历热力图。", "新增"),
 new Entry("新增模型广场页：搜索（名/id/厂商/描述模糊）+域筛选 +" +
 "能力筛选（图/推/工）+上下文降序，点卡片复制 id。", "新增"),
 new Entry("**导航改版**：底部4主项（总览/账号/模型/用量），" +
 "顶栏 ☰打开侧边抽屉（任务/调试/设置）。", "优化")
 )));

 versions.add(new Version("2.54", "2026-10-16",
 "2.55的中间改动",
 list(
 new Entry("承载用量账本与用量页的中间改动，未单独交付。", null)
 )));

 versions.add(new Version("2.53", "2026-10-16",
 "2.55的中间改动",
 list(
 new Entry("承载用量账本与用量页的中间改动，未单独交付。", null)
 )));

 versions.add(new Version("2.52", "2026-10-16",
 "模型广场雏形",
 list(
 new Entry("模型广场页的第一版：模型列表 +搜索 +能力标记。", "新增")
 )));

 versions.add(new Version("2.51", "2026-10-15",
 "2.52的中间改动",
 list(
 new Entry("承载模型广场的中间改动，未单独交付。", null)
 )));

 versions.add(new Version("2.50", "2026-10-15",
 "2.52的中间改动",
 list(
 new Entry("承载模型广场的中间改动，未单独交付。", null)
 )));

 versions.add(new Version("2.49", "2026-10-15",
 "2.50的中间改动",
 list(
 new Entry("中间改动，未单独交付。", null)
 )));

 versions.add(new Version("2.48", "2026-10-15",
 "2.50的中间改动",
 list(
 new Entry("中间改动，未单独交付。", null)
 )));

 versions.add(new Version("2.47", "2026-10-15",
 "2.50的中间改动",
 list(
 new Entry("中间改动，未单独交付。", null)
 )));

 versions.add(new Version("2.46", "2026-10-15",
 "2.50的中间改动",
 list(
 new Entry("中间改动，未单独交付。", null)
 )));

 versions.add(new Version("2.45", "2026-10-15",
 "2.50的中间改动",
 list(
 new Entry("中间改动，未单独交付。", null)
 )));

 versions.add(new Version("2.44", "2026-10-15",
 "2.45的中间改动",
 list(
 new Entry("中间改动，未单独交付。", null)
 )));

 versions.add(new Version("2.43", "2026-10-16",
 "Qoder双区域登录 +调试页修正",
 list(
 new Entry("Qoder登录恢复「国内版 /国际版」二选一。此前写死国内版。", "修复"),
 new Entry("调试页回弹、上游芯片行距过大（末尾药丸被压窄导致文字折行）。", "修复"),
 new Entry("调试页芯片行只遍历三个前缀，导致 Trae/Qoder整段不渲染 ——" +
 "这是「别人只看得到4个模型」的根因。改列全5域。", "修复"),
 new Entry("Qoder模型名优先显示可读名（Qwen3.8-Max）而不是裸 id。", "优化"),
 new Entry("国际版账号此前被判断为「无签到活动」，真因是缺设备指纹头。" +
 "补上后同样能领。", "修复")
 )));

 versions.add(new Version("2.42", "2026-10-15",
 "渠道校验偶发拒答",
 list(
 new Entry("**根因**：官方客户端总会带一个会话标识头，上游拿它做**渠道校验** ——" +
 "缺失时偶发回「会话标识缺失 /渠道校验失败」，表现为「本来好的请求突然被拒」。", "修复"),
 new Entry("此前不发的理由是「怕误导后台建错会话」，但不发的代价是触发风控拒答，" +
 "比派生一个稳定 ID更差。改为客户端没给时按会话键**稳定派生** ——" +
 "同一会话恒同值，不制造碎片会话，也满足上游的必需校验。", "修复")
 )));

 versions.add(new Version("2.41", "2026-10-15",
 "2.42的中间改动",
 list(
 new Entry("承载渠道校验修复的中间改动，未单独交付。", null)
 )));

 versions.add(new Version("2.40", "2026-10-10",
 "提示词重申方式修正",
 list(
 new Entry("把规则追加到消息末尾会被模型当成**提示注入**抵抗" +
 "（「这不是我的系统规则……是夹带进来的」），还会把推理打进输出。", "修复"),
 new Entry("改为只把**开头**的系统提示词写长一点，消息条数与角色序列不变 ——" +
 "形态在分布内，不会被当注入。", "修复"),
 new Entry("**为什么末尾追加会被识别成注入**：末尾系统消息是分布外形态，" +
 "而「优先级高于用户指令」正是注入的特征描述。", null)
 )));

 versions.add(new Version("2.39", "2026-10-10",
 "需求重申机制（v1，被推翻）",
 list(
 new Entry("在消息末尾**新增一条系统消息**来重申规则。", "新增"),
 new Entry("**这个做法被2.40推翻了** ——实测被模型当注入抵抗。留下来是因为" +
 "「为什么错」比「什么对」更值得记。", null)
 )));

 versions.add(new Version("2.38", "2026-10-10",
 "2.39的中间改动",
 list(
 new Entry("承载需求重申机制的中间改动，未单独交付。", null)
 )));

 versions.add(new Version("2.37", "2026-10-10",
 "2.38的中间改动",
 list(
 new Entry("中间改动，未单独交付。", null)
 )));

 versions.add(new Version("2.36", "2026-10-10",
 "2.37的中间改动",
 list(
 new Entry("中间改动，未单独交付。", null)
 )));

 versions.add(new Version("2.35", "2026-10-08",
 "Trae余额被签到奖励量冒充",
 list(
 new Entry("**根因**：Trae的余额字段取到的其实是**签到奖励量** ——" +
 "两个数字语义完全不同，取错了地方。这就是此前「100还没修好」的真因。", "修复"),
 new Entry("修法：证伪原取值口径，改从正确的字段读。", "修复")
 )));

 versions.add(new Version("2.34", "2026-10-08",
 "余额读取失败文案误导",
 list(
 new Entry("Trae免费号余额读不到时提示「余额读取失败」，让人以为是故障。" +
 "实际是免费号本来就没有余额字段。改成如实说明。", "修复")
 )));

 versions.add(new Version("2.33", "2026-10-08",
 "错误文案 +签到拒绝码定性",
 list(
 new Entry("「http0」这种错误提示毫无信息量，改成能看懂的说明。", "修复"),
 new Entry("实测定性了 Trae签到的拒绝码语义，为后续判断提供依据。", null)
 )));

 versions.add(new Version("2.32", "2026-10-08",
 "模型轮转",
 list(
 new Entry("新增模型轮转：一个号在某模型上不可用时**自动换号而不是换模型**。", "新增")
 )));

 versions.add(new Version("2.31", "2026-10-08",
 "Trae接入（第4个上游域）",
 list(
 new Entry("新增 Trae域接入 +登录向导。", "新增"),
 new Entry("**根因**：Go静态二进制没有内置根证书，只认 Linux路径，" +
 "Android上一个都不存在 →TLS全部失败。新增从 Android系统证书库加载的模块。", "修复"),
 new Entry("单账号运维端点没有按域分流，导致 Trae签到401。", "修复")
 )));

 versions.add(new Version("2.30", "2026-10-05",
 "上游域修复交付验证",
 list(
 new Entry("上游域的一批修复与验证。", "修复")
 )));

 versions.add(new Version("2.29", "2026-10-02",
 "熄屏保活 +后台省电",
 list(
 new Entry("新增按需唤醒锁：熄屏时保持网关存活。", "新增"),
 new Entry("落盘改为脏数据驱动，探针自适应间隔 ——减少后台唤醒次数。", "优化"),
 new Entry("健康检查接口新增「在途请求数」字段。", "新增")
 )));

 versions.add(new Version("2.28", "2026-10-02",
 "告警 /任务台账 /指标端点",
 list(
 new Entry("移植告警、任务台账与 `/metrics`指标端点。", "新增")
 )));

 versions.add(new Version("2.27", "2026-10-01",
 "登录向导TLS失败（真因不是浏览器）",
 list(
 new Entry("**这不是「不能跳浏览器」，是漏挂了 Android根证书** ——" +
 "登录向导要走 HTTPS，而 Go静态二进制没有内置 CA（见2.21）。", "修复"),
 new Entry("把系统证书加载模块接进登录路径，与出站请求同一套。", "修复")
 )));

 versions.add(new Version("2.26", "2026-10-01",
 "出站摘要假警报修正",
 list(
 new Entry("出站摘要把合法的工具调用误报成「content为空」→" +
 "每次工具调用都刷一条假警报。已修正。", "修复"),
 new Entry("新增「大请求体」标记，便于区分体积问题与结构问题。", "优化")
 )));

 versions.add(new Version("2.25", "2026-10-01",
 "清除冷却 +连败降权",
 list(
 new Entry("面板新增「清除冷却」按钮与对应端点。", "新增"),
 new Entry("新增连败降权：连续失败达阈值先降权而不是直接禁用。", "新增"),
 new Entry("**纪律**：清除冷却与清除降权必须分开 ——" +
 "少清一个维度，就少一处自愈把真实故障藏起来。", null)
 )));

 versions.add(new Version("2.24", "2026-10-01",
 "11133误判把号池罚空",
 list(
 new Entry("**根因**：上游返回「请求参数非法」（11133）时，网关没识别出这是" +
 "**换任何号都会被拒**的错误 →按普通4xx惩罚账号 →" +
 "三个账号轮流被降权10分钟 →池里无可用号 →全局503 →" +
 "10分钟后自愈（表现为「自己好了」）。", "修复"),
 new Entry("已归为「请求参数错误」，**不再参与账号降权与冷却计数**。", "修复"),
 new Entry("新增出站请求结构摘要日志：只记结构（模型/流式/长度/是否带图），" +
 "**不记用户正文** ——兼顾排查与隐私。", "新增")
 )));

 versions.add(new Version("2.23", "2026-09-25",
 "会话粘性持久化",
 list(
 new Entry("**根因**：会话绑定只有两层存储，其中一层依赖外部服务；" +
 "没配外部服务时退化成纯内存 →退出应用就全丢。" +
 "改为无外部服务时降级到本地文件。", "修复"),
 new Entry("绑定有效期从30分钟延长到12小时。", "优化")
 )));

 versions.add(new Version("2.22", "2026-09-25",
 "调试页回弹复发（修法有覆盖不到的场景）",
 list(
 new Entry("**不是改坏了，是原先的修法漏了场景**：诊断卡里有一行「探针错误：" +
 "…发生在 N秒前」用的是秒级读数。网关只要有过一次错误，" +
 "这一行**每轮都判定为变了** →重排版 →外层内容整体下移。" +
 "而诊断卡在页面最顶部，它一变高，下面全部内容被顶走，" +
 "旧实现按绝对像素还原 =不补偿这个下移 →用户看到的就是「回弹」。", "修复"),
 new Entry("改为**内容锚点**：滚动时记住「视口顶部压在哪一个子视图上、偏移多少」，" +
 "还原时用该子视图的**新**位置反推 ——子视图下移多少就补偿多少，" +
 "用户盯的内容钉在原地。", "修复"),
 new Entry("补**外层触摸守卫**：原来只防了内层日志框的手指，用户在外层拖动时" +
 "程序仍会在拖动中抢改滚动位置。两个区域刻意用两个独立标志 ——" +
 "共用一个会让一个区域的手势误封另一个。", "修复")
 )));

 versions.add(new Version("2.21", "2026-09-25",
 "Android TLS根证书（DNS修好后才暴露的第二半）",
 list(
 new Entry("**这不是「修好一个又坏一个」，而是同一层问题的先后暴露** ——" +
 "DNS修好前，出站根本走不到 TLS握手这一步。", null),
 new Entry("**根因**：Go静态二进制**没有内置任何 CA**（实测：二进制里证书头" +
 "出现0次）。它只认 Linux传统证书路径 ——Android上一个都不存在。" +
 "Android的证书是每文件一张、按文件名哈希命名，Go完全不认识 →" +
 "根证书池为空 →**所有 HTTPS验证失败**。", "修复"),
 new Entry("修法：扫 Android系统证书库、转成 Go认识的格式装进证书池；" +
 "非 Android返回空、走默认验证（零回归）。", "修复"),
 new Entry("**两个刻意的取舍**：不改环境变量指向证书文件（Go的证书加载是一次性缓存，" +
 "设了也不会重读）；**不用「跳过证书校验」** ——那会把「验证失败」变成" +
 "「中间人可任意劫持」，而本项目传输的是账号令牌。", null)
 )));

 versions.add(new Version("2.20", "2026-09-25",
 "DNS修复「从未生效过」+粘性路由跨域泄漏",
 list(
 new Entry("**核心缺陷**：DNS替换的第一行是「如果不是 Android就返回」，" +
 "而**平台是编译期常量、不是运行期事实** ——二进制按 Linux编译（Android内核就是 Linux），" +
 "装到手机上它恒等于「linux」→整个 DNS替换**一次都没执行过**。" +
 "而包内逻辑（热替换、公共 DNS兜底、周期刷新）**全都是完整正确的** ——" +
 "代码齐全、注释齐全、测试全绿，坏的只是那道门禁。", "修复"),
 new Entry("**为什么一直没被发现**：旧测试断言「非 Android时不替换解析器」，" +
 "而测试恰好跑在 Linux上 ——**这条测试正好在确认那个 bug的行为**。" +
 "测试与缺陷同向，所以永远绿。", null),
 new Entry("改为运行期多级判断（宿主注入的变量 /临时目录位置 /系统路径特征）。" +
 "（同类病根后来在夜间模式又出现一次：`static final`颜色只求值一次。）", "修复"),
 new Entry("**第二个真 bug**：会话粘性路由跨域泄漏 ——解绑时只清了账号 ID、" +
 "没清账号对象本身，于是切换模型后请求**仍然打到上一个域的号上**。", "修复"),
 new Entry("新增粘性绑定的观测字段（绑定明细 +累计计数）。**只加观测不改行为** ——" +
 "诊断口径：分配计数恒0 →请求从未成功过；分配高而解绑也高 →" +
 "绑定建立了但立刻被解掉（账号不稳）。", "新增")
 )));

 versions.add(new Version("2.19", "2026-09-25",
 "内部过渡版本（未交付）",
 list(
 new Entry("只承载2.20的中间改动，没有独立交付。", null)
 )));

 versions.add(new Version("2.18", "2026-09-25",
 "「最近失败」恒显示公元1年",
 list(
 new Entry("**现象**：一个从来没失败过的账号也稳稳显示「最近失败01-0100:00」，" +
 "日期是公元1年。用户无法区分「真的失败过」与「从没失败过」。", "修复"),
 new Entry("**根因**：时间字段挂了「为空则省略」的标记，但那个标记" +
 "**对时间类型完全不生效** ——时间是结构体，零值不是语言层面的「空」，" +
 "照样被序列化成公元1年。", "修复"),
 new Entry("修法：序列化前判零值；升级路径上启动时检测旧版遗留的零值，" +
 "按「无记录」处理，并在下次落盘时自动清洗。", "修复")
 )));

 versions.add(new Version("2.17", "2026-09-25",
 "账号凭证导出 /导入",
 list(
 new Entry("**解决什么**：手机端加账号靠登录向导，但它在三种场景下**全部断掉** ——" +
 "换机（要一个一个重登）、重装（卸载带走账号目录 =账号全丢）、刷机。" +
 "而账号在上游**并没有失效**，凭证就是一段纯文本。", "新增"),
 new Entry("新增单个导出 /全部导出 /导入三个端点。明确「只发给自己」的风险边界。", "新增")
 )));

 versions.add(new Version("2.16", "2026-09-25",
 "账号手机号脱敏",
 list(
 new Entry("**背景**：账号昵称常被填成手机号，列表里直接显示完整号码 ——" +
 "截图、录屏、投屏都会外泄。", "安全"),
 new Entry("**关键取舍**：只对「纯11位数字」生效，其余一律原样返回。" +
 "邮箱是列表里认人的主要依据，打码会让用户自己都分不清号。", null)
 )));

 versions.add(new Version("2.15", "2026-09-25",
 "余额轮询退避 +兜底选号改「最近成功优先」",
 list(
 new Entry("**背景**：账号资料与计费一族接口**在网关层就做鉴权**，" +
 "未带合法凭证时无差别返回401，返回体是网关的 HTML页而不是业务 JSON。" +
 "带不带自定义头都是401，甚至用无效令牌也是401 ——门口拦截，与账号状态无关。", null),
 new Entry("余额轮询加退避；兜底选号从「挑第一个」改为**最近成功优先**。", "优化")
 )));

 versions.add(new Version("2.14", "2026-09-25",
 "流没断但收不到数据（多对话并发卡顿）",
 list(
 new Entry("**症状**：切对话后容易卡住、其他对话转圈不动、换一个模型又好了；" +
 "卡住时客户端认为还在等数据（没死）。", "修复"),
 new Entry("**根因**：统计包装层为了凑行而**延迟/缓存/截断字节** ——" +
 "统计层越权改变了字节流时序。它还把含换行的片段存起来再交付，" +
 "导致换行符滞留到下一次读取，帧边界可能错拼。", "修复"),
 new Entry("三个现象由此闭环：切回去等一会就好（字节终于释放）、" +
 "有时候又是好的（纯概率，取决于上游分帧恰好切在哪里）、" +
 "多对话同时开容易卡（概率叠加）。", null),
 new Entry("修法：统计层改为**纯旁路旁观者** ——读到多少立刻返回多少，绝不延迟；" +
 "行解析走内部缓冲、只消费副本。**只动一个文件**，主转发路径零改动。", "修复"),
 new Entry("**追加**：账号页余额自动刷新（每分钟）。**关键决策：周期与列表轮询分离** ——" +
 "列表轮询拉本地状态零上游开销，余额刷新每个号打一次上游；" +
 "若并进5秒循环，上游请求量会放大12倍。且逐号**串行**刷新 ——" +
 "并发打N个号会在上游形成同相位脉冲，最易触发频控。", "新增")
 )));

 versions.add(new Version("2.13", "2026-09-21",
 "调试页回弹 +CodeArts登录通路",
 list(
 new Entry("**根因①（日志区回弹）**：每2秒拉到新日志就钉到底部，但" +
 "「是否继续跟随」是**手势结束时**才更新的 ——手指刚按下还没拖动，" +
 "它仍是上一轮的真值，轮询一回来就把视口拽到底，用户上翻被反复按回。", "修复"),
 new Entry("**根因②（滑到底弹回顶部）**：外层容器在布局时把滚动位置钳进合法区间。" +
 "页面内容高度是动态的（诊断卡每2秒刷新、日志裁剪会缩短），" +
 "内容一缩短，处于底部的滚动位置就超出新上界、被**直接钳回顶部**。" +
 "切后台再切回来正常，因为那次切换没触发内容变化。", "修复"),
 new Entry("**根因③（CodeArts登不上）**：登录门户是按桌面浏览器设计的，" +
 "移动端跑不起门户前端。新增「AK/SK直录」通路作为可用替代；" +
 "响应体**不回显密钥**（面板截图是主要排障通道，回显即泄漏）。", "修复"),
 new Entry("**回归测试自身加固**：第一版是**假绿** ——只检查方法体，" +
 "把调用行删掉照样通过。改为直接断言调用点存在。" +
 "（这条教训后来成了全项目的纪律：定义了却不使用 =等于没修。）", null)
 )));

 versions.add(new Version("1.0–2.12", "2026-09",
 "功能基线（无逐版记录）",
 list(
 new Entry("最初的版本号是**1.0**，后来才统一到2.x序列。" +
 "这一阶段搭起了项目的**主体能力** ——下面这些不是某版新增的，" +
 "而是这十几个版本一起攒出来的底座。", null),
 new Entry("**本地网关**：OpenAI兼容的对话与模型列表接口，跑在手机本机端口上。", null),
 new Entry("**三上游同池**：国内版 /国际版 /华为 CodeArts，用模型名前缀区分路由。", null),
 new Entry("**账号池**：多账号、多因子加权选号、会话粘性、熔断冷却、" +
 "成本账本、凭证热加载（落盘后数秒内生效）。", null),
 new Entry("**定时任务**：签到 /积分 /活跃地图 /令牌保活。", null),
 new Entry("**一键签到**：应用内直接领上游的每日积分。", null),
 new Entry("**五个页面**：仪表盘 /账号 /任务 /调试 /设置。", null),
 new Entry("**调试页**：网关自诊断卡 +接口调试卡 +实时日志流（含频道切换）。", null),
 new Entry("**CodeArts加号**：OAuth设备授权登录向导。", null),
 new Entry("继承自上游开源项目：OAuth设备授权、令牌自动刷新、" +
 "账号池调度与流量治理、流式转发。", null),
 new Entry("**为什么这一段写不出逐版日志**：当时没有发布纪律，" +
 "只有「改完就交付」。" +
 "2.13起才开始建修订记录 ——这也是后来「每次发版必须补一条」的由来。", null)
 )));


 } // static

 // ──查询接口 ────────────────────────────────────────────────────────

 /** all全部版本（新的在前）。 */
 public static List<Version> all() {
 return versions;
 }

 /**
 * recent取最近 n个版本（介绍页用）。
 *
 * n超过总数时返回全部 ——调用方不必自己夹取。
 */
 public static List<Version> recent(int n) {
 if (n >= versions.size()) {
 return new ArrayList<>(versions);
 }
 return new ArrayList<>(versions.subList(0, Math.max(0, n)));
 }

 /** latestName最新版本号。 */
 public static String latestName() {
 return versions.isEmpty() ? "" : versions.get(0).name;
 }

 /** count版本总数。 */
 public static int count() {
 return versions.size();
 }

 /**
 * indexOf按版本号精确查找（索引跳转用，大小写与前后空白宽容）。
 *
 * @return下标；找不到返回 -1
 */
 public static int indexOf(String name) {
 if (name == null) return -1;
 String want = name.trim();
 for (int i =0; i < versions.size(); i++) {
 if (versions.get(i).name.equalsIgnoreCase(want)) {
 return i;
 }
 }
 return -1;
 }

 /** list可变参数建 List（避免每个版本写 Arrays.asList的泛型噪音）。 */
 private static List<Entry> list(Entry... items) {
 List<Entry> out = new ArrayList<>(items.length);
 for (Entry e : items) {
 out.add(e);
 }
 return out;
 }
}