package server

// images_handler_test.go 图片反代的行为锚。
//
// 三条最要紧的：
//  ① 路径原样转给上游（/v1/images/generations 不能被改写）
//  ② 客户端的 wb2h- key **不能**被透传到上游（上游只认自己的 app_key）
//  ③ 关掉开关时返回 503 而不是把请求打到空地址

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"workbuddy2api/internal/pool"
)

// newImagesHandler 造一个只关心图片反代的 handler。
func newImagesHandler(t *testing.T, up ImagesConfig) *Handler {
	t.Helper()
	return NewHandler(Config{
		Pool:         pool.New(""),
		APIKey:       "test-key",
		AdminEnabled: false,
		Images:       up,
	})
}

// TestImagesProxyForwardsAndRewritesKey 转发路径正确，且鉴权被换成上游 key。
func TestImagesProxyForwardsAndRewritesKey(t *testing.T) {
	var gotPath, gotAuth, gotMethod string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotMethod = r.URL.Path, r.Header.Get("Authorization"), r.Method
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"created":1,"data":[{"url":"http://up/files/a.png"}]}`))
	}))
	defer up.Close()

	h := newImagesHandler(t, ImagesConfig{Enabled: true, Upstream: up.URL, APIKey: "chatgpt2api"})

	body := `{"model":"gpt-image-1","prompt":"a cat","n":1}`
	r := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer test-key") // 客户端带的是网关 key
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d，want 200（body=%s）", w.Code, w.Body.String())
	}
	if gotMethod != "POST" {
		t.Errorf("上游收到 %s，want POST", gotMethod)
	}
	if gotPath != "/v1/images/generations" {
		t.Errorf("上游路径 = %q，want /v1/images/generations（路径被改写会让上游 404）", gotPath)
	}
	if gotAuth != "Bearer chatgpt2api" {
		t.Errorf("上游 Authorization = %q，want Bearer chatgpt2api", gotAuth)
	}
	// 响应体要透传回来
	var resp struct {
		Data []struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || len(resp.Data) == 0 {
		t.Fatalf("响应体没透传：%s", w.Body.String())
	}
}

// TestImagesProxyNeverLeaksClientKey 客户端的网关 key 绝不能出现在上游请求里。
func TestImagesProxyNeverLeaksClientKey(t *testing.T) {
	var gotAuth string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer up.Close()

	h := newImagesHandler(t, ImagesConfig{Enabled: true, Upstream: up.URL, APIKey: "upstream-secret"})
	r := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(`{}`))
	r.Header.Set("Authorization", "Bearer test-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if strings.Contains(gotAuth, "test-key") {
		t.Fatalf("网关 key 被透传到上游：%q", gotAuth)
	}
	if gotAuth != "Bearer upstream-secret" {
		t.Errorf("Authorization = %q，want Bearer upstream-secret", gotAuth)
	}
}

// TestImagesGetFileProxied 取图也要走同一个反代（上游返回的 URL 指向它自己）。
func TestImagesGetFileProxied(t *testing.T) {
	var gotPath string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("PNGDATA"))
	}))
	defer up.Close()

	h := newImagesHandler(t, ImagesConfig{Enabled: true, Upstream: up.URL, APIKey: "k"})
	r := httptest.NewRequest("GET", "/v1/files/image/abc.png", nil)
	r.Header.Set("Authorization", "Bearer test-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusOK || w.Body.String() != "PNGDATA" {
		t.Fatalf("取图失败：code=%d body=%q", w.Code, w.Body.String())
	}
	if gotPath != "/v1/files/image/abc.png" {
		t.Errorf("上游路径 = %q，want /v1/files/image/abc.png", gotPath)
	}
}

// TestImagesDisabledReturns503 关掉开关时必须明确 503，不能打到空地址。
func TestImagesDisabledReturns503(t *testing.T) {
	h := newImagesHandler(t, ImagesConfig{Enabled: false, Upstream: "http://127.0.0.1:8080"})
	r := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(`{}`))
	r.Header.Set("Authorization", "Bearer test-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d，want 503", w.Code)
	}
	if !strings.Contains(w.Body.String(), "images_disabled") {
		t.Errorf("错误码应含 images_disabled，实际：%s", w.Body.String())
	}
}

// TestImagesUpstreamDownIs502 上游没起时给 502 + 可读原因（不是 500 空体）。
func TestImagesUpstreamDownIs502(t *testing.T) {
	// 用一个已关闭的端口
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := up.URL
	up.Close()

	h := newImagesHandler(t, ImagesConfig{Enabled: true, Upstream: deadURL, APIKey: "k"})
	r := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(`{}`))
	r.Header.Set("Authorization", "Bearer test-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusBadGateway {
		t.Fatalf("status = %d，want 502", w.Code)
	}
	if !strings.Contains(w.Body.String(), "images_upstream") {
		t.Errorf("错误码应含 images_upstream，实际：%s", w.Body.String())
	}
}