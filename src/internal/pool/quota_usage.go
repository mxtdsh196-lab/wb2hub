// quota_usage.go按 (账号,模型)的用量账本（3.21建，3.27重做口径）。
//
// ──为什么需要这个文件 ────────────────────────────────────────────────
//
//用户要「每个号在某个模型上每天还能用多少」。而系统里**没有任何按账号的
// token用量数据**：
//
// daily[].by_model按天×模型聚合，**没有账号维度**（3.18建的）
// model_costs按账号×模型，但只有单价采样数，**没有 token量**
//
//所以必须先补采集。
//
// ──上游给的信息（2026-10-25抓到的原文）──────────────────────────────
//
//	{"code":6004,
//	 "msg":"usage exceeds frequency limit, but don't worry,
//	        your usage will reset at2026-10-2519:57:31 UTC+8,
//	        alternatively, you can switch to the other models to continue using it."}
//
//两条确定的事实：
//1. **限额是模型级的**（"switch to the other models"）→账本必须按
// (账号,模型)分键，不能按账号合并。
//2. **重置时刻是上游给的滚动边界**（19:57而非00:00）。
//
//额度数值上游从不公布，但用户提供了权威值：**每账号200M**。
//所以分母走 quota_limit.go的三层策略（fixed/dynamic/manual），
//不再靠「撞墙那一刻的累计」硬当上限 ——那个反推被实测证伪了三次。
//
// ──窗口边界（3.27改）────────────────────────────────────────────────
//
//用户实测：不撞429时用量在**每天中午12:00（UTC+8）**归零。
//所以窗口起点取「最近的12:00」，而不是原来那个「首次请求 +24h滚动」。
//详见 quota_limit.go的 windowStartFor。
package pool

import (
	"sort"
	"time"
)

// quotaWindow未采样时的窗口长度猜测值。
//
//为什么需要它：滚动窗口的起点未知（只知道终点 = reset_at）。要算「这个窗口
//内用了多少」，必须知道窗口多长。实测两次撞墙的间隔可反推真实长度；
//在此之前用24h兜底 ——这与「日额度」的直觉一致，且偏保守（窗口取长，
//算出的已用量偏大，进度条偏满，不会误导成「还能跑很多」）。
const quotaWindow =24 * time.Hour

// QuotaDefaultPerAccount每账号基准额度（token /窗口）。
//
// ──来源（用户实测，2026-10-25）──────────────────────────────────────
//用户当时有**5个CodeBuddy账号**，在合计**约900M**token时触发限额。
// ⇒该系列每账号约200M（CodeBuddy/WorkBuddy公告口径也是每号200M）。
//
// ──★这是「每账号」的额度，池子总额 =账号数 ×本值 ───────────────
//
//面板算百分比时：
//分子 =该 (域,模型)下**所有账号**已用之和
//分母 =该域**账号数** ×单号额度
//
//不能用「只算已采样账号」的口径 ——3.26的截图就是那个错：
//已用44.9M（3个号）+合计上限2.9M（1个号）+100%（那1个号的进度），
//三个数字三个口径，44.9M是2.9M的15倍却显示「100%」。
const QuotaDefaultPerAccount =200_000_000

// QuotaDefaultTolerance容差默认值（token）。
//
//实测参考值落在基准±本值内 →视为测量误差，仍用基准。
//用户要求「200m正负10m就不管」，故10M。
const QuotaDefaultTolerance =10_000_000

// QuotaDefaultSamples动态模式默认取最近几次429的参考值。
const QuotaDefaultSamples =5

// quotaSampleTTL 采样记录的有效期。超过则视为陈旧（上游改过额度）。
//
// 与 modelCostTTL 同思路：上游政策会变，几个月前的上限不该继续当分母。
const quotaSampleTTL = 30 * 24 * time.Hour

