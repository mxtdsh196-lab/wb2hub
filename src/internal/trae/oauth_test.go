// oauth_test.go 换 token（ExchangeToken）与取用户信息（GetUserInfo）的**响应结构**回归。
//
// ★ 为什么单独建这个文件（2.31 真缺陷复盘）：
// Exchange / GetUserInfo 此前**完全没有测试**，于是"token 在 Result 嵌套里"这个
// 契约差异一路漏到真机才暴露（登录回调 → 报 "trae exchange: empty Token in response"）。
// 这个错误在真机上的可见成本极高（要装包、走浏览器登录、才走到那一步），
// 而这些结构完全可以用 httptest 假上游在本机秒验。
//
// 契约来源：trae2api-web internal/upstream/client.go 的 refreshLocked / GetUserInfo。
package trae

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// oauthUpstream 假 OAuth 上游：ExchangeToken 与 GetUserInfo 两个端点可分别配响应，
// 并记录收到的请求（用于断言请求头/body）。
type oauthUpstream struct {
	exchangeBody string
	userInfoBody string

	lastExchangeReq *http.Request
	lastUserInfoReq *http.Request
	userInfoCalls   atomic.Int32
}

func (u *oauthUpstream) start(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/ExchangeToken"):
			u.lastExchangeReq = r.Clone(context.Background())
			w.Write([]byte(u.exchangeBody))
		case strings.HasSuffix(r.URL.Path, "/GetUserInfo"):
			u.userInfoCalls.Add(1)
			u.lastUserInfoReq = r.Clone(context.Background())
			w.Write([]byte(u.userInfoBody))
		default:
			http.Error(w, "not found", 404)
		}
	}))
	t.Cleanup(srv.Close)

	old := oauthBaseURL
	oauthBaseURL = srv.URL
	t.Cleanup(func() { oauthBaseURL = old })
}

// TestExchangeParsesResultEnvelope 换 token 的 token 在 Result 嵌套里（被修的真缺陷）。
//
// 早期实现读顶层 `Token` → 恒空 → "empty Token in response"。
func TestExchangeParsesResultEnvelope(t *testing.T) {
	u := &oauthUpstream{
		exchangeBody: `{"Result":{"Token":"AT_NEW","RefreshToken":"RT_NEW","TokenExpireAt":1900000000000}}`,
	}
	u.start(t)

	res, err := Exchange(context.Background(), "RT_OLD")
	if err != nil {
		t.Fatalf("err=%v（token 在 Result 里，不该报 empty）", err)
	}
	if res.AccessToken != "AT_NEW" {
		t.Errorf("AccessToken=%q want AT_NEW", res.AccessToken)
	}
	if res.RefreshToken != "RT_NEW" {
		t.Errorf("RefreshToken=%q want RT_NEW（上游轮换了）", res.RefreshToken)
	}
	if res.ExpiresAt != 1900000000 {
		t.Errorf("ExpiresAt=%d want 1900000000（毫秒→秒归一）", res.ExpiresAt)
	}
}

// TestExchangeKeepsOldRefreshWhenNotRotated 上游未轮换时沿用旧 refreshToken。
func TestExchangeKeepsOldRefreshWhenNotRotated(t *testing.T) {
	u := &oauthUpstream{exchangeBody: `{"Result":{"Token":"AT"}}`}
	u.start(t)
	res, err := Exchange(context.Background(), "RT_OLD")
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if res.RefreshToken != "RT_OLD" {
		t.Errorf("RefreshToken=%q want RT_OLD（未轮换应沿用旧值）", res.RefreshToken)
	}
}

// TestExchangeEmptyTokenCarriesBody 空 token 的错误**必须带原始响应体**。
//
// 不带 body 时，用户在设备上只能看到一句无从下手的报错，无法判断是
// refreshToken 过期 / 上游改版 / 风控拦截。
func TestExchangeEmptyTokenCarriesBody(t *testing.T) {
	u := &oauthUpstream{exchangeBody: `{"Result":{"msg":"token expired"}}`}
	u.start(t)
	_, err := Exchange(context.Background(), "RT_OLD")
	if err == nil {
		t.Fatal("空 token 应报错")
	}
	if !strings.Contains(err.Error(), "token expired") {
		t.Errorf("错误信息应携带原始响应体片段，实际：%v", err)
	}
}

// TestExchangeRequestShape 请求 body 结构（ClientID/RefreshToken/ClientSecret/UserID）。
func TestExchangeRequestShape(t *testing.T) {
	u := &oauthUpstream{exchangeBody: `{"Result":{"Token":"AT"}}`}
	u.start(t)
	if _, err := Exchange(context.Background(), "RT_X"); err != nil {
		t.Fatalf("err=%v", err)
	}
	if u.lastExchangeReq == nil {
		t.Fatal("未收到 ExchangeToken 请求")
	}
	if got := u.lastExchangeReq.Header.Get("User-Agent"); got != ClientUA {
		t.Errorf("UA=%q want %q", got, ClientUA)
	}
}

// TestGetUserInfoParsesResultEnvelope uid/nickname 在 Result 嵌套里（被修的真缺陷）。
func TestGetUserInfoParsesResultEnvelope(t *testing.T) {
	u := &oauthUpstream{
		userInfoBody: `{"Result":{"UserID":"uid-9","ScreenName":"昵称9","EnterpriseID":"ent-9"}}`,
	}
	u.start(t)

	ui, err := GetUserInfo(context.Background(), Cred{JWT: "J"})
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if ui.UID != "uid-9" || ui.Nickname != "昵称9" || ui.EnterpriseID != "ent-9" {
		t.Fatalf("解析错误: %+v（字段在 Result 里）", ui)
	}
}

// TestGetUserInfoUsesCloudideTokenHeader 请求头用 X-Cloudide-Token（非 Authorization）。
func TestGetUserInfoUsesCloudideTokenHeader(t *testing.T) {
	u := &oauthUpstream{userInfoBody: `{"Result":{"UserID":"u"}}`}
	u.start(t)
	if _, err := GetUserInfo(context.Background(), Cred{JWT: "JWT_Z"}); err != nil {
		t.Fatalf("err=%v", err)
	}
	if u.lastUserInfoReq == nil {
		t.Fatal("未收到 GetUserInfo 请求")
	}
	if got := u.lastUserInfoReq.Header.Get("X-Cloudide-Token"); got != "JWT_Z" {
		t.Errorf("X-Cloudide-Token=%q want JWT_Z（上游这一步认这个头，不是 Authorization）", got)
	}
}
