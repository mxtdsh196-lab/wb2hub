package server

// trae_wrotehead_test.go —— 钉死「流式守卫」与「scanner.Err 检查」两条行为。
//
// ================== 为什么要写这组用例 ==================
// 这两条缺陷的共同特点是：**测试全绿也发现不了**。因为
//   · 拼接流要在客户端才能看到（服务端只是多写了一次 WriteHeader）；
//   · scanner 被 4MB 截断后代码把它当成“流自然结束”，返回值仍是 nil，
//     主循环还会 NoteSuccess —— 一切看起来都成功。
// 所以只能靠「构造一个必定触发的假上游」把返回值钉死。
//
// 反向注入的做法：把 traePipeStream 开头的 ensureHead 删掉（恢复旧行为），
// 本文件里的 TestTraePipeStream_NoBytes_NoHead 会立刻变红。

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeBody 实现 traePipeStream / traeAggregate 要的最小 reader 接口。
type fakeBody struct {
	r    *strings.Reader
	fail error // 非 nil 时 Read 返回它（模拟连接中断 / 单帧超限）
}

func newFakeBody(s string) *fakeBody { return &fakeBody{r: strings.NewReader(s)} }

func (f *fakeBody) Read(p []byte) (int, error) {
	if f.fail != nil {
		// 先吐一部分再报错：模拟“读到半截就断”，这正是 scanner.Err() 要抓的形态。
		if f.r != nil && f.r.Len() > 0 {
			return f.r.Read(p)
		}
		return 0, f.fail
	}
	return f.r.Read(p)
}

func (f *fakeBody) Close() error { return nil }

// TestTraePipeStream_NoBytes_NoHead 上游一帧未出就断流 → 必须
//
//	· wroteHead == false（给主循环留出“可换号”的余地）
//	· 返回错误（不能返回 nil，否则主循环 NoteSuccess）
//	· 响应体不得提交 200（httptest 的 Code 仍为 200 默认值，但头不应真正写出）
func TestTraePipeStream_NoBytes_NoHead(t *testing.T) {
	h := &Handler{}
	rec := httptest.NewRecorder()

	wrote, err := h.traePipeStream(rec, newFakeBody(""), &chatStat{})

	if wrote {
		t.Fatalf("一帧都没产出时不应写头，wroteHead 却为 true —— 守卫被删了？")
	}
	if err == nil {
		t.Fatalf("空流必须返回错误（否则主循环会 NoteSuccess）")
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("不应向客户端写任何东西，实际写了 %d 字节", rec.Body.Len())
	}
}

// TestTraePipeStream_ReadError_Surfaced 读流出错 → 必须把错误带回（不能当成“流正常结束”）
func TestTraePipeStream_ReadError_Surfaced(t *testing.T) {
	h := &Handler{}
	rec := httptest.NewRecorder()

	fb := newFakeBody("event: output\ndata: {\"response\":\"hi\"}\n\n")
	fb.fail = errors.New("token too long")

	wrote, err := h.traePipeStream(rec, fb, &chatStat{})

	if err == nil {
		t.Fatalf("读流失败必须返回错误（scanner.Err 检查被删了？）")
	}
	if wrote {
		// 第一帧已经产出，所以这里“写过”是对的；只断言错误没被吞。
		t.Logf("已写过首帧（预期）：wroteHead=true")
	}
}

// TestTraeAggregate_ReadError_Surfaced 聚合路径同样不能吞 scanner 错误
func TestTraeAggregate_ReadError_Surfaced(t *testing.T) {
	h := &Handler{}
	rec := httptest.NewRecorder()

	fb := newFakeBody("event: output\ndata: {\"response\":\"hi\"}\n\n")
	fb.fail = errors.New("token too long")

	if err := h.traeAggregate(rec, fb, "m", &chatStat{}); err == nil {
		t.Fatalf("聚合路径的读流失败必须返回错误")
	}
}

// TestImagesProxy_HasTransport 反代必须显式挂 Transport。
//
// 不挂就会走 http.DefaultTransport —— Android 上没有根证书池，
// images.upstream 一旦配成 https 就报 certificate signed by unknown authority。
// 这里只能静态断言“函数存在且非 nil”，真正接线由 images_handler.go 的字段赋值保证；
// 所以额外用源码 grep 做一道门禁（见 images_handler_test.go 的同类做法）。
func TestImagesProxyTransport_NonNil(t *testing.T) {
	if tr := imagesProxyTransport(); tr == nil {
		t.Fatal("imagesProxyTransport() 返回 nil")
	}
}

// 确保 http 包被引用（Recorder 的 Code 默认 200，用于说明“没写头时码仍是默认值”）
var _ = http.StatusOK

// TestTraePipeStream_OnlyOneDone 上游先发 done 事件、流再自然结束 → [DONE] 只能有一个。
//
// 实测毛病：case "done" 写一次，循环后的“自然结束补收尾”又写一次 → 两个 [DONE]。
// 多一个不致命，但有的客户端会以为“又来了一条响应流”。
func TestTraePipeStream_OnlyOneDone(t *testing.T) {
h := &Handler{}
rec := httptest.NewRecorder()

// 一帧 output + 一个 done 事件，然后 EOF
body := "event: output\ndata: {\"response\":\"hi\"}\n\n" +
"event: done\ndata: {\"finish_reason\":\"stop\"}\n\n"

wrote, err := h.traePipeStream(rec, newFakeBody(body), &chatStat{})
if err != nil {
t.Fatalf("正常流不应报错: %v", err)
}
if !wrote {
t.Fatal("应已写头")
}
got := strings.Count(rec.Body.String(), "[DONE]")
if got != 1 {
t.Fatalf("[DONE] 应恰好 1 个，实际 %d 个（收尾去重失效）", got)
}
}
