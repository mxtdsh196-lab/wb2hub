package openaicompat

// client_test.go —— 通用 OpenAI 兼容上游的回归锚点。
//
// 测的是「协议契约」而不是实现细节：改内部结构这些测试不该红，
// 但改行为（前缀处理、续期字段、兜底策略）必须红。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestInstanceValidate 配置校验：错误信息要指明哪个字段，不能只说 invalid。
func TestInstanceValidate(t *testing.T) {
	cases := []struct {
		name    string
		in      Instance
		wantErr string // 空 = 期望通过
	}{
		{
			name:    "name 为空",
			in:      Instance{BaseURL: "https://x/v1/chat/completions", StaticModels: []string{"m"}},
			wantErr: "name 不能为空",
		},
		{
			name:    "name 含大写",
			in:      Instance{Name: "Lobster", BaseURL: "https://x/y", StaticModels: []string{"m"}},
			wantErr: "小写字母",
		},
		{
			name:    "name 含冒号",
			in:      Instance{Name: "a:b", BaseURL: "https://x/y", StaticModels: []string{"m"}},
			wantErr: "小写字母",
		},
		{
			name:    "base_url 为空",
			in:      Instance{Name: "x", StaticModels: []string{"m"}},
			wantErr: "base_url 不能为空",
		},
		{
			name:    "base_url 没协议",
			in:      Instance{Name: "x", BaseURL: "example.com/v1", StaticModels: []string{"m"}},
			wantErr: "http://",
		},
		{
			name:    "既无 models_url 也无 static",
			in:      Instance{Name: "x", BaseURL: "https://x/v1"},
			wantErr: "至少要有一个",
		},
		{
			name: "完整配置通过",
			in: Instance{
				Name: "lobsterai", BaseURL: "https://x/api/proxy/v1/chat/completions",
				ModelsURL: "https://x/api/models/available",
			},
		},
		{
			name: "只有静态模型也通过",
			in: Instance{
				Name: "simple", BaseURL: "https://x/v1/chat/completions",
				StaticModels: []string{"gpt-4"},
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.in.Validate()
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("期望通过，实际报错: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("期望报错含 %q，实际通过", c.wantErr)
			}
			if !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("错误信息 %q 里没有 %q（用户看到的就是这句话，必须指明字段）",
					err.Error(), c.wantErr)
			}
		})
	}
}

// TestStripModelPrefix 只动 model 字段，其余字节必须原样保留。
//
// 为什么这条重要：OpenAI 请求体里有大量可选字段（tools / response_format /
// 多模态…），重写整个 body 丢一个字段就是静默降级。这个测试钉住「只改 model」。
func TestStripModelPrefix(t *testing.T) {
	body := []byte(`{
		"model":"lobsterai:deepseek-v4.1-flash",
		"messages":[{"role":"user","content":"hi"}],
		"tools":[{"type":"function","function":{"name":"f","parameters":{}}}],
		"temperature":0.7,
		"unknown_future_field":{"a":1}
	}`)
	out, err := stripModelPrefix(body, "lobsterai")
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("输出不是合法 JSON: %v", err)
	}
	var model string
	json.Unmarshal(got["model"], &model)
	if model != "deepseek-v4.1-flash" {
		t.Errorf("model=%q want deepseek-v4.1-flash（前缀必须去掉）", model)
	}
	// 关键：tools 与未知字段必须还在。
	if _, ok := got["tools"]; !ok {
		t.Error("tools 字段被弄丢了 —— 工具调用会整个失效")
	}
	if _, ok := got["unknown_future_field"]; !ok {
		t.Error("未知字段被弄丢了 —— 说明不是透传而是重建")
	}
	if _, ok := got["temperature"]; !ok {
		t.Error("temperature 被弄丢了")
	}
}

