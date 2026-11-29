package server

import (
	"sync"
	"testing"
	"time"

	"workbuddy2api/internal/qoder"
)

// TestQoderRefreshSharedRejectsNoRT没有 refresh token时必须当场拒绝，
//而不是拿空 RT去打一个必然失败的上游请求。
//
//为什么重要：ParseCredential只校验 AccessToken，不校验 RefreshToken，
//所以「AT有效、RT丢失」的账号会被判为凭据正常一路走到这里。
//这种账号属于「永久无法自动续期，只能重登」，必须能明确识别出来。
func TestQoderRefreshSharedRejectsNoRT(t *testing.T) {
	_, ok, err := qoderRefreshShared(nil, nil, qoder.Credential{})
	if ok {
		t.Fatal("nil账号不应返回 ok")
	}
	if err == nil {
		t.Fatal("nil账号应返回错误")
	}
}

// TestQoderRefreshLockIsPerUID同一 uid必须拿到同一把锁，不同 uid必须不同。
//
//这是「自动续期能不能成立」的地基：qoder的 refresh token一次性轮换，
//三条路径（对话 /面板签到 /自动签到）若各拿一把锁，就等于没有互斥，
//并发时必有一方白换，并把账号推向 AT过期 + RT已废。
func TestQoderRefreshLockIsPerUID(t *testing.T) {
	a1 := qoderLockFor("uid-a")
	a2 := qoderLockFor("uid-a")
	b1 := qoderLockFor("uid-b")
	if a1 != a2 {
		t.Fatal("同一 uid必须复用同一把锁，否则单飞失效")
	}
	if a1 == b1 {
		t.Fatal("不同 uid不应共用锁（会互相拖慢）")
	}
}

// TestQoderRefreshLockSerializes并发进入时锁必须真的互斥。
//
//用「同时进入临界区的 goroutine数」作判据，而不是看返回值 ——
//后者在锁失灵时也可能碰巧正确，测不出问题。
func TestQoderRefreshLockSerializes(t *testing.T) {
	const n =8
	var inCritical, maxIn int
	var mu sync.Mutex
	var wg sync.WaitGroup
	uid := "uid-serialize-test"

wg.Add(n)
 for i :=0; i < n; i++ {
 go func() {
 defer wg.Done()
 lock := qoderLockFor(uid)
 lock.Lock()
 defer lock.Unlock()

 mu.Lock()
 inCritical++
 if inCritical > maxIn {
 maxIn = inCritical
 }
 mu.Unlock()

 // ★必须在这里停一下。
 //
 //第一版没有这行，反向注入「每次新建锁」时测试仍然绿 ——因为临界区
 //只有两次 map操作，8个 goroutine抢锁的窗口太短，即使锁失效也
 //来不及重叠。加1ms让「锁失灵」变成一个稳定可观测的事件。
 time.Sleep(time.Millisecond)

 mu.Lock()
 inCritical--
 mu.Unlock()
 }()
 }
 wg.Wait()

	if maxIn !=1 {
		t.Fatalf("临界区同时进入 %d个 goroutine，锁没生效（必须为1）", maxIn)
	}
}