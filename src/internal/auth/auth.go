// Package auth 解析 WorkBuddy auth 文件（嵌套形/扁平形双形态），
// 提供 refresh 后的原子写回。
package auth

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"workbuddy2api/internal/logfmt"
	rl "workbuddy2api/internal/realm" //别名：SetRealmForLogin的参数名就叫 realm，会遮蔽包名
)

// Auth 是归一化后的账号凭证（来源可以是插件 OAuth 嵌套形或手写扁平形）。
type Auth struct {
	// mu 串行化 RefreshToken 写与 SaveAtomic 读，防止并发写回半更新 token。
	mu sync.Mutex

	AccessToken  string
	RefreshToken string
	ExpiresAt    int64 // Unix 秒
	Domain       string
	// realm 账号域（"cn" / "global" / "codearts"），落盘于 auth.realm（嵌套形）或
	// 顶层 realm（扁平形）。空 = 缺省：Realm() 按 domain 后缀回落，最终恒非空。
	//
	// 命名注记：Go 不允许字段与方法同名，持久化字段用未导出 realm，计算访问器用
	// 导出的 Realm()（跨包调用全部走方法）。Parse/SaveAtomic/login 在包内读写字段。
	realm        string
	UID          string
	EnterpriseID string
	Nickname     string
	FilePath     string // 来源文件；refresh 后原子写回此处

	// DeviceToken 设备风控 Token（X-Device-Token 头），来源 auth 文件的 device_token 键。
	DeviceToken string

	// codearts 华为 CodeArts 凭据段（Realm()=="codearts" 的账号使用）：
	// AK/SK/SecurityToken + refresh_token + DPoP 密钥。嵌套形/扁平形均解析
	// （codearts 包经 CodeartsRaw 取原始 JSON 解析 Credential）。
	codearts json.RawMessage

	// trae Trae（字节 AI IDE）凭据段（Realm()=="trae" 的账号使用）：
	// jwt + uid + machine_id + device_id（见 internal/trae 包的 Cred）。
	// 与 codearts 同为"独立凭据段"模式：整段原始 JSON 存着，由 trae 包自己解析
	// —— 避免 auth 包依赖 trae 包的字段细节（两个域各自演进互不影响）。
	trae json.RawMessage

	// qoder Qoder（阿里 AI IDE）凭据段（Realm()=="qoder" 的账号使用）：
	// access_token + refresh_token + uid + realm(cn/intl)（见 internal/qoder
	// 包的 Credential）。同 trae/codearts 模式：整段原始 JSON 存着，由 qoder 包
	// 自己解析，auth 不依赖其字段细节。
	qoder json.RawMessage

	// minimax MiniMax Code 凭据段（Realm()=="minimax" 的账号使用）：
	// access_token + refresh_token + expires_at + uuid + device_id +
	// real_user_id + agent_id + realm(cn/intl)（见 internal/minimax 包的
	// Credential）。同 qoder/trae 模式：整段原始 JSON 存着，由 minimax 包自己
	// 解析字段细节。
	minimax json.RawMessage

	// monkeycode MonkeyCode（长亭百智云）凭据段（Realm()=="monkeycode" 的账号使用）：
	// cookie + email + password(可选) + base(cn/intl) + uid/nickname + image_id。
	// 同 minimax/qoder 模式：整段原始 JSON 存着，由 monkeycode 包自己解析。
	//
	// ★本域认证是浏览器 Cookie（服务端 Redis session，固定 TTL不滑动、无 refresh），
	// password仅用于 Cookie失效后自动换新会话。
	monkeycode json.RawMessage

	// openaicompat通用 OpenAI兼容上游的续期附加字段（3.75）。
	//
	//存的形态：{"extra":{"uuid":"...","firstKeyfrom":"...",...}}
	//
	//为什么需要单独一段：有些平台的 refresh **不是只带 refresh_token就够**。
	// LobsterAI必须同时回传 uuid / firstKeyfrom / latestKeyfrom（登录时客户端
	//生成），缺一个就续期失败、只能重登。而这三个字段无处安放：
	// · AccessToken/RefreshToken/ExpiresAt →是通用字段，语义不符
	// ·顶层加 uuid之类 →会污染 WorkBuddy的语义（其它域也读 Auth结构）
	//
	//所以照 trae/qoder/minimax/monkeycode的既有模式：整段原始 JSON存着，
	//字段语义由 server侧的 ocExtraFromAuth解析。这样新增字段不用改 auth包。
	openaicompat json.RawMessage

	// xiaohuanxiong 商汤小浣熊凭据段（3.77，Realm()=="xiaohuanxiong" 的账号使用）：
	// access_token + refresh_token + expires_at + uid/nickname + session_cookie。
	//
	// 同 minimax/monkeycode 模式：整段原始 JSON 存着，由 xiaohuanxiong 包自己
	// 解析字段细节，auth 不依赖其结构。
	//
	// ★本域特殊性：access_token 与 refresh_token 通常是**同一个 JWT**，但续期
	// 必须用 refresh_token（拿 access 去刷也能成功，却会让上游真的轮换，可能把
	// 官方客户端正在用的凭据顶掉）。所以两字段即便值相同也要分开存。
	//
	// session_cookie 是 /auth/v1/iam/confirm 换来的业务会话，积分类接口认它，
	// 对话接口认 Bearer —— 两者都要。
	xiaohuanxiong json.RawMessage

	// lobsterai 有道龙虾（LobsterAI）凭据段（3.77，Realm()=="lobsterai" 的账号使用）：
	// access_token + refresh_token + expires_at + 五个续期归因字段。
	//
	// ★那五个归因字段（refreshToken/firstKeyfrom/latestKeyfrom/uuid/userId）是
	// 续期的硬要求，缺一个就失败。它们由登录时的官方客户端生成，用户从客户端
	// 配置文件里抄出来粘贴 —— 所以必须原样存着。
	lobsterai json.RawMessage
}

// Lock 供同进程内其他包（upstream.RefreshToken）在改写 Auth 字段期间加锁。
func (a *Auth) Lock() { a.mu.Lock() }

// Unlock 释放 a.Lock 获取的锁。
func (a *Auth) Unlock() { a.mu.Unlock() }

// AccessTokenValue 加锁读取 AccessToken（出站请求头一律经此取值，勿直读字段）。
//
// 为什么必须加锁：RefreshToken 在 a.mu 内改写 AccessToken/RefreshToken/Domain/ExpiresAt
// （client.go「第 2 段（锁内）：校验快照一致后写回」），而所有出站请求头构造
// （ChatHeaders / BillingHeaders / fetchEnterpriseModels / fetchV3Models /
// global_models）与调度器的 token 检查都在锁外直读这些字段。生产上两侧真会并发：
// Scheduler.RunKeepaliveNow 定时对**每个**非禁用账号刷新（与是否有在途请求无关），
// 而 handler 正基于**同一个** *auth.Auth 指针构造请求头（Pool.AuthByUID/List 返回的
// 就是池内同一个对象）。无同步直读构成数据竞争，go test -race 实证：
//
//	WARNING: DATA RACE
//	Write at ... by goroutine:
//	  (*Client).RefreshToken()  internal/upstream/client.go:929
//	Previous read at ... by goroutine:
//	  (*Client).ChatHeaders()   internal/upstream/headers.go:224
//
// （回归测试 upstream.TestChatHeadersRacesRefreshToken）。
func (a *Auth) AccessTokenValue() string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.AccessToken
}

// ExpiresAtValue 加锁读取 ExpiresAt（3.73）。
//
// 为什么要这个访问器：openai-compat 域要用它判断「key 是否该续期」，
// 而 ExpiresAt 是私有字段（RefreshToken 会在锁内改写它，裸读是数据竞争）。
func (a *Auth) ExpiresAtValue() int64 {
	if a == nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.ExpiresAt
}

// ApplyCompatCredential 把 openai-compat 续期结果写回账号并落盘（3.73）。
//
// 三段式（与 upstream.RefreshToken 同纪律）：
//  1. 锁内写内存字段
//  2. 解锁（SaveAtomic 内部会 Lock，持锁调用 = 自死锁）
//  3. 锁外落盘，失败返回 error 让调用方看见
//
// 为什么要落盘而不只是改内存：不落盘的话进程重启后又拿过期 key 去撞，
// 而用户看到的是「刚续期过怎么又要重导」。这与 3.00 修复的
// 「内存有新 RT、磁盘是旧的」是同一条教训。
func (a *Auth) ApplyCompatCredential(apiKey, refreshToken string, expiresAt int64) error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	if apiKey != "" {
		a.AccessToken = apiKey
	}
	if refreshToken != "" {
		a.RefreshToken = refreshToken
	}
	if expiresAt > 0 {
		a.ExpiresAt = expiresAt
	}
	filePath := a.FilePath
	a.mu.Unlock()

	if filePath == "" {
		return nil // 纯内存账号（测试/未落盘）：没有地方可写
	}
	return a.SaveAtomic()
}

