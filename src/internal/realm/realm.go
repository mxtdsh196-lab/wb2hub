// Package realm内置上游域的**唯一真源**（3.80）。
//
// ──为什么需要这个包 ────────────────────────────────────────────────
//
// 「有哪些内置域」这一个事实，此前被复制到了**六处以上**，每加一个域都要
//手工全改，漏一处的症状各不相同、且都很隐蔽：
//
//	漏改处症状
//	────────────────────────────── ──────────────────────────────────
//	realmTotals面板域卡片恒0（2.41 trae/qoder）
//	/admin/overview realm_servable面板灯读不到、恒判不可服务
//	/healthz realm_servable面板顶部看不到新域（3.77两域）
//	/admin/status realm_totals数字过时（3.79）
//	auth.isBuiltinRealm realm被判成 compat实例名（3.79）
//	server.resolveModel模型前缀解析失败 →503 no_healthy_account，
//	而账号状态看起来完全健康（3.80）
//
//全是「加域时忘记某处」的同一种错误。本包把它们收敛成一个 slice，
//其余位置一律引用这里；再配一组守卫测试（realm_guard_test.go）锁死行为。
//
// ──为什么独立成包而不是放 auth ────────────────────────────────────
//
// auth被 pool、server、upstream广泛 import；把域清单放 auth会让
// 「只想查域名」的地方承担整个凭证体系的依赖。本包**零依赖**，谁都能引。
package realm

// builtin所有内置域，**加域只改这一个 slice**。
//
//顺序即面板展示顺序（先核心域，再按引入时间）。改顺序不影响功能，
//但会让面板卡片跳位，非必要不动。
var builtin = []string{
	"cn", "global",
	"codearts",
	"trae",
	"qoder", "qoder-intl",
	"minimax",
	"monkeycode", "monkeycode-intl",
	"xiaohuanxiong", "lobsterai",
}

// loginSettable SetRealmForLogin允许写入的域。
//
// ★为什么不直接用 Builtin：`codearts`是内置域，但它的登录路径**不走**
// SetRealmForLogin（走 AK/SK导入，自己设 realm）。历史白名单就不含它，
//且被 TestSetRealmForLoginStillRejectsGarbage之类的测试锁着。
//
//所以这里必须显式列出「与 Builtin的差集」，而不是简单复用 ——否则
//会静默放开一个本该被拒的入口。
var loginSettable = []string{
	"cn", "global", "trae",
	"qoder", "qoder-intl",
	"minimax",
	"monkeycode", "monkeycode-intl",
	"xiaohuanxiong", "lobsterai",
}

// All返回所有内置域（副本，调用方可安全修改）。
func All() []string {
	return append([]string(nil), builtin...)
}

// AllWithOpenAICompat返回内置域 +配置里动态的 openai-compat实例名。
//
//面板域卡片/药丸要的是「实际存在的全部域」，含用户自配渠道。
// names为 nil时等价于 All()。
func AllWithOpenAICompat(names []string) []string {
	out := All()
	for _, n := range names {
		if n == "" || Contains(out, n) {
			continue
		}
		out = append(out, n)
	}
	return out
}

// IsBuiltin报告 r是否内置域。
//
// ★这是判断「内置 vs openai-compat动态实例」的唯一依据。
//漏一个域的后果：realmLocked把它当 compat实例名处理，
//账号的域归属在热加载/重启后可能漂移。
func IsBuiltin(r string) bool {
	for _, x := range builtin {
		if x == r {
			return true
		}
	}
	return false
}

// IsLoginSettable报告 r是否允许经 SetRealmForLogin写入。
func IsLoginSettable(r string) bool {
	for _, x := range loginSettable {
		if x == r {
			return true
		}
	}
	return false
}

// Contains报告 slice里是否有 s（小工具，避免各处再写一遍循环）。
func Contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}