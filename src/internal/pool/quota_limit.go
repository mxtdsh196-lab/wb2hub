// quota_limit.go额度上限的口径：基准值、容差、动态参考值、手动覆盖（3.27）。
//
// ──为什么需要这个文件（3.27的起点）────────────────────────────────────
//
//3.21~3.26的做法是「撞6004那一刻的窗口累计 ≈该模型上限」。实测三次
//都不可靠，每次错法还不一样：
//
// ·某账号只用了百万量级就撞墙（截图显示「合计上限 /已用量
// /100%」——三个数字三个口径，自相矛盾）；
// ·另一账号用了数千万没撞墙；
// ·两者窗口起点还不一样（一个剩1.2h、一个剩23h），累计值根本不可比。
//
//而用户给了权威数值：**CodeBuddy / WorkBuddy每账号200M token**（5个号
//合计约1B，实测在900M左右触发限额）。有了它就不该再靠撞墙猜。
//
// ──三层口径（优先级从高到低）──────────────────────────────────────────
//
//	manual →用户手填的数字，直接当上限，谁也别覆盖
//	dynamic →最近5次429参考值的平均（在容差内才采信）
//	fixed →恒定200M（默认）
//
// 「参考值」=撞429那一刻该 (账号,模型)在当前窗口内的累计用量。
//
// ──容差的作用 ────────────────────────────────────────────────────────
//
//实测值落在 [基准-tol,基准+tol]内 →差异只是测量误差，仍用基准（不写
//怪数字进账本）。tol默认10M。
//
//超出上沿（>基准+tol）→采信实测（上游可能调过额度）。
//低于下沿（<基准-tol）→ **丢弃**（那是频率限制，不是额度耗尽）。
package pool

import (
	"sort"
	"sync"
	"time"
)

// QuotaMode额度上限的取值方式。
type QuotaMode string

const (
	// QuotaModeFixed恒定基准值（默认）。
	QuotaModeFixed QuotaMode = "fixed"
	// QuotaModeDynamic取最近 N次429参考值的平均。
	QuotaModeDynamic QuotaMode = "dynamic"
	// QuotaModeManual用户手填，覆盖其它一切。
	QuotaModeManual QuotaMode = "manual"
)

// QuotaLimitConfig额度上限策略（运行期可改，3.27）。
//
//为什么要一个独立的配置对象而不是散在 Pool字段里：面板会改它
// （POST /admin/config的 quota段），而 Pool是选号热路径持有的结构。
//单独一个带锁的小对象，改配置不会和选号抢同一把锁。
type QuotaLimitConfig struct {
	mu sync.RWMutex
	mode QuotaMode
	// base每账号基准额度（token /窗口）。默认 QuotaDefaultPerAccount。
	base int64
	// tolerance容差：实测参考值落在 base±tolerance内时仍用 base。
	tolerance int64
	// manual手动设定的上限（mode=manual时生效）。
	manual int64
	// samples参考值采样窗口大小（取最近几次429）。
	samples int
}

// QuotaPolicyView策略的只读快照（供 /status与面板回显）。
type QuotaPolicyView struct {
	Mode QuotaMode `json:"mode"`
	Base int64 `json:"base"`
	Tolerance int64 `json:"tolerance"`
	Manual int64 `json:"manual,omitempty"`
	Samples int `json:"samples"`
}

// NewQuotaLimitConfig用默认值构造策略。
//
//默认 fixed +200M +容差10M +采样5次，即「什么都不配」时的行为
//与用户给的权威数值一致。
func NewQuotaLimitConfig() *QuotaLimitConfig {
	return &QuotaLimitConfig{
		mode: QuotaModeFixed,
		base: QuotaDefaultPerAccount,
		tolerance: QuotaDefaultTolerance,
		samples: QuotaDefaultSamples,
	}
}