// DomainValue 加锁读取 Domain（同 AccessTokenValue：RefreshToken 在锁内改写它）。
func (a *Auth) DomainValue() string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.Domain
}

// RefreshTokenValue 加锁读取 RefreshToken（同 AccessTokenValue：RefreshToken 在锁内
// 改写它）。调度器的「有无凭证」前置守卫（checkin/keepalive/travel 的
// `a.RefreshToken == ""`）必须经此取值，勿直读字段。
//
// 与 #125 修的 AccessToken/Domain 属同一类：守卫是纯读、刷新是纯写，二者无同步即
// 构成数据竞争（RefreshToken 写回在 client.go「第 2 段（锁内）」的 `if tok.RefreshToken
// != ""` 分支）。go test -race 实证（回归测试 scheduler.TestKeepaliveGuardRacesRefreshToken）：
//
//	WARNING: DATA RACE
//	Read at ... by goroutine:
//	  (*Scheduler).RunKeepaliveNow()  internal/scheduler/scheduler.go:654
//	Previous write at ... by goroutine:
//	  (*Client).RefreshToken()        internal/upstream/client.go:931
func (a *Auth) RefreshTokenValue() string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.RefreshToken
}

// globalEnabled 全局开关：global realm 是否路由（D5 双保险）。
// 默认开启（与 config global.enabled 缺省 true 一致）：Realm() 正常按显式 realm/
// domain 判定 global/cn。显式 SetGlobalEnabled(false)（config "enabled": false）关闭
// → 逃生门：纯 CN 部署，即便 auth 文件写了 realm=global 或 domain 为 .workbuddy.ai
// 也恒判 cn——「关了才锁死」的单一闸口集中收敛在 Realm()/IsGlobal() 里。
var globalEnabled atomic.Bool

func init() { globalEnabled.Store(true) }

// SetGlobalEnabled 注入 global realm 路由开关（false = 锁死纯 CN，逃生门）。
func SetGlobalEnabled(enabled bool) { globalEnabled.Store(enabled) }

// Realm 返回账号的归一化域：显式 Realm=="global" 或 domain 后缀 .workbuddy.ai → "global"，
// 否则 "cn"。显式 global 优先于 domain 回落（D1）。
// 全局开关 SetGlobalEnabled(false) 时恒 "cn"（逃生门：纯 CN 锁定，不影响默认行为）。
// 空 realm + 空 domain → "cn"（老 CN 凭证零回归）。
func (a *Auth) Realm() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.realmLocked()
}

// realmLocked Realm 的无锁内部实现：仅限**已持 a.mu** 的调用方使用（sync.Mutex 不可重入，
// 锁内再调 Realm() 会自锁）。realm 由 BackfillRealm 改写、Domain 由 RefreshToken 在锁内
// 改写，故读取必须与写方同锁（理由见 AccessTokenValue 注释）。
//
// codearts 判定必须放在逃生门**之前**：global 逃生门（SetGlobalEnabled(false)）的语义是
// 「纯 CN 部署锁死国际版路由」，而 codearts 是华为云域、既非 CN 也非 global，与逃生门
// 无关。历史缺陷：本方法早期版本无 codearts 分支，导致 realm=codearts 的账号被降级成
// cn——连带 model 前缀路由（codearts:xxx）、账号池分域、codearts 签到筛选全部不可达，
// 整个 CodeArts 能力静默失效。判定依据是**持久化标识**（realm 字段）或 codearts 凭证段，
// 不依赖逃生门开关。
func (a *Auth) realmLocked() string {
	if r := strings.TrimSpace(a.realm); r == "codearts" {
		return "codearts"
	}
	// trae 判定与 codearts 同性质：既非 CN 也非 global，**必须放在逃生门之前**
	// （逃生门 SetGlobalEnabled(false) 的语义是"锁死国际版"，与 Trae 无关）。
	// 判定依据同样是持久化标识——凭证里带了 trae 段就是 trae 账号。
	//
	// 历史教训（codearts 那次的注释）：早期漏了分支导致整个域被降级成 cn，
	// 表现为「模型列表有前缀、请求却全走错上游」的静默失效。故这里与 codearts
	// 并列写在逃生门之前，不靠 domain 猜。
	if r := strings.TrimSpace(a.realm); r == "trae" {
		return "trae"
	}
	if len(a.trae) > 0 && strings.TrimSpace(a.realm) == "" {
		return "trae"
	}
	// qoder 判定与 trae/codearts 同性质：既非 CN 也非 global，**必须放在逃生门之前**
	// （逃生门语义是"锁死国际版"，与 Qoder 无关）。
	//
	// ★ 这里尤其不能靠 domain 猜：Qoder 双区域的 domain 是 qoder.com.cn / qoder.com，
	// 前者按 CN 后缀会被判成 cn —— 于是 realm 一旦落盘为 cn 就永久胜出（LoadDir 不再
	// backfill），Qoder 域被静默降级成 cn，其 COSY 签名凭据被当 WorkBuddy token 用。
	// 与 codearts/trae 曾踩的坑完全同型，故显式列举。
	// ★3.45：Qoder 拆成两个域（qoder = 国内 qoder.com.cn / qoder-intl = 国际 qoder.com）。
	// 判据用**凭据段里的 realm**（设备码登录时按实际站点写入的事实值），
	// 不用 auth.realm：国内站 domain 是 qoder.com.cn，一旦被推断成 cn 就永久胜出。
	if len(a.qoder) > 0 {
		var seg struct {
			Realm string `json:"realm"`
		}
		if err := json.Unmarshal(a.qoder, &seg); err == nil {
			if strings.TrimSpace(seg.Realm) == "intl" {
				return "qoder-intl"
			}
			return "qoder"
		}
	}
	if r := strings.TrimSpace(a.realm); r == "qoder" || r == "qoder-intl" {
		return r
	}
	// minimax 判定与 qoder/trae/codearts 同性质：既非 CN 也非 global，
	// **必须放在逃生门之前**（逃生门语义是"锁死国际版"，与 MiniMax 无关）。
	//
	// ★ 同样不能靠 domain 猜：MiniMax 双区域是 agent.minimax.cn / agent.minimax.io，
	// 前者按 CN 后缀会被判成 cn —— realm 一旦落盘为 cn 就永久胜出（LoadDir 不再
	// backfill），MiniMax 域被静默降级成 cn，其签名凭据被当 WorkBuddy token 用。
	// minimax判定：**凭据段优先**，不依赖 realm标识。
	//
	// ★3.41实测事故（勿改回「realm非空优先」）：SetRealmForLogin的白名单
	//最初没收 minimax，于是登录时 realm落盘为空；紧接着 LoadDir的 BackfillRealm
	//按 domain=agent.minimax.cn推断成 "cn"并写盘。此后 realm="cn"恒定非空，
	//本方法的「段非空 + realm为空」兜底分支**永远进不去** →整个域被静默降级成 cn：
	// ·面板 MiniMax筛选里看不到这个号（用户报「签到完成号直接消失了」）
	// ·主签到把它的 token打向 WorkBuddy上游 →必然401 →连败计数
	//
	//所以这里反过来：**只要 minimax段在，就是 minimax号**。
	//凭据段是硬的（没有它根本发不出请求），realm字符串是软的（可被推断写错）。
	if len(a.minimax) > 0 {
		return "minimax"
	}
	if r := strings.TrimSpace(a.realm); r == "minimax" {
		return "minimax"
	}
	// xiaohuanxiong / lobsterai（3.77）：与 minimax 同一语义 —— **凭据段优先**。
	//
	// 理由同上（3.41 事故）：realm 字符串可以被 BackfillRealm 按 domain 后缀
	// 推断写错（小浣熊的 domain 是 xiaohuanxiong.com，推断逻辑会把它当 cn；
	// LobsterAI 的 domain 是 lobsterai-server.youdao.com，同样无匹配）。
	// 一旦 realm 被写错且非空，「段非空 + realm 为空」的兜底分支就永远进不去。
	//
	// 凭据段是硬的（没有它根本发不出请求），realm 是软的，所以段优先。
	if len(a.xiaohuanxiong) > 0 {
		return "xiaohuanxiong"
	}
	if len(a.lobsterai) > 0 {
		return "lobsterai"
	}
	if r := strings.TrimSpace(a.realm); r == "xiaohuanxiong" || r == "lobsterai" {
		return r
	}
	//monkeycode分国内/国际两个域（cn站与intl站的模型清单、余额政策不同）：
	//**realm字符串优先**（导入时按 base写入），凭据段只作兜底、不区分站点。
	if r := strings.TrimSpace(a.realm); r == "monkeycode" || r == "monkeycode-intl" {
		return r
	}
	if len(a.monkeycode) > 0 {
		return "monkeycode"
	}
	//标识缺失但带 codearts凭证段（如早期未写 realm的存量文件、或手工构造）：
	// 有 AK/SK 就是 codearts 账号，比按 domain 猜更可靠。
	if len(a.codearts) > 0 && strings.TrimSpace(a.realm) == "" {
		return "codearts"
	}
	// ★ 3.73：openai-compat 实例域。
	//
	// 判据：realm 非空、**不属于内置固定域**、且形状合法（小写标识符）。
	//
	// 为什么不用白名单：实例名来自配置（lobsterai / tokenrouter / 任意），
	// 不可能穷举。而 realm 落到这里的来源只有两个 —— SetRealmForCompat
	// （admin 导入时设，已校验过配置里注册）或磁盘上已有的值。两者都可信。
	//
	// **必须放在逃生门之前**（与 codearts/trae/qoder/minimax 同理）。
	if r := strings.TrimSpace(a.realm); r != "" && !isBuiltinRealm(r) && looksLikeCompatRealm(r) {
		return r
	}
	if !globalEnabled.Load() {
		return "cn"
	}
	if strings.TrimSpace(a.realm) == "global" || isGlobalDomain(a.Domain) {
		return "global"
	}
	return "cn"
}

