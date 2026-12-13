package server

// openaicompat_import.go —— openai-compat 实例的账号导入端点（3.73）。
//
// ── 为什么不复用 /admin/accounts/import ──────────────────────────────
//
// 那个端点的输入是「导出的账号凭证」（exportedAuth 结构：auth.accessToken +
// account.uid + 各域凭据段）。而 openai-compat 的输入形态完全不同：
//
//	{ "instance": "lobsterai", "api_key": "sk-xxx", "refresh_token": "...", "extra": {...} }
//
// 硬塞进通用导入要给它加一个新字段分支，而那个文件已经 600+ 行、注释密集，
// 改它会让「导入」这条线的语义变模糊（它本来是「导出格式回灌」）。
// 单独一个端点更清楚，也不会把两个来源的校验混在一起。
//
// ── 为什么必须校验 instance 已注册 ────────────────────────────────────
//
// realm 来自实例名（配置里的），如果不校验，用户手抖写个 "lobster" 也能导入 ——
// 那个账号会带着 realm=lobster 进池，但**没有任何路由能处理它**（ocInstanceByName
// 返回 nil），表现为「账号在列表里、但请求永远 503」。这种静默失败最难查。

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/logfmt"
)

// ocImportRequest 导入请求体。
type ocImportRequest struct {
	// Instance 实例名（必须已在 config 的 openai_compat.instances 里注册）。
	Instance string `json:"instance"`
	// APIKey 主凭证（Bearer token）。必填。
	APIKey string `json:"api_key"`
	// RefreshToken 续期用（可选，看平台是否给）。
	RefreshToken string `json:"refresh_token,omitempty"`
	// ExpiresAt access token 到期时刻（Unix 秒）。0 = 未知/永不过期。
	ExpiresAt int64 `json:"expires_at,omitempty"`
	// UID 账号标识。留空则自动生成（按实例名 + key 的短哈希）。
	//
	// 为什么要能自动生成：用户只拿到一个 key，没有「uid」这种概念。
	// 而本项目的账号体系以 uid 为主键（文件名 workbuddy-<uid>.json）。
	//
	// 用 key 的哈希而不是随机值：重复导入同一个 key 会覆盖同一条记录
	// （幂等），而不是在池里堆出多个同 key 账号互相抢。
	UID string `json:"uid,omitempty"`
	// Nickname 面板显示名（可选）。
	Nickname string `json:"nickname,omitempty"`
	// Extra 续期要回传的额外字段（如 LobsterAI 的 uuid/firstKeyfrom）。
	Extra map[string]string `json:"extra,omitempty"`
}

// adminOpenAICompatImport POST /admin/accounts/import-compat
//
// 单条导入。批量语义（一次多个）暂不做：用户接新平台时通常是「先跑通一个」，
// 而且 key 本来就该一个个贴（贴错一个不该影响其它）。
func (h *Handler) adminOpenAICompatImport(w http.ResponseWriter, r *http.Request) {
	dir := h.cfg.AuthDir
	if dir == "" {
		writeOpenAIError(w, http.StatusNotImplemented, "auth_dir_unset",
			"auth_dir not configured; import unavailable")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxImportBytes+1))
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "bad_request", "read body: "+err.Error())
		return
	}
	var req ocImportRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "bad_request",
			"请求体不是合法 JSON（期望 {instance, api_key, ...}）: "+err.Error())
		return
	}

	// ① 实例必须已注册 —— 这是防「账号进池但没路由」的关键一关。
	in := h.ocInstanceByName(strings.TrimSpace(req.Instance))
	if in == nil {
		names := make([]string, 0, len(h.cfg.OpenAICompat))
		for _, x := range h.cfg.OpenAICompat {
			names = append(names, x.Name)
		}
		hint := "当前没有配置任何 openai_compat 实例"
		if len(names) > 0 {
			hint = "已配置的实例：" + strings.Join(names, ", ")
		}
		writeOpenAIError(w, http.StatusBadRequest, "unknown_instance",
			fmt.Sprintf("实例 %q 未在 config 的 openai_compat.instances 里注册。%s",
				req.Instance, hint))
		return
	}
	// ② key 必填（没有它连不上上游）。
	key := strings.TrimSpace(req.APIKey)
	if key == "" {
		writeOpenAIError(w, http.StatusBadRequest, "bad_request", "api_key 不能为空")
		return
	}

	// ③ uid：留空则按 key 哈希生成（保证重复导入幂等）。
	uid := strings.TrimSpace(req.UID)
	if uid == "" {
		uid = "oc-" + in.Name + "-" + shortHash(key)
	}
	if !safeUIDForFilename(uid) {
		writeOpenAIError(w, http.StatusBadRequest, "bad_request",
			fmt.Sprintf("uid 含非法字符（不允许路径分隔符）：%q", uid))
		return
	}

	// ④ 组装账号。
	nick := strings.TrimSpace(req.Nickname)
	if nick == "" {
		nick = in.Name
	}
	a := &auth.Auth{
		AccessToken:  key,
		RefreshToken: strings.TrimSpace(req.RefreshToken),
		ExpiresAt:    req.ExpiresAt,
		// Domain 填实例名：它是本域的身份标识，也让排障时一眼看出归属。
		// 注意不用真实域名 —— 真实域名会诱导 BackfillRealm 按后缀推断
		// （这正是 trae/minimax 踩过的坑），而实例名不会被任何推断规则命中。
		Domain:   in.Name,
		UID:      uid,
		Nickname: nick,
	}
