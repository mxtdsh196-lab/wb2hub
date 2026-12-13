package server

// openaicompat_handler.go —— 通用 OpenAI 兼容上游的接入层（3.73）。
//
// 这个文件把 internal/openaicompat 包接进主网关：模型列表、请求路由、
// 凭证解析、续期。协议细节全在包里，这里只负责「和主网关对齐」。
//
// ── 与其它域的关键差异 ────────────────────────────────────────────────
//
//  1. **realm 是动态的**：实例名来自配置（lobsterai / tokenrouter / 任意），
//     不像 cn/global 那样硬编码。所以所有判断都要用「查配置」而不是字面量。
//  2. **凭证只有 API Key**：没有 OAuth 流程，没有 cookie，没有签名。
//     用户自己在平台登录后把 Key 粘进来 —— 这是唯一稳定的接入方式。
//  3. **请求是纯透传**：不改 messages、不拍平、不转换。上游就懂 OpenAI 格式，
//     少一层转换就少一类 bug（tools / 多模态转一次就可能丢字段）。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/logfmt"
	"workbuddy2api/internal/openaicompat"
	rl "workbuddy2api/internal/realm"
	"workbuddy2api/internal/upstream"
)

// ocClient 共享客户端（复用连接池）。
var ocClient = &openaicompat.Client{}

// ocModelsEntry 一个实例的模型列表缓存。
type ocModelsEntry struct {
	ids      []string
	fetched  time.Time
	lastFail time.Time
}

// ocModelsCache 模型列表缓存：按实例名分槽。
//
// 为什么要缓存：/v1/models 是客户端首屏高频接口，一次上游往返就是肉眼可见的
// 卡顿。而模型上下线是低频事件，1h 足够跟上。
//
// 为什么失败时**保留旧值**：这是 3.72 学到的教训 —— 空列表 = 整域从模型广场
// 消失，而用户看不出是「上游挂了」还是「这平台没模型」。
var ocModelsCache = struct {
	sync.Mutex
	byName map[string]*ocModelsEntry
}{byName: make(map[string]*ocModelsEntry)}

const (
	ocModelsTTL          = time.Hour
	ocModelsFailCooldown = 5 * time.Minute
)

// ocInstanceByName 按名查实例配置（找不到返回 nil）。
//
// 所有需要「这个 realm 是不是 openai-compat」的地方都走这里，
// 而不是维护第二份名单 —— 两份名单必然漂移。
func (h *Handler) ocInstanceByName(name string) *openaicompat.Instance {
	if name == "" {
		return nil
	}
	for i := range h.cfg.OpenAICompat {
		if h.cfg.OpenAICompat[i].Name == name {
			return &h.cfg.OpenAICompat[i]
		}
	}
	return nil
}

// ocCredOf 从账号里解析 openai-compat 凭据。
//
// 凭据存在哪：复用 auth.Auth 的通用字段（AccessToken 存 API Key，
// RefreshToken 存 RT，ExpiresAt 存到期）。不新开凭据段 —— 那些段
// （trae/qoder/minimax/monkeycode）都是因为各自协议特殊才有的，
// openai-compat 就一个 Bearer token，用通用字段最省事。
func ocCredOf(a *auth.Auth) (openaicompat.Credential, bool) {
	if a == nil {
		return openaicompat.Credential{}, false
	}
	key := strings.TrimSpace(a.AccessTokenValue())
	if key == "" {
		return openaicompat.Credential{}, false
	}
	return openaicompat.Credential{
		APIKey:       key,
		RefreshToken: a.RefreshTokenValue(),
		ExpiresAt:    a.ExpiresAtValue(),
		Extra:        ocExtraFromAuth(a),
	}, true
}

// ocModelEntries 生成 /v1/models 里某个实例的条目。
//
// 前缀用实例名（`lobsterai:gpt-4`），与 cn/global 的命名空间一致。
func (h *Handler) ocModelEntries(ctx context.Context, in *openaicompat.Instance) []map[string]any {
	ids, source := h.ocCachedModels(ctx, in)
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		out = append(out, map[string]any{
			"id":                  in.Name + ":" + id,
			"object":              "model",
			"created":             1753600000,
			"owned_by":            in.Name,
			"openaicompat_source": source,
		})
	}
	return out
}