// ResolveRealm 归一化 realm（cn/global）：显式非空优先，否则按原始 domain 推断
// （isGlobalDomain）。不受逃生门影响（逃生门是路由锁，不应影响标识判定）；
// domain 也为空 → "cn"（老 CN 凭证零回归）。
func ResolveRealm(explicit, domain string) string {
	if r := strings.TrimSpace(explicit); r != "" {
		return r
	}
	if isGlobalDomain(domain) {
		return "global"
	}
	return "cn"
}

// BackfillRealm 为缺省 realm 标识的账号持久化补标识：a.realm 为空时按「原始 domain 推断」
// 写回（cn/global），返回 (是否有变更, 归一化后的 realm)。已有标识不动（幂等）。
//
// 注意用 isGlobalDomain(a.Domain) 直接推断，而非 Realm()——Realm() 在逃生门
// （SetGlobalEnabled(false)）下恒降级 cn，把 global 账号写死成 cn 会永久污染凭证
// （逃生门是纯 CN 部署的临时锁，不应改写落盘数据）。domain 也为空时写 "cn"（老 CN 凭证）。
//
// ★ codearts 必须豁免（真实缺陷修复）：
//
// 带 codearts 凭证段、但 auth.realm 为空的文件**不应该**被 backfill 成 cn。
// codearts 的身份由凭证段判定（realmLocked 第一条分支），domain 对它毫无意义——
// 按 domain 推断出的 cn 是个纯粹的噪音值，却会被 SaveAtomic 落盘，
// 使文件进入「realm=cn + codearts 凭证段」的**自相矛盾**状态。
//
// 触发路径曾经真实存在：用户手工导入一条不带 realm 的 codearts 条目
// （{"account":{"uid":...},"codearts":{"access_key_id":...,"secret_access_key":...}}），
// 落盘后第一次 LoadDir 就会被 backfill 写成 realm=cn 并持久化。
// 手工导入是本仓库明确支持、且在手机端**唯一可行**的 CodeArts 接入方式
// （华为云门户在移动浏览器上不渲染，见 adminCodeartsImport 注释），
// 所以这条路径不是边角形态。
//
// 豁免的判据用「凭证段存在」而非 a.Realm()=="codearts"：后者在 realm 为空时
// 也返回 codearts（同一分支），但依赖 Realm() 会带上逃生门语义——此处要的是
// **持久化标识的推断**，不该受路由锁影响（与上方「不能用 Realm() 推断」同一条理由）。
//
// ★ trae 同样必须豁免（2.31，与 codearts 同型）：
// 带 trae 凭证段、但 realm 为空的文件不该被 backfill 成 cn。trae 账号的 domain
// 是 "trae.cn"，按后缀推断会得到 cn —— 而 realmLocked 是「realm 标识非空优先」，
// 于是**先被写进文件的 realm=cn 会永久胜出**（realm 一旦落盘，LoadDir 不再 backfill），
// trae 域被静默降级成 cn。这条路径并非边角：SetRealmForLogin 早期不收 trae，
// 登录落盘出的正是「有 trae 段、realm 为空」的文件。
func (a *Auth) BackfillRealm() (bool, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if strings.TrimSpace(a.realm) != "" {
		return false, a.realm
	}
	if len(a.trae) > 0 {
		// 不改写任何东西：trae 的身份来自凭证段，无需 realm 标识。
		return false, "trae"
	}
	if len(a.qoder) > 0 {
		// 3.45：拆域后返回值也要带上站点（intl），不能一律回 "qoder"。
		var seg2 struct {
			Realm string `json:"realm"`
		}
		// 不改写任何东西：qoder 的身份来自凭证段，无需 realm 标识。
		// ★ 这条豁免尤其必要：Qoder CN 的 domain 是 qoder.com.cn，按后缀推断会得到 cn，
		// 与 trae 同型 —— 一旦被写成 realm=cn 就永久压制 realmLocked 的 qoder 分支。
		if json.Unmarshal(a.qoder, &seg2) == nil && strings.TrimSpace(seg2.Realm) == "intl" {
			return false, "qoder-intl"
		}
		return false, "qoder"
	}
	if len(a.codearts) > 0 {
		//不改写任何东西：codearts的身份来自凭证段，无需 realm标识。
		return false, "codearts"
	}
	// ★ minimax同理（3.40事故）：MiniMax的 domain是 agent.minimax.cn，按后缀
	//推断会得到 cn ——而 realm一旦落盘为 cn就永久压制 realmLocked的 minimax分支。
	//这条**不是边角路径**：SetRealmForLogin早期白名单漏收 minimax，登录落盘出的
	//正是「有 minimax段、realm为空」的文件，紧接着就被这里推断成 cn并持久化。
	if len(a.minimax) > 0 {
		//不改写任何东西：minimax的身份来自凭证段，无需 realm标识。
		return false, "minimax"
	}
	//monkeycode同理：它的 base是 monkeycode-ai.com/.net，按 domain后缀推断
	//会得到"",而 realm一旦被写成 cn就永久压制 realmLocked的凭据段分支。
	if len(a.monkeycode) > 0 {
		return false, "monkeycode"
	}
	r := ResolveRealm("", a.Domain)
	a.realm = r
	return true, r
}

// RepairGlobalRealm 修复**由本缺陷造成**的落盘污染：realm 被写成 "cn"、但 domain 属
// 历史漏识的国际版家族时纠正为 "global"。返回是否发生了修复。
//
// ★ 为什么只修 codebuddy.ai 家族、**不修 workbuddy.ai 家族**（关键边界）：
//
//	workbuddy.ai 家族历史上**一直能被正确识别**，所以 realm=cn + domain=workbuddy.ai
//	不可能是我们算错的——只能是用户/逃生门**显式指定**的（"就是要把这个国际版当 CN 用"）。
//	这种 intent 必须尊重（auth_test.go TestLoadDirBackfillsRealm 的 c2 用例即此契约）。
//
//	codebuddy.ai 家族则相反：历史版本根本不认识它，BackfillRealm 必然算出 "cn" 并
//	持久化。因此 realm=cn + domain=codebuddy.ai **不可能**是用户意图（用户无从表达），
//	只可能是机器算错的结果 —— 这正是要修的污染。
//
// 判据是否可以推广到"以后新增国际版域名"：不能一律套 repair。新增域名若想自愈，
// 必须单独判断它在历史版本里是否可被识别（历史不可识 → 可安全 repair）。
//
// 幂等：已修好后再次调用返回 false（realm 已是 global）。
// 作用面：仅 realm=="cn"；空值由 BackfillRealm 负责，global/codearts 本就正确。
func (a *Auth) RepairGlobalRealm() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if strings.TrimSpace(a.realm) != "cn" {
		return false
	}
	// 仅历史漏识家族（见上方注释）：必须是污染，不可能是用户显式 CN 意图。
	if !isNewlyRecognizedGlobalDomain(a.Domain) {
		return false
	}
	a.realm = "global"
	return true
}

