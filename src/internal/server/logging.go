// logging.go 请求级表格日志：每个 /v1/chat/completions 请求结束后打印一行到 stdout。
package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"workbuddy2api/internal/logfmt"
)

// chatSeq 进程级请求序号。
var chatSeq atomic.Int64

// chatLogEnabled 聊天表格日志总开关。生产恒 true；
// 测试包经 TestMain 置 false 关闭 stdout 噪音，需要断言行输出的测试用 withChatLog 临时开启（R5）。
//
// ⚠️ 用 atomic 而非裸 bool：本值由**请求处理 goroutine** 在每次 chat 请求出口读取
// （见 logChatRow），而测试会在别的 goroutine 里改它。裸 bool 属数据竞争——
// 当前只因没有并行用例同时走 chat 路径而侥幸不报，任何人加一个 t.Parallel()
// 覆盖 chat 的测试就会让 -race 炸掉。这里直接消除该隐患。
var chatLogEnabled atomic.Bool

func init() { chatLogEnabled.Store(true) }

// setChatLogEnabled 设置总开关（供测试与 TestMain）。
func setChatLogEnabled(on bool) { chatLogEnabled.Store(on) }

// chatStat 单个 chat 请求的日志统计；handler 挂 defer，请求出口后落一行。
type chatStat struct {
	start  time.Time
	model  string
	mode   string // "stream" | "sync"
	uid    string // 完整 uid，展示时只取前 8 位
	nick   string // 账号昵称（auth.Auth.Nickname，登录时落盘）；空则只显示 uid8
	ttfb   time.Duration
	toks   int // <0 表示 usage 缺失 → 显示 "-"
	status int

	// metrics 采集字段（供 /v1/stats 聚合）：全部来自上游 usage，缺失时保持零值
	// 并由 hasUsage 区分「缺观测」与「显式 0」——与成本账本同一纪律。
	hasUsage  bool
	prompt    int
	cacheHit  int
	cacheMiss int
	cacheWr   int
	credit    float64
	hasCredit bool

	// ★3.18：**等价计量**（等价积分）。
	//
	// ──为什么需要第三个量纲 ──────────────────────────────────────
	//
	//实测四域上游的 usage口径根本不同（2026-10-25逐域打真机确认）：
	//
	//	cn usage.credit=0.01 + token全量 ←有积分
	//	global usage.credit + token全量 ←有积分
	//	qoder **无 credit字段**，只有 token ←无积分
	//	trae **无 credit字段**，只有 token ←无积分
	//	codearts **连 usage都没解析**（chatRaw无该字段）
	//
	//于是"总积分"那个数只反映 WorkBuddy两域的活动，qoder/trae全记0 ——
	//看着像"没花钱"，实际是**没有这个量纲**。混在一列里就是把「没测到」
	//和「测得0」画成同一个0，这正是 metrics.go头部纪律点名禁止的事。
	//
	//修法不是给 qoder/trae编一个 credit（那是伪造上游数据），而是引入一个
	// **全平台同量纲的等价计量**：按 token折算出"如果走 cn计费会花多少积分"。
	//它只用于跨域横向比较，绝不写进 credit字段（那个字段必须保持上游原文）。
	//
	//单价来自 cn域实测观测（见 equivCredit注释），不是拍脑袋的汇率。
	equivCredit float64
	// equivFromObs本次等价积分是否来自**实测**（false =用了缺省单价，属估算）。
	//面板据此决定是否标注"估"。
	equivFromObs bool

	// apiKey本次请求命中的**附加** key（2.67多 key）；主 key/不鉴权时为空。
	//在 done()里据此把 token用量记到该 key的当日额度上。
	apiKey string

	logged bool
}

// newChatStat 以请求进入 handler 的时刻为起点构造统计对象；toks 默认 -1（usage 缺失）。
func newChatStat(now time.Time, body []byte, stream bool) *chatStat {
	mode := "sync"
	if stream {
		mode = "stream"
	}
	return &chatStat{start: now, model: parseModelFromBody(body), mode: mode, toks: -1}
}

