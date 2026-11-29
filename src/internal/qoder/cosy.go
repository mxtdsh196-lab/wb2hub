// cosy.go Qoder 的 COSY 签名会话：自定义 Base64 之外的第二套自研协议。
//
// ── 三个与常规协议不同的点（逐字对照参考实现 cosy.py）───────────────
//
//  1. **鉴权不是 bearer**：`Authorization: Bearer COSY.<payload_b64>.<md5>`。
//     签名串 = md5(payload_b64 \n cosy_key \n date \n body \n path)。
//  2. **会话身份靠两段密文传递**：
//     cosy_key = base64(RSA_PKCS1v15(tempKey))
//     info     = base64(AES-128-CBC(json_sorted_compact(identity), key=iv=tempKey))
//     即：每次会话随机 16 字符 tempKey，用**服务端公钥**包裹后放 cosy-key 头；
//     身份 JSON 用 tempKey 自身做 key 与 iv 做 AES 加密后放 info。
//  3. **设备指纹由 uid 单向派生**（不是随机）：随机机器码会触发上游风控。
//
// 加密只用标准库（crypto/rsa + crypto/aes）；参考实现用了 cryptography 库，
// 这里逐字节对齐其行为而不引入第三方依赖。
package qoder

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"sort"
	"sync"
	"time"
)

// ── 稳定设备指纹（由 uid 派生；多账号天然隔离）──────────────────────

// deriveID 由 uid+salt 稳定派生的设备/会话标识。
//
// uid 缺失时用 "anonymous" 占位：同一进程内稳定（不会每次请求换机器码），
// 但多账号会算出同一指纹 → 上游会当成同一台设备。故 uid 必须尽力补齐。
//
// 用 md5 而非 sha256 是与上游协议对齐（参考实现同款）——这不是安全机制，
// 是"复刻官方客户端的设备指纹派生"。
//
// ★ 关于 36：参考实现写的是 `hexdigest()[:36]`，但 md5 hexdigest 只有 **32** 字符
// ——那里的 36 是**冗余上限**（对短于 36 的结果是无操作），并非"要 36 位"。
// 直接照抄换成 Go 的切片就会越界 panic。这里保留 36 作为上限，实际取 min(32,36)，
// 与参考实现**逐字节等价**（两者都得到完整 32 字符）。
func deriveID(uid, salt string) string {
	if uid == "" {
		uid = "anonymous"
	}
	sum := md5.Sum([]byte(salt + ":" + uid))
	h := hex.EncodeToString(sum[:]) // 恒 32 字符
	if len(h) > 36 {
		h = h[:36]
	}
	return h
}

// DeriveMachineType 稳定派生的 18 位去横线 machine_type（cosy-machinetype 头）。
func DeriveMachineType(uid string) string {
	s := deriveID(uid, "machinetype")
	out := make([]byte, 0, 18)
	for i := 0; i < len(s) && len(out) < 18; i++ {
		if s[i] != '-' {
			out = append(out, s[i])
		}
	}
	return string(out)
}

// DeriveMachineToken 稳定派生 machine_token（base64url 外观，cosy-machinetoken 头）。
func DeriveMachineToken(uid string) string {
	sum := sha512.Sum512([]byte("machinetoken:" + uid))
	return base64.RawURLEncoding.EncodeToString(sum[:])[:43]
}

// DeriveRequestID openapi 请求的 X-Request-ID：稳定前缀 + 微秒后缀。
func DeriveRequestID(uid string) string {
	return fmt.Sprintf("%s-%06d", deriveID(uid, "req"), time.Now().UnixNano()%1000000)
}

// ── json_sorted_compact ───────────────────────────────────────────────

