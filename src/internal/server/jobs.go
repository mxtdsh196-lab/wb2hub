// jobs.go 运维任务的结果注册表（手机面板「一键运维」的数据源）。
//
// 手机面板与 Web 面板的差异：手机端点击任务按钮后就必须能走开（切后台/锁屏），
// 回来还要看到结果。因此任务必须是**异步**的——端点立即返回 job_id，面板轮询
// GET /admin/jobs/{id} 取结果，而不是让 HTTP 请求挂到任务结束（签到遍历全部账号
// 可能要几分钟，移动网络下必然超时）。
//
// 与 p1 面板的差异：p1 把结果写进日志环形缓冲让前端自己捞；本实现额外维护一个
// 有界的结果注册表，让面板拿到**结构化**结果（每条含账号标签/状态/文案），
// 不必解析日志文本。
package server

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// jobState 任务生命周期。
const (
	jobRunning = "running"
	jobDone    = "done"
	jobBusy    = "busy" // 同类任务已在跑（Scheduler 的 ErrBusy）
	jobFailed  = "failed"
)

// jobResultRow 单账号/单步的结果行（面板渲染为彩色状态 chip）。
type jobResultRow struct {
	UID     string `json:"uid,omitempty"`
	Label   string `json:"label,omitempty"` // 昵称(uid8)，与日志同口径
	Kind    string `json:"kind"`            // ok / skipped / failed / claimed / already
	Message string `json:"message,omitempty"`
	Credits int64  `json:"credits,omitempty"`
}

// job 一次运维任务的执行记录。
type job struct {
	ID       string         `json:"id"`
	Kind     string         `json:"kind"`
	State    string         `json:"state"`
	Started  time.Time      `json:"started_at"`
	Finished time.Time      `json:"finished_at,omitempty"`
	Err      string         `json:"error,omitempty"`
	Results  []jobResultRow `json:"results"`
}

// ElapsedSec 供面板显示耗时（未结束时返回已跑时长）。
func (j *job) elapsed(now time.Time) float64 {
	end := j.Finished
	if end.IsZero() {
		end = now
	}
	return end.Sub(j.Started).Seconds()
}

// jobRegistry 有界任务注册表（并发安全）。
//
// 容量固定 32：手机面板只会看最近几次任务，保留更多没有价值；有界避免长时间
// 运行（网关常年不重启）后内存被历史任务撑大。淘汰按完成时间 FIFO——运行中的
// 任务永不淘汰。
type jobRegistry struct {
	mu   sync.Mutex
	jobs map[string]*job
	seq  int64
}

// jobHistoryCap 注册表容量。
const jobHistoryCap = 32

func newJobRegistry() *jobRegistry {
	return &jobRegistry{jobs: make(map[string]*job)}
}

// start 登记一个新任务并返回其 id（id 形如 "checkin-7"，面板可读）。
func (r *jobRegistry) start(kind string) *job {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.startLocked(kind)
}

// startLocked 登记任务，调用方须持锁。
func (r *jobRegistry) startLocked(kind string) *job {
	r.seq++
	j := &job{
		ID:      fmt.Sprintf("%s-%d", kind, r.seq),
		Kind:    kind,
		State:   jobRunning,
		Started: time.Now(),
		Results: []jobResultRow{},
	}
	r.jobs[j.ID] = j
	r.evictLocked()
	return j
}

// claim 原子地占用一组任务并起一个 job；若该组中任一任务已在跑，返回冲突的 job id。
//
// 为什么必须是「先占用再起」的原子操作，而不是「先 running() 查、再 start()」：
// 两次独立加锁之间是 TOCTOU 窗口，面板连点两次（或两个客户端同时点）会各自
// 通过检查、各起一个 job，两个 goroutine 同时遍历全部账号打上游。
//
// 为什么占用粒度是「任务集合」而不是「kind 字符串」：
// 一键完成（runall）会依次执行 7 个单项任务。若按 kind 去重，runall 与
// checkin 是两个不同的 kind，用户在 runall 跑到一半时点「签到」就会被放行，
// 于是同一批账号在极短时间内被两轮遍历连续访问 —— 请求密度翻倍，正是
// oneClickChain 注释里明确要规避的风控场景。school/cat 更糟：它们各起一个
// python 子进程，而脚本内部有兑换/抽奖等写操作，并发可能重复扣次数。
//
// 因此这里按「本次会碰到的上游动作集合」判冲突：
//   - 单项任务占用 {自己}
//   - runall 占用 oneClickChain 全集
//
// 两组有交集即视为冲突。
//
// 幂等语义保持与旧实现一致：冲突时返回已在跑的 job id，面板据此接管进度。
func (r *jobRegistry) claim(kind string) (j *job, busyID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	mine := claimSetOf(kind)
	for _, other := range r.jobs {
		if other.State != jobRunning {
			continue
		}
		if intersects(mine, claimSetOf(other.Kind)) {
			return nil, other.ID
		}
	}
	return r.startLocked(kind), ""
}

