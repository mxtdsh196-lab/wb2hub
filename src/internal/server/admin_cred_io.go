// admin_cred_io.go 凭证的**导出 / 导入**端点：把账号池里的凭证导出成一段可复制的
// JSON，或从这段 JSON 把账号（重新）导入回池。
//
// ★ 为什么必须有这对端点（不是「git 里已经有了」的重复能力）：
//
// 手机端加账号的主路径是 OAuth 登录向导（admin_login.go），它需要用户在同一部手机上
// 完成浏览器授权回调。这条路在**换机 / 重装 / 刷机**三种场景下全部断掉：
//   - 换机：旧机的 workspace 里有 N 个已登录账号，新机上要一个一个重新登录；
//   - 重装：APK 卸载会带走 app 私有目录里的 auths（网关进程与凭证都在私有目录），
//     重装等于账号全丢——而账号本身在上游并没失效；
//   - 刷机：同上，且没有 adb pull 的余地。
//
// 而凭证是**纯文本**（accessToken + refreshToken），导出成一段 JSON 贴进备忘录
// 即可跨机搬运。这是本端点的全部理由：给用户一条不依赖浏览器、不依赖文件系统的
// 账号迁移路径。
//
// ★ 导出为什么必须带 token 明文（而不是像 adminCodeartsImport 那样只回文件名）：
//
// CodeArts 的导入端点**接受**敏感字段（AK/SK），但**响应**里不回显——因为那是
// 「把用户给的密钥存下来」的单向流程。本端点相反：它的唯一产物就是用户要拿走的东西，
// 回显明文是功能本身，不是疏忽。两条规则并不矛盾，判据是「用户是否需要把它带走」。
//
// 相应的风险由**响应头**约束：Content-Disposition: attachment 让浏览器直接落盘而不是
// 渲染成页面；并在响应体里带一条 warning 字段，提醒用户这段文本等同于账号密码。
//
// ★ 导入为什么要兼容「单个对象 / 数组 / 包一层 accounts」三种形态：
//
// 用户拿到导出 JSON 后不会原样贴回来——他会从「导出单个账号」的结果里挑一条、
// 会手工把几条拼成一个数组、也会把整个导出文件（{accounts:[...]}）整段贴进来。
// 三种都是真实用法，在解析层一次性兼容比在 UI 层教用户「要贴成什么形状」便宜得多。
package server

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/logfmt"
)

// maxImportBytes 导入请求体的上限。
//
// 256KB：单条凭证展开后约 1.2KB（两个 JWT + 若干字段），256KB 足够放 200 条，
// 而账号池的实际规模是几十条。设上限是为了防止畸形大请求（或误贴了整个
// 无关文件）把内存吃满——这个端点只需要容纳一段文本。
const maxImportBytes = 256 << 10

// exportDocVersion 导出格式版本（写进 JSON 的 "_format" 字段）。
//
// 加版本号是为了**未来可演进**：若以后字段语义变化（如 token 需要加密包装），
// 导入侧可以按版本分支处理，而不是「猜这段 JSON 是哪个年代导出的」。
// 同时也让人一眼看出这是本网关的导出文件而不是上游插件原生的凭证文件。
const exportDocVersion = 1

// exportedAuth 单条导出凭证的序列化形态。
//
// 字段名**刻意与 auth.SaveAtomic 写盘的嵌套形一致**（auth.accessToken / account.uid …）：
// 这样导出文件可以直接改名成 workbuddy-xxx.json 丢进 auths 目录被 Recognize 加载，
// 不需要任何转换。这个「导出的东西本身就是合法凭证文件」的性质很有用——
// 用户不必理解两种格式。
type exportedAuth struct {
	Auth    exportedAuthInner    `json:"auth"`
	Account exportedAccountInner `json:"account"`
	// DeviceToken / Codearts / Trae 与 SaveAtomic 同款：非空才输出（保持形状与插件输出一致）。
	DeviceToken string          `json:"device_token,omitempty"`
	Codearts    json.RawMessage `json:"codearts,omitempty"`
	// Trae Trae 凭据段（jwt/uid/machine_id/device_id）。★ 2.31 补：早期导出漏了这段，
	// 导致「导出 → 重新导入」后 trae 账号的凭据段丢失，账号彻底失效（同 codearts 曾踩的坑）。
	Trae json.RawMessage `json:"trae,omitempty"`
	// Qoder Qoder凭据段（access_token/refresh_token/uid/realm）。★同 trae的理由：
	//缺了它，导出的 qoder账号重新导入后无凭据、realmLocked读不到段 →必失效。
	Qoder json.RawMessage `json:"qoder,omitempty"`
	// Minimax MiniMax Code凭据段（access_token/refresh_token/real_user_id/agent_id…）。
	//★同 trae/qoder的理由：MiniMax的 token**只**存在这个段里（顶层
	// accessToken/refreshToken恒为空），导出漏了它 = 导出的账号完全不可用。
	Minimax json.RawMessage `json:"minimax,omitempty"`
}

