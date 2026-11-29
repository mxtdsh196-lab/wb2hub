package monkeycode

// client.go REST端点封装（Cookie鉴权）。
//
//所有请求都要带 Cookie头；两站路径相同，用 Credential.Base区分 .com/.net。
//错误分诊：401/403→ErrSessionDead；10811→ErrTaskBusy；其余按状态码。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"workbuddy2api/internal/androidtls"
)

// Credential一个 MonkeyCode账号。
type Credential struct {
	// Base站点根（HostCN / HostIntl）。
	Base string `json:"base"`
	// Cookie完整 Cookie串（含名=值）：`monkeycode_ai_session=...`。
	Cookie string `json:"cookie"`
	// UID上游用户 id（status.data.user.id）。
	UID string `json:"uid,omitempty"`
	// Nickname面板显示名。
	Nickname string `json:"nickname,omitempty"`
	// Email用于 password-login自动续期。
	Email string `json:"email,omitempty"`
	// Password仅用于"Cookie失效后自动换新会话"，与 Cookie同为敏感信息，
	// 落盘时整段存在 auth文件的 monkeycode字段里（与 qoder/minimax同模式）。
	Password string `json:"password,omitempty"`
	// ImageID任务用的 devbox镜像（建任务必填）。空则运行时自动挑第一个。
	ImageID string `json:"image_id,omitempty"`
	// Balance上次读到的余额（单位：0.001积分，上游原文）。
	Balance int64 `json:"balance,omitempty"`
	// DailyTokenLimit上游下发的"每日token额度"（basic账号实测恒0）。
	DailyTokenLimit int64 `json:"daily_token_limit,omitempty"`
}

// BaseOrDefault空 Base回落国内站。
func (c Credential) BaseOrDefault() string {
	if strings.TrimSpace(c.Base) != "" {
		return strings.TrimRight(c.Base, "/")
	}
	return HostCN
}

// Client上游客户端。零值可用。
type Client struct {
	HTTP *http.Client
	Now  func() time.Time
}

func (c *Client) hc() *http.Client {
	if c != nil && c.HTTP != nil {
		return c.HTTP
	}
	return sharedHTTP
}

// sharedHTTP带 Android根证书池的客户端（裸 &http.Client{}在 Android上必炸，
// 本项目有保护性测试拦截）。
var sharedHTTP = &http.Client{Timeout: 60 * time.Second, Transport: newTransport()}

func newTransport() *http.Transport {
	tr := androidtls.NewTransport()
	tr.MaxIdleConns = 32
	tr.MaxIdleConnsPerHost = 8
	tr.IdleConnTimeout = 90 * time.Second
	tr.ResponseHeaderTimeout = 180 * time.Second
	return tr
}

// ErrorResp上游业务错误信封。
type ErrorResp struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// doJSON发一次请求并把响应体交回（业务码非0时返回 *Error）。
func (c *Client) doJSON(ctx context.Context, cred Credential, method, path string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, cred.BaseOrDefault()+path, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cookie", cred.Cookie)
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.hc().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return resp.StatusCode, raw, &Error{Kind: ErrSessionDead, Status: resp.StatusCode, Msg: snippet(raw)}
	}
	if resp.StatusCode >= 400 {
		kind := ErrClient
		switch {
		case resp.StatusCode == http.StatusTooManyRequests:
			kind = ErrSoftRate
		case resp.StatusCode >= 500:
			kind = ErrServer
		}
		return resp.StatusCode, raw, &Error{Kind: kind, Status: resp.StatusCode, Msg: snippet(raw)}
	}
	var er ErrorResp
	if json.Unmarshal(raw, &er) == nil && er.Code != 0 {
		kind := ErrClient
		switch er.Code {
		case CodeTaskBusy:
			kind = ErrTaskBusy
		}
		return resp.StatusCode, raw, &Error{Kind: kind, Status: resp.StatusCode, Msg: er.Message}
	}
	return resp.StatusCode, raw, nil
}

const userAgent = "Mozilla/5.0 (Linux; Android14; PJD110) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/139.0.0.0 Mobile Safari/537.36"

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}

// User账号信息（status.data.user）。
type User struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Role  string `json:"role"`
}

