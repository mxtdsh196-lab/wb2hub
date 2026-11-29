package upstream

import (
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"workbuddy2api/internal/auth"
)

// TestBillingMeterFallsBackOnServerError 主路径 5xx 时必须换备路径再试一次。
//
// 真机现象：global 账号读余额报
//
//	upstream server (http 500): {"code":10000,"msg":"API request failed with status code: 500"}
//
// 而 /billing/meter/get-user-resource 与 /v2/billing/meter/get-user-resource 是同一族的
// 两条候选路径（global 无 /v2 前缀优先）。原实现**只在 404 时**才换路径：
//
//	if i < len(paths)-1 && ue.Kind == ErrNotFound { continue }
//	return nil, err          // ← 500 在这里直接返回，备用路径根本没试
//
// 于是「主路径 500、备路径其实可用」这种最容易被忽略的情形被静默放弃 —— 用户看到
// 一个不可恢复的 500，而一次重试就能拿到数据。
//
// 不修会怎样：路径迁移期（新老接口行为不一致）global 账号余额永远读不出来，
// 且因为不重试，问题看起来像「上游坏了」而不是「选错路了」。
func TestBillingMeterFallsBackOnServerError(t *testing.T) {
	var noV2Hits, v2Hits int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/billing/meter/"):
			atomic.AddInt64(&noV2Hits, 1)
			// 主路径：模拟真机 500（带业务信封，对齐 code 10000 形态）
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":10000,"msg":"API request failed with status code: 500"}`))
		case strings.HasPrefix(r.URL.Path, "/v2/billing/meter/"):
			atomic.AddInt64(&v2Hits, 1)
			// 备路径：可用，返回合法资源体
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[{"CapacityRemain":123,"CapacityUsed":1,"CapacitySize":124}]}}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := &Client{HTTP: srv.Client(), BillingBaseGlobal: srv.URL, GlobalEnabled: true}
	a := &auth.Auth{UID: "u1", AccessToken: "tok"}
	a.SetRealmForLogin("global")

	remain, err := c.UserResource(a)
	if err != nil {
		t.Fatalf("主路径 500、备路径可用时应当成功（fallback 未生效）：%v", err)
	}
	if remain != 123 {
		t.Errorf("remain = %d, want 123（走到备路径并正确解析）", remain)
	}
	if got := atomic.LoadInt64(&noV2Hits); got != 1 {
		t.Errorf("无 /v2 主路径调用 %d 次, want 1", got)
	}
	if got := atomic.LoadInt64(&v2Hits); got != 1 {
		t.Errorf("/v2 备路径调用 %d 次, want 1（500 后必须换路径重试一次）", got)
	}
	t.Log(">>> 主路径 500 → 自动换 /v2 重试并成功")
}

// TestBillingMeterLogsEveryAttempt 每次路径尝试都必须留痕（可观测性守卫）。
//
// 这条守的是排查能力本身：真机只报「最后一条错误」时，无法区分
//   ① 主路径打错、备路径才对（重试即可好）  ② 两条路都不可用（上游/账号问题）
// 区分这两者决定了下一版是改代码还是改账号 —— 而它们**只能靠中间那次尝试的
// status/kind** 分辨。丢掉它，就只剩下猜（本项目已在 OAuth 回调问题上因此误判两轮）。
func TestBillingMeterLogsEveryAttempt(t *testing.T) {
	var buf strings.Builder
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/billing/meter/") && !strings.HasPrefix(r.URL.Path, "/v2/") {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":10000,"msg":"boom"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[]}}}}`))
	}))
	defer srv.Close()

	c := &Client{HTTP: srv.Client(), BillingBaseGlobal: srv.URL, GlobalEnabled: true}
	a := &auth.Auth{UID: "u1", AccessToken: "tok"}
	a.SetRealmForLogin("global")

	_, _ = c.UserResource(a)

	out := buf.String()
	if !strings.Contains(out, "billing path retry") {
		t.Errorf("缺少「换候选路径」的日志 —— 无法看出主路径失败过（只有最终错误可看）。\n日志内容:\n%s", out)
	}
	if !strings.Contains(out, "status=500") {
		t.Errorf("日志未记录中间尝试的 HTTP status —— 无法区分「选错路」与「上游挂了」。\n日志内容:\n%s", out)
	}
	t.Log(">>> 每次 billing 路径尝试均留痕（含 status/kind）")
}

// TestBillingMeterDoesNotRetryClientErrors 4xx（非 404）不得触发换路径。
//
// 反向守卫：400/401/402 是**业务语义**（参数错、鉴权失效、余额不足），换路径不可能
// 改变结果，重试只是让上游多收一份无效请求、并让日志更难读。
// 只有 404（路径不存在）+ 5xx（主路径不可用）才值得换。
func TestBillingMeterDoesNotRetryClientErrors(t *testing.T) {
	var hits int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&hits, 1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":11101,"msg":"chat params failed"}`))
	}))
	defer srv.Close()

	c := &Client{HTTP: srv.Client(), BillingBaseGlobal: srv.URL, GlobalEnabled: true}
	a := &auth.Auth{UID: "u1", AccessToken: "tok"}
	a.SetRealmForLogin("global")

	if _, err := c.UserResource(a); err == nil {
		t.Fatal("400 应当返回错误")
	}
	if got := atomic.LoadInt64(&hits); got != 1 {
		t.Errorf("400 时共调用 %d 次, want 1（业务错误不该换路径重试）", got)
	}
	t.Log(">>> 400 业务错误不触发换路径（仅 404/5xx 换）")
}
