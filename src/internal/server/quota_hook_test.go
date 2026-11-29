package server

import (
	"testing"
	"time"
)

// TestDoneNotesQuotaUsageForAllRealms3.28：done()必须把用量记进额度账本，
//且**跨域**都记 ——不只是 cn/global。
//
// ──这条测试拦的是什么 ─────────────────────────────────────────────
//
//3.21建额度账本时只在 cn/global的 handler路径上调了 NoteQuotaUsage。
//qoder / trae / codearts各有独立 handler，从来没调过 ——
//结果模型广场里这三个域的额度条永远是空的（用户实测发现）。
//
//修法是把记账收到 chatStat.done()（唯一公共汇合点）。这条测试用假钩子
//直接验证「done()到底交出了什么」，不绕 Pool ——判据落在目标行为上。
func TestDoneNotesQuotaUsageForAllRealms(t *testing.T) {
	type call struct {
		uid, model string
		tokens int64
	}
	var got []call

	quotaUsageHook = func(uid, bareModel string, tokens int64) {
		got = append(got, call{uid, bareModel, tokens})
	}
	defer func() { quotaUsageHook = nil }()

	cases := []struct {
		name, uid, model string
		prompt, completion int
		wantBare string
	}{
		{"qoder域", "u-qoder", "qoder:dfmodel",100,50, "dfmodel"},
		{"trae域", "u-trae", "trae:seed-code-pro-0430",200,80, "seed-code-pro-0430"},
		{"codearts域", "u-ca", "codearts:my-model",30,20, "my-model"},
		{"cn域", "u-cn", "cn:step-5-preview",10,5, "step-5-preview"},
		{"global域", "u-g", "global:deepseek-v4.1-flash",7,3, "deepseek-v4.1-flash"},
	}

	for _, c := range cases {
		got = nil
		st := &chatStat{
			start: time.Now(),
			model: c.model,
			mode: "stream",
			uid: c.uid,
			status:200,
			hasUsage: true,
			prompt: c.prompt,
			toks: c.completion,
		}
		st.done()

		if len(got) !=1 {
			t.Fatalf("%s:期望记账1次，实际 %d次", c.name, len(got))
		}
		g := got[0]
		if g.model != c.wantBare {
			t.Fatalf("%s:模型名没转成裸名 —— got=%q want=%q （账本按裸名建键，不转则模型广场按 id查不到）",
				c.name, g.model, c.wantBare)
		}
		if g.uid != c.uid {
			t.Fatalf("%s: uid错 got=%q want=%q", c.name, g.uid, c.uid)
		}
		want := int64(c.prompt + c.completion)
		if g.tokens != want {
			t.Fatalf("%s: token错 got=%d want=%d", c.name, g.tokens, want)
		}
	}
}

// TestDoneSkipsQuotaWhenNoUsage3.28：hasUsage=false时不得记账。
//
// ──为什么这个构造要「有值但 hasUsage=false」──────────────────────
//
//第一版我写成 hasUsage=false且 prompt/toks全零，反向注入（删掉
//hasUsage判断）时测试**仍然绿** ——因为后面的 tokens>0把调用拦住了。
//两条防线互相遮蔽，测不出 hasUsage到底生效没有（伪通过，实测踩过）。
//
//所以必须给非零 token：这样只有 hasUsage真正起作用才会「不记账」。
func TestDoneSkipsQuotaWhenNoUsage(t *testing.T) {
	called :=0
	var sawTokens int64 = -999
	quotaUsageHook = func(uid, bareModel string, tokens int64) {
		called++
		sawTokens = tokens
	}
	defer func() { quotaUsageHook = nil }()

	st := &chatStat{
		start: time.Now(),
		model: "cn:m1",
		mode: "sync",
		uid: "u-x",
		status:200,
		hasUsage: false, //上游没给 usage
		prompt:500, //有值：用来区分「被 hasUsage拦住」还是「被 tokens>0拦住」
		toks:300,
	}
	st.done()

	if called !=0 {
		t.Fatalf("hasUsage=false却记了账（记了 %d token）——会把「没测到」写成「用了0」", sawTokens)
	}
}

// TestDoneQuotaToleranceNegativeToks3.28：toks<0是「观测缺失」哨兵，不得把负值记进账本。
//
//非流式缺 completion_tokens时 completionTokens返回 -1，而 hasUsage仍为真。
//此时只能记 prompt部分。
func TestDoneQuotaToleranceNegativeToks(t *testing.T) {
	var tokens int64 = -999
	quotaUsageHook = func(uid, bareModel string, tk int64) { tokens = tk }
	defer func() { quotaUsageHook = nil }()

	st := &chatStat{
		start: time.Now(),
		model: "cn:m2",
		mode: "sync",
		uid: "u-y",
		status:200,
		hasUsage: true,
		prompt:123,
		toks: -1, //哨兵
	}
	st.done()

	if tokens !=123 {
		t.Fatalf("toks<0时只该记 prompt=123，实际记了 %d", tokens)
	}
}