// jsonSortedCompact 键排序 + 无空白的紧凑 JSON（**服务端签名字节与此强绑定**）。
//
// 两个易错点，任一处不对上游都会判签名无效：
//   - Go 的 json.Marshal **默认转义 HTML**（< > & → \u003c…），而官方实现不转义。
//     必须用 Encoder + SetEscapeHTML(false)。
//   - nil 值要归一成空串（官方实现如此）；写 null 会让服务端解出的身份 JSON
//     与客户端不一致。
//
// Go 的 Encoder 对 map 键自动排序，与官方"键排序"一致。
func jsonSortedCompact(m map[string]any) ([]byte, error) {
	clean := make(map[string]any, len(m))
	for k, v := range m {
		if v == nil {
			clean[k] = ""
			continue
		}
		clean[k] = v
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(clean); err != nil {
		return nil, fmt.Errorf("qoder cosy: 编码身份 JSON: %w", err)
	}
	// Encoder 会补一个换行；签名对字节敏感，必须去掉。
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// sortedKeys 调试用：列出排序后的键（保持 sort 包被使用且有意义）。
func sortedKeys(m map[string]any) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// ── 加密原语 ──────────────────────────────────────────────────────────

// pkcs7Pad PKCS#7 填充（块大小 16）。
func pkcs7Pad(plain []byte) []byte {
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	out := make([]byte, len(plain)+pad)
	copy(out, plain)
	for i := len(plain); i < len(out); i++ {
		out[i] = byte(pad)
	}
	return out
}

// pkcs7Unpad 严格 PKCS#7 去填充（校验不通过即报错，不静默返回半截数据）。
func pkcs7Unpad(data []byte) ([]byte, error) {
	n := len(data)
	if n == 0 || n%aes.BlockSize != 0 {
		return nil, fmt.Errorf("qoder cosy: 密文长度 %d 非块对齐", n)
	}
	pad := int(data[n-1])
	if pad < 1 || pad > aes.BlockSize || pad > n {
		return nil, fmt.Errorf("qoder cosy: PKCS7 填充值非法 %d", pad)
	}
	for i := n - pad; i < n; i++ {
		if data[i] != byte(pad) {
			return nil, fmt.Errorf("qoder cosy: PKCS7 填充字节不一致")
		}
	}
	return data[:n-pad], nil
}

// aesCBCEncrypt AES-128-CBC + PKCS7（Qoder 的 info 用 key == iv）。
func aesCBCEncrypt(plain, key, iv []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	padded := pkcs7Pad(plain)
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, padded)
	return out, nil
}

// aesCBCDecrypt AES-128-CBC 解密（严格 PKCS7）；供测试验证 info 可还原身份。
func aesCBCDecrypt(data, key, iv []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if len(data)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("qoder cosy: 密文长度非块对齐")
	}
	out := make([]byte, len(data))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, data)
	return pkcs7Unpad(out)
}

// rsaWrap RSA PKCS#1 v1.5 加密（包裹会话 AES 密钥）。
func rsaWrap(value []byte, key *rsa.PublicKey) ([]byte, error) {
	return rsa.EncryptPKCS1v15(rand.Reader, key, value)
}

// serverPublicKey 解析内置服务端公钥（包级缓存，解析失败是**编程错误**）。
var serverPublicKey = sync.OnceValues(func() (*rsa.PublicKey, error) {
	block, _ := pem.Decode([]byte(ServerPublicKeyPEM))
	if block == nil {
		return nil, fmt.Errorf("qoder cosy: 内置公钥 PEM 解码失败")
	}
	k, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("qoder cosy: 解析内置公钥: %w", err)
	}
	rk, ok := k.(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("qoder cosy: 内置公钥不是 RSA")
	}
	return rk, nil
})

// ── 会话 ──────────────────────────────────────────────────────────────

// CosySession 单账号的 COSY 签名会话（不随请求变化的密文材料只算一次）。
type CosySession struct {
	UID          string
	AccessToken  string
	RefreshToken string
	Nickname     string
	UserType     string
	OrgID        string
	OrgName      string

	MachineID    string
	MachineToken string
	MachineType  string

	info    string // base64(AES-CBC(identity))
	cosyKey string // base64(RSA(tempKey))
}

