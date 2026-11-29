// realm_isolation_e2e_test.go 端到端 realm 隔离回归（2.20）。
//
// ── 为什么单独一个文件 ────────────────────────────────────────────────
//
// realm 分池的实现分三层（pool 选号 → wiring 闭包 → handler 协议解析），
// 每层都已各有测试，但**跨层的链路契约**此前没有锚点：
//
//	pool/realm_test.go      —— 断言 AvailableUIDsForRealm 的集合过滤
//	cmd/server/wiring_test.go —— 断言 realmAwareAvailableForModel 的闭包行为
//	（handler 层）              —— 此前**无**
//
// 而真正的风险恰在跨层：任何一层"看着没问题"的改动都能让 global 请求落到 cn
// 账号上（或反之），表现为**用户拿到错误的模型列表 / 计费记到错误的域**，
// 且因为两层各自测试都是绿的而极难定位。
//
// 本文件的用例一律走**完整 HTTP 路径**（httptest + NewHandler + 请求体带前缀），
// 断言最终**实际选中并出站**的账号 realm —— 不测中间函数，只测可观测结果。
package server

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/pool"
	"workbuddy2api/internal/session"
)

// realmE2EPool 构造含 cn/global 账号的池，确保 global 开关开启。
func realmE2EPool(t *testing.T) *pool.Pool {
	t.Helper()
	auth.SetGlobalEnabled(true)
	t.Cleanup(func() { auth.SetGlobalEnabled(true) })
	p := testPoolWith(
		&auth.Auth{UID: "cn-a", AccessToken: "at-cn-a", ExpiresAt: 9999999999, Domain: "www.codebuddy.cn"},
		&auth.Auth{UID: "cn-b", AccessToken: "at-cn-b", ExpiresAt: 9999999999, Domain: "www.codebuddy.cn"},
		&auth.Auth{UID: "gl-a", AccessToken: "at-gl-a", ExpiresAt: 9999999999, Domain: "www.workbuddy.ai"},
		&auth.Auth{UID: "gl-b", AccessToken: "at-gl-b", ExpiresAt: 9999999999, Domain: "www.workbuddy.ai"},
	)
	return p
}

// realmE2EHandler 用一个在出站 Bearer 上做断言的 fake upstream，
// 把"实际用了哪个账号"暴露给用例（token 唯一对应 uid）。
func realmE2EHandler(t *testing.T, p *pool.Pool) (*Handler, *[]string) {
	t.Helper()
	var used []string
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		used = append(used, strings.TrimPrefix(authz, "Bearer "))
		return 200, sseOK, true
	})
	h := NewHandler(Config{
		Pool:         p,
		Upstream:     up,
		SoftCooldown: time.Minute,
	})
	return h, &used
}

// doChat 发一次请求，返回响应码。
func doChat(h *Handler, body string) int {
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

// TestRealmIsolationGlobalPrefixNeverHitsCNAccount global: 前缀的请求
// 绝不允许选中 cn 账号。这是"国际版/国内版不混"的**主锚点**。
//
// 连发多次（选号是加权随机，单次命中是运气，多次才构成证据）。
func TestRealmIsolationGlobalPrefixNeverHitsCNAccount(t *testing.T) {
	p := realmE2EPool(t)
	h, used := realmE2EHandler(t, p)

	const rounds = 30
	for i := 0; i < rounds; i++ {
		code := doChat(h, `{"model":"global:gpt-5.4","messages":[{"role":"user","content":"hi"}]}`)
		if code != 200 {
			t.Fatalf("第 %d 次请求 code=%d，预期 200", i, code)
		}
	}
	if len(*used) == 0 {
		t.Fatal("没有任何出站请求被记录（测试自身失效，不是通过）")
	}
	for _, tok := range *used {
		if strings.HasPrefix(tok, "at-cn-") {
			t.Fatalf("global: 前缀请求选中了 CN 账号（%s）—— 跨域泄漏！"+
				"本用例是 realm 隔离的主锚点，失败说明某一层的过滤被改掉了（本轮全部出站：%v）",
				tok, *used)
		}
	}
}

// TestRealmIsolationCNPrefixNeverHitsGlobalAccount 反向：裸名/cn: 前缀绝不选中 global 账号。
//
// 裸名（无前缀）是最常见的调用形态，按契约走 cn。
func TestRealmIsolationCNPrefixNeverHitsGlobalAccount(t *testing.T) {
	cases := []struct {
		name  string
		model string
	}{
		{"裸名（无前缀）", "glm-5.2"},
		{"显式 cn 前缀", "cn:glm-5.2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := realmE2EPool(t)
			h, used := realmE2EHandler(t, p)

			body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, tc.model)
			for i := 0; i < 30; i++ {
				if code := doChat(h, body); code != 200 {
					t.Fatalf("第 %d 次请求 code=%d", i, code)
				}
			}
			if len(*used) == 0 {
				t.Fatal("没有任何出站请求被记录（测试自身失效）")
			}
			for _, tok := range *used {
				if strings.HasPrefix(tok, "at-gl-") {
					t.Fatalf("模型 %q 选中了 global 账号（%s）—— 跨域泄漏！出站：%v",
						tc.model, tok, *used)
				}
			}
		})
	}
}

