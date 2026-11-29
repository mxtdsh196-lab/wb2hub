package pool

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"workbuddy2api/internal/auth"
)

// zeroTimeLiteral 是 Go 的 time.Time 零值在 encoding/json 下的**唯一**序列化形态。
// 它不是一个"看起来像时间"的字符串——它是 0001-01-01，一个业务上永不出现的时刻。
// 客户端拿到它只能做两件事之一：① 硬编码字符串比对绕过（AccountsPage.java:557
// 对 degrade_until 就是这么打的补丁）；② 直接显示 → 界面出现「01-01 00:00」
// 这种"最近失败发生在公元 1 年"的鬼话。两条路都是错的，根因在服务端。
const zeroTimeLiteral = "0001-01-01T00:00:00Z"

// jsonKeys 把一段 JSON 对象解出全部顶层键名（只关心"有没有这个键"，不关心值）。
func jsonKeys(t *testing.T, raw []byte) map[string]string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal: %v (raw=%s)", err, raw)
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = string(v)
	}
	return out
}

// TestStatusZeroTimesAreOmitted 零值时间字段必须**完全不出现在 /status 输出里**。
//
// 这是「最近失败恒显示 01-01 00:00」的根因回归锚点。Status 里 7 个 time.Time 字段
// 全都挂了 `json:",omitempty"`，但 Go 的 omitempty 对**结构体**（time.Time 是结构体）
// 不生效——零值照样序列化成 "0001-01-01T00:00:00Z"。于是客户端 Json.str(a,"last_err","")
// 拿到的不是缺省值 ""，而是一个非空的、看起来合法的零值时间戳，isEmpty() 判 false，
// 于是"从没失败过"的账号也在详情里显示一行「最近失败 01-01 00:00」。
//
// 本测试锁定协议层口径：没发生过 = 字段缺席。客户端据此 isEmpty() 判空即可，
// 无需（也不应）硬编码任何时间字符串。
func TestStatusZeroTimesAreOmitted(t *testing.T) {
	raw, err := json.Marshal(Status{UID: "u1"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	keys := jsonKeys(t, raw)

	// 全部挂 omitempty 的时间字段：零值必须缺席。
	for _, k := range []string{
		"until",
		"last_success",
		"last_err",
		"degrade_until",
		"breaker_until",
	} {
		v, present := keys[k]
		if present {
			t.Errorf("零值 Status 不应输出 %q，实际输出 %s", k, v)
		}
	}

	// 兜底：整个 JSON 里不得出现零值时间字面量。即便将来有人给 Status 加了新时间
	// 字段却漏了 omitempty，这条也能抓到（不用逐字段维护白名单）。
	if strings.Contains(string(raw), zeroTimeLiteral) {
		t.Errorf("零值 Status 输出里出现了零值时间字面量 %s：%s", zeroTimeLiteral, raw)
	}
}

// TestRateLimitedModelZeroTimesAreOmitted 台账行同口径：RateLimitedModel 的
// until/reset_at 也是 time.Time + omitempty。6004 条目无 ResetAt（或被截断前的
// 旧数据缺字段）时应缺席，而不是透出一个 0001-01-01 让运维以为"上游说要回到 1 年"。
func TestRateLimitedModelZeroTimesAreOmitted(t *testing.T) {
	raw, err := json.Marshal(RateLimitedModel{Model: "m1", Reason: "6004"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), zeroTimeLiteral) {
		t.Errorf("零值 RateLimitedModel 输出里出现了零值时间字面量：%s", raw)
	}
	keys := jsonKeys(t, raw)
	for _, k := range []string{"until", "reset_at"} {
		if v, present := keys[k]; present {
			t.Errorf("零值 RateLimitedModel 不应输出 %q，实际输出 %s", k, v)
		}
	}
}

// TestStatusNonZeroTimesAreStillEmitted 反向保护：改指针后**有值的必须照旧输出**。
// 没有这条，把字段全改成永不赋值也能让上面两条测试变绿——那是把功能删了不是把 bug 修了。
func TestStatusNonZeroTimesAreStillEmitted(t *testing.T) {
	okAt := time.Date(2026, 9, 24, 17, 2, 6, 0, time.UTC)
	errAt := time.Date(2026, 9, 24, 18, 3, 7, 0, time.UTC)
	degUntil := time.Date(2026, 9, 24, 19, 0, 0, 0, time.UTC)
	brkUntil := time.Date(2026, 9, 24, 20, 0, 0, 0, time.UTC)
	coolUntil := time.Date(2026, 9, 24, 21, 0, 0, 0, time.UTC)

	raw, err := json.Marshal(Status{
		UID:             "u1",
		LastSuccessTime: &okAt,
		LastErrTime:     &errAt,
		DegradeUntil:    &degUntil,
		BreakerUntil:    &brkUntil,
		Until:           &coolUntil,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), zeroTimeLiteral) {
		t.Fatalf("有值 Status 不应出现零值时间字面量：%s", raw)
	}
	keys := jsonKeys(t, raw)
	for k, want := range map[string]time.Time{
		"last_success":  okAt,
		"last_err":      errAt,
		"degrade_until": degUntil,
		"breaker_until": brkUntil,
		"until":         coolUntil,
	} {
		rawV, present := keys[k]
		if !present {
			t.Errorf("非零 %s 必须输出，实际缺席（raw=%s）", k, raw)
			continue
		}
		var got time.Time
		if err := json.Unmarshal([]byte(rawV), &got); err != nil {
			t.Errorf("解析 %s: %v", k, err)
			continue
		}
		if !got.Equal(want) {
			t.Errorf("%s = %s, want %s", k, got, want)
		}
	}
}

// TestListOmitsZeroTimesNeverFails 端到端口径：一个刚 Add 进来、什么都没发生过的
// 账号，经过完整 Pool.List() 走到 JSON，输出里不得带零值时间。
//
// 与上面两条的差别：上面直接构造 Status（锁协议层），这条走真实 Pool（锁组装层）——
// statusOf 里 7 处 `LastErrTime: e.lastErr` 这类赋值若继续用值类型，零值照样落地。
// 两条一起，才能保证"改字段类型"和"改组装点"都不漏。
func TestListOmitsZeroTimesNeverFails(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "fresh", Domain: "www.codebuddy.cn", AccessToken: "at"})

	list := p.List()
	if len(list) != 1 {
		t.Fatalf("List len=%d want 1", len(list))
	}
	raw, err := json.Marshal(list)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), zeroTimeLiteral) {
		t.Errorf("/status 对全新账号输出了零值时间字面量：%s", raw)
	}
}

