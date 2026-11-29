package androidtls

import (
	"crypto/tls"
	"net/http"
	"testing"
	"time"
)

// TestNewTransportAlwaysHooksRootCAs 是 2.27 事故的**主锚点**。
//
// 事故形态：项目里散落的 `&http.Client{...}`（登录向导 / CodeArts / CLI）
// 用 Go 默认 transport，其根证书池在 Android 上为空 → 所有 HTTPS 报
// "certificate signed by unknown authority"，且**只在真机暴露**（桌面测试全绿）。
//
// 判据必须落在"transport 确实带 TLSClientConfig 且经过我们这条构造路径"上 ——
// 只断言"非 nil"太弱：Go 默认 transport 也是非 nil。
func TestNewTransportAlwaysHooksRootCAs(t *testing.T) {
	tr := NewTransport()
	if tr == nil {
		t.Fatal("NewTransport 返回 nil")
	}
	if tr.TLSClientConfig == nil {
		t.Fatal("TLSClientConfig 为 nil —— 等于走 Go 默认验证，Android 上根证书池为空")
	}
	// 非 Android 环境下 Install() 返回 nil（零回归是刻意设计），
	// 所以不能断言 RootCAs 非 nil；但**必须**断言这个字段被显式设置了路径，
	// 即 transport 是我们构造的那个而非 DefaultTransport。
	if tr == http.DefaultTransport {
		t.Fatal("返回了 http.DefaultTransport —— 没有挂 Android 根证书池")
	}
	// 空 TLSNextProto 是我们禁 h2 的手段（nil 会被标准库注入默认 h2 映射）。
	if tr.TLSNextProto == nil {
		t.Fatal("TLSNextProto 为 nil —— 标准库会注入默认 h2 映射，与 upstream 口径不一致")
	}
	if tr.TLSHandshakeTimeout <= 0 {
		t.Fatal("TLSHandshakeTimeout 未设置")
	}
	// 证书验证绝不能被关掉（走这些 client 的请求携带 access_token）。
	if tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("InsecureSkipVerify=true —— 严禁；这等于允许任意中间人劫持账号 token")
	}
}

// TestNewClientWiresTransport 锁住 NewClient 真的把 transport 用上了。
func TestNewClientWiresTransport(t *testing.T) {
	c := NewClient(30*time.Second, nil)
	if c == nil {
		t.Fatal("NewClient 返回 nil")
	}
	if c.Transport == nil {
		t.Fatal("Client.Transport 为 nil —— 会用 DefaultTransport，Android 上 TLS 必失败")
	}
	if _, ok := c.Transport.(*http.Transport); !ok {
		t.Fatalf("Transport 类型 = %T，期望 *http.Transport", c.Transport)
	}
	if c.Timeout != 30*time.Second {
		t.Fatalf("Timeout = %v，期望 30s", c.Timeout)
	}
	// timeout<=0 允许（长流式场景）。
	if c2 := NewClient(0, nil); c2.Timeout != 0 {
		t.Fatalf("timeout=0 应保持 0，实际 %v", c2.Timeout)
	}
}

// TestNewTransportRootCAsIsOurPath 在**非 Android** 下 Install() 返回 nil，
// 这是刻意的零回归设计；此用例把这条语义钉住，防止将来有人"顺手"改成
// 总是返回一个空池（那会让桌面环境也失去系统根证书）。
func TestNewTransportRootCAsIsOurPath(t *testing.T) {
	tr := NewTransport()
	want := Install() // 非 Android → nil
	if tr.TLSClientConfig.RootCAs != want {
		t.Fatal("RootCAs 与 Install() 的返回值不一致 —— 构造路径被改动了")
	}
	// 附带确认 tls.Config 类型正确（编译期已保证，这里防重构走偏）。
	var _ *tls.Config = tr.TLSClientConfig
}