// CosyIdentity 构造会话所需的账号身份字段。
type CosyIdentity struct {
	UID          string
	AccessToken  string
	RefreshToken string
	Nickname     string
	UserType     string
	OrgID        string
	OrgName      string
	// TempKey 注入 16 字符 AES 密钥（测试用固定向量）；空 = 随机。
	TempKey string
}

// NewCosySession 构造 COSY 会话（含 RSA 包裹与 AES 加密）。
func NewCosySession(id CosyIdentity) (*CosySession, error) {
	return newCosySession(id, nil)
}

// newCosySession 带可注入公钥的内部构造（测试用替身公钥）。
func newCosySession(id CosyIdentity, pub *rsa.PublicKey) (*CosySession, error) {
	if id.AccessToken == "" {
		return nil, fmt.Errorf("qoder cosy: access token 为空")
	}
	tempKey := id.TempKey
	if tempKey == "" {
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		// 取可见字符，长度恒 16（tempKey 直接当 AES key 用，必须 16 字节）。
		const alphabet = "0123456789abcdefghijklmnopqrstuvwxyz"
		for i := range b {
			b[i] = alphabet[int(b[i])%len(alphabet)]
		}
		tempKey = string(b)
	}
	if len(tempKey) != 16 {
		return nil, fmt.Errorf("qoder cosy: temp key 必须 16 字节，实际 %d", len(tempKey))
	}
	identity := map[string]any{
		"name":                 id.Nickname,
		"aid":                  id.UID,
		"uid":                  id.UID,
		"yx_uid":               "",
		"organization_id":      id.OrgID,
		"organization_name":    id.OrgName,
		"user_type":            firstNonEmpty(id.UserType, DefaultUserType),
		"security_oauth_token": id.AccessToken,
		"refresh_token":        id.RefreshToken,
	}
	plain, err := jsonSortedCompact(identity)
	if err != nil {
		return nil, err
	}
	key := []byte(tempKey)
	enc, err := aesCBCEncrypt(plain, key, key)
	if err != nil {
		return nil, err
	}
	pk := pub
	if pk == nil {
		pk, err = serverPublicKey()
		if err != nil {
			return nil, err
		}
	}
	wrapped, err := rsaWrap(key, pk)
	if err != nil {
		return nil, fmt.Errorf("qoder cosy: RSA 包裹会话密钥: %w", err)
	}
	return &CosySession{
		UID: id.UID, AccessToken: id.AccessToken, RefreshToken: id.RefreshToken,
		Nickname: id.Nickname, UserType: firstNonEmpty(id.UserType, DefaultUserType),
		OrgID: id.OrgID, OrgName: id.OrgName,
		MachineID:    deriveID(id.UID, "machine"),
		MachineToken: DeriveMachineToken(id.UID),
		MachineType:  DeriveMachineType(id.UID),
		info:         base64.StdEncoding.EncodeToString(enc),
		cosyKey:      base64.StdEncoding.EncodeToString(wrapped),
	}, nil
}

// Info 会话身份密文（base64）。测试用。
func (s *CosySession) Info() string { return s.info }

// CosyKey 被包裹的会话密钥（base64）。测试用。
func (s *CosySession) CosyKey() string { return s.cosyKey }

// SignedRequest 一次签名结果。
type SignedRequest struct {
	PayloadB64 string
	Date       string
	Bearer     string
}

// Sign 对一次请求（body + URL）签名；date 空则用当前时间戳。
func (s *CosySession) Sign(body, rawURL, date, requestID string) SignedRequest {
	if requestID == "" {
		requestID = newUUID()
	}
	payload, _ := jsonSortedCompact(map[string]any{
		"cosyVersion": CosyVersion,
		"ideVersion":  "",
		"info":        s.info,
		"requestId":   requestID,
		"version":     "v1",
	})
	payloadB64 := base64.StdEncoding.EncodeToString(payload)
	stamp := date
	if stamp == "" {
		stamp = fmt.Sprintf("%d", nowUnix())
	}
	digest := CosySignature(payloadB64, s.cosyKey, stamp, body, SignPath(rawURL))
	return SignedRequest{
		PayloadB64: payloadB64,
		Date:       stamp,
		Bearer:     "Bearer COSY." + payloadB64 + "." + digest,
	}
}

