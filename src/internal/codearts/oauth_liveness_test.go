package codearts

import (
	"testing"
	"time"
)

// TestFlowAliveReflectsListenerState 流程的 Alive() 必须如实反映"回调监听还在不在"。
//
// 这是真机视频 bug 的回归防线。现象还原：
//
//	面板显示「已有进行中的授权流程，继续复用」，用户在浏览器里**看到华为云提示
//	"登录成功"**，回调却打向一个没人监听的端口 —— 浏览器报"网站暂时无法打开"。
//	点几次都一样，因为没有任何路径会让它重新起监听。
//
// 根因：上层用"流程对象非 nil"表示"有进行中的登录"，但**对象在 ≠ 监听在**。
// 监听会因超时预算耗尽或 Close() 而关闭，对象却仍被引用着。
// 于是单飞分支把一个**死端口**反复返回给浏览器。
//
// 断言：Close() 之后 Alive() 必须变 false（上层据此丢弃并重建）。
func TestFlowAliveReflectsListenerState(t *testing.T) {
	flow, err := StartOAuthFlow(nil, nil)
	if err != nil {
		t.Fatalf("启动流程失败: %v", err)
	}
	defer flow.Close()

	if flow.Alive == nil {
		t.Fatal("StartedLoginFlow 没有 Alive 方法 —— 上层无法判断监听是否存活，" +
			"会把死端口当成'进行中的流程'反复复用")
	}
	if !flow.Alive() {
		t.Fatal("刚启动的流程 Alive() 应为 true")
	}

	// 模拟监听被关闭（超时预算耗尽 / 结果落定 / 显式回收）
	flow.Close()

	if flow.Alive() {
		t.Fatal("Close() 之后 Alive() 仍为 true —— 上层会继续复用这个已失效的端口，" +
			"用户浏览器里授权成功但回调永远打空")
	}

	// 死流程的端口应该真的连不上（证明 Alive 的语义没有说谎）
	addr := "http://127.0.0.1:" + itoa(flow.Port)
	resp, err := httpGet(addr + RedirectPath)
	if err == nil {
		resp.Body.Close()
		t.Fatal("Close() 之后端口仍可连接 —— Alive() 报 false 但监听还在，" +
			"说明 Alive 与真实状态不一致")
	}
}

// TestCloseIsIdempotentAndKeepsAliveFalse Close 可以重复调用，且不会把 Alive 翻回 true。
//
// 为什么单独测：上层在"丢弃死流程"时会顺手再调一次 Close()（幂等回收），
// 如果第二次调用意外重置了状态，Alive() 会撒谎成 true，故障照旧。
func TestCloseIsIdempotentAndKeepsAliveFalse(t *testing.T) {
	flow, err := StartOAuthFlow(nil, nil)
	if err != nil {
		t.Fatalf("启动流程失败: %v", err)
	}

	flow.Close()
	flow.Close() // 第二次：应当被 closeOnce 挡住
	flow.Close()

	if flow.Alive() {
		t.Fatal("重复 Close 之后 Alive() 为 true —— 状态被重置了")
	}
	select {
	case <-flow.Done:
		t.Fatal("Close() 不应往 Done 写结果（它只回收监听，不宣告登录失败）")
	case <-time.After(120 * time.Millisecond):
	}
}
