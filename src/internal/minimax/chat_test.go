package minimax

// chat_test.go SSE解析与错误分类的行为测试。
//
//锚点：**HTTP200不等于成功**。积分不足时上游照样200，只在事件体里放一条
// finish_reason=error的 agent_message。测试因此必须喂真实形态的帧，
//而不是只断言"能解出文本"。

import (
	"errors"
	"strings"
	"testing"
)

// sseFixture完整形态的一次成功回合（取自实测帧结构）。
const sseFixture = `data:{"type":10}

data:{"type":"query_collapse_view","query_collapse_view":{"force_expanded":false}}

data:{"type":2,"agent_message":{"msg_id":"1","role":"user","msg_content":"hi","msg_type":1},"source":"api"}

data:{"type":6,"agent_message_chunk":{"msg_id":"m1","chunk_index":0,"msg_content":"Hey"}}

data:{"type":6,"agent_message_chunk":{"msg_id":"m1","chunk_index":1,"msg_content":"!"}}

data:{"type":6,"agent_message_chunk":{"msg_id":"m1","chunk_index":2,"msg_content":" ok"}}

`

// TestConsumeSSECollectsChunks正常帧：文本按序拼接，Chunks计数正确。
func TestConsumeSSECollectsChunks(t *testing.T) {
	res := &StreamResult{}
	var seen []string
	err := consumeSSE(strings.NewReader(sseFixture), res, func(s string) { seen = append(seen, s) })
	if err != nil {
		t.Fatalf("不该报错：%v", err)
	}
	if res.Text != "Hey! ok" {
		t.Fatalf("拼接结果 = %q, want %q", res.Text, "Hey! ok")
	}
	if res.Chunks != 3 {
		t.Fatalf("chunk数 = %d, want3", res.Chunks)
	}
	if len(seen) != 3 {
		t.Fatalf("回调次数 = %d, want3", len(seen))
	}
}

// TestConsumeSSEInsufficientBalance积分不足必须被识别成 ErrHardCredit。
//
// 这是本域最常见的失败：免费账号当天积分用完。若被当成普通成功，
// 网关会把"空回复"透给客户端，而账号也不会进入次日冷却。
func TestConsumeSSEInsufficientBalance(t *testing.T) {
	const fixture = `data:{"type":10}

data:{"type":2,"agent_message":{"msg_id":"1","role":"user","msg_content":"hi"}}

data:{"type":6,"agent_message_chunk":{"msg_id":"m2","chunk_index":0,"finish":true,"finish_reason":"error"}}

data:{"type":2,"agent_message":{"msg_id":"m2","role":"assistant","msg_content":"50110:insufficient balance (1008)","finish_reason":"error"}}

`
	res := &StreamResult{}
	err := consumeSSE(strings.NewReader(fixture), res, nil)
	if err == nil {
		t.Fatal("积分不足应返回错误")
	}
	var ue *Error
	if !errors.As(err, &ue) {
		t.Fatalf("错误类型应为 *Error，实际 %T", err)
	}
	if ue.Kind != ErrHardCredit {
		t.Fatalf("Kind = %v, want ErrHardCredit（消息：%s）", ue.Kind, ue.Msg)
	}
	if res.Chunks != 0 {
		t.Fatalf("错误回合不该有文本块，实际 %d", res.Chunks)
	}
}

// TestConsumeSSEIgnoresGarbage单帧坏 JSON不影响后续帧。
//
// 上游偶发心跳/注释行；把它们当错误会让整轮失败。
func TestConsumeSSEIgnoresGarbage(t *testing.T) {
	const fixture = `: heartbeat

data:not-json-at-all

data:{"type":6,"agent_message_chunk":{"msg_content":"ok"}}

`
	res := &StreamResult{}
	if err := consumeSSE(strings.NewReader(fixture), res, nil); err != nil {
		t.Fatalf("坏帧应被跳过而不是失败：%v", err)
	}
	if res.Text != "ok" {
		t.Fatalf("Text = %q, want %q", res.Text, "ok")
	}
}

// TestClassifyStreamError各类流内文案的分类。
func TestClassifyStreamError(t *testing.T) {
	cases := []struct {
		msg  string
		want ErrKind
	}{
		{"50110:insufficient balance (1008)", ErrHardCredit},
		{"insufficient balance", ErrHardCredit},
		{"session expired", ErrSessionDead},
		{"rate limit exceeded", ErrSoftRate},
		{"some unknown upstream failure", ErrServer},
	}
	for _, c := range cases {
		var ue *Error
		if !errors.As(classifyStreamError(c.msg), &ue) {
			t.Fatalf("%q：应为 *Error", c.msg)
		}
		if ue.Kind != c.want {
			t.Fatalf("%q → %v, want %v", c.msg, ue.Kind, c.want)
		}
	}
}

// TestClassifyHTTP签名错不罚账号签名错误必须归 ErrClient（而不是 ErrSessionDead）。
//
// 理由：签名由本地算法决定，账号本身是好的。若误判成会话失效，
// 会导致所有账号在盐变更时集体判死。
func TestClassifyHTTPInvalidSignatureIsClient(t *testing.T) {
	body := `{"error":{"message":"invalid signature"}}`
	if got := ClassifyHTTP(400, body); got != ErrClient {
		t.Fatalf("invalid signature应归 ErrClient，实际 %v", got)
	}
}

// TestClassifyHTTPStatusMapping状态码映射。
func TestClassifyHTTPStatusMapping(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   ErrKind
	}{
		{401, "", ErrSessionDead}, //空 body401 =身份/指纹问题
		{403, "", ErrSessionDead},
		{429, "", ErrSoftRate},
		{500, "", ErrServer},
		{502, "", ErrServer},
		{400, "bad params", ErrClient},
		{200, "", ErrNone},
	}
	for _, c := range cases {
		if got := ClassifyHTTP(c.status, c.body); got != c.want {
			t.Fatalf("ClassifyHTTP(%d,%q) = %v, want %v", c.status, c.body, got, c.want)
		}
	}
}

// TestMarshalBodyIsCompact body必须紧凑（多一个空格签名就不符）。
func TestMarshalBodyIsCompact(t *testing.T) {
	s, err := marshalBody(map[string]any{"agent_id": "123", "worktreeMode": false})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s, " ") {
		t.Fatalf("body不应含空格：%q", s)
	}
	if strings.Contains(s, "\n") {
		t.Fatalf("body不应含换行：%q", s)
	}
	//键序由 encoding/json对 map排序决定（agent_id < worktreeMode）
	want := `{"agent_id":"123","worktreeMode":false}`
	if s != want {
		t.Fatalf("body = %q, want %q", s, want)
	}
}

// TestMarshalBodyNoHTMLEscapeHTML字符不该被转义成 \u003c。
//
// 上游按收到的字节摘要；若把 "<"转成 "\u003c"，签名与内容都会变。
func TestMarshalBodyNoHTMLEscape(t *testing.T) {
	s, err := marshalBody(map[string]any{"content": "a<b>&c"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s, `\u003c`) || strings.Contains(s, `\u0026`) {
		t.Fatalf("HTML字符被转义了：%q", s)
	}
	if !strings.Contains(s, "a<b>&c") {
		t.Fatalf("内容应原样保留：%q", s)
	}
}