// Headers 一次推理/模型接口的完整 COSY 头。
//
// modelKey 非空时带 x-model-key / x-model-source（决定上游模型路由）；
// sse 决定 accept 与 cache-control。
func (s *CosySession) Headers(body, rawURL, modelKey string, sse bool, date, requestID string) map[string]string {
	signed := s.Sign(body, rawURL, date, requestID)
	accept := "application/json"
	if sse {
		accept = "text/event-stream"
	}
	h := map[string]string{
		"cosy-data-policy":  "AGREE",
		"content-type":      "application/json",
		"cosy-machinetype":  s.MachineType,
		"cosy-clienttype":   CosyClientType,
		"cosy-date":         signed.Date,
		"cosy-user":         s.UID,
		"cosy-key":          s.cosyKey,
		"accept":            accept,
		"cosy-clientip":     CosyClientIP,
		"authorization":     signed.Bearer,
		"accept-encoding":   "identity",
		"cosy-version":      CosyVersion,
		"cosy-machineid":    s.MachineID,
		"cosy-machinetoken": s.MachineToken,
		"login-version":     LoginVersion,
		"user-agent":        ClientUA,
	}
	if sse {
		h["cache-control"] = "no-cache"
	}
	if modelKey != "" {
		h["x-model-key"] = modelKey
		h["x-model-source"] = "system"
	}
	return h
}

// ── 会话缓存（按 uid 缓存；token 轮换即重建）─────────────────────────

// CosySessionCache (uid, access_token) → CosySession 的进程内缓存。
//
// 键含 token：access token 轮换后旧会话携带旧身份密文，必须重建
// （否则刷新完的请求仍用旧 token 签名，上游按旧身份计权）。
type CosySessionCache struct {
	mu      sync.Mutex
	entries map[string]cosyCacheEntry
}

type cosyCacheEntry struct {
	token   string
	session *CosySession
}

// NewCosySessionCache 构造缓存。
func NewCosySessionCache() *CosySessionCache {
	return &CosySessionCache{entries: make(map[string]cosyCacheEntry)}
}

// Get 按凭证取/建会话；token 变化则重建。uid 为空时以 token 前 16 位为键。
func (c *CosySessionCache) Get(id CosyIdentity) (*CosySession, error) {
	if id.AccessToken == "" {
		return nil, fmt.Errorf("qoder cosy: access token 为空")
	}
	key := id.UID
	if key == "" {
		key = clip(id.AccessToken, 16)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[key]; ok && e.token == id.AccessToken {
		return e.session, nil
	}
	sess, err := NewCosySession(id)
	if err != nil {
		return nil, err
	}
	c.entries[key] = cosyCacheEntry{token: id.AccessToken, session: sess}
	return sess, nil
}

// Invalidate 失效某账号的会话（登录态变化后调用）。
func (c *CosySessionCache) Invalidate(uid string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, uid)
}

// Clear 清空（测试用）。
func (c *CosySessionCache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = make(map[string]cosyCacheEntry)
}

// ── 工具 ──────────────────────────────────────────────────────────────

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// newUUID 生成带横线的 UUIDv4 文本（Qoder 的 nonce/requestId 形态）。
func newUUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// 熵源失败：退回时间派生（仍唯一，只是可预测——仅用于请求幂等键）。
		return fmt.Sprintf("%08x-0000-4000-8000-%012x",
			time.Now().UnixNano()&0xffffffff, time.Now().UnixNano()&0xffffffffffff)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// HexUUID 无横线 UUID 文本（国际版 nonce 形态）。
func hexUUID() string {
	return replaceAll(newUUID(), "-", "")
}

func replaceAll(s, old, new string) string {
	if old == "" {
		return s
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); {
		if i+len(old) <= len(s) && s[i:i+len(old)] == old {
			out = append(out, new...)
			i += len(old)
			continue
		}
		out = append(out, s[i])
		i++
	}
	return string(out)
}
