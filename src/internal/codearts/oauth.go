package codearts

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// IAM OAuth PKCE + DPoP（对齐上游 oauth.ts）。
const (
	ClientID          = "codearts-agent"
	RedirectPath      = "/oauth/callback"
	GrantAuthCode     = "authorization_code"
	GrantRefreshToken = "refresh_token"
)

// PkcePair PKCE 配对：verifier + S256 挑战。
type PkcePair struct {
	CodeVerifier  string `json:"code_verifier"`
	CodeChallenge string `json:"code_challenge"`
}

// GeneratePkcePair verifier 随机 48 字节 base64url，challenge 为 S256。
func GeneratePkcePair() PkcePair {
	buf := make([]byte, 48)
	rand.Read(buf)
	verifier := base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(verifier))
	return PkcePair{CodeVerifier: verifier, CodeChallenge: base64.RawURLEncoding.EncodeToString(sum[:])}
}

// DpopKeyPair ES256（P-256）DPoP JWK 密钥对。私钥 JWK 持久化，公钥可从 x/y 重建。
type DpopKeyPair struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
	D   string `json:"d"`
}

// GenerateDpopKeyPair 生成 ES256 P-256 密钥对（JWK 形式，base64url 无填充）。
func GenerateDpopKeyPair() (*DpopKeyPair, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("codearts: generate dpop key: %w", err)
	}
	pad := func(b *big.Int) string {
		raw := b.Bytes()
		if len(raw) < 32 {
			padded := make([]byte, 32)
			copy(padded[32-len(raw):], raw)
			return base64.RawURLEncoding.EncodeToString(padded)
		}
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return &DpopKeyPair{
		Kty: "EC", Crv: "P-256",
		X: pad(priv.X), Y: pad(priv.Y), D: pad(priv.D),
	}, nil
}

// SignDpopJws 用持久化私钥签发 dpop+jwt JWS（htm=HTTP 方法，htu=完整 URL）。
// 纯标准库实现（对齐上游 jose SignJWT 输出：ES256 + typ dpop+jwt + jwk 公钥头）。
func SignDpopJws(k *DpopKeyPair, htm, htu string) (string, error) {
	priv, err := k.privateKey()
	if err != nil {
		return "", err
	}
	header := fmt.Sprintf(`{"alg":"ES256","typ":"dpop+jwt","jwk":{"kty":"EC","crv":"P-256","x":%q,"y":%q}}`, k.X, k.Y)
	now := time.Now().Unix()
	jti := make([]byte, 32)
	rand.Read(jti)
	payload := fmt.Sprintf(`{"htm":%q,"htu":%q,"iat":%d,"jti":%q}`, htm, htu, now, hex.EncodeToString(jti))

	h64 := base64.RawURLEncoding.EncodeToString([]byte(header))
	p64 := base64.RawURLEncoding.EncodeToString([]byte(payload))
	digest := sha256.Sum256([]byte(h64 + "." + p64))
	// ★ ES256 的 JWS 签名必须是 **raw R||S（各 32 字节、共 64 字节）**，
	// 不能用 ASN.1/DER 编码（ecdsa.SignASN1 的输出）。
	//
	// 这是「华为云登录失败 HTTP 400 STS5.1804」的根因：
	// RFC 7515 §3.4 规定 ES256 的签名段是 base64url(R || S)，定长 64 字节；
	// 而 SignASN1 产出的是 `30 len 02 r 02 s` 的 DER 结构，长度随 r/s 的
	// 数值大小在 70~72 之间浮动。华为云 STS 用标准 JOSE 库验签，
	// 长度不是 64 就直接判「proof 格式非法」。
	//
	// 迷惑性极强：DER 长度是浮动的，偶尔会与"看起来正常"的长度撞上，
	// 于是表现为"有时候能登进去、有时候不能"—— 很难归因到签名格式。
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		return "", fmt.Errorf("codearts: sign dpop: %w", err)
	}
	// 定长补齐：r/s 的字节长度可能不足 32（高位为 0 时），必须左填零。
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return h64 + "." + p64 + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// privateKey 从 JWK 重建 ECDSA 私钥。
func (k *DpopKeyPair) privateKey() (*ecdsa.PrivateKey, error) {
	if k.Kty != "EC" || k.Crv != "P-256" || k.D == "" {
		return nil, fmt.Errorf("codearts: invalid dpop jwk")
	}
	d, err := base64.RawURLEncoding.DecodeString(k.D)
	if err != nil {
		return nil, fmt.Errorf("codearts: decode dpop d: %w", err)
	}
	priv := new(ecdsa.PrivateKey)
	priv.D = new(big.Int).SetBytes(d)
	priv.PublicKey.Curve = elliptic.P256()
	priv.PublicKey.X, priv.PublicKey.Y = priv.PublicKey.Curve.ScalarBaseMult(priv.D.Bytes())
	return priv, nil
}

