package codearts

import (
	"bytes"
	"log"
	"strings"
	"testing"
	"time"
)

// TestCallbackEndpointIsInstrumented 回调端点必须留下可观测记录。
//
// 为什么这条值得单独测：真机故障里浏览器报 ERR_CONNECTION_REFUSED，
// 而**仅凭这句话无法区分**两种截然不同的成因：
//
//	① 请求压根没到网关（系统/浏览器层拦了 loopback、或网关进程当时不在）
//	② 请求到了，但流程已失效（监听被关、端口被回收）
//
// 两者修法完全不同。原先这个 handler **一行日志都没有** —— 等于把最关键的
// 证据直接丢掉，排查只能靠猜（我在这个故障上猜错过两轮）。
//
// 现在无论成败都记录：进入回调（带 code/secret 有无）、缺参情况、以及监听关闭时刻。
// 三条日志拼起来就是完整时间线，下次一眼可断。
func TestCallbackEndpointIsInstrumented(t *testing.T) {
	var buf bytes.Buffer
	oldOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(oldOut)

	flow, err := StartOAuthFlow(nil, nil)
	if err != nil {
		t.Fatalf("启动流程失败: %v", err)
	}
	time.Sleep(120 * time.Millisecond)

	// 裸访问回调端点（不带 code）：应被记录为"收到回调"且"缺少 code/secret"
	resp, err := httpGet("http://127.0.0.1:" + itoa(flow.Port) + RedirectPath)
	if err == nil {
		resp.Body.Close()
	}
	flow.Close()
	time.Sleep(150 * time.Millisecond)

	out := buf.String()

	// ① 必须记录"收到回调"——这是区分"请求到没到"的唯一依据
	if !strings.Contains(out, "[codearts-oauth]") || !strings.Contains(out, "收到回调") {
		t.Fatalf("回调端点没有留下进入记录 —— 浏览器报 ERR_CONNECTION_REFUSED 时"+
			"无法判断是'请求没到'还是'流程失效'。实际日志：\n%s", out)
	}
	// ② 记录里要带端口（多轮重试会产生多个端口，不带端口就对不上是哪次）
	if !strings.Contains(out, "port="+itoa(flow.Port)) {
		t.Fatalf("回调日志没有带端口号，多次重试后无法对应。实际日志：\n%s", out)
	}
	// ③ 必须记录监听关闭时刻（与①对照才能看出"关在回调之前还是之后"）
	if !strings.Contains(out, "关闭回调监听") {
		t.Fatalf("关闭监听时没有日志 —— 无法判断监听是在回调之前还是之后被关掉的。"+
			"实际日志：\n%s", out)
	}
}