//⑤ realm用专门的入口设（不走 SetRealmForLogin的登录白名单）。
	if !a.SetRealmForCompat(in.Name) {
		writeOpenAIError(w, http.StatusBadRequest, "bad_request",
			fmt.Sprintf("实例名 %q不能作为 realm（形状非法）", in.Name))
		return
	}
	//⑤b续期附加字段（3.75）：配了 RefreshExtra才需要存。
	//
	//为什么必须存盘：这些字段（LobsterAI的 uuid/firstKeyfrom/latestKeyfrom）
	//是**登录时客户端生成、续期时原样回传**的，丢了就续期失败、只能重登。
	//光放内存不落盘 =重启后丢，与3.00修复的「内存有新 RT、磁盘是旧的」同型。
	if len(in.RefreshExtra) >0 {
		miss := make([]string,0, len(in.RefreshExtra))
		for _, k := range in.RefreshExtra {
			if strings.TrimSpace(req.Extra[k]) == "" {
				miss = append(miss, k)
			}
		}
		if len(miss) >0 {
			// **拒绝**而不是「先收下再说」：缺字段的凭据续期一定失败，
			//收了等于给用户一个「导入成功了但到期就废」的账号。
			writeOpenAIError(w, http.StatusBadRequest, "missing_extra",
				fmt.Sprintf("实例 %q的续期需要这些字段，但 extra里缺失：%s",
					in.Name, strings.Join(miss, ", ")))
			return
		}
		a.SetOpenAICompatRaw(req.Extra)
	}

	// ⑥ 落盘 + 进池。顺序与通用导入一致：先落盘（失败就整体失败，不留
	// 「内存有、磁盘没有」的半状态），再进池。
	if err := os.MkdirAll(dir, 0o700); err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "save_failed",
			"create auth dir: "+err.Error())
		return
	}
	action := "created"
	if h.cfg.Pool.AuthByUID(uid) != nil {
		action = "updated"
	}
	a.FilePath = filepath.Join(dir, "workbuddy-"+uid+".json")
	if err := a.SaveAtomic(); err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "save_failed", err.Error())
		return
	}
	h.cfg.Pool.Add(a)

	// 日志脱敏：只说实例名与 uid 标签，**绝不打 key**。
	log.Printf("panel: import-compat %s realm=%s", logfmt.Label(uid, nick), a.Realm())

	// ⑦ 顺手把该域的模型缓存清掉：新号可能指向不同的账号/权限，
	// 旧缓存（来自别的号）留着会让用户看到不属于这个号的模型。
	ocModelsCache.Lock()
	delete(ocModelsCache.byName, in.Name)
	ocModelsCache.Unlock()

	resp := map[string]any{
		"ok":       true,
		"uid":      uid,
		"nickname": nick,
		"realm":    a.Realm(),
		"action":   action,
		"file":     filepath.Base(a.FilePath),
	}
	if in.RefreshURL == "" {
		// 明确告知这个实例没有续期能力，免得用户以为「到期会自动续」。
		resp["note"] = "该实例未配置 refresh_url，key 过期后需要重新导入"
	}
	writeJSON(w, http.StatusOK, resp)
}

// shortHash 取字符串的短哈希（12 位十六进制）。
//
// 用途：给「只有 key、没有 uid」的导入生成稳定标识。
// 不用随机值是因为要**幂等**：同一把 key 重复导入应覆盖同一条记录。
// 这里手写 FNV-1a 而不是 import hash/fnv —— 就十几行，省一个 import 分支，
// 而且 FNV 的实现足够简单、不可能被别人改坏。
//
// 12 位十六进制 = 48 bit，池子规模（几十个账号）下碰撞概率可忽略。
func shortHash(s string) string {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	var h uint64 = offset64
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= prime64
	}
	const hexdigits = "0123456789abcdef"
	var out [12]byte
	for i := 11; i >= 0; i-- {
		out[i] = hexdigits[h&0xf]
		h >>= 4
	}
	return string(out[:])
}