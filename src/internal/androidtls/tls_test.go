// tls_test.go androidtls 的单元测试（2.21）。
//
// 设计原则与 androiddns 的测试一致：**测试必须能在非 Android 上验证
// Android 才走的分支**。做法是把文件系统与运行期探测都做成可注入的
// （statFn / readDir / readFile + 环境变量），测试构造一个"假 Android 目录"。
//
// ★ 特别注意本文件顶部几处"反向注入"注释 —— 那些用例是我实际用它抓到过
// 缺陷的，删掉断言会让同类缺陷重新变成"测试全绿但线上全挂"。
package androidtls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ── 测试替身 ────────────────────────────────────────────────────────

// fakeFS 把 statFn/readDir/readFile 指向内存目录树，恢复在 Cleanup。
//
// 为什么必须替换这三个而不是真的建临时目录：生产代码里的路径是
// **绝对路径**（/system/etc/security/cacerts），测试无法在 macOS/Linux 上
// 创建这些路径。注入文件系统访问是唯一能在任意平台测到 Android 分支的办法。
type fakeFS struct {
	dirs  map[string][]os.DirEntry
	files map[string][]byte
}

func newFakeFS() *fakeFS {
	return &fakeFS{dirs: map[string][]os.DirEntry{}, files: map[string][]byte{}}
}

func (f *fakeFS) addDir(dir string, names ...string) {
	ents := make([]os.DirEntry, 0, len(names))
	for _, n := range names {
		ents = append(ents, fakeDirEntry{n})
	}
	f.dirs[dir] = ents
}

func (f *fakeFS) addFile(path string, data []byte) { f.files[path] = data }

func (f *fakeFS) install(t *testing.T) {
	t.Helper()
	origStat, origReadDir, origReadFile := statFn, readDir, readFile
	statFn = func(p string) (os.FileInfo, error) {
		if _, ok := f.dirs[p]; ok {
			return fakeFileInfo{name: filepath.Base(p), dir: true}, nil
		}
		if _, ok := f.files[p]; ok {
			return fakeFileInfo{name: filepath.Base(p)}, nil
		}
		return nil, os.ErrNotExist
	}
	readDir = func(p string) ([]os.DirEntry, error) {
		if e, ok := f.dirs[p]; ok {
			return e, nil
		}
		return nil, os.ErrNotExist
	}
	readFile = func(p string) ([]byte, error) {
		if d, ok := f.files[p]; ok {
			return d, nil
		}
		return nil, os.ErrNotExist
	}
	t.Cleanup(func() { statFn, readDir, readFile = origStat, origReadDir, origReadFile })
}

type fakeDirEntry struct{ name string }

func (e fakeDirEntry) Name() string               { return e.name }
func (e fakeDirEntry) IsDir() bool                { return false }
func (e fakeDirEntry) Type() os.FileMode          { return 0 }
func (e fakeDirEntry) Info() (os.FileInfo, error) { return fakeFileInfo{name: e.name}, nil }

type fakeFileInfo struct {
	name string
	dir  bool
}

