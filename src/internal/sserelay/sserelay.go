// Package sserelay SSE（Server-Sent Events）解析与转发（3.83）。
//
// ──为什么独立成包 ──────────────────────────────────────────────────
//
// 同一段 SSE 解析逻辑此前散在**三处**：
//
//	internal/xiaohuanxiong/chat.go   ReadSSE
//	internal/lobsterai/chat.go       ReadSSE → stream.go 的 readSSEImpl
//	internal/server/raw_openai_sse.go relayRawSSE 里的 bufio.Scanner
//
// 三份几乎逐字相同（Scanner + 4MB buffer + event/data 累积 + 空行分帧），
// 改一处忘两处是迟早的事。现在统一到这里：
//
//	各域只负责"读事件后怎么处理"（业务），
//	本包只负责"怎么把字节流切成事件"（协议）。
//
// 零依赖（仅标准库），任何包都能引用。
package sserelay

import (
	"bufio"
	"io"
	"strings"
)

// Event 一个 SSE 事件。
type Event struct {
	// Name event: 字段的值（可能为空）。
	Name string
	// Data data: 字段的值；多行 data 以 \n 连接。
	Data string
}

// bufferInit / bufferMax Scanner 缓冲初值与上限。
//
// 4MB 不是随手写的：实测小浣熊单条 reasoning 帧超过 40KB，
// 默认 64KB 余量太小；再大的上限也只是内存上界，不预分配。
const (
	bufferInit = 64 * 1024
	bufferMax  = 4 * 1024 * 1024
)

// Read 逐事件读取 SSE 流，对每个完整事件调用 fn。
//
// fn 返回 error 时立即停止并把该错误传回（例如客户端断连）。
// 流结束时若还有未分帧的最后一个事件，也会回调一次。
//
// 行为与原先三份实现一致：
//   - ":" 开头是心跳注释，跳过
//   - "event:"/"data:" 字段值去掉一个前导空格
//   - 空行 = 事件边界
//   - 多行 data 用 \n 拼接（SSE 规范）
func Read(r io.Reader, fn func(Event) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, bufferInit), bufferMax)
	var cur Event
	has := false
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if has {
				if err := fn(cur); err != nil {
					return err
				}
				cur = Event{}
				has = false
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue // 心跳
		}
		field, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		val = strings.TrimPrefix(val, " ")
		switch field {
		case "event":
			cur.Name = val
			has = true
		case "data":
			if cur.Data != "" {
				cur.Data += "\n"
			}
			cur.Data += val
			has = true
		}
	}
	if has {
		if err := fn(cur); err != nil {
			return err
		}
	}
	return sc.Err()
}