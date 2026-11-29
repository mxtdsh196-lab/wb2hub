// http.go Qoder 上游 HTTP 客户端：连接池 + 超时策略。
//
// 照 internal/trae/client.go 的成例：短请求有总超时、流式请求不设总超时
// （SSE 长推理被总超时截断会表现为"回复打一半没了"，比一开始就失败更难排查）。
//
// ★ TLS 根证书必须走 androidtls：本二进制 CGO_ENABLED=0 静态编译，**没有内置 CA**，
// Go 运行期只认 Linux 传统证书路径（/etc/ssl/certs），不认识 Android 的
// /system/etc/security/cacerts（DER 散文件）→ 不做处理时所有 HTTPS 报
// "certificate signed by unknown authority"。这个缺陷在 upstream / codearts /
// cmd-login / trae 各犯过一次，故这里直接用权威构造函数 androidtls.NewTransport，
// 不再手搓 transport（手搓的每一版都会漏掉 RootCAs，且只在真机暴露）。
package qoder

import (
	"net/http"
	"time"

	"workbuddy2api/internal/androidtls"
)

// newSharedTransport 挂 Android 根证书池并叠加 Qoder 的连接池/首字节超时。
//
// 顺序要紧：先取 androidtls.NewTransport()（保证 RootCAs 正确），再补连接池参数。
func newSharedTransport() *http.Transport {
	tr := androidtls.NewTransport()
	tr.MaxIdleConns = 100
	tr.MaxIdleConnsPerHost = 20
	tr.IdleConnTimeout = 90 * time.Second
	// 首字节兜底 120s（长推理预留），**不限制整流时长**。
	tr.ResponseHeaderTimeout = 120 * time.Second
	return tr
}

var sharedTransport = newSharedTransport()

var (
	// shortClient 短 JSON 请求（登录轮询/刷新/userinfo/模型列表/签到）：有总超时。
	shortClient = &http.Client{Timeout: 120 * time.Second, Transport: sharedTransport}

	// streamClient 流式对话：无总超时，靠 Transport 的首字节超时兜底。
	streamClient = &http.Client{Transport: sharedTransport}
)

// ShortHTTPClient 返回短请求客户端（有总超时）。
func ShortHTTPClient() *http.Client { return shortClient }

// StreamHTTPClient 返回流式客户端（无总超时）。
func StreamHTTPClient() *http.Client { return streamClient }