// quotaUsage 单个 (账号, 模型) 的用量账本。
//
// 只存「本轮窗口」的累计 —— 撞墙后由 reset_at 重开窗口，旧数据自然作废。
// 不做多窗口历史：用户要的是「现在还能用多少」，历史窗口只在反推上限时有用，
// 而反推只需要「撞墙那一刻的已用量」这一个数。
type quotaUsage struct {
	// WindowStart 当前窗口起点。撞墙后按 reset_at - quotaWindow 重算。
	WindowStart time.Time
	// WindowEnd 当前窗口终点（= 上游 reset_at；未知时 = WindowStart+quotaWindow）。
	WindowEnd time.Time
	// Tokens 本窗口内累计 token（prompt+completion）。
	Tokens int64
	// Requests 本窗口内请求数。
	Requests int64
	// LastSeen 最近一次累加时刻（判陈旧用）。
	LastSeen time.Time
	// Limit 实测上限（撞 6004 那一刻的 Tokens）。
	//
	// 0 表示**未采样** —— 还没撞过墙，上限未知。
	// 这个字段是唯一能给出分母的来源，没有它就是没有。
	Limit int64
	// LimitAt 定标时刻（撞墙那一刻）。
	LimitAt time.Time
	// EndFromUpstream WindowEnd 是否来自上游 429 文案（而非本地 +24h 估算）。
	//
	// 这个标记决定面板怎么显示「恢复时间」：
	//   true  → 「19:57 恢复」（权威，可以直接等）
	//   false → 「约 19:57」（估算，仅供参考）
	// 混在一起显示会让人以为估算也是准的。
	EndFromUpstream bool
	// Refs历史上撞429时的窗口累计（旧→新，最多 quotaRefKeep个）。
	//
	// ★3.27：这是「参考值」，**不是**上限本身。单账号的窗口进度不同，
	//累计值不可比（一个账号快到重置时撞在百万量级，另一个跑满整窗
	//用了数千万还没撞）。所以它只喂给
	// QuotaLimitConfig.resolve做动态平均，不直接当分母。
	//
	//跨窗口保留：额度是模型/账号的属性，不会因重置而忘掉。
	Refs []int64
}

// quotaRow 单个 (账号, 模型) 的对外快照（/status 透出）。
type quotaRow struct {
	Model string `json:"model"`
	// Used 本窗口已用 token。
	Used int64 `json:"used"`
	// Requests 本窗口请求数。
	Requests int64 `json:"requests"`
	// Limit 实测上限；0 = 未采样（上游不公布，且还没撞过墙）。
	Limit int64 `json:"limit,omitempty"`
	// Sampled 是否有实测上限。面板据此决定显示「xx%」还是「未采样」。
	Sampled bool `json:"sampled"`
	// Refs历史撞429时的窗口累计（旧→新，已排序）。
	//
	// ★3.27：这是**参考值**，不是分母。分母由 QuotaLimitConfig的三层
	//策略给出（同一域同一模型所有账号共用），面板的「实测参考」行用它。
	//空 =从没撞过429。
	Refs []int64 `json:"refs,omitempty"`
	// Percent 已用 / 上限（0~100+）；未采样时为 0。
	Percent float64 `json:"percent,omitempty"`
	// ResetAt 窗口终点。**分两种情况**（面板必须能区分）：
	//
	//	ResetFromUpstream=true  → 上游 429 文案里的权威时刻（撞过墙才有）
	//	ResetFromUpstream=false → 本地按 quotaWindow 估的窗口终点（未撞墙）
	//
	// 为什么必须区分：估算值可能完全不对（上游窗口可能不是 24h）。把估算
	// 当权威显示「19:57 恢复」而实际 15:00 就恢复，用户会白等四小时。
	ResetAt *time.Time `json:"reset_at,omitempty"`
	// ResetFromUpstream 上面的 ResetAt 是否来自上游文案（而非本地估算）。
	ResetFromUpstream bool `json:"reset_from_upstream,omitempty"`
	// RemainingSec 距 ResetAt 的秒数（面板画倒计时）。
	RemainingSec int64 `json:"remaining_sec,omitempty"`
	// RateLimited 当前是否因 6004 处于限流中（与用量账本正交：
	// 限流是"现在不能打"，用量是"这窗口打了多少"）。
	RateLimited bool `json:"rate_limited,omitempty"`
	// Dimension这一行的限流维度（3.28）：model=额度按(账号,模型)算；
	// account=账号级限流（换模型没用，要换账号）。
	//
	//为什么行里也要带：同一个面板会把 qoder和 global的行混在一起显示，
	//不标维度的话用户会对账号级限流的域问「为什么换模型还是429」。
	Dimension string `json:"dimension,omitempty"`
	// Unit本行的额度计量单位（3.28）：token / request / none。
	//
	//为什么要有：五个域的单位不同 ——cn/global/codearts是token，trae是
	//请求次数，qoder免费档是「每日对话次数」且不扣credits。单位不同就不能
	//共用一个分母，面板要据此决定是画百分比还是只显示已用量。
	Unit string `json:"unit,omitempty"`
	// Billing计费性质（3.28，仅 qoder有值）：free / credit / unknown。
	//
	//qoder的模型分两档，上游 /v1/models里 credit_rate(price_factor)=0的就是
	//免费档（实测 dfmodel、qfmodel是0），>0是按积分计费（smodel高达8）。
	//面板据此决定文案：免费档说「限每日次数」，计费档说「按积分计费」。
	Billing string `json:"billing,omitempty"`
	// CreditRate该模型的积分消耗系数（上游价目因子）。0=免费。
	CreditRate float64 `json:"credit_rate,omitempty"`
	// Bypassable换模型能否绕过本次限流。false时面板提示「换账号/等冷却」。
	Bypassable bool `json:"bypassable_by_model,omitempty"`
	// BurnPerHour 本窗口的平均消耗速率（token/小时）。
	//
	// 用途：预测「按当前速度还能撑多久」。这是用户问「还能用多少」时
	// 真正想要的答案 —— 光有百分比不够，因为不知道剩下的量能撑几分钟还是几小时。
	//
	// 算法：Tokens / 窗口已过去的小时数。窗口刚开（过去时间极短）时
	// 这个数会剧烈跳动，所以只在过去时间 >= 5 分钟时才给。
	BurnPerHour int64 `json:"burn_per_hour,omitempty"`
	// EtaSec 按当前速率把剩余额度烧完还需要多少秒。
	//
	// 只在**有实测上限**且**速率可算**时给。0 = 算不出（未采样或无速率）。
	EtaSec int64 `json:"eta_sec,omitempty"`
}

