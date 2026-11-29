package pool

import (
	"testing"

	"workbuddy2api/internal/auth"
)

// TestRemoveDropsAccount 移除后账号不再出现在池与状态查询中。
func TestRemoveDropsAccount(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1", Nickname: "one"})
	p.Add(&auth.Auth{UID: "u2", Nickname: "two"})

	got := p.Remove("u1")
	if got == nil || got.UID != "u1" {
		t.Fatalf("Remove(u1) = %+v, want uid u1", got)
	}
	if _, ok := p.Status("u1"); ok {
		t.Error("u1 still present after Remove")
	}
	if list := p.List(); len(list) != 1 || list[0].UID != "u2" {
		t.Errorf("List() = %+v, want only u2", list)
	}
}

// TestRemoveReturnsAuth 返回值携带调用方删 auth 文件所需的 FilePath。
func TestRemoveReturnsAuth(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1", FilePath: "/tmp/auths/workbuddy-u1.json"})
	got := p.Remove("u1")
	if got == nil {
		t.Fatal("Remove returned nil for existing account")
	}
	if got.FilePath != "/tmp/auths/workbuddy-u1.json" {
		t.Errorf("FilePath = %q, want the original path", got.FilePath)
	}
}

// TestRemoveUnknownIsNil 移除不存在的 uid 是空操作（不 panic、不报错）。
func TestRemoveUnknownIsNil(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1"})
	if got := p.Remove("nope"); got != nil {
		t.Errorf("Remove(unknown) = %+v, want nil", got)
	}
	if len(p.List()) != 1 {
		t.Error("Remove(unknown) must not disturb existing accounts")
	}
}

// TestRemoveIsIdempotent 连续两次移除：第二次必须返回 nil（而不是重复删除）。
func TestRemoveIsIdempotent(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1"})
	if p.Remove("u1") == nil {
		t.Fatal("first Remove returned nil")
	}
	if p.Remove("u1") != nil {
		t.Error("second Remove must return nil")
	}
}

// TestRemoveMarksDirty 移除必须置 dirty，确保状态落盘（否则账号重启后复活）。
func TestRemoveMarksDirty(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1"})
	// 先落盘把 dirty 清掉，再验证 Remove 单独置位。
	p.saveLocked()
	p.dirty.Store(false)

	p.Remove("u1")
	if !p.dirty.Load() {
		t.Error("Remove must mark pool dirty so the removal is persisted")
	}
}
