package codearts

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"
)

// itoa / httpGet 测试辅助（避免引入额外 import 噪音）。
func itoa(n int) string { return strconv.Itoa(n) }

func httpGet(url string) (*http.Response, error) {
	c := &http.Client{Timeout: 3 * time.Second}
	return c.Get(url)
}

// TestStartOAuthFlowSurvivesCallerContextCancel 登录流程必须活过发起它的 HTTP 请求。
//
// 这是真机 bug 的回归防线：
// server 侧曾传 r.Context()，请求返回时该 ctx 被取消，而 OAuth 流程需要一直活到
// 用户在浏览器里完成授权 —— 结果是浏览器成功登录、授权码都发回来了，回调打回
// 127.0.0.1:{port} 时流程已失效，浏览器报 ERR_CONNECTION_REFUSED。
// 实测从发起到回调只有几秒，与超时无关。
//
// 断言：调用方取消 ctx 后，回调服务器仍在监听，且能正常处理回调。
func TestStartOAuthFlowSurvivesCallerContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	flow, err := StartOAuthFlow(ctx, nil)
	if err != nil {
		t.Fatalf("启动流程失败: %v", err)
	}
	defer flow.Close()
	if flow.Port < MinCallbackPort {
		t.Fatalf("回调端口 %d 低于下限 %d", flow.Port, MinCallbackPort)
	}

	// 模拟 HTTP 请求返回 —— 真实场景里 http.Server 就是这么取消 r.Context() 的。
	cancel()
	time.Sleep(150 * time.Millisecond)

	// 监听必须还在：直接按回调路径发一次请求，看是否被受理。
	// 不带 code 时应得 400（Missing authorization code），而不是连接被拒/405 ——
	// 连接被拒正说明监听已经没了，那就是本测试要抓的回归。
	addr := "http://127.0.0.1:" + itoa(flow.Port)
	resp, err := httpGet(addr + RedirectPath)
	if err != nil {
		t.Fatalf("ctx 取消后回调服务器已不可达（监听被关掉了）: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("回调端点状态码 = %d，期望 400（缺少 code）", resp.StatusCode)
	}

	// 流程不应因调用方取消而提前结束
	select {
	case r := <-flow.Done:
		t.Fatalf("流程被调用方 ctx 取消过早终结: err=%v", r.Err)
	case <-time.After(300 * time.Millisecond):
	}
}
