package codearts

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Credential 归一化凭据（AK/SK/SecurityToken + 刷新材料），落盘 auth 文件内 codearts 段。
type Credential struct {
	AccessKeyID     string       `json:"access_key_id"`
	SecretAccessKey string       `json:"secret_access_key"`
	SecurityToken   string       `json:"security_token"`
	ExpiresAt       string       `json:"expires_at"`
	RefreshToken    string       `json:"refresh_token,omitempty"`
	CodeVerifier    string       `json:"code_verifier,omitempty"`
	DpopPrivateJwk  *DpopKeyPair `json:"dpop_private_key_jwk,omitempty"`
	DomainID        string       `json:"domain_id,omitempty"`
	UserID          string       `json:"user_id,omitempty"`
	UserName        string       `json:"user_name,omitempty"`
}

// Usable 报告凭据是否可发起签名请求。
//
// SDK-HMAC-SHA256 只用 AK/SK 两要素；SecurityToken 是**临时凭证**（IAM OAuth /
// STS 换取，24h 过期）的附加头，对**长期 AK/SK**（控制台「我的凭证 → 访问密钥」
// 生成，长期有效、无需刷新）恒为空——此时不带 x-security-token 头才是正确形态。
// 因此判据是「AK/SK 齐备」，而非三要素齐备；强行要求 ST 会把官方推荐的长期凭证
// 判成不可用，导致 ChatStream 返回 credential not usable → 账号被误判失活。
func (c *Credential) Usable() bool {
	return c != nil && c.AccessKeyID != "" && c.SecretAccessKey != ""
}

// IsLongTerm 报告凭据是否为长期 AK/SK 形态（无 SecurityToken 且无刷新材料）。
//
// 长期凭证没有过期语义：它不会自行失效，也没有 refresh_token 可续期。
// 刷新链与过期判定都必须对它短路，否则会把好好的账号当成「已过期且无法续期」。
func (c *Credential) IsLongTerm() bool {
	return c != nil && c.SecurityToken == "" && c.RefreshToken == ""
}

// ExpiresAtTime 过期时间戳；解析失败回退 +24h（对齐上游 expiresFromCredential）。
//
// 长期 AK/SK 无过期语义 → 返回远未来时间，让所有「是否将过期」的判定恒为 false。
func (c *Credential) ExpiresAtTime() time.Time {
	if c.IsLongTerm() {
		// 长期凭证不会过期：给一个足够远的哨兵时间（100 年），
		// 使 NeedsRefresh 的 Now().Add(within) >= ExpiresAt 恒为假。
		return time.Now().Add(100 * 365 * 24 * time.Hour)
	}
	if c != nil && c.ExpiresAt != "" {
		for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05.000Z", "2006-01-02 15:04:05"} {
			if t, err := time.Parse(layout, c.ExpiresAt); err == nil {
				return t
			}
		}
	}
	return time.Now().Add(24 * time.Hour)
}

// ticketResponse snap-manager /login/ticket 响应（双形态：credential/result）。
type ticketResponse struct {
	Credential struct {
		Access        string `json:"access"`
		Secret        string `json:"secret"`
		Securitytoken string `json:"securitytoken"`
		SecurityToken string `json:"securityToken"`
		ExpiresAt     string `json:"expires_at"`
		ExpiresAt2    string `json:"expiresAt"`
	} `json:"credential"`
	Result struct {
		AccessKeyID     string `json:"accessKeyId"`
		SecretAccessKey string `json:"secretAccessKey"`
		SecurityToken   string `json:"securityToken"`
		Expiration      string `json:"expiration"`
		ExpiresAt       string `json:"expiresAt"`
	} `json:"result"`
	DomainID string `json:"domain_id"`
	UserID   string `json:"user_id"`
	UserName string `json:"user_name"`
}

