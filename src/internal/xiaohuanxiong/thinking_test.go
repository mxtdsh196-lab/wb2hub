package xiaohuanxiong

// thinking_test.go思考转译的语义钉（3.86）。
//
//这些用例的共同原则：**只在上游声明范围内映射**。
//历史上违反这条的代价是账号被封（200109），所以每条红线都要有测试守着。

import (
 "encoding/json"
 "testing"
)

// deepseek像真目录：可切换、三档、默认关。
var mDeepSeek = Model{
 ID: "sn-deepseek-v4-1-flash-1017", Reasoning: true,
 ThinkingCanDisable: true, ThinkingDefault: "off",
 ThinkingLevels: []string{"level_1", "level_3", "level_5"},
}

// minimax像真目录：不可切换（强制开）。
var mMinimax = Model{
 ID: "sn-minimax-m4", Reasoning: true,
 ThinkingCanDisable: false, ThinkingDefault: "level_1",
 ThinkingLevels: []string{"level_1", "level_2", "level_3", "level_4", "level_5"},
}

func parse(t *testing.T, b []byte) map[string]any {
 t.Helper()
 var m map[string]any
 if err := json.Unmarshal(b, &m); err != nil {
 t.Fatalf("结果不是合法 JSON: %v (%s)", err, b)
 }
 return m
}

// TestApplyThinkingNoIntent客户端未表态 →一字节不改。
func TestApplyThinkingNoIntent(t *testing.T) {
 in := []byte(`{"model":"x","messages":[]}`)
 out := ApplyThinking(in, mDeepSeek)
 if string(out) != string(in) {
 t.Errorf("未表态时不该改写，got %s", out)
 }
}

// TestApplyThinkingEnabledMapsEffort开思考：effort必须映射成**上游声明的档位值**。
func TestApplyThinkingEnabledMapsEffort(t *testing.T) {
 in := []byte(`{"model":"x","messages":[],"thinking":{"type":"enabled"},"reasoning_effort":"high"}`)
 obj := parse(t, ApplyThinking(in, mDeepSeek))
 th, _ := obj["thinking"].(map[string]any)
 if th["type"] != "enabled" {
 t.Errorf("thinking.type=%v want enabled", th["type"])
 }
 lvl, _ := th["level"].(string)
 if lvl != "level_5" {
 t.Errorf("high应映射到最高档 level_5，got %q", lvl)
 }
 //红线：档位值必须来自上游声明
 found := false
 for _, l := range mDeepSeek.ThinkingLevels {
 if l == lvl { found = true }
 }
 if !found {
 t.Errorf("档位 %q不在上游 display_levels里（会触发风控）", lvl)
 }
}

// TestApplyThinkingLowMapsToLowest低档映射到最低声明的档。
func TestApplyThinkingLowMapsToLowest(t *testing.T) {
 in := []byte(`{"model":"x","messages":[],"reasoning_effort":"minimal"}`)
 obj := parse(t, ApplyThinking(in, mDeepSeek))
 th, _ := obj["thinking"].(map[string]any)
 if th["level"] != "level_1" {
 t.Errorf("minimal应映射 level_1，got %v", th["level"])
 }
}

// TestApplyThinkingKeepsDeclaredLevel已经是上游档位值（level_3）→原样保留。
func TestApplyThinkingKeepsDeclaredLevel(t *testing.T) {
 in := []byte(`{"model":"x","messages":[],"reasoning_effort":"level_3"}`)
 obj := parse(t, ApplyThinking(in, mDeepSeek))
 th, _ := obj["thinking"].(map[string]any)
 if th["level"] != "level_3" {
 t.Errorf("level_3应原样保留，got %v", th["level"])
 }
}

// TestApplyThinkingDisabled关思考：删掉 effort。
func TestApplyThinkingDisabled(t *testing.T) {
 in := []byte(`{"model":"x","messages":[],"thinking":{"type":"disabled"},"reasoning_effort":"high"}`)
 obj := parse(t, ApplyThinking(in, mDeepSeek))
 th, _ := obj["thinking"].(map[string]any)
 if th["type"] != "disabled" {
 t.Errorf("type=%v want disabled", th["type"])
 }
 if _, ok := obj["reasoning_effort"]; ok {
 t.Error("disabled时不该保留 reasoning_effort（与 WorkBuddy语义一致）")
 }
}

// TestApplyThinkingSkipsNonToggleable红线：can_disable=false的模型一律不动。
//
//这是那条「发未知字段→200109封号」教训的守卫。
func TestApplyThinkingSkipsNonToggleable(t *testing.T) {
 in := []byte(`{"model":"x","messages":[],"thinking":{"type":"disabled"},"reasoning_effort":"high"}`)
 out := ApplyThinking(in, mMinimax)
 if string(out) != string(in) {
 t.Errorf("can_disable=false的模型不该被改写，got %s", out)
 }
}

// TestApplyThinkingNoLevels不声明档位 →只给 type，不编 level。
func TestApplyThinkingNoLevels(t *testing.T) {
 m := mDeepSeek
 m.ThinkingLevels = nil
 in := []byte(`{"model":"x","messages":[],"reasoning_effort":"high"}`)
 obj := parse(t, ApplyThinking(in, m))
 th, _ := obj["thinking"].(map[string]any)
 if _, ok := th["level"]; ok {
 t.Error("上游没声明档位时不该编一个 level值")
 }
}

// TestApplyThinkingGarbageUntouched非法 body →原样返回，不 panic。
func TestApplyThinkingGarbageUntouched(t *testing.T) {
 in := []byte(`not json`)
 if out := ApplyThinking(in, mDeepSeek); string(out) != string(in) {
 t.Errorf("非法 body应原样返回")
 }
 if out := ApplyThinking(nil, mDeepSeek); out != nil {
 t.Errorf("nil应原样返回")
 }
}