// TestNearZeroTimesAreDroppedByNormalization 近零值（公元 1 年）到底该在哪一层被挡。
//
// 先厘清两层，别测错对象：
//   - **组装层**（Pool.statusOf）负责把 entry 的值类型时间归一化成 Status 的指针字段。
//     归一化函数是 timePtr，判据是 isUnsetTime。近零值在这一层被挡。
//   - **协议层**（直接 json.Marshal(Status{...})）不做任何校验——Status 就是个数据结构，
//     谁往里塞什么它就输出什么。所以"直接构造带近零值的 Status 再断言不输出"是
//     **错的测法**：那要求 json.Marshal 自己识别业务语义，它不该也没有这个职责。
//
// 本用例因此测两件正确的事：
//
//	① timePtr 的谓词强度：近零值必须归一成 nil（这才是真正承载判据的地方）；
//	② 归一化后的 Status 序列化确实不带近零值（闭环到协议层）。
func TestNearZeroTimesAreDroppedByNormalization(t *testing.T) {
	// 近零值：不是 Go 的零值（IsZero=false），但同样不可能是真实事件。
	near := time.Date(1, 1, 1, 0, 0, 1, 0, time.UTC)
	if near.IsZero() {
		t.Fatal("precondition: 0001-01-01T00:00:01Z 不应被判成 Go 零值，否则本用例没有区分度")
	}

	// ① 归一化层：近零值必须落到 nil。
	if got := timePtr(near); got != nil {
		t.Errorf("timePtr(近零值 0001-01-01T00:00:01Z) = %v，应为 nil —— "+"它会渲染成「01-01 00:00」并让账号卡在永不结束的冷却里", got)
	}
	if got := timePtr(time.Time{}); got != nil {
		t.Errorf("timePtr(Go 零值) = %v，应为 nil", got)
	}
	// 反例：真实时刻必须保留（否则归一化把功能删了）。
	real := time.Date(2026, 9, 24, 17, 2, 6, 0, time.UTC)
	p := timePtr(real)
	if p == nil || !p.Equal(real) {
		t.Errorf("timePtr(真实时刻) = %v，应保留 %v", p, real)
	}

	// ② 闭环：经归一化后的 Status 序列化不得带近零值。
	st := Status{UID: "u1"}
	st.Until = timePtr(near)
	st.LastSuccessTime = timePtr(near)
	st.LastErrTime = timePtr(near)
	st.DegradeUntil = timePtr(near)
	st.BreakerUntil = timePtr(near)
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	keys := jsonKeys(t, raw)
	for _, k := range []string{"until", "last_success", "last_err", "degrade_until", "breaker_until"} {
		if v, present := keys[k]; present {
			t.Errorf("归一化后不应输出 %q，实际输出 %s", k, v)
		}
	}

	// ③ 谓词单测：isUnsetTime 的边界必须清晰（合法历史一律放行）。
	if !isUnsetTime(time.Time{}) {
		t.Error("Go 零值应判为'无记录'")
	}
	if !isUnsetTime(near) {
		t.Error("公元 1 年近零值应判为'无记录'")
	}
	if !isUnsetTime(time.Date(1969, 12, 31, 23, 59, 59, 0, time.UTC)) {
		t.Error("1969-12-31 早于 Unix 纪元，应判为'无记录'")
	}
	if isUnsetTime(time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Error("1970-01-01 是纪元本身，属合法下界，不应判为'无记录'")
	}
	if isUnsetTime(real) {
		t.Error("真实时刻不得被误判为'无记录'（否则功能被删）")
	}
}