// parseTicketResponse 将 ticket 响应归一化为凭据，未完成时返回 nil。
func parseTicketResponse(data *ticketResponse) *Credential {
	if data == nil {
		return nil
	}
	if cr := data.Credential; cr.Access != "" && cr.Securitytoken != "" {
		st := cr.Securitytoken
		if st == "" {
			st = cr.SecurityToken
		}
		return &Credential{
			AccessKeyID: cr.Access, SecretAccessKey: cr.Secret, SecurityToken: st,
			ExpiresAt: cr.ExpiresAt, DomainID: data.DomainID,
			UserID: data.UserID, UserName: data.UserName,
		}
	}
	if cr := data.Credential; cr.Access != "" && cr.SecurityToken != "" {
		return &Credential{
			AccessKeyID: cr.Access, SecretAccessKey: cr.Secret, SecurityToken: cr.SecurityToken,
			ExpiresAt: cr.ExpiresAt, DomainID: data.DomainID,
			UserID: data.UserID, UserName: data.UserName,
		}
	}
	if r := data.Result; r.AccessKeyID != "" && r.SecurityToken != "" {
		return &Credential{
			AccessKeyID: r.AccessKeyID, SecretAccessKey: r.SecretAccessKey, SecurityToken: r.SecurityToken,
			ExpiresAt: r.Expiration, UserID: data.UserID, UserName: data.UserName,
		}
	}
	return nil
}

// credentialFromTokenResponse 将 STS token 响应组装为持久化凭据（含刷新材料）。
func credentialFromTokenResponse(token *tokenResponse, pkce PkcePair, kp *DpopKeyPair) *Credential {
	return &Credential{
		AccessKeyID:     token.Credentials.AccessKeyID,
		SecretAccessKey: token.Credentials.SecretAccessKey,
		SecurityToken:   token.Credentials.SecurityToken,
		ExpiresAt:       token.Credentials.Expiration,
		RefreshToken:    token.RefreshToken,
		CodeVerifier:    pkce.CodeVerifier,
		DpopPrivateJwk:  kp,
	}
}

// parseCredentialJSON 从 auth 文件 codearts 段 JSON 恢复凭据（DpopPrivateJwk 重建）。
func parseCredentialJSON(raw json.RawMessage) (*Credential, error) {
	var c Credential
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("codearts: parse credential: %w", err)
	}
	return &c, nil
}

// normalizeModelId 去掉模型 id 末尾日期版本后缀（deepseek-v4-flash-0731 → deepseek-v4-flash）。
// chat 端点只认无后缀 id（InferHub.002002009.404 model is not registered）。
func normalizeModelId(id string) string {
	if len(id) > 5 {
		suffix := id[len(id)-5:]
		if suffix[0] == '-' && isDigits(suffix[1:]) {
			return id[:len(id)-5]
		}
	}
	return id
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return len(s) > 0
}

// authDirPath auths 目录（模块级注入；空 = 未初始化）。
var authDirPath atomicString

// SetAuthDir 注入 auths 目录路径（main.go 启动时调用）。
func SetAuthDir(dir string) { authDirPath.Store(dir) }

// SaveAuthFile 把凭据写入 auths/workbuddy-codearts-<shortid>.json（原子写 tmp+rename）。
//
// shortid 取 AK 末 8 位（同号刷新覆盖同一文件，账号池自动热加载）。
//
// 落盘格式必须是 auth.Parse / LoadDir 能读回的**嵌套形**，且 realm 落在
// auth.realm（Parse 只从 auth 段取 realm；顶层 realm 会被忽略 → 账号被判成
// 普通域，拿空 accessToken 发请求，必然失败）。
//
// 这里刻意不写 accessToken：codearts 域不用它，写空串会触发 Parse/SaveAtomic
// 的非空校验（两侧均已对可用 codearts 段豁免）；省略该键比写空值更诚实，
// 也避免生成一个看似有值实则无用的字段。
func SaveAuthFile(c *Credential) (string, error) {
	dir := authDirPath.Load()
	if dir == "" {
		return "", fmt.Errorf("codearts: auth dir not set")
	}
	shortID := c.AccessKeyID
	if len(shortID) > 8 {
		shortID = shortID[len(shortID)-8:]
	}
	fp := filepath.Join(dir, "workbuddy-codearts-"+shortID+".json")
	doc := map[string]any{
		"auth": map[string]any{
			"realm": "codearts",
		},
		"account": map[string]any{
			"uid":      "codearts-" + shortID,
			"nickname": c.UserName,
		},
		"codearts": c,
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", err
	}
	tmp := fp + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return "", err
	}
	return fp, os.Rename(tmp, fp)
}

// atomicString 简单原子字符串（单写多读）。
type atomicString struct {
	mu  sync.RWMutex
	val string
}

func (a *atomicString) Store(v string) {
	a.mu.Lock()
	a.val = v
	a.mu.Unlock()
}

func (a *atomicString) Load() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.val
}

// randRead / hexEncode 本包共享的随机与十六进制辅助。
func randRead(buf []byte) { rand.Read(buf) }

func hexEncode(buf []byte) string { return hex.EncodeToString(buf) }