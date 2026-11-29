package upstream

import (
	"net/http"
	"testing"

	"workbuddy2api/internal/auth"
)

// TestOmitCodeBuddyRequest 开关为 true 时，chat/billing/refresh 三类出站
// 都必须**不发** X-CodeBuddy-Request。这是 3.31 A/B 实测开关的行为契约：
// 开关必须真的改变出站字节，否则 A/B 的 B 组测的还是 A 组。
func TestOmitCodeBuddyRequest(t *testing.T) {
	a := &auth.Auth{AccessToken: "at", UID: "u1", RefreshToken: "rt"}

	t.Run("默认发出", func(t *testing.T) {
		c := &Client{}
		for name, mk := range headerMakers() {
			req := mustRequest(t)
			mk(c, req, a)
			if got := req.Header.Get("X-CodeBuddy-Request"); got != "1" {
				t.Errorf("%s: 默认应发 1，实际 %q", name, got)
			}
		}
	})

	t.Run("开关关闭头部", func(t *testing.T) {
		c := &Client{OmitCodeBuddyRequest: true}
		for name, mk := range headerMakers() {
			req := mustRequest(t)
			mk(c, req, a)
			// 不能用 req.Header["X-CodeBuddy-Request"] 直接索引：Set 存的是规范化后的
			// X-Codebuddy-Request，原样 key 索引恒为不存在，会把伪测试伪装成通过。
			if got := req.Header.Get("X-CodeBuddy-Request"); got != "" {
				t.Errorf("%s: 开关打开后仍发了 %q，应完全不存在", name, got)
			}
		}
	})
}

// TestOmitFailsIfStillSet 自检：确认上面那条断言真能发现「还在发」。
// 若这条失败，说明断言口径又失效了，A/B 结论不可信。
func TestOmitFailsIfStillSet(t *testing.T) {
	req := mustRequest(t)
	req.Header.Set("X-CodeBuddy-Request", "1")
	if req.Header.Get("X-CodeBuddy-Request") != "1" {
		t.Fatal("断言口径失效：Set 之后 Get 拿不到，整个 A/B 验证无效")
	}
}

// TestOmitKeepsOtherHeaders 开关只能拿掉那一个头，不能顺手打掉别的指纹头。
// 否则 A/B 结果会被污染成「还缺了别的头」，结论不可用。
func TestOmitKeepsOtherHeaders(t *testing.T) {
	a := &auth.Auth{AccessToken: "at", UID: "u1"}
	c := &Client{OmitCodeBuddyRequest: true}
	req := mustRequest(t)
	c.ChatHeaders(req, a, "", ChatMeta{})

	for _, k := range []string{
		"User-Agent",
		"X-Machine-ID",
		"X-Session-ID",
		"X-Requested-With",
		"Accept-Language",
		"Origin",
	} {
		if req.Header.Get(k) == "" {
			t.Errorf("开关打开后 %s 丢失，A/B 对照被污染", k)
		}
	}
}

// headerMakers 三条独立注入路径。billing/refresh 不走 CommonHeaders，
// 各有绕过实现（见 injectCodeBuddyRequest 注释），必须分别覆盖。
func headerMakers() map[string]func(*Client, *http.Request, *auth.Auth) {
	return map[string]func(*Client, *http.Request, *auth.Auth){
		"chat":    func(c *Client, r *http.Request, a *auth.Auth) { c.ChatHeaders(r, a, "", ChatMeta{}) },
		"billing": func(c *Client, r *http.Request, a *auth.Auth) { c.BillingHeaders(r, a) },
		"refresh": func(c *Client, r *http.Request, a *auth.Auth) { c.RefreshHeaders(r, a) },
	}
}
