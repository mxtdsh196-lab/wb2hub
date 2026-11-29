package codearts

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync/atomic"
	"time"

	"workbuddy2api/internal/androidtls"
)

// CodeArts 登录流程（浏览器授权 → 本地回调 → 凭据落盘）。移植自上游 login.ts：
//
//	新式 IAM OAuth（默认）：
//	  portal authorize URL（PKCE + DPoP） → 浏览器完成登录 → 回调 /oauth/callback
//	  → code 换取（STS /v1/oauth2/tokens）→ 落盘凭据
//	旧 ticket 流程（portal 回退）：secret 回调 → 轮询 /snap-manager/v1/login/ticket
//
// 回调端口要求 ≥10000（真实插件要求，低端口会被 portal 拒绝）。

// 端点与逆向常量（对齐上游 login.ts）。
const (
	PortalAuthorizeBase = "https://codearts.huaweicloud.com/portal/authorize"
	PortalLoginBase     = "https://codearts.huaweicloud.com/portal/login"
	CredentialEndpoint  = "https://snap-access.cn-north-4.myhuaweicloud.com/snap-manager/v1/login/ticket"

	LoginPluginName    = "snap_AIIDE"
	LoginPluginVersion = "5.2.0"
	OAuthTheme         = "2"    // 2 = Dark（对齐 IDE activeColorTheme.kind）
	OAuthLocale        = "zh-cn"

	MinCallbackPort     = 10000
	// OAuthCallbackBudget 回调等待预算（浏览器打开 + 用户在华为云完成登录/授权）。
	//
	// 180s 对手机偏紧：要切浏览器、登录华为账号（可能含短信验证）、读授权页再确认。
	// 放宽到 15 分钟。注意：真机上「授权成功后回调被拒」的实测原因**不是**本超时
	// （用户从发起到回调未超过 3 分钟就已复现），排查方向在进程/监听存活，见
	// closeFn 与 StartedLoginFlow 的生命周期注释 —— 不要拿这个常量当替罪羊。
	OAuthCallbackBudget = 15 * time.Minute
	TicketPollAttempts  = 120               // 旧流程轮询上限（1s 间隔 = 2 分钟）

	// codeExchangeTimeout 单次 code → token 换取的上限。
	//
	// 为什么要单设：回调处理器现在是**同步**换取 token 的（必须先于 handler 返回
	// 写出重定向），而 httpc 默认 Timeout 是 60s —— STS 若半天不应答，浏览器会
	// 一直转圈、且没有失败反馈。这里给一个用户可感知的上限，超时就重定向到失败页，
	// 让用户能立刻重试，而不是干等一分钟。
	codeExchangeTimeout = 20 * time.Second
)

// BuildOAuthLoginUrl 构造新式 IAM OAuth 的 portal 授权 URL（参数完全对齐真实插件）。
// code_challenge_method 对齐真实插件 "SHA-256"（非 RFC 缩写 S256；错值会回退旧流程）。
// 注意：URL 不含 auth_callback_url——portal 仅凭 port 参数构造回调，多余参数会被
// portal 视为异常并回退旧 ticket 流程。
func BuildOAuthLoginUrl(port int, pkce PkcePair, ticketID string) string {
	return PortalAuthorizeBase +
		"?theme=" + OAuthTheme +
		"&locale=" + OAuthLocale +
		"&uri_scheme=" + ClientID +
		"&client_id=" + ClientID +
		"&port=" + strconv.Itoa(port) +
		"&code_challenge=" + pkce.CodeChallenge +
		"&code_challenge_method=SHA-256" +
		"&ticket_id=" + ticketID +
		"&plugin-name=" + LoginPluginName +
		"&plugin-version=" + LoginPluginVersion
}

// buildPortalLoginResultUrl portal 登录结果页（回调成功后 307 重定向到此页）。
func buildPortalLoginResultUrl(succeeded bool) string {
	return PortalLoginBase + "?login_succeed=" + strconv.FormatBool(succeeded) +
		"&uri_scheme=" + ClientID + "&locale=" + OAuthLocale
}

// randomHex 随机 n 字节的十六进制小写。
func randomHex(n int) string {
	buf := make([]byte, n)
	rand.Read(buf)
	return hex.EncodeToString(buf)
}

