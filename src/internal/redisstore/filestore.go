package redisstore

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// fileFlushInterval File store 的落盘节流周期。
//
// 为什么不是"每次 SetBind 立刻写盘"：粘性快路径**每次命中都 touch → SetBind**
// （见 session.Router.touch），即每个请求都会走到这里。逐请求 fsync 在手机端
// 是明显的耗电/写放大，而且绑定粒度本来就是"会话级、容忍秒级抖动"。
// 取整为「内存权威 + 标脏 + 静默期后合并落盘」：连续变更期间不写，停手后写一次。
//
// ★ 2.29 省电改动：本值从「Ticker 周期」改为「静默期」★
//
// 原实现是每 2s 无条件唤醒一次（哪怕没有任何变更），手机端实测这是网关侧最
// 主要的固定唤醒源。现在改为一次性 Timer：SetBind/DelBind 时才上表，表到点
// 落盘。稳态（无新会话）下**零唤醒**。语义仍是"合并写"——连续变更只写一次。
//
// var 而非 const：测试要把它压到毫秒级观察落盘，生产用默认 2s。
var fileFlushInterval = 2 * time.Second

// fileBindRec 一条绑定的落盘形态（uid + 绝对过期时刻）。
//
// Exp 存**绝对时刻**而非 TTL：TTL 是相对量，重启后无法判断"还剩多久"，
// 只能当"刚绑定"从此刻重新计时——那等于每次重启都给所有绑定续命，
// 早已该释放的会话会被无限复活。
type fileBindRec struct {
	UID string `json:"uid"`
	// Exp unix nano 绝对过期时刻；0 = 不过期。
	Exp int64 `json:"exp,omitempty"`
}

// fileData 落盘文件结构。顶层用对象而非裸 map，留出字段演进空间
// （裸 map 再加元信息就得改格式，破坏向后兼容）。
type fileData struct {
	Binds map[string]fileBindRec `json:"binds"`
}

// File 本地文件持久化 Store：把粘性会话绑定落到本地 JSON 文件。
//
// ── 为什么需要它 ──────────────────────────────────────────────
// 手机端 config.json 不含 upstash.url，redisstore.New 走 Noop 分支
// —— 绑定只活在 session.Router 的内存 map 里。Operit 一退、网关进程被杀，
// 全部粘性绑定归零：同一对话下次请求重新分配账号，上游 prompt cache 前缀
// 白攒，用户侧观感就是"一退 Operit 记忆就没了"。
//
// 本实现补上这条本地落盘路径：与 Upstash 同为**镜像层**（内存仍是权威，
// 见 session.Router 的注释），只解决"重启丢粘性"。之所以不复用 state.json：
// 那是 pool 的状态快照（账号冷却/熔断/成本），语义与粘性绑定正交，
// 混写会让两边的原子性与体积互相拖累。
//
// ── 写策略 ────────────────────────────────────────────────────
// 内存为权威 + 标脏 + 后台定周期落盘（fileFlushInterval）。进程被强杀
// （SIGKILL，无 Close 机会）时最多丢一个 flush 周期的变更；优雅停机时
// Close 把最后变更强制落盘（main 在 ctx.Done() 后已调 store.Close）。
//
// ── 读策略 ────────────────────────────────────────────────────
// 仅启动时 LoadBinds 一次；Exp 已过的条目**不返回**，避免重启把早该
// 释放的绑定复活。LoadBinds 返回 map[string]string 是本包既有契约
// （session 层只用 key→uid），过期信息在此内部消化。
//
// ── SaveState/LoadState：有意为 no-op ──────────────────────────
// 池状态**本地已有权威落盘**（pool.stateFp = state.json，原子写）。
// 若这里再镜像一份，pool.RestoreFromSnapshot 的"择新恢复"会拿刚写的
// 本地镜像反复覆盖 state.json，制造"自己盖自己"的回环。故保持 no-op，
// 让文件版只承担粘性绑定这一件事。
type File struct {
	path string

	mu    sync.Mutex
	binds map[string]fileBindRec
	dirty bool
	// stop/done 停机同步：Close 关 stop，在途的落盘定时器看到它即自我放弃并
	// close(done)，Close 等 done 后才做最后强制落盘（保证"最后一笔"不被覆盖写打乱）。
	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
	// armed 「已上表一次延迟落盘」的门闩（2.29 省电改动）。
	//
	// 与 pool.flushArm 同构：Ticker → 一次性 Timer 后必须防重复上表，否则每次
	// SetBind（= 每个请求）都会挂一张表，等于把节流彻底取消。
	// 用 Mutex 而非 atomic.Bool：本结构已有 mu，且上表路径（SetBind/DelBind）
	// 不持锁调用，为省一次 CAS 再引一个 atomic 字段不划算。
	armed bool
}

