package prompt

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestDefaultPromptIsNewVersion 锁定"出厂默认提示词"的内容（2.95）。
//
// 为什么值得单独测：defaultprompt.md 是 go:embed 进二进制的，
// 改了文件如果没重新编译，运行时还是旧内容 —— 而且**没有任何报错**。
// 这类"改了没生效"只能靠断言内容本身来抓。
func TestDefaultPromptIsNewVersion(t *testing.T) {
	text, err := Load("custom", "")
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	// 新版的六节标题必须齐（缺一个就说明要么没编译进去，要么文件被改坏）
	for _, want := range []string{
		"你是一名工程助手。目标是把事做完。",
		"## 验证",
		"## 没有不等于没找到",
		"## 单一真源",
		"## 结论",
		"## 闭环",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("默认提示词缺少 %q", want)
		}
	}
	// 旧版独有的小节必须消失（防止有人把旧文件贴回来）
	for _, gone := range []string{"## 核心立场", "## 语言与风格", "## 工程行为", "## 输出格式"} {
		if strings.Contains(text, gone) {
			t.Errorf("默认提示词仍含旧版小节 %q", gone)
		}
	}
}

// TestAppendInjectsDefaultPrompt append 模式必须真的把默认提示词插到 system 里。
//
// 这是端到端契约：配置 mode=append + file 空 → 出站请求必须含新文案。
// 不锚在"Load 返回了什么"，而锚在"最终的 body 长什么样"。
func TestAppendInjectsDefaultPrompt(t *testing.T) {
	sys, err := Load("append", "")
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)

	out := Append(body, sys)

	var doc struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("Append 输出不是合法 JSON: %v\n%s", err, out)
	}
	if len(doc.Messages) == 0 {
		t.Fatal("Append 后没有消息")
	}
	// 找 system 消息，并确认它带的是新文案
	found := false
	for _, m := range doc.Messages {
		if m.Role != "system" {
			continue
		}
		if strings.Contains(m.Content, "目标是把事做完") {
			found = true
		}
		if strings.Contains(m.Content, "## 核心立场") {
			t.Errorf("system 里出现了旧版文案")
		}
	}
	if !found {
		t.Fatalf("append 后没有找到含新文案的 system 消息: %s", out)
	}
	// 用户消息必须原样保留
	if doc.Messages[len(doc.Messages)-1].Content != "hi" {
		t.Errorf("用户消息被改动: %q", doc.Messages[len(doc.Messages)-1].Content)
	}
}

// TestAppendPreservesClientSystem 客户端已有 system 时必须保留（append 语义）。
//
// append 与 custom 的区别就在这：append 是"两者并用"，不是替换。
// 若这里变红，说明有人把 Append 实现成了 Rewrite。
func TestAppendPreservesClientSystem(t *testing.T) {
	sys, err := Load("append", "")
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	const clientSys = "CLIENT-OWN-SYSTEM-MARKER"
	body := []byte(`{"model":"m","messages":[{"role":"system","content":"` + clientSys + `"},{"role":"user","content":"hi"}]}`)

	out := string(Append(body, sys))
	if !strings.Contains(out, clientSys) {
		t.Fatal("客户端 system 被丢掉了 —— append 模式必须保留它")
	}
	if !strings.Contains(out, "目标是把事做完") {
		t.Fatal("网关默认提示词没有插入")
	}
}