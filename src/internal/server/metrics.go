// metrics.go 请求统计聚合（/v1/stats 数据源）。
//
// 设计要点：
//   - **单一埋点**：唯一写入口是 chatStat.done()，流式/非流式/错误路径全汇于此，
//     天然覆盖全路径，不需要在每个 return 前重复记账。
//   - **只采信上游 usage**：token / cache / credit 一律来自上游末帧 usage，缺失时
//     用 hasUsage 区分「缺观测」与「显式 0」，不做 rune 估算（与成本账本同纪律）。
//   - **按模型聚合**：模型名含 realm 前缀原样入键（global:xxx 与裸名分开统计）。
//   - **有界内存**：模型键数量受上游目录限制（不是无界增长）；另设容量上限兜底，
//     超限时丢弃新键并记一次 WARN，避免异常模型名刷爆内存。
//   - **零外部依赖**：纯内存累加，进程重启即清零（since 随进程启动时间）。
package server

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"
)

// metricsCap 模型键容量上限。上游目录规模远小于此值；上限只为兜底异常模型名。
const metricsCap = 512

// cstZone 用量账本分桶所用时区（固定 UTC+8）。
//
// 为什么不用 time.Local：设备系统时钟可能被设成 UTC（本机实测 date = UTC+0000），
// 于是"今天"与"几点"都按 UTC 分桶，用户看到的日期/活跃时段整体偏 8 小时。
// 用量语义面向中文用户，固定 UTC+8 与直觉一致，且跨时区部署也无歧义。
var cstZone = time.FixedZone("CST", 8*3600)

// ── 用量账本持久化（2.55，仿 Operit 的 TokenUsageStatistics）────────────────
//
// 为什么要持久化：/v1/stats 原本纯内存、进程重启清零 —— 用户无法回答
// "这个月我用了多少 token / 哪个模型最费"。这里把**按天的 token 用量**
// （prompt / completion / cache 三段 + 请求数 + credit）落盘到 data/usage.json，
// 重启后接续累加，供面板画"每日用量趋势"与"各模型占比"。
//
// 边界（与 metrics 现有纪律一致）：
//   - 只记**上游 usage 下发的真值**，缺失不估算；
//   - 只保留最近 usageRetainDays 天（防文件无限增长）；
//   - 落盘节流（usageSaveInterval）+ 原子写（tmp + rename），不阻塞请求路径。
const (
	usageRetainDays   = 90               // 保留最近 90 天
	usageSaveInterval = 30 * time.Second // 落盘节流：最多每 30s 写一次
)

// dailyBucket 单日的用量累计（date 形如 2006-01-02）。
type dailyBucket struct {
	Date       string  `json:"date"`
	Requests   int64   `json:"requests"`
	Prompt     int64   `json:"prompt_tokens"`     // 输入 tokens（含缓存未命中）
	CacheHit   int64   `json:"cache_hit_tokens"`  // 缓存命中的输入 tokens
	Completion int64   `json:"completion_tokens"` // 输出 tokens
	Credit float64 `json:"credit"` //上游上报的积分消耗
	// ★3.18：等价积分（跨域同量纲）。与 Credit分开存，见 equiv_credit.go纪律①。
	EquivCredit float64 `json:"equiv_credit,omitempty"`
	// EquivEstimated当天是否含估算成分（任一请求用了缺省单价）。
	EquivEstimated bool `json:"equiv_estimated,omitempty"`
	// Hours 当天每小时请求数（UTC+8，索引=小时 0..23）。2.65 新增。
	//
	// 为什么按天存而不是只存跨天总量：用户要"活跃时段"能**按天回溯**
	// （看某天几点用的、而不是只有全历史累加），也为将来"选某天看分布"留数据。
	// 定长 24 项，缺省补 0（面板不必处理稀疏数组）。
	Hours []int64 `json:"hours,omitempty"`
	// ByModel 当天按模型的用量拆解（B1，2.86 新增）。
	//
	// 为什么需要：原来只有“当天总量”与“全程按模型累计”两个维度，
	// 无法回答“**某一天**里哪个模型用得最多”—— 而选型/排障恰恰需要这个。
	// key 是完整模型 id（含 cn:/global: 前缀）。
	ByModel map[string]*dayModelUsage `json:"by_model,omitempty"`
}

// hourlyBucket 按「一天中的小时」聚合的用量（0..23），跨所有天累加（2.62）。
//
// 为什么按小时而非按具体时刻：用户要的是「活跃时段热力图」——看出"我一般在
// 几点用"这类规律，而不是精确到某天某时的稀疏点。24 个桶正好铺一格热力图。
type hourlyBucket struct {
	Hour       int   `json:"hour"` // 0..23
	Requests   int64 `json:"requests"`
	Prompt     int64 `json:"prompt_tokens"`
	CacheHit   int64 `json:"cache_hit_tokens"`
	Completion int64 `json:"completion_tokens"`
}

