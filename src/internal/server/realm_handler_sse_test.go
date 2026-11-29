package server

// realm_handler_sse_test.go 锁定 3.07 对 codearts SSE 透传的四处修复。
//
// 审查背景（2026-10-24）：realm_handler.go 195 行，codearts 域当前 0 个账号
// 所以这些缺陷**尚未在生产触发**，但代码本身是错的，一旦接入账号就会生效。
//
// 修的四点：
//  1. consumeCodeartsSSE 原来第一行就 w.WriteHeader(200)，而调用方在可重试
//     排队错误时 continue 重试 → 第二次又写头（Go 报 superfluous WriteHeader），
//     且第一次可能已转发过正常帧 → 客户端收到两段拼接的流。
//     修法：惰性写头 + wrote 出参。
//  2. scanner.Buffer 上限 4MB，溢出时 Scan()=false，原代码当成"流自然结束"
//     补 [DONE] 报成功 → 静默截断。修法：检查 scanner.Err()。
//  3. ctx.Err() 原样返回裸 error，主循环 errors.As 拿不到 *upstream.Error
//     → 掉进 NoteFailures（连败降权）。用户连续 5 次中途取消就降权账号。
//     修法：包成 ErrLocalFault（零动作）。
//  4. 已开始下发流之后不能重试。修法：streamStarted 守卫。

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/codearts"
	"workbuddy2api/internal/upstream"
)

// recorder 记录 WriteHeader 调用次数，用于抓"写头两次"。
type recorder struct {
	header  http.Header
	body    strings.Builder
	headers int // WriteHeader 被调用的次数
	status  int
}

func newRecorder() *recorder { return &recorder{header: http.Header{}} }

func (r *recorder) Header() http.Header { return r.header }

func (r *recorder) WriteHeader(code int) {
	r.headers++
	if r.headers == 1 {
		r.status = code
	}
}

func (r *recorder) Write(p []byte) (int, error) {
	// 与 net/http 语义一致：未显式 WriteHeader 时，Write 触发隐式 200。
	if r.headers == 0 {
		r.WriteHeader(http.StatusOK)
	}
	return r.body.Write(p)
}

func (r *recorder) Flush() {}

// TestConsumeSSEDoesNotWriteHeadBeforeAnyData 空流也必须恰好写一次头。
//
// 原实现在函数开头无条件 WriteHeader，空流也会写头；这在"重试"场景下
// 会写第二次。修复后：没有任何数据时由结尾的 [DONE] 触发首次写头，
// 无论如何 headers 只能 == 1。
func TestConsumeSSEDoesNotWriteHeadBeforeAnyData(t *testing.T) {
	rec := newRecorder()
	_, _, wrote := consumeCodeartsSSE(rec, strings.NewReader(""), nil)
	if rec.headers != 1 {
		t.Errorf("WriteHeader 应恰好调用 1 次，实际 %d 次", rec.headers)
	}
	if !wrote {
		t.Error("写了 [DONE] 就应报告 wrote=true")
	}
}

// TestConsumeSSEQueueErrorWritesNothing 可重试排队错误必须一字节都不写。
//
// 这是"重试是否干净"的判据：调用方看到 wrote=false 才允许 continue 重试。
func TestConsumeSSEQueueErrorWritesNothing(t *testing.T) {
	rec := newRecorder()
	// 排队错误码：TM.00001041 是 codearts 的排队限流码。
	src := "data: {\"error_code\":\"TM.00001041\",\"error_msg\":\"peak usage\"}\n\n"
	qe, se, wrote := consumeCodeartsSSE(rec, strings.NewReader(src), nil)

	if qe == "" {
		t.Fatal("应识别为可重试排队错误")
	}
	if se != "" {
		t.Errorf("不应该有不可重试错误，实际 %q", se)
	}
	if wrote {
		t.Error("可重试排队错误不该写任何字节（否则重试会拼出两段流）")
	}
	if rec.headers != 0 {
		t.Errorf("不该写响应头，实际 WriteHeader %d 次", rec.headers)
	}
	if rec.body.Len() != 0 {
		t.Errorf("不该写响应体，实际 %q", rec.body.String())
	}
}

