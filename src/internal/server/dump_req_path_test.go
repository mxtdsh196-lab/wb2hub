package server

// dump_req_path_test.go —— 钉住「WB2A_DUMP_REQ 落盘位置必须可写」。
//
// 原实现硬编码 "/app/data/last_request.json"（Docker 镜像路径）。在 APK 里
// /app/data 不存在，WriteFile 必 ENOENT，只在日志留一行 ERR —— 于是这个
// 专门用来排查“上游指纹拦截”的开关，在真机上等于没有。
//
// 这组用例只断言「路径落在 TempDir 或 WB2A_DUMP_DIR 下」，不碰文件系统权限，
// 因为测试机（Linux 容器 / proot）与真机（Android）的目录布局不同，
// 断言“能写”会变成环境依赖测试。

import (
"os"
"path/filepath"
"strings"
"testing"
)

func TestDumpReqPath_DefaultsToTempDir(t *testing.T) {
t.Setenv("WB2A_DUMP_DIR", "")
got := dumpReqPath()
want := filepath.Join(os.TempDir(), "last_request.json")
if got != want {
t.Fatalf("dumpReqPath()=%q want %q（不应该再是 /app/data）", got, want)
}
if strings.Contains(got, "/app/data") {
t.Fatalf("路径仍指向 Docker 的 /app/data: %q", got)
}
}

func TestDumpReqPath_HonorsEnvDir(t *testing.T) {
dir := t.TempDir()
t.Setenv("WB2A_DUMP_DIR", dir)
got := dumpReqPath()
want := filepath.Join(dir, "last_request.json")
if got != want {
t.Fatalf("dumpReqPath()=%q want %q", got, want)
}
// 真的能写：这才是这个开关存在的意义。
if err := os.WriteFile(got, []byte("x"), 0o600); err != nil {
t.Fatalf("WB2A_DUMP_DIR 指定后仍不可写: %v", err)
}
}

func TestDumpReqPath_TempDirActuallyWritable(t *testing.T) {
t.Setenv("WB2A_DUMP_DIR", "")
got := dumpReqPath()
if err := os.WriteFile(got, []byte("x"), 0o600); err != nil {
t.Fatalf("默认落盘路径不可写: %v", err)
}
defer os.Remove(got)
}