// dayModelUsage 某一天内单个模型的用量（B1，2.86）。
//
// 只存计费用的量 + 请求数，不存心跳/延迟（那些是瞬时观测，天粒度没意义）。
type dayModelUsage struct {
	Requests int64 `json:"requests"`
	Prompt int64 `json:"prompt_tokens"`
	CacheHit int64 `json:"cache_hit_tokens"`
	Completion int64 `json:"completion_tokens"`
	Credit float64 `json:"credit"`
	// ★3.18：等价积分（跨域同量纲，见 equiv_credit.go）。
	//面板的"模型用量排行"读这个字段才能把 qoder/trae排进来——
	//它们没有 credit，只有 token。
	EquivCredit float64 `json:"equiv_credit,omitempty"`
	EquivEstimated bool `json:"equiv_estimated,omitempty"`
	// GenSecSum / TtfbSecSum / TtfbCount生成吞吐的累积分母（3.28）。
	//
	// ★必须持久化。3.27及之前只存了 Completion（分子），genSecSum只活在
	//进程内存里 ——重启后分子还在、分母归零，tokens_per_sec直接变0.
	// （实测：global:deepseek-v4.1-flash跑了66万 token，显示0.0 tok/s；
	// qoder:dfmodel同一进程内攒到分母，算出6159 tok/s的假读数。）
	GenSecSum float64 `json:"gen_sec_sum,omitempty"`
	TtfbSecSum float64 `json:"ttfb_sec_sum,omitempty"`
	TtfbCount int64 `json:"ttfb_count,omitempty"`
}

// usagePersist 落盘的用量账本结构（版本化，便于将来演进）。
type usagePersist struct {
	Version int                     `json:"version"`
	SavedAt string                  `json:"saved_at"`
	Daily   map[string]*dailyBucket `json:"daily"`
	// Models 按模型的累计用量（2.58 新增）：byModel 原本纯内存、重启清零，
	// 导致"用量页有 daily 数据但没有模型累计"。这里持久化，跨重启保留。
	Models map[string]*modelCumulative `json:"models,omitempty"`
	// Hourly 按小时（0..23）的累计用量（2.62）：供"活跃时段"热力图跨重启保留。
	Hourly map[string]*hourlyBucket `json:"hourly,omitempty"`
}

// modelCumulative 单模型的持久化累计（只存跨重启需要的量，不存心跳等瞬时态）。
type modelCumulative struct {
	Requests int64 `json:"requests"`
	Prompt int64 `json:"prompt_tokens"`
	CacheHit int64 `json:"cache_hit_tokens"`
	Completion int64 `json:"completion_tokens"`
	Credit float64 `json:"credit"`
	// ★3.18：等价积分累计（跨重启保留，与 EquivCredit同口径）。
	EquivCredit float64 `json:"equiv_credit,omitempty"`
	EquivEstimated bool `json:"equiv_estimated,omitempty"`
	// GenSecSum / TtfbSecSum / TtfbCount生成吞吐的累积分母（3.28）。
	//
	// ★必须持久化。3.27及之前只存了 Completion（分子），genSecSum只活在
	//进程内存里 ——重启后分子在、分母归零，tokens_per_sec直接变0。
	//实测：global:deepseek-v4.1-flash跑了66万 token却显示0.0 tok/s；
	//而 qoder:dfmodel在同一进程内攒到了分母，算出6159 tok/s的假读数。
	GenSecSum float64 `json:"gen_sec_sum,omitempty"`
	TtfbSecSum float64 `json:"ttfb_sec_sum,omitempty"`
	TtfbCount int64 `json:"ttfb_count,omitempty"`
}

// modelMetrics 单模型的累加器（全字段原子性由 metricsMu 保证，无需 atomic）。
type modelMetrics struct {
	requests  int64
	success   int64
	failed    int64
	streaming int64

	// ── 心跳（2.54 新增）：最近 N 次请求的成败，供面板画 "|||||" 条形 ─────────
	//
	// 为什么不能只用 success/failed 两个累计数：用户要看的是"**最近**稳不稳"
	// （刚连续失败 5 次比"总体成功率 99%"更该报警）。累计数无法表达时序，
	// 故额外维护一个定长环形缓冲，按时间序存最近 heartbeatCap 次请求的结果。
	heartbeat     []bool // true=成功；长度 <= heartbeatCap，最新的在末尾
	heartbeatMiss []bool // true=该次是"未知/中断"（与失败区分：中断不一定是账号问题）

	ttfbSumMS float64 // TTFB累计（仅成功且有观测的请求）
	ttfbCount int64
	latSumMS float64 //端到端耗时累计（全部请求）
	genSecSum float64 //生成秒数累计（供 tokens/s）
	promptTok int64
	compTok int64
	cacheHit int64
	cacheMiss int64
	cacheWrite int64
	credit float64

	// ★3.18：等价积分（跨域同量纲）。与 credit **分开累加**，
	//理由见 equiv_credit.go纪律①：credit是上游原文，等价积分是派生量。
	equivCredit float64
	// equivEstimated本模型是否含估算成分（有任一请求走了缺省单价）。
	equivEstimated bool

	lastSeen time.Time
}

// heartbeatCap 心跳条保留的最近请求数（面板 ≈ 画这么多根竖条）。
const heartbeatCap = 50

// pushHeartbeat 把一次请求结果追加进环形缓冲（超上限丢弃最旧的）。
// miss=true 表示"传输中断/无结论"（非确定性失败），面板会用不同灰度区分。
func (mm *modelMetrics) pushHeartbeat(ok, miss bool) {
	mm.heartbeat = append(mm.heartbeat, ok)
	mm.heartbeatMiss = append(mm.heartbeatMiss, miss)
	if len(mm.heartbeat) > heartbeatCap {
		mm.heartbeat = mm.heartbeat[len(mm.heartbeat)-heartbeatCap:]
		mm.heartbeatMiss = mm.heartbeatMiss[len(mm.heartbeatMiss)-heartbeatCap:]
	}
}

