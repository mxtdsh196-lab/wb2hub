package lobsterai

// websession.go网页版 session的自动换发（3.85）。
//
// ──它解决什么 ──
//
//桌面客户端的 accessToken存在客户端 SQLite，**没有电脑就拿不到**。
//网页版 portal用 cookie lobsterai_web_session，同样能调全部业务接口
// （profile / models / proxy chat实测均200）。
//
//问题是它30天过期，且没有 Bearer续期接口（/api/auth/refresh要 refreshToken）。
//
// ──实测换发链（2026-12-13逐请求验证 +用户抓包对照）──
//
//① POST /api/urs/exchange?cf=7&app=web&product=DICT&tp=urs-phone-web
// Cookie: NTES_YD_SESS
// →200，下发 DICT_SESS / DICT_PERS / DICT_LOGIN / DICT_UT
//
//② POST /api/auth/callback
// Cookie: NTES_YD_SESS +①下发的 DICT_*
// Body: {"source":"portal","username":"19883501739"}
// →200，set-cookie: lobsterai_web_session=...; Max-Age=2592000（30天）
//
//只要网易通行证 NTES_YD_SESS有效，就能无限换发 ——用户给一次即可。

import (
 "context"
 "encoding/json"
 "fmt"
 "io"
 "net/http"
 "strings"
 "time"
)

const (
 PathUrsExchange = ServerBase + "/api/urs/exchange?cf=7&app=web&product=DICT&tp=urs-phone-web"
 PathAuthCallback = ServerBase + "/api/auth/callback"
 WebSessionCookieName = "lobsterai_web_session"
 UrsSessionCookieName = "NTES_YD_SESS"
 // WebSessionTTL上游 Max-Age=2592000（30天），减1天做安全边际。
 WebSessionTTL =29 *24 * time.Hour
)

type WebSession struct {
 Value string
 ExpiresAt time.Time
 YID string
 Username string
}

func (s *WebSession) CookieString() string {
 return WebSessionCookieName + "=" + s.Value
}

type cookieJar map[string]string

func (j cookieJar) header() string {
 if len(j) ==0 { return "" }
 parts := make([]string,0, len(j))
 for k, v := range j { parts = append(parts, k+"="+v) }
 return strings.Join(parts, "; ")
}

func (j cookieJar) absorb(resp *http.Response) {
 for _, c := range resp.Header.Values("Set-Cookie") {
 pair := c
 if i := strings.IndexByte(pair, ';'); i >=0 { pair = pair[:i] }
 k, v, ok := strings.Cut(pair, "=")
 k, v = strings.TrimSpace(k), strings.TrimSpace(v)
 if !ok || k == "" { continue }
 if v == "" { delete(j, k); continue }
 j[k] = v
 }
}

func NormalizeUrsCookie(raw string) string {
 s := strings.TrimSpace(raw)
 if s == "" { return "" }
 if strings.Contains(s, UrsSessionCookieName+"=") { return s }
 return UrsSessionCookieName + "=" + s
}

// usernameFromCookies从 P_INFO解析手机号。
//
// P_INFO=<手机号>|<ts>|1|lobsterai|...
//取竖线第一段。解析不到返回空串（上游允许省略）。
func usernameFromCookies(cookie string) string {
 for _, seg := range strings.Split(cookie, ";") {
 seg = strings.TrimSpace(seg)
 k, v, ok := strings.Cut(seg, "=")
 if !ok || strings.TrimSpace(k) != "P_INFO" { continue }
 if i := strings.IndexByte(v, '|'); i >0 { return strings.TrimSpace(v[:i]) }
 return strings.TrimSpace(v)
 }
 return ""
}

func ursHeaders() http.Header {
 h := http.Header{}
 h.Set("Accept", "application/json")
 h.Set("Content-Type", "application/json")
 h.Set("Origin", "https://lobsterai.youdao.com")
 h.Set("Referer", "https://lobsterai.youdao.com/portal")
 h.Set("User-Agent", "Mozilla/5.0 (Linux; Android15) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36")
 return h
}

func readLimited(r io.Reader, n int64) []byte {
 b, _ := io.ReadAll(io.LimitReader(r, n))
 return b
}

