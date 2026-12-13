package server

// minimax_test.go MiniMax 域接入层的行为测试。
//
// 锚点（每条都对应一个真实会坏的场景）：
//   - messages → 单条 content 的压平：上游没有 messages 数组，漏压平就发不出请求；
//   - sink 的流式/非流式两种输出形态：非流式丢 content 会让客户端拿到空回复；
//   - 积分不足（ErrHardCredit）**不能**映射成 ErrClient —— 那会喂连败计数、
//     把一个只是今天额度用完的健康号熔断掉；
//   - 模型条目只标实测确认的能力，不编造 supports_tool_call。

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"workbuddy2api/internal/minimax"
	"workbuddy2api/internal/pool"
	"workbuddy2api/internal/upstream"
)

// TestMinimaxPromptFlattensMessages 压平：角色标记 + 原文齐全，顺序不变。
func TestMinimaxPromptFlattensMessages(t *testing.T) {
	body := []byte(`{"messages":[
		{"role":"system","content":"你是助手"},
		{"role":"user","content":"第一问"},
		{"role":"assistant","content":"第一答"},
		{"role":"user","content":"第二问"}
	]}`)
	got, err := minimaxPromptFromBody(body)
	if err != nil {
		t.Fatalf("压平失败：%v", err)
	}
	for _, want := range []string{"[system]\n你是助手", "[user]\n第一问", "[assistant]\n第一答", "[user]\n第二问"} {
		if !strings.Contains(got, want) {
			t.Fatalf("压平结果缺 %q：\n%s", want, got)
		}
	}
	// 顺序必须与对话一致（否则模型会读成倒序对话）。
	i1 := strings.Index(got, "第一问")
	i2 := strings.Index(got, "第一答")
	i3 := strings.Index(got, "第二问")
	if !(i1 >= 0 && i1 < i2 && i2 < i3) {
		t.Fatalf("顺序错乱：%d/%d/%d\n%s", i1, i2, i3, got)
	}
}

// TestMinimaxPromptRejectsEmpty 没有可用文本时必须报错，不能发一条空 content 上游。
func TestMinimaxPromptRejectsEmpty(t *testing.T) {
	if _, err := minimaxPromptFromBody([]byte(`{"messages":[]}`)); err == nil {
		t.Fatal("空 messages 应报错")
	}
	if _, err := minimaxPromptFromBody([]byte(`not json`)); err == nil {
		t.Fatal("坏 JSON 应报错")
	}
	// 只有图片没有文本：也算无可发送内容（图片在压平时被标成 [image omitted]，
	// 那不是"可发送的文本内容"）。
	only := []byte(`{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"x"}}]}]}`)
	got, err := minimaxPromptFromBody(only)
	if err != nil {
		t.Fatalf("只有图片时不应报错（会带 [image omitted]）：%v", err)
	}
	if !strings.Contains(got, "[image omitted]") {
		t.Fatalf("图片应显式标注 [image omitted]，实际：%q", got)
	}
}

// TestMinimaxSinkNonStreamAggregates 非流式：多块文本拼成一条 assistant 消息。
func TestMinimaxSinkNonStreamAggregates(t *testing.T) {
	rec := httptest.NewRecorder()
	sink := newMinimaxSink(rec, "MiniMax-M3", false)
	for _, c := range []string{"Hey", "!", " 我在"} {
		if err := sink.emitDelta(c); err != nil {
			t.Fatalf("emitDelta: %v", err)
		}
	}
	sink.finish()

	var resp struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应非 JSON：%v\n%s", err, rec.Body.String())
	}
	if len(resp.Choices) != 1 {
		t.Fatalf("choices 条数=%d want 1", len(resp.Choices))
	}
	if got := resp.Choices[0].Message.Content; got != "Hey! 我在" {
		t.Fatalf("content=%q want %q", got, "Hey! 我在")
	}
	if resp.Choices[0].Message.Role != "assistant" {
		t.Fatalf("role=%q want assistant", resp.Choices[0].Message.Role)
	}
	if resp.Model != "MiniMax-M3" {
		t.Fatalf("model=%q want MiniMax-M3", resp.Model)
	}
}

// TestMinimaxSinkStreamWritesSSE 流式：逐块 SSE + 收尾 finish 帧 + [DONE]。
func TestMinimaxSinkStreamWritesSSE(t *testing.T) {
	rec := httptest.NewRecorder()
	sink := newMinimaxSink(rec, "MiniMax-M3.1-Flash", true)
	if sink.wroteHead {
		t.Fatal("写第一块之前不该有响应头")
	}
	_ = sink.emitDelta("收")
	if !sink.wroteHead {
		t.Fatal("写第一块之后必须有响应头")
	}
	_ = sink.emitDelta("到")
	sink.finish()

	body := rec.Body.String()
	if !strings.Contains(body, `"content":"收"`) || !strings.Contains(body, `"content":"到"`) {
		t.Fatalf("SSE 缺内容帧：\n%s", body)
	}
	if !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("SSE 应以 [DONE] 收尾：\n%s", body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("Content-Type=%q want text/event-stream", ct)
	}
}