// stateQuotaUsage 持久化形态（与 quotaUsage 一一对应）。
//
// 为什么要持久化：重启后如果账本清零，进度条会从 0 重新爬，而实际额度已经
// 消耗了一部分 —— 显示「还能跑 100%」但一请求就 429，这是最坏的误导。
type stateQuotaUsage struct {
	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end,omitempty"`
	Tokens      int64     `json:"tokens"`
	Requests    int64     `json:"requests"`
	LastSeen    time.Time `json:"last_seen"`
	// EndFromUpstream WindowEnd 是否来自上游文案（3.21）。
	// 持久化它是为了让重启后的面板继续正确区分「19:57 恢复」与「约 19:57」。
	EndFromUpstream bool `json:"end_from_upstream,omitempty"`
	Limit       int64     `json:"limit,omitempty"`
	LimitAt     time.Time `json:"limit_at,omitempty"`
	// Refs参考值历史（3.27）。持久化它，重启后动态模式的平均值不失忆。
	Refs []int64 `json:"refs,omitempty"`
}

// quotaKey 账本键：模型名即可（每个 entry 有自己的 map）。
//
// 不把 uid 拼进键：账本挂在 entry 上，uid 已经由 entry 本身确定。
// 拼进去反而要在遍历时再拆一次，多一处可能不一致的解析。

// noteQuotaUsageLocked 累加一次成功请求的用量（调用方须持有 p.mu）。
//
// 只在**成功**请求上调用：失败的请求不消耗额度，记进去会让进度条虚高。
func (p *Pool) noteQuotaUsageLocked(e *entry, model string, tokens int64, now time.Time) {
	if e == nil || model == "" || tokens <=0 {
		return
	}
	if e.quotaUsage == nil {
		e.quotaUsage = make(map[string]*quotaUsage,4)
	}
	u, ok := e.quotaUsage[model]
	if !ok {
		//3.27:窗口按12:00（UTC+8）边界开，不再是「首次请求+24h滚动」。
		//依据：用户实测不撞429时用量在每天中午12:00归零。旧口径下每个号
		//各有各的窗口起点，导致「同一模型不同号的累计值不可比」——这正是
	//3.26把那个小数当成千万级额度的根源。
		ws, we := windowStartFor(now, time.Time{})
		u = &quotaUsage{WindowStart: ws, WindowEnd: we}
		e.quotaUsage[model] = u
	}
	//窗口已过：滚到本周期（保留 Refs ——参考值是历史事实，跨窗口有效）。
	u.rollWindowIfDue(now)
	u.Tokens += tokens
	u.Requests++
	u.LastSeen = now
}

// NoteQuotaUsage 累加一次成功请求的用量（对外入口，自己加锁）。
func (p *Pool) NoteQuotaUsage(uid, model string, tokens int64) {
	if uid == "" || model == "" || tokens <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return
	}
	p.noteQuotaUsageLocked(e, model, tokens, time.Now())
}