// ocCachedModels 取模型列表（带缓存 + stale-while-error）。
//
// 第二个返回值是来源标记：probe（探测成功）/ static（兜底）。
func (h *Handler) ocCachedModels(ctx context.Context, in *openaicompat.Instance) ([]string, string) {
	ocModelsCache.Lock()
	e := ocModelsCache.byName[in.Name]
	if e != nil {
		// 缓存新鲜：直接用。
		if len(e.ids) > 0 && time.Since(e.fetched) < ocModelsTTL {
			ids := e.ids
			ocModelsCache.Unlock()
			return ids, "probe"
		}
		// 负缓存冷却期内：**返回旧值**而不是空（3.72 的教训）。
		if !e.lastFail.IsZero() && time.Since(e.lastFail) < ocModelsFailCooldown {
			if len(e.ids) > 0 {
				ids := e.ids
				ocModelsCache.Unlock()
				return ids, "probe"
			}
			ocModelsCache.Unlock()
			return append([]string(nil), in.StaticModels...), "static"
		}
	}
	ocModelsCache.Unlock()

	// 需要探测：挑一个该域的健康账号（探测要 Bearer key）。
	acct := h.cfg.Pool.PickExcludingForRealm(nil, "", in.Name)
	if acct == nil {
		// 没号：回静态表，**不记负缓存**（没号不是失败，刚导入账号应该立刻能探）。
		return append([]string(nil), in.StaticModels...), "static"
	}
	cred, ok := ocCredOf(acct)
	if !ok {
		return append([]string(nil), in.StaticModels...), "static"
	}

	ua := ocClient.ResolveUA(ctx, in, cred)
	ids, err := ocClient.FetchModels(ctx, in, cred, ua)
	now := time.Now()

	ocModelsCache.Lock()
	defer ocModelsCache.Unlock()
	ne := ocModelsCache.byName[in.Name]
	if ne == nil {
		ne = &ocModelsEntry{}
		ocModelsCache.byName[in.Name] = ne
	}
	if err != nil {
		ne.lastFail = now
		log.Printf("WARN: [models] %s 探测失败: %v（回静态表 %d 个）",
			in.Name, err, len(ids))
		return ids, "static" // FetchModels 已经回落静态表
	}
	ne.ids = ids
	ne.fetched = now
	ne.lastFail = time.Time{}
	log.Printf("[models] %s 探测成功：%d 个模型", in.Name, len(ids))
	return ids, "probe"
}