// StartedLoginFlow 已启动但尚未完成的 OAuth 登录流程（两步式登录支持）。
type StartedLoginFlow struct {
	// LoginURL 展示给用户的登录 URL。
	LoginURL string
	// Done 用户完成授权（或超时/失败）后关闭的结果通道。
	Done <-chan LoginResult
	// Port 本地回调端口（≥10000）。
	Port int
	// Close 关闭回调服务器（幂等）。
	Close func()
	// Alive 回调监听是否仍然存活。
	//
	// ★ 为什么必须有这个方法：上层用"流程对象非 nil"来表示"有进行中的登录"，
	// 但**对象在 ≠ 监听在**。监听会因超时预算耗尽、或 srv.Close() 被调用而关闭，
	// 而对象仍被引用着不放 —— 于是 /login/start 的单飞分支会把一个**已经死掉的
	// 端口**反复当成"可复用的进行中流程"返回给浏览器。
	//
	// 真机表现（视频复现）：面板显示"已有进行中的授权流程，继续复用"，
	// 用户在浏览器里**看到华为云提示"登录成功"**，回调却打向一个没人监听的
	// 端口 —— 浏览器报"网站暂时无法打开"。用户点几次都是同样结果，
	// 因为没有任何路径会让它重新起一个监听。
	Alive func() bool
}

// LoginResult 一次登录流程的结果。
type LoginResult struct {
	Credential *Credential
	Err        error
}

// pollForCredential 轮询 ticket 端点，直到收到完整凭据或尝试耗尽。
// 瞬时失败跳过，不视为致命错误。
func pollForCredential(ctx context.Context, httpc *http.Client, ticketID, secret string) (*Credential, error) {
	reqURL := CredentialEndpoint + "?ticket_id=" + ticketID + "&secret=" + secret
	for i := 0; i < TicketPollAttempts; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Second):
			}
		}
		req, err := http.NewRequestWithContext(ctx, "GET", reqURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json;charset=UTF-8")
		req.Header.Set("plugin-name", LoginPluginName)
		req.Header.Set("plugin-version", LoginPluginVersion)
		resp, err := httpc.Do(req)
		if err != nil {
			continue
		}
		if resp.StatusCode != 200 {
			resp.Body.Close()
			continue
		}
		var data ticketResponse
		err = json.NewDecoder(resp.Body).Decode(&data)
		resp.Body.Close()
		if err != nil {
			continue
		}
		if cred := parseTicketResponse(&data); cred != nil {
			return cred, nil
		}
	}
	return nil, fmt.Errorf("codearts login timed out")
}

