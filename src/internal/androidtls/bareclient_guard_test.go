package androidtls

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// bareClientRe 匹配"新建 http.Client 但没给 Transport"的写法。
//
// 只匹配同一行内没有 Transport 的情况；多行的正确写法（先建 transport 变量再传）
// 不会命中。这是**守卫**而非完备检查 —— 目的不是抓住所有形态，而是让"顺手 new 一个
// client"这个动作在 go test 阶段就被拦下。
//
// ⚠️ 必须逐行匹配并**跳过注释行**：本文件与各调用点的注释里大量写着
// `&http.Client{...}`（作为"曾经的错误写法"的说明）。若对整份源码做全文匹配，
// 这些注释会被当成违规命中 —— 守卫立刻变成满屏噪声，反而没人看（2.27 实测踩到，
// 第一版就是这么误报的：5 条命中里 4 条是注释）。
var bareClientRe = regexp.MustCompile(`&http\.Client\{`)

// bareTransportRe 匹配"新建 http.Transport"的锚点（守卫 scanBareTransports 使用）。
//
// ★ 为什么必须补这条守卫（2.31 修的真实缺陷）：原守卫只抓 `&http.Client{...}`，
// 而**裸 `&http.Transport{...}` 同样致命** —— 手搓 transport 时漏掉
// `TLSClientConfig.RootCAs`，在 Android 上照样报 certificate signed by unknown
// authority，但因为它带了 Transport 字段，client 那条守卫**放行**。
// 实测就是 Trae 登录回调里 ExchangeToken 打 api.trae.com.cn 抛的错：
// 手搓的 transport 只有连接池/超时参数，没有 RootCAs。
//
// 修法是让每个 transport 都经 androidtls.NewTransport() 派生（它设 RootCAs），
// 守卫判据 = 该 transport 字面量里必须出现 RootCAs 或 androidtls.NewTransport()。
var bareTransportRe = regexp.MustCompile(`&http\.Transport\{`)

// 编译期引用：bareTransportRe 与 bareClientRe 都是守卫的形态锚（保留为具名
// 正则以示意图；实际扫描用 strings.Index 做花括号配对，见 scanBareTransports）。
var _ = bareTransportRe
var _ = bareClientRe

// lineIsComment 判断整行是否注释（// 开头，允许前导空白）。
// 块注释（/* */）在本项目的这类写法里没出现过，不处理 —— 守卫宁可少抓不可乱抓。
func lineIsComment(line string) bool {
	return strings.HasPrefix(strings.TrimSpace(line), "//")
}

// scanBareClients 扫描 src，返回违规行（含行号与内容）。
//
// 判据分两步，避免单行正则 `\{[^}]*\}` 在注释里误命中：
//  1. 逐行找 `&http.Client{`，跳过注释行；
//  2. 从该行的 `{` 起做**花括号配对**，取整个字面量，再看其中有没有 Transport。
//     这样跨行的正确写法（`tr := ...; client := &http.Client{... Transport: tr}`）
//     也能正确判定。
func scanBareClients(src string) []string {
	var out []string
	lines := strings.Split(src, "\n")
	for i, ln := range lines {
		if lineIsComment(ln) {
			continue
		}
		idx := strings.Index(ln, "&http.Client{")
		if idx < 0 {
			continue
		}
		// 从整个字面量里找 Transport（可能跨行）：向后拼若干行做配对。
		lit := collectLiteral(lines, i, idx+len("&http.Client{"))
		if !strings.Contains(lit, "Transport") {
			out = append(out, fmt.Sprintf("%d: %s", i+1, strings.TrimSpace(ln)))
		}
	}
	return out
}