type exportedAuthInner struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	ExpiresAt    int64  `json:"expiresAt"`
	Domain       string `json:"domain"`
	Realm        string `json:"realm"`
}

type exportedAccountInner struct {
	UID          string `json:"uid"`
	EnterpriseID string `json:"enterpriseId"`
	Nickname     string `json:"nickname"`
}

// adminAccountExport GET /admin/accounts/{uid}/export — 导出单账号凭证。
//
// Content-Disposition 用 attachment 而非 inline：这段 JSON 含 refreshToken，
// 在浏览器里渲染成页面只会让它留在历史记录/截图里，attachment 直接触发下载更安全。
func (h *Handler) adminAccountExport(w http.ResponseWriter, r *http.Request) {
	uid, ok := adminUID(w, r)
	if !ok {
		return
	}
	a := h.cfg.Pool.AuthByUID(uid)
	if a == nil {
		writeOpenAIError(w, http.StatusNotFound, "not_found", "account not found: "+uid)
		return
	}
	doc := exportOne(a)
	// 日志只打脱敏标签：导出动作本身要留痕（谁在什么时候导了哪个号），
	// 但凭证内容绝不能进日志。
	log.Printf("panel: export uid=%s realm=%s", logfmt.Label(uid, a.Nickname), a.Realm())

	w.Header().Set("Content-Disposition",
		fmt.Sprintf(`attachment; filename="workbuddy-%s.json"`, uid))
	writeJSON(w, http.StatusOK, doc)
}

// adminAccountsExportAll GET /admin/accounts/export — 导出全部账号。
//
// 单账号导出解决「搬一个号」，全量导出解决「换机」。换机时逐个导出 N 次是
// N 倍的操作成本，而一次导出全部只多一层数组包装。
//
// 禁用/冷却的账号**照常导出**：它们在上游大概率是健康的（禁用往往是本地的
// 连续失败计数所致），导出是为了迁移而不是为了筛选可用性。
func (h *Handler) adminAccountsExportAll(w http.ResponseWriter, r *http.Request) {
	list := h.cfg.Pool.List()
	// 按 uid 排序：map 遍历顺序随机会让两次导出结果不等，用户 diff 时会误以为
	// 「上次导出的号丢了」。排序让它成为确定性输出。
	sort.Slice(list, func(i, j int) bool { return list[i].UID < list[j].UID })

	docs := make([]exportedAuth, 0, len(list))
	for _, st := range list {
		if a := h.cfg.Pool.AuthByUID(st.UID); a != nil {
			docs = append(docs, exportOne(a))
		}
	}
	log.Printf("panel: export all count=%d", len(docs))
	w.Header().Set("Content-Disposition", `attachment; filename="workbuddy-accounts.json"`)
	writeJSON(w, http.StatusOK, map[string]any{
		"_format":  exportDocVersion,
		"exported": time.Now().UTC().Format(time.RFC3339),
		"count":    len(docs),
		// warning 随文件一起走：这段文本会被存进备忘录/聊天记录，
		// 提醒信息必须和它待在一起，而不是只写在面板上（用户不会每次都去看面板）。
		"warning":  "此文件包含账号登录凭证（等同于密码），请勿分享给他人。",
		"accounts": docs,
	})
}