func (i fakeFileInfo) Name() string       { return i.name }
func (i fakeFileInfo) Size() int64        { return 0 }
func (i fakeFileInfo) Mode() os.FileMode  { return 0 }
func (i fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (i fakeFileInfo) IsDir() bool        { return i.dir }
func (i fakeFileInfo) Sys() any           { return nil }

// resetPool 清掉 sync.Once 缓存，让每个用例都能重新触发 doLoad。
//
// 为什么需要：poolOnce 是包级变量（生产上"只加载一次"正是我们要的），
// 但测试之间必须隔离。直接重置这三个字段即可（同包，可访问）。
func resetPool() {
	poolOnce = sync.Once{}
	systemPool = nil
	loadedN = 0
}

// makeCert 造一张自签 CA 证书，返回 (DER, PEM)。
// 用它当"假系统 CA"，既能验证 DER 分支也能验证 PEM 分支。
func makeCert(t *testing.T) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("生成密钥失败：%v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "fake-android-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("签发证书失败：%v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return der, pemBytes
}

// androidEnv 把环境整成"看起来像 Android"，返回恢复函数。
func androidEnv(t *testing.T) {
	t.Helper()
	keys := []string{EnvKeyCertFile, "TMPDIR", "HOME", "PATH"}
	saved := map[string]string{}
	present := map[string]bool{}
	for _, k := range keys {
		v, ok := os.LookupEnv(k)
		saved[k], present[k] = v, ok
	}
	t.Cleanup(func() {
		for _, k := range keys {
			if present[k] {
				_ = os.Setenv(k, saved[k])
			} else {
				_ = os.Unsetenv(k)
			}
		}
	})
	_ = os.Setenv("TMPDIR", "/data/data/com.wb2hub.app/cache")
	_ = os.Setenv("HOME", "/data/data/com.wb2hub.app/files")
	_ = os.Setenv("PATH", "/system/bin:/vendor/bin")
	_ = os.Unsetenv(EnvKeyCertFile)
}

// plainLinuxEnv 恢复成"普通 Linux"，确认不介入。
func plainLinuxEnv(t *testing.T) {
	t.Helper()
	keys := []string{EnvKeyCertFile, "TMPDIR", "HOME", "PATH"}
	saved := map[string]string{}
	present := map[string]bool{}
	for _, k := range keys {
		v, ok := os.LookupEnv(k)
		saved[k], present[k] = v, ok
	}
	t.Cleanup(func() {
		for _, k := range keys {
			if present[k] {
				_ = os.Setenv(k, saved[k])
			} else {
				_ = os.Unsetenv(k)
			}
		}
	})
	_ = os.Setenv("TMPDIR", "/tmp")
	_ = os.Setenv("HOME", "/root")
	_ = os.Setenv("PATH", "/usr/local/sbin:/usr/bin:/bin")
	_ = os.Unsetenv(EnvKeyCertFile)
}

// ── 运行期判定 ──────────────────────────────────────────────────────

func TestIsAndroidRuntimeFalseOnPlainLinux(t *testing.T) {
	plainLinuxEnv(t)
	resetPool()
	fs := newFakeFS() // 空：/system/bin/getprop 不存在
	fs.install(t)

	if isAndroidRuntime() {
		t.Fatal("普通 Linux 上误判为 Android —— 会劫持正常环境的证书验证")
	}
}

func TestIsAndroidRuntimeTrueOnAppPrivateDirs(t *testing.T) {
	cases := map[string]func(){
		"TMPDIR 常规形态": func() { _ = os.Setenv("TMPDIR", "/data/data/com.wb2hub.app/cache") },
		"TMPDIR 多用户形态": func() {
			_ = os.Setenv("TMPDIR", "/data/user/0/com.wb2hub.app/cache")
		},
		"HOME 常规形态": func() { _ = os.Setenv("HOME", "/data/data/com.wb2hub.app/files") },
		"HOME 多用户形态": func() { _ = os.Setenv("HOME", "/data/user/10/com.wb2hub.app/files") },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			plainLinuxEnv(t)
			resetPool()
			newFakeFS().install(t)
			setup()
			if !isAndroidRuntime() {
				t.Fatalf("%s 应判定为 Android", name)
			}
		})
	}
}

func TestIsAndroidRuntimeTrueOnGetpropProbe(t *testing.T) {
	plainLinuxEnv(t)
	resetPool()
	fs := newFakeFS()
	fs.addFile("/system/bin/getprop", []byte("x"))
	fs.install(t)

	if !isAndroidRuntime() {
		t.Fatal("存在 /system/bin/getprop 时应判定为 Android")
	}
}

func TestIsAndroidRuntimeTrueOnCertFileInjection(t *testing.T) {
	plainLinuxEnv(t)
	resetPool()
	newFakeFS().install(t)
	_ = os.Setenv(EnvKeyCertFile, "/tmp/some-ca.pem")

	if !isAndroidRuntime() {
		t.Fatal("宿主注入 WB2A_CA_FILE 时应判定为 Android（最强信号）")
	}
}