// StartOAuthFlow 启动 OAuth 登录流程并立即返回登录 URL（不打开浏览器、不等用户）。
// 结果内置 OAuthCallbackBudget 超时；结果落定后自动关闭回调服务器。
//
// 两步式：调用方先拿 LoginURL 打开浏览器（手机上由 LoginActivity 唤起系统浏览器
// 或展示 URL 让用户复制），再自行等 Done。
//
// ★ 传入的 ctx 必须**独立于发起本次调用的 HTTP 请求**。
//
// 踩过的坑：server 侧原先传 r.Context()，而这个流程是**长生命周期**的 ——
// 调用方拿到 login_url 后请求立即返回，http.Server 随即取消 r.Context()，
// 于是用户随后在浏览器里完成授权、回调打回 127.0.0.1:{port} 时，流程所依赖的
// ctx 早已失效（旧 ticket 轮询路径直接 ctx.Err() 返回，表现为浏览器
// ERR_CONNECTION_REFUSED / 授权失败）。真机实测：完成授权只用了几秒，
// 远未触及超时，因此排除"超时"解释。
// 调用方应传 context.Background()（或带独立超时的派生 ctx），不要传请求 ctx。
func StartOAuthFlow(ctx context.Context, httpc *http.Client) (*StartedLoginFlow, error) {
	if httpc == nil {
		// ★ 必须挂 Android 根证书池（2.27 修）：本流程全程 HTTPS
		// （codearts.huaweicloud.com 的 portal / STS / snap-manager），
		// 裸 client 走 Go 默认 transport，根证书池在 Android 上为空
		// → "certificate signed by unknown authority"。
		// 实测调用方传的就是 nil（admin_codearts.go: StartOAuthFlow(ctx, nil)）。
		httpc = androidtls.NewClient(60*time.Second, nil)
	}
	// 防御：调用方若误传了已取消/会被取消的 ctx，这里兜底换成后台 ctx。
	// 宁可让"取消"语义失效（本流程本就该活到用户操作完或预算耗尽），
	// 也不能让授权在几秒后莫名失败。
	if ctx == nil || ctx.Err() != nil {
		ctx = context.Background()
	}
	ticketID := randomHex(32)
	pkce := GeneratePkcePair()
	kp, err := GenerateDpopKeyPair()
	if err != nil {
		return nil, err
	}

	done := make(chan LoginResult, 1)
	// port 先声明、后赋值：handler 闭包与 closeFn 都要用到它，
	// 而真正的端口要等 listenOnCallbackPort 返回才知道。
	var port int
	mux := http.NewServeMux()
	mux.HandleFunc(RedirectPath, func(w http.ResponseWriter, r *http.Request) {
		// ★ 回调端点必须留下进入记录。
		//
		// 为什么：真机故障里浏览器报 ERR_CONNECTION_REFUSED，但**仅凭这一条无法区分**
		//   ① 请求压根没到网关（系统/浏览器层拦了 loopback，或网关进程当时不在）
		//   ② 请求到了、但流程已失效（监听被关/端口已被回收）
		// 这两种的修法完全不同。原先这个 handler 一行日志都没有，等于把最关键的
		// 证据丢掉了 —— 排查只能靠猜（而我确实猜错过两轮）。
		// 现在无论成败都打一行，带着 query 里有没有 code/secret 一起打出来。
		log.Printf("[codearts-oauth] 收到回调 port=%d from=%s path=%s code=%v secret=%v",
			port, r.RemoteAddr, r.URL.Path,
			r.URL.Query().Get("code") != "", r.URL.Query().Get("secret") != "")
		// 旧流程回退：portal 判定 OAuth 授权不可用时以 secret+redirect 回调。
		// 对齐真实插件：立即 307 重定向到 redirect 参数，后台轮询 ticket 端点。
		if secret := r.URL.Query().Get("secret"); secret != "" {
			redirectTo := r.URL.Query().Get("redirect")
			if redirectTo == "" {
				redirectTo = buildPortalLoginResultUrl(true)
			}
			w.Header().Set("Location", redirectTo)
			w.WriteHeader(http.StatusTemporaryRedirect)
			go func() {
				cred, err := pollForCredential(ctx, httpc, ticketID, secret)
				done <- LoginResult{Credential: cred, Err: err}
			}()
			return
		}
		// 新式 OAuth：code 换取（PKCE + DPoP）。
		code := r.URL.Query().Get("code")
		if code == "" {
			log.Printf("[codearts-oauth] 回调缺少 code 与 secret（可能是健康探测或误访问）port=%d", port)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("Missing authorization code or secret"))
			return
		}
		port := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
		portNum := 0
		if tcp, ok := port.(*net.TCPAddr); ok {
			portNum = tcp.Port
		}
		form := url.Values{}
		form.Set("client_id", ClientID)
		form.Set("code", code)
		form.Set("code_verifier", pkce.CodeVerifier)
		form.Set("grant_type", GrantAuthCode)
		form.Set("redirect_uri", fmt.Sprintf("http://127.0.0.1:%d%s", portNum, RedirectPath))

		// ★★ 换取 token 必须**同步完成并当场写出重定向**，不能丢进 goroutine。
		//
		// 原代码把整个 "requestToken → Set Location → WriteHeader(307)" 包在
		// go func(){...}() 里。但 handler 一旦返回，http.Server 就认为本次响应
		// 已结束 —— 它会发出一个空的 200 OK（或复用已失效的连接状态），此后
		// goroutine 再调 w.WriteHeader 已经太晚，Go 只会打一行告警：
		//
		//   http: superfluous response.WriteHeader call from ... (login.go:238)
		//
		// 浏览器端的表现：华为云授权页确实跳转了、code 也确实送到了（这句 datalog
		// 就是证据："收到回调 ... code=true"），但浏览器拿不到那个 307 ——
		// 响应体是空的/连接提前作废，于是页面停在"网站暂时无法打开"，
		// 用户侧看起来就像"回调打空"，实则是**响应根本没写出去**。
		//
		// 正确做法与上面旧 ticket 分支一致：**同步写响应**（写出 Header 后再
		// return），异步只用于不碰 ResponseWriter 的收尾通知（写 done）。
		// 这里的取舍是浏览器要多等一次 STS 往返（通常几百毫秒），换来的是
		// 重定向目标准确反映换取结果 —— 用户看到的结果与真实结果一致。
		token, terr := exchangeCodeForToken(httpc, kp, form)
		if terr != nil {
			log.Printf("[codearts-oauth] code 换取失败 port=%d err=%v", port, terr)
			w.Header().Set("Location", buildPortalLoginResultUrl(false))
			w.WriteHeader(http.StatusTemporaryRedirect)
			// done 带缓冲（容量 1），这里不会阻塞；即便因重试已写入过，也不该卡住处理器。
			select {
			case done <- LoginResult{Err: terr}:
			default:
			}
			return
		}
		log.Printf("[codearts-oauth] code 换取成功 port=%d", port)
		w.Header().Set("Location", buildPortalLoginResultUrl(true))
		w.WriteHeader(http.StatusTemporaryRedirect)
		select {
		case done <- LoginResult{Credential: credentialFromTokenResponse(token, pkce, kp)}:
		default:
		}
	})

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	var closeOnce atomic.Int32
	ln, err := listenOnCallbackPort(srv)
	if err != nil {
		return nil, err
	}
	port = ln.Addr().(*net.TCPAddr).Port

	closed := make(chan struct{})
	closeFn := func() {
		if closeOnce.CompareAndSwap(0, 1) {
			close(closed)
			_ = srv.Close()
			// 记录关闭时刻与端口：与「收到回调」日志对照，就能判断
			// 浏览器报拒绝时到底是"关在回调之前"还是"根本没请求进来"。
			log.Printf("[codearts-oauth] 关闭回调监听 port=%d", port)
		}
	}
	go func() {
		_ = srv.Serve(ln)
	}()

	loginURL := BuildOAuthLoginUrl(port, pkce, ticketID)
	// 结果超时预算：OAuthCallbackBudget（见常量注释，15 分钟）。
	flow := &StartedLoginFlow{
		LoginURL: loginURL,
		Done:     done,
		Port:     port,
		Close:    closeFn,
		// alive = "还没被关过"。closeOnce 只在 closeFn 里被 CAS 成功后置位，
		// 而 closeFn 正是"监听已经关闭"的唯一真值来源。
		Alive: func() bool { return closeOnce.Load() == 0 },
	}
	go func() {
		select {
		case <-done:
			closeFn() // 结果落定自动关闭
		case <-time.After(OAuthCallbackBudget):
			// ★ 超时只关闭监听、**不写 done**。
			//
			// 原先这里往 done 写一条"timed out"错误：一是会关闭回调服务器（用户回来时
			// 端口已拒绝连接），二是把本次流程钉死为失败，即使授权其实马上就要回来。
			//
			// 现在只回收监听。但注意 **关掉监听后 closeOnce 就置位了，Alive() 随之变 false** ——
			// 上层（admin_codearts.go）必须据此把本流程判为失效并重建，
			// 否则会拿一个死端口反复"复用"给用户。这正是真机视频里
			// 「已有进行中的授权流程，继续复用」+ 回调打空的成因。
			closeFn()
		case <-closed:
		}
	}()
	return flow, nil
}