// collectLiteral 从 lines[startLine] 的 openPos 之后开始配对花括号，返回该字面量。
// 上限 40 行：正常结构体字面量远小于此，超出说明形态异常，截断即可（守卫不追求完备）。
func collectLiteral(lines []string, startLine, openPos int) string {
	var b strings.Builder
	depth := 1 // 已消费掉开头的 '{'
	for i := startLine; i < len(lines) && i < startLine+40; i++ {
		seg := lines[i]
		if i == startLine {
			seg = seg[openPos:]
		}
		for _, ch := range seg {
			switch ch {
			case '{':
				depth++
			case '}':
				depth--
			}
			if depth == 0 {
				return b.String()
			}
			b.WriteRune(ch)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// TestNoBareHTTPClientInProduction 守卫生效范围：本模块所有**非测试** Go 文件
// 不得出现裸 `&http.Client{...}`（即没有 Transport 字段的）。
//
// ── 为什么需要这条守卫（2.27 事故复盘）──────────────────────────
// 同一类缺陷在本项目**犯了四次**：
//
//	2.21  upstream.newTransport        ← 修了
//	2.26  cmd/login（CLI 小工具）      ← 修了
//	2.27  internal/server 登录向导     ← 真机事故才发现
//	2.27  internal/codearts 两处兜底   ← 顺带查出
//
// 逐个修不可靠：每次都要等到真机上炸 TLS，而桌面测试**永远绿**（Go 在 Linux 上
// 能正常读 /etc/ssl/certs，根本走不到 Android 那条空池路径）。
//
// 这条守卫把"新代码要发 HTTPS"收敛到 androidtls.NewClient/NewTransport 一条路：
// 写了裸 client → go test 直接红，不再依赖真机发现。
//
// 例外：acct（cmd/acct）打的是**本地网关 127.0.0.1**，不涉及 TLS，故白名单放行。
//
// ★ 2.99：白名单原本还有一条 "internal/cmd/acct/main.go" —— 那是 src/internal/cmd/
// 下与 src/cmd/ 完全重复的一套旧副本（七个目录 acct/activity/credit/login/server/
// signin/trial）。其中 internal/cmd/server 比 cmd/server 少了 Alerting/BindFile/
// Chains 等字段、还缺整个 store.go，早已停在 10-02 不再同步。
// 只有 cmd/ 下的版本被 build.sh 构建（./cmd/server），internal/cmd 是纯冗余，
// 已整体删除，白名单同步去掉那条 —— 留着会让守卫“以为”有个不存在的例外文件。
func TestNoBareHTTPClientInProduction(t *testing.T) {
	root := moduleRoot(t)

	// 白名单：这些文件打本地 HTTP，无 TLS 语义。
	allow := map[string]bool{
		"cmd/acct/main.go": true,
	}

	var offenders []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil // 尽力而为：读不到就跳过，不让守卫本身成为故障源
		}
		if info.IsDir() {
			// 跳过 vendor/.git 等；本项目无 vendor，但防御性跳过隐藏目录。
			if strings.HasPrefix(info.Name(), ".") && path != root {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel := filepath.ToSlash(mustRel(root, path))
		if allow[rel] {
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		// 逐行扫描 + 跳过注释：注释里写 `&http.Client{...}` 说明"曾经的错误写法"
		// 是正常且有益的，不能当违规（第一版全文匹配就因此误报 4 条）。
		for _, hit := range scanBareClients(string(raw)) {
			offenders = append(offenders, rel+": "+hit)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk 失败: %v", err)
	}

	if len(offenders) > 0 {
		t.Fatalf("发现裸 &http.Client{...}（缺 Transport）—— 在 Android 上会因根证书池为空"+
			"而报 certificate signed by unknown authority。\n"+
			"请改用 androidtls.NewClient(timeout, jar) 或 androidtls.NewTransport()。\n"+
			"若确为本地明文 HTTP（如打 127.0.0.1 的 CLI），请加入本测试的白名单。\n\n"+
			"命中：\n  %s", strings.Join(offenders, "\n  "))
	}
}

// testNoBareTransport 扫描 src，返回"新建 http.Transport 但字面量里既无
// androidtls.NewTransport() 也无 RootCAs"的违规行。
//
// 与 scanBareClients 同构（逐行找锚点 + 花括号配对 + 跳过注释行），
// 判据换成：字面量里要有 RootCAs 或 androidtls.NewTransport()。
func scanBareTransports(src string) []string {
	var out []string
	lines := strings.Split(src, "\n")
	for i, ln := range lines {
		if lineIsComment(ln) {
			continue
		}
		idx := strings.Index(ln, "&http.Transport{")
		if idx < 0 {
			continue
		}
		lit := collectLiteral(lines, i, idx+len("&http.Transport{"))
		if strings.Contains(lit, "RootCAs") || strings.Contains(lit, "androidtls.NewTransport(") {
			continue // 已挂根证书池（或经权威构造函数派生）
		}
		out = append(out, fmt.Sprintf("%d: %s", i+1, strings.TrimSpace(ln)))
	}
	return out
}

// TestNoBareHTTPTransportInProduction 守卫生效范围：本模块所有**非测试** Go 文件
// 里的 `&http.Transport{...}` 字面量必须挂根证书池（RootCAs 或经
// androidtls.NewTransport() 派生）。
//
// ── 为什么需要这条（2.31 事故复盘）──────────────────────────
// 原有 TestNoBareHTTPClientInProduction 只抓"client 没给 Transport"，抓不到
// "Transport 本身没挂 RootCAs"。Trae 的 client.go 就踩了这个盲区：它**给了**
// `Transport: sharedTransport`（故 client 守卫放行），但 sharedTransport 是手搓的
// `&http.Transport{MaxIdleConns:...}` —— 没有 RootCAs，真机上 ExchangeToken 报
// "x509: certificate signed by unknown authority"。
//
// 守卫判据必须落在 **transport 字面量内部**，才拦得住这一类。
func TestNoBareHTTPTransportInProduction(t *testing.T) {
	root := moduleRoot(t)

	var offenders []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.IsDir() {
			if strings.HasPrefix(info.Name(), ".") && path != root {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel := filepath.ToSlash(mustRel(root, path))
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		isAndroidTLS := strings.HasPrefix(rel, "internal/androidtls/")
		_ = isAndroidTLS // androidtls 自身的 NewTransport 字面量含 RootCAs，扫描自然通过
		for _, hit := range scanBareTransports(string(raw)) {
			offenders = append(offenders, rel+": "+hit)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk 失败: %v", err)
	}

	if len(offenders) > 0 {
		t.Fatalf("发现未挂根证书池的 &http.Transport{...} —— 在 Android 上会因根证书池为空"+
			"而报 certificate signed by unknown authority（实测 Trae ExchangeToken 就这么炸的）。\n"+
			"请改为：tr := androidtls.NewTransport(); 再按需补连接池/超时参数。\n\n"+
			"命中：\n  %s", strings.Join(offenders, "\n  "))
	}
}

// mustRel 相对路径（出错时回退为原路径，不阻断扫描）。
func mustRel(base, target string) string {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return target
	}
	return rel
}

// moduleRoot 定位模块根（含 go.mod 的目录）。
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("未找到 go.mod（模块根）")
		}
		dir = parent
	}
}
