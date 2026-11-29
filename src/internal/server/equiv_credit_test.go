package server

// equiv_credit_test.go锁定3.18的跨域等价计量。
//
// ──这些用例要抓的是什么 ──────────────────────────────────────────────
//
//不是"函数能跑"，而是三条容易在将来被顺手改坏的纪律：
//
//1. **只有 cn/global能贡献单价样本**。qoder/trae有 token无 credit，
//如果它们的观测混进单价估计器，单价会被拉向0（因为分子永远是0），
//然后所有域的等价积分一起偏小 ——这个错误不会报错，只会让数字慢慢变怪。
//2. **等价积分绝不写进 credit**。credit是上游原文，等价积分是派生量。
//合成一列后，"真实扣费"和"估算花费"就分不开了。
//3. **两者都没有时不伪造**。既没 credit也没 token的请求，它的花费是
// **未知**，不是0。写成0就是在账本里撒谎。

import (
	"testing"
	"time"
)

// resetEqvPrices把单价估计器清回初始态（用例之间互不污染）。
//
//为什么不导出重置函数到生产代码：生产不需要。测试直接操作包内变量，
//与 metrics测试改 globalMetrics同做法。
func resetEqvPrices() {
	eqvPrices.mu.Lock()
	defer eqvPrices.mu.Unlock()
	eqvPrices.tokens =0
	eqvPrices.credit =0
	eqvPrices.samples =0
	eqvPrices.perModel = make(map[string]*eqvPriceSample)
}

// TestEquivCreditNotEstimatedForNoCreditRealm有 token 无 credit 的域**不折算**。
//
// ★3.34 反转了这条断言的预期。旧版断言「qoder/trae 必须按单价折算出来，
// 否则面板总积分漏掉这两个域」—— 那个前提是错的：
//
//	等价积分的单价只能从 cn/global 反推（唯一同时给 token+credit 的域）。
//	但 cn 的 token 是**上游计费依据**，qoder/trae 的 token 只是用量统计，
//	真实限制是「每日次数」或「积分包」，与 token 没有换算关系。
//
// 实测后果：trae/qoder 合计 338 万 token 被折成 40,748 等价积分，
// 而同期 cn/global 真实积分消耗只有 5,190 —— 虚高 7.8 倍。这种数画在
// "总花费"上只会误导，所以现在一律不折：没有真实积分的域就如实显示
// "无积分量纲"，不编一个数。
func TestEquivCreditNotEstimatedForNoCreditRealm(t *testing.T) {
	resetEqvPrices()
	defer resetEqvPrices()

	for _, model := range []string{"qoder:dfmodel", "trae:solo", "codearts:x"} {
		s := &chatStat{model: model, prompt: 594, toks: 104}
		fillEquivCredit(s)
		if s.equivCredit != 0 {
			t.Errorf("%s: 无 credit 的域不该折算等价积分，实际 %v（会虚高真实花费）",
				model, s.equivCredit)
		}
		if s.equivFromObs {
			t.Errorf("%s: equivFromObs 应为 false", model)
		}
	}
}

// TestEquivCreditStillWorksForTokenRealm 反向守卫：cn/global **仍然**按 token 折算。
//
//	如果哪天有人为了"不编数字"把折算整个删掉，这条会红 —— 因为 cn/global
//	是真的能用单价折算（它的 token 就是计费依据）。
func TestEquivCreditStillWorksForTokenRealm(t *testing.T) {
	resetEqvPrices()
	defer resetEqvPrices()

	s := &chatStat{model: "cn:deepseek-v4.1-flash", prompt: 594, toks: 104}
	fillEquivCredit(s)
	if s.equivCredit <= 0 {
		t.Fatalf("cn 域有 token 时应能按单价折算，实际 %v", s.equivCredit)
	}
	want := 698.0 / 1000.0 * eqvDefaultCreditPerKTok
	if diff := s.equivCredit - want; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("应为 %.8f（698 token × 缺省单价），实际 %.8f", want, s.equivCredit)
	}
}

