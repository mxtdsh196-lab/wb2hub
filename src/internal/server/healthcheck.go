// healthcheck.go — 一键体检（C5，2.86）。
//
// ═══════════════════════════════════════════════════════════════════════
// 为什么需要这个
// ═══════════════════════════════════════════════════════════════════════
//
// 用户遇到问题时，排查顺序散落在好几个地方：
//   · 网关在不在 → 调试页的自诊断卡
//   · 账号够不够 → 账号页
//   · 上游通不通 → 总览页的心跳
//   · 密钥对不对 → 要 curl
//   · 磁盘满没满 → 完全没地方看
//
// 结果是"逐个点开对照"，且容易漏。这个端点把它们**收成一份带结论的清单**：
// 每项给 状态（ok/warn/fail）+ 一句话 + 该看哪个页面。
//
// ═══════════════════════════════════════════════════════════════════════
// 设计纪律（重要，别改成"总是全绿"）
// ═══════════════════════════════════════════════════════════════════════
//
// ① **只报能测到的事实**：网关卡了就说 fail，不因为"应该没事"给 ok。
// ② **warn 不等于 fail**：0 个可用账号是 fail（无法服务），
//    只有 1 个健康账号是 warn（能跑但没冗余）。
// ③ **每项都要给出下一步**：只报"账号池空"没用，要写"去账号页看哪个号在冷却"。
package server

import (
	"fmt"
	"net"
	"net/http"
	"syscall"
	"time"
)

// healthItem 体检清单的一项。
type healthItem struct {
	Key    string `json:"key"`    // 机器码（面板可据此跳转）
	Title  string `json:"title"`  // 人话标题
	Status string `json:"status"` // ok / warn / fail
	Detail string `json:"detail"` // 实测值
	Action string `json:"action"` // 不 ok 时的下一步
}

// HealthReport 体检报告。
type HealthReport struct {
	At      time.Time    `json:"at"`
	Overall string       `json:"overall"` // ok / warn / fail（取最差）
	Passed  int          `json:"passed"`
	Warned  int          `json:"warned"`
	Failed  int          `json:"failed"`
	Items   []healthItem `json:"items"`
}

// addItem 追加一项并更新计数。
func (rep *HealthReport) addItem(it healthItem) {
	rep.Items = append(rep.Items, it)
	switch it.Status {
	case "ok":
		rep.Passed++
	case "warn":
		rep.Warned++
	default:
		rep.Failed++
	}
}

// finish 汇总总体状态：有 fail 就是 fail，否则有 warn 就是 warn。
func (rep *HealthReport) finish() {
	switch {
	case rep.Failed > 0:
		rep.Overall = "fail"
	case rep.Warned > 0:
		rep.Overall = "warn"
	default:
		rep.Overall = "ok"
	}
}