// claimSetOf kind → 该任务会碰到的上游动作集合。
//
// runall 展开成 oneClickChain 全集；其余单项任务就是它自己。
// 注意 school 与 cat 是两件独立的事（不同脚本），互不冲突。
func claimSetOf(kind string) map[string]bool {
	if kind == "runall" {
		set := make(map[string]bool, len(oneClickChain))
		for _, k := range oneClickChain {
			set[k] = true
		}
		return set
	}
	return map[string]bool{kind: true}
}

// intersects 两个集合是否有交集。
func intersects(a, b map[string]bool) bool {
	for k := range a {
		if b[k] {
			return true
		}
	}
	return false
}

// finish 收敛任务终态（幂等：重复调用只更新一次）。
func (r *jobRegistry) finish(j *job, state string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if j.State != jobRunning {
		return
	}
	j.State = state
	j.Finished = time.Now()
	if err != nil {
		j.Err = err.Error()
	}
}

// addResults 追加结果行（任务执行中可增量追加，面板轮询能看到进度）。
func (r *jobRegistry) addResults(j *job, rows ...jobResultRow) {
	if len(rows) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	j.Results = append(j.Results, rows...)
}

// get 取任务快照（拷贝，调用方可安全序列化）。
func (r *jobRegistry) get(id string) (*job, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	j, ok := r.jobs[id]
	if !ok {
		return nil, false
	}
	cp := *j
	cp.Results = append([]jobResultRow(nil), j.Results...)
	return &cp, true
}

// list 按启动时间倒序列出全部任务（面板"最近任务"列表）。
func (r *jobRegistry) list() []*job {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*job, 0, len(r.jobs))
	for _, j := range r.jobs {
		cp := *j
		cp.Results = append([]jobResultRow(nil), j.Results...)
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Started.After(out[k].Started) })
	return out
}

// running 报告某类任务是否仍在跑（面板据此禁用按钮，避免重复触发）。
func (r *jobRegistry) running(kind string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, j := range r.jobs {
		if j.Kind == kind && j.State == jobRunning {
			return true
		}
	}
	return false
}

// evictLocked 超容量时淘汰最旧的**已完成**任务。调用方须持锁。
//
// 只淘汰已完成任务：运行中的任务若被淘汰，面板轮询会突然 404，
// 用户看到"任务消失"而不是"任务完成"——不可接受的观感。
func (r *jobRegistry) evictLocked() {
	if len(r.jobs) <= jobHistoryCap {
		return
	}
	finished := make([]*job, 0, len(r.jobs))
	for _, j := range r.jobs {
		if j.State != jobRunning {
			finished = append(finished, j)
		}
	}
	sort.Slice(finished, func(i, k int) bool { return finished[i].Finished.Before(finished[k].Finished) })
	for _, j := range finished {
		if len(r.jobs) <= jobHistoryCap {
			break
		}
		delete(r.jobs, j.ID)
	}
}

// jobsRegistry 返回 handler 的任务注册表（惰性构造，容忍 Config 未注入的测试形态）。
//
// 注意锁外读 h.cfg.Jobs 是数据竞争：首次并发请求面板端点时，多个 goroutine
// 会在 sync.Once 之外同时读该字段，与 Once 内的写构成 race（-race 可复现）。
// 因此这里统一走 Once，把读也放进临界区。
func (h *Handler) jobsRegistry() *jobRegistry {
	h.jobsOnce.Do(func() {
		if h.cfg.Jobs == nil {
			h.cfg.Jobs = newJobRegistry()
		}
	})
	return h.cfg.Jobs
}
