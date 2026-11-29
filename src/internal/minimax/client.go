package minimax

// client.go带签名的上游调用：userinfo / agent列表 / config。
//
//每个请求的构造顺序是固定的，改任何一步都会导致空 body的401：
//
//	1.取一次时钟（毫秒进 query的 unix与 yy，秒进 x-timestamp）
//	2.用**签名参数串**拼出 signURL（签到比实发多 op_ticket）
//	3.yy对 signURL摘要，x-signature对 body摘要
//	4.实际请求 realURL（签到比 signURL少 op_ticket）
//
//★"签名串"与"请求串"必须分别生成：签到接口两者不同，其余相同。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// defaultUA与真实 Web客户端一致的 Chrome UA。
const defaultUA = "Mozilla/5.0 (Windows NT10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36"

// Client上游客户端。零值可用。
type Client struct {
	HTTP *http.Client
	// Now测试注入用；nil时取 time.Now。
	Now func() time.Time
}

func (c *Client) now() time.Time {
	if c != nil && c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) hc() *http.Client {
	if c != nil && c.HTTP != nil {
		return c.HTTP
	}
	//默认走无总超时的流式客户端：本包里既有 SSE（不能有总超时）又有小 JSON，
	//用 streamClient当默认最安全——短请求的及时性由 context截止时间保证
	// （调用方都带 ctx），而不是靠 Client.Timeout。
	return StreamHTTPClient()
}

// UserInfo账号身份。
type UserInfo struct {
	RealUserID string
	Name       string
	ShortID    string
	Phone      string
	Email      string
}

// Label面板展示用名字。
func (u UserInfo) Label() string {
	switch {
	case u.Name != "":
		return u.Name
	case u.Email != "":
		return u.Email
	case u.Phone != "":
		return u.Phone
	default:
		return u.RealUserID
	}
}

// Agent上游 agent（一个账号有多个：Mavis/General/Coder…）。
type Agent struct {
	// Name就是 agent_id（纯数字串），建会话时既进 path也进 body。
	Name          string `json:"name"`
	DisplayName   string `json:"display_name"`
	AgentRole     string `json:"agent_role"`
	RootSessionID string `json:"root_session_id"`
}

// PickAgent从 agent列表里挑默认 agent。
//
// 优先 role=="mavis"（Code 界面的默认助手，也是官方 CLI 的默认入口）；
// 没有 mavis 时取第一个非空 name 的；列表为空返回 ok=false。
//
// 为什么不按名字猜：agent 的 name 是纯数字 id，只有 role 是语义字段。
func PickAgent(list []Agent) (Agent, bool) {
	var first Agent
	for _, a := range list {
		if strings.TrimSpace(a.Name) == "" {
			continue
		}
		if a.AgentRole == "mavis" {
			return a, true
		}
		if first.Name == "" {
			first = a
		}
	}
	if first.Name != "" {
		return first, true
	}
	return Agent{}, false
}

// ModelConfig上游下发的模型能力。
type ModelConfig struct {
	ModelID              string   `json:"model_id"`
	DisplayName          string   `json:"display_name"`
	ProviderID           string   `json:"provider_id"`
	ContextLimit         int64    `json:"context_limit"`
	ContextWindowOptions []int64  `json:"context_window_options"`
	SupportedVariants    []string `json:"supported_variants"`
	EffortOptions        []string `json:"effort_options"`
	DefaultEffort        string   `json:"default_effort"`
}

// Error上游错误。
type Error struct {
	Kind   ErrKind
	Status int
	Msg    string
}

func (e *Error) Error() string {
	return fmt.Sprintf("minimax %s (HTTP %d): %s", e.Kind, e.Status, e.Msg)
}

// doJSON发起一次带签名的请求并把响应解到 out。
func (c *Client) doJSON(ctx context.Context, cred Credential, host, path, body string, out any) ([]byte, error) {
	req, err := c.newSignedRequest(ctx, cred, host, path, body, false)
	if err != nil {
		return nil, err
	}
	resp, err := c.hc().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 400 {
		return raw, &Error{Kind: ClassifyHTTP(resp.StatusCode, string(raw)), Status: resp.StatusCode, Msg: truncate(string(raw), 200)}
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return raw, fmt.Errorf("minimax:响应非 JSON (HTTP %d): %s", resp.StatusCode, truncate(string(raw), 160))
		}
	}
	return raw, nil
}