// ocChat 处理 openai-compat 域的对话请求。
//
// 返回 error 的语义与其它域一致：*upstream.Error 表示可分类的失败
// （调用方据此换号/冷却），普通 error 表示传输层问题。
func (h *Handler) ocChat(ctx context.Context, w http.ResponseWriter,
	acct *auth.Auth, in *openaicompat.Instance, body []byte, stream bool) error {

	cred, ok := ocCredOf(acct)
	if !ok {
		return &upstream.Error{
			Kind: upstream.ErrSessionDead, Status: http.StatusServiceUnavailable,
			Msg: in.Name + ": 凭据里没有 API Key（请重新导入）",
		}
	}

	// 到期前主动续期（配了 refresh_url 才有意义）。
	if in.RefreshURL != "" && cred.NeedsRefresh(10*time.Minute) {
		ua := ocClient.ResolveUA(ctx, in, cred)
		next, rerr := ocClient.Refresh(ctx, in, cred, ua)
		if rerr != nil {
			// 续期失败**不阻断本次请求**：旧 key 可能还没真过期（ExpiresAt 只是
			// 我们的乐观估计）。让请求自己去撞，真 401 再走失败分支。
			log.Printf("WARN: [%s] 预续期失败 acct=%s: %v（继续用旧 key）",
				in.Name, logfmt.Label(acct.UID, acct.Nickname), rerr)
		} else {
			cred = next
			// 回写内存并落盘：不落盘的话重启后又会拿过期 key 去撞。
			if err := acct.ApplyCompatCredential(next.APIKey, next.RefreshToken, next.ExpiresAt); err != nil {
				log.Printf("WARN: [%s] 续期成功但落盘失败 acct=%s: %v（本地故障，不罚号）",
					in.Name, logfmt.Label(acct.UID, acct.Nickname), err)
			}
		}
	}

	ua := ocClient.ResolveUA(ctx, in, cred)
	res, err := ocClient.Chat(ctx, in, cred, body, ua, stream)
	if err != nil {
		// 请求体修补失败等本地错误：不罚号。
		return &upstream.Error{
			Kind: upstream.ErrBadParams, Status: http.StatusBadRequest,
			Msg: in.Name + ": " + err.Error(),
		}
	}

	// 传输层失败：Status=0，交调用方走换号分支（不罚号）。
	if res.Status == 0 {
		return res.Err
	}

	// 上游 ≥400：分类后交回主循环（与其它域同口径）。
	if res.Status >= 400 {
		kind := upstream.Classify(res.Status, string(res.Raw))
		// 401 且配了 refresh：**先刷新再判死**。一次 401 就把号判死会误杀
		// （token 可能只是刚过期），与 qoder/minimax 的 post-401 纪律一致。
		if res.Status == http.StatusUnauthorized && in.RefreshURL != "" {
			next, rerr := ocClient.Refresh(ctx, in, cred, ua)
			if rerr == nil {
				cred = next
				if aerr := acct.ApplyCompatCredential(next.APIKey, next.RefreshToken, next.ExpiresAt); aerr != nil {
					log.Printf("WARN: [%s] post-401 续期成功但落盘失败 acct=%s: %v",
						in.Name, logfmt.Label(acct.UID, acct.Nickname), aerr)
				}
				// 用新 key 重放一次。只在**没写过任何字节**时重放 —— 这里刚拿到
				// 错误响应，确实没写过。
				res2, err2 := ocClient.Chat(ctx, in, cred, body, ua, stream)
				if err2 == nil && res2.Status > 0 && res2.Status < 400 {
					return h.ocRelay(w, res2, stream)
				}
				if err2 == nil && res2.Status >= 400 {
					kind = upstream.Classify(res2.Status, string(res2.Raw))
					return &upstream.Error{
						Kind: kind, Status: res2.Status,
						Msg: in.Name + ": " + truncateStr(string(res2.Raw), 300),
					}
				}
			} else {
				log.Printf("WARN: [%s] post-401 续期失败 acct=%s: %v",
					in.Name, logfmt.Label(acct.UID, acct.Nickname), rerr)
			}
		}
		return &upstream.Error{
			Kind: kind, Status: res.Status,
			Msg: in.Name + ": " + truncateStr(string(res.Raw), 300),
		}
	}

	return h.ocRelay(w, res, stream)
}

// ocRelay 把上游响应原样转给客户端。
//
// 为什么原样转：OpenAI 格式是契约，我们不比上游更懂它。
// 唯一处理是流式时边读边 flush（否则客户端要等全部收完才看到第一个字）。
func (h *Handler) ocRelay(w http.ResponseWriter, res *openaicompat.ChatResult, stream bool) error {
	defer func() {
		if res.Body != nil {
			res.Body.Close()
		}
	}()

	if stream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		// 32KB 缓冲：太小会频繁 flush（syscall 开销），太大首个字延迟高。
		buf := make([]byte, 32<<10)
		for {
			n, rerr := res.Body.Read(buf)
			if n > 0 {
				if _, werr := w.Write(buf[:n]); werr != nil {
					return nil // 客户端断连：正常收尾，不算错误
				}
				if flusher != nil {
					flusher.Flush()
				}
			}
			if rerr != nil {
				return nil // EOF 或上游断流：已写的字节收不回，静默收尾
			}
		}
	}

	// 非流式：原样透传 JSON。
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if res.Body != nil {
		_, _ = io.Copy(w, res.Body)
	} else if len(res.Raw) > 0 {
		_, _ = w.Write(res.Raw)
	}
	return nil
}

// ocRealmOf 报告 model 前缀是否属于某个 openai-compat 实例。
//
// 返回实例名与裸模型名；不属于返回 ("", model)。
func (h *Handler) ocRealmOf(model string) (realm string, bare string) {
	i := strings.Index(model, ":")
	if i <= 0 {
		return "", model
	}
	prefix := model[:i]
	// ★3.85：内置域优先。
	//
	//3.76时 LobsterAI只是个 openai-compat预置实例（名字就叫 lobsterai）。
	//3.77起它成了完整内置域，两者**同名**。若这里不先排除内置域，
	//`lobsterai:deepseek-flash`会被 compat拦截，走 compat的凭据读取，
	//报「凭据里没有 API Key」——而账号明明是内置域格式导入的。
	//
	//这是「同名两套实现」的坑：内置域是权威，compat只服务用户自配的实例。
	if rl.IsBuiltin(prefix) {
		return "", model
	}
	if h.ocInstanceByName(prefix) == nil {
		return "", model
	}
	return prefix, model[i+1:]
}

