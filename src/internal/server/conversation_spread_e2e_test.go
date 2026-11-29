// conversation_spread_e2e_test.go 端到端「不同对话优先用不同账号」回归（2.20）。
//
// ── 为什么需要这个锚点 ──────────────────────────────────────────────
//
// 用户的原始诉求第一条就是「不同对话能优先调用不同账户」。但此前**没有任何测试
// 锁住跨层的这条行为**：
//
//	session/session_test.go   —— 只测 Router 自身（给定 key 返回稳定 uid）
//	handler 层                —— 只测 realm 隔离，不测"多对话是否分散"
//
// 缺口在于：Router 的分散策略（"优先空闲账号"哈希）由 wiring 注入的 Available 闭包
// 决定。若闭包退化成"总返回同一个号"，Router 单测仍全绿，但用户看到的是
// **所有对话都挤在同一个账号上** —— 正是"体感不明显"的观感。
//
// 本文件的用例一律走**完整 HTTP 路径**（httptest + NewHandler + 真 Session Router），
// 断言最终**实际出站**的账号分布。
//
// ── 一个关键前提：绑定只在成功后建立 ────────────────────────────────
//
// handler.go 的 Session.Bind 只在**请求成功路径**调用；失败路径 fail() 会解绑。
// 所以本文件的 fake upstream 必须返回 200，否则 sticky_stats 恒 0、
// 绑定永远建立不起来（这正是线上账号池不稳时粘性看着"没生效"的真因）。
package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/pool"
	"workbuddy2api/internal/session"
)

// spreadPool 构造 4 个健康 CN 账号的池（单 realm，排除 realm 干扰）。
func spreadPool(t *testing.T) *pool.Pool {
	t.Helper()
	return testPoolWith(
		&auth.Auth{UID: "cn-a", AccessToken: "at-cn-a", ExpiresAt: 9999999999, Domain: "www.codebuddy.cn"},
		&auth.Auth{UID: "cn-b", AccessToken: "at-cn-b", ExpiresAt: 9999999999, Domain: "www.codebuddy.cn"},
		&auth.Auth{UID: "cn-c", AccessToken: "at-cn-c", ExpiresAt: 9999999999, Domain: "www.codebuddy.cn"},
		&auth.Auth{UID: "cn-d", AccessToken: "at-cn-d", ExpiresAt: 9999999999, Domain: "www.codebuddy.cn"},
	)
}

// spreadHandler 装配带**真** Session Router 的 handler，并返回出站账号记录。
//
// 与 realmE2EHandler 的差异：这里必须注入 NewRouter，因为"分散"这件事由
// Session 层负责；Session==nil 时 handler 走纯轮换，测不出粘性分散。
func spreadHandler(t *testing.T, p *pool.Pool) (*Handler, *[]string, *session.Router) {
	t.Helper()
	var used []string
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		used = append(used, strings.TrimPrefix(authz, "Bearer "))
		return 200, sseOK, true
	})

	router := session.New(session.Config{
		TTL:        30 * time.Minute,
		GCInterval: time.Hour, // 测试内不触发 GC
		Available:  p.AvailableUIDs,
		// 按模型可用性：测试里所有模型都可用，直接复用 Available。
		AvailableForModel: func(string) []string { return p.AvailableUIDs() },
	})
	t.Cleanup(router.StopGC)

	h := NewHandler(Config{
		Pool:         p,
		Upstream:     up,
		Session:      router,
		SoftCooldown: time.Minute,
	})
	return h, &used, router
}

// chatBody 构造带指定 conversation_id 的最小合法请求体。
func chatBody(convID string) string {
	return `{"model":"claude-sonnet-4","stream":true,"conversation_id":"` + convID +
		`","messages":[{"role":"user","content":"hi"}]}`
}

// TestDifferentConversationsSpreadAcrossAccounts 是用户诉求第一条的主锚点：
// **多个不同对话并发首轮，应分散到不同账号**，而不是全挤在一个号上。
//
// 为什么用"首轮"：轮次相同才能排除"同一会话的第 2 轮理应复用同一号"的干扰。
// 这里每个 conversation_id 只发一次，观察的是**首次分配**的分散度。
func TestDifferentConversationsSpreadAcrossAccounts(t *testing.T) {
	p := spreadPool(t)
	h, used, router := spreadHandler(t, p)

	convs := []string{"convA", "convB", "convC", "convD"}
	for _, c := range convs {
		if code := doChat(h, chatBody(c)); code != 200 {
			t.Fatalf("对话 %s 返回 %d，期望 200（fake upstream 恒返回 200）", c, code)
		}
	}

	distinct := map[string]bool{}
	for _, u := range *used {
		distinct[u] = true
	}

	// 4 个对话、4 个可用账号：理想情况全不同。但分配策略是哈希（确定性），
	// 不保证恰好铺满 4 个。**判据取"至少 2 个不同账号"** —— 这足以证伪
	// "所有对话挤在一个号上"（用户的实际抱怨），又不依赖哈希的偶然结果。
	if len(distinct) < 2 {
		t.Fatalf("4 个不同对话全部落在同一账号上（used=%v）—— '不同对话优先用不同账户'未生效", *used)
	}

	// 绑定必须真的建立起来（否则"分散"只是一次性轮换，不是粘性路由）。
	bindings := router.Bindings()
	if len(bindings) != len(convs) {
		t.Fatalf("期望 %d 条粘性绑定，实际 %d 条（used=%v）—— 绑定未建立，"+
			"检查是否所有请求都走了失败路径（Bind 只在成功后调用）",
			len(convs), len(bindings), *used)
	}

	stats := router.Stats()
	if stats.Assigned != int64(len(convs)) {
		t.Fatalf("assigned 期望 %d，实际 %d —— 新分配计数不对", len(convs), stats.Assigned)
	}
	if stats.Unbound != 0 {
		t.Fatalf("unbound 期望 0，实际 %d —— 绑定建立后又被解绑，账号池不稳", stats.Unbound)
	}
}