// TestConsumeSSENormalStreamSingleHeader 正常流只写一次头 + 完整透传。
func TestConsumeSSENormalStreamSingleHeader(t *testing.T) {
	rec := newRecorder()
	src := "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
		"data: [DONE]\n\n"
	qe, se, wrote := consumeCodeartsSSE(rec, strings.NewReader(src), nil)

	if qe != "" || se != "" {
		t.Fatalf("不该有错误：queue=%q sse=%q", qe, se)
	}
	if !wrote {
		t.Error("应报告 wrote=true")
	}
	if rec.headers != 1 {
		t.Errorf("WriteHeader 应恰好 1 次，实际 %d 次", rec.headers)
	}
	if !strings.Contains(rec.body.String(), "\"hi\"") {
		t.Errorf("正常帧未透传：%q", rec.body.String())
	}
	if !strings.Contains(rec.body.String(), "[DONE]") {
		t.Errorf("缺 [DONE]：%q", rec.body.String())
	}
}

// TestConsumeSSEScannerOverflowIsNotSuccess 单帧超 4MB 必须报错，不能当成功。
//
// 原实现：scanner.Scan() 返回 false（超限）→ 补 [DONE] → return "", ""，
// 调用方以为成功并记 NoteSuccess。客户端拿到静默截断的回复。
func TestConsumeSSEScannerOverflowIsNotSuccess(t *testing.T) {
	rec := newRecorder()
	// 造一个超过 4MB 的单行（scanner.Buffer max = 4MB）。
	big := strings.Repeat("x", 5*1024*1024)
	src := "data: {\"pad\":\"" + big + "\"}\n\n"

	_, se, _ := consumeCodeartsSSE(rec, strings.NewReader(src), nil)

	if se == "" {
		t.Fatal("单帧超限必须报错，不能被当成流自然结束（否则静默截断算成功）")
	}
	if !strings.Contains(se, "stream") {
		t.Errorf("错误文案应指明是流读取问题，实际 %q", se)
	}
}

// cancelReader 模拟客户端断连：读到一半返回错误。
type cancelReader struct {
	data []byte
	sent bool
}

func (c *cancelReader) Read(p []byte) (int, error) {
	if !c.sent {
		c.sent = true
		n := copy(p, c.data)
		return n, nil
	}
	return 0, io.ErrUnexpectedEOF
}

// TestConsumeSSEErrorAfterPartialStreamReportsAborted 已下发部分内容后出错
// 必须报 "aborted"，不能报成功。
func TestConsumeSSEErrorAfterPartialStreamReportsAborted(t *testing.T) {
	rec := newRecorder()
	cr := &cancelReader{data: []byte("data: {\"choices\":[{\"delta\":{\"content\":\"part\"}}]}\n\n")}

	_, se, wrote := consumeCodeartsSSE(rec, cr, nil)

	if !wrote {
		t.Error("部分帧已下发，wrote 应为 true")
	}
	if se == "" {
		t.Fatal("部分流后出错必须报错（否则残缺流被记成功）")
	}
	if !strings.Contains(se, "aborted") {
		t.Errorf("应标注 aborted 以便区分干净失败，实际 %q", se)
	}
}

// TestApplyPolicyLocalFaultIsNoop 锁住「ErrLocalFault 在 applyErrorPolicy 里零动作」
// 这条**策略**本身（纯策略测试，不冒充端到端）。
//
// ★ 为什么把它和下面的端到端测试分开：我最初把两者合成一条，传入硬编码的
// ErrLocalFault，于是「把 codeartsChat 的 Kind 改成 ErrClient」这种注入
// **穿过去了**（测试仍绿）—— 那是假绿测试。反向注入发现了它。
func TestApplyPolicyLocalFaultIsNoop(t *testing.T) {
	h := &Handler{cfg: Config{Pool: testPoolWith()}}
	p := h.cfg.Pool
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt"})

	before, _ := p.Status("u1")
	h.applyErrorPolicy("u1", upstream.ErrLocalFault, "codearts request canceled", "m", nil)
	after, _ := p.Status("u1")

	if after.Cooling != before.Cooling || after.BreakerFails != before.BreakerFails {
		t.Errorf("ErrLocalFault 必须零动作：cooling %v→%v breaker %d→%d",
			before.Cooling, after.Cooling, before.BreakerFails, after.BreakerFails)
	}
	if after.Disabled || after.ConsecutiveFails != before.ConsecutiveFails {
		t.Errorf("ErrLocalFault 不该影响账号状态：disabled=%v consecutiveFails %d→%d",
			after.Disabled, before.ConsecutiveFails, after.ConsecutiveFails)
	}
}