// done 幂等落一行表格日志，并把本次请求记入 metrics 聚合（/v1/stats 数据源）。
//
// 单一埋点：流式 / 非流式 / 各类错误路径最终都汇到此处，故 metrics 天然覆盖全路径，
// 不需要在每个 return 前重复记账（重复记账反而会漏分支或双计）。
func (s *chatStat) done() {
	if s.logged {
		return
	}
	s.logged = true
	total := time.Since(s.start)
	logChatRow(s.ttfb, total, s.model, s.mode, s.uid, s.nick, s.status, s.toks)
	recordChatMetric(s, total)
	// ★3.28：把本次用量记进 (账号,模型)额度账本 —— **在这里统一做**。
	//
	// ──为什么必须放在 done()而不是各域 handler ──────────────────
	//
	//3.21建账本时只在 cn/global那两条路径上调了 NoteQuotaUsage，结果
	//qoder / trae / codearts三个域的用量**从来没进过账本** ——
	//表现就是「模型广场里只有 workbuddy的模型有额度条，其它域空白」。
	//
	//那三个域各有自己的 handler，但它们的 chatStat都由主 handler传进来、
	//也都在主 handler里 defer st.done()。所以 done()是唯一的公共汇合点：
	//放这里 =一处覆盖五个域 /流式与非流式 /成功与错误全部路径，
	//与 metrics的埋点纪律完全一致（重复埋点反而会漏分支或双计）。
	//
	//判据用 hasUsage：没观测到 token就不知道用了多少，记0会让进度条
	//永远显示「没怎么用」，比不显示更误导。
	//
	//模型名要转成**裸名**：账本按 (账号,裸名)建键，而 s.model是客户端
	//传来的带前缀名（global:xxx）。不转的话模型广场按 id查不到。
	if s.hasUsage && s.uid != "" {
		if _, bare := resolveModel(s.model); bare != "" && bare != "-" {
			tokens := int64(s.prompt) + int64(s.toks)
			// toks<0是「观测缺失」哨兵；此时只记 prompt部分，不把负值记进去。
			if s.toks <0 {
				tokens = int64(s.prompt)
			}
			if tokens >0 {
				noteQuotaUsageForStat(s.uid, bare, tokens)
			}
		}
	}
	// 多 key 记账（2.67）：把本次 token 用量记到命中的附加 key 的当日额度上
	// 放在 done() 里 = 覆盖流式/非流式/错误全部路径（与 metrics 同一埋点纪律）。
}

// chatStatsReader 在流式透传时抓取 SSE 末帧的 usage.completion_tokens 精确值，
// 并记录首个 data 帧的 TTFB；原始字节原样返回给下游透传。
// 注意：不做 rune 估算，token 数一律采信上游 usage。
//
// ⚠️ 本类型是**纯旁路旁观者**：Read 读到多少就立刻返回多少，绝不为「凑齐一整行」
// 而扣住字节。行缓冲（lineBuf）只在内部累积供解析使用，**不影响字节交付时序**。
//
// 为什么这条纪律是硬性的（历史缺陷，勿回退）：本类型包在 sse.go 的读取链路之前
// （handler → upstream.StreamHint(w, stats, ...) → sse.go 的 br.ReadString('\n')）。
// 若本层也用 ReadString('\n') 读，就会把「不含换行的半帧」扣在内部，下游
// ReadString('\n') 永远等不到数据 → 已到达网关的字节无法到达客户端，表现为
// 「流没断、但一个字节都收不到，过一会（下一片到达时）才涌出来」。上游按 TCP
// 分段吐出半帧是常态，故该缺陷表现为概率性卡顿：多条并发流同时中招概率叠加，
// 与「切回对话稍等即恢复」「换模型即恢复」「开多个对话容易卡」的现象一致。
//
// 另外，旧实现把 line（含 '\n'）存进 pend 再交付，会导致换行符滞留到下一次
// Read 才发出（帧尾字节被延迟一整个读周期），以及跨帧错误拼接——都在测试里
// 由 TestChatStatsReaderDoesNotHoldBackPartialFrame /
// TestChatStatsReaderEmitsBytesIncrementally 锚定。
type chatStatsReader struct {
	src       io.Reader
	start     time.Time
	ttfb      time.Duration
	seen      bool // 已见过首个 data 帧（TTFB 只记一次）
	hasUsage  bool // 末帧是否带 usage
	hasCredit bool // 是否出现过带 credit 的 usage（缺失≠0，见 Credit() 注释）
	tokens    int
	credit    float64 // 末帧 usage.credit（本次真实扣费，供成本账本）
	prompt    int     // 末帧 usage.prompt_tokens（与 completion 合计折算单价）
	cacheHit  int     // 末帧 usage.prompt_cache_hit_tokens（供 /v1/stats）
	cacheMiss int     // 末帧 usage.prompt_cache_miss_tokens
	cacheWr   int     // 末帧 usage.prompt_cache_write_tokens
	lineBuf   []byte  // 未遇换行的残行累积（仅内部解析用，不参与交付）
}