// TestEquivCreditPrefersUpstreamCredit上游给了 credit就直接用，不折算。
//
//理由：这时"等价"和"真实"是同一个数，再用估算覆盖一个更权威的观测
//是倒退。
func TestEquivCreditPrefersUpstreamCredit(t *testing.T) {
	resetEqvPrices()
	defer resetEqvPrices()

	s := &chatStat{model: "cn:deepseek-v4.1-flash", prompt:361, toks:117,
		credit:0.01, hasCredit: true}
	fillEquivCredit(s)

	if s.equivCredit !=0.01 {
		t.Errorf("上游有 credit时应原样采用0.01，实际 %v", s.equivCredit)
	}
	if !s.equivFromObs {
		t.Error("采用上游 credit时应标记为实测（equivFromObs=true）")
	}
}

// TestEquivCreditUnknownStaysZero既无 credit也无 token →保持0，不伪造。
//
//反例：如果把"没有观测"写成0并累加，账本会出现一条"真实发生但花费0"
//的记录。而真实情况是那次请求的花费**未知**。
func TestEquivCreditUnknownStaysZero(t *testing.T) {
	resetEqvPrices()
	defer resetEqvPrices()

	// codearts的旧状态：连 usage都没解析，toks保持哨兵 -1。
	s := &chatStat{model: "codearts:glm-5.3-flash", toks: -1}
	fillEquivCredit(s)

	if s.equivCredit !=0 {
		t.Errorf("既无 credit也无 token时等价积分必须是0（未知，不是估算），实际 %v", s.equivCredit)
	}
}

// TestPriceObsIgnoresCreditlessDomains qoder/trae的观测不许进单价估计器。
//
//这是本文件最要紧的一条。如果放进去：分子 credit恒为0、分母 token在涨，
//算出来的单价会趋近0 →所有域的等价积分一起偏小，而且**不会有任何报错**。
func TestPriceObsIgnoresCreditlessDomains(t *testing.T) {
	resetEqvPrices()
	defer resetEqvPrices()

	//200次 qoder观测（有 token、无 credit）。若判据写错，样本数会变成200。
	for i :=0; i <200; i++ {
		s := &chatStat{model: "qoder:dfmodel", prompt:1000, toks:100}
		noteEquivPriceObs(s)
	}
	eqvPrices.mu.Lock()
	samples := eqvPrices.samples
	tokens := eqvPrices.tokens
	eqvPrices.mu.Unlock()

	if samples !=0 {
		t.Errorf("无 credit的观测不许进单价估计器，实际累计了 %d条样本", samples)
	}
	if tokens !=0 {
		t.Errorf("无 credit的观测不许贡献 token分母，实际累计 %d", tokens)
	}

	//单价必须还是缺省值。
	rate, observed := eqvPrices.creditPerKTok("qoder:dfmodel")
	if observed {
		t.Error("没有任何有效样本时不应声称单价来自实测")
	}
	if rate != eqvDefaultCreditPerKTok {
		t.Errorf("单价应仍为缺省 %v，实际 %v", eqvDefaultCreditPerKTok, rate)
	}
}

// TestPriceObsAcceptsCreditDomains cn/global的观测必须被采纳。
//
//与上一条配对：只证明"拒绝"是不够的，还要证明"该收的收进来了"。
//否则一个永远返回 early的实现也能过上面的测试。
func TestPriceObsAcceptsCreditDomains(t *testing.T) {
	resetEqvPrices()
	defer resetEqvPrices()

	//25次 cn观测：每次1000 token、0.02 credit →单价0.02/千token。
	for i :=0; i <25; i++ {
		s := &chatStat{model: "cn:deepseek-v4.1-flash", prompt:900, toks:100,
			credit:0.02, hasCredit: true}
		noteEquivPriceObs(s)
	}
	rate, observed := eqvPrices.creditPerKTok("cn:deepseek-v4.1-flash")
	if !observed {
		t.Fatalf("25次观测已超最小样本数 %d，应判为实测", eqvMinSamples)
	}
	//25×0.02 =0.5 credit；25×1000 =25000 token →0.5/(25000/1000) =0.02
	if diff := rate -0.02; diff >1e-9 || diff < -1e-9 {
		t.Errorf("实测单价应为0.02，实际 %v", rate)
	}
}

