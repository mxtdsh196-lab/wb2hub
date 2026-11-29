package server

import "strings"

// resolveModel 解析模型名协议（PLAN D6 + codearts/trae/qoder 域扩展）：
//
//	分布式前缀： "[realm:]model"
//
// 取第一个 ":"，前段恰为 "cn"/"global"/"codearts"/"trae"/"qoder"/"minimax"才剥离；否则视为
// 裸名，realm=cn、bare=原串。大小写敏感（前缀必须是精确的小写枚举）。bare 即出站/
// 选号/账本使用的裸模型名。codearts（华为 CodeArts Agent）、trae（字节 Trae）、
// qoder（阿里 Qoder）均为 WB2Hub 扩展域（同池不同上游）。
//
// 导出为 ResolveModel（cmd/server/main.go 粘性闭包需要），包内简写 resolveModel。
func resolveModel(model string) (realm, bare string) {
	idx := strings.IndexByte(model, ':')
	if idx < 0 {
		return "cn", model
	}
	prefix := model[:idx]
	if prefix != "cn" && prefix != "global" && prefix != "codearts" && prefix != "trae" && prefix != "qoder" && prefix != "minimax" && prefix != "monkeycode" && prefix != "monkeycode-intl" && prefix != "qoder-intl" {
		return "cn", model
	}
	return prefix, model[idx+1:]
}

// ResolveModel 是 resolveModel 的导出面（跨包调用）。
func ResolveModel(model string) (realm, bare string) { return resolveModel(model) }
