package server

import (
	"sync"

	"workbuddy2api/internal/qoder"
)

// qoderPrefetchMu防抖锁：多个 /status并发时只让一个 goroutine去拉模型清单。
//
// 用 TryLock而不是 Lock：拿不到锁就直接跳过预热 ——/status不能被这种事阻塞。
var qoderPrefetchMu sync.Mutex

// qoderModelInfos返回缓存的 qoder模型清单（为空时返回 nil）。
//
// ──为什么直接读 qoderModelsCache ────────────────────────────────
//
// 这个缓存本来就有（/v1/models拉清单时填的），只是原来没导出访问函数。
// 额度面板要按 credit_rate区分免费/计费档，读它即可，不重复建一份。
//
// ★为什么不在这里同步拉上游：调用方是 /status的额度计算路径，
// 那是**读快照**的语义 ——让它去打网络会把面板拖死。
// 这份缓存由 modelList()顺路填充（谁用谁拉）。
func qoderModelInfos() []qoder.ModelInfo {
	qoderModelsCache.RLock()
	defer qoderModelsCache.RUnlock()
	// 3.45：缓存按域分开后，这里只需任一份能用的清单 —— 额度面板只用它查
	// 模型的 credit_rate（免费/计费档），两个站的费率字段形状相同。
	for _, e := range qoderModelsCache.byRealm {
		if len(e.ids) > 0 {
			return e.ids
		}
	}
	return nil
}

// qoderModelInfoFrom从模型清单里查某个裸名的元数据。
//
// 额度面板要区分 qoder的「免费档」与「计费档」：上游 /v1/models每个模型
// 带 price_factor（我们叫 CreditRate）。实测 dfmodel与 qfmodel是0
// （免费，限每日次数），smodel高达8（最贵）。
func qoderModelInfoFrom(models []qoder.ModelInfo, bare string) (qoder.ModelInfo, bool) {
	for _, mi := range models {
		if mi.ID == bare {
			return mi, true
		}
	}
	return qoder.ModelInfo{}, false
}
