package minimax

// query_test.go query参数集的形态测试。
//
//锚点：**聊天与签到的参数集不同**，且签到的「签名串」与「请求串」不同。
//这三条一旦被"顺手统一"，症状是空 body401——与 token失效无法区分，
//所以必须由测试钉住。

import (
	"strings"
	"testing"
)

// TestChatQueryShape聊天参数：21项、含 region=cn、browser_language=zh-CN、无 op_ticket。
func TestChatQueryShape(t *testing.T) {
	o := QueryOpts{UUID: "u-1", DeviceID: "930105254634682036", UserID: "545759451355983881"}
	signQ, realQ := o.SignAndRealQuery(1700000000123)
	if signQ != realQ {
		t.Fatalf("聊天签名串与请求串应相同\n sign=%s\n real=%s", signQ, realQ)
	}
	n := strings.Count(signQ, "&") + 1
	if n != 21 {
		t.Fatalf("聊天参数应为21项，实际%d项：%s", n, signQ)
	}
	for _, want := range []string{"browser_language=zh-CN", "client=web", "region=cn", "unix=1700000000123"} {
		if !strings.Contains(signQ, want) {
			t.Fatalf("聊天参数缺 %q：%s", want, signQ)
		}
	}
	if strings.Contains(signQ, "op_ticket") {
		t.Fatalf("聊天参数不该含 op_ticket：%s", signQ)
	}
}

// TestSigninQueryShape签到参数：签名21项/请求20项、无 region、en-US、签名串含 op_ticket。
//
// ★2026-11-25实测（Go包直打上游）：签到 status与 claim在**不带 token参数**的
// 21项形态下都返回200（claim_result=2幂等），带 token也是200。所以这里钉
// 21/20——URL里不放 access_token，少一处泄漏面。
func TestSigninQueryShape(t *testing.T) {
	o := QueryOpts{UUID: "u-1", DeviceID: "930105254634682036", UserID: "545759451355983881", Signin: true}
	signQ, realQ := o.SignAndRealQuery(1700000000123)
	signN := strings.Count(signQ, "&") + 1
	realN := strings.Count(realQ, "&") + 1
	if signN != 21 || realN != 20 {
		t.Fatalf("签到应签名21项/请求20项，实际 sign=%d real=%d\n sign=%s\n real=%s", signN, realN, signQ, realQ)
	}
	if strings.Contains(signQ, "token=") {
		t.Fatalf("签到 query不该带 access_token：%s", signQ)
	}
	if !strings.Contains(signQ, "op_ticket=undefined") {
		t.Fatalf("签到签名串必须含 op_ticket=undefined：%s", signQ)
	}
	if strings.Contains(realQ, "op_ticket") {
		t.Fatalf("签到请求串不能含 op_ticket（axios会丢undefined）：%s", realQ)
	}
	if strings.Contains(signQ, "region=") {
		t.Fatalf("签到参数不该含 region：%s", signQ)
	}
	if !strings.Contains(signQ, "browser_language=en-US") {
		t.Fatalf("签到 browser_language应为 en-US：%s", signQ)
	}
}

// TestQueryOrderIsFixed参数顺序固定，且 user_id / op_ticket的相对位置正确。
//
// 顺序进 yy摘要，重排即失效。这里只钉两条最容易错的相邻关系。
func TestQueryOrderIsFixed(t *testing.T) {
	o := QueryOpts{UUID: "u", DeviceID: "1", UserID: "2", Signin: true}
	signQ, _ := o.SignAndRealQuery(1)
	iUser := strings.Index(signQ, "user_id=2")
	iTicket := strings.Index(signQ, "op_ticket=undefined")
	iWidth := strings.Index(signQ, "screen_width=")
	if iUser < 0 || iTicket < 0 || iWidth < 0 {
		t.Fatalf("签到参数缺关键项：%s", signQ)
	}
	if !(iUser < iTicket && iTicket < iWidth) {
		t.Fatalf("顺序应为 user_id < op_ticket < screen_width，实际 %d/%d/%d：%s", iUser, iTicket, iWidth, signQ)
	}
	//聊天没有 op_ticket，user_id后直接是 screen_width
	chat := QueryOpts{UUID: "u", DeviceID: "1", UserID: "2"}
	chatQ, _ := chat.SignAndRealQuery(1)
	if strings.Index(chatQ, "user_id=2") > strings.Index(chatQ, "screen_width=") {
		t.Fatalf("聊天 user_id应在 screen_width前：%s", chatQ)
	}
}

// TestTokenParamOmittedWhenEmpty Token为空时 query里不出现 token参数。
//
// 我们用 Bearer认证，URL不带 token（少一处泄漏面）。若这里出现
// token=（空值），签名会与服务端解出的不一致。
func TestTokenParamOmittedWhenEmpty(t *testing.T) {
	o := QueryOpts{UUID: "u", DeviceID: "1", UserID: "2"}
	signQ, _ := o.SignAndRealQuery(1)
	if strings.Contains(signQ, "token=") {
		t.Fatalf("Token为空时不该出现 token参数：%s", signQ)
	}
	o.Token = "mmoat_x"
	signQ, _ = o.SignAndRealQuery(1)
	if !strings.Contains(signQ, "token=mmoat_x") {
		t.Fatalf("设置Token后应出现 token参数：%s", signQ)
	}
}