// RefreshWebSession用网易通行证换新 session。
func (c *Client) RefreshWebSession(ctx context.Context, ursCookie string) (*WebSession, error) {
 urs := NormalizeUrsCookie(ursCookie)
 if urs == "" { return nil, fmt.Errorf("缺少 %s", UrsSessionCookieName) }
 username := usernameFromCookies(urs)

 jar := cookieJar{}
 for _, seg := range strings.Split(urs, ";") {
 k, v, ok := strings.Cut(strings.TrimSpace(seg), "=")
 if ok && strings.TrimSpace(k) != "" { jar[strings.TrimSpace(k)] = strings.TrimSpace(v) }
 }

 //① exchange
 req1, err := http.NewRequestWithContext(ctx, http.MethodPost, PathUrsExchange, nil)
 if err != nil { return nil, err }
 req1.Header = ursHeaders()
 req1.Header.Set("Content-Length", "0")
 req1.Header.Set("Cookie", jar.header())
 resp1, err := c.httpClient().Do(req1)
 if err != nil { return nil, fmt.Errorf("urs/exchange: %w", err) }
 jar.absorb(resp1)
 b1 := readLimited(resp1.Body,1<<20)
 resp1.Body.Close()
 if resp1.StatusCode != http.StatusOK {
 return nil, fmt.Errorf("urs/exchange %d: %s", resp1.StatusCode, clip(string(b1),160))
 }

 //② callback（body格式按抓包实测）
 payload := map[string]string{"source": "portal"}
 if username != "" { payload["username"] = username }
 pj, _ := json.Marshal(payload)
 req2, err := http.NewRequestWithContext(ctx, http.MethodPost, PathAuthCallback, strings.NewReader(string(pj)))
 if err != nil { return nil, err }
 req2.Header = ursHeaders()
 req2.Header.Set("Cookie", jar.header())
 resp2, err := c.httpClient().Do(req2)
 if err != nil { return nil, fmt.Errorf("auth/callback: %w", err) }
 before := jar[WebSessionCookieName]
 jar.absorb(resp2)
 b2 := readLimited(resp2.Body,1<<20)
 resp2.Body.Close()

 sess := jar[WebSessionCookieName]
 if sess == "" || sess == before {
 return nil, fmt.Errorf("callback未下发新 %s（通行证可能失效）: %s",
 WebSessionCookieName, clip(string(b2),160))
 }

 out := &WebSession{Value: sess, ExpiresAt: time.Now().Add(WebSessionTTL), Username: username}
 var env struct {
 Data struct {
 YID string `json:"yid"`
 Username string `json:"username"`
 } `json:"data"`
 }
 if json.Unmarshal(b2, &env) == nil {
 out.YID = env.Data.YID
 if out.Username == "" { out.Username = env.Data.Username }
 }
 return out, nil
}

func clip(s string, n int) string {
 s = strings.TrimSpace(s)
 if len(s) <= n { return s }
 return s[:n] + "..."
}

// httpClient复用 Client传输层。★必须走 hc()（androidtls）：Android根证书池为空，
//用 http.DefaultClient会报 x509 unknown authority ——实测撞过。
func (c *Client) httpClient() *http.Client { return c.hc() }


// PathAuthStatus网页版登录态探针。
const PathAuthStatus = ServerBase + "/api/auth/status"

// CheckWebSession用 session cookie反查登录态（失败即 session失效）。
//
//返回的字符串形如 "ACTIVE/198****1739"，用于日志与面板展示。
func (c *Client) CheckWebSession(ctx context.Context, cookie string) (string, error) {
 req, err := http.NewRequestWithContext(ctx, http.MethodGet, PathAuthStatus, nil)
 if err != nil { return "", err }
 req.Header = ursHeaders()
 req.Header.Set("Cookie", cookie)
 resp, err := c.httpClient().Do(req)
 if err != nil { return "", err }
 raw := readLimited(resp.Body,1<<20)
 resp.Body.Close()
 if resp.StatusCode != http.StatusOK {
 return "", fmt.Errorf("auth/status %d: %s", resp.StatusCode, clip(string(raw),120))
 }
 var env struct {
 Code int `json:"code"`
 Message string `json:"message"`
 Data struct {
 Username string `json:"username"`
 AccountAccess struct {
 State string `json:"state"`
 } `json:"accountAccess"`
 } `json:"data"`
 }
 if err := json.Unmarshal(raw, &env); err != nil {
 return "", fmt.Errorf("auth/status解析失败: %w", err)
 }
 if env.Code !=0 {
 return "", fmt.Errorf("auth/status code=%d msg=%s", env.Code, env.Message)
 }
 return env.Data.AccountAccess.State + "/" + env.Data.Username, nil
}