// newSignedRequest构造带三签名的请求。
//
// signin=true时用签到参数集（含 op_ticket双串）。
func (c *Client) newSignedRequest(ctx context.Context, cred Credential, host, path, body string, signin bool) (*http.Request, error) {
	ts := c.now()
	ms := ts.UnixMilli()
	opts := cred.QueryOpts(signin)
	signQ, realQ := opts.SignAndRealQuery(ms)
	signURL := host + path + "?" + signQ
	realURL := host + path
	if realQ != "" {
		realURL += "?" + realQ
	}
	var rd io.Reader
	method := http.MethodGet
	if body != "" {
		rd = strings.NewReader(body)
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, realURL, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cred.AccessToken)
	req.Header.Set("x-timestamp", fmt.Sprintf("%d", ts.Unix()))
	req.Header.Set("x-signature", XSignature(ts, body))
	req.Header.Set("yy", YY(signURL, body, ts))
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("User-Agent", defaultUA)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

// FetchUserInfo读取账号真实身份（realUserID）。
//
// ★唯一能拿到 realUserID的途径：它不等于 JWT里的 user.id，也无法从令牌推导。
// 该端点特殊之处是**接受 user_id=0**（其余端点都要求真值）。
//
// 缺 realUserID的账号发任何 /minimax-cloud/请求都会被判空 body401，而401
// 会让账号被当坏号退役——所以导入账号必须先跑这一步。
func (c *Client) FetchUserInfo(ctx context.Context, cred Credential) (*UserInfo, error) {
	probe := cred
	probe.RealUserID = "0"
	var wrap struct {
		Data struct {
			UserInfo struct {
				RealUserID json.Number `json:"realUserID"`
				Name       string      `json:"name"`
				UserID     string      `json:"userID"`
				Phone      string      `json:"phone"`
				Email      string      `json:"email"`
			} `json:"userInfo"`
		} `json:"data"`
	}
	if _, err := c.doJSON(ctx, probe, cred.AgentHost(), PathUserInfo, "", &wrap); err != nil {
		return nil, err
	}
	ui := wrap.Data.UserInfo
	return &UserInfo{
		RealUserID: strings.TrimSpace(ui.RealUserID.String()),
		Name:       ui.Name,
		ShortID:    ui.UserID,
		Phone:      ui.Phone,
		Email:      ui.Email,
	}, nil
}

// FetchAgents列账号下的 agent。
func (c *Client) FetchAgents(ctx context.Context, cred Credential) ([]Agent, error) {
	var out struct {
		Agents []Agent `json:"agents"`
	}
	if _, err := c.doJSON(ctx, cred, cred.AgentHost(), PathAgentList, "", &out); err != nil {
		return nil, err
	}
	return out.Agents, nil
}

// FetchConfig读模型能力表。
func (c *Client) FetchConfig(ctx context.Context, cred Credential) ([]ModelConfig, error) {
	var out struct {
		Models []ModelConfig `json:"models"`
	}
	if _, err := c.doJSON(ctx, cred, cred.AgentHost(), PathConfig, "", &out); err != nil {
		return nil, err
	}
	return out.Models, nil
}

// ClassifyHTTP按状态码与响应体分类。
//
// 分诊要点：
// - **签名错误上游会明说** `invalid signature`（400）→ ErrClient，不罚账号
// - **空 body的401**是身份/指纹/出口问题 → ErrSessionDead（需人工介入）
// -429 → ErrSoftRate；5xx → ErrServer
func ClassifyHTTP(status int, body string) ErrKind {
	low := strings.ToLower(body)
	if strings.Contains(low, "invalid signature") {
		return ErrClient
	}
	switch {
	case status == http.StatusTooManyRequests:
		return ErrSoftRate
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return ErrSessionDead
	case status >= 500:
		return ErrServer
	case status >= 400:
		return ErrClient
	default:
		return ErrNone
	}
}

// marshalBody把结构编成紧凑 JSON。
//
// ★必须紧凑：body参与两个摘要，多一个空格就签名不符。
// SetEscapeHTML(false)避免把 <>&转成 \u003c（上游按原字节摘要）。
func marshalBody(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimRight(buf.String(), "\n"), nil
}