// TestApplyPolicyClientFeedsNoteFailures 反向锚点：ErrClient **会**喂连败。
//
// 没有这条，上面那条"零动作"断言可能因为策略表压根没生效而永远绿
// （断言"没变化"的测试天然容易假绿）。
func TestApplyPolicyClientFeedsNoteFailures(t *testing.T) {
	h := &Handler{cfg: Config{Pool: testPoolWith()}}
	p := h.cfg.Pool
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt"})

	before, _ := p.Status("u1")
	for i := 0; i < 5; i++ { // 喂满 degradeThreshold=5
		h.applyErrorPolicy("u1", upstream.ErrClient, "x", "m", nil)
	}
	after, _ := p.Status("u1")

	if after.Cooling == before.Cooling && after.ConsecutiveFails == before.ConsecutiveFails {
		t.Fatal("ErrClient 连喂 5 次应触发降权；若这里不失败，说明 ErrClient 分支已失效，" +
			"上一条零动作断言也就失去意义")
	}
}

// TestCodeartsCanceledKind 端到端：ctx 已取消时 codeartsChat **自己**产出的
// 错误必须是 ErrLocalFault。
//
// 这条才是真锚在目标行为上：不硬编码 Kind，让被测函数自己决定，再断言。
// 反向注入（把 Kind 改成 ErrClient / 改回裸 ctx.Err()）会让它失败。
//
// ★ 构造要点（第一版写错了，被测试自己抓住）：
// 只塞 `&codearts.Manager{}` 而 auth 没有 codearts 凭据段，会在
// `c.Usable()` 处就返回 session_dead —— 根本走不到 ctx 取消分支。
// 必须用 SetCodeartsRaw 挂一份 AK/SK 齐备的长期凭据，才能进 ChatStream。
func TestCodeartsCanceledKind(t *testing.T) {
	prev := codeartsMgr
	defer func() { codeartsMgr = prev }()
	// 用 NewManager 而不是裸 &Manager{}：后者的 HTTP 字段是 nil，
	// ChatStream 会在 http.Client.Do 里 nil deref panic（第一版踩过）。
	// 给它一个立即失败的 RoundTripper，避免真的打网络。
	codeartsMgr = codearts.NewManager(&http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, context.Canceled
		}),
	})

	h := &Handler{cfg: Config{Pool: testPoolWith()}}

	acct := &auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt"}
	// 长期 AK/SK：Usable() 为真、IsLongTerm() 为真（不会触发 refresh 分支）。
	acct.SetCodeartsRaw([]byte(`{"access_key_id":"AKIDTEST","secret_access_key":"SKTEST"}`))
	h.cfg.Pool.Add(acct)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 立即取消，模拟客户端断连

	err := h.codeartsChat(ctx, httptest.NewRecorder(), acct, []byte(`{}`), "m", nil)
	if err == nil {
		t.Fatal("ctx 已取消时必须返回错误")
	}
	var ue *upstream.Error
	if !errors.As(err, &ue) {
		t.Fatalf("必须返回 *upstream.Error（裸 error 会被主循环按传输层错误喂 NoteFailures），实际 %T: %v", err, err)
	}
	if ue.Kind != upstream.ErrLocalFault {
		t.Errorf("ctx 取消应归 ErrLocalFault（零动作），实际 %v —— 会被当账号故障罚号", ue.Kind)
	}
}

// TestCodeartsErrorShapeIsUpstreamError 锁住 codeartsChat 的错误形状契约。
//
// 反向保护：如果将来有人把返回改成裸 error，主循环会掉进 NoteFailures。
func TestCodeartsErrorShapeIsUpstreamError(t *testing.T) {
	// 构造一个"manager 未配置"的最小场景（不需要真实上游）。
	prev := codeartsMgr
	codeartsMgr = nil
	defer func() { codeartsMgr = prev }()

	h := &Handler{cfg: Config{Pool: testPoolWith()}}
	err := h.codeartsChat(context.Background(), httptest.NewRecorder(), &auth.Auth{UID: "x"}, nil, "m", nil)
	if err == nil {
		t.Fatal("manager 未配置时应返回错误")
	}
	var ue *upstream.Error
	if !errors.As(err, &ue) {
		t.Fatalf("必须返回 *upstream.Error（否则主循环按传输层错误 NoteFailures），实际 %T", err)
	}
}