// exportOne 把池内凭证转成导出的序列化形态。
//
// 全部取值走加锁访问器（AccessTokenValue / DomainValue / RealmStored 等）：
// 调度器的保活任务随时可能在刷新 token（写 AccessToken/Domain），
// 直读字段与之构成数据竞争（-race 可见，与 AccessTokenValue 注释里记的那类同源）。
func exportOne(a *auth.Auth) exportedAuth {
	realm := a.Realm()
	// realm 用 RealmStored 而非 Realm()：Realm() 在逃生门（global.enabled=false）下会把
	// global 降级成 cn，把降级结论写进导出文件会让「用户明明在纯 CN 模式导出的文件」
	// 在另一台开了国际版的机器上永远识别不出 global 账号。导出的是**事实标识**，
	// 不是**当前路由结论**——两者必须分开。
	stored := a.RealmStored()
	if stored == "" {
		stored = realm // 旧文件未 backfill：用推断值兜底，避免导出出空 realm
	}
	doc := exportedAuth{
		Auth: exportedAuthInner{
			AccessToken:  a.AccessTokenValue(),
			RefreshToken: a.RefreshTokenValue(),
			ExpiresAt:    a.ExpiresAt,
			Domain:       a.DomainValue(),
			Realm:        stored,
		},
		Account: exportedAccountInner{
			UID:          a.UID,
			EnterpriseID: a.EnterpriseID,
			Nickname:     a.Nickname,
		},
		DeviceToken: a.DeviceToken,
	}
	if raw := a.CodeartsRaw(); len(raw) > 0 {
		doc.Codearts = raw
	}
	// Trae 凭据段同理（非空才输出）。缺了它，导出的 trae 账号重新导入后无凭据 →
	// realmLocked 读不到 trae 段、聊天必 ErrSessionDead。
	if raw := a.TraeRaw(); len(raw) > 0 {
		doc.Trae = raw
	}
	// Qoder凭据段同理（非空才输出）。
	if raw := a.QoderRaw(); len(raw) > 0 {
		doc.Qoder = raw
	}
	// Minimax凭据段同理（非空才输出）。缺了它，导出的 minimax账号重新导入后
	//无凭据（本域 token只存在段里）→ realmLocked读不到段、聊天必 ErrSessionDead。
	if raw := a.MinimaxRaw(); len(raw) > 0 {
		doc.Minimax = raw
	}
	return doc
}

// importRequest 导入请求体的解析容器（兼容三种形态，见文件头注释）。
type importRequest struct {
	// Accounts 包一层的形态（全量导出的文件原样贴回）。
	Accounts []exportedAuth `json:"accounts"`
	// One 不包层的形态（单条导出、或用户手工写的一条）。指针用于区分
	// 「体里没有 auth 段」与「auth 段存在但全空」——前者是错误形态，后者是缺字段。
	One *exportedAuth `json:"-"`
}