// newChatStatsReaderSince 以 since 为 TTFB 计时起点（通常是请求进入 handler 的时刻）。
func newChatStatsReaderSince(r io.Reader, since time.Time) *chatStatsReader {
	return &chatStatsReader{src: r, start: since}
}

// TTFB 返回首个 data 帧到达耗时；无帧时为 0。
func (s *chatStatsReader) TTFB() time.Duration { return s.ttfb }

// Tokens 返回末帧 usage.completion_tokens 与是否缺失；无 usage 时 ok=false。
func (s *chatStatsReader) Tokens() (int, bool) { return s.tokens, s.hasUsage }

// Credit 返回末帧 usage.credit（本次真实扣费）。ok=true 要求 usage 存在**且** credit
// 字段显式出现——字段缺失时 ok=false（缺失≠0：不能把"缺观测"当"0 成本"写入账本，
// 否则收费的号可能被误判 tier0 免费层）。显式 credit:0 仍是合法免费观测（ok=true）。
func (s *chatStatsReader) Credit() (float64, bool) { return s.credit, s.hasUsage && s.hasCredit }

// TotalTokens 返回本次请求总 token 数（prompt + completion），供成本单价折算。
func (s *chatStatsReader) TotalTokens() int { return s.prompt + s.tokens }

// PromptTokens 返回末帧 usage.prompt_tokens（供 /v1/stats 输入侧统计）。
func (s *chatStatsReader) PromptTokens() int { return s.prompt }

// CacheTokens 返回缓存三段计数（命中 / 未命中 / 写入），供 /v1/stats 的命中率聚合。
func (s *chatStatsReader) CacheTokens() (hit, miss, write int) {
	return s.cacheHit, s.cacheMiss, s.cacheWr
}