// TestStateFileZeroTimesAreOmitted 落盘侧同口径：state.json 是运维直接 cat 的文件，
// 里面塞一堆 "0001-01-01T00:00:00Z" 同样误导（且体积无谓膨胀）。
// stateAccount 里 Until/LastSuccess/LastErr 还是值类型 time.Time——它们同样带着
// 无效的 omitempty。DegradeUntil/BreakerUntil 已是 *time.Time（前人踩过同一个坑，
// 注释就写在 entry.go:385-388，只是没回头修值类型的几个）。
func TestStateFileZeroTimesAreOmitted(t *testing.T) {
	raw, err := json.Marshal(stateAccount{})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), zeroTimeLiteral) {
		t.Errorf("零值 stateAccount 输出里出现了零值时间字面量：%s", raw)
	}
}

// TestStateModelCooldownZeroTimesAreOmitted 模型级冷却落盘同口径。
func TestStateModelCooldownZeroTimesAreOmitted(t *testing.T) {
	raw, err := json.Marshal(stateModelCooldown{Reason: "6004"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), zeroTimeLiteral) {
		t.Errorf("零值 stateModelCooldown 输出里出现了零值时间字面量：%s", raw)
	}
}

// TestFlushedStateFileNeverContainsZeroTimes 落盘**端到端**：真起一个 Pool、真 Flush()
// 到磁盘、真读回文件内容。
//
// 为什么不能只靠上面那几条直接 Marshal(stateAccount{}) 的结构测试：那些锁的是类型定义，
// 锁不住**组装点**——stateOverviewLocked 里 `Until: e.until` 若写成取址（&e.until），
// 类型仍是 *time.Time、结构测试照样绿，但零值又落回 state.json 了（这正是注入验证
// 实测到的漏网：把 timePtr(e.until) 改回 &e.until，全绿）。
//
// state.json 是运维会直接 cat 的文件，里面塞满 "0001-01-01T00:00:00Z" 既误导
// （"这个号要在公元 1 年恢复？"）又无谓膨胀。本用例是那条口径的唯一真实锚点。
func TestFlushedStateFileNeverContainsZeroTimes(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "state.json")

	p := New(fp)
	// 三个"什么都没发生过"的账号 + 一个真实有值的账号（防"连有值的也不写了"）。
	p.Add(&auth.Auth{UID: "fresh1", Domain: "www.codebuddy.cn", AccessToken: "at"})
	p.Add(&auth.Auth{UID: "fresh2", Domain: "www.codebuddy.cn", AccessToken: "at"})
	p.NoteSuccess("fresh2") // 只记成功：last_success 有值、last_err 仍为零
	p.NoteError("fresh2")   // 再记失败：last_err 也有值了
	p.Flush()

	data, err := os.ReadFile(fp)
	if err != nil {
		t.Fatalf("读回 state.json: %v", err)
	}
	if strings.Contains(string(data), zeroTimeLiteral) {
		t.Errorf("落盘的 state.json 里出现了零值时间字面量（没发生过的时刻不该写出）：\n%s", data)
	}
	// 真实发生过的时刻**必须**还在（防"一刀切不写"把状态清干净）。
	if !strings.Contains(string(data), "last_success") {
		t.Errorf("state.json 丢了 last_success —— 有值的时间被误删：\n%s", data)
	}
	if !strings.Contains(string(data), "last_err") {
		t.Errorf("state.json 丢了 last_err —— 有值的时间被误删：\n%s", data)
	}
}