// metricsStore 全局聚合表。
type metricsStore struct {
	mu      sync.Mutex
	since   time.Time
	byModel map[string]*modelMetrics
	warned  bool // 容量超限只告警一次，避免刷屏

	// ── 持久化用量账本（2.55）────────────────────────────────────────────
	// daily 按日期聚合的 token 用量（跨重启保留）；path 落盘位置（空=不落盘）。
	daily map[string]*dailyBucket
	// hourly 按小时（0..23）聚合的用量（2.62）：跨所有天累加，供活跃时段热力图。
	hourly     map[int]*hourlyBucket
	path       string
	dirty      bool
	lastSaveAt time.Time
}

var globalMetrics = &metricsStore{
	since:   time.Now(),
	byModel: make(map[string]*modelMetrics),
	daily:   make(map[string]*dailyBucket),
	hourly:  make(map[int]*hourlyBucket),
}

// InitUsagePersistence 绑定用量账本的落盘路径并加载已有数据（2.55）。
//
// 在 server 启动时调用一次；path 形如 <dataDir>/usage.json。加载失败只记日志，
// 不阻断启动（账本是观测增强，不是核心链路）。
func InitUsagePersistence(path string) {
	m := globalMetrics
	m.mu.Lock()
	defer m.mu.Unlock()
	m.path = path
	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("[server] 读取用量账本失败（忽略，从空开始）：%v", err)
		}
		return
	}
	var p usagePersist
	if err := json.Unmarshal(raw, &p); err != nil {
		log.Printf("[server] 解析用量账本失败（忽略，从空开始）：%v", err)
		return
	}
	for k, v := range p.Daily {
		if v != nil {
			m.daily[k] = v
		}
	}
	// 回填按小时桶（2.62）：key 是 "0".."23"。
	for _, v := range p.Hourly {
		if v != nil {
			m.hourly[v.Hour] = v
		}
	}
	// 回填按模型累计（2.58）：让面板重启后仍看得到"模型累计"。
	restored := 0
	for name, mc := range p.Models {
		if mc == nil {
			continue
		}
		mm := &modelMetrics{
			requests: mc.Requests,
			success: mc.Requests, //精度要求不高：历史成功数用请求数近似（分隔线以下只做展示）
			promptTok: mc.Prompt,
			cacheHit: mc.CacheHit,
			compTok: mc.Completion,
			credit: mc.Credit,
			// ★3.18：等价积分同步恢复（与 credit同寿命，否则重启即归零）。
			equivCredit: mc.EquivCredit,
			equivEstimated: mc.EquivEstimated,
            // ★3.28：分母跟着恢复 ——分子(Completion)持久化而分母没有，正是
            // tokens_per_sec重启后变0的原因（分子在、分母归零）。
            genSecSum: mc.GenSecSum,
            ttfbSumMS: mc.TtfbSecSum,
            ttfbCount: mc.TtfbCount,
		}
		m.byModel[name] = mm
		restored++
	}
	log.Printf("[server] 用量账本已加载：%d 天 · %d 个模型累计", len(m.daily), restored)
}

// noteDaily把一个请求的用量累加进当日桶（调用方须持有 mu）。
func (m *metricsStore) noteDailyLocked(s *chatStat, model string, now time.Time) {
	// ★3.18：入口判据从 hasUsage放宽到「有任何可记的量」。
	//
	// ──原实现为什么漏掉 qoder/trae ────────────────────────────────
	//
	//原来第一行就是 `if !s.hasUsage { return }`。而 hasUsage只由
	// upstream.StreamHint/Aggregate那条路径（WorkBuddy cn/global）设置；
	// qoder/trae/codearts各有自己的 sink，**从不回填 hasUsage**。
	//于是这三个域的请求连"当天有多少次请求"都记不上——
	//2026-10-25实测：models[]里 qoder:dfmodel有159次请求，
	// daily[].by_model里却完全没有这个 key。
	//
	//修法两层（缺一不可）：
	//①本次：判据改成「有没有东西可记」，让 token/credit任一存在就入桶。
	//这保证即使某个域的 hasUsage永远修不好，它的 token也不会整条丢失。
	//②另一处：给 qoder/trae的 sink补 hasUsage回填（见各 handler）。
	//那一层修的是根因，这一层是兜底——两层都在，任一失效都不会静默丢数据。
	//
	//**不伪造**：真的一条观测都没有（既无 token也无 credit也无请求结果）时
	//仍然直接返回，不产生"0消耗"记录污染账本。
	if !s.hasUsage && !s.hasCredit && s.prompt <=0 && s.toks <=0 && s.equivCredit <=0 {
		return
	}
	// ★ 按 UTC+8 分桶（见 cstZone 注释）：设备时钟可能是 UTC，直接用会偏 8 小时。
	local := now.In(cstZone)
	day := local.Format("2006-01-02")
	b, ok := m.daily[day]
	if !ok {
		b = &dailyBucket{Date: day}
		m.daily[day] = b
	}
	b.Requests++
	// prompt 是本轮输入总量；其中 cacheHit 是命中的部分（同属输入，不重复加）。
	b.Prompt += int64(s.prompt)
	b.CacheHit += int64(s.cacheHit)
	if s.toks > 0 {
		b.Completion += int64(s.toks)
	}
	if s.hasCredit {
		b.Credit += s.credit
	}
	// 同步累加"按小时"桶（2.62）：跨所有天，供活跃时段热力图。用 UTC+8 的小时，
	// 否则"活跃时段 15 时"实际是北京 23 时。
	h := local.Hour()
	hb, ok := m.hourly[h]
	if !ok {
		hb = &hourlyBucket{Hour: h}
		m.hourly[h] = hb
	}
	hb.Requests++
	hb.Prompt += int64(s.prompt)
	hb.CacheHit += int64(s.cacheHit)
	if s.toks > 0 {
		hb.Completion += int64(s.toks)
	}
	// 同时累加**当天的**小时分布（2.65）：让"活跃时段"可按天回溯。
	if len(b.Hours) != 24 {
		b.Hours = make([]int64, 24) // 旧数据无该字段 → 首次写入时补齐
	}
	b.Hours[h]++

	// B1（2.86）：同时累加“当天 × 该模型”。
	//
	// 只在 hasUsage 且 model 非空时记：空模型名（上游没回 model 字段）不落桶，
	// 否则会产生一个 key="" 的垃圾桶。
	if model != "" {
		if b.ByModel == nil {
			b.ByModel = make(map[string]*dayModelUsage,8)
		}
		mu, ok := b.ByModel[model]
		if !ok {
			mu = &dayModelUsage{}
			b.ByModel[model] = mu
		}
		mu.Requests++
		mu.Prompt += int64(s.prompt)
		mu.CacheHit += int64(s.cacheHit)
		if s.toks >0 {
			mu.Completion += int64(s.toks)
		}
		if s.hasCredit {
			mu.Credit += s.credit
		}
		// ★3.18：等价积分同步进天×模型桶 ——这是面板「模型用量」真正读的
		//地方（aggregateByModel走 daily[].by_model）。qoder/trae没有 credit，
		//它们能出现在排行里**全靠这一列**。
		mu.EquivCredit += s.equivCredit
		if s.equivCredit >0 && !s.equivFromObs {
			mu.EquivEstimated = true
		}
	}
	m.dirty = true
}

