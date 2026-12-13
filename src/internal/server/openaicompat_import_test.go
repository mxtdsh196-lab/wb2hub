package server

// openaicompat_import_test.go —— 导入端点的回归锚点（3.73）。
//
// 测的是「哪些输入必须被拒」，而不是 happy path 细节：
// 导入是一个**会改磁盘与账号池**的操作，让坏输入溜进去的代价远高于拒绝一个
// 边界输入（用户重试一次的成本很低）。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"workbuddy2api/internal/openaicompat"
	"workbuddy2api/internal/pool"
)

// newOCImportHandler 构造一个最小 Handler（带临时 auth 目录 + 指定实例）。
func newOCImportHandler(t *testing.T, instances ...openaicompat.Instance) (*Handler, string) {
	t.Helper()
	dir := t.TempDir()
	h := &Handler{cfg: Config{
		Pool:         pool.New(""),
		AuthDir:      dir,
		OpenAICompat: instances,
	}}
	return h, dir
}

// doImport 打一次导入端点，返回状态码与响应体。
func doImport(t *testing.T, h *Handler, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/admin/accounts/import-compat",
		strings.NewReader(body))
	w := httptest.NewRecorder()
	h.adminOpenAICompatImport(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func lobInstance() openaicompat.Instance {
	return openaicompat.Instance{
		Name:      "lobsterai",
		BaseURL:   "https://lobsterai-server.youdao.com/api/proxy/v1/chat/completions",
		ModelsURL: "https://lobsterai-server.youdao.com/api/models/available",
	}
}

// TestOCImportRejectsUnregisteredInstance 未注册的实例名必须被拒。
//
// 这条是**最重要的一条**：放过它会让账号带着 realm=lobster 进池，但
// ocInstanceByName 返回 nil → 没有任何路由能处理 → 请求永远 503，
// 而账号在面板里看着一切正常。
func TestOCImportRejectsUnregisteredInstance(t *testing.T) {
	h, dir := newOCImportHandler(t, lobInstance())

	code, out := doImport(t, h, `{"instance":"lobster","api_key":"sk-x"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("status=%d want 400（未注册实例必须被拒）", code)
	}
	msg, _ := out["error"].(map[string]any)
	text, _ := msg["message"].(string)
	if !strings.Contains(text, "未在 config") {
		t.Errorf("错误信息应说明「未注册」，实际: %s", text)
	}
	// 提示里要列出已配置的实例名，用户才知道该填什么。
	if !strings.Contains(text, "lobsterai") {
		t.Errorf("错误信息应列出已配置实例，实际: %s", text)
	}
	// 关键：不能有文件落盘。
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("被拒的导入不该落盘，实际写了 %d 个文件", len(ents))
	}
}

// TestOCImportRejectsEmptyKey 空 key 必须被拒。
func TestOCImportRejectsEmptyKey(t *testing.T) {
	h, dir := newOCImportHandler(t, lobInstance())
	for _, body := range []string{
		`{"instance":"lobsterai"}`,
		`{"instance":"lobsterai","api_key":""}`,
		`{"instance":"lobsterai","api_key":"   "}`,
	} {
		code, _ := doImport(t, h, body)
		if code != http.StatusBadRequest {
			t.Errorf("body=%s status=%d want 400", body, code)
		}
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("被拒的导入不该落盘，实际 %d 个文件", len(ents))
	}
}

// TestOCImportRejectsBadUID uid 含路径分隔符必须被拒（防目录穿越）。
func TestOCImportRejectsBadUID(t *testing.T) {
	h, _ := newOCImportHandler(t, lobInstance())
	for _, uid := range []string{"../etc/passwd", "a/b", `a\b`} {
		body := `{"instance":"lobsterai","api_key":"sk-x","uid":"` + uid + `"}`
		code, _ := doImport(t, h, body)
		if code != http.StatusBadRequest {
			t.Errorf("uid=%q status=%d want 400（必须挡目录穿越）", uid, code)
		}
	}
}

// TestOCImportSucceeds 正常导入：落盘 + 进池 + realm 正确。
func TestOCImportSucceeds(t *testing.T) {
	h, dir := newOCImportHandler(t, lobInstance())

	code, out := doImport(t, h, `{"instance":"lobsterai","api_key":"sk-test-123","nickname":"我的龙虾"}`)
	if code != http.StatusOK {
		t.Fatalf("status=%d body=%v", code, out)
	}
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("ok 应为 true: %v", out)
	}
	uid, _ := out["uid"].(string)
	if !strings.HasPrefix(uid, "oc-lobsterai-") {
		t.Errorf("uid=%q 应以 oc-<实例名>- 开头（自动生成）", uid)
	}
	if realm, _ := out["realm"].(string); realm != "lobsterai" {
		t.Errorf("realm=%q want lobsterai", realm)
	}

	// 文件必须真的写出来。
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("应写入 1 个凭据文件，实际 %d", len(ents))
	}
	if !strings.HasSuffix(ents[0].Name(), ".json") {
		t.Errorf("文件名=%q 应以 .json 结尾", ents[0].Name())
	}

	// 账号必须进池，且 realm 判定正确。
	acct := h.cfg.Pool.AuthByUID(uid)
	if acct == nil {
		t.Fatal("账号没进池")
	}
	if got := acct.Realm(); got != "lobsterai" {
		t.Errorf("池里账号 Realm()=%q want lobsterai（realmLocked 的 compat 分支没生效）", got)
	}
	if got := acct.AccessTokenValue(); got != "sk-test-123" {
		t.Errorf("key 没存对: %q", got)
	}
}

// TestOCImportIsIdempotent 同一把 key 重复导入应覆盖同一条（不堆账号）。
//
// 为什么重要：用户很可能重复点「导入」（不确定上次成没成）。如果每次都
// 生成新 uid，池里会出现多条同 key 账号互相抢请求，而面板上看不出异常。
func TestOCImportIsIdempotent(t *testing.T) {
	h, dir := newOCImportHandler(t, lobInstance())
	body := `{"instance":"lobsterai","api_key":"sk-same"}`

	_, out1 := doImport(t, h, body)
	_, out2 := doImport(t, h, body)

	uid1, _ := out1["uid"].(string)
	uid2, _ := out2["uid"].(string)
	if uid1 != uid2 {
		t.Errorf("同一把 key 两次导入生成了不同 uid: %q vs %q", uid1, uid2)
	}
	if a, _ := out2["action"].(string); a != "updated" {
		t.Errorf("第二次导入 action=%q want updated", a)
	}
	// 两次都写同一条路径 → 目录里仍只有一个文件。
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Errorf("重复导入应覆盖同一文件，实际 %d 个", len(ents))
	}
}

// TestOCImportNoteWhenNoRefresh 没配 refresh_url 时要提示「过期需重导」。
//
// 现实意义：多数 OpenAI 兼容平台只给长期 Key，用户会默认以为「既然是 key
// 就不会过期」。明确提示能避免「用了半年突然不能用了，以为是 bug」。
func TestOCImportNoteWhenNoRefresh(t *testing.T) {
	h, _ := newOCImportHandler(t, lobInstance())
	_, out := doImport(t, h, `{"instance":"lobsterai","api_key":"sk-x"}`)
	note, _ := out["note"].(string)
	if !strings.Contains(note, "重新导入") {
		t.Errorf("无 refresh_url 时应提示重新导入，实际 note=%q", note)
	}
}

// TestShortHashStable shortHash 必须稳定且长度固定。
func TestShortHashStable(t *testing.T) {
	a := shortHash("sk-test-123")
	b := shortHash("sk-test-123")
	c := shortHash("sk-test-124")
	if a != b {
		t.Errorf("同一输入应得到同一哈希: %q vs %q", a, b)
	}
	if a == c {
		t.Error("不同输入不该得到同一哈希")
	}
	if len(a) != 12 {
		t.Errorf("长度=%d want 12（固定长度，uid 里不该出现变长格式）", len(a))
	}
	for _, ch := range a {
		if !strings.ContainsRune("0123456789abcdef", ch) {
			t.Errorf("哈希含非十六进制字符 %q", ch)
		}
	}
}

// TestOCImportFilenameInAuthDir 落盘路径必须在 auth 目录内（防穿越）。
func TestOCImportFilenameInAuthDir(t *testing.T) {
	h, dir := newOCImportHandler(t, lobInstance())
	_, out := doImport(t, h, `{"instance":"lobsterai","api_key":"sk-x","uid":"safe-uid"}`)
	file, _ := out["file"].(string)
	if file != "workbuddy-safe-uid.json" {
		t.Errorf("file=%q want workbuddy-safe-uid.json", file)
	}
	full := filepath.Join(dir, file)
	if _, err := os.Stat(full); err != nil {
		t.Errorf("文件应存在于 auth 目录内: %v", err)
	}
}