// adminAccountImport POST /admin/accounts/import — 导入凭证（单条或批量）。
//
// 落盘与热加载的口径**完全复用登录路径**（saveLoginCredential 的等价逻辑）：
// 文件名 workbuddy-<uid>.json 才能匹配 auth.AuthFileGlob 被目录扫描认到；
// 写盘走 auth.SaveAtomic 的 tmp+rename 原子替换；写完立即进池，不等 5s 轮询——
// 用户点完导入就该看到账号出现。
//
// 重复导入是**幂等**的：同 uid 覆盖同文件，池内 upsertLocked 保留 credits/cooling
// 状态（只换凭证）。这正好是「token 过期后手工替换凭证」想要的行为。
func (h *Handler) adminAccountImport(w http.ResponseWriter, r *http.Request) {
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
	if len(raw) > maxImportBytes {
		writeOpenAIError(w, http.StatusRequestEntityTooLarge, "too_large",
			fmt.Sprintf("body exceeds %d bytes", maxImportBytes))
		return
	}

	items, err := parseImportBody(raw)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if len(items) == 0 {
		writeOpenAIError(w, http.StatusBadRequest, "empty_request",
			"未发现任何账号：请粘贴导出的 JSON，或包含 accounts 数组的对象")
		return
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, "save_failed",
			"create auth dir: "+err.Error())
		return
	}

	// 逐条独立处理：一条坏数据不该让整批失败。用户一次贴 20 条时，
	// 若因为第 3 条少个字段就全部拒绝，他要自己去比对哪条坏了——逐条报错更省事。
	type itemResult struct {
		UID    string `json:"uid"`
		Label  string `json:"label,omitempty"`
		Realm  string `json:"realm,omitempty"`
		File   string `json:"file,omitempty"`
		OK     bool   `json:"ok"`
		Error  string `json:"error,omitempty"`
		Action string `json:"action,omitempty"` // created / updated
	}
	results := make([]itemResult, 0, len(items))
	okCount := 0

	for i, it := range items {
		res := itemResult{}
		a, perr := h.credFromExport(it)
		if perr != nil {
			res.Error = perr.Error()
			results = append(results, res)
			log.Printf("WARN panel: import 第 %d 条被拒: %v", i+1, perr)
			continue
		}
		// 覆盖前先看池里有没有同名 uid：据此在响应里区分 created / updated，
		// 让用户知道这次导入是「新增」还是「替换了已有一条」。
		res.Action = "created"
		if h.cfg.Pool.AuthByUID(a.UID) != nil {
			res.Action = "updated"
		}
		a.FilePath = filepath.Join(dir, "workbuddy-"+a.UID+".json")
		if serr := a.SaveAtomic(); serr != nil {
			res.Error = "save_failed: " + serr.Error()
			results = append(results, res)
			log.Printf("WARN panel: import 第 %d 条落盘失败 uid=%s: %v",
				i+1, logfmt.Label(a.UID, a.Nickname), serr)
			continue
		}
		h.cfg.Pool.Add(a)
		res.UID, res.Label, res.Realm = a.UID, logfmt.Label(a.UID, a.Nickname), a.Realm()
		res.File, res.OK = filepath.Base(a.FilePath), true
		results = append(results, res)
		okCount++
		// 日志脱敏：realm + uid/nickname 标签足够对账，token 绝不进日志。
		log.Printf("panel: import %s realm=%s realm_stored=%s",
			logfmt.Label(a.UID, a.Nickname), a.Realm(), a.RealmStored())
	}

	status := http.StatusOK
	if okCount == 0 {
		// 全部失败：用 400 让面板能明确弹错误，而不是渲染一个「成功但 0 条」的响应。
		status = http.StatusBadRequest
	}
	writeJSON(w, status, map[string]any{
		"ok":      okCount > 0,
		"total":   len(items),
		"saved":   okCount,
		"failed":  len(items) - okCount,
		"results": results,
		"note":    "已写入 auths 目录并热加载进账号池；如未立即出现请在账号页点「刷新」。",
	})
}

// parseImportBody 兼容三种请求体形态，返回账号条目列表。
//
//	{"accounts":[...], ...}   全量导出文件原样贴回（也接受裸数组）
//	[ {...}, {...} ]          用户手工拼的数组
//	{ "auth":{...}, ... }     单条（含单账号导出的结果）
//
// 判定顺序有讲究：**先试单条、再试数组、最后试包装对象**。
// 不能靠「有没有 auth 键」一刀切——单条与包装对象都可能是 JSON 对象，
// 而包装对象的 auth 键只在 accounts[i] 里面。故：
//  1. 有顶级 accounts 数组 → 用它的内容（这是最明确的信号，优先）；
//  2. 顶级是数组 → 直接当条目列表；
//  3. 顶级是对象 → 当作单条。
//
// 空数组（accounts:[]）走第 1 条返回空列表，由调用方报 empty_request——
// 这与「体根本不是 JSON」是两种错，错误信息应当区分。
func parseImportBody(raw []byte) ([]exportedAuth, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, fmt.Errorf("请求体为空：请粘贴导出的 JSON")
	}
	if !json.Valid(raw) {
		return nil, fmt.Errorf("不是合法 JSON：请确认粘贴的是完整导出的内容（不要截断）")
	}

	// 形态 1：包装对象（顶层 accounts 数组）。
	var wrapper struct {
		Accounts []exportedAuth `json:"accounts"`
	}
	if err := json.Unmarshal(raw, &wrapper); err == nil && wrapper.Accounts != nil {
		return wrapper.Accounts, nil
	}

	// 形态 2：裸数组。
	if strings.HasPrefix(trimmed, "[") {
		var arr []exportedAuth
		if err := json.Unmarshal(raw, &arr); err != nil {
			return nil, fmt.Errorf("accounts 数组解析失败：%v", err)
		}
		return arr, nil
	}

	// 形态 3：单条。
	var one exportedAuth
	if err := json.Unmarshal(raw, &one); err != nil {
		return nil, fmt.Errorf("凭证对象解析失败：%v", err)
	}
	return []exportedAuth{one}, nil
}

