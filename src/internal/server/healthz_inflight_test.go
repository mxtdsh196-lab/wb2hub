package server

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/upstream"
)

// TestHealthzIncludesInFlight 锁住 /healthz 的 in_flight 字段（2.29）。
//
// 为什么必须有它：App 侧（GatewayService）靠这一个整数决定两件事 ——
//   ① 是否持 PARTIAL_WAKE_LOCK（熄屏能不能跑完请求）
//   ② 探针下一轮的间隔档位（5s 快问 / 15s 慢问，即后台耗电）
// 字段一旦被删或改名，App 恒读到 0 → **唤醒锁永不持有**（熄屏断流复发）
// 且探针永远走慢档。两个都是静默退化：接口不报错、日志不告警、功能看着正常。
//
// 同时锁住"不改判活语义"：healthy=1 时仍是 200（in_flight 只是增量字段）。
func TestHealthzIncludesInFlight(t *testing.T) {
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at", ExpiresAt: 9999999999})
	p.SetMaxInFlight(3)
	p.Acquire("u1") // 占一个在途名额
	defer p.Release("u1")

	if got := p.TotalInFlight(); got != 1 {
		t.Fatalf("前置：TotalInFlight=%d want 1", got)
	}

	h := NewHandler(Config{Pool: p, Upstream: upstream.New()})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))

	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("healthz not json: %v body=%s", err, rec.Body)
	}
	got, ok := resp["in_flight"]
	if !ok {
		t.Fatalf("响应里没有 in_flight 键 —— App 将读不到在途数，唤醒锁永不持有：%v", resp)
	}
	if got != float64(1) {
		t.Errorf("in_flight=%v want 1", got)
	}
	// 增量字段不得改判活语义：有账号可用时仍是 200。
	if rec.Code != 200 {
		t.Errorf("code=%d want 200（in_flight 不应影响判活）", rec.Code)
	}
}

// TestHealthzInFlightZeroWhenIdle 锁住空闲口径：无在途时必须是 0
// （否则 App 会一直持锁，反而变成耗电大户）。
func TestHealthzInFlightZeroWhenIdle(t *testing.T) {
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: upstream.New()})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))

	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("healthz not json: %v", err)
	}
	if got, ok := resp["in_flight"]; !ok || got != float64(0) {
		t.Fatalf("空闲时 in_flight=%v(ok=%v) want 0 —— 恒非 0 会让 App 一直持唤醒锁", got, ok)
	}
}