// Set整体替换策略（面板保存时调）。非法值回落到当前值，不报错——
//配置错误不该让网关起不来。
func (c *QuotaLimitConfig) Set(mode QuotaMode, base, tolerance, manual int64, samples int) {
	if c == nil {
		return
	}
	switch mode {
	case QuotaModeFixed, QuotaModeDynamic, QuotaModeManual:
	default:
		mode = QuotaModeFixed
	}
	if base <=0 {
		base = QuotaDefaultPerAccount
	}
	if tolerance <0 {
		tolerance =0
	}
	if samples <=0 {
		samples = QuotaDefaultSamples
	}
	//采样窗口过大会让「上游调额」反应太慢，过小则被单次异常带偏。
	if samples >50 {
		samples =50
	}
	c.mu.Lock()
	c.mode = mode
	c.base = base
	c.tolerance = tolerance
	c.manual = manual
	c.samples = samples
	c.mu.Unlock()
}

// View返回策略快照。
func (c *QuotaLimitConfig) View() QuotaPolicyView {
	if c == nil {
		return QuotaPolicyView{
			Mode: QuotaModeFixed,
			Base: QuotaDefaultPerAccount,
			Tolerance: QuotaDefaultTolerance,
			Samples: QuotaDefaultSamples,
		}
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return QuotaPolicyView{
		Mode: c.mode,
		Base: c.base,
		Tolerance: c.tolerance,
		Manual: c.manual,
		Samples: c.samples,
	}
}

// resolve按当前策略算出「单账号在该模型上的额度上限」。
//
// refs是该 (域,模型)下各账号上报的参考值（撞429时的窗口累计）。
//单账号的参考值不直接当上限 ——见文件头「为什么」，要点是各号窗口
//进度不同，累计值不可比，必须横向对齐后再定标。
func (c *QuotaLimitConfig) resolve(realm string, refs []int64) int64 {
	if c == nil {
		return QuotaDefaultPerAccount
	}
	// ★3.28：基准备额**按域取**，不能全局一个常量。
	//
	//五个域的计量单位不同（见 quota_realm.go的配额表）：cn/global是
	//200M token、codearts是5M token、qoder按「每日次数」、trae按「请求次数」。
	//旧版所有域共用200M，于是 qoder显示「已用3.5M /额度200M」——
	//分子分母来自两个不同的域，那个百分比没有意义（用户实测质疑过）。
	//
	//domainBase==0表示该域**没有可用的 token分母**（qoder/trae）：
	//此时直接返回0，由调用方把 Percent留空、面板显示「仅已用量」。
	domainBase := DefaultLimitForRealm(realm)
	if domainBase ==0 && c.mode != QuotaModeManual {
		return 0
	}
	c.mu.RLock()
	mode, tol, manual, samples := c.mode, c.tolerance, c.manual, c.samples
	c.mu.RUnlock()

	switch mode {
	case QuotaModeManual:
		if manual >0 {
			return manual
		}
		//手填值非法（0或负）→落回基准，不让面板显示0分母。
		return domainBase
	case QuotaModeFixed:
		return domainBase
	}

	// dynamic：取最近 samples个参考值的平均。
	refs = trimRefs(refs, samples)
	if len(refs) ==0 {
		return domainBase
	}
	avg := averageOf(refs)
	//容差内 →差异是测量误差，用基准（避免账本里出现197M这种怪数字）。
	if avg >= domainBase-tol && avg <= domainBase+tol {
		return domainBase
	}
	//超出上沿 →采信实测。
	if avg > domainBase+tol {
		return avg
	}
	//低于下沿 →这是频率限制不是额度耗尽，丢弃。
	return domainBase
}

// trimRefs取最近 n个参考值（refs追加顺序为旧→新）。
func trimRefs(refs []int64, n int) []int64 {
	if n <=0 || len(refs) ==0 {
		return nil
	}
	if len(refs) <= n {
		return refs
	}
	return refs[len(refs)-n:]
}

// averageOf参考值的平均（忽略非正值）。
func averageOf(refs []int64) int64 {
	var sum, cnt int64
	for _, r := range refs {
		if r >0 {
			sum += r
			cnt++
		}
	}
	if cnt ==0 {
		return 0
	}
	return sum / cnt
}

// ──窗口边界（12:00 CST口径，3.27）─────────────────────────────────

// quotaZone额度窗口的时区（固定 UTC+8）。
//
//不 import server包的 cstZone：pool是更底层，不该反向依赖 server。
var quotaZone = time.FixedZone("CST",8*3600)

// quotaDayAnchorHour每日额度重置的整点（小时，UTC+8）。
//
//用户实测：不触发429时，用量在**每天中午12点**归零。
const quotaDayAnchorHour =12

// windowStartFor算出 now所在窗口的起点。
//
// ──规则（用户2026-10-25明确）────────────────────────────────────────
//
//	没撞429 →今天12:00（到明天12:00自动归零）
//	撞了429，重置未到 →今天12:00（到重置时刻归零）
//	撞了429，重置已过 →那次重置时刻（从重置时刻重新计）
//
//最后一条保证：12:00之后才触发的429，统计口径天然不含12:00之前
//的用量（起点就是12:00）。
//
// upstreamReset是上游429文案给的 reset_at（零值 =没解析到）。
func windowStartFor(now time.Time, upstreamReset time.Time) (start, end time.Time) {
	//先算「最近的12:00边界」：今天12:00之前 →昨天12:00起。
	local := now.In(quotaZone)
	anchor := time.Date(local.Year(), local.Month(), local.Day(),
		quotaDayAnchorHour,0,0,0, quotaZone)
	if local.Before(anchor) {
		anchor = anchor.AddDate(0,0, -1)
	}
	start = anchor
	end = anchor.AddDate(0,0,1)

	//上游给了重置时刻，且它就是「下一次重置」→用它校正终点。
	//
	//判据是 reset在 now之后且比下一个12:00更早：那种情况下
	//说明额度是被这次撞墙提前打断的，真正的窗口边界是 reset。
	if !upstreamReset.IsZero() && upstreamReset.After(now) && upstreamReset.Before(end) {
		end = upstreamReset
		//起点仍取最近12:00：撞墙前那段用量本来就该算进本窗口。
		// （reset晚于某个12:00时，那段量从那个12:00起算，正确。）
	}
	return start, end
}

// rollWindowIfDue若 now已越过 end，把窗口滚到下一个周期。
//
//调用方须持有 p.mu。返回是否发生了滚动。
func (u *quotaUsage) rollWindowIfDue(now time.Time) bool {
	if u == nil || u.WindowEnd.IsZero() || now.Before(u.WindowEnd) {
		return false
	}
	start, end := windowStartFor(now, time.Time{})
	u.WindowStart = start
	u.WindowEnd = end
	u.Tokens =0
	u.Requests =0
	//参考值采样**不清**：它是模型的属性（历史撞墙记录），
	//跨窗口保留才能做动态平均。
	return true
}

// noteRef追加一个429参考值（调用方须持有 p.mu）。
//
//只保留最近 quotaRefKeep个：更旧的对「当前额度」没有参考意义，
//而且上游调额后旧值会拖偏平均。
func (u *quotaUsage) noteRef(tokens int64) {
	if u == nil || tokens <=0 {
		return
	}
	u.Refs = append(u.Refs, tokens)
	if len(u.Refs) > quotaRefKeep {
		u.Refs = u.Refs[len(u.Refs)-quotaRefKeep:]
	}
}

// quotaRefKeep参考值最多保留多少个（比采样窗口大，留余量给将来调窗口）。
const quotaRefKeep =20

// sortRefs排序参考值（快照用，不影响原切片）。
func sortRefs(refs []int64) []int64 {
	out := make([]int64, len(refs))
	copy(out, refs)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