// TestLoadToleratesLegacyZeroTimeStrings 反序列化兼容：旧 state.json（2.17 及以前）
// 里真真切切写着 "0001-01-01T00:00:00Z"，必须能被读进来而不把那个鬼时刻当成真实历史。
//
// 这是**升级路径**的锚点：用户从 2.17 升到 2.18 时，磁盘上的旧文件带着零值。
//
// ⚠️ 为什么用例里同时塞了 "0001-01-01T00:00:00Z" 和 "0001-01-01T00:00:01Z"：
// 前者反序列化后 IsZero() 恰好为 true——也就是说，仅靠"值本身是零值"这一条，
// **不写 IsZero 判定也碰巧能过**（*s.Until 解出来就是零值，赋进 entry 也是零值）。
// 真正能区分"有没有写 IsZero 判定"的是**近零值**：0001-01-01T00:00:01Z 不是零值
// （IsZero=false），却是同一类损坏产物（写入方时间基准错乱/手工改文件少改一位）。
// 只判 `!= nil` 的写法会把它当成"最近失败发生在公元 1 年 00:00:01"恢复进门，
// 界面上就是「最近失败 01-01 00:00」，并让账号卡在一个永远不会到期的冷却里。
//
// 所以本用例的判据是"近零值不许进门"，零值那条只是顺带覆盖。
func TestLoadToleratesLegacyZeroTimeStrings(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "state.json")
	legacy := `{"accounts":{"old":{` +
		`"credits":100,` +
		`"until":"0001-01-01T00:00:00Z",` +
		`"last_success":"0001-01-01T00:00:00Z",` +
		`"last_err":"0001-01-01T00:00:01Z",` + // ← 近零值：唯一能测出 IsZero 判定的样本
		`"cool_kind":0` +
		`}}}`
	if err := os.WriteFile(fp, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	p := New(fp)
	p.Add(&auth.Auth{UID: "old", Domain: "www.codebuddy.cn", AccessToken: "at"})
	st, ok := p.Status("old")
	if !ok {
		t.Fatal("旧账号应能加载")
	}
	if st.Until != nil {
		t.Errorf("旧文件的零值 until 应被当成'无冷却'（nil），got %v", st.Until)
	}
	if st.LastSuccessTime != nil {
		t.Errorf("旧文件的零值 last_success 应被当成'无记录'（nil），got %v", st.LastSuccessTime)
	}
	if st.LastErrTime != nil {
		t.Errorf("旧文件的近零值 last_err 应被当成'无记录'（nil），got %v（这正是「最近失败 01-01 00:00」的来源）", st.LastErrTime)
	}
	if st.Cooling {
		t.Errorf("零值 until 不应被判成冷却中：%+v", st)
	}

	// 还要直查 entry 内部（绕过 Status 的 timePtr 归一化）——否则这条用例只测到了
	// "输出还原得回来"，测不到"加载时有没有把那个鬼时刻收进门"。两者都要对：
	//   · 加载侧判住 → 内存里就是零值 time.Time，比较、冷却判定、落盘全都干净；
	//   · 输出侧再归一化 → 是**第二道**防线（防将来有人在别处重新赋非零）。
	// 只靠输出侧也能让画面正确，但那等于把脏数据一直养在内存里，一旦有人写个
	// 直接读 entry 的新功能（如探活、快照对比）就会重新踩到 0001-01-01。
	// 近零值（0001-01-01T00:00:01Z）的 IsZero=false，是这里唯一能验证加载侧判定的样本：
	// 去掉 `!s.LastErr.IsZero()` 后 entry.lastErr 会变成 2026 之前的 0001-01-01 00:00:01。
	p.mu.RLock()
	e := p.byUID["old"]
	rawUntil, rawLastErr, rawLastOK := e.until, e.lastErr, e.lastSuccess
	p.mu.RUnlock()
	if !rawUntil.IsZero() {
		t.Errorf("加载后 entry.until 应是零值 time.Time（未被鬼时刻污染），got %v", rawUntil)
	}
	if !rawLastErr.IsZero() {
		t.Errorf("加载后 entry.lastErr 应是零值 time.Time（近零值 0001-01-01T00:00:01Z 未挡住），got %v", rawLastErr)
	}
	if !rawLastOK.IsZero() {
		t.Errorf("加载后 entry.lastSuccess 应是零值 time.Time，got %v", rawLastOK)
	}
}