// TestRealmIsolationStickyBindingDoesNotCrossRealm 粘性绑定不得跨域。
//
// 这是最容易被忽略的路径：会话先以 cn 模型建立绑定，随后**同一会话换用 global
// 模型**。若粘性命中校验不按 realm 过滤，会话会被钉在 cn 号上服务 global 请求。
//
// ★ 关于本用例的构造（反向注入验证过，勿随意"简化"）：
//
//	生产链路上防跨域有**两层**防御：
//	  第一层 pool 侧—— wiring 注入的 AvailableForModel 闭包按 realm 过滤可用集合，
//	                于是 ResolveForModel 压根不会把 cn 号返给 global 请求；
//	  第二层 handler 侧—— 粘性命中后仍校验 `acct.Realm() != realm` 才采用。
//
//	若测试里把闭包写成"正确过滤"的形态，第一层就把跨域拦住了，第二层**永远不被
//	触发** —— 这时把 handler 的 realm 校验删掉，测试依然全绿（本用例初版正是如此，
//	反向注入时抓到假绿）。
//
//	因此这里**刻意让闭包不过滤 realm**（返回全池可用账号），把第二层防御单独
//	暴露出来。这样 handler 侧的 realm 校验一旦被删，本用例立刻变红。
//
//	这不是"测试写得不对"：两层是独立的防御，各自都需要锚点。闭包层的正确性由
//	cmd/server/wiring_test.go 覆盖，本用例专职守 handler 层。
func TestRealmIsolationStickyBindingDoesNotCrossRealm(t *testing.T) {
	st := newBindStore()
	sess := session.New(session.Config{
		TTL:   time.Minute,
		Store: st,
		// ★ 故意不过滤 realm：把 handler 侧的第二层防御暴露为唯一防线（见上方注释）。
		AvailableForModel: func(model string) []string {
			return []string{"cn-a", "cn-b", "gl-a", "gl-b"}
		},
	})

	p := realmE2EPool(t)
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		return 200, sseOK, true
	})
	h := NewHandler(Config{Pool: p, Upstream: up, Session: sess, SoftCooldown: time.Minute})

	// ① 直接预置一条 cn 绑定（**不靠分配**）：模拟"该会话此前用 cn 模型，绑在 cn-a"。
	//
	// 为什么不靠第一次请求自然建立绑定：闭包不过滤 realm 时，分配阶段本身就可能
	// 挑中 gl- 号（实测如此），于是"绑定到 cn 号"这个前置条件根本建立不起来 ——
	// 被测的是分配阶段，而不是我们要守的"命中校验"阶段。
	// 显式 Bind 把前置条件钉死，让用例精确对准 ResolveForModel 的**命中路径**。
	sess.Bind("conv-x", "cn-a")
	if bound, ok := st.lastUID("conv-x"); !ok || bound != "cn-a" {
		t.Fatalf("前置条件未建立：应预置绑定 cn-a，实际 %s ok=%v", bound, ok)
	}

	// ② 同一会话用 global 模型发起请求 → handler 必须发现"命中号的 realm 不符"
	//    而解绑重分配，绝不能继续用 cn-a 服务 global 请求。
	for i := 0; i < 5; i++ {
		if code := doChat(h, `{"model":"global:gpt-5.4","messages":[],"metadata":{"conversation_id":"conv-x"}}`); code != 200 {
			t.Fatalf("第 %d 次 global 请求 code=%d", i, code)
		}
	}
	after, ok := st.lastUID("conv-x")
	if !ok {
		t.Fatal("global 请求后应重新建立绑定")
	}
	if strings.HasPrefix(after, "cn-") {
		t.Fatalf("会话改用 global 模型后绑定仍是 CN 号（%s）—— "+
			"handler 的粘性命中校验没按 realm 过滤，会话被钉在 CN 号上服务 global 请求", after)
	}
}

// TestRealmIsolationGlobalDisabledFallsBackToCN 逃生门：global.enabled=false 时
// 即便账号 realm 是 global，也不得被 global: 前缀选中（auth.SetGlobalEnabled 全局闸）。
//
// 与上面三条方向相反，锁定"关掉开关就彻底关掉"，避免半开状态。
func TestRealmIsolationGlobalDisabledFallsBackToCN(t *testing.T) {
	p := realmE2EPool(t)
	auth.SetGlobalEnabled(false)
	t.Cleanup(func() { auth.SetGlobalEnabled(true) })

	h, used := realmE2EHandler(t, p)

	// global 闸关闭 → global 账号不可服务，global: 请求应拿不到号（503）而非回落 CN 号。
	code := doChat(h, `{"model":"global:gpt-5.4","messages":[{"role":"user","content":"hi"}]}`)
	if code == 200 {
		for _, tok := range *used {
			t.Fatalf("global 开关关闭时 global: 请求不应成功（实际出站 %s）—— "+
				"若此处成功且用了 CN 号，说明逃生门被绕过", tok)
		}
	}
}