// truncateStr 截断字符串（保留前 n 字节）。
func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// ocValidateInstances 启动时校验所有实例配置。
//
// 为什么导出（ValidateOpenAICompat 而不是 ocValidateInstances）：
// 它必须由 main 在**启动阶段**调用，而 main 在另一个包。把校验留在
// server 包内部等于只能在第一个请求到达时才发现配置写错 —— 那时
// 用户已经看到「模型广场里没有我配的前缀」了。
//
// 为什么 fatal 而不是 warn：配置写错（name 含大写、base_url 缺协议、
// 与内置域撞名）会让整个实例静默不工作，而且**没有任何运行时信号**能
// 让用户看出是配置问题。启动即退出 + 明确原因，比跑起来后什么都不对更好。
func ValidateOpenAICompat(list []openaicompat.Instance) error {
	seen := make(map[string]bool, len(list))
	for i := range list {
		in := &list[i]
		if err := in.Validate(); err != nil {
			return fmt.Errorf("openai_compat.instances[%d]: %w", i, err)
		}
		if seen[in.Name] {
			return fmt.Errorf("openai_compat.instances: 实例名 %q 重复", in.Name)
		}
		seen[in.Name] = true
		// 与内置 realm 冲突检查：撞名会让 realmLocked 判定歧义。
		switch in.Name {
		case "cn", "global", "codearts", "trae", "qoder", "qoder-intl",
			"minimax", "monkeycode", "monkeycode-intl":
			return fmt.Errorf("openai_compat.instances: 实例名 %q 与内置域冲突，请换一个", in.Name)
		}
	}
	return nil
}

// ocExtraFromAuth从账号里取续期需要的额外字段（3.75起真正可用）。
//
//存在哪：auth.Auth的 openaicompat段（{"extra":{...}}），导入时由
// SetOpenAICompatRaw写入并落盘。这与 trae/qoder/minimax/monkeycode的
//凭据段同构 ——领域专属字段整段存 JSON，由领域代码自己解析。
//
//为什么需要：LobsterAI的 refresh必须回传 uuid / firstKeyfrom /
// latestKeyfrom（登录时客户端生成），缺一个就续期失败、只能重登。
//
//解析失败 /段为空 →返回 nil。此时若配置了 RefreshExtra，续期会缺字段、
//上游拒绝，用户看到「续期失败，请重新导入」—— **如实报错，不静默**。
func ocExtraFromAuth(a *auth.Auth) map[string]string {
	if a == nil {
		return nil
	}
	raw := a.OpenAICompatRaw()
	if len(raw) ==0 {
		return nil
	}
	var seg struct {
		Extra map[string]string `json:"extra"`
	}
	if err := json.Unmarshal(raw, &seg); err != nil {
		//段落损坏：不阻断请求（extra只在续期时用），但要留痕 ——
		//否则「续期一直失败」这事会查不出原因。
		log.Printf("WARN: [openaicompat]续期附加字段段解析失败 acct=%s: %v（续期将缺字段）",
			logfmt.Label(a.UID, a.Nickname), err)
		return nil
	}
	if len(seg.Extra) ==0 {
		return nil
	}
	return seg.Extra
}

// ocDumpConfig 诊断：把当前实例配置（脱敏后）打出来。
//
// 用于回答「我配了为什么不生效」：能看到实例名、base_url、是否配了 refresh，
// 但不打 key。
func (h *Handler) ocDumpConfig() string {
	if len(h.cfg.OpenAICompat) == 0 {
		return "openai_compat: 未配置任何实例"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "openai_compat: %d 个实例\n", len(h.cfg.OpenAICompat))
	for _, in := range h.cfg.OpenAICompat {
		fmt.Fprintf(&b, "  · %s → %s", in.Name, in.BaseURL)
		if in.RefreshURL != "" {
			b.WriteString("（支持续期）")
		} else {
			b.WriteString("（无续期）")
		}
		if in.ModelsURL != "" {
			b.WriteString("（动态模型表）")
		} else {
			fmt.Fprintf(&b, "（静态 %d 个模型）", len(in.StaticModels))
		}
		b.WriteString("\n")
	}
	return b.String()
}