// ── 证书加载 ────────────────────────────────────────────────────────

// TestLoadDirReadsDerFiles 是**主锚点**：Android 系统 CA 是 DER 散文件，
// 不是 PEM。若实现只走 AppendCertsFromPEM，这里会加载 0 张。
//
// ★ 反向注入验证：把 appendCertBytes 里的 DER 分支删掉（只留 PEM），
// 本用例精确变红（loadedN 从 2 变 0）。这是这条用例存在的全部理由 ——
// Android 目录全是 DER，只支持 PEM 等于完全没修。
func TestLoadDirReadsDerFiles(t *testing.T) {
	androidEnv(t)
	resetPool()
	der, _ := makeCert(t)

	fs := newFakeFS()
	fs.addDir("/system/etc/security/cacerts", "9aef356c.0", "1d3472b9.0")
	fs.addFile("/system/etc/security/cacerts/9aef356c.0", der)
	fs.addFile("/system/etc/security/cacerts/1d3472b9.0", der)
	fs.install(t)

	if n := Loaded(); n != 2 {
		t.Fatalf("期望加载 2 张 DER 证书，实际 %d —— "+
			"检查 appendCertBytes 是否遗漏了 DER 分支（Android 目录全是 DER，不是 PEM）", n)
	}
	if Install() == nil {
		t.Fatal("Android 上 Install() 应返回非 nil 的池")
	}
}

// TestLoadDirAcceptsPemToo 用户手工装的证书可能是 PEM，也要认。
func TestLoadDirAcceptsPemToo(t *testing.T) {
	androidEnv(t)
	resetPool()
	_, pemBytes := makeCert(t)

	fs := newFakeFS()
	fs.addDir("/data/misc/keychain/cacerts-added", "user.pem")
	fs.addFile("/data/misc/keychain/cacerts-added/user.pem", pemBytes)
	fs.install(t)

	if n := Loaded(); n != 1 {
		t.Fatalf("期望加载 1 张 PEM 证书，实际 %d", n)
	}
}

// TestLoadDirSkipsGarbage 单个坏文件不能拖垮整体（系统目录里混入非证书文件）。
func TestLoadDirSkipsGarbage(t *testing.T) {
	androidEnv(t)
	resetPool()
	der, _ := makeCert(t)

	fs := newFakeFS()
	fs.addDir("/system/etc/security/cacerts", "good.0", "garbage.0", "README.txt")
	fs.addFile("/system/etc/security/cacerts/good.0", der)
	fs.addFile("/system/etc/security/cacerts/garbage.0", []byte("not a certificate at all"))
	fs.addFile("/system/etc/security/cacerts/README.txt", []byte("text file"))
	fs.install(t)

	if n := Loaded(); n != 1 {
		t.Fatalf("期望只加载 1 张（跳过坏文件与 .txt），实际 %d", n)
	}
}

// TestInstallReturnsNilOnPlainLinux 是**零回归的守卫**：
// 非 Android 上必须返回 nil，让 Transport 保持 Go 默认验证。
//
// 若这里返回了非 nil 池且是空的，Linux 桌面上的所有 HTTPS 都会失败 ——
// 那是个比原缺陷更严重的回归（把只在 Android 上坏的东西搬到所有平台）。
func TestInstallReturnsNilOnPlainLinux(t *testing.T) {
	plainLinuxEnv(t)
	resetPool()
	fs := newFakeFS()
	// 即便"碰巧"存在证书目录，非 Android 也不该介入。
	der, _ := makeCert(t)
	fs.addDir("/system/etc/security/cacerts", "a.0")
	fs.addFile("/system/etc/security/cacerts/a.0", der)
	fs.install(t)

	if Install() != nil {
		t.Fatal("非 Android 上 Install() 必须返回 nil（保持 Go 默认验证），否则会劫持正常 HTTPS")
	}
	if Loaded() != 0 {
		t.Fatalf("非 Android 上不应加载任何证书，实际 %d 张", Loaded())
	}
}