// TestSameConversationSticksToSameAccount 锁住粘性的**另一半语义**：
// 分散不能散过头 —— 同一个对话的后续轮次必须复用同一账号。
//
// 这两条合起来才是完整契约：**跨对话分散 + 对话内稳定**。
// 只测其中一条的话，实现退化到另一侧（全随机 / 全固定）都能蒙混过关。
func TestSameConversationSticksToSameAccount(t *testing.T) {
	p := spreadPool(t)
	h, used, _ := spreadHandler(t, p)

	const rounds = 5
	for i := 0; i < rounds; i++ {
		if code := doChat(h, chatBody("conv-sticky")); code != 200 {
			t.Fatalf("第 %d 轮返回 %d，期望 200", i+1, code)
		}
	}

	if len(*used) != rounds {
		t.Fatalf("期望 %d 次出站记录，实际 %d", rounds, len(*used))
	}
	first := (*used)[0]
	for i, u := range *used {
		if u != first {
			t.Fatalf("同一对话第 %d 轮换到了别的账号：%s → %s（used=%v）——"+
				"对话内稳定性被破坏", i+1, first, u, *used)
		}
	}
}

// TestBindingSurvivesAcrossRequests 锁住粘性的持久性：绑定建立后，
// 后续请求应走**快路径命中**（hit_fast），而不是重新分配。
//
// 这是 sticky_stats 的语义锚点：hit_fast 恒 0 说明快路径从未命中，
// 粘性等于没生效（每次都重新选号）。
func TestBindingSurvivesAcrossRequests(t *testing.T) {
	p := spreadPool(t)
	h, _, router := spreadHandler(t, p)

	doChat(h, chatBody("conv-hit"))
	// 第 1 次是 miss（首次分配），之后若干次应是 hit。
	for i := 0; i < 3; i++ {
		doChat(h, chatBody("conv-hit"))
	}

	stats := router.Stats()
	if stats.Assigned != 1 {
		t.Fatalf("assigned 期望 1（只应分配一次），实际 %d —— 每轮都在重新分配", stats.Assigned)
	}
	if stats.HitFast < 3 {
		t.Fatalf("hit_fast 期望 >= 3，实际 %d —— 快路径未命中，粘性形同虚设", stats.HitFast)
	}
}

// TestHashSpreadIsNotSequentialOrConstant 直接锁**哈希分散策略本身**，
// 绕过上面那条用例的 `bound`（已绑定去重）效应。
//
// ── 为什么需要这条（一条真实的假绿教训）────────────────────────────
//
// TestDifferentConversationsSpreadAcrossAccounts 第一版写完时是绿的，我拿
// "把分配改成恒取 pool2[0]"去注入，结果**它照样绿** —— 因为已绑定的号会被
// `bound` 集合排除，恒取第 0 个也会顺次拿到不同号。也就是说那条用例实际测的是
// "绑定去重"，**根本没测到分散**。换成"可用池只暴露 1 个号"这种更极端的注入它才红。
//
// 这条用例改为**直接对 Router 断言**（不经 HTTP、无历史绑定干扰）：
// 一批不同的 key 在**同一个空 Router** 上首次解析，结果必须铺开到多个账号。
// 判据是"不能全部相同"—— 这正是 `hashIndex` 退化（改成 `0` / 常量）的精确指纹。
func TestHashSpreadIsNotSequentialOrConstant(t *testing.T) {
	p := spreadPool(t)
	router := session.New(session.Config{
		TTL:               30 * time.Minute,
		GCInterval:        time.Hour,
		Available:         p.AvailableUIDs,
		AvailableForModel: func(string) []string { return p.AvailableUIDs() },
	})
	t.Cleanup(router.StopGC)

	// 取足够多的 key：哈希偶发碰撞不可避免，但 24 个 key 全撞一个号的概率
	// 低到可以忽略（4 个号，概率 4 * (1/4)^24）。用确定性 key 保证可复现。
	seen := map[string]int{}
	const n = 24
	for i := 0; i < n; i++ {
		key := fmt.Sprintf("spread-key-%02d", i)
		uid, ok := router.ResolveForModel(key, "claude-sonnet-4")
		if !ok {
			t.Fatalf("key %s 解析失败（可用池为空？）", key)
		}
		seen[uid]++
	}

	if len(seen) < 2 {
		t.Fatalf("%d 个不同 key 全部落到同一个账号（%v）—— "+
			"哈希分散策略退化成常量/顺序选取", n, seen)
	}
	// 更强的判据：4 个可用号应当都被用到（哈希在 24 个样本上铺开 4 个桶）。
	if len(seen) != 4 {
		t.Logf("提示：%d 个 key 只铺开到 %d 个账号（%v）—— 未达理想分散度，但已不是退化",
			n, len(seen), seen)
	}
}