// isNewlyRecognizedGlobalDomain判定 domain是否属于「历史版本漏识、本期才补上」的
// 国际版家族（目前仅 codebuddy.ai 系）。
//
// 与 isGlobalDomain 的关系：本集合 ⊆ 国际版家族全集。workbuddy.ai 系虽同为国际版，
// 但历史上已正确识别，故**不在**本集合内 —— 它的 cn 标识可能是用户显式意图，不能自愈。
// 新增本期修复域名时请同步维护 RepairGlobalRealm 的注释契约。
func isNewlyRecognizedGlobalDomain(d string) bool {
	d = strings.ToLower(strings.TrimSpace(d))
	if d == "" {
		return false
	}
	const family = "codebuddy.ai"
	return d == family || strings.HasSuffix(d, "."+family)
}

// RepairMinimaxRealm修复「有 minimax凭据段、但 realm被推断写成别的值」的落盘污染。
//
// ──由来（3.40/3.41真实事故）────────────────────────────────────────
//
// SetRealmForLogin早期白名单只收 cn/global/trae/qoder，saveMinimaxCredential
// 传进来的 "minimax"被**静默忽略** → realm落盘为空 →紧接着 LoadDir的
// BackfillRealm按 domain=agent.minimax.cn推断成 "cn"并持久化。
// 此后 realm="cn"恒定非空，realmLocked的「段兜底」分支永远进不去。
//
// 症状（用户报的正是这条）：
// -面板 MiniMax筛选里看不到这个号 ——看起来像「签到完号直接消失了」；
// -它被当 CN号，主签到把它的 token打向 WorkBuddy上游 →必然401 →连败计数。
//
// ──为什么可以无条件纠正 ────────────────────────────────────────────
//
// 判据是「凭据段存在」而不是 realm字符串：没有 minimax段根本发不出本域请求，
// 所以段存在就是硬证据，纠正不可能覆盖用户的合法意图（与 RepairGlobalRealm
// 需要小心区分「用户显式 CN意图」不同 ——那种歧义在这里不存在）。
//
// 幂等：已正确时返回 false。
func (a *Auth) RepairMinimaxRealm() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.minimax) == 0 {
		return false
	}
	if strings.TrimSpace(a.realm) == "minimax" {
		return false
	}
	a.realm = "minimax"
	return true
}

// RepairMonkeycodeRealm修复「有 monkeycode凭据段、但 realm与站点不匹配」的落盘污染。
//
// ──由来（3.45真实事故）──────────────────────────────────────────
//
// monkeycode被拆成两个域（monkeycode = 国内 .com / monkeycode-intl = 国际 .net）之前，
// 两个号都是按 "monkeycode" 落盘的。拆域后它们继续留在国内域，于是：
//
//	· 国际站的号被当作国内号使（余额、模型清单、额度政策完全不同的两套）；
//	· `monkeycode-intl:` 前缀的模型解析到一个**空域** → 请求必然 503「无可用账户」。
//
// ──判据为什么是凭据里的 base而不是 realm──────────────────────
//
// base是导入时根据实际请求的站点写进去的（Fact），realm是后来推断出来的结论。
// 两者冲突时以 base为准 —— 与 RepairGlobalRealm 同理（domain 优先于推断）。
//
// 幂等：已正确时返回 false。
func (a *Auth) RepairMonkeycodeRealm() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.monkeycode) == 0 {
		return false
	}
	var seg struct {
		Base string `json:"base"`
	}
	if err := json.Unmarshal(a.monkeycode, &seg); err != nil {
		return false
	}
	// base缺省视为国内站（与 monkeycode.ParseCredential 的缺省一致）。
	want := "monkeycode"
	if strings.Contains(strings.TrimSpace(seg.Base), "monkeycode-ai.net") {
		want = "monkeycode-intl"
	}
	if strings.TrimSpace(a.realm) == want {
		return false
	}
	a.realm = want
	return true
}

// RepairQoderRealm按**凭据段里的站点**纠正 qoder 的 realm（3.45拆域后）。
//
// 判据与 RepairMonkeycodeRealm 同理：凭据里的 realm 是设备码登录时按实际站点
// 写入的事实值，而 auth.realm 是后来推断/导入时写的结论。两者冲突时以凭据为准。
//
// 不修的后果：国际站的号留在 qoder 域里 → `qoder-intl:` 前缀的模型解析到空域，
// 恒定 503「无可用账户」；国内站的号被当国际号用（两条站点的 COSY 签名域不同）。
//
// 幂等：已正确时返回 false。
func (a *Auth) RepairQoderRealm() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.qoder) == 0 {
		return false
	}
	var seg struct {
		Realm string `json:"realm"`
	}
	if err := json.Unmarshal(a.qoder, &seg); err != nil {
		return false
	}
	want := "qoder"
	if strings.TrimSpace(seg.Realm) == "intl" {
		want = "qoder-intl"
	}
	if strings.TrimSpace(a.realm) == want {
		return false
	}
	a.realm = want
	return true
}

// RealmStored 直读持久化的 realm 标识（可能为空 = 未 backfill 的旧文件，Realm() 会 fallback）。
func (a *Auth) RealmStored() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.realm
}

// SetRealmForLogin 在**落盘前**显式设定 realm 标识（面板 OAuth 登录建凭证时调用）。
//
// 为什么必须显式设而不能靠 BackfillRealm：后者按 domain 后缀推断，而上游部分
// 响应不带 domain——此时 ResolveRealm("", "") 会写死 "cn"，把国际版账号永久
// 污染成 CN（realm 一旦落盘，LoadDir 就不再 backfill）。
// 调用方（server/admin_login.go）已知请求的是哪个 realm，是最可靠的权威来源。
//
// ★ trae（2.31 修的真实缺陷）：早期本方法只收 cn/global，于是 saveTraeCredential
// 调 SetRealmForLogin("trae") 被**静默忽略** —— realm 落盘为空，随后 LoadDir 的
// BackfillRealm 把 trae 账号按 domain 推断成 "cn" 并持久化，realmLocked 终判 cn，
// Trae JWT 被当 WorkBuddy token 用（聊天路由无 trae 账号可选、CN 任务拿它打
// /daily-checkin 必然 401）。这与 codearts 曾踩的坑同型，故显式纳入白名单。
//
// ★ minimax（3.41修的真实事故，与 trae完全同型）：白名单漏收 "minimax"，
// saveMinimaxCredential传进来的 "minimax"被**静默忽略** → realm落盘为空 →
// 下一次 LoadDir的 BackfillRealm按 domain=agent.minimax.cn推断成 "cn"并持久化 →
// 这个号在面板上归到「CodeBuddy」、MiniMax筛选里看不到（用户报「签到完成号直接消失了」），
// 而主签到还会把它的 token打向 WorkBuddy上游（必然401）。
//
// codearts **不在**此列：它走独立的 AK/SK凭证链，身份由凭证段判定
// （admin_cred_io.go刻意不调本方法，见其注释），传入被忽略是正确行为。
//
// ★教训（写在这里防第三次）：**每新增一个"独立凭据段"的域，必须同时改三处**——
// 本白名单、BackfillRealm的豁免、realmLocked的分支。漏任一处都会静默降级成 cn。
func (a *Auth) SetRealmForLogin(realm string) {
	r := strings.TrimSpace(realm)
	// ★ 3.73：**保持原白名单不变**，不放宽。
	//
	// 我最初想放开成「任意小写标识符」以支持 openai-compat 的动态实例名，
	// 但被既有测试拦下了（TestSetRealmForLoginStillRejectsGarbage 明确要求
	// `cn2` 这种值必须被拒）。那个测试守的是对的：本方法是**登录**入口，
	// 它的调用方都是内置域，放开等于给所有登录路径开一个「随便写 realm」的口子。
	//
	// openai-compat 走的是另一条路 —— 它没有登录流程，只有「导入 Key」，
	// 由 admin 端点直接调 SetRealmForCompat（见下方），不经过这里。
	// ★3.80：白名单收敛到 internal/realm的 loginSettable。
	//
	//注意它与 Builtin的**差集**：codearts是内置域但不在登录白名单里
	// （它走 AK/SK导入、自己设 realm，有独立测试锁定）。这个区分现在由
	// realm.IsLoginSettable表达，不会再因为「加域时顺手复制一份名单」而漂移。
	if !rl.IsLoginSettable(r) {
		return
	}
a.mu.Lock()
	a.realm = r
	a.mu.Unlock()
}

// isBuiltinRealm 报告 r 是否内置固定域。
//
// 与 SetRealmForLogin 的白名单同源（两处必须同步改）：realmLocked 用它排除
// 「内置域不该走到 compat 分支」的情况。
func isBuiltinRealm(r string) bool {
	// ★3.80：清单已收敛到 internal/realm（唯一真源）。
	//本函数保留为包内调用点，逻辑委托过去 ——加域不需要再改 auth包。
	return rl.IsBuiltin(r)
}

