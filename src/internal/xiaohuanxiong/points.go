package xiaohuanxiong

// points.go 积分体系：余额 / 任务 / 账单 / 每日签到 / 双首登奖励（3.77）。
//
// ── 这一块是小浣熊与其它域最大的差异 ────────────────────────────────
//
// 其它域（cn/global）的签到是"打一次接口给固定积分"，而小浣熊是**积分制**：
// 对话按 token 扣积分，积分靠签到 + 首登任务赚。所以「余额」不是可选装饰，
// 它是用户判断"这个号还能不能用"的唯一依据。
//
// ── 三个容易搞错的点 ───────────────────────────────────────────────
//
//  1. **签到是 GET 的副作用**：/office/v3/setting_info 本身是"读设置"接口，
//     但服务端会按 business_date 幂等发放每日积分。所以「签到」= 调这个 GET，
//     重复调无害（已领时 daily_point_claim.status == "claimed"）。
//
//  2. **首登奖励按平台归属**：桌面端只认 desktop-windows，移动端只认
//     app-android。用错平台头会得到 granted:false —— 看起来像"已经领过"，
//     实际是"平台不对，这次不算"。两个奖励各一次，所以要分别调。
//
//  3. **账单才是真实扣费**：对话接口的响应里**没有**扣了多少积分，只在
//     /points/v1/bills 记一笔「桌面端 LLM 对话消耗」。所以余额变化需要自己
//     对比前后，或读账单。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// Balance 积分余额（/points/v1/balance）。
//
// 四个分档是上游口径，不是我们自己编的：
//   - Available 可用总额（= Daily + Reward + Topup - 冻结）
//   - Daily    每日签到那部分（**会过期**，所以单列）
//   - Reward   奖励/邀请那部分
//   - Monthly  本月获得
type Balance struct {
	Available int `json:"available_points"`
	Daily     int `json:"daily_points"`
	Monthly   int `json:"monthly_points"`
	Reward    int `json:"reward_points"`
	Topup     int `json:"topup_points"`
	// Chargeable 可计费总额。
	Chargeable int `json:"total_chargeable_points"`
	// EnterpriseReserved / TopupFrozen 上游的风控冻结位。
	EnterpriseReserved bool   `json:"enterprise_reserved"`
	TopupFrozen        bool   `json:"topup_frozen"`
	// OwnerID 账号 id。
	//
	// ★3.81：上游给的是**数字**（实测 8394965），不是字符串。
	// 之前写成 string 会让整个 Balance 结构体 Unmarshal 失败 ——
	// 症状是「签到成功但余额读不到」，而且错误只在 balance_error 里，
	// 面板上看起来就是"余额 0"。
	//
	// 用 json.Number 容错：上游哪天改成字符串也照样能读。
	OwnerID json.Number `json:"owner_id"`
}

// FetchBalance 读积分余额。
func (c *Client) FetchBalance(ctx context.Context, token string) (*Balance, error) {
	data, err := c.call(ctx, http.MethodGet, APIPoints+"/balance", token, "", "", nil)
	if err != nil {
		return nil, err
	}
	var b Balance
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, fmt.Errorf("parse balance: %w", err)
	}
	return &b, nil
}

// TaskState 新手任务状态。
type TaskState struct {
	Key    string `json:"key"`
	Status string `json:"status"`
}

// Tasks 任务汇总（/points/v1/tasks）。
type Tasks struct {
	NewUser []TaskState `json:"new_user_task_states"`
	Invite  struct {
		InviteCode         string `json:"invite_code"`
		RegisterReward     int    `json:"register_reward_points"`
		GrantedPoints      int    `json:"granted_points"`
		RegisteredInvitees int    `json:"registered_invitee_count"`
		RemainingInvitees  int    `json:"remaining_reward_invitees"`
	} `json:"invite"`
}

// FetchTasks 读任务状态（新手任务三项：register_pack / desktop_login / mobile_login）。
func (c *Client) FetchTasks(ctx context.Context, token string) (*Tasks, error) {
	data, err := c.call(ctx, http.MethodGet, APIPoints+"/tasks", token, "", "", nil)
	if err != nil {
		return nil, err
	}
	var t Tasks
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, fmt.Errorf("parse tasks: %w", err)
	}
	return &t, nil
}

// Bill 一条积分账单。
//
// Points 为负表示扣费、正表示获得 —— 上游原样返回，不在网关翻转符号，
// 免得和面板显示对不上。
type Bill struct {
	BillID     string `json:"bill_id"`
	EventName  string `json:"event_name"`
	ClientType string `json:"client_type"`
	BizType    string `json:"biz_type"`
	Points     int    `json:"points"`
	CreatedAt  string `json:"created_at"`
	Subtitle   string `json:"subtitle"`
}

