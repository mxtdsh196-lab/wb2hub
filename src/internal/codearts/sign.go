// Package codearts 移植自 iJetLi/deepseek-harness-codearts（TypeScript, MIT）：
// 华为云 CodeArts Agent 认证（IAM OAuth PKCE+DPoP → AK/SK/SecurityToken）、
// SDK-HMAC-SHA256 请求签名、snap-access chat/credits 端点适配。
// Go 版整合进 workbuddy2api：新增 codearts realm 路由，OpenAI 兼容协议不变。
package codearts

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// 上游端点（逆向自 CodeArts Agent IDE mitmproxy 抓包，对齐上游 TS
// oauth.ts / llm-adapter.ts / codearts-credits.ts / models.ts 常量）。
const (
	STSTokenEndpoint = "https://sts.cn-north-4.myhuaweicloud.com/v1/oauth2/tokens"

	ChatAPIBase     = "https://snap-access.cn-north-4.myhuaweicloud.com/api/v2"
	QueueStatusBase = "https://snap-access.cn-north-4.myhuaweicloud.com/api/v1/queue/status"

	SnapEngineURL       = "https://snap-access.cn-north-4.myhuaweicloud.com"
	SnapModelBuiltinURL = SnapEngineURL + "/v1/model/builtin"
	SnapPackageInfoPath = "/snap-manager/v1/statistics/plugin"
	SnapOpsDeliveryPath = "/v1/ops/delivery"
	SnapOpsClaimPath    = "/v1/ops/claim"
	SnapOpsConfirmPath  = "/v1/ops/confirm"
	SnapOpsChannel      = "IDE"

	OpenGWGatewayConfigURL = "https://opengw.developer.huaweicloud.com/api/v1/gateway/config"
)

// stsTokenEndpointForTest 覆盖 STS 端点（仅测试用；生产恒为空 → 用常量）。
//
// 为什么不能直接改 STSTokenEndpoint：它是 const，且被 DPoP 签名（htu）与请求 URL
// 同时引用，改一处漏一处就会签名不匹配。这里收一个变量作为唯一入口，
// 换取流程读它、签名的 htu 也读它，二者永远同源。
var stsTokenEndpointForTest string

// stsTokenEndpoint 返回当前生效的 STS token 端点。
func stsTokenEndpoint() string {
	if stsTokenEndpointForTest != "" {
		return stsTokenEndpointForTest
	}
	return STSTokenEndpoint
}

// setSTSTokenEndpointForTest 设置/还原 STS 端点（供测试注入 httptest 地址）。
func setSTSTokenEndpointForTest(u string) { stsTokenEndpointForTest = u }

// sha256Hex 十六进制小写 SHA-256。
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// hmacSha256Hex 十六进制小写 HMAC-SHA256。
func hmacSha256Hex(key, data []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}

// buildCanonicalRequest 华为云 canonical request：
//
//	method\nuri\nquery\nheaderLines\n\nsignedHeaders\npayloadHash
func buildCanonicalRequest(method, uri, query string, headers map[string]string, payloadHash string) string {
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)
	lines := make([]string, 0, len(names))
	for _, k := range names {
		lines = append(lines, k+":"+headers[k])
	}
	return strings.Join([]string{
		method, uri, query,
		strings.Join(lines, "\n"),
		"",
		strings.Join(names, ";"),
		payloadHash,
	}, "\n")
}

// SignRequestHuawei 构造 SDK-HMAC-SHA256 签名头，返回完整请求头映射（含 host）。
//
// extraSignedHeaders（如 glm-5.3-flash 的 maas_type: benefit）参与 canonical
// 计算并包含在 SignedHeaders 中，需原样随请求发送，否则服务端验签失败。
// 签名后追加的无签名头（Agent-Type / Chat-Id / lang 等）**不参与签名**——
// 实测（上游 2026-09-18）：Agent-Type 一旦进入 SignedHeaders，服务端回
// 401 APIG.0301 verify ak sk signature fail；签名之后追加则 200。
func SignRequestHuawei(ak, sk, securityToken, method, rawURL string, body []byte, extraSignedHeaders map[string]string) (http.Header, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("codearts: parse url: %w", err)
	}
	uri := u.Path
	if !strings.HasSuffix(uri, "/") {
		uri += "/"
	}
	query := u.RawQuery
	// 对齐 TS：toISOString() 去 [-:]、去毫秒 → "20060102T150405Z"（UTC）。
	dateStamp := time.Now().UTC().Format("20060102T150405Z")
	payloadHash := sha256Hex(body)

	headers := map[string]string{
		"host":                 u.Host,
		"x-sdk-date":           dateStamp,
		"x-sdk-content-sha256": payloadHash,
	}
	// x-security-token 仅临时凭证需要。长期 AK/SK 无此字段，此时**必须整头省略**：
	// 发一个空值的 x-security-token 会让服务端走临时凭证解析分支，
	// 回 401 APIG.0301 verify ak sk signature fail（签名与凭证类型不匹配）。
	if securityToken != "" {
		headers["x-security-token"] = securityToken
	}
	for k, v := range extraSignedHeaders {
		headers[strings.ToLower(k)] = v
	}
	// GET 请求（排队状态轮询）无请求体，因此无 content-type。
	if !strings.EqualFold(method, "GET") {
		headers["content-type"] = "application/json"
	}

	canonicalHash := sha256Hex([]byte(buildCanonicalRequest(strings.ToUpper(method), uri, query, headers, payloadHash)))
	stringToSign := "SDK-HMAC-SHA256\n" + dateStamp + "\n" + canonicalHash
	signature := hmacSha256Hex([]byte(sk), []byte(stringToSign))

	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)

	out := http.Header{}
	for k, v := range headers {
		out.Set(k, v)
	}
	out.Set("Authorization", fmt.Sprintf(
		"SDK-HMAC-SHA256 Access=%s,SignedHeaders=%s,Signature=%s",
		ak, strings.Join(names, ";"), signature,
	))
	return out, nil
}