// credFromExport 把一条导出条目还原成可落盘的 *auth.Auth，含必填与标识校验。
//
// 校验口径与 auth.Parse 对齐（缺 accessToken 且无可用 codearts 段 → 拒绝），
// 但**错误信息是给人看的**：用户是在手机上手工粘贴，报「第几个字段缺了」比
// 「parse_error: missing accessToken」有用得多。
//
// ★ realm 的处理是本函数最需要小心的地方（踩过坑）：
//
// 导入是「用户手工编辑过的 JSON」的高发场景，用户会把 A 号的 realm 连 B 号的
// domain 一起改错。而 realm 一旦以错值落盘，auth.LoadDir 的 RepairGlobalRealm
// 只在**特定历史家族**上自愈（见其注释：workbuddy.ai 家族的 cn 被视作用户显式意图，
// 不会修），也就是写成 cn 之后可能再也不 self-heal。
//
// 所以这里不盲信 JSON 里的 realm，而是复算一遍：
//   - 若 realm 与 domain 推断结果**冲突**，以 domain 为准（domain 是上游下发的事实值，
//     与 RepairGlobalRealm 的「domain 优先」语义一致）；
//   - codearts 例外：它不由 domain 推断，凭据段在就是 codearts。
func (h *Handler) credFromExport(e exportedAuth) (*auth.Auth, error) {
	uid := strings.TrimSpace(e.Account.UID)
	if uid == "" {
		return nil, fmt.Errorf("缺少 account.uid（账号唯一标识，必填）")
	}
	token := strings.TrimSpace(e.Auth.AccessToken)
	codeartsRaw := filterCodeartsRaw(e.Codearts)
	traeRaw := filterTraeRaw(e.Trae)
	qoderRaw := filterQoderRaw(e.Qoder)
	minimaxRaw := filterMinimaxRaw(e.Minimax)
	if token == "" && len(codeartsRaw) == 0 && len(traeRaw) == 0 && len(qoderRaw) == 0 && len(minimaxRaw) == 0 {
		return nil, fmt.Errorf("缺少 auth.accessToken（uid=%s）", uid)
	}
	// uid 进文件名（workbuddy-<uid>.json），必须挡住路径分隔符与 ..，
	// 否则一个 uid 为 "../../etc/passwd" 的条目就能写到 auths 目录之外。
	if !safeUIDForFilename(uid) {
		return nil, fmt.Errorf("uid 含非法字符（不允许路径分隔符）：%q", uid)
	}

	hasCodearts := len(codeartsRaw) > 0
	realm := normalizeImportedRealm(strings.TrimSpace(e.Auth.Realm), strings.TrimSpace(e.Auth.Domain),
		hasCodearts)

	a := &auth.Auth{
		AccessToken:  token,
		RefreshToken: strings.TrimSpace(e.Auth.RefreshToken),
		ExpiresAt:    e.Auth.ExpiresAt,
		Domain:       strings.TrimSpace(e.Auth.Domain),
		UID:          uid,
		EnterpriseID: strings.TrimSpace(e.Account.EnterpriseID),
		Nickname:     strings.TrimSpace(e.Account.Nickname),
		DeviceToken:  strings.TrimSpace(e.DeviceToken),
	}
	// ⚠️ 顺序要紧：SetRealmForLogin 会重置 realm 标识，必须在 SetCodeartsRaw **之后**
	// 决定写什么。而 codearts 的身份由凭证段判定（realmLocked 的第一条分支），
	// 显式写 realm="codearts" 反而有害 —— SetRealmForLogin 只接受 cn/global，
	// 传 "codearts" 会被静默忽略，看着像"没设置"，实际是"不需要设置"。
	//
	// 历史坑（本用例第一版就踩了）：先 SetCodeartsRaw 再 SetRealmForLogin("")，
	// 而 SetCodeartsRaw 内是 `if len(raw)==0 { a.codearts = nil }`——传空切片会**清空**
	// 刚设置的凭证段，于是 realm 回落成 cn，codearts 账号被导成普通 CN 账号。
	// 因此这里对 codearts 条目**只设凭证段、不碰 realm**。
	//
	// trae 同理（2.31）：身份来自 trae 段（realmLocked 第二条分支），且 SetRealmForLogin
	// 现在虽接受 trae，但**只设凭证段**更稳（与 codearts 同构，少一处可漂移的分支）。
	if hasCodearts {
		a.SetCodeartsRaw(codeartsRaw)
	} else if len(traeRaw) > 0 {
		a.SetTraeRaw(traeRaw)
	} else if len(qoderRaw) > 0 {
		// qoder同理：身份来自 qoder段，只设凭证段（realmLocked的第三条分支）。
		a.SetQoderRaw(qoderRaw)
	} else if len(minimaxRaw) > 0 {
		// minimax同理：token只存在 minimax段里，只设凭证段（realmLocked的第四条分支）。
		a.SetMinimaxRaw(minimaxRaw)
	} else {
		a.SetRealmForLogin(realm)
	}
	return a, nil
}