// looksLikeCompatRealm 报告 r 形状是否像 openai-compat 实例名。
//
// 判据与 SetRealmForCompat 的形状校验一致（小写字母/数字/连字符，非纯数字）。
// 两处复制是刻意的：realmLocked 在热路径上（每个请求都调），不该为了复用
// 去多一层函数调用；而两处逻辑都只有几行，同步成本低。
func looksLikeCompatRealm(r string) bool {
	if r == "" || len(r) > 64 {
		return false
	}
	allDigits := true
	for _, c := range r {
		switch {
		case c >= 'a' && c <= 'z':
			allDigits = false
		case c >= '0' && c <= '9':
		case c == '-':
			allDigits = false
		default:
			return false
		}
	}
	return !allDigits
}

// SetRealmForCompat 设定 openai-compat 实例的 realm（3.73）。
//
// 为什么不复用 SetRealmForLogin：那个方法的白名单是**登录入口**的防线
// （测试锁定「cn2 必须被拒」），而 openai-compat 的实例名是配置里动态的，
// 两者判据天然不同。混在一起要么放宽登录防线，要么让配置失效 ——
// 分开是两个都对。
//
// 校验责任在调用方（server 侧的 admin 导入端点）：它必须确认 name 已在
// config 的实例列表里注册。这里只做形状校验（防止明显非法的值落盘）。
func (a *Auth) SetRealmForCompat(name string) bool {
	n := strings.TrimSpace(name)
	if n == "" || len(n) > 64 {
		return false
	}
	// 形状校验：小写字母/数字/连字符，且不能是纯数字。
	for _, c := range n {
		switch {
		case c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9':
		case c == '-':
		default:
			return false
		}
	}
	allDigits := true
	for _, c := range n {
		if c < '0' || c > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		return false
	}
	a.mu.Lock()
	a.realm = n
	a.mu.Unlock()
	return true
}

// IsGlobal 报告账号是否 global 域（含逃生门：GlobalEnabled=false 时恒 false）。
//
// ⚠️ **加锁方法**：内部转调 Realm()，后者会 a.mu.Lock()。
//
// 因此**绝不能**在已持 a.mu 的代码里调用它 —— sync.Mutex 不可重入，会自死锁，
// 且现象是**整个请求静默挂住**而不是报错，极难排查（3.00 就踩过一次同类：
// 在 defer a.mu.Unlock() 生效区里调 SaveAtomic，测试卡 48s 被 timeout 杀掉）。
//
// 若你正在持锁上下文里，用 realmLocked()（见其注释）。
//
// 跨包情况（pool 的 p.mu → 本方法的 a.mu）是安全的：auth 包从不回调 pool，
// 锁序单方向，不成环（REVIEW-U.md §9 有完整论证）。
func (a *Auth) IsGlobal() bool { return a.Realm() == "global" }

// IsWorkBuddyRealm 报告账号是否属于 WorkBuddy 系（cn / global）。
//
// ★ 为什么需要它（2.31 修的真实缺陷）：网关自带的 token 链任务（签到 / 旅行 /
// 活跃上报 / token 保活 / 连登奖励）只服务 cn+global —— 它们打的是 WorkBuddy
// 上游（codebuddy.cn / workbuddy.ai），token 语义是 WorkBuddy 的 access/refresh。
//
// codearts 靠"落盘时不写顶层 accessToken/refreshToken"侥幸避开了这些循环的
// 「token 非空」判据；但 trae 账号**带顶层 token**（saveTraeCredential 写了
// AccessToken/RefreshToken，因为 Trae 登录链确实产出它们），于是会被判据放行、
// 拿 Trae JWT 去打 WorkBuddy 端点，必然失败并污染该号的错误计数（连续失败 →
// 降权/冷却），表现为"加了 Trae 账号后 CN 签到开始报错、账号无故被罚"。
//
// 故把"是否 WorkBuddy 域"抽成一个显式谓词，五处任务循环统一用它门控，不再依赖
// "恰好没写 token"这种隐式契约（隐式契约正是上面那个缺陷的成因）。
func (a *Auth) IsWorkBuddyRealm() bool {
	switch a.Realm() {
	case "cn", "global":
		return true
	}
	return false
}

// CodeartsRaw 返回 codearts 凭据段原始 JSON（无段/空 → nil）。
// 供 codearts 包解析 Credential（AK/SK/SecurityToken + 刷新材料）。
func (a *Auth) CodeartsRaw() json.RawMessage {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.codearts
}

// TraeRaw 返回 trae 凭据段原始 JSON（无段/空 → nil）。
// 供 server 侧解析成 trae.Cred（jwt / uid / machine_id / device_id）。
//
// 与 CodeartsRaw 同模式：auth 包只负责"原样存取"，字段语义由领域包自己解析。
func (a *Auth) TraeRaw() json.RawMessage {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.trae
}

// SetTraeRaw 写入 trae 凭据段（原样保存，落盘进 auth 文件顶层 "trae" 键）。
// 传空切片 = 清除该段。
//
// 同样与 SetRealmForLogin 配对：realmLocked() 在「realm=="trae" 或 trae 段非空」
// 任一成立时即判 trae，两个写口都要调才不会出现"有凭证但被判成 cn"的静默失效。
func (a *Auth) SetTraeRaw(raw []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.trae = json.RawMessage(append([]byte(nil), raw...))
}

// QoderRaw 返回 qoder 凭据段原始 JSON（无段/空 → nil）。
// 供 server 侧解析成 qoder.Credential。
//
// 与 TraeRaw/CodeartsRaw 同模式：auth 只负责"原样存取"，字段语义由 qoder 包自解析。
func (a *Auth) QoderRaw() json.RawMessage {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.qoder
}

// SetQoderRaw 写入 qoder 凭据段（原样保存，落盘进 auth 文件顶层 "qoder" 键）。
// 传空切片 = 清除该段。
//
// 与 SetRealmForLogin("qoder") 配对：realmLocked() 在「realm=="qoder" 或 qoder 段
// 非空」任一成立时即判 qoder，两个写口都要调才不会出现"有凭证却被判成 cn"的静默失效。
func (a *Auth) SetQoderRaw(raw []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(raw) == 0 {
		a.qoder = nil
		return
	}
	a.qoder = json.RawMessage(append([]byte(nil), raw...))
}

// MinimaxRaw 返回 minimax 凭据段原始 JSON（无段/空 → nil）。
// 供 server 侧解析成 minimax.Credential。
//
// 与 QoderRaw/TraeRaw 同模式：auth 只负责"原样存取"，字段语义由 minimax 包自解析。
func (a *Auth) MinimaxRaw() json.RawMessage {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.minimax
}

// SetMinimaxRaw 写入 minimax 凭据段（原样保存，落盘进 auth 文件顶层 "minimax" 键）。
// 传空切片 = 清除该段。
//
// 与 SetRealmForLogin("minimax") 配对：realmLocked() 在「realm=="minimax" 或
// minimax 段非空」任一成立时即判 minimax，两个写口都要调才不会出现
// "有凭证却被判成 cn"的静默失效。
func (a *Auth) SetMinimaxRaw(raw []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(raw) == 0 {
		a.minimax = nil
		return
	}
	a.minimax = json.RawMessage(append([]byte(nil), raw...))
}

// MonkeycodeRaw返回 monkeycode凭据段原始 JSON（无段/空 → nil）。
func (a *Auth) MonkeycodeRaw() json.RawMessage {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.monkeycode
}

// OpenAICompatRaw读取 openai-compat续期附加字段段（3.75）。
func (a *Auth) OpenAICompatRaw() json.RawMessage {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.openaicompat
}

