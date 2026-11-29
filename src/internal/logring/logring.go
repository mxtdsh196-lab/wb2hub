// Package logring 固定容量的结构化日志环形缓冲（并发安全，实现 io.Writer）。
//
// main 把 log 包输出经 io.MultiWriter 镜像进来，手机面板 GET /admin/logs
// 读取快照；超出容量的旧行按 FIFO 淘汰。
//
// 每行入环时按前缀规则归类频道（chat=对话请求表格行 / task=任务动作 /
// sys=系统与其它），面板日志视图按频道筛选——对话流量大时任务结果不被冲掉。
package logring

import (
	"regexp"
	"strings"
	"sync"
	"time"
)

// 日志频道。
const (
	ChChat = "chat"
	ChTask = "task"
	ChSys  = "sys"
)

// LogEntry 单条日志（时间戳取写入时刻；log 包行的行首日期时间已被剥离）。
type LogEntry struct {
	TS   time.Time `json:"ts"`
	Ch   string    `json:"ch"`
	Text string    `json:"text"`
}

// taskPrefixes 任务动作日志的行首标识（scheduler 与本仓库既有口径）。
//
// 逐项来源：
//   - checkin / travel / activity / keepalive / user-resource / scheduled / wakeup
//     —— internal/scheduler/scheduler.go、travel.go 的 log.Printf 行首词；
//   - school / blackcat / cat / streak / lottery —— school.go 与猫猫旅行脚本任务；
//   - panel: —— 本仓库新增的管理端点（admin_ops.go / admin_panel.go）打的运维动作。
var taskPrefixes = []string{
	"checkin ", "travel ", "activity ", "keepalive ", "user-resource ",
	"school ", "blackcat ", "cat ", "streak", "lottery",
	"scheduled ", "wakeup ",
	"panel:",
}

// chatPrefix 对话请求表格行的行首（server/logging.go logChatRow）。
const chatPrefix = "| #"

// tsPrefixRe log 包默认 flags（日期 时间）产生的行首时间戳。
var tsPrefixRe = regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} `)

// logDecorateRe 剥离 log 行首的「级别前缀 + 可选 [pkg] 标签」装饰。
//
// 本仓库 server 层大量使用 "WARN: [server] ..." / "ERR: [server] ..." 形态，
// scheduler 则是裸的 "checkin ..."，两者都要能判到任务词。仅用于频道判定，
// 不改写入文本（原始行完整保留，排障不受影响）。
var logDecorateRe = regexp.MustCompile(`^(?:(?:WARN|ERR|ERROR|INFO|DEBUG|TRACE):\s*)?(?:\[[a-zA-Z0-9_.-]+\]\s*)?`)

// classifyLine 按行首特征归类频道。
//
// 判定顺序：chat 表格 → 任务动作前缀 → 其余 sys。判定前先剥「级别 + [pkg]」
// 装饰，避免 "WARN: [server] checkin ..." 这类复合行被误归 sys。
func classifyLine(line string) string {
	if strings.HasPrefix(line, chatPrefix) {
		return ChChat
	}
	stripped := logDecorateRe.ReplaceAllString(line, "")
	for _, p := range taskPrefixes {
		if strings.HasPrefix(stripped, p) {
			return ChTask
		}
	}
	return ChSys
}

// Ring 日志环形缓冲。
type Ring struct {
	mu      sync.Mutex
	entries []LogEntry
	cap     int
}

// NewRing 构建容量为 capacity 的日志环（非正值回退 500）。
func NewRing(capacity int) *Ring {
	if capacity <= 0 {
		capacity = 500
	}
	return &Ring{cap: capacity}
}

// Write 按 \n 切分入环（实现 io.Writer）。空行丢弃；超容量淘汰最旧行。
//
// 始终返回 len(p), nil：作为 MultiWriter 的一环，永不阻塞也不报错——
// 日志镜像失败绝不该影响业务写入。
func (r *Ring) Write(p []byte) (int, error) {
	n := len(p)
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, line := range strings.Split(strings.TrimRight(string(p), "\r\n"), "\n") {
		if line == "" {
			continue
		}
		text := tsPrefixRe.ReplaceAllString(line, "")
		r.entries = append(r.entries, LogEntry{TS: now, Ch: classifyLine(text), Text: text})
		if overflow := len(r.entries) - r.cap; overflow > 0 {
			r.entries = r.entries[overflow:]
		}
	}
	return n, nil
}

// Snapshot 按写入顺序返回缓冲内全部条目（拷贝，调用方可安全持有）。
func (r *Ring) Snapshot() []LogEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]LogEntry, len(r.entries))
	copy(out, r.entries)
	return out
}

// SnapshotSince 返回序号 > since 的条目及其最大序号，供面板增量轮询。
//
// 序号即缓冲内位置（写入序），调用方只需回传上次的 next 即可拿到新增行。
// 环满淘汰会让序号发生位移，此时 since 落在已淘汰区间——用「从头返回」兜底，
// 宁可重复渲染也不能漏行（漏行在排障场景比重复更致命）。
func (r *Ring) SnapshotSince(since int, ch string) ([]LogEntry, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	start := since
	if start < 0 || start > len(r.entries) {
		start = 0
	}
	out := make([]LogEntry, 0, len(r.entries)-start)
	for _, e := range r.entries[start:] {
		if ch != "" && e.Ch != ch {
			continue
		}
		out = append(out, e)
	}
	return out, len(r.entries)
}

// Len 返回当前缓冲条目数（面板可据此估算）。
func (r *Ring) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.entries)
}
