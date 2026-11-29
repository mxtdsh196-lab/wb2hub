// quota_realm.go各域的「限流维度」契约（3.28）。
//
// ──为什么必须有这个文件 ──────────────────────────────────────────
//
// 3.21~3.27一直假设「所有域都是模型级额度耗罄」，于是：
// ·只在 IsModelRateLimit（业务码6004）时才记账 →其他域的429一条都没进账本；
// ·面板对每个域都显示「已用/上限」→对账号级限流的域是**错的维度**。
//
// 用户提供的资料把三者的区别讲清了，而且和代码现状吻合（qoder/trae
// 只有 ErrPlanLimit，没有任何限流账本入口）：
//
//	域			限流维度		能否换模型绕过	恢复方式
//	cn/global	模型级（6004）	能				上游给 reset_at
//	codearts	模型级（官方）	能				5h/7d滑动窗口，整点陆续释放
//	qoder		账号级（QPS/RPM）**不能**			换账号才有效，Retry-After为秒数
//	trae		混合，看报错		视来源而定		配额型按日/月重置，上游型1~2分钟
//
// 所以额度账本必须按域决定「记什么维度」：账号级限流的域记到账号上，
// 不能记到 (账号,模型)上假装是额度。
package pool

// QuotaDimension限流的计量维度。
type QuotaDimension int

const (
	// DimModel模型级：额度按 (账号,模型)独立计算，换模型可绕过。
	DimModel QuotaDimension = iota
	// DimAccount账号级：限的是这个账号的请求频率/并发，换模型**没用**，换账号才行。
	DimAccount
	// DimUnknown未知：没证据前不猜，按模型级兜底（宁可多给一条曲线）。
	DimUnknown
)

// String便于日志与面板透出。
func (d QuotaDimension) String() string {
	switch d {
	case DimModel:
		return "model"
	case DimAccount:
		return "account"
	default:
		return "unknown"
	}
}

// quotaDimByRealm各域已知的限流维度。
//
// ──依据（用户提供的实测资料 +代码现状）────────────────────────
//
// cn / global：上游429原文明确「switch to the other models」→模型级。
// codearts：官方文档「滑动窗口配额是针对每个模型独立计算的，当前模型
// 被限流时可立即切换另一个可用模型」→模型级，且是5h+7d双窗口。
// qoder：QPS/RPM/并发会话三重账号级限流，社区实践「换账号而非换模型」
// →账号级。这也解释了为什么它没有6004那种「到期重置」文案。
// trae：混合。Free有月度/日配额（账号级），但用第三方模型时上游RPM
// 会透传（模型级）。没有可靠报错时按 unknown处理。
var quotaDimByRealm = map[string]QuotaDimension{
	"cn":         DimModel,
	"global":     DimModel,
	"codearts":   DimModel,
	"qoder":      DimAccount,
	"qoder-intl": DimAccount,
	// monkeycode（3.45）：上游一次只能跑一个任务（10811），额度按账号算，
	// 换模型绕不过 —— 账号级。
	"monkeycode":      DimAccount,
	"monkeycode-intl": DimAccount,
	"trae":            DimUnknown,
	// minimax（3.40）：免费号的额度是**每天签到发的积分**，按账号刷新，
	//与"换模型能不能绕过"无关——所以是账号级。实测额度耗尽时上游回
	//`50110:insufficient balance`（HTTP仍200，在流内），不是模型级429。
	"minimax": DimAccount,
}

// DimensionForRealm查某域的限流维度（未知域返回 DimUnknown）。
//
// 调用方据此决定：要不要把这次限流记进 (账号,模型)账本。
// 账号级限流的域记进去会污染「额度」语义 ——用户会以为换个模型就好了。
func DimensionForRealm(realm string) QuotaDimension {
	if d, ok := quotaDimByRealm[realm]; ok {
		return d
	}
	return DimUnknown
}

// BypassableByModelSwitch该域撞限流后，换模型是否可能绕过。
//
// 面板用它决定文案：能绕过就提示「换模型」，不能就提示「换账号/等冷却」。
// unknown一律按「不确定」返回 false ——不承诺一个没验证过的解法。
func BypassableByModelSwitch(realm string) bool {
	return DimensionForRealm(realm) == DimModel
}

// WindowStyle该域额度窗口的形状。
//
//	cn/global	滚动窗口，上游在429里给 reset_at（权威时刻）
//	codearts	5小时 +7天双滑动窗口，整点/次日释放，**不是**一次性重置
//	qoder		按天刷新额度，但频率限制是逐次给 Retry-After（秒）
//	trae		按日/月重置（配额型）
type WindowStyle int

const (
	// WinRolling上游给 reset_at的滚动窗口（cn/global）。
	WinRolling WindowStyle = iota
	// WinSliding双滑动窗口（codearts：5h +7d），释放是渐进的。
	WinSliding
	// WinDaily按自然日/月重置（qoder/trae配额）。
	WinDaily
)