// FetchBills 读账单（按时间倒序）。
func (c *Client) FetchBills(ctx context.Context, token string, offset, limit int) ([]Bill, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	url := fmt.Sprintf("%s/bills?offset=%d&limit=%d", APIPoints, offset, limit)
	data, err := c.call(ctx, http.MethodGet, url, token, "", "", nil)
	if err != nil {
		return nil, err
	}
	var w struct {
		Items []Bill `json:"items"`
	}
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, fmt.Errorf("parse bills: %w", err)
	}
	return w.Items, nil
}

// DailyClaim 每日发放状态（嵌在 setting_info 响应里）。
type DailyClaim struct {
	Enabled bool   `json:"enabled"`
	Status  string `json:"status"` // "claimed" / "unclaimed" / ...
	Points  int    `json:"points"`
	BizDate int64  `json:"business_date_timestamp"`
}

// CheckinResult 签到结果。
type CheckinResult struct {
	// Granted true 表示本次调用**真的发放了积分**（余额增加了）。
	//
	// ★3.81：这个字段以前是 status == "claimed"，语义是错的。
	// "claimed" 只说明「今天已经领过」，可能是几小时前领的。
	// 现在改为「签到前后余额差值 > 0」才为 true —— 见 Checkin 里的说明。
	Granted bool
	// Already true 表示今天已经领过（本次没有新增）。
	Already bool
	// Points 本次**实际新增**的积分（Granted 时才非 0）。
	Points int
	// Status 上游原始状态串（"claimed" / "unclaimed" / ...）。
	Status string
	// Balance 签到后的最新余额（尽力而为，失败不影响签到结果）。
	Balance *Balance
}

// Checkin 每日签到。
//
// ── 实现要点 ─────────────────────────────────────────────────────
//
// 用 GET /office/v3/setting_info，**带桌面端头**（每日发放只认 desktop-windows；
// 移动端头也能领，但额度可能不同，这里统一走桌面端）。
//
// 幂等语义：上游按 business_date 判重。已领时 status == "claimed" 且本次不加分。
// 所以「签到成功」不能靠 HTTP 200 判断 —— 必须看 status 是否从 unclaimed 变
// claimed。这里用「调之前的状态」对比「调之后的状态」，只有真的变化才算 Granted。
//
// 为什么不做成「先查后领两次调用」：setting_info 本身就是查询+发放一体的，
// 查完再领等于同一次调用。所以记一次调用即可，靠 status 判定。
func (c *Client) Checkin(ctx context.Context, token string) (*CheckinResult, error) {
 // ★3.81 关键修正：Granted 的判定。
 //
 // 原实现写的是 Granted = (status == "claimed") —— 这是**错的**。
 // 上游语义是：
 //
 //   status == "claimed"  → **今天已经领过**（可能刚领，也可能几小时前领的）
 //   status != "claimed"  → 今天还没领
 //
 // 所以 "claimed" 本身**不能**证明「本次调用发放了积分」。原实现导致：
 // 用户点签到 → 回「已发放积分」→ 但余额一分没涨 → 看起来「签到没生效」。
 //
 // 正确做法：**签到前后各读一次余额，用差值判定**。
 // 该接口本身有幂等副作用（按 business_date 发放），所以：
 //   差额 > 0  → 本次真的发了（Granted=true，Points=差额）
 //   差额 == 0 → 今天早就领过（Already=true）
 //   差额 < 0  → 期间有对话消耗（签到仍成功，但算不出新增）
 //
 // 代价是多一次 balance 请求 —— 值得：余额是用户唯一能核对的数字，
 // 算错它会直接摧毁「签到能用」的信任。

 // ① 签前余额
 var before int
 var hadBefore bool
 if b, err := c.FetchBalance(ctx, token); err == nil && b != nil {
 before, hadBefore = b.Available, true
 }

 // ② 触发发放
 data, err := c.call(ctx, http.MethodGet, PathDaily, token, ClientPlatformDesktop, ClientVersionDesktop, nil)
 if err != nil {
 return nil, err
 }
 var w struct {
 DailyPointClaim DailyClaim `json:"daily_point_claim"`
 }
 if err := json.Unmarshal(data, &w); err != nil {
 return nil, fmt.Errorf("parse setting_info: %w", err)
 }

 res := &CheckinResult{Status: w.DailyPointClaim.Status}
 if w.DailyPointClaim.Enabled {
 res.Points = w.DailyPointClaim.Points
 }

 // ③ 签后余额 + 差值判定
 if b, err := c.FetchBalance(ctx, token); err == nil && b != nil {
 res.Balance = b
 if !hadBefore {
 res.Already = strings.EqualFold(res.Status, "claimed")
 return res, nil
 }
 delta := b.Available - before
 if delta > 0 {
 res.Granted = true
 res.Points = delta
 } else {
 res.Already = strings.EqualFold(res.Status, "claimed")
 }
 return res, nil
 }
 res.Already = strings.EqualFold(res.Status, "claimed")
 return res, nil
}

