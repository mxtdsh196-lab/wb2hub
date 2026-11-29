package auth

// realm_minimax_test.go MiniMax凭据段与 realm判定。
//
//锚点（都是「静默失效」类的坑，不测就会重复踩）：
// -有 minimax段时 Realm()必须判 minimax（否则被降级成 cn，签名凭据被当
// WorkBuddy token用、面板 MiniMax筛选里看不到这个号）；
// - **落盘 realm被污染成 cn时也必须判 minimax**（3.41真实事故，见下）；
// - SaveAtomic必须把 minimax段写回磁盘（否则重启后段丢失 →账号变空壳）；
// -只有 access没有 refresh的段不算可用凭证（12小时后必然失效且无法自愈）。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

const minimaxSegFixture = `{"access_token":"mmoat_x","refresh_token":"mmort_y","expires_at":1795700000,"uuid":"u-1","device_id":"930105254634682036","real_user_id":"545759451355983881","agent_id":"431806895542773","realm":"cn","nickname":"MiniMax747927"}`

// TestRealmMinimaxFromSegment段存在 + realm缺省 →判 minimax。
func TestRealmMinimaxFromSegment(t *testing.T) {
	raw := []byte(`{"auth":{"accessToken":""},"account":{"uid":"mm-1"},"minimax":` + minimaxSegFixture + `}`)
	a, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := a.Realm(); got != "minimax" {
		t.Fatalf("Realm()=%q want minimax（否则签名凭据会被当 WorkBuddy token用）", got)
	}
	if len(a.MinimaxRaw()) == 0 {
		t.Fatal("MinimaxRaw()为空：段在 Parse中被丢掉了")
	}
}

// TestRealmMinimaxExplicit显式 realm=minimax时，即便 domain是 CN后缀也判 minimax。
func TestRealmMinimaxExplicit(t *testing.T) {
	raw := []byte(`{"auth":{"realm":"minimax","domain":"agent.minimax.cn"},"account":{"uid":"mm-2"},"minimax":` + minimaxSegFixture + `}`)
	a, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := a.Realm(); got != "minimax" {
		t.Fatalf("Realm()=%q want minimax（不能被 .cn后缀判成 cn）", got)
	}
	//逃生门（globalEnabled=false）不应影响 minimax判定。
	SetGlobalEnabled(false)
	defer SetGlobalEnabled(true)
	if got := a.Realm(); got != "minimax" {
		t.Fatalf("关闭 global后 Realm()=%q want minimax（逃生门只管国际版）", got)
	}
}

// TestRealmMinimaxWinsOverPollutedCN落盘 realm=cn + minimax段 →必须判 minimax。
//
// ★3.41真实事故：SetRealmForLogin漏收 minimax → realm落盘为空 →
// BackfillRealm按 domain=agent.minimax.cn推断成 cn并持久化。此后 realm非空，
// 旧实现里「段非空 + realm为空」的兜底分支永远进不去，整个域被静默降级成 cn：
// 面板 MiniMax筛选看不到这个号（用户报「签到完成号直接消失了」），而主签到还会把
// 它的 token打向 WorkBuddy上游（必然401）。
//
// 凭据段是硬证据（没有它根本发不出本域请求），必须压过 realm字符串。
func TestRealmMinimaxWinsOverPollutedCN(t *testing.T) {
	raw := []byte(`{"auth":{"realm":"cn","domain":"agent.minimax.cn"},"account":{"uid":"mm-9"},"minimax":` + minimaxSegFixture + `}`)
	a, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := a.Realm(); got != "minimax" {
		t.Fatalf("realm被污染成 cn时 Realm()=%q want minimax（否则面板上这个号会消失）", got)
	}
}

// TestBackfillRealmSkipsMinimax realm为空 + minimax段 →不能被推断成 cn。
func TestBackfillRealmSkipsMinimax(t *testing.T) {
	raw := []byte(`{"auth":{"domain":"agent.minimax.cn"},"account":{"uid":"mm-10"},"minimax":` + minimaxSegFixture + `}`)
	a, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if changed, r := a.BackfillRealm(); changed {
		t.Fatalf("带 minimax段时不该 backfill，却写成了 %q", r)
	}
	if got := a.RealmStored(); got != "" {
		t.Fatalf("realm应保持为空（身份由段判定），实际 %q", got)
	}
}

// TestSetRealmForLoginAcceptsMinimax白名单必须收 minimax（否则静默忽略 →被推断成 cn）。
func TestSetRealmForLoginAcceptsMinimax(t *testing.T) {
	a := &Auth{UID: "mm-11"}
	a.SetRealmForLogin("minimax")
	if got := a.RealmStored(); got != "minimax" {
		t.Fatalf("SetRealmForLogin(minimax)被忽略，RealmStored()=%q", got)
	}
}

// TestRepairMinimaxRealm存量污染可自愈，且幂等。
func TestRepairMinimaxRealm(t *testing.T) {
	a := &Auth{UID: "mm-12", realm: "cn"}
	a.SetMinimaxRaw([]byte(minimaxSegFixture))
	if !a.RepairMinimaxRealm() {
		t.Fatal("有 minimax段却被判成 cn，应当修复")
	}
	if got := a.RealmStored(); got != "minimax" {
		t.Fatalf("修复后 realm=%q want minimax", got)
	}
	if a.RepairMinimaxRealm() {
		t.Fatal("已修复时不应再次报告修复（幂等）")
	}
}

// TestSaveAtomicKeepsMinimaxSegment落盘往返：段必须写回并能再读出来。
func TestSaveAtomicKeepsMinimaxSegment(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "workbuddy-mm-3.json")
	a := &Auth{UID: "mm-3", FilePath: path}
	a.SetRealmForLogin("minimax")
	a.SetMinimaxRaw([]byte(minimaxSegFixture))
	if err := a.SaveAtomic(); err != nil {
		t.Fatalf("SaveAtomic（顶层 accessToken为空，靠 minimax段豁免）：%v", err)
	}
	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读回：%v", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(onDisk, &doc); err != nil {
		t.Fatalf("落盘内容非 JSON：%v", err)
	}
	if _, ok := doc["minimax"]; !ok {
		t.Fatalf("落盘缺 minimax键：\n%s", string(onDisk))
	}
	back, err := Parse(onDisk)
	if err != nil {
		t.Fatalf("重新 Parse：%v", err)
	}
	if back.Realm() != "minimax" || len(back.MinimaxRaw()) == 0 {
		t.Fatalf("往返后 realm=%q段长=%d，凭据段在落盘/读取中丢了", back.Realm(), len(back.MinimaxRaw()))
	}
}

// TestMinimaxSegmentNeedsRefreshToken只有 access的段不算可用凭证 → Parse拒收。
func TestMinimaxSegmentNeedsRefreshToken(t *testing.T) {
	raw := []byte(`{"auth":{},"account":{"uid":"mm-4"},"minimax":{"access_token":"mmoat_x"}}`)
	if _, err := Parse(raw); err == nil {
		t.Fatal("缺 refresh_token的 minimax段应被拒收（无刷新材料，12h后必然失效）")
	}
}