// TestMinimaxErrMapping 积分不足→ErrBadParams（不罚号），401→ErrSessionDead。
//
// 这条是**额度类错误不能喂连败计数**的守卫：ErrClient 会触发连败/熔断，
// 而「今天额度用完」不是账号坏了。
func TestMinimaxErrMapping(t *testing.T) {
	cases := []struct {
		in   minimax.ErrKind
		want upstream.ErrKind
	}{
		{minimax.ErrHardCredit, upstream.ErrBadParams},
		{minimax.ErrSoftRate, upstream.ErrServer},
		{minimax.ErrSessionDead, upstream.ErrSessionDead},
		{minimax.ErrServer, upstream.ErrServer},
		{minimax.ErrClient, upstream.ErrClient},
	}
	for _, c := range cases {
		if got := minimaxErrToUpstream(c.in); got != c.want {
			t.Errorf("%v → %v want %v", c.in, got, c.want)
		}
	}
	if minimaxErrToUpstream(minimax.ErrHardCredit) == upstream.ErrClient {
		t.Fatal("积分不足绝不能映射成 ErrClient（会误熔断健康号）")
	}
}

// TestMinimaxModelEntries 模型条目：前缀、上下文、**不编造能力字段**。
//
// ★ 3.68：`minimaxModelEntries` 从「无参纯静态」改成「读探测缓存」，
// 这个测试跟着改两处：
//
//  1. 调 `h.minimaxModelEntries()` 需要 Handler（缓存挂在 Handler 上）
//  2. `minimax_source` 不再是恒定的 "static" —— 无缓存时是 static，
//     探测到之后是 cache。断言改成「必须是三种合法值之一」，
//     锚在「来源标记存在且合法」这个行为上，不锚死某一个字面值
//     （否则探测成功那天这条测试会红，而那不是 bug）。
//
// 同时补一条：M4 必须在兜底名单里 —— 上游 2026-12-11 已上线，
// 静态表漏了它正是这次改动的起因。
func TestMinimaxModelEntries(t *testing.T) {
	// 用一个空池的 Handler：无 minimax 账号 → 探测起不来 → 回静态表。
	// 这正好把「静态兜底」这条路径测到（不需要真账号、不碰网络）。
	h := &Handler{cfg: Config{Pool: pool.New("")}}
	entries := h.minimaxModelEntries()
	if len(entries) != len(minimaxStaticModels) {
		t.Fatalf("条目数=%d want %d（无账号时应回静态兜底）", len(entries), len(minimaxStaticModels))
	}
	byID := map[string]map[string]any{}
	for _, e := range entries {
		id, _ := e["id"].(string)
		if !strings.HasPrefix(id, "minimax:") {
			t.Fatalf("id 缺 minimax: 前缀：%q", id)
		}
		byID[strings.TrimPrefix(id, "minimax:")] = e
		// 能力字段只标实测确认的：tools/reasoning 未接线，不能标。
		if _, ok := e["supports_tool_call"]; ok {
			t.Errorf("%s 未验证工具通道，不应标 supports_tool_call", id)
		}
		if _, ok := e["supports_reasoning"]; ok {
			t.Errorf("%s 思考档位未接线，不应标 supports_reasoning", id)
		}
		// 3.68：来源标记必须是三种合法值之一（probe / cache / static）。
		switch e["minimax_source"] {
		case "probe", "cache", "static":
		default:
			t.Errorf("%s minimax_source=%v 不是合法来源标记", id, e["minimax_source"])
		}
	}
	flash, ok := byID["MiniMax-M3.1-Flash"]
	if !ok {
		t.Fatal("缺 MiniMax-M3.1-Flash 条目")
	}
	if ctx, _ := flash["context_length"].(int64); ctx != 1000000 {
		t.Fatalf("M3.1-Flash context_length=%v want 1000000（实测值）", flash["context_length"])
	}
	// 3.68：M4 上游已上线，兜底名单不能漏（漏了就是这次改动的原始症状）。
	if _, ok := byID["MiniMax-M4"]; !ok {
		t.Error("兜底名单缺 MiniMax-M4 —— 上游 2026-12-11 已有该模型")
	}
}

// TestResolveModelMinimax minimax: 前缀必须被识别，否则请求会被当成 cn 裸名打到 WorkBuddy 上游。
func TestResolveModelMinimax(t *testing.T) {
	realm, bare := resolveModel("minimax:MiniMax-M3")
	if realm != "minimax" || bare != "MiniMax-M3" {
		t.Fatalf("resolveModel = (%q,%q) want (minimax,MiniMax-M3)", realm, bare)
	}
	if got := realmOfModel("minimax:MiniMax-M3"); got != "minimax" {
		t.Fatalf("realmOfModel=%q want minimax", got)
	}
	// 冒号前不是枚举段时整体当裸名（不能被误剥）。
	if realm, bare := resolveModel("deepseek:v3"); realm != "cn" || bare != "deepseek:v3" {
		t.Fatalf("resolveModel(deepseek:v3) = (%q,%q) want (cn,deepseek:v3)", realm, bare)
	}
}
