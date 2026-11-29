package qoder

import "testing"

// quota_hasquota_test.go 锁定 3.08 修的一处 HasQuota 语义缺陷。
//
// HasQuota 的契约（见 Quota 结构注释）：
//
//	true  = 上游至少给了一个桶的**数值**（可能是 0）
//	false = 上游没给任何桶 → 调用方据此报「上游未返回任何积分额度」
//
// 两者必须能区分：前者是「这号真没额度」，后者是「上游数据缺失」。
// 混淆会让运维把数据缺失当成账号状态。
//
// 原实现在 dedicatedResourcePackages 分支里：
//
//	if m, ok := it.(map[string]any); ok {
//		sumRemain += asFloatV(m["remaining"])
//		got = true            // 只要元素是 map 就置 true
//	}
//
// 于是「数组非空但元素都没有 remaining 字段」也被判成"给了桶"。

func TestParseQuotaDedicatedWithoutNumbersDoesNotSetHasQuota(t *testing.T) {
	// 数组非空，但元素里没有 remaining（只有 name）。
	raw := []byte(`{"dedicatedResourcePackages":[{"name":"pkg-a"},{"name":"pkg-b"}]}`)
	q := parseQuota(raw)

	if q.HasQuota {
		t.Fatal("元素没有 remaining 字段时不该置 HasQuota —— " +
			"这会让调用方漏报「上游未返回任何积分额度」，把数据缺失显示成「0 额度」")
	}
	if len(q.Buckets) != 0 {
		t.Errorf("不该产生桶条目，实际 %v", q.Buckets)
	}
}

func TestParseQuotaDedicatedWithNumberSetsHasQuota(t *testing.T) {
	// 正常情形：有 remaining 数值（哪怕是 0）→ 算"给了桶"。
	raw := []byte(`{"dedicatedResourcePackages":[{"name":"pkg-a","remaining":0}]}`)
	q := parseQuota(raw)

	if !q.HasQuota {
		t.Fatal("元素给了 remaining=0 时 HasQuota 应为 true —— " +
			"「给了 0」与「没给」是两种不同语义，不能让修复把前者也判成 false")
	}
	if got, ok := q.Buckets["dedicatedResourcePackages"]; !ok || got != 0 {
		t.Errorf("桶应记 0，实际 %v (ok=%v)", got, ok)
	}
}

func TestParseQuotaDedicatedMixed(t *testing.T) {
	// 混合：一个没数值、一个有 → 应只算有数值的，且 HasQuota=true。
	raw := []byte(`{"dedicatedResourcePackages":[{"name":"a"},{"name":"b","remaining":50}]}`)
	q := parseQuota(raw)

	if !q.HasQuota {
		t.Fatal("有一个算出数值时 HasQuota 应为 true")
	}
	if q.Remaining != 50 {
		t.Errorf("只应累加有数值的那条，实际 Remaining=%v", q.Remaining)
	}
}

func TestParseQuotaEmptyPackagesArrayNoHasQuota(t *testing.T) {
	// 空数组：没有任何桶 → HasQuota=false。
	raw := []byte(`{"dedicatedResourcePackages":[]}`)
	q := parseQuota(raw)
	if q.HasQuota {
		t.Error("空数组不该置 HasQuota")
	}
}

func TestParseQuotaBucketsSum(t *testing.T) {
	// 常规多桶求和（回归保护：别把 userQuota/addOnQuota 的既有行为改坏）。
	raw := []byte(`{"userQuota":{"total":100,"used":40,"remaining":60},
		"addOnQuota":{"total":2600,"used":0,"remaining":2600}}`)
	q := parseQuota(raw)

	if !q.HasQuota {
		t.Fatal("有桶给数值，HasQuota 应为 true")
	}
	if q.Remaining != 2660 {
		t.Errorf("remaining 应为 60+2600=2660，实际 %v", q.Remaining)
	}
	if q.Total != 2700 {
		t.Errorf("total 应为 100+2600=2700，实际 %v", q.Total)
	}
	if q.Used != 40 {
		t.Errorf("used 应为 40，实际 %v", q.Used)
	}
}

func TestParseQuotaEnvelopeUnwrap(t *testing.T) {
	// 信封形态：body 是 JSON 字符串，要能解开再解析。
	raw := []byte(`{"body":"{\"userQuota\":{\"total\":10,\"used\":3,\"remaining\":7}}"}`)
	q := parseQuota(raw)

	if !q.HasQuota || q.Remaining != 7 {
		t.Errorf("信封应被解开，实际 HasQuota=%v Remaining=%v", q.HasQuota, q.Remaining)
	}
}
