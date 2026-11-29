// panel_util.go 手机面板端点的共用小工具：原子写文件、随机密钥、错误哨兵。
//
// 与 handler.go 里的大块逻辑分开，保持单文件职责单一；本文件不依赖任何业务包。
package server

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
)

// 数字解析错误哨兵（parseIntStrict 用）。
var (
	errEmptyNumber = errors.New("empty number")
	errBadNumber   = errors.New("invalid number")
)

// writeFileAtomic 原子写文件：同目录临时文件 + fsync + rename。
//
// 为什么必须原子：面板会改写 config.json（配置保存 / 密钥轮换）。若直接
// O_TRUNC 覆写，进程在写入中途退出（手机端随时可能被系统杀）就会留下
// 半截 JSON——下次启动网关配置解析失败，等于把网关弄坏了。rename 是原子的，
// 要么旧文件要么新文件，不存在中间态。
//
// 权限 0600：config.json 含 api_key，不该给同机其他应用读。
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	// 失败路径统一清理临时文件，不留垃圾。
	defer func() {
		if tmpName != "" {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	// fsync：确保内容真正落盘后再 rename，否则断电可能得到「指向空文件的目录项」。
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	tmpName = "" // rename 成功，不再清理
	return nil
}

// randomAPIKey 生成面板轮换用的新 API Key（32 位十六进制，128 bit 熵）。
//
// 前缀 "wb2h-" 便于在日志/配置里一眼辨认这是本面板生成的密钥。
// 熵源用 crypto/rand：密钥必须不可预测，math/rand 在此不可接受。
func randomAPIKey() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand 读失败在正常系统上不会发生；真发生了也不能静默降级成弱随机，
		// 返回空串让调用方（rotate 端点）报错——绝不发出弱密钥。
		return ""
	}
	return "wb2h-" + hex.EncodeToString(buf)
}