// NewFile 构建文件 Store 并立即读盘恢复。
//
// path 为空 → 退化为纯内存（不落盘、不报错）：宁可不持久化，也不能因为
// 路径没配就让网关起不来（与 redisstore.New 的降级契约一致）。
// 文件不存在/损坏 → 从空起步 + 警告，绝不因此失败。
func NewFile(path string) *File {
	f := &File{
		path:  path,
		binds: map[string]fileBindRec{},
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	if path != "" {
		raw, err := os.ReadFile(path)
		switch {
		case err == nil:
			var d fileData
			if jErr := json.Unmarshal(raw, &d); jErr != nil {
				log.Printf("[redisstore] 警告: 绑定文件解析失败 (%v)，从空起步", jErr)
			} else if d.Binds != nil {
				f.binds = d.Binds
			}
		case os.IsNotExist(err):
			// 首次启动：正常路径，静默。
		default:
			log.Printf("[redisstore] 警告: 绑定文件读取失败 (%v)，从空起步", err)
		}
	}
	// 2.29 省电改动：不再起常驻 Ticker goroutine（原 go f.loop()），
	// 落盘由 SetBind/DelBind 触发的一次性 Timer 驱动（armFlushLocked）。
	// done 在这里立即关闭，使 Close 的 `<-f.done` 等待语义保持原样（不会阻塞）。
	close(f.done)
	return f
}

// loop 已废弃（2.29 省电改动）：落盘不再靠常驻 Ticker，改由 armFlushLocked 的
// 一次性 Timer 驱动。保留此说明是为了让"loop 去哪了"这个问题有答案 ——
// 原先它每 fileFlushInterval 唤醒一次 CPU，即使没有任何绑定变更。
//
// 停机路径相应简化：不再需要 goroutine 与 done 握手，Close 直接停表 + 补落盘。
// done 仍保留并被立即关闭，使 Close 的既有等待语义（<-f.done）不需要改。

// armFlushLocked 上表一次「静默期后落盘」（幂等，调用方必须持 f.mu）。
//
// 连续 SetBind 期间不重复上表：这就是"合并写"的实现 —— 无论一个静默期内来了
// 多少次变更，只写一次盘。
func (f *File) armFlushLocked() {
	if f.path == "" || f.armed {
		return // 纯内存模式无盘可落；已有在途表则等它触发
	}
	f.armed = true
	interval := fileFlushInterval // 同步读取：测试会改写它
	time.AfterFunc(interval, f.fireFlush)
}

// fireFlush 定时器到点：先释放门闩再落盘（顺序不能反，理由同 pool.flushTimerFire）。
func (f *File) fireFlush() {
	select {
	case <-f.stop:
		return // 已停机：Close 会做最后强制落盘
	default:
	}
	f.mu.Lock()
	f.armed = false
	if f.dirty {
		if err := f.flushLocked(); err != nil {
			log.Printf("[redisstore] debug: 绑定落盘失败: %v", err)
		}
	}
	f.mu.Unlock()
}

// flushLocked 原子落盘（tmp + rename）。调用方必须已持 f.mu。
//
// 顺手清理已过期条目：内存 map 只增不减会随会话数无限膨胀（与 pool
// "map 不无限膨胀"的口径一致）。清理点选在落盘而非每次读写，是为了
// 不把淘汰逻辑塞进快路径。
func (f *File) flushLocked() error {
	if f.path == "" {
		f.dirty = false
		return nil
	}
	now := time.Now().UnixNano()
	for k, v := range f.binds {
		if v.Exp > 0 && now > v.Exp {
			delete(f.binds, k)
		}
	}
	raw, err := json.MarshalIndent(fileData{Binds: f.binds}, "", "  ")
	if err != nil {
		return err
	}
	if dir := filepath.Dir(f.path); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}
	tmp := f.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, f.path); err != nil {
		return err
	}
	f.dirty = false
	return nil
}

// SetBind 记录绑定（内存 + 标脏），落盘由 loop/Close 合并执行。
func (f *File) SetBind(key, uid string, ttl time.Duration) {
	if f == nil || key == "" || uid == "" {
		return
	}
	if ttl <= 0 {
		ttl = keyTTL
	}
	rec := fileBindRec{UID: uid, Exp: time.Now().Add(ttl).UnixNano()}
	f.mu.Lock()
	f.binds[key] = rec
	f.dirty = true
	f.armFlushLocked() // ★ 2.29：置脏必须顺带上表，否则这笔变更永不落盘
	f.mu.Unlock()
}

// DelBind 删除绑定（内存 + 标脏）。
func (f *File) DelBind(key string) {
	if f == nil || key == "" {
		return
	}
	f.mu.Lock()
	if _, ok := f.binds[key]; ok {
		delete(f.binds, key)
		f.dirty = true
		f.armFlushLocked() // ★ 2.29：解绑同样要上表（否则重启后已删绑定复活）
	}
	f.mu.Unlock()
}

// LoadBinds 返回未过期的绑定快照（key→uid，key 不含前缀）。
// 仅启动时调用（与 Upstash 同口径）。
func (f *File) LoadBinds() map[string]string {
	if f == nil {
		return nil
	}
	now := time.Now().UnixNano()
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]string, len(f.binds))
	for k, v := range f.binds {
		if v.Exp > 0 && now > v.Exp {
			continue // 过期不复活
		}
		out[k] = v.UID
	}
	return out
}

// SaveState 与 LoadState 有意为 no-op：池状态本地已有权威落盘（见类型注释）。
func (f *File) SaveState([]byte)            {}
func (f *File) LoadState() ([]byte, bool)   { return nil, false }

// Close 停后台落盘并把最后变更强制写出；幂等。
//
// 语义对齐 Upstash.Close：停机时"最后一笔镜像必须写完"。区别是文件版
// 没有在途 goroutine 需要排空（落盘是同步的），只需停 ticker + 补一次 flush。
func (f *File) Close() error {
	if f == nil {
		return nil
	}
	f.closeOnce.Do(func() { close(f.stop) })
	<-f.done
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.dirty {
		return nil
	}
	return f.flushLocked()
}
