package upstream

import (
	"strings"
	"testing"
)

// realUpstream11133 是线上实测抓到的完整 body（2026-09-30 08:58，global 账号）。
// 用它而不是自己编，是为了让"判定能不能命中真实形态"这件事有据可依。
const realUpstream11133 = `{"code":11133,"msg":"Invalid request parameters",` +
	`"requestId":"d4c174501d18627ed88afee694efbf73",` +
	`"extError":{"code":"model_param_invalid",` +
	`"message":"the request parameters were rejected by the model provider"}}`

// TestClassify11133IsBadParams 是本次事故的**主锚点**。
//
// 事故链：11133 → Classify 落 ErrClient 兜底 → applyErrorPolicy default →
// NoteFailures → 连败满阈降权 → 轮转把池里每个号都喂一遍 → 三个 global 号全灭
// → no_healthy_account 503 → 10 分钟后降权到期"自己好了"。
//
// 判据必须是 ErrBadParams（不罚号）：同一 body 换任何号都会被同一个模型拒，
// 惩罚账号在语义上就是错的。
func TestClassify11133IsBadParams(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"线上原文", realUpstream11133},
		{"仅 code 数字（无 extError）", `{"code":11133,"msg":"Invalid request parameters"}`},
		{"extError.code=model_param_invalid", `{"extError":{"code":"model_param_invalid"}}`},
		{"文案 invalid request parameters", `{"msg":"Invalid request parameters"}`},
		{"文案 rejected by the model provider",
			`{"msg":"the request parameters were rejected by the model provider"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Classify(400, c.body)
			if got != ErrBadParams {
				t.Fatalf("Classify(400, %s) = %s，期望 bad_params —— "+
					"若退化为 client，轮转会把它喂给池里每个号并逐个罚到降权（本次事故）",
					c.name, got)
			}
		})
	}
}

// TestClassify11133DoesNotHijackOtherKinds 反向保护：11133 判定不能把
// 本来就该罚号的形态抢走。它们的状态码/文案都与 11133 无关，
// 但如果有人把 isModelParamInvalid 的 pattern 写宽（比如只匹配 "invalid"），
// 这些用例会变红。
func TestClassify11133DoesNotHijackOtherKinds(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   ErrKind
	}{
		{"429 限流", 429, `{"code":6004,"msg":"rate limit"}`, ErrSoftRate},
		{"402 余额", 402, `{"msg":"insufficient credits"}`, ErrHardCredit},
		{"12153 session 失效", 401,
			`{"code":12153,"msg":"Offline user session not found"}`, ErrSessionDead},
		{"5xx", 500, `{"msg":"internal error"}`, ErrServer},
		{"内容策略", 400, `{"msg":"blocked by security policy"}`, ErrContentBlocked},
		{"11140 账号封禁", 403,
			`{"code":11140,"msg":"request illegal"}`, ErrAccountFault},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Classify(c.status, c.body); got != c.want {
				t.Fatalf("Classify(%d, %s) = %s，期望 %s —— "+
					"11133 判定不得抢走本应罚号的形态", c.status, c.name, got, c.want)
			}
		})
	}
}

// TestReqDigestRecordsShapeNotContent 是日志**隐私边界**的锁：
// 摘要必须记下诊断需要的结构（条数/角色/非文本 part/参数名），
// 且**绝不包含**用户正文与 system 提示词。
//
// 没有这条，将来有人图省事改成 `string(body)` 也不会被发现 ——
// 而反代网关的日志落盘等于把用户对话写进设备。
func TestReqDigestRecordsShapeNotContent(t *testing.T) {
	const secret = "SECRET_USER_TEXT_should_never_appear"
	const sysPrompt = "SECRET_SYSTEM_PROMPT_should_never_appear"

	body := []byte(`{
		"model":"global:deepseek-v4.1-flash",
		"stream":true,
		"messages":[
			{"role":"system","content":"` + sysPrompt + `"},
			{"role":"user","content":"` + secret + `"},
			{"role":"user","content":[{"type":"text","text":"` + secret + `"},
			                          {"type":"image_url","image_url":{"url":"data:image/png;base64,AAA"}}]}
		],
		"tools":[{"type":"function","function":{"name":"t"}}],
		"thinking":{"type":"enabled"},
		"max_tokens":4096,
		"someUnknownField":123
	}`)

	got := reqDigest(body)

	// ① 绝不泄露内容。
	for _, leak := range []string{secret, sysPrompt, "data:image/png", "base64"} {
		if strings.Contains(got, leak) {
			t.Fatalf("摘要泄露了内容 %q：%s", leak, got)
		}
	}
	// ② 必须记下诊断所需的形状。
	for _, want := range []string{
		"model=global:deepseek-v4.1-flash",
		"msgs=3",
		"roles=system,user,user",
		"firstRole=system",
		"nonTextParts=1(image_url×1)",
		"tools=1",
		"thinking=",
		"max_tokens=4096",
		"otherKeys=someUnknownField",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("摘要缺少 %q：%s", want, got)
		}
	}
	// ③ 单行（不换行）—— 保证日志行不被撑爆。
	if strings.Contains(got, "\n") {
		t.Fatalf("摘要含换行：%q", got)
	}
}

// TestReqDigestFlagsEmptyPartType 空 type 的 part 是上游最常见的"参数非法"
// 形态之一；摘要必须把它显式标出来（记成 "?"），否则看不到。
func TestReqDigestFlagsEmptyPartType(t *testing.T) {
	got := reqDigest([]byte(`{"messages":[{"role":"user","content":[{"text":"x"}]}]}`))
	if !strings.Contains(got, "?×1") {
		t.Fatalf("空 type 的 part 未被标注：%s", got)
	}
}

// TestReqDigestNilContentNotFalseAlarm 是 2.25 修掉的**误报**锚点。
//
// 背景：原实现对任何 `content: null` 都打 `[content=nil!]`。但按 OpenAI 规范，
// **带 tool_calls 的 assistant 消息 content 本就该是 null** —— 实测一个正常的
// 工具调用循环（391 条消息）里 74 条是这种，于是日志刷出 74 个感叹号，
// 把真正可疑的信号淹没了（我本人就被它误导过一次，以为客户端在丢 content）。
func TestReqDigestNilContentNotFalseAlarm(t *testing.T) {
	// 一个完全合法的工具调用回环：assistant 带 tool_calls、tool 带 tool_call_id。
	legit := `{"messages":[
		{"role":"system","content":"sys"},
		{"role":"user","content":"do it"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function"}]},
		{"role":"tool","content":null,"tool_call_id":"c1","name":"run"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"c2","type":"function"}]},
		{"role":"tool","content":null,"tool_call_id":"c2","name":"run"}
	]}`
	got := reqDigest([]byte(legit))
	if strings.Contains(got, "nilContentSuspicious") {
		t.Fatalf("合法工具调用环被误报为可疑：%s", got)
	}
	if strings.Contains(got, "nil!") {
		t.Fatalf("仍在打旧标记：%s", got)
	}

	// 反例：user 角色 content=null —— 这才是真可疑（用户消息没内容，上游必拒）。
	suspicious := `{"messages":[{"role":"user","content":null}]}`
	if g2 := reqDigest([]byte(suspicious)); !strings.Contains(g2, "nilContentSuspicious=1") {
		t.Fatalf("user 角色的 null content 应被标为可疑：%s", g2)
	}
}

// TestReqDigestFlagsBigBody 超大请求体要一眼可见。
//
// 实测：1,143,475 字节 / 391 条消息的请求触发了上游 6004 模型级用量限流。
// 单纯 `bytes=1143475` 需要自己数位数才看得出异常，所以显式打 BIG_BODY。
func TestReqDigestFlagsBigBody(t *testing.T) {
	// 造一个超阈值的合法 JSON body。
	pad := strings.Repeat("a", bigBodyThreshold)
	got := reqDigest([]byte(`{"model":"m","messages":[{"role":"user","content":"` + pad + `"}]}`))
	if !strings.Contains(got, "BIG_BODY") {
		// 截断到 120 字符仅用于报错信息；用 min 防短串越界
		// （反向注入时 got 会退化成极短串，早期版本直接 got[:120] 会 panic，
		//   把"断言失败"变成"测试崩溃"——报错反而不清晰）。
		t.Fatalf("超阈值请求体未标 BIG_BODY：%s", clip(got, 120))
	}

	small := reqDigest([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	if strings.Contains(small, "BIG_BODY") {
		t.Fatalf("小请求体不应标 BIG_BODY：%s", small)
	}
}

// clip 截断字符串用于报错信息（长度不足时原样返回，不 panic）。
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// TestReqDigestUnparsable 坏 JSON 本身就是强信号，摘要要给出长度而不是崩。
func TestReqDigestUnparsable(t *testing.T) {
	got := reqDigest([]byte(`{not json`))
	if !strings.HasPrefix(got, "UNPARSABLE") {
		t.Fatalf("坏 JSON 应记 UNPARSABLE：%s", got)
	}
	if got := reqDigest(nil); got != "empty" {
		t.Fatalf("空 body 应记 empty，实际 %s", got)
	}
}