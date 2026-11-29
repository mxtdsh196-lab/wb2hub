package pool

import (
	"testing"
	"time"

	"workbuddy2api/internal/auth"
)

// 本文件锁定 3.05 的三处「判死后能否回来」的语义。
//
// 背景：3.05 之前 disabled 是一个**不可逆**的终态 ——
//   - keepalive/checkin 第一行就 `if st.Disabled { continue }`，永不复查
//   - upsertLocked 换凭证时只写 e.a，disabled 原样保留（重登无效）
//   - 唯一出口 ReviveDisabled 只被面板手动 revive 端点调用
//
// 于是「连续 3 次 12153」这个可能被临时故障喂满的判定，变成了永久死刑。
// 而 state.go:25 的注释还声称「12153 会被临时性触发…一次失败就永久杀号会
// 误杀健康账号（P0-1：13 个 disabled 号全部 refresh 成功）」—— 说明历史上
// 真有一批被误判的号因这处死结再也回不来。

// TestUpsertRevivesDisabledOnNewCredential 换上新凭证必须解除系统自动禁用。
//
// 这是「重新登录」能生效的前提。若 upsertLocked 只写 e.a 而不清 disabled，
// 用户重登后账号仍然不参与选号、面板仍显示 session dead。
func TestUpsertRevivesDisabledOnNewCredential(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "old", RefreshToken: "rt1"})

	// 判死（模拟连续 12153 达阈）。
	p.Disable("u1", sessionDeadReason)
	st, ok := p.Status("u1")
	if !ok || !st.Disabled {
		t.Fatalf("前置条件失败：账号应已 disabled，实际 %+v", st)
	}

	// 重新登录：同一 UID 换一份新凭证。
	p.Add(&auth.Auth{UID: "u1", AccessToken: "new", RefreshToken: "rt2"})

	st, _ = p.Status("u1")
	if st.Disabled {
		t.Error("换上新凭证后仍 disabled —— 重登这条路是断的（3.05 的修复点）")
	}
	if st.DisabledReason != "" {
		t.Errorf("复活后禁用原因应清空，实际 %q", st.DisabledReason)
	}
	if st.DisabledAt != nil {
		t.Errorf("复活后判死时刻应清空，实际 %v", st.DisabledAt)
	}
	// 凭证本身必须被换掉（不能只清 disabled 不换 token）。
	if a := p.AuthByUID("u1"); a == nil || a.AccessToken != "new" {
		t.Errorf("凭证未更新，实际 %+v", a)
	}
}

// TestUpsertReviveKeepsManualDisabled 自动复活**不得**推翻人工停用。
//
// 边界与 ReviveDisabled 相同：系统判定可以自动解，运维意图不能。
func TestUpsertReviveKeepsManualDisabled(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "old", RefreshToken: "rt1"})
	p.Disable("u1", sessionDeadReason)
	p.SetManualDisabled("u1", true, "panel")

	p.Add(&auth.Auth{UID: "u1", AccessToken: "new", RefreshToken: "rt2"})

	st, _ := p.Status("u1")
	if st.Disabled {
		t.Error("自动禁用应被清除")
	}
	if !st.ManualDisabled {
		t.Error("人工停用被自动复活推翻了 —— 越界（换凭证不等于撤销运维决定）")
	}
}

// TestStatusExposesDisabledAt 判死时刻必须能被运维看到。
//
// 没有它，排查「昨天还好好的怎么今天就死了」只能靠 last_success/last_err
// 反推，而两者可能远早于判死时刻（实测 139：last_success=10-22、
// last_err=10-16，判死时刻无从得知）。
func TestStatusExposesDisabledAt(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt"})

	st, _ := p.Status("u1")
	if st.DisabledAt != nil {
		t.Errorf("未判死时不该有 disabled_at，实际 %v", st.DisabledAt)
	}

	before := time.Now()
	p.Disable("u1", sessionDeadReason)
	after := time.Now()

	st, _ = p.Status("u1")
	if st.DisabledAt == nil {
		t.Fatal("判死后 disabled_at 必须透出（否则查不出何时死的）")
	}
	if st.DisabledAt.Before(before.Add(-time.Second)) || st.DisabledAt.After(after.Add(time.Second)) {
		t.Errorf("disabled_at=%v 不在本次判死的时间窗 [%v, %v] 内", st.DisabledAt, before, after)
	}
}

