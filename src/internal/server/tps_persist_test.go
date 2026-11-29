package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// findTPS从快照里取某模型的 tokens_per_sec（找不到返回-1）。
func findTPS(model string) float64 {
	for _, p := range MetricsSnapshotOf().Models {
		if p.Model == model {
			return p.TokensPerSec
		}
	}
	return -1
}

// TestTPSShortSampleIgnored3.28：过短的生成样本不得参与吞吐统计。
//
// ──这条测的是实测20603 tok/s那类假读数 ────────────────────────────
//
// tokens_per_sec = compTok / genSecSum。gen =总耗时 - TTFB，流式快返回时
//只剩几十毫秒，而 compTok仍是整包 token →除出天文数字（真实模型20~100）。
//护栏：单次样本短于100ms直接丢弃，不进分母。
func TestTPSShortSampleIgnored(t *testing.T) {
	//20ms里产出5000 token ——不设门槛就是250000 tok/s。
	s := &chatStat{model: "tiny", hasUsage: true, toks:5000, status:200, mode: "stream"}
	recordChatMetric(s,20*time.Millisecond)

	//★断言必须锚在「分母有没有被累加」，不能锚在最终 tok/s：
	//最终值还有一道 >300的范围护栏，它会把假读数归零 ——
	//那样即使100ms门槛失效，测试也会绿（伪通过，实测吃过一次）。
	m := globalMetrics
	m.mu.Lock()
	mm := m.byModel["tiny"]
	m.mu.Unlock()
	if mm == nil {
		t.Fatal("模型没建账本")
	}
	if mm.compTok !=5000 {
		t.Fatalf("分子应记满5000，实际 %d", mm.compTok)
	}
	if mm.genSecSum !=0 {
		t.Fatalf("短样本污染了分母：genSecSum=%.4f（100ms门槛失效）", mm.genSecSum)
	}
}

// TestTPSNormalSampleKept3.28：正常时长的样本必须被采信（防「修过头」）。
//
//反例校验：若100ms门槛误写成100秒，这条会红。
func TestTPSNormalSampleKept(t *testing.T) {
	InitUsagePersistence("")
	ResetMetrics()

	//2秒产出1000 token（总耗时充足）。
	s := &chatStat{model: "ok", hasUsage: true, toks:1000, status:200, mode: "stream"}
	recordChatMetric(s,2*time.Second)

	m := globalMetrics
	m.mu.Lock()
	genSum := m.byModel["ok"].genSecSum
	m.mu.Unlock()
	if genSum <1.9 || genSum >2.1 {
		t.Fatalf("正常样本的分母没累加：genSecSum=%.3f（期望约2.0）", genSum)
	}
}

// TestTPSPersistenceRoundTrip3.28：吞吐分母必须跨重启保留。
//
// ──3.27的真 bug ─────────────────────────────────────────────────
//分子(Completion)持久化了、分母(genSecSum)没有。重启后分子在、分母归零，
//tokens_per_sec恒为0。实测：global:deepseek-v4.1-flash跑了66万token显示0.0。
func TestTPSPersistenceRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "usage.json")

	InitUsagePersistence("")
	ResetMetrics()

	s := &chatStat{model: "m1", hasUsage: true, toks:1000, status:200, mode: "stream"}
	recordChatMetric(s,2*time.Second)

	//走真实的落盘路径：maybeSaveLocked需要 dirty +超过间隔。
	m := globalMetrics
	m.mu.Lock()
	m.path = path //InitUsagePersistence("")后path为空，这里补上才能真正落盘
	m.dirty = true
	m.lastSaveAt = time.Time{}
	m.maybeSaveLocked(time.Now())
	m.mu.Unlock()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("账本没落盘: %v", err)
	}
	var back usagePersist
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	mc := back.Models["m1"]
	if mc == nil {
		t.Fatal("模型没写进账本")
	}
	if mc.GenSecSum <=0 {
		t.Fatalf("GenSecSum没落盘（=%v）——这正是3.27的 bug", mc.GenSecSum)
	}
	if mc.Completion !=1000 {
		t.Fatalf("Completion落盘错: %d", mc.Completion)
	}

	//新实例从同一文件恢复 →分母必须还在。
	ResetMetrics()
	InitUsagePersistence(path)
	m2 := globalMetrics
	m2.mu.Lock()
	gen2 := m2.byModel["m1"]
	m2.mu.Unlock()
	if gen2 == nil {
		t.Fatal("重启后模型账本为空")
	}
	if gen2.genSecSum <=0 {
		t.Fatalf("重启后分母归零（=%v）——tok/s会恒为0", gen2.genSecSum)
	}
	if gen2.compTok !=1000 {
		t.Fatalf("重启后分子错: %d", gen2.compTok)
	}
}