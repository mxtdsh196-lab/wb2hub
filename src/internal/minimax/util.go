package minimax

// util.go包内小工具。

import "io"

// readAllLimited读最多 n字节（避免异常上游把内存吃满）。
func readAllLimited(r io.Reader, n int64) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r, n))
}