// SetOpenAICompatRaw写入 openai-compat续期附加字段段（3.75）。
//
// extra为 nil/空 map时清空该段（避免残留旧值被当成「仍然有效」）。
func (a *Auth) SetOpenAICompatRaw(extra map[string]string) {
	var raw json.RawMessage
	if len(extra) >0 {
		if b, err := json.Marshal(map[string]any{"extra": extra}); err == nil {
			raw = json.RawMessage(b)
		}
		//序列化失败（map里有不可序列化的值）——但这里值都是 string，
		//实际不会失败；真失败了就落空段，由 SetOpenAICompatRaw的调用方
		//从「续期仍缺字段」这个可观测现象发现，不会静默假成功。
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(raw) ==0 {
		a.openaicompat = nil
		return
	}
	a.openaicompat = raw
}

// XiaohuanxiongRaw 读取小浣熊凭据段（3.77）。
func (a *Auth) XiaohuanxiongRaw() json.RawMessage {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.xiaohuanxiong
}

// SetXiaohuanxiongRaw 写入小浣熊凭据段（3.77）。传空切片 = 清除该段。
func (a *Auth) SetXiaohuanxiongRaw(raw []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(raw) == 0 {
		a.xiaohuanxiong = nil
		return
	}
	a.xiaohuanxiong = json.RawMessage(append([]byte(nil), raw...))
}

// LobsteraiRaw 读取 LobsterAI 凭据段（3.77）。
func (a *Auth) LobsteraiRaw() json.RawMessage {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lobsterai
}

// SetLobsteraiRaw 写入 LobsterAI 凭据段（3.77）。传空切片 = 清除该段。
func (a *Auth) SetLobsteraiRaw(raw []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(raw) == 0 {
		a.lobsterai = nil
		return
	}
	a.lobsterai = json.RawMessage(append([]byte(nil), raw...))
}

// SetMonkeycodeRaw写入 monkeycode凭据段（落盘进 auth文件顶层 "monkeycode"键）。
// 传空切片 =清除该段。与 SetRealmForLogin("monkeycode")成对使用。
func (a *Auth) SetMonkeycodeRaw(raw []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(raw) == 0 {
		a.monkeycode = nil
		return
	}
	a.monkeycode = json.RawMessage(append([]byte(nil), raw...))
}

// SetCodeartsRaw 写入 codearts 凭据段（原样保存，落盘时进 auth 文件顶层 "codearts" 键）。
//
// 与 SetRealmForLogin 配对使用：codearts 账号的身份**同时**依赖凭证段与 realm 标识，
// realmLocked() 在任何其一存在时即判 codearts（见其注释）。传空切片 = 清除该段。
func (a *Auth) SetCodeartsRaw(raw []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(raw) == 0 {
		a.codearts = nil
		return
	}
	a.codearts = json.RawMessage(append([]byte(nil), raw...))
}

// isGlobalDomain 判定 domain 是否指向国际版网关家族。
//
// 国际版有**两个品牌域名**（缺一不可，2026-09 第三方逆向证据）：
//   - workbuddy.ai —— 桌面端登录（WorkBuddy App）
//   - codebuddy.ai —— CodeBuddy CLI 登录
//
// 两者都是国际版，凭据互不通用。历史缺陷：只认 workbuddy.ai，导致
// domain=codebuddy.ai 的账号被判成 cn —— 连带
//
//	① 模型列表只出 cn: 前缀（global 名单需要池里有 global 账号才探测）
//	② 余额走 CN 的 /v2/billing/... 路径打到 CN 网关 → 500
//
// 即「国际版用不了」与「国际版读不了余额」同源。
//
// 只认 .ai 后缀：codebuddy.cn / copilot.tencent.com 是**国内版**域名，绝不可混入
// （若只看 "codebuddy" 会把国内版账号误判成国际版，反向灾难）。
// 接受裸域与任意子域（www.codebuddy.ai 等）。
func isGlobalDomain(d string) bool {
	d = strings.ToLower(strings.TrimSpace(d))
	if d == "" {
		return false
	}
	for _, family := range []string{"workbuddy.ai", "codebuddy.ai"} {
		if d == family || strings.HasSuffix(d, "."+family) {
			return true
		}
	}
	return false
}

// NeedsRefresh 报告 token 是否将在 within 内过期（或已过期/无 expiry）。
func (a *Auth) NeedsRefresh(within time.Duration) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ExpiresAt <= 0 {
		return true
	}
	return time.Now().Add(within).Unix() >= a.ExpiresAt
}

// Parse 兼容两种磁盘形态：
//
//	嵌套形 {"auth":{...},"account":{...}}  （插件 OAuth 输出）
//	扁平形 {"accessToken":...,"uid":...}   （手写/旧版）
func Parse(raw []byte) (*Auth, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("empty auth storage")
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, fmt.Errorf("storage_parse_error: %w", err)
	}
	var a Auth
	if _, nested := probe["auth"]; nested {
		var n struct {
			Auth struct {
				AccessToken  string `json:"accessToken"`
				RefreshToken string `json:"refreshToken"`
				ExpiresAt    int64  `json:"expiresAt"`
				Domain       string `json:"domain"`
				Realm        string `json:"realm"`
			} `json:"auth"`
			Account struct {
				UID          string `json:"uid"`
				EnterpriseID string `json:"enterpriseId"`
				Nickname     string `json:"nickname"`
			} `json:"account"`
			// DeviceToken 顶层 device_token（嵌套形与扁平形共用）。
			// 放在 auth 段之外，手写时无需嵌进 auth 对象，降低配置门槛。
			DeviceToken string `json:"device_token"`
			// Codearts 华为 CodeArts 凭据段（Realm()=="codearts" 的账号）。
			Codearts json.RawMessage `json:"codearts"`
			// Trae 字节 Trae 凭据段（Realm()=="trae" 的账号）。
			// ★ 2.31 补：早期 Parse 只认 codearts，trae 段被**静默丢弃** ——
			// 登录落盘的文件重启/热加载后 TraeRaw() 返回 nil，聊天必然 ErrSessionDead，
			// 表现为"登录成功但一用就说未登录"。与 codearts 同族的落盘读取缺口。
			Trae json.RawMessage `json:"trae"`
			// Qoder 阿里 Qoder 凭据段（Realm()=="qoder" 的账号）。
			Qoder json.RawMessage `json:"qoder"`
			// Minimax MiniMax Code凭据段（Realm()=="minimax"的账号）。
			Minimax json.RawMessage `json:"minimax"`
			// Monkeycode MonkeyCode凭据段（Realm()=="monkeycode"的账号）。
			Monkeycode json.RawMessage `json:"monkeycode"`
			// OpenAICompat openai-compat续期附加字段段（3.75）。
			OpenAICompat json.RawMessage `json:"openaicompat"`
			// Xiaohuanxiong 小浣熊凭据段（3.77）。
			Xiaohuanxiong json.RawMessage `json:"xiaohuanxiong"`
			// Lobsterai LobsterAI 凭据段（3.77）。
			Lobsterai json.RawMessage `json:"lobsterai"`
		}
		if err := json.Unmarshal(raw, &n); err != nil {
			return nil, fmt.Errorf("storage_parse_error: %w", err)
		}
		a = Auth{
			AccessToken:  n.Auth.AccessToken,
			RefreshToken: n.Auth.RefreshToken,
			ExpiresAt:    n.Auth.ExpiresAt,
			Domain:       n.Auth.Domain,
			realm:        n.Auth.Realm,
			UID:          n.Account.UID,
			EnterpriseID: n.Account.EnterpriseID,
			Nickname:     n.Account.Nickname,
			DeviceToken:  n.DeviceToken,
			codearts:     n.Codearts,
			trae:         n.Trae,
			qoder:        n.Qoder,
			minimax: n.Minimax,
			monkeycode: n.Monkeycode,
			openaicompat: n.OpenAICompat,
			xiaohuanxiong: n.Xiaohuanxiong,
			lobsterai:     n.Lobsterai,
		}
	} else {
		var f struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
			ExpiresAt    int64  `json:"expiresAt"`
			Domain       string `json:"domain"`
			Realm        string `json:"realm"`
			UID          string `json:"uid"`
			EnterpriseID string `json:"enterpriseId"`
			Nickname     string `json:"nickname"`
			DeviceToken  string `json:"device_token"`
			// Codearts 华为 CodeArts 凭据段（扁平形手写导入）。
			Codearts json.RawMessage `json:"codearts"`
			// Trae 字节 Trae 凭据段（扁平形手写导入）。
			Trae json.RawMessage `json:"trae"`
			// Qoder 阿里 Qoder 凭据段（扁平形手写导入）。
			Qoder json.RawMessage `json:"qoder"`
			// Minimax MiniMax Code凭据段（扁平形手写导入）。
			Minimax json.RawMessage `json:"minimax"`
			// Monkeycode MonkeyCode凭据段（扁平形手写导入）。
			Monkeycode json.RawMessage `json:"monkeycode"`
			// OpenAICompat openai-compat续期附加字段段（扁平形手写导入，3.75）。
			OpenAICompat json.RawMessage `json:"openaicompat"`
			// Xiaohuanxiong 小浣熊凭据段（扁平形手写导入，3.77）。
			Xiaohuanxiong json.RawMessage `json:"xiaohuanxiong"`
			// Lobsterai LobsterAI 凭据段（扁平形手写导入，3.77）。
			Lobsterai json.RawMessage `json:"lobsterai"`
		}
		if err := json.Unmarshal(raw, &f); err != nil {
			return nil, fmt.Errorf("storage_parse_error: %w", err)
		}
		a = Auth{
			AccessToken:  f.AccessToken,
			RefreshToken: f.RefreshToken,
			ExpiresAt:    f.ExpiresAt,
			Domain:       f.Domain,
			realm:        f.Realm,
			UID:          f.UID,
			EnterpriseID: f.EnterpriseID,
			Nickname:     f.Nickname,
			DeviceToken:  f.DeviceToken,
			codearts:     f.Codearts,
			trae:         f.Trae,
			qoder:        f.Qoder,
minimax: f.Minimax,
			monkeycode: f.Monkeycode,
			openaicompat:  f.OpenAICompat,
			xiaohuanxiong: f.Xiaohuanxiong,
			lobsterai:     f.Lobsterai,
		}
	}
	if strings.TrimSpace(a.AccessToken) == "" && !a.hasNonTokenCredential() {
		return nil, fmt.Errorf("parse_error: missing accessToken")
	}
	return &a, nil
}

