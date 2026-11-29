// http.go MiniMax上游 HTTP客户端：连接池 +超时策略。
//
// 照 internal/qoder/http.go、internal/trae/client.go的成例：短请求有总超时，
// 流式请求不设总超时（SSE长推理被总超时截断会表现为"回复打一半没了"，
// 比一开始就失败更难排查）。
//
// ★TLS根证书**必须**走 androidtls：本二进制 CGO_ENABLED=0静态编译，
// 没有内置 CA，Go运行期只认 Linux传统证书路径（/etc/ssl/certs），
// 不认识 Android的 /system/etc/security/cacerts（DER散文件）
// →不做处理时所有 HTTPS报 "certificate signed by unknown authority"。
//
// 这个缺陷在 upstream / codearts / cmd-login / trae / qoder各犯过一次，
// 本项目还有一条保护性测试（androidtls.TestNoBareHTTPClientInProduction）
// 专门拦裸 &http.Client{} ——本文件第一版就被它抓到了。
package minimax

import (
	"net/http"
	"time"

	"workbuddy2api/internal/androidtls"
)

// newSharedTransport挂 Android根证书池并叠加本域连接池参数。
//
// 顺序要紧：先取 androidtls.NewTransport()（保证 RootCAs正确），再补连接池参数。
func newSharedTransport() *http.Transport {
	tr := androidtls.NewTransport()
	tr.MaxIdleConns = 50
	tr.MaxIdleConnsPerHost = 10
	tr.IdleConnTimeout = 90 * time.Second
	//首字节兜底120s（长推理预留），**不限制整流时长**。
	tr.ResponseHeaderTimeout = 120 * time.Second
	return tr
}

var sharedTransport = newSharedTransport()

var (
	// shortClient短 JSON请求（device授权/换token/refresh/userinfo/agent/config/签到）：
	//有总超时。签到与建会话都在这里——它们的上游响应是亚秒级小 JSON。
	shortClient = &http.Client{Timeout: 60 * time.Second, Transport: sharedTransport}

	// streamClient流式对话（SSE）：无总超时，靠 Transport的首字节超时兜底。
	streamClient = &http.Client{Transport: sharedTransport}
)

// ShortHTTPClient返回短请求客户端（有总超时）。
func ShortHTTPClient() *http.Client { return shortClient }

// StreamHTTPClient返回流式客户端（无总超时）。
func StreamHTTPClient() *http.Client { return streamClient }
