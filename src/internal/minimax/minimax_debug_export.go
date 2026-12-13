package minimax

// minimax_debug_export.go —— **临时导出**（3.67，验证完应删除）。
//
// 给 server 的诊断端点提供「发一次带签名请求并返回原始字节」的能力。
// 为什么不把 newSignedRequest 改成公开：那会永久扩大包的 API 面，而这里
// 只需要一次性排查。同包内加一个薄包装，删的时候只删这个文件。

import (
	"context"
	"io"
)

// DebugRaw 发一次带签名的上游请求，返回**原始响应体**与错误。
//
// 与 doJSON 的差异：不做 json.Unmarshal（我们要看被结构体丢掉的字段），
// 也不把 ≥400 包成 *Error（要看原始错误体）。
//
// body 为空串 → GET；非空 → POST（与 newSignedRequest 的既有约定一致）。
func (c *Client) DebugRaw(ctx context.Context, cred Credential, host, path, body string) ([]byte, error) {
	req, err := c.newSignedRequest(ctx, cred, host, path, body, false)
	if err != nil {
		return nil, err
	}
	resp, err := c.hc().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return raw, nil
}