// maybeSaveLocked 节流落盘（调用方须持有 mu）。超过间隔且有改动才写。
func (m *metricsStore) maybeSaveLocked(now time.Time) {
	if m.path == "" || !m.dirty {
		return
	}
	if now.Sub(m.lastSaveAt) < usageSaveInterval {
		return
	}
	m.lastSaveAt = now
	m.dirty = false
	// 拷贝一份再落盘（避免长时间持锁 I/O）：先裁剪超期天。
	// cutoff 与写入同用 UTC+8 日界，否则跨日裁剪会多留/早删一天。
	cutoff := now.In(cstZone).AddDate(0, 0, -usageRetainDays).Format("2006-01-02")
	snap := usagePersist{
		Version: 1,
		SavedAt: now.Format(time.RFC3339),
		Daily:   make(map[string]*dailyBucket, len(m.daily)),
		Models:  make(map[string]*modelCumulative, len(m.byModel)),
		Hourly:  make(map[string]*hourlyBucket, len(m.hourly)),
	}
	for k, v := range m.daily {
		if k >= cutoff {
			snap.Daily[k] = v
		}
	}
	// 按小时桶一并落盘（2.62）：key 用十进制小时字符串。
	for h, v := range m.hourly {
		if v != nil {
			snap.Hourly[strconv.Itoa(h)] = v
		}
	}
	// 按模型累计一并落盘（2.58）：面板"模型累计"跨重启可见。
	for name, mm := range m.byModel {
		if mm == nil {
			continue
		}
		snap.Models[name] = &modelCumulative{
			Requests: mm.requests,
			Prompt: mm.promptTok,
			CacheHit: mm.cacheHit,
			Completion: mm.compTok,
			Credit: mm.credit,
			// ★3.18：等价积分一并落盘 ——否则每次重启都从0重新累计，
			//而 credit是落盘的，两边口径就对不上了。
			EquivCredit: mm.equivCredit,
			EquivEstimated: mm.equivEstimated,
            // ★3.28：吞吐的分母必须一起落盘（见 GenSecSum字段注释）。
            GenSecSum: mm.genSecSum,
            TtfbSecSum: mm.ttfbSumMS,
            TtfbCount: mm.ttfbCount,
		}
	}
	path := m.path
	go saveUsageAsync(path, snap)
}

// saveUsageAsync 原子写用量账本（tmp + rename），失败只记日志。
func saveUsageAsync(path string, p usagePersist) {
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		log.Printf("[server] 序列化用量账本失败：%v", err)
		return
	}
	tmp := path + ".tmp"
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		log.Printf("[server] 创建用量账本目录失败：%v", err)
		return
	}
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		log.Printf("[server] 写用量账本失败：%v", err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		log.Printf("[server] 落盘用量账本失败：%v", err)
	}
}

