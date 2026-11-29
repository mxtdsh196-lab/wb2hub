// client.go Trae 上游 HTTP 客户端：请求构造 + 连接池 + 超时策略。
//
// 超时策略对齐原仓库（client.go: New）：**短请求有总超时、流式请求不设总超时**。
// 理由：SSE 长流（推理模型可能跑几分钟）被总超时截断会表现为"回复打一半没了"，
// 比"一开始就失败"更难排查。首字节用 ResponseHeaderTimeout 兜底。
//
// ★ TLS 根证书必须走 androidtls（2.31 修的真实缺陷）：
// 本二进制 CGO_ENABLED=0 静态编译，**没有内置 CA**；Go 运行期只认 Linux 传统
// 证书路径（/etc/ssl/certs），而 Android 的 /system/etc/security/cacerts 是
// DER 散文件、它不认识。于是真机上所有 HTTPS 报
// "certificate signed by unknown authority" —— 实测就是 Trae 登录回调里
// ExchangeToken 打 https://api.trae.com.cn 时抛的错：
//
//	Post "https://api.trae.com.cn/.../ExchangeToken": tls: failed to verify
//	certificate: x509: certificate signed by unknown authority
//
// 这个缺陷在 upstream / codearts / cmd-login 各犯过一次（见 androidtls.NewTransport
// 注释），故这里直接用权威构造函数，不再手搓 transport —— 手搓的每一版都会漏掉
// RootCAs，且漏了也只在真机上才暴露（本机 /tmp 测试走 Linux 路径看不出）。
package trae

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"time"

	"workbuddy2api/internal/androidtls"
)

// newSharedTransport 构造挂好 Android 根证书池的共享 transport，并叠加 Trae 的
// 连接池/首字节超时参数。
//
// 先取 androidtls.NewTransport()（保证 RootCAs/禁 h2/TLS 握手超时正确），再补
// 连接池与 ResponseHeaderTimeout —— 顺序要紧：先要"能用"（证书），再谈"高效"。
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
	// shortClient 短 JSON 请求（模型列表/签到/积分/换 token）：有总超时。
	shortClient = &http.Client{Timeout: 120 * time.Second, Transport: sharedTransport}

	// streamClient 流式对话：无总超时，靠 Transport 的首字节超时兜底。
	streamClient = &http.Client{Transport: sharedTransport}
)

// ShortHTTPClient 返回短请求客户端（有总超时）。
func ShortHTTPClient() *http.Client { return shortClient }

// StreamHTTPClient 返回流式客户端（无总超时）。
func StreamHTTPClient() *http.Client { return streamClient }

// NewChatRequest 构造对话请求（AgentHost + SOLO 头 + 已改写的 body）。
//
// body 应当是 PrepareBody 的产物 —— 本函数不重复改写，只负责拼 URL/头/体。
func NewChatRequest(ctx context.Context, cred Cred, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		EpURL(AgentHost, EpChat), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	// stream 恒 true：PrepareBody 已强制，头的 Accept 必须跟着一致
	// （上游可能按 Accept 判断走流式还是非流式通道）。
	SOLOHeaders(req, cred, true)
	return req, nil
}

// NewJSONRequest 构造短 JSON 请求（给定 host/端点和头设置器）。
func NewJSONRequest(ctx context.Context, method, host, ep string, body []byte,
	setHeaders func(*http.Request)) (*http.Request, error) {

	var rdr io.Reader
	if len(body) > 0 {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, EpURL(host, ep), rdr)
	if err != nil {
		return nil, err
	}
	if setHeaders != nil {
		setHeaders(req)
	}
	return req, nil
}
