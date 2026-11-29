// bindings_view_test.go 粘性绑定明细（2.20 /status sticky_bindings）的回归。
//
// 背景：此前 /status 只有 sticky_sessions 一个**数字**。用户报"几个对话都打
// 同一个号"时，从这个数字无法判断成因——是没绑上、绑错了、还是绑了但号不可用
// 被解绑了。明细让运维能直接读到「会话X → 账号Y，还剩多少秒过期」。
package session

import (
	"strings"
	"testing"
	"time"

	"workbuddy2api/internal/redisstore"
)

// TestBindingsReportsKeyUIDAndTTL 明细必须给出键、账号、剩余 TTL 三要素。
//
// 这三者缺一不可：只有键→不知分到哪个号；只有 uid→不知是哪个会话；
// 没有 TTL→不知这条绑定还能活多久（排查"刚绑上就没了"必需）。
func TestBindingsReportsKeyUIDAndTTL(t *testing.T) {
	r := New(Config{TTL: 30 * time.Minute, Store: redisstore.Noop{}})
	r.Bind("conv-a", "u1")
	r.Bind("conv-b", "u2")

	got := r.Bindings()
	if len(got) != 2 {
		t.Fatalf("应有 2 条绑定，实际 %d", len(got))
	}
	byKey := map[string]BindView{}
	for _, b := range got {
		byKey[b.Key] = b
	}
	if b, ok := byKey["conv-a"]; !ok {
		t.Fatalf("明细缺少 conv-a（实际 %v）", got)
	} else {
		if b.UID != "u1" {
			t.Errorf("conv-a 应绑 u1，实际 %s", b.UID)
		}
		if b.ExpiresInSeconds <= 0 || b.ExpiresInSeconds > int((30*time.Minute).Seconds()) {
			t.Errorf("conv-a 剩余 TTL 应在 (0, 1800] 秒内，实际 %d", b.ExpiresInSeconds)
		}
	}
}

// TestBindingsDistinguishesKeyKind 明细必须区分真会话键与派生兜底键。
//
// 为什么重要：fallback 键（"fb:" 前缀）是网关替无会话标识客户端**派生**的
// （首条 user 消息的哈希），运维看到它就知道"这个客户端没发 conversationId"，
// 与"客户端发了但被绑错号"是两种完全不同的成因，处置方式也不同。
func TestBindingsDistinguishesKeyKind(t *testing.T) {
	r := New(Config{TTL: time.Minute, Store: redisstore.Noop{}})
	r.Bind("conv-a", "u1")              // 真会话键
	r.Bind("fb:0123456789abcdef", "u2") // 派生兜底键

	got := r.Bindings()
	kinds := map[string]string{}
	for _, b := range got {
		kinds[b.Key] = b.KeyKind
	}
	if kinds["conv-a"] != "conversation" {
		t.Errorf("conv-a 的 KeyKind 应为 conversation，实际 %q", kinds["conv-a"])
	}
	if kinds["fb:0123456789abcdef"] != "fallback" {
		t.Errorf("fb: 前缀键的 KeyKind 应为 fallback，实际 %q", kinds["fb:0123456789abcdef"])
	}
}

// TestBindingsEmptyWhenNoBindings 无绑定时返回空切片而非 nil panic。
//
// handler 会把它直接序列化进 /status；nil 会变成 JSON null，
// 而空切片是 []。面板按数组渲染时后者更友好（不需要判空）。
func TestBindingsEmptyWhenNoBindings(t *testing.T) {
	r := New(Config{TTL: time.Minute, Store: redisstore.Noop{}})
	got := r.Bindings()
	if got == nil {
		t.Fatal("无绑定时应返回空切片（非 nil），避免 /status 输出 null")
	}
	if len(got) != 0 {
		t.Fatalf("无绑定时应为空，实际 %v", got)
	}
}

// TestBindingsSortedByRecentActivity 最近活跃的排在前面。
//
// 运维看这个列表是为了排查"当前正在用的会话"，最新的理应最先看到。
func TestBindingsSortedByRecentActivity(t *testing.T) {
	r := New(Config{TTL: time.Hour, Store: redisstore.Noop{}})
	r.Bind("old", "u1")
	time.Sleep(30 * time.Millisecond)
	r.Bind("new", "u2")

	got := r.Bindings()
	if len(got) != 2 {
		t.Fatalf("应有 2 条，实际 %d", len(got))
	}
	if got[0].Key != "new" {
		t.Fatalf("最近活跃的 new 应排第一，实际顺序 %s, %s", got[0].Key, got[1].Key)
	}
	// 排序判据用毫秒精度：秒级取整在 30ms 差值下会双双退化成 0，测不出顺序。
	if got[0].IdleMillis > got[1].IdleMillis {
		t.Fatalf("应按 IdleMillis 升序，实际 %d > %d", got[0].IdleMillis, got[1].IdleMillis)
	}
}

// TestBindingsShowsExpiredEntries 已过期未回收的绑定也要列出（剩余 TTL 为负）。
//
// 为什么列出来而不是隐藏：这些条目已不参与路由，但它们能解释"为什么这个会话
// 换了号"——隐藏会让运维以为"绑定从没建立过"，方向完全错。
func TestBindingsShowsExpiredEntries(t *testing.T) {
	r := New(Config{TTL: 50 * time.Millisecond, Store: redisstore.Noop{}})
	r.Bind("conv-a", "u1")
	time.Sleep(80 * time.Millisecond) // 超过 TTL，但未触发 GC

	got := r.Bindings()
	if len(got) != 1 {
		t.Fatalf("过期未回收的绑定也应列出，实际 %d 条", len(got))
	}
	// 判过期用毫秒精度：TTL=50ms 时 ExpiresInSeconds 截断后为 0，测不出负值。
	if got[0].ExpiresInMillis >= 0 {
		t.Fatalf("已过期条目的 ExpiresInMillis 应为负，实际 %d", got[0].ExpiresInMillis)
	}
}

// TestFallbackKeyUsesSharedPrefix 兜底键前缀必须是 fallbackKeyPrefix 常量。
//
// 单点定义的意义：Bindings() 靠这个前缀判 KeyKind。若 StickyFallbackKey 里
// 内联一份字面量（曾如此），改前缀时两处会不同步——绑定仍能建立，但
// KeyKind 会全部误判成 "conversation"，明细里再也看不出兜底键。
func TestFallbackKeyUsesSharedPrefix(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"hello"}]}`)
	key := StickyFallbackKey(body)
	if !strings.HasPrefix(key, fallbackKeyPrefix) {
		t.Fatalf("兜底键应以 %q 开头，实际 %q", fallbackKeyPrefix, key)
	}
}