// filterCodeartsRaw 取出可用的 codearts 段（AK/SK 齐备才算），否则返回 nil。
//
// 判据与 auth.hasUsableCodearts 完全一致（刻意重复实现而非调用：后者是未导出方法，
// 且这里还要**保留原始 JSON** 用于落盘，不能只回 bool）。残缺段（只有 AK 没 SK）
// 一律丢弃：留着它没有签名能力，却会让 realmLocked 把账号判成 codearts。
func filterCodeartsRaw(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var c struct {
		AccessKeyID     string `json:"access_key_id"`
		SecretAccessKey string `json:"secret_access_key"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil
	}
	if strings.TrimSpace(c.AccessKeyID) == "" || strings.TrimSpace(c.SecretAccessKey) == "" {
		return nil
	}
	return json.RawMessage(append([]byte(nil), raw...))
}

// filterTraeRaw 取出可用的 trae 段（jwt 非空才算），否则返回 nil。
//
// 判据与 internal/trae.ParseCred 一致（jwt 必填；machine_id/device_id 可缺省但会
// 削弱设备指纹校验、签到可能报 9004，故正常登录落盘的两者都有值）。
// 残缺段一律丢弃：留着它会令 realmLocked 把账号判成 trae，却打不出有效请求。
func filterTraeRaw(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var c struct {
		JWT string `json:"jwt"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil
	}
	if strings.TrimSpace(c.JWT) == "" {
		return nil
	}
	return json.RawMessage(append([]byte(nil), raw...))
}

// filterQoderRaw 取出可用的 qoder 段（access_token 非空才算），否则返回 nil。
//
// 判据与 internal/qoder.ParseCredential 一致（access_token 必填）。
// 残缺段一律丢弃：留着它会令 realmLocked 把账号判成 qoder，却打不出有效请求。
func filterQoderRaw(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var c struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil
	}
	if strings.TrimSpace(c.AccessToken) == "" {
		return nil
	}
	return json.RawMessage(append([]byte(nil), raw...))
}

// filterMinimaxRaw取出可用的 minimax段（access_token与 refresh_token都非空才算），
// 否则返回 nil。
//
// 判据与 internal/minimax.ParseCredential一致（两个 token都必填）：
// 只有 access没有 refresh的凭证12小时后必然失效且无法自愈，属于「看起来能登录、
// 实际上一次性」的坏数据，不如在导入时直接拒掉。
// 残缺段一律丢弃：留着它会令 realmLocked把账号判成 minimax，却打不出有效请求。
func filterMinimaxRaw(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var c struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil
	}
	if strings.TrimSpace(c.AccessToken) == "" || strings.TrimSpace(c.RefreshToken) == "" {
		return nil
	}
	return json.RawMessage(append([]byte(nil), raw...))
}