// tokenExchangeResult code 换取的结果（跨 goroutine 传递用）。
type tokenExchangeResult struct {
	token *tokenResponse
	err   error
}

// exchangeCodeForToken 同步执行 code → token 换取，并施加 codeExchangeTimeout 上限。
//
// 为什么包装一层超时：回调处理器现在是同步的（必须当场写出重定向），
// 而上游 httpc 的 Timeout 长达 60s。若 STS 不应答，浏览器会一直转圈，
// 用户既看不到成功也看不到失败。这里到点就返回错误，让处理器重定向到失败页 ——
// 用户能立刻重试。goroutine 本身无法取消（httpc 没有 context），但结果会被丢弃，
// 不会泄漏：它会自己随 requestToken 返回而结束，且结果 channel 带缓冲。
func exchangeCodeForToken(httpc *http.Client, kp *DpopKeyPair,
	form url.Values) (*tokenResponse, error) {
	resCh := make(chan tokenExchangeResult, 1)
	go func() {
		tc := &tokenClient{HTTP: httpc, KeyPair: kp}
		t, err := tc.requestToken(form)
		resCh <- tokenExchangeResult{token: t, err: err}
	}()
	select {
	case res := <-resCh:
		return res.token, res.err
	case <-time.After(codeExchangeTimeout):
		return nil, fmt.Errorf("code 换取超时（超过 %v）", codeExchangeTimeout)
	}
}

// listenOnCallbackPort 启动监听并确保端口 ≥10000（低端口会被 portal 拒绝）。
func listenOnCallbackPort(srv *http.Server) (net.Listener, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	if addr, ok := ln.Addr().(*net.TCPAddr); ok && addr.Port >= MinCallbackPort {
		return ln, nil
	}
	_ = ln.Close()
	// 随机 [10000, 65535] 端口重试。
	retry := MinCallbackPort + int(randomInt63n(int64(65536-MinCallbackPort)))
	return net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(retry))
}

// randomInt63n 随机 [0,n)。
func randomInt63n(n int64) int64 {
	if n <= 0 {
		return 0
	}
	buf := make([]byte, 8)
	rand.Read(buf)
	var v uint64
	for _, b := range buf {
		v = v<<8 | uint64(b)
	}
	return int64(v % uint64(n))
}

// SaveLoginResult 把登录结果落盘为 auth 文件（网关热加载自动纳入池子）。
func SaveLoginResult(result LoginResult) (string, error) {
	if result.Err != nil {
		return "", result.Err
	}
	if result.Credential == nil || !result.Credential.Usable() {
		return "", fmt.Errorf("codearts: login result credential not usable")
	}
	return SaveAuthFile(result.Credential)
}