// hasUsableCodearts 报告本账号是否带一个可用的 codearts 凭据段。
//
// codearts 域不使用 accessToken 语义：它的鉴权材料是 codearts 段里的
// AK/SK（长期凭证）或 AK/SK/ST（临时凭证），根本不需要 accessToken。
// 因此对这些账号豁免 accessToken 非空校验——否则会被强迫填一个永远用不到的
// 假 accessToken，而产品代码落盘时并不会写这个字段，形成「写不进也读不出」死锁。
//
// 判据要求 AK/SK 齐备（与 codearts.Credential.Usable 同一标准，此处内联以免包循环）：
// 只有真正能发起签名请求的 codearts 段才构成豁免理由；残缺段仍按普通账号拒绝，
// 避免把配置错误的空壳当成有效账号静默放进账号池。
func (a *Auth) hasUsableCodearts() bool {
	if len(a.codearts) == 0 {
		return false
	}
	var c struct {
		AccessKeyID     string `json:"access_key_id"`
		SecretAccessKey string `json:"secret_access_key"`
	}
	if err := json.Unmarshal(a.codearts, &c); err != nil {
		return false
	}
	return strings.TrimSpace(c.AccessKeyID) != "" && strings.TrimSpace(c.SecretAccessKey) != ""
}

// hasUsableQoder 报告本账号是否带一个可用的 qoder 凭据段。
//
// ★ 为什么必须豁免 accessToken 校验（2.41，与 codearts 同型）：
// Qoder 的 token 存在 **qoder 段里**（access_token），顶层 auth.accessToken 恒为空
// —— 与 cn/global 的"顶层 token"语义不同。若不豁免，Parse 会在
// `missing accessToken` 处**拒收**登录刚写下的文件、SaveAtomic 也会拒绝写回，
// 形成「登录成功 → 落盘被拒/重启读不出」的死锁（codearts 当初踩的正是这个坑）。
//
// 判据要求 access_token 非空（段存在但空壳不算数），避免把配置错误的空账号放进池。
func (a *Auth) hasUsableQoder() bool {
	if len(a.qoder) == 0 {
		return false
	}
	var c struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(a.qoder, &c); err != nil {
		return false
	}
	return strings.TrimSpace(c.AccessToken) != ""
}

// hasUsableMinimax 报告本账号是否带一个可用的 minimax 凭据段。
//
// 与 hasUsableQoder 完全同型：MiniMax 的 token 存在 **minimax 段里**
// （access_token），顶层 auth.accessToken 恒为空。不豁免就会
// 「登录成功 → 落盘被拒 / 重启读不出」。
//
// 判据要求 access_token 与 refresh_token **都非空**：只有 access 没有 refresh 的
// 凭证 12 小时后必然失效且无法自愈（refresh_token 是唯一的续期材料），
// 与 minimax.ParseCredential 的口径一致——那种半残凭证不如在导入时拒收。
func (a *Auth) hasUsableMinimax() bool {
	if len(a.minimax) == 0 {
		return false
	}
	var c struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(a.minimax, &c); err != nil {
		return false
	}
	return strings.TrimSpace(c.AccessToken) != "" && strings.TrimSpace(c.RefreshToken) != ""
}

// hasUsableMonkeycode报告本账号是否带可用的 monkeycode凭据段。
//
// 判据只看 cookie非空：本域认证是浏览器 Cookie，email/password是可选的
// "自动续期"材料（没有也能用，只是 Cookie到期后要人工重贴）。
func (a *Auth) hasUsableMonkeycode() bool {
	if len(a.monkeycode) == 0 {
		return false
	}
	var c struct {
		Cookie string `json:"cookie"`
	}
	if err := json.Unmarshal(a.monkeycode, &c); err != nil {
		return false
	}
	return strings.TrimSpace(c.Cookie) != ""
}

// hasNonTokenCredential报告"本账号的鉴权材料不在顶层 accessToken里"。
//
// 现有两类：codearts（AK/SK 段）与 qoder（段内 access_token）。两者都必须豁免
// 顶层 accessToken 的非空校验，否则登录产物会被自己的校验拒收。
func (a *Auth) hasNonTokenCredential() bool {
	return a.hasUsableCodearts() || a.hasUsableQoder() || a.hasUsableMinimax() ||
		a.hasUsableMonkeycode() || a.hasUsableXiaohuanxiong() || a.hasUsableLobsterai()
}

// hasUsableXiaohuanxiong 小浣熊段是否有可用凭据（3.77）。
//
// 判据：access_token 非空。refresh_token 不是必需的 —— 用户可能只贴了一个
// 长期有效的 token（虽然实测它会过期），此时仍应允许入池，到期再如实报错。
//
// ★必须与 SaveAtomic 的空 accessToken 拦截面配合：没有这条，一个只有凭据段
// 没有顶层 token 的账号会被 SaveAtomic 拒写（同 codearts/qoder 的历史形态）。
func (a *Auth) hasUsableXiaohuanxiong() bool {
	if len(a.xiaohuanxiong) == 0 {
		return false
	}
	var c struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(a.xiaohuanxiong, &c); err != nil {
		return false
	}
	return strings.TrimSpace(c.AccessToken) != ""
}

// hasUsableLobsterai LobsterAI 段是否有可用凭据（3.77）。
//
// 判据：access_token 非空。
func (a *Auth) hasUsableLobsterai() bool {
	if len(a.lobsterai) == 0 {
		return false
	}
	var c struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(a.lobsterai, &c); err != nil {
		return false
	}
	return strings.TrimSpace(c.AccessToken) != ""
}

// SaveAtomic 以嵌套形原子写回 FilePath（tmp + rename），保持嵌套形（插件可读）格式。
// 全程持 a.mu：防止与 RefreshToken 修改 token 字段并发，杜绝写回半更新。
// 防御：accessToken 为空时拒绝写回，避免误用空凭证覆盖有效文件。
// 例外：带可用 codearts 段的账号豁免该校验（codearts 域本就不用 accessToken）。
func (a *Auth) SaveAtomic() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if strings.TrimSpace(a.AccessToken) == "" && !a.hasNonTokenCredential() {
		return fmt.Errorf("save refused: empty accessToken (uid=%s)", a.UID)
	}
	if a.FilePath == "" {
		return fmt.Errorf("no FilePath set")
	}
	doc := map[string]any{
		"auth": map[string]any{
			"accessToken":  a.AccessToken,
			"refreshToken": a.RefreshToken,
			"expiresAt":    a.ExpiresAt,
			"domain":       a.Domain,
			"realm":        a.realm,
		},
		"account": map[string]any{
			"uid":          a.UID,
			"enterpriseId": a.EnterpriseID,
			"nickname":     a.Nickname,
		},
	}
	// DeviceToken 非空才写回顶层 device_token：避免在无该字段的旧文件里引入空键
	// （保持与插件 OAuth 输出形状一致，插件读取忽略未知键）。
	if a.DeviceToken != "" {
		doc["device_token"] = a.DeviceToken
	}
	// codearts 凭据段非空才写回：同 DeviceToken 的空键防护（realm=codearts 的账号必需）。
	if len(a.codearts) > 0 {
		doc["codearts"] = a.codearts
	}
	// trae 凭据段非空才写回：同 codearts 的空键防护。
	//
	// ★ 2.31 补（真缺陷）：早期 SaveAtomic 不写 trae 段，于是 saveTraeCredential
	// 设的 trae 段在落盘时被丢弃 —— 文件里只剩 auth/account（外加 AccessToken），
	// 重启后 Parse 读不到段、realmLocked 也不认，Trae 账号彻底失效。
	// 与 codearts 的"凭据段必须成对落盘"是同一条不变量。
	if len(a.trae) > 0 {
		doc["trae"] = a.trae
	}
	// qoder 凭据段非空才写回：同 codearts/trae 的空键防护。
	//
	// ★ 这条是 qoder 可用性的**硬前提**：Qoder 的 token 在段里，不写段 = 落盘只有
	// 空的 auth/account，重启后 Parse 直接判 missing accessToken 拒收（同 codearts
	// 曾经的"写不进也读不出"死锁）。
	if len(a.qoder) > 0 {
		doc["qoder"] = a.qoder
	}
	// minimax 凭据段非空才写回：同 qoder 的空键防护。
	//
	// ★ 这是 MiniMax 域可用性的硬前提：token 全在段里，不写段 = 重启后只剩空的
	// auth/account，Parse 判 missing accessToken 拒收（同 codearts/qoder 的死锁形态）。
	if len(a.minimax) > 0 {
		doc["minimax"] = a.minimax
	}
	//monkeycode凭据段非空才写回：同 qoder/minimax的空键防护。
	//
	//★这是本域可用性的硬前提：Cookie全在段里，不写段 =重启后只剩空的 auth/account，
	//Parse判 missing accessToken拒收（同 codearts/qoder的死锁形态）。