// GrantResult 首登奖励结果。
type GrantResult struct {
	Granted bool   `json:"granted"`
	Points  int    `json:"points"`
	Name    string `json:"name"`
}

// DesktopGrant 桌面端首登奖励（一次性）。
func (c *Client) DesktopGrant(ctx context.Context, token string) (*GrantResult, error) {
	return c.grant(ctx, token, PathDesktopGrant, ClientPlatformDesktop, ClientVersionDesktop)
}

// MobileGrant 移动端首登奖励（一次性）。
//
// ★移动端奖励**只认** app-android：用 app-ios 或 h5 的标识会返回
// granted:false，看起来像"已经领过"，实际是平台不受理。
func (c *Client) MobileGrant(ctx context.Context, token string) (*GrantResult, error) {
	return c.grant(ctx, token, PathMobileGrant, ClientPlatformMobile, ClientVersionMobile)
}

func (c *Client) grant(ctx context.Context, token, url, platform, version string) (*GrantResult, error) {
	data, err := c.call(ctx, http.MethodPost, url, token, platform, version, map[string]any{})
	if err != nil {
		return nil, err
	}
	var w struct {
		Granted bool `json:"granted"`
		Popup   struct {
			Points      int    `json:"points"`
			DisplayName string `json:"display_name"`
		} `json:"popup"`
	}
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, fmt.Errorf("parse grant: %w", err)
	}
	return &GrantResult{Granted: w.Granted, Points: w.Popup.Points, Name: w.Popup.DisplayName}, nil
}

// CheckinSummary 一键签到汇总（面板一键签到 + 调度器 CheckinOne 共用）。
//
// 三步都做：每日发放 + 桌面首登 + 移动首登。任一成功即算整体成功 ——
// 因为首登奖励是一次性的，老账号必然 already，不该让整体显示失败。
type CheckinSummary struct {
	// OK 至少有一项动作成功。
	OK bool
	// Already 今天已经领过（没有新增积分）。
	Already bool
	// GrantedPoints 本次新增积分总和。
	GrantedPoints int
	// Detail 各子步骤的结果描述（给面板展示）。
	Detail map[string]string
	// Balance 最新余额。
	Balance *Balance
	// Err 全部失败时的错误。
	Err error
}

// CheckinAll 执行完整签到链。
func (c *Client) CheckinAll(ctx context.Context, token string) *CheckinSummary {
	sum := &CheckinSummary{Detail: map[string]string{}}

	daily, derr := c.Checkin(ctx, token)
	before := 0
	if daily != nil && daily.Balance != nil {
		// Checkin 里已读完余额，但那已经是"领之后"的；这里用 Points 兜底。
		before = daily.Balance.Available
	}
	if derr != nil {
		sum.Detail["daily"] = "失败：" + derr.Error()
	} else {
		sum.OK = true
		if daily.Granted {
			sum.GrantedPoints += daily.Points
			sum.Detail["daily"] = fmt.Sprintf("已发放 %d 积分", daily.Points)
		} else {
			sum.Already = true
			sum.Detail["daily"] = "今天已签到（状态 " + daily.Status + "）"
		}
		_ = before
	}

	// 首登奖励：两个都试，互不影响。
	if g, err := c.DesktopGrant(ctx, token); err != nil {
		sum.Detail["desktop"] = "失败：" + err.Error()
	} else if g.Granted {
		sum.OK = true
		sum.GrantedPoints += g.Points
		sum.Detail["desktop"] = fmt.Sprintf("首登奖励 +%d", g.Points)
	} else {
		sum.Detail["desktop"] = "已领过"
	}
	if g, err := c.MobileGrant(ctx, token); err != nil {
		sum.Detail["mobile"] = "失败：" + err.Error()
	} else if g.Granted {
		sum.OK = true
		sum.GrantedPoints += g.Points
		sum.Detail["mobile"] = fmt.Sprintf("首登奖励 +%d", g.Points)
	} else {
		sum.Detail["mobile"] = "已领过"
	}

	// 最后统一读一次余额（签到 + 首登可能都加了分，中途读的是中间态）。
	if b, err := c.FetchBalance(ctx, token); err == nil {
		sum.Balance = b
	} else if !sum.OK {
		sum.Err = err
	}
	if !sum.OK && sum.Err == nil && derr != nil {
		sum.Err = derr
	}
	return sum
}