// WindowStyleForRealm返回该域的窗口形状。
//
// 注意 codearts是 WinSliding：它的「恢复」不是等到某个时刻一次性放开，
// 而是每个整点释放最早一小时的用量、次日00:00释放最早一天的用量。
// 面板若按「一次性重置」画倒计时，会让人以为到点就能满血 ——那是错的。
func WindowStyleForRealm(realm string) WindowStyle {
	switch realm {
	case "cn", "global":
		return WinRolling
	case "codearts":
		return WinSliding
	default:
		return WinDaily
	}
}

// ──各域的额度口径（3.28补）─────────────────────────────────────
//
// ★为什么不能用同一个分母：五个域的**计量单位根本不一样**。
//
//	域			计量单位			免费额度			依据
//	cn/global	token				200M/账号			实测（5号合计900M撞限额）
//	codearts	token				500万 Tokens/月	华为云官方定价页（体验版）
//	qoder		**每日次数**		50生成+30问答/天	阿里云官方回复：调 dfmodel提示
//													「今日对话次数已达上限」
//	trae		**请求次数**		10快速+50慢速/月	Trae官方说明
//
// qoder尤其要注意：它的 Lite档 **Credit消耗0×（免费）**，限制的是「今日
// 对话次数」，按天重置。所以它的 usage里只有 token、**没有 credits字段**
// （代码里 qoder.Usage结构可证）。我们拿到的 token数是真实消耗，但**跟它的
// 限制没有换算关系** ——给它配任何 token分母，算出的百分比都是假的。
const (
	// CodeArtsFreeMonthlyTokens codearts体验版（免费）的月度 token额度。
	//
	//依据：华为云「码道CodeArts代码智能体」定价页，会话模型用量一栏：
	//	体验版免费 →500万 Tokens/月
	//	基础版 $20 →4000万 Tokens/月
	//	专业版 $60 →1.5亿 Tokens/月
	//我们用的是体验版，取5_000_000。
	CodeArtsFreeMonthlyTokens = 5_000_000
)

// QuotaUnit额度的计量单位。
type QuotaUnit int

const (
	// UnitToken按 token计量（cn/global/codearts）。
	UnitToken QuotaUnit = iota
	// UnitRequest按请求次数计量（trae的快速/慢速请求）。
	UnitRequest
	// UnitNone无可用分母（qoder的每日次数限制拿不到剩余值）。
	//
	//★为什么是 UnitNone而不是「也按token算」：qoder免费档 Credit消耗是0，
	//它限制的是「今日对话次数」，而且这个次数不体现在 usage里。硬套 token
	//分母会算出「3.5M/200M=1.75%」这种看着精确、其实毫无意义的数。
	//宁可说「没有分母」，也不给假百分比 ——这是本文件一贯的纪律。
	UnitNone
	// UnitCredit按上游积分（credits）计量。
	//
	//★3.34新增：trae原本被归到 UnitRequest（"请求次数"），但实测发现
	//它的积分是**能真实读到的** —— trae.QueryEntUsage 走 /ent_usage 端点
	//能拿到 credits_limit - credits_amount = 剩余积分，实测三个号分别是
	//1899 /3300 /0，且 /status 的 credits 字段已经在透出它。
	//把它当成"没有分母"是错的：这会让额度条永远空白，而它本来能显示真实积分。
	//
	//注意与 qoder的区别：qoder上游**不给**积分余额（qoder.Usage 只有 token，
	//无 credits字段），所以 qoder仍是 UnitNone。trae给，所以是 UnitCredit。
	UnitCredit
)

// String便于日志与面板透出。
func (u QuotaUnit) String() string {
	switch u {
	case UnitToken:
		return "token"
	case UnitRequest:
		return "request"
	case UnitCredit:
		return "credit"
	default:
		return "none"
	}
}

// quotaUnitByRealm各域额度用什么单位衡量。
var quotaUnitByRealm = map[string]QuotaUnit{
	"cn":       UnitToken,
	"global":   UnitToken,
	"codearts": UnitToken,
	//★3.34：trae从 UnitRequest改为 UnitCredit。
	//实测 trae.QueryEntUsage 能拿到真实剩余积分（1899/3300/0），
	//所以它有分母、能画百分比。原来标成 UnitRequest导致
	//DefaultLimitForRealm 返回0 →额度条永远空白，把"能显示的真实数据"丢了。
	"trae":            UnitCredit,
	"qoder":           UnitNone,
	"qoder-intl":      UnitNone,
	"monkeycode":      UnitNone,
	"monkeycode-intl": UnitNone,
	// minimax（3.40）：它的"积分"是上游自有量纲（每天签到400，30天有效），
	//**不是** WorkBuddy的 credit，也没有换算依据 →不能当 UnitCredit画百分比
	//（那会得出一个看着可比、实际没有换算依据的数字）。与 qoder同标 UnitNone。
	"minimax": UnitNone,
}

// UnitForRealm查某域额度的计量单位（未知域按 token兜底）。
func UnitForRealm(realm string) QuotaUnit {
	if u, ok := quotaUnitByRealm[realm]; ok {
		return u
	}
	return UnitToken
}

