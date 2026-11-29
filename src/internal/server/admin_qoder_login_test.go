package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"workbuddy2api/internal/logring"
)

// TestQoderLoginStartHonorsRealm 守护「/admin/login/qoder/start 尊重请求体 realm」。
//
// ★ 为什么需要这条测试（2.43 回归）：
// 早前"去掉国际版登录链路"时，这里被改成 `realm := "cn"` 写死 —— 面板再传
// `{"realm":"intl"}` 也只会拿到国内版的授权链接，且响应里的 realm 回显 "cn"。
// 后来结论被推翻（国际版确实有签到活动），恢复双区域。这条测试钉住：
//
//	body {realm:intl} → 响应 realm=intl，且授权 URL 指向国际版站点（qoder.com）；
//	body {realm:cn}   → 响应 realm=cn，授权 URL 指向国内版站点（qoder.cn）；
//	body 缺失/非法     → 回落 cn（保持旧面板兼容），不得报错。
//
// 只断言"路由与 realm 透传"，不对上游发起真实请求（NewLoginSession 是纯本地
// 组装 PKCE/challenge，不联网），故可在单测里直接跑。
func TestQoderLoginStartHonorsRealm(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		wantRealm string
		wantInURL string
	}{
		{"国际版", `{"realm":"intl"}`, "intl", "qoder.com/device/selectAccounts"},
		{"国内版", `{"realm":"cn"}`, "cn", "qoder.cn/device/selectAccounts"},
		{"缺省回落 cn", ``, "cn", "qoder.cn"},
		{"非法值回落 cn", `{"realm":"bogus"}`, "cn", "qoder.cn"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newPanelHandler(t, logring.NewRing(64))
			w := doPanel(h, "POST", "/admin/login/qoder/start", tc.body)
			if w.Code != http.StatusOK {
				t.Fatalf("start 应 200，实际 %d：%s", w.Code, w.Body.String())
			}
			got := map[string]any{}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatalf("响应不是 JSON：%v", err)
			}
			if got["realm"] != tc.wantRealm {
				t.Errorf("响应 realm=%v，期望 %q", got["realm"], tc.wantRealm)
			}
			url, _ := got["login_url"].(string)
			if url == "" {
				t.Fatal("login_url 为空")
			}
			if !strings.Contains(url, tc.wantInURL) {
				t.Errorf("授权 URL 未指向期望区域（应含 %q）：%s", tc.wantInURL, url)
			}
		})
	}
}
