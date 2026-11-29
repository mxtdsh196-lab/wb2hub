package monkeycode

// credential.go凭据段解析/序列化（auth文件的 monkeycode段）。
//
//字段与 Credential一致；这里只做"能不能用"的校验：
//**cookie非空**是唯一硬要求——本域认证就是它。email/password可选，
//只影响"Cookie过期后能不能自动换新会话"。

import (
	"encoding/json"
	"strings"
)

// ParseCredential解析并校验凭据段。
func ParseCredential(raw []byte) (Credential, bool) {
	if len(raw) == 0 {
		return Credential{}, false
	}
	var c Credential
	if err := json.Unmarshal(raw, &c); err != nil {
		return Credential{}, false
	}
	if strings.TrimSpace(c.Cookie) == "" {
		return Credential{}, false
	}
	if c.Base == "" {
		c.Base = HostCN
	}
	return c, true
}

// Marshal序列化为持久化形态。
func (c Credential) Marshal() ([]byte, error) { return json.Marshal(c) }

// CanRelogin是否具备自动换新会话的材料（email+password）。
func (c Credential) CanRelogin() bool {
	return strings.TrimSpace(c.Email) != "" && strings.TrimSpace(c.Password) != ""
}