// TestDisabledAtNotOverwrittenByRepeatedDisable 重复判死不得刷新首次判死时刻。
//
// 否则「第一次死」这个真正有价值的起点会被后来的重复调用抹掉，
// 排查时看到的时间永远是"最近一次"，失去意义。
func TestDisabledAtNotOverwrittenByRepeatedDisable(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt"})
	p.Disable("u1", sessionDeadReason)

	st1, _ := p.Status("u1")
	if st1.DisabledAt == nil {
		t.Fatal("前置条件失败：应有 disabled_at")
	}
	first := *st1.DisabledAt

	time.Sleep(5 * time.Millisecond)
	p.Disable("u1", "another reason") // 重复判死

	st2, _ := p.Status("u1")
	if st2.DisabledAt == nil || !st2.DisabledAt.Equal(first) {
		t.Errorf("重复判死改写了首次判死时刻：%v → %v", first, st2.DisabledAt)
	}
}

// TestReviveClearsDisabledAt 手动复活同样要清判死时刻。
//
// 留着旧时间会让下次判死时无法区分「第一次」与「复发」。
func TestReviveClearsDisabledAt(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt"})
	p.Disable("u1", sessionDeadReason)

	if st, _ := p.Status("u1"); st.DisabledAt == nil {
		t.Fatal("前置条件失败：应有 disabled_at")
	}
	if !p.ReviveDisabled("u1") {
		t.Fatal("ReviveDisabled 应返回 true")
	}
	st, _ := p.Status("u1")
	if st.DisabledAt != nil {
		t.Errorf("复活后 disabled_at 应清空，实际 %v", st.DisabledAt)
	}
}

// TestDisabledAtPersistsAcrossReload 判死时刻必须跨重启保留。
//
// 判死是**历史事实**，不因重启丢失；否则每次重启都查不出这个号是哪天坏的。
func TestDisabledAtPersistsAcrossReload(t *testing.T) {
	dir := t.TempDir()
	fp := dir + "/state.json"
	p := New(fp)
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt"})
	p.Disable("u1", sessionDeadReason)

	st, _ := p.Status("u1")
	if st.DisabledAt == nil {
		t.Fatal("前置条件失败：应有 disabled_at")
	}
	want := st.DisabledAt.Truncate(time.Second)
	p.Flush()

	p2 := New(fp)
	p2.Add(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt"})

	st2, ok := p2.Status("u1")
	if !ok {
		t.Fatal("重启后账号丢失")
	}
	if !st2.Disabled {
		t.Error("disabled 应跨重启保留")
	}
	if st2.DisabledAt == nil {
		t.Fatal("disabled_at 未持久化 —— 重启后查不出何时判死")
	}
	if !st2.DisabledAt.Truncate(time.Second).Equal(want) {
		t.Errorf("disabled_at 持久化失真：%v → %v", want, st2.DisabledAt)
	}
}
// TestSameCredentialReloadKeepsDisabled 同一凭证重新加载（启动扫目录）不得复活。
//
// ★ 这是一条**回归测试**：3.05 第一版把复活写成了「只要有 auth 进来就清
// disabled」，于是 SyncToDir（启动扫 auths 目录）每次都把全部 disabled 账号
// 复活一遍 —— 判死逻辑彻底失效（TestDisabledAtPersistsAcrossReload 当场失败）。
//
// 判据必须是「凭证指纹变了」而不是「有 auth 进来」。
func TestSameCredentialReloadKeepsDisabled(t *testing.T) {
dir := t.TempDir()
fp := dir + "/state.json"
cred := &auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt"}

p := New(fp)
p.Add(cred)
p.Disable("u1", sessionDeadReason)
p.Flush()

// 重启：load 恢复 disabled，随后 SyncToDir 用**同一份**凭证重新加载。
p2 := New(fp)
p2.SyncToDir([]*auth.Auth{{UID: "u1", AccessToken: "at", RefreshToken: "rt"}})

st, ok := p2.Status("u1")
if !ok {
t.Fatal("账号丢失")
}
if !st.Disabled {
t.Error("同一凭证重新加载却复活了 —— 每次启动都会清掉全部 disabled（判死失效）")
}
if st.DisabledAt == nil {
t.Error("判死时刻不该因重新加载而丢失")
}
}