// FetchStatus读当前会话对应的用户。
func (c *Client) FetchStatus(ctx context.Context, cred Credential) (*User, error) {
	_, raw, err := c.doJSON(ctx, cred, "GET", EpStatus, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Data struct {
			User User `json:"user"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("monkeycode: status响应非 JSON: %s", snippet(raw))
	}
	return &out.Data.User, nil
}

// Wallet钱包。
type Wallet struct {
	Balance           int64 `json:"balance"`
	DailyTokenBalance int64 `json:"daily_token_balance"`
	DailyTokenLimit   int64 `json:"daily_token_limit"`
}

// FetchWallet读钱包（单位：0.001积分）。
func (c *Client) FetchWallet(ctx context.Context, cred Credential) (*Wallet, error) {
	_, raw, err := c.doJSON(ctx, cred, "GET", EpWallet, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Data Wallet `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("monkeycode: wallet响应非 JSON: %s", snippet(raw))
	}
	return &out.Data, nil
}

// Model平台可用模型。
type Model struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	AccessLevel  string `json:"access_level"`
	IsFree       bool   `json:"is_free"`
	InputPrice   int64  `json:"input_price"`
	SupportImage bool   `json:"support_image"`
	IsHidden     bool   `json:"is_hidden"`
}

// FetchModels列可用模型。
//
// ★注意：列表里的模型**不代表账号真的能用**。实测 basic账号传非
// `monkeycode-basic/*`的模型不报错，而是在流内 `llm_call_retry:模型不存在或无权访问`。
// 所以网关对外只声明账号**实际可跑**的那一档（见 UsableModels）。
func (c *Client) FetchModels(ctx context.Context, cred Credential) ([]Model, error) {
	_, raw, err := c.doJSON(ctx, cred, "GET", EpModelsAvailable, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Data []Model `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("monkeycode: models响应非 JSON: %s", snippet(raw))
	}
	return out.Data, nil
}

// FetchImages列 devbox镜像。
func (c *Client) FetchImages(ctx context.Context, cred Credential) ([]string, error) {
	_, raw, err := c.doJSON(ctx, cred, "GET", EpImages, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Data struct {
			Images []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"images"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("monkeycode: images响应非 JSON: %s", snippet(raw))
	}
	ids := make([]string, 0, len(out.Data.Images))
	for _, im := range out.Data.Images {
		if im.ID != "" {
			ids = append(ids, im.ID)
		}
	}
	return ids, nil
}

// Task创建任务的最小出站体。字段名与后端 domain.CreateTaskReq一致。
type TaskRequest struct {
	Content  string         `json:"content"`
	HostID   string         `json:"host_id"`
	ImageID  string         `json:"image_id"`
	ModelID  string         `json:"model_id"`
	Repo     map[string]any `json:"repo"`
	Resource struct {
		Core   int   `json:"core"`
		Memory int64 `json:"memory"`
		Life   int64 `json:"life"`
	} `json:"resource"`
	CliName  string `json:"cli_name"`
	TaskType string `json:"task_type"`
}

// CreateTask建任务，返回 task_id。
func (c *Client) CreateTask(ctx context.Context, cred Credential, modelID, imageID, content string) (string, error) {
	if imageID == "" {
		imageID = cred.ImageID
	}
	req := TaskRequest{
		Content:  content,
		HostID:   PublicHostID,
		ImageID:  imageID,
		ModelID:  modelID,
		Repo:     map[string]any{},
		CliName:  CliName,
		TaskType: TaskTypeDevelop,
	}
	// public_host的 life上限3小时（后端有硬校验）。
	req.Resource.Core = 1
	req.Resource.Memory = 1 << 30
	req.Resource.Life = 1800
	_, raw, err := c.doJSON(ctx, cred, "POST", EpTasks, &req)
	if err != nil {
		return "", err
	}
	var out struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("monkeycode: tasks响应非 JSON: %s", snippet(raw))
	}
	if out.Data.ID == "" {
		return "", fmt.Errorf("monkeycode:建任务未返回 id: %s", snippet(raw))
	}
	return out.Data.ID, nil
}

// StopTask停止任务（10811时为必需动作）。
func (c *Client) StopTask(ctx context.Context, cred Credential, taskID string) error {
	_, _, err := c.doJSON(ctx, cred, "PUT", EpTasksStop, map[string]any{"id": taskID})
	return err
}

// TaskBrief任务列表条目。
type TaskBrief struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Content string `json:"content"`
}

// ListTasks列最近任务（用于处理"任务槽被占"）。
func (c *Client) ListTasks(ctx context.Context, cred Credential, page, size int) ([]TaskBrief, error) {
	path := EpTasks + "?page=" + itoa(page) + "&page_size=" + itoa(size)
	_, raw, err := c.doJSON(ctx, cred, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Data struct {
			Tasks []TaskBrief `json:"tasks"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("monkeycode: tasks列表非 JSON: %s", snippet(raw))
	}
	return out.Data.Tasks, nil
}