// NoteQuotaLimit撞6004（或等价限流）时记账（3.27重做）。
//
//三件事：
//1.账本不存在就建一条（3.25）
//2.把此刻窗口累计 append进 Refs作为「参考值」，**不当上限用**
// （3.27，理由见函数内注释）
//3.用上游 reset_at校正窗口终点
//
// resetAt是上游给的窗口终点；零值表示没解析到（沿用现有窗口）。
func (p *Pool) NoteQuotaLimit(uid, model string, resetAt time.Time) {
	if uid == "" || model == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return
	}
	if e.quotaUsage == nil {
		e.quotaUsage = make(map[string]*quotaUsage,4)
	}
	u, ok := e.quotaUsage[model]
	if !ok {
		//3.25：账本不存在时也要建一条。
	//某账号撞过6004但 quota_usage是空的（限流发生在3.21账本上线前），
		//于是额度弹窗只显示了2个号，漏了它。
		ws, we := windowStartFor(time.Now(), resetAt)
		u = &quotaUsage{WindowStart: ws, WindowEnd: we}
		e.quotaUsage[model] = u
	}
	now := time.Now()
	u.rollWindowIfDue(now)

	//3.27：撞墙只记「参考值」，不直接定标为上限。
	//
	//旧逻辑 u.Limit = u.Tokens被实测证伪三次：
	// -某账号快到重置时撞墙，累计只百万量级 →上限被定成2.9M，
	//而它真实日用量是千万量级。截图里「已用量 /合计上限
	//2.9M /100%」三个数字互相矛盾，就是这次错误定标的后果。
	// -另一账号用数千万没撞墙 →真实额度远大于那次定标值。
	//根因：各账号窗口进度不同，累计值不可比；小用量撞墙多半是
	//频率限制而非额度耗尽。
	//现在把累计值喂给 QuotaLimitConfig.resolve，由它做跨账号对齐
	//与容差过滤（<基准-容差直接丢弃）。分母主口径是200M基准。
	u.noteRef(u.Tokens)

	//用上游 reset_at校正窗口终点 ——这是唯一权威的窗口边界。
	if !resetAt.IsZero() {
		u.WindowEnd = resetAt
		u.EndFromUpstream = true
		//起点仍取12:00口径：resetAt是「下一次重置」，所以本窗口
		//起点是最近的中午，而不是 resetAt-24h。
		if ws, _ := windowStartFor(now, resetAt); !ws.IsZero() && ws.Before(resetAt) {
			u.WindowStart = ws
		}
	}
	u.LastSeen = now
}