// normalizeImportedRealm复算导入条目的 realm标识。
//
// 优先级：codearts 凭证段 > 显式 realm（但与 domain 冲突时以 domain 为准）> domain 推断。
//
// 冲突处理的具体规则：
//   - 显式 realm 与 domain 推断**一致** → 用它；
//   - 显式 realm 为空 → 按 domain 推断（auth.ResolveRealm 的口径）；
//   - 显式 realm 与 domain 推断**冲突** → 若 domain 指向国际版家族则取 global
//     （domain 是上游事实值；且「用户把国际版号错标成 cn」的代价是永久读不到国际版模型，
//     而反向错标只是走错网关、重登即可恢复，两个方向的代价不对称，故偏向 domain）；
//   - 若 domain 为空（上游没下发）→ 只能信显式 realm（此时无据可依，用户说什么是什么）。
func normalizeImportedRealm(explicit, domain string, hasCodearts bool) string {
	if hasCodearts {
		return "codearts"
	}
	explicit = strings.ToLower(strings.TrimSpace(explicit))
	if explicit != "" && explicit != "cn" && explicit != "global" {
		// 非法值（拼错、或塞了 codearts）→ 丢弃，按 domain 推断，避免写入垃圾标识。
		explicit = ""
	}
	if strings.TrimSpace(domain) == "" {
		if explicit != "" {
			return explicit
		}
		return "cn"
	}
	inferred := auth.ResolveRealm("", domain)
	if explicit == "" {
		return inferred
	}
	if explicit != inferred {
		// domain 有值时以 domain 为准（见上方注释的代价不对称论证）。
		return inferred
	}
	return explicit
}

// safeUIDForFilename 判定 uid 是否可以安全地拼进文件名。
//
// 拒绝路径分隔符、..、以及控制字符：uid 来自请求体，直接拼路径等于把文件写入位置
// 交给调用方控制（目录穿越）。这里用**白名单**（字母数字与 . _ -）而非黑名单——
// 上游 uid 的实际形态就是这类字符，白名单不会误伤，而黑名单总会漏。
func safeUIDForFilename(uid string) bool {
	if uid == "" || len(uid) > 128 {
		return false
	}
	for _, r := range uid {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	// 纯点（"." / ".."）虽是白名单字符但语义危险。
	if strings.Trim(uid, ".") == "" {
		return false
	}
	return true
}

// registerCredIORoutes 注册导出/导入端点（NewHandler AdminEnabled 时调用）。
//
// 路由顺序注意：`GET /admin/accounts/export` 与 `GET /admin/accounts/{uid}` 在
// Go 1.22 ServeMux 下不冲突（后者是两段路径、前者是字面量末段，模式不同），
// 但**必须避免**注册成 `/admin/accounts/{uid}/export` 之外的通配形式——
// 现在两条 export 路由分别是「末段字面量 export」与「末段带 /export 后缀」，
// 都不与既有 {uid} 单段模式歧义。
func registerCredIORoutes(h *Handler) {
	h.mux.HandleFunc("GET /admin/accounts/export", h.withAuth(h.adminAccountsExportAll))
	h.mux.HandleFunc("GET /admin/accounts/{uid}/export", h.withAuth(h.adminAccountExport))
	// openai-compat 实例的账号导入（3.73）：输入形态与导出回灌完全不同，
	// 单独一个端点更清楚（见 openaicompat_import.go 头注）。
	h.mux.HandleFunc("POST /admin/accounts/import-compat", h.withAuth(h.adminOpenAICompatImport))
	// 小浣熊 / LobsterAI 账号导入（3.77）。
	//
	// 为什么不复用 import-compat：那两个是「通用通道」的实例（配置里定义端点），
	// 而这两个是**内置域**（端点写死在各自包里）。输入形态也不同：
	//   compat → {instance, api_key}
	//   小浣熊 → {token}（网页 Cookie 里的 xhx_token 直接能用）
	//   Lobster → {token, refresh_token, first_keyfrom, uuid, user_id}
	// 硬塞会让失败原因无法判断（用户分不清是格式错还是字段缺）。
	h.mux.HandleFunc("POST /admin/xiaohuanxiong/import", h.withAuth(h.adminXiaohuanxiongImport))
	h.mux.HandleFunc("POST /admin/lobsterai/import", h.withAuth(h.adminLobsteraiImport))
	h.mux.HandleFunc("POST /admin/accounts/import", h.withAuth(h.adminAccountImport))
}