// TestLoadCleansLegacyGhostTimesOnNextFlush 升级路径的**清洗**：旧 state.json 里
// 那堆 "0001-01-01T00:00:00Z" 不只在内存里被当"无记录"，文件本身也该被洗掉。
//
// 为什么必须洗文件（而不是"反正加载时会挡住"）：
//
//	· Flush 是"无变更不写盘"，旧文件不会被自动重写 → 鬼时刻会一直躺在磁盘上；
//	· 用户回退旧版、或用第三方工具读该文件 → 鬼时刻原样复活，等于没修；
//	· 手工排查的人看到 state.json 里一片 0001-01-01 会以为服务坏了。
//
// 清洗的触发点必须收在 load 里且只在**确实存在**鬼时刻时置 dirty——否则每次启动
// 都多写一次盘（无谓 IO，且会打乱"无变更不写盘"这条被别处依赖的性质）。
func TestLoadCleansLegacyGhostTimesOnNextFlush(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "state.json")
	legacy := `{"accounts":{"old":{` +
		`"credits":500,` +
		`"until":"0001-01-01T00:00:00Z",` +
		`"last_success":"0001-01-01T00:00:00Z",` +
		`"last_err":"0001-01-01T00:00:00Z",` +
		`"err_total":3` +
		`}}}`
	if err := os.WriteFile(fp, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	p := New(fp)
	p.Add(&auth.Auth{UID: "old", Domain: "www.codebuddy.cn", AccessToken: "at"})
	p.Flush() // 清洗应在这次落盘里物化

	data, err := os.ReadFile(fp)
	if err != nil {
		t.Fatalf("读回 state.json: %v", err)
	}
	if strings.Contains(string(data), zeroTimeLiteral) {
		t.Errorf("旧文件里的鬼时刻应被清洗掉，实际仍在：\n%s", data)
	}
	// 真实数据必须保住（别把清洗写成"重头再来"）。
	// ⚠️ 落盘是**缩进美化**过的（"credits": 500 带空格），不能用 JSON 紧凑形态的字面量断言。
	// 用解出来的值断言，顺带免疫格式变化。
	var got stateFile
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("清洗后的 state.json 不是合法 JSON: %v\n%s", err, data)
	}
	acc, ok := got.Accounts["old"]
	if !ok {
		t.Fatalf("清洗后 old 账号丢了：\n%s", data)
	}
	if acc.Credits != 500 {
		t.Errorf("清洗丢了 credits：got %d want 500", acc.Credits)
	}
	if acc.ErrTotal != 3 {
		t.Errorf("清洗丢了 err_total：got %d want 3", acc.ErrTotal)
	}
}

