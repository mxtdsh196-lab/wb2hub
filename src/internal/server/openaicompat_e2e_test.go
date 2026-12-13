package server

// openaicompat_e2e_test.go —— openai-compat的端到端集成测试（3.75）。
//
//与 client_test.go的分工：那个测协议细节（前缀、解析、续期字段），
//这个测**真实链路**：真实 Handler →真实 openaicompat.Client → httptest模拟上游。
//
//为什么要集成而不是只测单元：本域的 bug最容易出在「接缝」上 ——
//模型列表从哪拿、前缀在哪一层剥、鉴权头谁加、响应怎么回给客户端。
//单元测试全绿但接缝错位是常见形态（本项目其它域踩过多次）。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/openaicompat"
	"workbuddy2api/internal/pool"
)

// mockUpstream模拟一个 OpenAI兼容上游，记录收到的请求。
type mockUpstream struct {
	srv *httptest.Server

	mu sync.Mutex
	//最近一次 chat请求
	lastModel string
	lastAuth  string
	lastTools bool
	//最近一次 refresh请求体
	lastRefresh map[string]any
	refreshHits int
	//让 models探测返回500（测兜底）
	modelsFail bool
}

func newMockUpstream(t *testing.T) *mockUpstream {
	t.Helper()
	m := &mockUpstream{}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		fail := m.modelsFail
		m.mu.Unlock()
		if fail {
			w.WriteHeader(500)
			w.Write([]byte("boom"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]string{{"id": "mock-a"}, {"id": "mock-b"}},
		})
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var probe struct {
			Model  string          `json:"model"`
			Tools  json.RawMessage `json:"tools"`
			Stream bool            `json:"stream"`
		}
		json.Unmarshal(raw, &probe)
		m.mu.Lock()
		m.lastModel = probe.Model
		m.lastAuth = r.Header.Get("Authorization")
		m.lastTools = len(probe.Tools) > 0
		m.mu.Unlock()

		if probe.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			for _, p := range []string{"he", "llo"} {
				b, _ := json.Marshal(map[string]any{
					"choices": []map[string]any{{"delta": map[string]string{"content": p}}},
				})
				w.Write([]byte("data: " + string(b) + "\n\n"))
			}
			w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"content": "mock-ok"}}},
		})
	})
	mux.HandleFunc("/refresh", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		m.mu.Lock()
		m.lastRefresh = body
		m.refreshHits++
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "refreshed-key",
			"refresh_token": "refreshed-rt",
			"expires_in":    3600,
		})
	})
	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

// newOCHandler构造带 openai-compat实例与一个账号的 Handler。
func newOCHandler(t *testing.T, upstream string, in openaicompat.Instance) (*Handler, *auth.Auth) {
	t.Helper()
	p := pool.New("")
	a := &auth.Auth{
		UID:         "oc-test-1",
		Nickname:    "测试号",
		AccessToken: "sk-test",
	}
	a.SetRealmForCompat(in.Name)
	a.SetOpenAICompatRaw(map[string]string{
		"uuid": "u-1", "firstKeyfrom": "k1", "latestKeyfrom": "k2",
	})
	p.Add(a)
	//清掉同名实例的模型缓存：ocModelsCache是**包级全局**的（生产上这样做是对的 ——
	//一个进程只有一份配置），但测试里多个用例都用 "mock"这个实例名，
	//不清就会串味：前一个用例探测到的2个模型会被后一个用例命中缓存。
	//
	//同时顺手把缓存清空也验证了「首次探测」这条路径。
	ocModelsCache.Lock()
	delete(ocModelsCache.byName, in.Name)
	ocModelsCache.Unlock()

	h := &Handler{cfg: Config{
		Pool:         p,
		AuthDir:      t.TempDir(),
		OpenAICompat: []openaicompat.Instance{in},
	}}
	return h, a
}

// TestOCE2EModelsProbe模型列表：真实探测 →带前缀输出。
func TestOCE2EModelsProbe(t *testing.T) {
	m := newMockUpstream(t)
	in := openaicompat.Instance{
		Name: "mock", BaseURL: m.srv.URL + "/v1/chat/completions",
		ModelsURL: m.srv.URL + "/v1/models",
	}
	h, _ := newOCHandler(t, m.srv.URL, in)

	entries := h.ocModelEntries(context.Background(), &h.cfg.OpenAICompat[0])
	if len(entries) != 2 {
		t.Fatalf("模型数=%d want2（应从上游探测到2个）", len(entries))
	}
	ids := []string{entries[0]["id"].(string), entries[1]["id"].(string)}
	for _, id := range ids {
		if !strings.HasPrefix(id, "mock:") {
			t.Errorf("模型 id=%q缺 mock:前缀", id)
		}
	}
	if src := entries[0]["openaicompat_source"]; src != "probe" {
		t.Errorf("来源=%v want probe（成功探测应标 probe）", src)
	}
}