// itoa小工具（避免为拼 query引入 strconv的调用点分散）。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// ClearTaskSlot尽力停掉 processing/running的任务。
//
// ★为什么必须有：MonkeyCode**一次只能跑一个任务**，已有在跑时建任务返回
// code=10811。网关是无状态的、多请求并发，一旦上一个流断开（客户端断连/
// 超时）而上游任务没结束，后续所有请求都会撞10811——表现为"这个号彻底用不了"，
// 实际上只要 stop掉就好。这里把这一步自动化。
func (c *Client) ClearTaskSlot(ctx context.Context, cred Credential) (stopped int) {
	tasks, err := c.ListTasks(ctx, cred, 1, 10)
	if err != nil {
		return 0
	}
	for _, t := range tasks {
		switch strings.ToLower(t.Status) {
		case "processing", "running", "pending", "queued":
			if err := c.StopTask(ctx, cred, t.ID); err == nil {
				stopped++
			}
		}
	}
	return stopped
}
func (c *Client) CheckinStatus(ctx context.Context, cred Credential) (bool, error) {
	_, raw, err := c.doJSON(ctx, cred, "GET", EpCheckin, nil)
	if err != nil {
		return false, err
	}
	var out struct {
		Data struct {
			CheckedIn bool `json:"checked_in"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return false, fmt.Errorf("monkeycode: checkin状态非 JSON: %s", snippet(raw))
	}
	return out.Data.CheckedIn, nil
}

// Checkin执行签到（需 captcha_token）。
func (c *Client) Checkin(ctx context.Context, cred Credential, captchaToken string) error {
	_, raw, err := c.doJSON(ctx, cred, "POST", EpCheckin, map[string]any{"captcha_token": captchaToken})
	if err != nil {
		return err
	}
	var out struct {
		Data struct {
			CheckedIn bool `json:"checked_in"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("monkeycode: checkin响应非 JSON: %s", snippet(raw))
	}
	if !out.Data.CheckedIn {
		return fmt.Errorf("monkeycode:签到未被接受: %s", snippet(raw))
	}
	return nil
}

// SolveCaptcha跑完整 PoW流程，返回 captcha_token。
//
// 两步：challenge（断言 c>0、token非空）→本地解 → redeem（断言 success）。
func (c *Client) SolveCaptcha(ctx context.Context, cred Credential) (string, error) {
	_, raw, err := c.doJSON(ctx, cred, "POST", EpCaptchaChallenge, nil)
	if err != nil {
		return "", err
	}
	var ch CaptchaChallenge
	if err := json.Unmarshal(raw, &ch); err != nil {
		return "", fmt.Errorf("monkeycode: challenge非 JSON: %s", snippet(raw))
	}
	if ch.Token == "" || ch.Challenge.C <= 0 {
		return "", fmt.Errorf("monkeycode: challenge缺字段: %s", snippet(raw))
	}
	sols := Solve(&ch)
	_, raw2, err := c.doJSON(ctx, cred, "POST", EpCaptchaRedeem, map[string]any{
		"token":     ch.Token,
		"solutions": sols,
	})
	if err != nil {
		return "", err
	}
	var rd struct {
		Success bool   `json:"success"`
		Token   string `json:"token"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw2, &rd); err != nil {
		return "", fmt.Errorf("monkeycode: redeem非 JSON: %s", snippet(raw2))
	}
	if !rd.Success || rd.Token == "" {
		return "", fmt.Errorf("monkeycode:验证码未通过: %s", rd.Message)
	}
	return rd.Token, nil
}

// LoginResult password-login的产物。
type LoginResult struct {
	Cookie string
}

// PasswordLogin用"邮箱+密码+captcha_token"换一个全新会话。
//
// ★这是本域唯一的"续期"手段：Cookie是服务端 Redis session、固定 TTL不滑动、
// 没有 refresh端点。成功时上游通过 Set-Cookie下发新的 monkeycode_ai_session。
func (c *Client) PasswordLogin(ctx context.Context, base, email, password, captchaToken string) (string, error) {
	body := map[string]any{
		"email":    email,
		"password": password,
	}
	if captchaToken != "" {
		body["captcha_token"] = captchaToken
	}
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(base, "/")+EpPasswordLogin, bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.hc().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return "", &Error{Kind: ErrSessionDead, Status: resp.StatusCode, Msg: snippet(raw)}
	}
	for _, ck := range resp.Cookies() {
		if ck.Name == CookieName && ck.Value != "" {
			return CookieName + "=" + ck.Value, nil
		}
	}
	// 有些部署不在 Set-Cookie里回，而在 body的 data.cookie里。
	var out struct {
		Data struct {
			Cookie  string `json:"cookie"`
			Session string `json:"session"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &out) == nil {
		v := out.Data.Cookie
		if v == "" {
			v = out.Data.Session
		}
		if v != "" {
			if strings.Contains(v, "=") {
				return v, nil
			}
			return CookieName + "=" + v, nil
		}
	}
	return "", fmt.Errorf("monkeycode:登录成功但没拿到新会话: %s", snippet(raw))
}