// DailyUsage 返回按天用量（升序），供 /v1/stats 与面板使用。
func DailyUsage() []dailyBucket {
	m := globalMetrics
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]dailyBucket, 0, len(m.daily))
	for _, b := range m.daily {
		if b != nil {
			out = append(out, *b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return out
}

// recordChatMetric 把一次请求的观测累加进聚合表。由 chatStat.done() 调用。
//
// total 为端到端耗时（TTFB 与生成吞吐的分母口径均由此派生）。模型名为空/"-" 时
// 归入 "-" 键（仍计入 total，不丢弃观测）。
func recordChatMetric(s *chatStat, total time.Duration) {
	model := s.model
	if model == "" {
		model = "-"
	}

	m := globalMetrics
	m.mu.Lock()
	defer m.mu.Unlock()

	mm, ok := m.byModel[model]
	if !ok {
		if len(m.byModel) >= metricsCap {
			if !m.warned {
				m.warned = true
				logMetricsCapWarn(model)
			}
			return
		}
		mm = &modelMetrics{}
		m.byModel[model] = mm
	}

	// ★3.18：等价积分必须在 noteDailyLocked **之前**算好。
	//
	// 第一版把它放在 noteDailyLocked 之后，结果 by_model 里的 equiv_credit 恒为 0
	// ——因为 noteDailyLocked 读的是当时还没被 fillEquivCredit 赋值的字段。
	// 实测（2026-10-25）：/v1/stats 的 models[] 里 qoder:dfmodel 的 equiv_credit
	// 是 0.010248（正确），但 daily[].by_model 里完全没有这个字段（漏了）。
	//
	// 同一份数据两个视图口径不一致 = 必有一个是错的。这里按「谁读谁之前算」排：
	// 单价观测 → 等价积分 → 落天桶 → 落模型桶。
	noteEquivPriceObs(s)
	fillEquivCredit(s)

	// 持久化用量账本（2.55）：把本次用量累加进当日桶，并节流落盘。
	now := time.Now()
	m.noteDailyLocked(s, model, now)
	m.maybeSaveLocked(now)

	mm.requests++
	if s.status == 200 {
		mm.success++
	} else {
		mm.failed++
	}
	// 心跳：记录本次成败。miss（传输中断/无结论）用 status<=0 判定 —— 这类失败
	// 非账号确定性问题（见 handler 的 NoteFailures 讨论），面板用不同灰度区分。
	mm.pushHeartbeat(s.status == 200, s.status <= 0)
	if s.mode == "stream" {
		mm.streaming++
	}

	totalMS := float64(total.Milliseconds())
	mm.latSumMS += totalMS

	// TTFB 只在有观测时累加（流式首帧才有；非流式恒 0，不计入均值分母，
	// 否则会把非流式的 0 拉低均值，失真）。
	if s.ttfb > 0 {
		mm.ttfbSumMS += float64(s.ttfb.Milliseconds())
		mm.ttfbCount++
	}

	// ★ 等价积分与单价观测**已在本函数开头算过**（见上方 3.18 那段注释），
	// 这里不能再算一遍：
	//   · noteEquivPriceObs 会 notePriceObservation，**每调一次就多一个样本**，
	//     重复调用会让 /v1/stats 的 price.samples 翻倍，EOA 被同一笔请求拉两次；
	//   · fillEquivCredit 虽是纯赋值可重入，但跟着一起删更清楚。
	// 值的时序仍是对的：开头的 fill 已经填好 s.equivCredit，下面的累加读的是同一份。

	// token / cache / credit只在 hasUsage时累加：缺失≠0。
	if s.hasUsage {
		mm.promptTok += int64(s.prompt)
		// toks<0是「观测缺失」哨兵（非流式路径：usage存在但缺 completion_tokens时
		// completionTokens返回 -1，此时 hasUsage仍为真）。不设此防护会把 -1累加进
		//总量，越积越偏——真值只可能 ≥0，故负值一律不计。
		if s.toks >0 {
			mm.compTok += int64(s.toks)
		}
		mm.cacheHit += int64(s.cacheHit)
		mm.cacheMiss += int64(s.cacheMiss)
		mm.cacheWrite += int64(s.cacheWr)
		//生成吞吐分母：总耗时减去 TTFB（纯生成时间）。TTFB缺失时退回总耗时。
		gen := totalMS
		if s.ttfb >0 {
			gen = totalMS - float64(s.ttfb.Milliseconds())
		}
        // ★3.28：单次样本过短的不参与吞吐统计。
        //
        // tokens_per_sec = compTok / genSecSum，分母太小时这个比值会炸出天文数字 ——
        //实测见过20921 tok/s（正常模型20~100）。成因是 gen = totalMS - ttfb在
        // 「上游chunk极快」或「客户端提前断开」时只剩几十毫秒，而 compTok仍是
        //完整一包 ——几千 token ÷0.05s就是假的几万 tok/s。
        //
        //门槛100ms：短于此时长的样本，除出来的误差比信号大。
        const minGenMSForTPS =100
        if gen >= minGenMSForTPS {
			mm.genSecSum += gen /1000.0
		}
	}
	if s.hasCredit {
		mm.credit += s.credit
	}
	// ★3.18：等价积分单独一列累加，**不并入 credit**（见 equiv_credit.go纪律①）。
	mm.equivCredit += s.equivCredit
	// equivEstimated记录本次是估算还是实测：只要有一条估算参与，
	//该模型的等价积分就不能再声称"精确"——面板据此标"估"。
	if s.equivCredit >0 && !s.equivFromObs {
		mm.equivEstimated = true
	}

	mm.lastSeen = time.Now()
}

// MetricsSnapshot 是 /v1/stats 的响应载荷（字段名与社区面板约定一致）。
type MetricsSnapshot struct {
	Enabled   bool               `json:"enabled"`
	Message   string             `json:"message,omitempty"`
	Since     time.Time          `json:"since"`
	Now       time.Time          `json:"now"`
	UptimeSec int64              `json:"uptime_sec"`
	Total     ModelStatPayload   `json:"total"`
	Models    []ModelStatPayload `json:"models"`
	// Daily 按天用量（持久化账本，2.55）：跨重启保留，供面板画"每日用量趋势"。
	Daily []DailyStatPayload `json:"daily,omitempty"`
// Hourly按小时（0..23）用量（2.62）：跨重启保留，供"活跃时段"热力图。
	Hourly []HourlyStatPayload `json:"hourly,omitempty"`
	// ★3.18：等价积分的单价口径（解释"这个数怎么算出来的"）。
	//面板拿到它才能标"估"、也才能在用户质疑时说出依据。
	EquivPrice *EquivPriceInfo `json:"equiv_price,omitempty"`
}

// ModelStatPayload 单模型派生统计。
type ModelStatPayload struct {
	Model string `json:"model"`

	Requests  int64 `json:"requests"`
	Success   int64 `json:"success"`
	Failed    int64 `json:"failed"`
	Streaming int64 `json:"streaming"`

	AvgTTFBMS    float64 `json:"avg_ttfb_ms"`
	AvgLatencyMS float64 `json:"avg_latency_ms"`
	TokensPerSec float64 `json:"tokens_per_sec"`

	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`

	CacheHitTokens   int64   `json:"cache_hit_tokens"`
	CacheMissTokens  int64   `json:"cache_miss_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	CacheHitRate     float64 `json:"cache_hit_rate"`

Credit float64 `json:"credit"`
	CreditPerReq float64 `json:"credit_per_req"`

	// ★3.18：等价积分（跨域同量纲）与它是否含估算成分。
	//
	//为什么单独一列而不是把 credit换成它：credit是上游原文（cn/global才有），
	//等价积分是按 token折算的派生量（四域都有）。两者语义不同，
	//合成一列会让"真实扣费"与"估算花费"混在一个数里，谁都解释不清。
	EquivCredit float64 `json:"equiv_credit"`
	EquivPerReq float64 `json:"equiv_per_req"`
	EquivEstimated bool `json:"equiv_estimated,omitempty"`

	// Heartbeat 最近 N 次请求的心跳（1=成功，0=失败），最新在末尾（2.54）。
	// 面板据此画 "|||||" 竖条：一眼看出"最近稳不稳"，而非只有累计成功率。
	Heartbeat []int `json:"heartbeat,omitempty"`
	// HeartbeatMiss 与 Heartbeat 同长：1 表示该次是"传输中断/无结论"（非账号故障），
	// 面板用不同灰度区分（灰=不确定，红=确定性失败）。
	HeartbeatMiss []int `json:"heartbeat_miss,omitempty"`

	LastSeen *time.Time `json:"last_seen,omitempty"`
}

// DailyStatPayload 单日用量（持久化账本的一条，2.55）。
type DailyStatPayload struct {
	Date             string  `json:"date"`
	Requests         int64   `json:"requests"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CacheHitTokens   int64   `json:"cache_hit_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
Credit float64 `json:"credit"`
	// ★3.18：等价积分（跨域同量纲）。面板画"每天花了多少"用它，
	//因为它覆盖四域；Credit只覆盖 cn/global（qoder/trae无 credit字段）。
	EquivCredit float64 `json:"equiv_credit,omitempty"`
	EquivEstimated bool `json:"equiv_estimated,omitempty"`
	// Hours当天每小时请求数（UTC+8，索引0..23）。2.65新增。
	//恒为定长24项（旧数据补齐0），面板可直接按下标画"该天几点用得多"。
	Hours []int64 `json:"hours,omitempty"`
	// ByModel 当天按模型的拆解（B1，2.86）。key=完整模型 id。
	// 面板据此回答“那天哪个模型用得最多”。
	ByModel map[string]DayModelPayload `json:"by_model,omitempty"`
}

// DayModelPayload 单日单模型的用量（B1，2.86）。
type DayModelPayload struct {
	Requests int64 `json:"requests"`
	PromptTokens int64 `json:"prompt_tokens"`
	CacheHitTokens int64 `json:"cache_hit_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens int64 `json:"total_tokens"`
	Credit float64 `json:"credit"`
	// ★3.18：等价积分。qoder/trae没有 Credit，面板的模型排行靠这一列
	//把它们排进来（见 equiv_credit.go）。
	EquivCredit float64 `json:"equiv_credit,omitempty"`
	EquivEstimated bool `json:"equiv_estimated,omitempty"`
}

// HourlyStatPayload 单小时（0..23）用量（持久化账本的一条，2.62）。
type HourlyStatPayload struct {
	Hour             int   `json:"hour"`
	Requests         int64 `json:"requests"`
	PromptTokens     int64 `json:"prompt_tokens"`
	CacheHitTokens   int64 `json:"cache_hit_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
}

// dailyHours 返回当天的小时分布（定长 24）。旧数据没有该字段 → 补 0，
// 保证面板拿到的永远是 24 项（按下标画图，不必处理 nil/短数组）。
// dayModelPayloads 把当天的 ByModel 转成响应载荷（B1，2.86）。
//
// 为什么要转换而不是直接回原始 map：原始结构没有 TotalTokens 字段，
// 而面板要按总量排序；在这里算好，前端不必自己相加。
func dayModelPayloads(b *dailyBucket) map[string]DayModelPayload {
	if b == nil || len(b.ByModel) == 0 {
		return nil
	}
	out := make(map[string]DayModelPayload, len(b.ByModel))
	for id, u := range b.ByModel {
		if u == nil {
			continue
		}
		out[id] = DayModelPayload{
			Requests: u.Requests,
			PromptTokens: u.Prompt,
			CacheHitTokens: u.CacheHit,
			CompletionTokens: u.Completion,
			TotalTokens: u.Prompt + u.Completion,
			Credit: u.Credit,
			// ★3.18：等价积分同步透出（qoder/trae只有这一列）。
			EquivCredit: u.EquivCredit,
			EquivEstimated: u.EquivEstimated,
		}
	}
	return out
}

func dailyHours(b *dailyBucket) []int64 {
	out := make([]int64, 24)
	if b != nil {
		for i := 0; i < len(b.Hours) && i < 24; i++ {
			out[i] = b.Hours[i]
		}
	}
	return out
}

// MetricsSnapshotOf 生成当前聚合快照。models 按请求数降序（面板表格默认序）。
func MetricsSnapshotOf() MetricsSnapshot {
	now := time.Now()
	m := globalMetrics
	m.mu.Lock()
	defer m.mu.Unlock()

	out := MetricsSnapshot{
		Enabled:   true,
		Since:     m.since,
		Now:       now,
		UptimeSec: int64(now.Sub(m.since).Seconds()),
		Models:    make([]ModelStatPayload, 0, len(m.byModel)),
	}

	// total 由各模型累加得出（与 models 同口径，避免两处算法分叉）。
	var tot modelMetrics
	// total 的心跳条（2.54）：取"最近有请求的模型"的心跳作为代表 ——
	// 各模型心跳按时间轴合并需要时间戳（当前未存），而面板 total 行只需
	// 一眼看出"整体最近稳不稳"，用主用模型（请求数最多）的心跳足够表意。
	var hbModel *modelMetrics
	for name, mm := range m.byModel {
		out.Models = append(out.Models, deriveModelStat(name, mm))
		if hbModel == nil || mm.requests > hbModel.requests {
			hbModel = mm
		}
		tot.requests += mm.requests
		tot.success += mm.success
		tot.failed += mm.failed
		tot.streaming += mm.streaming
		tot.ttfbSumMS += mm.ttfbSumMS
		tot.ttfbCount += mm.ttfbCount
		tot.latSumMS += mm.latSumMS
		tot.genSecSum += mm.genSecSum
		tot.promptTok += mm.promptTok
		tot.compTok += mm.compTok
		tot.cacheHit += mm.cacheHit
		tot.cacheMiss += mm.cacheMiss
		tot.cacheWrite += mm.cacheWrite
		tot.credit += mm.credit
		// ★3.18：等价积分随 total一并联（口径与 models[]各分项之和一致）。
		tot.equivCredit += mm.equivCredit
		if mm.equivEstimated {
			tot.equivEstimated = true
		}
		if mm.lastSeen.After(tot.lastSeen) {
			tot.lastSeen = mm.lastSeen
		}
	}
	out.Total = deriveModelStat("total", &tot)
	// 每日用量（持久化账本，2.55）：直接透出，面板画"每日趋势"。
	for _, b := range m.daily {
		if b == nil {
			continue
		}
		out.Daily = append(out.Daily, DailyStatPayload{
			Date: b.Date,
			Requests: b.Requests,
			PromptTokens: b.Prompt,
			CacheHitTokens: b.CacheHit,
			CompletionTokens: b.Completion,
			TotalTokens: b.Prompt + b.Completion,
			Credit: b.Credit,
			// ★3.18：等价积分（跨域同量纲，见 equiv_credit.go）。
			EquivCredit: b.EquivCredit,
			EquivEstimated: b.EquivEstimated,
			Hours: dailyHours(b),
			ByModel: dayModelPayloads(b),
		})
	}
	sort.Slice(out.Daily, func(i, j int) bool { return out.Daily[i].Date < out.Daily[j].Date })
	// 按小时用量（2.62）：固定 24 条（0..23），缺省补 0，供"活跃时段"热力图。
	// 固定长度让面板不必处理稀疏数组；全天 24 格正好铺满一行。
	out.Hourly = make([]HourlyStatPayload, 24)
	for h := 0; h < 24; h++ {
		out.Hourly[h].Hour = h
		if b := m.hourly[h]; b != nil {
			out.Hourly[h].Requests = b.Requests
			out.Hourly[h].PromptTokens = b.Prompt
			out.Hourly[h].CacheHitTokens = b.CacheHit
			out.Hourly[h].CompletionTokens = b.Completion
			out.Hourly[h].TotalTokens = b.Prompt + b.Completion
		}
	}
// total心跳：用主用模型的心跳作代表（见 hbModel注释）。
	if hbModel != nil && len(hbModel.heartbeat) >0 {
		n := len(hbModel.heartbeat)
		out.Total.Heartbeat = make([]int, n)
		out.Total.HeartbeatMiss = make([]int, n)
		for i := 0; i < n; i++ {
			if hbModel.heartbeat[i] {
				out.Total.Heartbeat[i] = 1
			}
			if hbModel.heartbeatMiss[i] {
				out.Total.HeartbeatMiss[i] = 1
			}
		}
	}

	// ★3.18：等价积分的单价口径一并透出 ——面板要能解释这个数怎么来的
	//（"实测累计20次采样 →0.021积分/千 token" vs "缺省估算"）。
	price := EquivPriceSnapshot()
	out.EquivPrice = &price

	sort.Slice(out.Models, func(i, j int) bool {
		if out.Models[i].Requests != out.Models[j].Requests {
			return out.Models[i].Requests > out.Models[j].Requests
		}
		return out.Models[i].Model < out.Models[j].Model
	})
	return out
}

// deriveModelStat 把累加器折算为派生统计（均值、比率、吞吐）。
func deriveModelStat(name string, mm *modelMetrics) ModelStatPayload {
	p := ModelStatPayload{
		Model:            name,
		Requests:         mm.requests,
		Success:          mm.success,
		Failed:           mm.failed,
		Streaming:        mm.streaming,
		PromptTokens:     mm.promptTok,
		CompletionTokens: mm.compTok,
		TotalTokens:      mm.promptTok + mm.compTok,
		CacheHitTokens:   mm.cacheHit,
		CacheMissTokens:  mm.cacheMiss,
		CacheWriteTokens: mm.cacheWrite,
		Credit: mm.credit,
		// ★3.18：等价积分（跨域同量纲，见 equiv_credit.go）。
		EquivCredit: mm.equivCredit,
		EquivEstimated: mm.equivEstimated,
	}
	if mm.requests >0 {
		p.AvgLatencyMS = mm.latSumMS / float64(mm.requests)
		p.CreditPerReq = mm.credit / float64(mm.requests)
		p.EquivPerReq = mm.equivCredit / float64(mm.requests)
	}
	if mm.ttfbCount > 0 {
		p.AvgTTFBMS = mm.ttfbSumMS / float64(mm.ttfbCount)
	}
	if mm.genSecSum > 0 {
		p.TokensPerSec = float64(mm.compTok) / mm.genSecSum
		// ★3.28：范围护栏。跑完上面所有累加后如果还大于300，说明账本里存了
		//坏样本（3.27及之前落盘的数据没有分母，恢复后分母偏小）。
		//宁可不给，也不给一个假数 ——面板看到0会显示「—」。
		if p.TokensPerSec >300 {
			p.TokensPerSec =0
		}
	}
	// 命中率分母 = 命中 + 未命中（不含 write：写入是「为后续命中付的费」，
	// 计入分母会把首次请求的命中率压低，失真）。
	if denom := mm.cacheHit + mm.cacheMiss; denom > 0 {
		p.CacheHitRate = float64(mm.cacheHit) / float64(denom)
	}
	if !mm.lastSeen.IsZero() {
		t := mm.lastSeen
		p.LastSeen = &t
	}
	// 心跳条（2.54）：bool → 0/1 序列，最新在末尾。total 聚合行由调用方单独填。
	if n := len(mm.heartbeat); n > 0 {
		p.Heartbeat = make([]int, n)
		p.HeartbeatMiss = make([]int, n)
		for i := 0; i < n; i++ {
			if mm.heartbeat[i] {
				p.Heartbeat[i] = 1
			}
			if i < len(mm.heartbeatMiss) && mm.heartbeatMiss[i] {
				p.HeartbeatMiss[i] = 1
			}
		}
	}
	return p
}

// ResetMetrics 清空聚合（/v1/stats/reset），便于观察增量。since 重置为当前时刻。
func ResetMetrics() {
	m := globalMetrics
	m.mu.Lock()
	defer m.mu.Unlock()
	m.byModel = make(map[string]*modelMetrics)
	// ★ 用量账本桶也要清（2.65 修）：此前只清 byModel，daily/hourly 残留会让
	// 依赖它们的测试被前序用例污染（表现为"总和比预期大"，且只在**批量跑**时复现、
	// 单独跑正常 —— 极难排查）。测试隔离要求重置覆盖全部聚合状态。
	m.daily = make(map[string]*dailyBucket)
	m.hourly = make(map[int]*hourlyBucket)
	m.since = time.Now()
	m.warned = false
}

// logMetricsCapWarn 容量超限告警（独立函数便于测试替换/断言，也避免 import log 污染
// 主体逻辑的阅读）。
func logMetricsCapWarn(model string) {
	log.Printf("WARN: [metrics] 模型键达上限 %d，丢弃新键 model=%q（异常模型名？）", metricsCap, model)
}

// fillStatFromUsage 把非流式聚合响应的 usage 观测填进 chatStat（与流式路径同口径）。
//
// 与 usageCreditTotal 的分工：那个函数服务成本账本（只取 credit + 总 token），
// 本函数服务 metrics（还要 prompt/cache 三段）。两者都读同一份 usage，但目标字段
// 不同，故不复用——强行合并会让账本依赖 metrics 的字段集，反之亦然。
func fillStatFromUsage(st *chatStat, resp map[string]any) {
	u, ok := resp["usage"].(map[string]any)
	if !ok {
		return
	}
	st.hasUsage = true
	st.prompt = intFromUsage(u, "prompt_tokens")
	st.cacheHit = intFromUsage(u, "prompt_cache_hit_tokens")
	st.cacheMiss = intFromUsage(u, "prompt_cache_miss_tokens")
	st.cacheWr = intFromUsage(u, "prompt_cache_write_tokens")
	if c, ok := u["credit"].(float64); ok {
		st.credit = c
		st.hasCredit = true
	}
}

// intFromUsage 从 usage map 取整数字段；缺失或类型不符返回 0。
func intFromUsage(u map[string]any, key string) int {
	if v, ok := u[key].(float64); ok {
		return int(v)
	}
	return 0
}

// stats 处理 GET /v1/stats：返回按模型聚合的请求统计（社区面板数据源）。
func (h *Handler) stats(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, MetricsSnapshotOf())
}

// statsReset 处理 POST /v1/stats/reset：清空累计，便于观察增量。
func (h *Handler) statsReset(w http.ResponseWriter, r *http.Request) {
	ResetMetrics()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