// runHealthCheck 执行全量体检。
//
// cfg 里的字段按需读；任何一项探测失败都**不中断**后续项 ——
// 体检的价值恰恰在于"一次看全"，中途退出会让人跑好几轮。
func (h *Handler) runHealthCheck() HealthReport {
	rep := HealthReport{At: time.Now()}

	// ── ① 账号池 ───────────────────────────────────────────────────────
	total, healthy, cooling, disabled, _ := h.cfg.Pool.CountsDetailed()
	switch {
	case total == 0:
		rep.addItem(healthItem{
			Key: "accounts", Title: "账号池", Status: "fail",
			Detail: "没有任何账号",
			Action: "去「账号」页登录至少一个账号，否则网关无法服务任何请求",
		})
	case healthy == 0:
		rep.addItem(healthItem{
			Key: "accounts", Title: "账号池", Status: "fail",
			Detail: fmt.Sprintf("共 %d 个，0 个可用（冷却 %d / 停用 %d）", total, cooling, disabled),
			Action: "去「总览」页点「清冷却」；若仍为 0，检查账号是否被封或 token 失效",
		})
	case healthy == 1:
		rep.addItem(healthItem{
			Key: "accounts", Title: "账号池", Status: "warn",
			Detail: fmt.Sprintf("共 %d 个，仅 1 个可用（冷却 %d / 停用 %d）", total, cooling, disabled),
			Action: "单账号无冗余，一挂就断服务；建议再登录一个号",
		})
	default:
		rep.addItem(healthItem{
			Key: "accounts", Title: "账号池", Status: "ok",
			Detail: fmt.Sprintf("共 %d 个，%d 个可用（冷却 %d / 停用 %d）", total, healthy, cooling, disabled),
		})
	}

	// ── ② 监听端口是否真的能连 ─────────────────────────────────────────
	// 为什么不只看"配置里写了什么"：配置写了 0.0.0.0:7863 但 bind 失败时，
	// 面板自己（127.0.0.1）还能连上，外部设备却连不上 —— 必须实测 dial。
	if addr := h.cfg.Listen; addr != "" {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			rep.addItem(healthItem{
				Key: "listen", Title: "监听地址", Status: "fail",
				Detail: "无法解析：" + addr,
				Action: "去「设置」检查监听地址格式（应为 host:port）",
			})
		} else {
			// 0.0.0.0 / :: 不能直接 dial，换成回环
			dialHost := host
			if host == "" || host == "0.0.0.0" || host == "::" {
				dialHost = "127.0.0.1"
			}
			c, derr := net.DialTimeout("tcp", net.JoinHostPort(dialHost, port), 1500*time.Millisecond)
			if derr != nil {
				rep.addItem(healthItem{
					Key: "listen", Title: "监听地址", Status: "fail",
					Detail: fmt.Sprintf("%s 连不上：%v", addr, derr),
					Action: "网关可能没启动；去「设置」点「重启网关」",
				})
			} else {
				c.Close()
				scope := "仅本机"
				if host == "" || host == "0.0.0.0" || host == "::" {
					scope = "局域网可达"
				}
				rep.addItem(healthItem{
					Key: "listen", Title: "监听地址", Status: "ok",
					Detail: fmt.Sprintf("%s（%s）", addr, scope),
				})
			}
		}
	} else {
		rep.addItem(healthItem{
			Key: "listen", Title: "监听地址", Status: "warn",
			Detail: "未配置（用默认值）",
			Action: "去「设置」确认监听地址",
		})
	}

	// ── ③ 密钥 ─────────────────────────────────────────────────────────
	master := h.cfg.APIKey
	switch {
	case master == "":
		rep.addItem(healthItem{
			Key: "auth", Title: "鉴权", Status: "warn",
			Detail: "未设置主密钥 —— 任何请求都放行",
			Action: "局域网或公网暴露时极危险；去「设置」轮换出一把密钥",
		})
	case len(master) != 37:
		// wb2h- + 32 hex = 37。长度不对说明配置被手工改过。
		rep.addItem(healthItem{
			Key: "auth", Title: "鉴权", Status: "warn",
			Detail: fmt.Sprintf("主密钥长度 %d（正常应为 37）", len(master)),
			Action: "去「设置」点「轮换密钥」重新生成，别手改 config.json",
		})
	default:
		rep.addItem(healthItem{
			Key: "auth", Title: "鉴权", Status: "ok",
			Detail: "主密钥已设置",
		})
	}

	// ── ④ 磁盘剩余（日志环与账本都要写盘）──────────────────────────────
	if pct, freeMB, ok := diskFreePct("."); ok {
		switch {
		case pct < 3:
			rep.addItem(healthItem{
				Key: "disk", Title: "磁盘", Status: "fail",
				Detail: fmt.Sprintf("仅剩 %d MB（%.1f%%）", freeMB, pct),
				Action: "清理空间：日志、state.json 备份、旧 APK；空间耗尽会导致账本写失败",
			})
		case pct < 10:
			rep.addItem(healthItem{
				Key: "disk", Title: "磁盘", Status: "warn",
				Detail: fmt.Sprintf("剩余 %d MB（%.1f%%）", freeMB, pct),
				Action: "建议清理到 10% 以上",
			})
		default:
			rep.addItem(healthItem{
				Key: "disk", Title: "磁盘", Status: "ok",
				Detail: fmt.Sprintf("剩余 %d MB（%.1f%%）", freeMB, pct),
			})
		}
	} else {
		rep.addItem(healthItem{
			Key: "disk", Title: "磁盘", Status: "warn",
			Detail: "无法读取磁盘信息（该平台不支持 statfs）",
		})
	}

	// ── ⑤ 进程运行时长 ─────────────────────────────────────────────────
	// 频繁重启是"网关启动即崩"的典型征兆（配合重启次数看）。
	rep.addItem(healthItem{
		Key: "uptime", Title: "进程", Status: "ok",
		Detail: fmt.Sprintf("已运行 %s", humanDur(time.Since(procStart))),
	})

	rep.finish()
	return rep
}

// procStart 进程启动时刻（包级，init 时记一次）。
var procStart = time.Now()

// humanDur 把时长写成"3 天 2 小时"这类人话。
func humanDur(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%d 分钟", int(d.Minutes()))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%d 小时 %d 分钟", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%d 天 %d 小时", int(d.Hours())/24, int(d.Hours())%24)
}

// diskFreePct 返回 (可用百分比, 可用 MB, 是否成功)。
//
// 用 syscall.Statfs 而不是 exec df：容器/受限环境里 df 可能不存在，
// 而 statfs 是内核调用，只要有文件系统就能拿到。
func diskFreePct(path string) (float64, int64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, false
	}
	// Bsize 是块大小；Bavail 是**非 root 用户**可用块数（比 Bfree 更贴近真实）
	total := st.Blocks * uint64(st.Bsize)
	free := st.Bavail * uint64(st.Bsize)
	if total == 0 {
		return 0, 0, false
	}
	return float64(free) / float64(total) * 100, int64(free / (1024 * 1024)), true
}

// adminHealthCheck GET /admin/healthcheck — 执行体检并返回清单。
func (h *Handler) adminHealthCheck(w http.ResponseWriter, r *http.Request) {
rep := h.runHealthCheck()
writeJSON(w, http.StatusOK, rep)
}