// TestStripModelPrefixNoPrefix 没有前缀时原样返回（不误伤别的域）。
func TestStripModelPrefixNoPrefix(t *testing.T) {
	body := []byte(`{"model":"deepseek-v4.1-flash","messages":[]}`)
	out, err := stripModelPrefix(body, "lobsterai")
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if string(out) != string(body) {
		t.Errorf("无前缀时不该改动 body\n原: %s\n新: %s", body, out)
	}
}

// TestForceStreamTrue 强制流式。
func TestForceStreamTrue(t *testing.T) {
	out, err := forceStreamTrue([]byte(`{"model":"m","stream":false}`))
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	var probe struct {
		Stream bool `json:"stream"`
	}
	json.Unmarshal(out, &probe)
	if !probe.Stream {
		t.Error("stream 应为 true")
	}
}

// TestParseModelIDs 三种响应形态都要认。
func TestParseModelIDs(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want []string
	}{
		{"OpenAI 标准", `{"data":[{"id":"a"},{"id":"b"}]}`, []string{"a", "b"}},
		{"简化 models", `{"models":["x","y"]}`, []string{"x", "y"}},
		{"裸数组", `["p","q"]`, []string{"p", "q"}},
		{"空 data", `{"data":[]}`, nil},
		{"垃圾", `not json`, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := parseModelIDs([]byte(c.raw))
			if len(got) != len(c.want) {
				t.Fatalf("got %v want %v", got, c.want)
			}
			for i := range c.want {
				if got[i] != c.want[i] {
					t.Errorf("got[%d]=%q want %q", i, got[i], c.want[i])
				}
			}
		})
	}
}

// TestFetchModelsFallsBackToStatic 探测失败必须回静态表，绝不返回空。
//
// 这条钉的是 3.72 学到的教训：空列表 = 整域从模型广场消失，
// 而用户看不出是「上游挂了」还是「这平台没模型」。
func TestFetchModelsFallsBackToStatic(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		w.Write([]byte("boom"))
	}))
	defer srv.Close()

	in := &Instance{
		Name: "t", BaseURL: srv.URL + "/v1/chat/completions",
		ModelsURL:    srv.URL + "/v1/models",
		StaticModels: []string{"fallback-1", "fallback-2"},
	}
	c := &Client{}
	got, err := c.FetchModels(context.Background(), in, Credential{APIKey: "k"}, "")
	if err == nil {
		t.Error("期望返回错误（上游 500）")
	}
	if len(got) != 2 || got[0] != "fallback-1" {
		t.Errorf("探测失败应回静态表，实际 got=%v", got)
	}
}

// TestRefreshSendsExtraFields 续期必须带上配置的额外字段。
//
// 这是 LobsterAI 的坑：refresh 只带 refresh_token 会失败，
// 必须同时带 uuid / firstKeyfrom / latestKeyfrom（登录时生成，续期原样回传）。
func TestRefreshSendsExtraFields(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_token":"new-at","refresh_token":"new-rt","expires_in":3600}`))
	}))
	defer srv.Close()

	in := &Instance{
		Name: "t", BaseURL: srv.URL + "/chat",
		RefreshURL:   srv.URL + "/refresh",
		RefreshExtra: []string{"uuid", "firstKeyfrom", "latestKeyfrom"},
	}
	cred := Credential{
		APIKey: "old-at", RefreshToken: "old-rt",
		Extra: map[string]string{
			"uuid": "u-1", "firstKeyfrom": "k1", "latestKeyfrom": "k2",
		},
	}
	c := &Client{}
	out, err := c.Refresh(context.Background(), in, cred, "")
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	// 三个额外字段必须都发出去
	for _, k := range []string{"uuid", "firstKeyfrom", "latestKeyfrom"} {
		if gotBody[k] == nil {
			t.Errorf("refresh 请求体缺 %q —— 上游会拒（LobsterAI 实测坑）", k)
		}
	}
	if gotBody["refresh_token"] != "old-rt" {
		t.Errorf("refresh_token=%v want old-rt", gotBody["refresh_token"])
	}
	if out.APIKey != "new-at" || out.RefreshToken != "new-rt" {
		t.Errorf("凭据未更新: at=%q rt=%q", out.APIKey, out.RefreshToken)
	}
	if out.ExpiresAt == 0 {
		t.Error("ExpiresAt 未按 expires_in 计算")
	}
}