if len(a.monkeycode) >0 {
		doc["monkeycode"] = a.monkeycode
	}
	// openaicompat续期附加字段段非空才写回（3.75）：同上面的空键防护。
	//
	//不写回 =重启后 extra字段丢失 → refresh缺字段 →续期失败 →只能重登。
	//与 codearts/qoder/minimax/monkeycode的「段必须成对落盘」同一条不变量。
	if len(a.openaicompat) > 0 {
		doc["openaicompat"] = a.openaicompat
	}
	// xiaohuanxiong / lobsterai 凭据段非空才写回（3.77）：同上面的空键防护。
	//
	// 不写回 = 重启后凭据段丢失 → 对话/续期必然失败，表现为「登录成功但一用
	// 就说未登录」——与 trae 段当年的落盘缺口是同一形态（2.31 事故）。
	if len(a.xiaohuanxiong) > 0 {
		doc["xiaohuanxiong"] = a.xiaohuanxiong
	}
	if len(a.lobsterai) > 0 {
		doc["lobsterai"] = a.lobsterai
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	tmp := a.FilePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, a.FilePath)
}

// AuthFileGlob auth 文件的统一 glob 模式（宽侧：workbuddy*.json）。
// 网关 LoadDir 与 cmd 运维工具（signin/credit/trial）共用此单一来源——
// 此前 cmd 侧私用 workbuddy-*.json 窄模式，不带连字符的文件（如
// workbuddy_new.json）被网关加载却被运维工具跳过，排障口径对不上
// （审查发现 10）。
const AuthFileGlob = "workbuddy*.json"

// LoadAuthFiles 返回 dir 下按 AuthFileGlob 匹配的 auth 文件清单（已排序）。
// 供 cmd 运维工具复用：只列文件、不解析不迁移（LoadDir 才做 backfill 等副作用），
// 保持 signin/credit/trial 原有的「逐文件 Parse、损坏即跳过/报行错」流程不变。
func LoadAuthFiles(dir string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(dir, AuthFileGlob))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

// LoadDir 扫描并解析 dir 下 workbuddy*.json；解析失败的文件静默跳过（启动日志由调用方统计）。
// 顺带做 realm 标识存量迁移：对空 realm 的 auth 自动 backfill（原始 domain 推断）并 SaveAtomic
// 落盘，一次性把旧文件补上 realm 键。单个文件写失败不阻断启动（log WARN 继续），
// 避免历史 auth 目录个别文件不可写时整个服务起不来。
func LoadDir(dir string) ([]*Auth, error) {
	files, err := LoadAuthFiles(dir)
	if err != nil {
		return nil, err
	}
	// seenUID 重复 UID 检测：同 UID 出现在多个文件时（双 realm 同名 UID 概率近零）
	// 打 WARN 告警含两文件路径，由「后载入者胜出」保持现状行为（不改变加载结果）。
	seenUID := make(map[string]string, len(files))
	var out []*Auth
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		a, err := Parse(raw)
		if err != nil {
			continue
		}
		a.FilePath = f
		if prev, ok := seenUID[a.UID]; ok {
			log.Printf("WARN: uid %s duplicated across %s and %s — 后者覆盖（不同 realm 同名 UID？）",
				logfmt.Label(a.UID, a.Nickname), prev, f)
		}
		seenUID[a.UID] = f
		// ① realm 未落盘（旧文件）：按 domain 推断并写回。
		if a.RealmStored() == "" {
			if changed, r := a.BackfillRealm(); changed {
				if err := a.SaveAtomic(); err != nil {
					log.Printf("WARN: auth %s realm backfill save: %v", logfmt.Label(a.UID, a.Nickname), err)
				} else if r == "global" {
					log.Printf("auth %s 存量迁移: 补 realm=global（domain=%s）", logfmt.Label(a.UID, a.Nickname), a.Domain)
				}
			}
		}
		// ② 已污染标识的修复：domain 属国际版家族、却落盘成 cn。
		//
		// 必要性：isGlobalDomain 早期只认 workbuddy.ai，domain=codebuddy.ai 的
		// 国际版账号被 BackfillRealm 写成 realm="cn" 并持久化；而 BackfillRealm
		// 只在 realm **为空**时才补，一旦落盘为 cn 就再也不会 self-heal ——
		// 用户无论重启多少次、重装多少次，该账号永远走 CN 上游、永远读不到国际版模型。
		// domain 是刷新时由上游下发的事实值，比可能已被污染的 realm 更可信：
		// 两者冲突时以 domain 为准纠正。
		if a.RepairGlobalRealm() {
			if err := a.SaveAtomic(); err != nil {
				log.Printf("WARN: auth %s realm repair save: %v", logfmt.Label(a.UID, a.Nickname), err)
			} else {
				log.Printf("auth %s存量修复: realm cn→global（domain=%s，原判因漏识 codebuddy.ai）",
					logfmt.Label(a.UID, a.Nickname), a.Domain)
			}
		}
		//③ minimax凭据段存在、但 realm被推断写错（3.40事故）：纠正并落盘。
		//
		//判据与②不同：这里**不看 domain**，只看凭据段——有 minimax段就一定是
		// minimax账号（没有它根本发不出本域请求），不存在"用户显式意图"的歧义。
		//这条不修的话，被污染的 realm=cn会永久胜出，用户看到的是「签到完号消失了」。
		if prev := a.RealmStored(); a.RepairMinimaxRealm() {
			if err := a.SaveAtomic(); err != nil {
				log.Printf("WARN: auth %s minimax realm repair save: %v", logfmt.Label(a.UID, a.Nickname), err)
			} else {
				log.Printf("auth %s存量修复: realm %s→minimax（含 minimax凭据段）",
					logfmt.Label(a.UID, a.Nickname), prev)
			}
		}

		//④ monkeycode同理，但判据是凭据里的 **base**（站点事实值），不是“有没有段”：
		// 同一个平台的两个站（.com / .net）模型清单与额度政策都不同，站错域不会报错，
		// 只会选错号（国际站的号被当国内号用）；而 `monkeycode-intl:` 前缀的模型会
		// 因为该域一个号都没有而恒定 503“无可用账户”。
		if prev := a.RealmStored(); a.RepairMonkeycodeRealm() {
			if err := a.SaveAtomic(); err != nil {
				log.Printf("WARN: auth %s monkeycode realm repair save: %v", logfmt.Label(a.UID, a.Nickname), err)
			} else {
				log.Printf("auth %s存量修复: realm %s→%s（按 monkeycode 凭据 base）",
					logfmt.Label(a.UID, a.Nickname), prev, a.RealmStored())
			}
		}

		//⑤ qoder 同理（3.45 拆成 qoder / qoder-intl）：判据是凭据里的站点，
		// 不是 realm 字符串 —— 国内站 domain=qoder.com.cn 会被推断成 cn。
		if prev := a.RealmStored(); a.RepairQoderRealm() {
			if err := a.SaveAtomic(); err != nil {
				log.Printf("WARN: auth %s qoder realm repair save: %v", logfmt.Label(a.UID, a.Nickname), err)
			} else {
				log.Printf("auth %s存量修复: realm %s→%s（按 qoder 凭据站点）",
					logfmt.Label(a.UID, a.Nickname), prev, a.RealmStored())
			}
		}
		out = append(out, a)
	}
	return out, nil
}