// DefaultLimitForRealm该域「单账号额度」的缺省值（0 =没有可用分母）。
//
// 为什么要按域给而不是全局一个常量：旧版所有域共用200M，导致
// qoder的「已用3.5M /额度200M」这种数字 ——分子分母来自两个不同的域，
// 百分比毫无意义（用户实测发现并质疑）。
func DefaultLimitForRealm(realm string) int64 {
	switch realm {
	case "cn", "global":
		return QuotaDefaultPerAccount //200M（实测）
	case "codearts":
		return CodeArtsFreeMonthlyTokens //5M（华为云官方）
	default:
		//qoder / trae：没有可用的 token分母。
		return 0
	}
}

// ──qoder模型级计费：credit_rate=0是免费档（3.28补）───────────────
//
// ★这是从上游 `/v1/models`直接读出来的，比任何公开文档都权威：
// qoder每个模型都带一个 credit_rate（上游字段叫 price_factor），
// 它就是这个模型的 credit消耗系数。
//
// 实测（2026-10-26，14个 qoder模型）：
//
//	credit_rate=0	dfmodel (DeepSeek-Flash)、qfmodel (Qwen3.8-Flash)	← **免费**
//	credit_rate=0.1	gfmodel (GLM-5.3-Flash)、mmodel (MiniMax-M3.1-Flash)
//	credit_rate=0.3	efficient
//	credit_rate=0.5	auto、qmodel_38max (Qwen3.8-Max)、dmodel (DeepSeek-V4-Pro)
//	credit_rate=0.8	kmodel (Kimi-K2.8)、gmodel (GLM-5.3)
//	credit_rate=1	kmodel_latest (Kimi-K3.1-Pro)
//	credit_rate=2	ultimate
//	credit_rate=4	cmodel (Cantus)
//	credit_rate=8	smodel (Sonus)	←最贵
//
// ──两种性质完全不同，面板必须分开 ──────────────────────────────
//
//	credit_rate=0（免费档）：不扣 credits，限制是**「今日对话次数」**，
//	 按天重置。我们的 usage里只有 token、没有 credits字段 ——因为确实不扣。
//	 所以它**没有 token分母**，只能显示已用量。
//
//	credit_rate>0（计费档）：按 credit扣。但我们仍然拿不到「额度上限」
//	（上游不公布每档多少 credits），而且它的消耗单位是 credit不是 token。
//	 同样**不能给 token分母**。
//
// 结论：qoder两个档都只能显示「已用 token」，区别在于面板要告诉用户
// 「这个模型免费（限每日次数）」还是「这个模型按积分计费」。
const (
	// QoderFreeCreditRate credit_rate等于这个值时该模型是免费档。
	QoderFreeCreditRate = 0.0
)

// QoderModelBilling qoder某模型的计费性质。
type QoderModelBilling int

const (
	// QoderBillingUnknown上游没给 credit_rate（不猜）。
	QoderBillingUnknown QoderModelBilling = iota
	// QoderBillingFree免费档（credit_rate=0）：不扣积分，限每日次数。
	QoderBillingFree
	// QoderBillingCredit按积分计费档（credit_rate>0）。
	QoderBillingCredit
)

// String便于透出到面板。
func (b QoderModelBilling) String() string {
	switch b {
	case QoderBillingFree:
		return "free"
	case QoderBillingCredit:
		return "credit"
	default:
		return "unknown"
	}
}

// QoderBillingOf按 credit_rate判定计费性质。
//
// hasRate=false表示上游没下发这个字段 ——此时返回 Unknown，
// **不默认当成免费**（把「不知道」说成「免费」会让用户以为随便用）。
func QoderBillingOf(creditRate float64, hasRate bool) QoderModelBilling {
	if !hasRate {
		return QoderBillingUnknown
	}
	if creditRate <= QoderFreeCreditRate {
		return QoderBillingFree
	}
	return QoderBillingCredit
}

// creditRateLookup由 server包注入：查某 (域,模型)的 credit_rate。
//
// 为什么要钩子而不是直接 import qoder包：pool是更低层，模型元数据在
// qoder包里，反向依赖会成环。注入后没数据时返回 (0,false) ——
// 调用方据此把 Billing留在 unknown，绝不默认当成免费。
var creditRateLookup func(realm, model string) (float64, bool)

// SetCreditRateLookup由 server启动时注入。
func SetCreditRateLookup(fn func(realm, model string) (float64, bool)) {
	creditRateLookup = fn
}

// billingForRealmModel算某行的计费性质与 credit_rate。
//
// 只有 qoder需要区分（它的模型分免费/计费两档）。其它域返回空串与0。
func billingForRealmModel(realm, model string) (string, float64) {
	if realm != QoderRealm || creditRateLookup == nil {
		return "", 0
	}
	rate, ok := creditRateLookup(realm, model)
	if !ok {
		return QoderBillingUnknown.String(), 0
	}
	return QoderBillingOf(rate, true).String(), rate
}

// QoderRealm qoder域的内部标识（与 auth.Auth.Realm()一致）。
const QoderRealm = "qoder"
