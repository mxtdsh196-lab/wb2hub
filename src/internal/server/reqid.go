// reqid.go — 请求 ID 与溯源（B4，2.86）。
//
// ═══════════════════════════════════════════════════════════════════════
// 为什么需要这个（来自真实排障痛点）
// ═══════════════════════════════════════════════════════════════════════
//
// 用户两次报 401，我都只能靠"时间点 + 逐条比对"去猜是哪次请求：
//   · 第一次：客户端明明填了 key，日志却收到另一把 —— 无法证明"是哪一次"
//   · 第二次：朋友的错误体根本不是本网关格式 —— 只能靠搜源码排除
//
// 如果每个请求带一个 ID，并把这个 ID 同时写进
//   ① 响应头 X-Request-Id（客户端可拿到）
//   ② 所有日志行（网关侧可查）
//   ③ 错误响应体（用户截图就能对上号）
// 那么"这次请求发生了什么"就是一次查询，而不是一轮猜测。
//
// ═══════════════════════════════════════════════════════════════════════
// 设计取舍
// ═══════════════════════════════════════════════════════════════════════
//
// ① **8 位十六进制**（如 3f7a1c9e），不用 UUID：
//    日志行宽度有限，UUID 会挤掉模型名/账号等更要紧的信息。
//    32 bit 随机在同一秒内的碰撞概率可忽略，且**截图上好看**。
//
// ② **允许客户端指定**（X-Request-Id 请求头）：
//    客户端若已自带追踪 ID，沿用它比另发一个更有用（能把两端日志串起来）。
//    但要**校验格式**（只接受 8..64 位 hex/字母数字），否则恶意超长值会污染日志。
//
// ③ **不落盘、不入库**：ID 只在内存里活一次请求。持久化没有收益 ——
//    排障靠的是"日志里有这个 ID"，不是"能查历史 ID"。
package server

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"regexp"
	"strings"
)

// reqIDHeader 请求 ID 的 HTTP 头名（请求/响应同用）。
const reqIDHeader = "X-Request-Id"

// reqIDPattern 允许客户端自带的 ID 形态：4..64 位的字母数字与 - _ .
//
// 为什么要限制：ID 会被写进日志行。若允许任意字符串，
// 客户端可以塞换行符伪造日志行，或塞 10KB 内容撑爆日志环。
var reqIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{4,64}$`)

// newRequestID 生成 8 位十六进制 ID（4 字节随机）。
//
// crypto/rand 而非 math/rand：ID 会出现在日志与响应里，
// 可预测的 ID 让人能"伪造"一条不存在的请求记录去误导排障。
// 这里对安全性的要求不高，但用 crypto 也不慢（每次 4 字节）。
func newRequestID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand 在读失败时几乎不可能发生；真发生了也不能返回空
		// （空 ID 会让"有无 ID"这件事失去意义），用一个固定标记区分。
		return "00000000"
	}
	return hex.EncodeToString(b[:])
}

// requestID 取本次请求的 ID：优先沿用客户端给的，否则新生成。
//
// 同时会把它写进响应头 —— 调用方（handler）不必再自己 SetHeader。
func requestID(w http.ResponseWriter, r *http.Request) string {
	id := ""
	if r != nil {
		id = strings.TrimSpace(r.Header.Get(reqIDHeader))
	}
	if !reqIDPattern.MatchString(id) {
		id = newRequestID()
	}
	if w != nil {
		// ★ 必须在任何 WriteHeader/Write 之前 Set，否则头已发出、不生效。
		//   本函数在所有 handler 的最开头调用，满足这个约束。
		w.Header().Set(reqIDHeader, id)
	}
	return id
}