// tokenRequest STS /v1/oauth2/tokens 请求体（换取所需字段）。
type tokenRequest struct {
	ClientID     string `json:"-"`
	Code         string `json:"-"`
	CodeVerifier string `json:"code_verifier"`
	GrantType    string `json:"grant_type"`
	RefreshToken string `json:"refresh_token,omitempty"`
	RedirectURI  string `json:"redirect_uri,omitempty"`
}

// tokenResponse /v1/oauth2/tokens 响应体。
type tokenResponse struct {
	Credentials struct {
		AccessKeyID     string `json:"access_key_id"`
		SecretAccessKey string `json:"secret_access_key"`
		SecurityToken   string `json:"security_token"`
		Expiration      string `json:"expiration"`
	} `json:"credentials"`
	RefreshToken string `json:"refresh_token"`
	Error        string `json:"error"`
	ErrorCode    string `json:"error_code"`
	ErrorMsg     string `json:"error_msg"`
}

// RefreshTokenExpiredError refresh_token 已失效（终态：停止续期，提示重新登录）。
type RefreshTokenExpiredError struct{ Msg string }

func (e *RefreshTokenExpiredError) Error() string { return e.Msg }

// IsRefreshTokenExpired 终态判定：invalid_grant / ExpiredRefreshToken / InvalidDPoPHeader
// 视为 refresh_token 已失效，避免每 10 分钟无限重试。
func IsRefreshTokenExpired(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := err.(*RefreshTokenExpiredError); ok {
		return true
	}
	return strings.Contains(err.Error(), "invalid_grant") ||
		strings.Contains(err.Error(), "ExpiredRefreshToken") ||
		strings.Contains(err.Error(), "InvalidDPoPHeader")
}

// tokenClient STS token 客户端：带 DPoP 的 POST（对齐上游 requestToken）。
type tokenClient struct {
	HTTP    *http.Client `json:"-"`
	mu      sync.Mutex   `json:"-"`
	KeyPair *DpopKeyPair `json:"-"`
}

// requestToken 向 STS 端点发起一次带 DPoP 的 token 请求。
func (t *tokenClient) requestToken(form url.Values) (*tokenResponse, error) {
	kp := t.KeyPair
	if kp == nil {
		return nil, fmt.Errorf("codearts: dpop keypair missing")
	}
	endpoint := stsTokenEndpoint()
	dpop, err := SignDpopJws(kp, "POST", endpoint)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequest("POST", endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("DPoP", dpop)
	httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := t.HTTP.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("codearts token request network error: %w", err)
	}
	defer resp.Body.Close()
	// ★ 先原样留下响应体再解析。
	//
	// 为什么：原先直接 json.Decode 到 tokenResponse，一旦响应不是预期结构
	//（比如 STS 返回的是 {"error":"...","error_description":"..."} 而不是
	// credentials 信封），解析要么失败、要么全落零值 —— 于是错误消息只剩
	// 「HTTP 400 」（两个空字符串），华为云到底在抱怨什么完全看不到。
	// 真机故障就是这样：日志只有 `HTTP 400 STS5.1804`，连 error_msg 都没了。
	// 现在无论成败都把原文留一份，并在消息里带上截断后的 body。
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var data tokenResponse
	if err := json.Unmarshal(raw, &data); err != nil {
		data = tokenResponse{}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || data.Credentials.AccessKeyID == "" {
		// 错误码优先级：error_code（华为云 STS 实际下发处）→ error → HTTP 状态。
		// 三者在不同失败形态下各有值，取第一个非空的，避免出现「HTTP 400 」这种空档。
		code := firstNonEmpty(data.ErrorCode, data.Error)
		msg := fmt.Sprintf("codearts token request failed: HTTP %d code=%s error=%s error_msg=%s body=%s",
			resp.StatusCode, orDash(code), orDash(data.Error), orDash(data.ErrorMsg),
			truncateBody(raw))
		if IsRefreshTokenExpired(fmt.Errorf("%s %s", data.Error, data.ErrorCode)) {
			return nil, &RefreshTokenExpiredError{Msg: msg}
		}
		return nil, fmt.Errorf("%s", msg)
	}
	return &data, nil
}

// firstNonEmpty 返回第一个非空字符串。
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// orDash 空字符串显示为 "-"，避免日志里出现连续空档看不出是"没这个字段"。
func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

// truncateBody 截断响应体用于日志（单行、限长，避免刷屏）。
func truncateBody(raw []byte) string {
	s := strings.TrimSpace(string(raw))
	s = strings.ReplaceAll(s, "\n", " ")
	if s == "" {
		return "-"
	}
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}