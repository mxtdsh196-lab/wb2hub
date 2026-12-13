package server

import (
	"strings"

	rl "workbuddy2api/internal/realm"
)

// resolveModel解析模型名协议（PLAN D6 +各域扩展）：
//
//	分布式前缀： "[realm:]model"
//
//取第一个 ":"，前段恰为已知 realm才剥离；否则视为裸名，realm=cn、bare=原串。
//大小写敏感（前缀必须是精确的小写枚举）。bare即出站/选号/账本使用的裸模型名。
//
// ★3.80：这份白名单**必须与 auth.isBuiltinRealm同步**。
//
//漏一个域的后果极隐蔽：`xiaohuanxiong:sn-minimax-m4`会被解析成
// realm="cn" + bare="xiaohuanxiong:sn-minimax-m4"，于是去 CN池里选号 ——
//表现是「明明有号却返回503 no_healthy_account」，而账号状态看起来完全健康。
//3.79加两个新域时就撞上了这个坑。
//
//为什么不直接调 auth.isBuiltinRealm：那个是内部函数，且 resolveModel在
//每个请求的热路径上。两处都是几行常量，同步成本低，但**必须记得同步**。
func resolveModel(model string) (realm, bare string) {
	idx := strings.IndexByte(model, ':')
	if idx <0 {
		return "cn", model
	}
	prefix := model[:idx]
	// ★3.80：清单已收敛到 internal/realm（唯一真源）。
	//
	//漏一个域的后果极隐蔽：`xiaohuanxiong:sn-minimax-m4`会被解析成
	//realm="cn" + bare="xiaohuanxiong:sn-minimax-m4"，于是去 CN池里选号 ——
	//表现是「明明有号却返回503 no_healthy_account」，而账号状态看起来完全健康。
	//
	//注意 import用了别名 rl：本函数的两个返回值就叫 realm/bare，
	//直接 import realm会遮蔽包名导致编译失败。
	if rl.IsBuiltin(prefix) {
		return prefix, model[idx+1:]
	}
	return "cn", model
}

// ResolveModel 是 resolveModel 的导出面（跨包调用）。
func ResolveModel(model string) (realm, bare string) { return resolveModel(model) }
