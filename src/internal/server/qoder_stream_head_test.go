package server

import (
	"net/http/httptest"
	"strings"
	"testing"

	"workbuddy2api/internal/qoder"
)

// TestQoderStreamErrorBeforeHeadDoesNotWriteHead 首包即错误时**不能**写响应头。
//
// ★3.36 修的真实缺陷：Operit 面板走 stream:true，上游偶发返回
// 403 code=105「Login expired」。原实现无条件 ensureHead() 再发错误帧，
// 于是 HTTP 200 + SSE 头已经发出去 —— 网关既改不了状态码、也没法换号重试，
// 客户端直接看到「403 Login expired」。日志连刷 10 次
//
//	WARN: stream already started, cannot change status
//
// 判据：wroteHead 保持 false 且返回 error（主循环据此换号）。
// 不能断言「没写字节」——只能断言 wroteHead，因为它是 ensureHead 的唯一副作用标记。
func TestQoderStreamErrorBeforeHeadDoesNotWriteHead(t *testing.T) {
	rec := httptest.NewRecorder()
	s := &qoderSink{w: rec, stream: true, model: "qoder:dfmodel"}

	err := s.emit(qoder.Event{
		Kind:       qoder.EventError,
		ErrKind:    qoder.ErrServer,
		ErrCode:    105,
		ErrMessage: "Login expired",
	})

	if err == nil {
		t.Fatal("首包错误必须返回 error，否则主循环不会换号重试")
	}
	if s.wroteHead {
		t.Fatal("首包错误时不该写响应头 —— 写了就无法换号重试（3.36 修的正是这个）")
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("首包错误时不该向客户端写任何字节，实际写了 %d 字节", rec.Body.Len())
	}
}

// TestQoderStreamErrorAfterContentWritesErrorFrame 已输出内容后，错误必须就地发帧。
//
// 反向守卫：不能为了修上一条就把「禁止二次写头」丢掉。
// 已经发过内容再换号会产生两段拼接输出（3.07 codearts 修过同一个坑）。
func TestQoderStreamErrorAfterContentWritesErrorFrame(t *testing.T) {
	rec := httptest.NewRecorder()
	s := &qoderSink{w: rec, stream: true, model: "qoder:dfmodel"}

	// 先输出一个内容帧 → wroteHead 置 true
	if err := s.emit(qoder.Event{Kind: qoder.EventContent, Content: "hello"}); err != nil {
		t.Fatalf("内容帧不该出错: %v", err)
	}
	if !s.wroteHead {
		t.Fatal("前置条件不成立：输出内容后 wroteHead 应为 true")
	}
	before := rec.Body.Len()

	// 再来一个错误帧
	_ = s.emit(qoder.Event{
		Kind:       qoder.EventError,
		ErrKind:    qoder.ErrServer,
		ErrCode:    105,
		ErrMessage: "Login expired",
	})

	if rec.Body.Len() <= before {
		t.Fatal("已发内容后，错误必须写成错误帧下发给客户端（否则客户端会挂住等）")
	}
	body := rec.Body.String()
	if !strings.Contains(body, "qoder_error") && !strings.Contains(body, "105") {
		t.Fatalf("错误帧内容不合预期：%q", body)
	}
}