// TestPriceObsBelowMinSamplesStaysDefault样本不足时用缺省常数。
//
//为什么要有这个下限：credit只报到0.01，单次478 token的请求四舍五入
//能偏出50%。头几次请求就让面板数字剧烈跳动，用户会以为统计坏了。
func TestPriceObsBelowMinSamplesStaysDefault(t *testing.T) {
	resetEqvPrices()
	defer resetEqvPrices()

	for i :=0; i < eqvMinSamples-1; i++ {
		s := &chatStat{model: "cn:x", prompt:1000, credit:0.5, hasCredit: true}
		noteEquivPriceObs(s)
	}
	rate, observed := eqvPrices.creditPerKTok("cn:x")
	if observed {
		t.Error("样本数差一条，不应判为实测")
	}
	if rate != eqvDefaultCreditPerKTok {
		t.Errorf("样本不足时应用缺省单价 %v，实际 %v", eqvDefaultCreditPerKTok, rate)
	}

	//补到阈值。
	s := &chatStat{model: "cn:x", prompt:1000, credit:0.5, hasCredit: true}
	noteEquivPriceObs(s)
	if _, observed := eqvPrices.creditPerKTok("cn:x"); !observed {
		t.Errorf("达到 %d条样本后应判为实测", eqvMinSamples)
	}
}

// TestEquivCreditNotMergedIntoCredit等价积分与 credit必须是两列。
//
//反向断言：将来若有人图省事把 equivCredit合并进 credit，这条会红。
func TestEquivCreditNotMergedIntoCredit(t *testing.T) {
	resetEqvPrices()
	defer resetEqvPrices()

	// ★3.34：改用 cn 域。qoder/trae 现在不再折算等价积分（理由见
	// TestEquivCreditNotEstimatedForNoCreditRealm），用它们会让前置条件不成立。
	// 这里要验的是"两个字段不互相污染"，与哪个域无关，cn 同样能验。
	s := &chatStat{model: "cn:deepseek-v4.1-flash", prompt: 1000, toks: 0}
	fillEquivCredit(s)
	if s.equivCredit <= 0 {
		t.Fatalf("前置条件不成立：应有等价积分，实际 %v", s.equivCredit)
	}
	if s.credit != 0 || s.hasCredit {
		t.Errorf("等价积分不许写进 credit字段（credit=%v hasCredit=%v）", s.credit, s.hasCredit)
	}
}

// TestNoteDailyLockedAcceptsTokenOnlyRequests有 token即入账，不要求 hasUsage。
//
//这是3.18修的直接缺陷：原来 noteDailyLocked第一行是
// `if !s.hasUsage { return }`，而 qoder/trae的 sink从不设 hasUsage
// →这两个域连"当天有几次请求"都记不上，daily[].by_model里根本没有 key。
func TestNoteDailyLockedAcceptsTokenOnlyRequests(t *testing.T) {
	m := &metricsStore{daily: make(map[string]*dailyBucket), hourly: make(map[int]*hourlyBucket)}
	//模拟 qoder：有 token、无 hasUsage、无 credit。
	s := &chatStat{model: "qoder:dfmodel", prompt:594, toks:104}
	now := time.Date(2026,10,25,12,0,0,0, cstZone)

	m.noteDailyLocked(s, "qoder:dfmodel", now)

	day := now.Format("2006-01-02")
	b := m.daily[day]
	if b == nil {
		t.Fatalf("有 token的请求必须入账，实际 daily[%s]为 nil", day)
	}
	if b.Requests !=1 {
		t.Errorf("请求数应为1，实际 %d", b.Requests)
	}
	dm := b.ByModel["qoder:dfmodel"]
	if dm == nil {
		t.Fatalf("daily.by_model里必须有 qoder:dfmodel（这正是用户看到缺失的那个域）")
	}
	if dm.Prompt !=594 || dm.Completion !=104 {
		t.Errorf("token应为594/104，实际 %d/%d", dm.Prompt, dm.Completion)
	}
}

// TestNoteDailyLockedSkipsEmptyObservations一条真观测都没有时不产生记录。
//
//与上一条配对，防"放宽判据"改成"什么都记"。
func TestNoteDailyLockedSkipsEmptyObservations(t *testing.T) {
	m := &metricsStore{daily: make(map[string]*dailyBucket), hourly: make(map[int]*hourlyBucket)}
	s := &chatStat{model: "x", toks: -1} // usage缺失哨兵，无任何可用量
	now := time.Date(2026,10,25,12,0,0,0, cstZone)

	m.noteDailyLocked(s, "x", now)

	if len(m.daily) !=0 {
		t.Errorf("无任何可记的量时不应产生日桶，实际 %d个", len(m.daily))
	}
}