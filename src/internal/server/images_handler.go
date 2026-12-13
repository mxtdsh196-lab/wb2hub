// images_handler.go OpenAI 图片接口反代（上游 = chatgpt2api）。
//
// ──为什么是反代而不是自己实现 ─────────────────────────────────────
//
// 上游 chatgpt2api 已经把「ChatGPT 网页版 → OpenAI 图片接口」这层做完了，
// 而且做对了两件很难的事：
//   · Sentinel PoW 求解（chat-requirements → proof-of-work → proof-token）
//   ·图片落到本地缓存再返回 URL（网页版回的是 file-service:// 引用，不能直用）
// 网关再实现一遍没有收益，只做**转发 + 鉴权换名**这一层。
//
// ──鉴权为什么必须换 ───────────────────────────────────────────────
//
// 客户端带来的是本网关的 key（wb2h-…），上游只认它自己的 app_key。
// 原样透传会让上游 401，而透传客户端 key 也有泄露风险 —— 所以这里一律换成
// 配置里的 images.api_key。
//
// ──一个坑（实测踩过）──────────────────────────────────────────────
//
// 上游的 /v1/files/image/{id}.png 也是走这个反代出去的（它返回的是绝对 URL
// 指向自己）。如果不把 GET 也代理，客户端拿到图就 404。所以下面 GET/POST 都接。

package server

import (
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"workbuddy2api/internal/androidtls"
)

// imagesProxy 把 /v1/images/* 与 /v1/files/* 转发到图片上游。
func (h *Handler) imagesProxy(w http.ResponseWriter, r *http.Request) {
	cfg := h.cfg.Images
	if !cfg.Enabled || strings.TrimSpace(cfg.Upstream) == "" {
		writeOpenAIError(w, http.StatusServiceUnavailable, "images_disabled",
			"图片接口未启用（config images.enabled=false 或 upstream 为空）")
		return
	}
	u, err := url.Parse(strings.TrimRight(cfg.Upstream, "/"))
	if err != nil || u.Host == "" {
		writeOpenAIError(w, http.StatusInternalServerError, "images_bad_upstream",
			"images.upstream 配置非法: "+cfg.Upstream)
		return
	}

	proxy := &httputil.ReverseProxy{
		// ★ Transport 必须显式给：ReverseProxy{Transport: nil} 会走
		//   http.DefaultTransport —— 而 Android 的静态 Go 二进制没有根证书池
		//   （见 androidtls 的说明）。现在上游默认是 http://127.0.0.1:18090 明文，
		//   所以不炸；一旦把 images.upstream 配成 https，立刻报
		//   certificate signed by unknown authority。
		//   这个函数（imagesProxyTransport）曾长期零调用点，属于接线遗漏。
		Transport: imagesProxyTransport(),
		Director: func(req *http.Request) {
			req.URL.Scheme = u.Scheme
			req.URL.Host = u.Host
			req.URL.Path = joinURLPath(u.Path, req.URL.Path)
			req.Host = u.Host
			// 客户端 key → 上游 key（不能原样透传：上游不认，且没必要让它看见）
			if k := strings.TrimSpace(cfg.APIKey); k != "" {
				req.Header.Set("Authorization", "Bearer "+k)
			} else {
				req.Header.Del("Authorization")
			}
		},
		// 生图可能几十秒才回，别让反代在中途攒缓冲
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			// 打日志而不是只回 502：上游“立刻断连”这类故障，客户端只看得到 EOF，
			// 真正原因（拒连/DNS/代理/被上游提前关闭）只在 transport 错误里。
			log.Printf("WARN: [images] proxy %s %s%s -> %s%s 失败: %v",
				r.Method, u.Host, r.URL.Path, r.Method, u.Host+u.Path, err)
			writeOpenAIError(w, http.StatusBadGateway, "images_upstream",
				"图片上游不可用（chatgpt2api 没启动？）: "+err.Error())
		},
	}
	proxy.ServeHTTP(w, r)
}

// imagesAdminProxy 把 /admin/images/* 转发到上游的 /v1/admin/*（token 池管理）。
//
// 为什么需要这一层：上游进程跑在 App 的 UID 下，**只有网关能访问它的 127.0.0.1:8080**
// （Android 的 per-UID loopback 隔离，实测过）。面板与 shell 都过不去，
// 所以由网关把管理接口代出去。
//
// 路径映射：/admin/images/tokens → /v1/admin/tokens
func (h *Handler) imagesAdminProxy(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(r.URL.Path, "/admin/images")
	r2 := r.Clone(r.Context())
	r2.URL.Path = "/v1/admin" + p
	// ★ 管理接口要用 **app_key**，不是生图那个 api_key：上游把 /v1/admin/* 和
	// /v1/images/* 分给两套密钥校验。用错会恒 401，而客户端只看到
	// 「鉴权失败（HTTP 401）」，很容易误判成网关自己的 key 配错了。
	if k := strings.TrimSpace(h.cfg.Images.AppKey); k != "" {
		r2.Header.Set("Authorization", "Bearer "+k)
	}
	h.imagesProxy(w, r2)
}


// imagesUpstreamDial 询问上游自身状态（供面板展示）。

// imagesProxyTransport 反代专用的 Transport。
//
// ★ 与全站共用的 androidtls 分开：图片上游（c2a）自己会走 18090，
// 而 c2a 到 chatgpt.com 那段由它自己拨（它的 transport 已支持 CONNECT）。
// 这里只管「网关 → 18090」这一段，本机回环，不需要代理。
func imagesProxyTransport() *http.Transport {
tr := androidtls.NewTransport()
// 回环目标不要走代理：配了 proxy 时 ProxyFunc 会把 127.0.0.1 也发出去，
// 那是错的（本机流量绕一圈代理只会更慢甚至失败）。
tr.Proxy = nil
tr.DisableKeepAlives = false
tr.MaxIdleConnsPerHost = 4
return tr
}

// joinURLPath 拼上游前缀与请求路径（两边都可能带/不带斜杠）。
func joinURLPath(base, p string) string {
	if base == "" {
		return p
	}
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(p, "/")
}