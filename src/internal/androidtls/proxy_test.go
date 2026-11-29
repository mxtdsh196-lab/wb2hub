package androidtls

// proxy_test.go 出站代理「可用性探测」的行为锚。
//
// 这条最要紧的不是"配了代理能不能用"，而是**配了但代理没开时会不会把网关搞瘫**：
// 代理端口死掉却照直走，所有出站请求（含国内域名）都会失败 —— 那是最坏的一种
// 失效（用户看到的是"整个网关挂了"，而不是"代理没开"）。

import (
	"net"
	"net/http"
	"testing"
	"time"
)

// freePort 拿一个当前没在监听的端口（用来模拟"Clash 没开"）。
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

// TestSetProxyEmptyIsDirect 空配置 = 直连（零回归）。
func TestSetProxyEmptyIsDirect(t *testing.T) {
	SetProxy("")
	defer SetProxy("")
	tr := NewTransport()
	if tr.Proxy != nil {
		t.Fatal("空配置时 Transport.Proxy 应为 nil（直连）")
	}
}

// TestSetProxyDeadPortFallsBackToDirect 配了代理但端口不通 → 必须退回直连。
//
// 这是本文件的重点：不退回的话，Clash 一没开，网关所有出站都断。
func TestSetProxyDeadPortFallsBackToDirect(t *testing.T) {
	port := freePort(t)
	SetProxy("http://127.0.0.1:" + itoa(port))
	defer SetProxy("")

	if got := ProxyAddr(); got != "" {
		t.Fatalf("代理端口不通时应降级为空（直连），实际 %q", got)
	}
	tr := NewTransport()
	if tr.Proxy != nil {
		t.Fatal("端口不通却仍启用了代理：这会让所有出站请求都挂")
	}
}

// TestSetProxyLivePortEnabled 端口在听 → 启用，且 Transport 真的会走它。
func TestSetProxyLivePortEnabled(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer l.Close()
	// 随便接受连接即可（只为让 dial 成功）
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	port := l.Addr().(*net.TCPAddr).Port
	url := "http://127.0.0.1:" + itoa(port)

	SetProxy(url)
	defer SetProxy("")

	if got := ProxyAddr(); got != url {
		t.Fatalf("ProxyAddr=%q，want %q（端口可达应启用）", got, url)
	}
	tr := NewTransport()
	if tr.Proxy == nil {
		t.Fatal("端口可达却没启用代理")
	}
	req, _ := http.NewRequest("GET", "https://api.openai.com/v1/models", nil)
	u, err := tr.Proxy(req)
	if err != nil || u == nil || u.Host != "127.0.0.1:"+itoa(port) {
		t.Fatalf("Transport.Proxy 解析到 %v (%v)，want 127.0.0.1:%d", u, err, port)
	}
}

// TestSetProxyBadURLFallsBack 配置写错（非 URL）→ 直连，不 panic。
func TestSetProxyBadURLFallsBack(t *testing.T) {
	SetProxy("这不是一个URL")
	defer SetProxy("")
	if got := ProxyAddr(); got != "" {
		t.Fatalf("非法配置应降级为空，实际 %q", got)
	}
}

// itoa 小工具（避免为一行引入 strconv 到测试的 import 噪音）。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

var _ = time.Second