// TestOCE2EModelsFallbackOnFailure探测失败 →回静态表（不是空）。
//
// 这是3.72的核心教训：空列表 =整域从模型广场消失。
func TestOCE2EModelsFallbackOnFailure(t *testing.T) {
	m := newMockUpstream(t)
	m.modelsFail = true
	in := openaicompat.Instance{
		Name: "mock", BaseURL: m.srv.URL + "/v1/chat/completions",
		ModelsURL:    m.srv.URL + "/v1/models",
		StaticModels: []string{"static-a", "static-b", "static-c"},
	}
	h, _ := newOCHandler(t, m.srv.URL, in)

	entries := h.ocModelEntries(context.Background(), &h.cfg.OpenAICompat[0])
	if len(entries) != 3 {
		t.Fatalf("模型数=%d want3（探测失败必须回静态表，不能是空）", len(entries))
	}
	if src := entries[0]["openaicompat_source"]; src != "static" {
		t.Errorf("来源=%v want static", src)
	}
}

// TestOCE2EChatStripsPrefixAndPassesTools对话链路：
// ·前缀被剥掉（上游收到裸模型名）
// ·鉴权头是本账号的 key
// · tools原样透传（本域的核心价值）
// ·流式响应原样回给客户端
func TestOCE2EChatStripsPrefixAndPassesTools(t *testing.T) {
	m := newMockUpstream(t)
	in := openaicompat.Instance{
		Name: "mock", BaseURL: m.srv.URL + "/v1/chat/completions",
		ModelsURL: m.srv.URL + "/v1/models",
	}
	h, acct := newOCHandler(t, m.srv.URL, in)

	body := []byte(`{
		"model":"mock:gpt-4",
		"stream":true,
		"messages":[{"role":"user","content":"hi"}],
		"tools":[{"type":"function","function":{"name":"f","parameters":{}}}]
	}`)
	w := httptest.NewRecorder()
	if err := h.ocChat(context.Background(), w, acct, &h.cfg.OpenAICompat[0], body, true); err != nil {
		t.Fatalf("ocChat err=%v", err)
	}

	//①上游收到的是裸模型名
	if m.lastModel != "gpt-4" {
		t.Errorf("上游收到 model=%q want gpt-4（前缀必须剥掉）", m.lastModel)
	}
	//②鉴权头正确
	if m.lastAuth != "Bearer sk-test" {
		t.Errorf("上游收到 Authorization=%q want Bearer sk-test", m.lastAuth)
	}
	//③ tools透传（转一次就可能丢，这是本域存在的意义）
	if !m.lastTools {
		t.Error("tools被丢了 ——本域的核心价值就是原生支持 tool_calls")
	}
	//④客户端收到的流式内容完整
	out := w.Body.String()
	for _, want := range []string{"he", "llo", "[DONE]"} {
		if !strings.Contains(out, want) {
			t.Errorf("客户端响应缺 %q，实际: %s", want, truncateStr(out, 200))
		}
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "event-stream") {
		t.Errorf("Content-Type=%q应为 text/event-stream", ct)
	}
}

// TestOCE2EChatNonStream非流式透传。
func TestOCE2EChatNonStream(t *testing.T) {
	m := newMockUpstream(t)
	in := openaicompat.Instance{
		Name: "mock", BaseURL: m.srv.URL + "/v1/chat/completions",
		ModelsURL: m.srv.URL + "/v1/models",
	}
	h, acct := newOCHandler(t, m.srv.URL, in)

	body := []byte(`{"model":"mock:gpt-4","messages":[{"role":"user","content":"hi"}]}`)
	w := httptest.NewRecorder()
	if err := h.ocChat(context.Background(), w, acct, &h.cfg.OpenAICompat[0], body, false); err != nil {
		t.Fatalf("ocChat err=%v", err)
	}
	if !strings.Contains(w.Body.String(), "mock-ok") {
		t.Errorf("非流式响应未透传: %s", w.Body.String())
	}
}

// TestOCE2ERefreshSendsExtraFromAuth续期链路：
// · extra从 auth的 openaicompat段读出（3.75的关键）
// · refresh请求体带上配置的 RefreshExtra字段
// ·新 key回写账号
func TestOCE2ERefreshSendsExtraFromAuth(t *testing.T) {
	m := newMockUpstream(t)
	in := openaicompat.Instance{
		Name: "mock", BaseURL: m.srv.URL + "/v1/chat/completions",
		ModelsURL:    m.srv.URL + "/v1/models",
		RefreshURL:   m.srv.URL + "/refresh",
		RefreshExtra: []string{"uuid", "firstKeyfrom", "latestKeyfrom"},
	}
	h, acct := newOCHandler(t, m.srv.URL, in)
	_ = h

	//给账号一个 RT +已过期的 ExpiresAt，触发预续期。
	acct.Lock()
	acct.RefreshToken = "old-rt"
	acct.ExpiresAt = 1 //已过期
	acct.Unlock()

	body := []byte(`{"model":"mock:gpt-4","messages":[]}`)
	w := httptest.NewRecorder()
	if err := h.ocChat(context.Background(), w, acct, &h.cfg.OpenAICompat[0], body, false); err != nil {
		t.Fatalf("ocChat err=%v", err)
	}

	if m.refreshHits == 0 {
		t.Fatal("没有发生预续期（ExpiresAt已过期应触发）")
	}
	// extra三个字段必须都在 refresh请求体里
	for _, k := range []string{"uuid", "firstKeyfrom", "latestKeyfrom"} {
		if m.lastRefresh[k] == nil {
			t.Errorf("refresh请求体缺 %q（应从 auth的 openaicompat段落读出）", k)
		}
	}
	//新 key必须回写到账号
	if got := acct.AccessTokenValue(); got != "refreshed-key" {
		t.Errorf("账号 key=%q want refreshed-key（续期后应回写）", got)
	}
}
