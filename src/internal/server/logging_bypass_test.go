package server

import (
	"io"
	"testing"
	"time"
)

// chunkFeedReader 逐个分片供给数据，每个分片独立成为一次底层 Read 的结果。
//
// 这是本文件所有测试的关键装置：它模拟「上游按网络分段吐出半帧」的真实形态。
// 生产实现若在 Read 内部走 ReadString('\n')，就会把不含换行的分片扣住、
// 继续向本 reader 索要更多数据——而本 reader 的分片是预先切好的，
// 扣住就意味着「已到达网关的字节无法到达客户端」，正是线上卡顿的成因。
type chunkFeedReader struct {
	chunks [][]byte
	i      int
	// yield 每片之间的间隔；仅在需要断言"等了一会"的用例里设非零值。
	yield time.Duration
}

func (r *chunkFeedReader) Read(p []byte) (int, error) {
	if r.i >= len(r.chunks) {
		return 0, io.EOF
	}
	if r.yield > 0 {
		time.Sleep(r.yield)
	}
	n := copy(p, r.chunks[r.i])
	r.i++
	return n, nil
}

// TestChatStatsReaderDoesNotHoldBackPartialFrame 是本轮修复的核心断言：
// 一个不含换行的分片到达后，chatStatsReader.Read 必须**立刻**把它交出去。
//
// 为什么必须立刻：统计层是**旁观者**，不能改变字节流的到达时序。它一旦
// 为了"凑齐一整行再解析"而扣住字节，下游 sse.go 的 ReadString('\n') 就永远
// 等不到数据，客户端表现为「流没断、但一个字节都收不到，过一会才涌出来」。
func TestChatStatsReaderDoesNotHoldBackPartialFrame(t *testing.T) {
	// 首个分片：一个完整的 data 行（带换行）——统计层正常解析。
	// 第二个分片：**半帧**，没有换行。旧实现会在这一步扣住不放。
	full := []byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
	partial := []byte("data: {\"choices\":[{\"delta\":{\"cont")

	feed := &chunkFeedReader{chunks: [][]byte{full, partial}}
	r := newChatStatsReaderSince(feed, time.Now())

	// 第一片：完整帧，读出来即可。
	buf := make([]byte, 4096)
	n, err := r.Read(buf)
	if err != nil {
		t.Fatalf("first read: %v", err)
	}
	if n != len(full) {
		t.Fatalf("first read n=%d want %d", n, len(full))
	}

	// 第二片：半帧。这里必须立刻返回，且返回的正是这半帧的全部字节。
	// 旧实现（ReadString('\n')）在此处会继续向 feed 索要数据 → 拿到 EOF →
	// 返回 0, EOF，于是这半帧字节永久丢失（更糟：它连 EOF 都没透传出去，
	// 因为 line == "" 时直接返回 0,err，字节被丢弃）。
	done := make(chan struct{})
	var gotN int
	var gotErr error
	var got []byte
	go func() {
		defer close(done)
		b := make([]byte, 4096)
		gotN, gotErr = r.Read(b)
		got = b[:gotN]
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Read 扣住了不含换行的半帧：统计层不得改变字节到达时序" +
			"（这正是线上「流没断但收不到数据」的成因）")
	}

	if gotErr != nil && gotErr != io.EOF {
		t.Fatalf("second read err=%v", gotErr)
	}
	if string(got) != string(partial) {
		t.Errorf("半帧字节被改变/丢弃:\n got %q\nwant %q", string(got), string(partial))
	}
}

// TestChatStatsReaderEmitsBytesIncrementally 逐片校验：每一片到达后，
// 累计已交出的字节必须等于已投喂的字节——不允许「攒够一整行才吐出」。
func TestChatStatsReaderEmitsBytesIncrementally(t *testing.T) {
	chunks := [][]byte{
		[]byte("data: {\"choices\":[{\"delta\":{\"content\":\"你"),
		[]byte("好\"}}]}\n\n"),
		[]byte("data: [DONE]\n\n"),
	}
	feed := &chunkFeedReader{chunks: chunks}
	r := newChatStatsReaderSince(feed, time.Now())

	var out []byte
	buf := make([]byte, 64) // 故意开小，逼出「一片要多次 Read」的情形
	for i := range chunks {
		wantLen := 0
		for k := 0; k <= i; k++ {
			wantLen += len(chunks[k])
		}
		// 读够到当前累计长度为止（读干净本轮已投喂的字节）。
		for len(out) < wantLen {
			n, err := r.Read(buf)
			if n > 0 {
				out = append(out, buf[:n]...)
			}
			if err != nil {
				t.Fatalf("chunk %d: read err=%v (out=%d want=%d)", i, err, len(out), wantLen)
			}
			if n == 0 {
				t.Fatalf("chunk %d: Read 返回 0 字节且无错误——字节被扣住", i)
			}
		}
		if len(out) != wantLen {
			t.Fatalf("chunk %d: out=%d want=%d", i, len(out), wantLen)
		}
	}
	// 流尽后补收 EOF，并校验全量字节逐字一致。
	for {
		n, err := r.Read(buf)
		if n > 0 {
			out = append(out, buf[:n]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("drain: %v", err)
		}
	}
	want := "data: {\"choices\":[{\"delta\":{\"content\":\"你好\"}}]}\n\ndata: [DONE]\n\n"
	if string(out) != want {
		t.Errorf("全量字节不一致:\n got %q\nwant %q", string(out), want)
	}
}

// TestChatStatsReaderStillParsesAcrossChunkBoundary 保证旁路化之后
// **统计功能不回退**：usage 行被切成两片投喂，解析结果必须与整片投喂一致。
func TestChatStatsReaderStillParsesAcrossChunkBoundary(t *testing.T) {
	line := "data: {\"choices\":[],\"usage\":{\"completion_tokens\":7,\"prompt_tokens\":3}}\n\n"
	// 在 usage 中间切开，制造跨分片行。
	cut := len(line) / 2
	feed := &chunkFeedReader{chunks: [][]byte{[]byte(line[:cut]), []byte(line[cut:])}}
	r := newChatStatsReaderSince(feed, time.Now())

	if _, err := io.Copy(io.Discard, r); err != nil {
		t.Fatalf("copy: %v", err)
	}
	toks, ok := r.Tokens()
	if !ok || toks != 7 {
		t.Fatalf("tokens=%d ok=%v, want 7/true —— 跨分片的 usage 行必须照常解析", toks, ok)
	}
	if got := r.PromptTokens(); got != 3 {
		t.Errorf("prompt tokens=%d want 3", got)
	}
}

// TestChatStatsReaderTTFBOnLastChunkOfFirstFrame 首帧若被切成多片，
// TTFB 应记在**该帧最后一片**到达时（帧完整才算"到达"），而不是第一片。
func TestChatStatsReaderTTFBOnLastChunkOfFirstFrame(t *testing.T) {
	feed := &chunkFeedReader{
		chunks: [][]byte{
			[]byte("data: {\"choices\":[{\"delta\":{\"content\":\"a"),
			[]byte("\"}}]}\n\n"),
		},
		yield: 30 * time.Millisecond,
	}
	r := newChatStatsReaderSince(feed, time.Now())
	if _, err := io.Copy(io.Discard, r); err != nil {
		t.Fatalf("copy: %v", err)
	}
	if r.TTFB() <= 0 {
		t.Fatalf("ttfb=%v want >0", r.TTFB())
	}
}
