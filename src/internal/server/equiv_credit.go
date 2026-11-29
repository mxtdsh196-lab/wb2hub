// equiv_credit.go跨域等价计量（等价积分，3.18）。
//
// ──这个文件解决什么问题 ──────────────────────────────────────────────
//
//四个上游域的计费口径**天生不一致**（2026-10-25逐域打真机实测）：
//
//	cn usage.credit=0.01 + prompt/completion/cache全量
//	global usage.credit + token全量
//	qoder无 credit字段，只有 token（prompt/completion/total）
//	trae无 credit字段，只有 token
//	codearts连 usage都没解析（codearts.chatRaw无该字段）
//
//于是面板那个"总积分"只反映 WorkBuddy两域的活动：qoder/trae的消耗一律
//记0。这不是"花费为0"，而是"这个域根本没有积分这个量纲"。
//
//把「没测到」和「测得0」画成同一个0，是本项目 metrics层明令禁止的事
// （见 metrics.go头部纪律："缺失≠0"）。所以这里不修数字，而是**加一个
//新量纲**：
//
//	等价积分 = token用量 ×参考单价
//
//参考单价取自 cn域的真实扣费观测（cn是唯一"既给 token又给 credit"的
//域，所以只有它能反推单价）。这样四个域就能在同一个轴上横向比较。
//
// ──三条不可越的纪律 ────────────────────────────────────────────────
//
//1. **绝不写进 credit字段**。credit是上游原文，必须原样保留。
//等价积分是派生量，只进 equiv_*字段。两条线不许交。
//2. **不编单价**。参考单价来自实测累计（notePriceObservation）：
//每来一条带 credit的 cn/global观测，就更新一次 token→credit比率。
//样本不足时用缺省常数，并在响应里标 estimated=true让面板显示"估"。
//3. **样本只认同质观测**。qoder/trae的观测（有 token、无 credit）
//对推导单价零信息量，绝不混进来拉低单价——见 notePriceObservation
//的调用约定（只在 cn/global的路径上调）。
package server

import (
	"strings"
	"sync"
)

// eqvDefaultCreditPerKTok缺省参考单价（积分 /千 token）。
//
//来源：cn域实测观测的初值。deepseek-v4.1-flash一次361 prompt（其中
//128命中缓存）+117 completion → credit=0.01，折算约0.021积分/千 token
// （见2026-10-25的 /v1/stats与实测 usage）。
//
//这个常数只在**还没攒够实测样本**时兜底。真实运行中它会被
// notePriceObservation持续覆盖——见 eqvPriceStore。
const eqvDefaultCreditPerKTok =0.021

// eqvMinSamples用实测样本替代缺省常数所需的最小样本数。
//
//为什么不是1：单次观测的舍入误差极大（credit只报到0.01），一次478
// token的请求四舍五入能偏出50%以上。攒够20次才让实测值生效，避免
//面板数字在头几次请求里剧烈跳动。
const eqvMinSamples =20

// eqvPriceStore token→credit单价的自适应估计器。
//
//只统计 WorkBuddy系（cn/global）的请求：只有它们同时给 token和 credit，
//是唯一能反推单价的数据源。qoder/trae的观测对推导单价**零信息量**
// （没有 credit那一侧），混进来只会把单价拉向0。
type eqvPriceStore struct {
	mu sync.Mutex
	tokens int64 //累计 token（prompt + completion）
	credit float64 //累计积分
	samples int //累计观测次数

	// perModel按模型分别估计（不同模型单价差异极大，混算会让
	//便宜模型补贴贵模型，横向比较失去意义）。
	perModel map[string]*eqvPriceSample
}

// eqvPriceSample单个模型的单价累计观测。
type eqvPriceSample struct {
	tokens int64
	credit float64
	samples int
}

var eqvPrices = &eqvPriceStore{perModel: make(map[string]*eqvPriceSample)}

// notePriceObservation用一次真实观测更新单价估计器。
//
//调用方（noteEquivPriceObs）已保证 tokens>0 && credit>0，这里不再重复判——
//两层重复判据会让"改错一处没有信号"（见 noteEquivPriceObs注释的注入结论）。
//只留一行除法保护，防将来有别的调用点绕过校验时出现除零。
func (p *eqvPriceStore) notePriceObservation(model string, tokens int64, credit float64) {
	if tokens <=0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.tokens += tokens
	p.credit += credit
	p.samples++
	if p.perModel == nil {
		p.perModel = make(map[string]*eqvPriceSample)
	}
	s, ok := p.perModel[model]
	if !ok {
		s = &eqvPriceSample{}
		p.perModel[model] = s
	}
	s.tokens += tokens
	s.credit += credit
	s.samples++
}

// creditPerKTok返回 (积分/千token,是否来自实测样本)。
//
//先试该模型的实测单价；模型样本不足时退回全池实测；再不够退回缺省常数。
//逐级回退而不是一律用全池：同一模型的价格是稳定的，用同模型观测最准。
func (p *eqvPriceStore) creditPerKTok(model string) (float64, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if s, ok := p.perModel[model]; ok && s != nil &&
		s.samples >= eqvMinSamples && s.tokens >0 && s.credit >0 {
		return s.credit / (float64(s.tokens) /1000.0), true
	}
	if p.samples >= eqvMinSamples && p.tokens >0 && p.credit >0 {
		return p.credit / (float64(p.tokens) /1000.0), true
	}
	return eqvDefaultCreditPerKTok, false
}