// TestRefreshNoEndpoint 没配 refresh_url 时如实报错（不能假装成功）。
func TestRefreshNoEndpoint(t *testing.T) {
	c := &Client{}
	_, err := c.Refresh(context.Background(), &Instance{Name: "t"}, Credential{RefreshToken: "r"}, "")
	if err == nil {
		t.Fatal("期望报错")
	}
	if !strings.Contains(err.Error(), "refresh_url") {
		t.Errorf("错误信息应提到 refresh_url，实际: %v", err)
	}
}

// TestCredentialNeedsRefresh 三种边界。
func TestCredentialNeedsRefresh(t *testing.T) {
	// 无 RT：不该说需要刷新（刷不了）
	if (Credential{APIKey: "k"}).NeedsRefresh(3600) {
		t.Error("无 refresh_token 时不应报 needs refresh")
	}
	// 到期时间未知：等上游真 401
	if (Credential{APIKey: "k", RefreshToken: "r"}).NeedsRefresh(3600) {
		t.Error("ExpiresAt=0 时不应报 needs refresh")
	}
	// 已过期：需要
	if !(Credential{APIKey: "k", RefreshToken: "r", ExpiresAt: 1}).NeedsRefresh(3600) {
		t.Error("已过期应报 needs refresh")
	}
}

// TestResolveUATemplate UA 模板替换。
func TestResolveUATemplate(t *testing.T) {
	c := &Client{}
	// 无模板：返回空（交给 Go 默认 UA）
	if ua := c.ResolveUA(context.Background(), &Instance{}, Credential{}); ua != "" {
		t.Errorf("无模板应返回空，实际 %q", ua)
	}
	// 有模板 + 兜底版本
	in := &Instance{UATemplate: "LobsterAI/{version}", FallbackClientVersion: "2026.11.20"}
	if ua := c.ResolveUA(context.Background(), in, Credential{}); ua != "LobsterAI/2026.11.20" {
		t.Errorf("UA=%q want LobsterAI/2026.11.20", ua)
	}
	// 有模板但拿不到版本：返回空，不能发出 "LobsterAI/{version}" 这种半成品
	in2 := &Instance{UATemplate: "LobsterAI/{version}"}
	if ua := c.ResolveUA(context.Background(), in2, Credential{}); ua != "" {
		t.Errorf("拿不到版本号应返回空，实际 %q（半成品 UA 会被上游判为爬虫）", ua)
	}
}

// TestChatStripsPrefixAndSendsAuth 端到端：前缀去掉 + 鉴权头正确 + 透传响应。
func TestChatStripsPrefixAndSendsAuth(t *testing.T) {
	var gotModel, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		var probe struct {
			Model string `json:"model"`
		}
		json.NewDecoder(r.Body).Decode(&probe)
		gotModel = probe.Model
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte("data: {\"ok\":true}\n\n"))
	}))
	defer srv.Close()

	in := &Instance{Name: "lobsterai", BaseURL: srv.URL + "/chat", ForceStream: true}
	c := &Client{}
	res, err := c.Chat(context.Background(), in, Credential{APIKey: "secret"},
		[]byte(`{"model":"lobsterai:deepseek-v4.1-flash","messages":[],"stream":false}`), "", false)
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if res.Status != 200 {
		t.Fatalf("status=%d", res.Status)
	}
	if res.Body != nil {
		res.Body.Close()
	}
	if gotModel != "deepseek-v4.1-flash" {
		t.Errorf("上游收到的 model=%q，前缀没去掉", gotModel)
	}
	if gotAuth != "Bearer secret" {
		t.Errorf("Authorization=%q want Bearer secret", gotAuth)
	}
}