// parseSSELine 解析一行 "data: {...}"：首帧记 TTFB，含 usage 时采信精确 completion_tokens。
func (s *chatStatsReader) parseSSELine(line string) {
	line = strings.TrimRight(line, "\r\n")
	if !strings.HasPrefix(line, "data: ") {
		return
	}
	payload := strings.TrimPrefix(line, "data: ")
	if payload == "[DONE]" {
		return
	}
	if !s.seen {
		s.seen = true
		s.ttfb = time.Since(s.start)
	}
	var chunk struct {
		Usage *struct {
			CompletionTokens int      `json:"completion_tokens"`
			PromptTokens     int      `json:"prompt_tokens"`
			Credit           *float64 `json:"credit"` // 指针区分「缺失」与「显式 0」
			// 缓存三段（上游实测字段名，见 /v1/stats 的 cache_* 口径）。
			PromptCacheHitTokens   int `json:"prompt_cache_hit_tokens"`
			PromptCacheMissTokens  int `json:"prompt_cache_miss_tokens"`
			PromptCacheWriteTokens int `json:"prompt_cache_write_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal([]byte(payload), &chunk) != nil || chunk.Usage == nil {
		return
	}
	s.hasUsage = true
	s.tokens = chunk.Usage.CompletionTokens
	s.prompt = chunk.Usage.PromptTokens
	s.cacheHit = chunk.Usage.PromptCacheHitTokens
	s.cacheMiss = chunk.Usage.PromptCacheMissTokens
	s.cacheWr = chunk.Usage.PromptCacheWriteTokens
	if chunk.Usage.Credit != nil {
		s.hasCredit = true
		s.credit = *chunk.Usage.Credit
	}
}

// Read 读一次底层并**原样立刻**返回，同时把读到的字节喂给行解析器。
//
// 契约（勿违反）：返回值与 err 完全来自底层 Read 的本次结果，本层不缓存、
// 不截断、不延迟任何字节。旁路解析只消费副本，不改变交付。
//
// 解析走内部 lineBuf：把本次读到的字节追加进去，逐行（以 '\n' 切分）消费
// 已完成的行，残留部分留在 lineBuf 等下一次读。跨 Read 的半行因此能被正确
// 拼接（TestChatStatsReaderStillParsesAcrossChunkBoundary 锚定）。
func (s *chatStatsReader) Read(p []byte) (int, error) {
	n, err := s.src.Read(p)
	if n > 0 {
		s.consume(p[:n])
	}
	return n, err
}

// consume 把本次交付出去的字节副本喂入行解析器。
//
// 注意必须用副本或立即消费：调用方（sse.go）会在下一次 Read 时覆写 p，
// lineBuf 又是 append 到自身，故这里先把新字节并入 lineBuf 再逐行切分，
// 不保留任何对 p 的引用。
func (s *chatStatsReader) consume(b []byte) {
	// 快路径：没有残行、且本片恰好以 '\n' 结尾时，整片无需入缓冲——
	// 直接按片内的行做解析，连 append 都省掉。SSE 的典型分片（整帧）走这条路。
	if len(s.lineBuf) == 0 && len(b) > 0 && b[len(b)-1] == '\n' {
		for len(b) > 0 {
			i := bytes.IndexByte(b, '\n')
			if i < 0 {
				break
			}
			s.parseSSELine(string(b[:i+1]))
			b = b[i+1:]
		}
		if len(b) > 0 { // 理论上到不了（尾字节是 '\n' 已消费完），防御保留
			s.lineBuf = append(s.lineBuf, b...)
		}
		return
	}
	s.lineBuf = append(s.lineBuf, b...)
	for {
		i := bytes.IndexByte(s.lineBuf, '\n')
		if i < 0 {
			break
		}
		s.parseSSELine(string(s.lineBuf[:i+1]))
		s.lineBuf = s.lineBuf[i+1:]
	}
	// 残行若是空切片，规范化为 nil（避免长期持有已消费数组的底层内存）。
	if len(s.lineBuf) == 0 {
		s.lineBuf = nil
	}
}

// parseModelFromBody 从请求 JSON 取 model 字段，缺省标 "-"。
func parseModelFromBody(body []byte) string {
	var obj struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &obj); err != nil || obj.Model == "" {
		return "-"
	}
	return obj.Model
}

// completionTokens 从 Aggregate 返回的响应中提取 usage.completion_tokens；缺失返回 -1。
func completionTokens(resp map[string]any) int {
	u, ok := resp["usage"].(map[string]any)
	if !ok {
		return -1
	}
	v, ok := u["completion_tokens"].(float64)
	if !ok {
		return -1
	}
	return int(v)
}

// usageCreditTotal 从聚合响应提取本次真实扣费与总 token 数（供成本账本）。
// ok=false 表示 usage 缺失或字段类型不符——此时不记录观测，避免污染账本。
func usageCreditTotal(resp map[string]any) (credit float64, total int, ok bool) {
	u, isMap := resp["usage"].(map[string]any)
	if !isMap {
		return 0, 0, false
	}
	c, hasCredit := u["credit"].(float64)
	pt, hasPrompt := u["prompt_tokens"].(float64)
	ct, hasCompletion := u["completion_tokens"].(float64)
	if !hasCredit || (!hasPrompt && !hasCompletion) {
		return 0, 0, false
	}
	return c, int(pt) + int(ct), true
}

// uidPrefix 只显示 uid 前 8 位；空 uid 显示 "-"。
//
// 保留本函数是因为 logging_test.go 直接断言它；实现委托 logfmt.UID8，避免
// "截 8 位" 的规则在 server 与 logfmt 两处各写一份而走样。
func uidPrefix(uid string) string {
	return logfmt.UID8(uid)
}

// 请求流水行的固定列宽（显示列宽，非字节）。取固定宽度而不是让内容自然长度撑开，
// 是为了让 stdout 里成百上千行能竖着扫——否则模型名长短不一、中文昵称按字节补空格
// 错位，根本没法用肉眼对齐着一列列看（这正是上一版 11 字节硬截断要解决的问题）。
const (
	// chatModelWidth 覆盖 realm 前缀 + 最长模型名："global:" (7) + "deepseek-v4.1-flash" (19) = 26。
	// 旧的 11 字节截断会把 "cn:deepseek-v4-flash" 切成 "cn:deepseek"，让人误以为是另一个模型。
	chatModelWidth = 26
	// chatAcctWidth 容纳 "昵称(uid8)"：中文昵称按 2 列/字算，5 字中文 + "(xxxxxxxx)" = 20 列。
	chatAcctWidth = 22
	chatTTFBWidth = 8
	chatTokWidth  = 6
	chatRateWidth = 11 // 形如 "183.6tok/s"
)

// logChatRow 打印一行请求级表格日志（直接输出 stdout，无 log 时间戳前缀）。
//
// 参数：
//   - model：模型名（含 realm 前缀），超 chatModelWidth 截断（模型名是 ASCII，字节截即列宽）；
//   - uid/nick：完整 uid 与账号昵称，经 logfmt.Label 拼成 "昵称(uid8)" 展示——只有
//     uid8 时人眼无法判断是哪个号，要辨认必须再查 auths/，排障多一跳；
//   - toks<0 表示 usage 缺失，显示 "-"。
func logChatRow(ttfb, total time.Duration, model, mode, uid, nick string, status int, toks int) {
	if !chatLogEnabled.Load() {
		return
	}
	seq := chatSeq.Add(1)
	model = logfmt.Pad(logfmt.Truncate(model, chatModelWidth), chatModelWidth)
	// 账号标签只补不截：超宽时宁可让该行变宽，也不丢昵称信息（昵称是排查的主线索）。
	acct := logfmt.Pad(logfmt.Label(uid, nick), chatAcctWidth)
	tokField := "-"
	tokpsField := "-"
	if toks >= 0 {
		tokField = fmt.Sprintf("%d", toks)
		if total > 0 {
			tokpsField = fmt.Sprintf("%.1ftok/s", float64(toks)/total.Seconds())
		} else {
			tokpsField = "0.0tok/s"
		}
	}
	ttfbMS := "-"
	if ttfb > 0 {
		ttfbMS = fmt.Sprintf("%dms", ttfb.Milliseconds())
	}
	fmt.Fprintf(os.Stdout, "| #%03d | %s | %s | %s | %d | %s | TTFB=%s | tok=%s | %s | total=%.1fs |\n",
		seq,
		time.Now().Format("15:04:05"),
		model,
		mode,
		status,
		acct,
		logfmt.Pad(ttfbMS, chatTTFBWidth),
		logfmt.Pad(tokField, chatTokWidth),
		logfmt.Pad(tokpsField, chatRateWidth),
		total.Seconds(),
	)
}


// quotaUsageHook由 Handler在启动时注入：把一次用量记进 (账号,模型)账本。
//
// ──为什么不直接在 logging.go里拿 Pool ──────────────────────────
//logging.go里的 chatStat是纯数据结构，不持有 Handler。若为了记账给它
//塞一个 Pool引用，会让「日志/指标」这一层反向依赖连接池，破坏现有分层。
//用一个包级函数钩子最小化耦合：没注入时（如单测）就是空操作。
var quotaUsageHook func(uid, bareModel string, tokens int64)

// noteQuotaUsageForStat把用量交给注入的钩子（未注入时静默跳过）。
func noteQuotaUsageForStat(uid, bareModel string, tokens int64) {
	if quotaUsageHook == nil {
		return
	}
	quotaUsageHook(uid, bareModel, tokens)
}