// TestExtraFileIsLoaded 宿主定向指定证书文件时要生效。
func TestExtraFileIsLoaded(t *testing.T) {
	androidEnv(t)
	resetPool()
	_, pemBytes := makeCert(t)

	fs := newFakeFS()
	fs.addFile("/sdcard/custom-ca.pem", pemBytes)
	fs.install(t)
	_ = os.Setenv(EnvKeyCertFile, "/sdcard/custom-ca.pem")

	if n := Loaded(); n != 1 {
		t.Fatalf("期望从 %s 加载 1 张，实际 %d", EnvKeyCertFile, n)
	}
}

// TestEmptyAndroidDirsLeavesNilPool 在 Android 上却读不到证书时：
// 返回 nil（不把空池交给 Transport），但日志要留痕。
//
// 为什么返回 nil 而不是空池：空池会让 tls 的 verify 直接失败并报
// "certificate signed by unknown authority"（与原缺陷同症状）；
// 返回 nil 则 Go 仍会尝试自己的加载逻辑 —— 两者都注定失败，
// 但 nil 保留了"万一 Go 那边能读到"的可能，且语义上"未介入"更诚实。
func TestEmptyAndroidDirsLeavesNilPool(t *testing.T) {
	androidEnv(t)
	resetPool()
	fs := newFakeFS()
	fs.addDir("/system/etc/security/cacerts") // 空目录
	fs.install(t)

	if n := Loaded(); n != 0 {
		t.Fatalf("空目录应加载 0 张，实际 %d", n)
	}
	if Install() != nil {
		t.Fatal("一张证书都没读到时应返回 nil（不把空池交给 Transport）")
	}
}

// TestPoolActuallyVerifiesCertificate 端到端语义：装出来的池真的能验证
// 用它签发的证书 —— 否则"加载了 N 张"只是数字好看。
func TestPoolActuallyVerifiesCertificate(t *testing.T) {
	androidEnv(t)
	resetPool()
	der, _ := makeCert(t)

	fs := newFakeFS()
	fs.addDir("/system/etc/security/cacerts", "ca.0")
	fs.addFile("/system/etc/security/cacerts/ca.0", der)
	fs.install(t)

	pool := Install()
	if pool == nil {
		t.Fatal("池不应为空")
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("解析证书失败：%v", err)
	}
	// 自签 CA 验证自身：链要能走通才算真的装进去了。
	if _, err := cert.Verify(x509.VerifyOptions{
		Roots:     pool,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	}); err != nil {
		t.Fatalf("装进池的证书无法通过验证：%v —— 池内容不对", err)
	}
}

// TestAndroidRuntimeDoesNotUseCompileTimeGOOS 是本包最重要的一条守卫。
//
// 它断言的是**行为**："在 GOOS=linux 编出的测试二进制里，只要运行期特征
// 具备，判定就为真"。androiddns 当初正是因为用了 runtime.GOOS
// （编译期常量），整个包**从未生效过一次**。
//
// 这条用例在测试二进制（GOOS=linux）中运行 —— 如果实现里出现
// runtime.GOOS == "android" 这类判据，它必然返回 false，本用例立刻变红。
func TestAndroidRuntimeDoesNotUseCompileTimeGOOS(t *testing.T) {
	androidEnv(t)
	resetPool()
	fs := newFakeFS()
	fs.install(t)

	// 此刻：GOOS=linux（测试二进制），但运行期特征全是 Android。
	if !isAndroidRuntime() {
		t.Fatal("GOOS=linux 的二进制 + Android 运行期特征 → 判定必须为真。" +
			"若为假，说明实现退回了 runtime.GOOS（编译期常量），" +
			"整个包在真机上会像 androiddns 当初那样从未生效")
	}
	if strings.Contains(strings.Join([]string{"linux"}, ""), "android") {
		t.Skip("不可达，仅保持 strings 被引用") // 防止 import 被优化掉
	}
}
