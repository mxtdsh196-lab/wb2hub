// credential.go Qoder 账号凭据：结构、序列化与过期判定。
package qoder

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Credential Qoder 账号凭据（落盘于 auth 的 qoder 段）。
//
// 与 cn/global 的 OAuth 凭据（access/refresh token）不同：Qoder 走**设备码**登录，
// 拿到的是 device token + refresh token，且推理接口还要 COSY 签名（见 cosy.go）。
type Credential struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	UID          string `json:"uid"`
	Realm        string `json:"realm"` // "cn" / "intl"
	Nickname     string `json:"nickname,omitempty"`
	ExpiresAt    int64  `json:"expires_at,omitempty"`
	UserType     string `json:"user_type,omitempty"`
	OrgID        string `json:"organization_id,omitempty"`
	OrgName      string `json:"organization_name,omitempty"`
}

// ParseCredential 从 auth 的 qoder 段原始 JSON 解析凭据。
//
// 与 trae 的 ParseCred 同口径：段缺失/坏 JSON/无 token → ok=false，
// 调用方据此跳过，而不是拿零值凭证去打必然 401 的请求。
func ParseCredential(raw []byte) (Credential, bool) {
	if len(raw) == 0 {
		return Credential{}, false
	}
	var c Credential
	if err := json.Unmarshal(raw, &c); err != nil {
		return Credential{}, false
	}
	if strings.TrimSpace(c.AccessToken) == "" {
		return Credential{}, false
	}
	if c.Realm == "" {
		c.Realm = DefaultRealm
	}
	return c, true
}

// Marshal 序列化为落盘 JSON。
func (c Credential) Marshal() ([]byte, error) {
	return json.Marshal(c)
}

// Expired 报告凭据是否已过期（ExpiresAt 为 0 表示上游未给，按未过期处理）。
//
// skew 为提前量：临近过期时提前刷新，避免"发出去正好过期"。
func (c Credential) Expired(skew time.Duration) bool {
	if c.ExpiresAt <= 0 {
		return false
	}
	return time.Now().Add(skew).Unix() >= c.ExpiresAt
}

// Identity 转成 COSY 会话所需的身份字段。
func (c Credential) Identity() CosyIdentity {
	return CosyIdentity{
		UID: c.UID, AccessToken: c.AccessToken, RefreshToken: c.RefreshToken,
		Nickname: c.Nickname, UserType: c.UserType, OrgID: c.OrgID, OrgName: c.OrgName,
	}
}

// NormalizeExpire 把上游各种时间形态（秒/毫秒）归一到 Unix 秒。
//
// 上游不同接口给的时间单位不一致（有的秒有的毫秒），且都可能缺失。
// 判定标准：> 1e12 视为毫秒（1e12 秒是公元 33658 年，不可能是秒）。
func NormalizeExpire(v int64) int64 {
	if v <= 0 {
		return 0
	}
	if v > 1_000_000_000_000 {
		return v / 1000
	}
	return v
}

// Validate 校验凭据可用于请求（供登录落盘前检查）。
func (c Credential) Validate() error {
	if strings.TrimSpace(c.AccessToken) == "" {
		return fmt.Errorf("qoder: access token 为空")
	}
	if r := c.Realm; r != "" && r != "cn" && r != "intl" {
		return fmt.Errorf("qoder: 未知区域 %q（应为 cn / intl）", r)
	}
	return nil
}