// TestLoadOfCleanFileDoesNotDirty 反向保护：**干净**的 state.json 不该被无谓重写。
//
// "无变更不写盘"是别处依赖的性质（Redis 快照择新、写盘风暴规避都靠它）。
// 若把清洗写成"加载后无条件置 dirty"，每次启动都会多写一次盘——本用例挡住这种写法。
func TestLoadOfCleanFileDoesNotDirty(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "state.json")
	clean := `{"accounts":{"a":{"credits":100,"until":"2027-01-01T04:00:00+08:00",` +
		`"last_success":"2026-09-24T17:02:06+08:00","cool_kind":1,"reason":"余额不足"}}}`
	if err := os.WriteFile(fp, []byte(clean), 0o600); err != nil {
		t.Fatal(err)
	}

	p := New(fp)
	if p.dirty.Load() {
		t.Error("干净的 state.json 不该被标脏（会让每次启动都多写一次盘）")
	}

	// 另有独立单测锁 legacyTimeNeedsCleanup 的判定口径：只认精确零值，
	// 近零值（0001-01-01T00:00:01Z）不算——它不是 omitempty 缺陷的产物，
	// 抹平它会掩盖真实故障信号。
	near := time.Date(1, 1, 1, 0, 0, 1, 0, time.UTC)
	if legacyTimeNeedsCleanup(map[string]stateAccount{"x": {LastErr: &near}}) {
		t.Error("近零值不该被 legacyTimeNeedsCleanup 认作鬼时刻（会掩盖真实故障）")
	}
	z := time.Time{}
	if !legacyTimeNeedsCleanup(map[string]stateAccount{"x": {LastErr: &z}}) {
		t.Error("精确零值应被认作鬼时刻（这正是 omitempty 缺陷的产物）")
	}
	if !legacyTimeNeedsCleanup(map[string]stateAccount{"x": {Until: &z}}) {
		t.Error("until 的精确零值也应触发清洗")
	}
	if !legacyTimeNeedsCleanup(map[string]stateAccount{
		"x": {ModelCooldowns: map[string]stateModelCooldown{"m": {Until: &z}}},
	}) {
		t.Error("模型级冷却的零值也应触发清洗")
	}
	if legacyTimeNeedsCleanup(map[string]stateAccount{"x": {Credits: 1}}) {
		t.Error("无时间字段的账号不该触发清洗")
	}
}

// TestLoadKeepsRealLegacyTimes 反向保护：旧文件里**真实**的时间必须照旧恢复
// （别为了挡零值把好数据也一起扔了）。
func TestLoadKeepsRealLegacyTimes(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "state.json")
	legacy := `{"accounts":{"old":{` +
		`"credits":100,` +
		`"until":"2027-01-01T04:00:00+08:00",` +
		`"last_success":"2026-09-24T17:02:06+08:00",` +
		`"last_err":"2026-09-24T18:03:07+08:00",` +
		`"cool_kind":1,"reason":"余额不足"` +
		`}}}`
	if err := os.WriteFile(fp, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	p := New(fp)
	p.Add(&auth.Auth{UID: "old", Domain: "www.codebuddy.cn", AccessToken: "at"})
	st, ok := p.Status("old")
	if !ok {
		t.Fatal("旧账号应能加载")
	}
	if st.Until == nil || st.Until.IsZero() {
		t.Fatalf("旧文件的真实 until 应被恢复，got %v", st.Until)
	}
	if !st.Cooling {
		t.Errorf("未到期的 until 应判成冷却中：%+v", st)
	}
	if st.LastSuccessTime == nil || st.LastSuccessTime.Year() != 2026 {
		t.Errorf("旧文件的真实 last_success 应被恢复，got %v", st.LastSuccessTime)
	}
	if st.LastErrTime == nil || st.LastErrTime.Year() != 2026 {
		t.Errorf("旧文件的真实 last_err 应被恢复，got %v", st.LastErrTime)
	}
}