// quotaRowsLocked构建单账号的用量快照（调用方须持有 p.mu）。
//
// ★3.27重做：分母不再来自「撞墙反推」，改由 QuotaLimitConfig按
// fixed/dynamic/manual三层策略给出。参考值是横向对齐后的单号额度，
//同一(域,模型)下所有账号共用同一个分母 ——这样「已用/上限」才可比。
//
//行输出条件（3.25起）：有用量、或有限流记录、或撞过墙。什么都不显示
//比显示一行全0更干净 ——但该域其它号有数据时，前端会补0行（面板职责）。
func (p *Pool) quotaRowsLocked(e *entry, now time.Time) []quotaRow {
	if e == nil || len(e.quotaUsage) ==0 {
		return nil
	}
	models := make([]string,0, len(e.quotaUsage))
	for m := range e.quotaUsage {
		models = append(models, m)
	}
	sort.Strings(models)

	rows := make([]quotaRow,0, len(models))
	for _, m := range models {
		u := e.quotaUsage[m]
		if u == nil {
			continue
		}
		//窗口过期就先滚 ——不然下面会拿上一天的数字当今天用。
		u.rollWindowIfDue(now)
	
		//当前是否在6004限流中（与用量账本正交：限流是「现在不能打」，
		//用量是「这个窗口打了多少」）。
		mc, cooled := e.modelCooldowns[m]
		rateLimited := cooled && !mc.Until.IsZero() && now.Before(mc.Until)
	
		//一点信息都没有的行跳过（3.25判据：用量/参考值/限流三者全无）。
		if u.Tokens <=0 && len(u.Refs) ==0 && !rateLimited {
			continue
		}
	
		row := quotaRow{
			Model: m,
			Used: u.Tokens,
			Requests: u.Requests,
		}
		// ★3.28：标出本行的限流维度。平台面板把各域混排，不标维度的话
		//用户会以为所有429都能靠换模型绕过 ——qoder就不行（账号级）。
		realm := ""
		if e.a != nil {
			realm = e.a.Realm()
		}
		row.Dimension = DimensionForRealm(realm).String()
		row.Bypassable = BypassableByModelSwitch(realm)
	
		// ★3.27：单号额度由策略统一给出（用本号自报的参考值参与横向对齐）
		// 。没有参考值时 resolve返回基准值，所以**每行都有分母** ——
		//面板不再需要「未采样」这个状态（用户要求不显示）。
		// ★3.28：额度**按域**取分母（realm已在上方解析出来）。
		//qoder/trae没有可用的token分母，resolve会返回0 ——此时 Limit/Percent
		//留空，面板只显示已用量，不显示百分比。
		row.Unit = UnitForRealm(realm).String()
		//qoder分免费/计费两档，按上游 credit_rate判定（0=免费）。
		row.Billing, row.CreditRate = billingForRealmModel(realm, m)
		row.Limit = p.quotaPolicy.resolve(realm, u.Refs)
		if row.Limit >0 {
			row.Percent = float64(row.Used) / float64(row.Limit) *100
		}
		//实测参考值（撞墙时的窗口累计）——弹层里单独标一行，不改主视觉。
		if len(u.Refs) >0 {
			row.Refs = sortRefs(u.Refs)
		}
	
		if !u.WindowEnd.IsZero() {
			we := u.WindowEnd
			row.ResetAt = &we
			row.ResetFromUpstream = u.EndFromUpstream
			if d := we.Sub(now); d >0 {
				row.RemainingSec = int64(d.Seconds())
			}
		}
	
		//消耗速率与 ETA。
		//5分钟门槛：窗口刚开时 elapsed只有几秒，Tokens/elapsed会被放大成
		//天文数字（1次请求就「每小时300万」），这种读数比不给更糟。
		elapsed := now.Sub(u.WindowStart)
		if elapsed >=5*time.Minute && u.Tokens >0 {
			row.BurnPerHour = int64(float64(u.Tokens) / elapsed.Hours())
			if row.Limit >0 && row.BurnPerHour >0 {
				left := row.Limit - row.Used
				if left >0 {
					row.EtaSec = int64(float64(left) / float64(row.BurnPerHour) *3600)
				}
			}
		}
	
		//限流中时，冷却截止比用量窗口更贴近「何时能再用」，且一定是上游
		//权威时刻 →用它覆盖 ResetAt。
		if rateLimited {
			row.RateLimited = true
			until := mc.Until
			row.ResetAt = &until
			row.ResetFromUpstream = true
			row.RemainingSec = int64(until.Sub(now).Seconds())
		}
		rows = append(rows, row)
	}
	if len(rows) ==0 {
		return nil
	}
	return rows
}

// quotaStateLocked 导出持久化形态（调用方须持有 p.mu）。
func (p *Pool) quotaStateLocked(e *entry, now time.Time) map[string]stateQuotaUsage {
	if e == nil || len(e.quotaUsage) == 0 {
		return nil
	}
	out := make(map[string]stateQuotaUsage, len(e.quotaUsage))
	for m, u := range e.quotaUsage {
		if u == nil {
			continue
		}
		// 陈旧条目丢弃：上限会随上游政策变化，几个月前的不该继续当分母。
		if !u.LastSeen.IsZero() && now.Sub(u.LastSeen) > quotaSampleTTL {
			continue
		}
		out[m] = stateQuotaUsage{
			WindowStart: u.WindowStart,
			WindowEnd:   u.WindowEnd,
			Tokens:      u.Tokens,
			Requests:    u.Requests,
			LastSeen:    u.LastSeen,
			EndFromUpstream: u.EndFromUpstream,
			Limit:       u.Limit,
	Refs: append([]int64(nil), u.Refs...),
			LimitAt:     u.LimitAt,
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// restoreQuotaLocked 从持久化恢复（调用方须持有 p.mu）。
func restoreQuotaLocked(e *entry, in map[string]stateQuotaUsage) {
	if len(in) == 0 {
		return
	}
	e.quotaUsage = make(map[string]*quotaUsage, len(in))
	for m, s := range in {
		e.quotaUsage[m] = &quotaUsage{
			WindowStart: s.WindowStart,
			WindowEnd:   s.WindowEnd,
			Tokens:      s.Tokens,
			Requests:    s.Requests,
			LastSeen:    s.LastSeen,
			EndFromUpstream: s.EndFromUpstream,
			Limit:       s.Limit,
	Refs: append([]int64(nil), s.Refs...),
			LimitAt:     s.LimitAt,
		}
	}
}

// uidShort取 uid前8位做日志标识（与 server包的 shortUID同形，
//但不跨包依赖 —— pool是更低层，不该 import server）。
func uidShort(uid string) string {
	if len(uid) <=8 {
		return uid
	}
	return uid[:8]
}