// fillEquivCredit给一次请求算等价积分。
//
//优先级：
//
//	①上游给了 credit → **直接用上游值**。这时"等价"和"真实"是同一个数，
//	   没必要再用估算去覆盖一个更权威的观测。
//	②没有 credit但知道 token →按参考单价折算，并标记为估算。
//	③两者都没有 →什么都不写（保持零值 + equivFromObs=false）。
//	   **不伪造**：既没积分也没 token的请求（如 codearts当前状态），
//	   它的"等价花费"是**未知**，不是0。
//
//注意这里不读 s.hasUsage作为唯一开关：qoder/trae的 hasUsage目前是
// false（见3.18的另一个修复），但它们的 token是真实存在的。
//判据用「有没有 token数」而不是「有没有 usage事件」——前者才是这个
//函数真正需要的东西（单一真源：用需求本身的判据，不用代理指标）。
func fillEquivCredit(s *chatStat) {
 if s == nil {
 return
 }
 //①上游原文优先。这时"等价"和"真实"是同一个数。
 if s.hasCredit && s.credit >0 {
 s.equivCredit = s.credit
 s.equivFromObs = true
 return
 }
 //★3.34：qoder/trae/codearts **不折算等价积分**。
 //
 //原因（用户实测质疑后查证）：等价积分的单价只能从 cn/global 反推
 //——那是唯一"同时给 token和 credit"的域。但 cn/global 的 token是
 //**上游的计费依据**（credit 按 token 线性扣），而 qoder/trae 的 token
 //只是用量统计：它们的真实限制是「每日次数」或「积分包」，与 token
 //没有换算关系。
 //
 //拿 cn 的单价去折 qoder 的 token，得出的数字不是"估算"，是**凭空造**。
 //实测证据：trae/qoder 合计 338万 token被折成 40,748 等价积分，
 //而同期 cn/global 真实积分消耗只有 5,190 —— 虚高 7.8 倍。
 //把这种数字画到"总花费"上，只会误导"我到底花了多少"。
 //
 //纪律：**单位不同就不能共用一个分母**（3.29已为额度条定过这条），
 //等价积分本质是"跨域同量纲"，同样适用。
 //没有真实积分的域，就如实显示"无积分量纲"，不编一个数。
 if !equivCreditEligible(s.model) {
 s.equivCredit =0
 s.equivFromObs = false
 return
 }
 //②按 token折算（仅 cn/global）。
 tok := int64(s.prompt) + int64(s.toks)
 if s.toks <0 {
 tok = int64(s.prompt) // completion缺失时只用 prompt，不猜
 }
 if tok <=0 {
 return //③无从计算
 }
 rate, observed := eqvPrices.creditPerKTok(s.model)
 s.equivCredit = float64(tok) /1000.0 * rate
 s.equivFromObs = observed
}

// equivCreditEligible报告某模型是否该参与等价积分折算。
//
//只放行"上游会给 credit"的域（cn/global）。判据用域前缀而不是
//"有没有 credit字段"——因为 qoder/trae 的请求**永远不会有** credit，
//用字段判会导致它们偶尔有值时被误纳入，口径不统一。
func equivCreditEligible(model string) bool {
 i := strings.IndexByte(model, ':')
 if i <=0 {
 return false
 }
 realm := model[:i]
 return realm == "cn" || realm == "global"
}

// noteEquivPriceObs把一次「能反推单价」的观测喂给单价估计器（3.18）。
//
// ──判据只在这里，不再有第二层重复 ────────────────────────────────────
//
//反推单价需要**同时**具备 token与 credit两侧。四域里只有 cn/global满足：
// qoder/trae有 token无 credit（缺右半边），codearts连 token都没解析。
//
//★为什么把判据从 notePriceObservation里搬到这里（单一真源）：
//原先两层都判（这里判 hasCredit、那边判 credit<=0）。反向注入时发现
//**只去掉一层测试不会红** ——另一层兜住了。两层并行意味着"改错一处不会有
//信号"，将来有人删掉其中一处时，谁也不知道那处到底在挡什么。
//现在判据只此一处，notePriceObservation只负责累加。
//
//为什么用 hasCredit而不是「model前缀是 cn/global」：
//前者是需求本身（有 credit才能算比率），后者是代理指标。将来若 codearts
//也开始上报 credit，这里自动纳入，不必回来改名单。
func noteEquivPriceObs(s *chatStat) {
	if s == nil || !s.hasCredit || s.credit <=0 {
		return
	}
	tok := int64(s.prompt) + int64(s.toks)
	if s.toks <0 {
		tok = int64(s.prompt) // completion缺失时只用 prompt，不猜
	}
	if tok <=0 {
		return
	}
	eqvPrices.notePriceObservation(s.model, tok, s.credit)
}

// EquivPriceInfo当前单价口径（供 /v1/stats让面板解释"这个数怎么来的"）。
type EquivPriceInfo struct {
	// CreditPerKTok当前生效的参考单价（积分/千token）。
	CreditPerKTok float64 `json:"credit_per_ktok"`
	// Source "observed"（实测累计）| "default"（缺省常数）。
	Source string `json:"source"`
	// Samples累计观测次数（source=default时说明还差多少）。
	Samples int `json:"samples"`
	// MinSamples生效所需样本数。
	MinSamples int `json:"min_samples"`
}

// EquivPriceSnapshot导出当前单价口径。
func EquivPriceSnapshot() EquivPriceInfo {
	eqvPrices.mu.Lock()
	samples := eqvPrices.samples
	eqvPrices.mu.Unlock()

	rate, observed := eqvPrices.creditPerKTok("")
	src := "default"
	if observed {
		src = "observed"
	}
	return EquivPriceInfo{
		CreditPerKTok: rate,
		Source: src,
		Samples: samples,
		MinSamples: eqvMinSamples,
	}
}
