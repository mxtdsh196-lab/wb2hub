package minimax

// query.go请求的 query参数构造。
//
// ★参数顺序是协议的一部分（yy对完整 URL做摘要），这里用字面量顺序拼接，
// **不要改成 url.Values**：它按键名排序，会让每个请求的签名都对不上。
//
//实测两套参数并不相同（2026-11-25，各自通过上游）：
//
//	聊天（21项）：browser_language=zh-CN，末尾 client + region=cn
//	签到（签名21项 / 请求20项）：browser_language=en-US，user_id后插 op_ticket，无 region
//
//而且签到的 op_ticket只出现在**签名用的 URL**里：前端把它放进参数对象时值
//是 undefined，URLSearchParams会字符串化成字面量 "undefined"，而 axios在
//真正发请求时把 undefined丢掉。所以签名串比请求串多20个字符，用任何一条
//串同时充当两者，上游都拒。

import "strconv"

// QueryOpts一次请求的客户端元数据。
//
// UUID / DeviceID / UserID三者构成账号的「浏览器指纹 +真实身份」：
// - UUID是随机会话标识，同账号复用同一值即可
// - DeviceID **必须是纯数字**（上游对 uuid宽容、对 device_id不宽容；
// 非数字形态只让 /minimax-cloud/端点失败，签到却照常200，
// 表现为「签到没事、聊天全废」）
// - UserID是 realUserID，**不是** JWT里的 user.id
type QueryOpts struct {
	UUID     string
	DeviceID string
	UserID   string
	// Token可选：实测 Bearer已足够认证，此项可为空。
	//保留它是为了照文档形态发请求（前端确实会带），不是认证手段。
	Token string
	// Signin选择签到那一套参数（多 op_ticket、无 region、en-US）。
	Signin bool
}

// pair一项 query参数。
type pair struct{ k, v string }

// commonHead两套参数共有的前10项。
func (o QueryOpts) commonHead(ms int64) []pair {
	return []pair{
		{"device_platform", "web"},
		{"biz_id", "3"},
		{"app_id", "3001"},
		{"version_code", "22201"},
		{"unix", strconv.FormatInt(ms, 10)},
		{"timezone_offset", "28800"}, // UTC+8 → +28800（不是 -480）
		{"sys_language", "en"},
		{"lang", "en"},
		{"uuid", o.UUID},
		{"device_id", o.DeviceID},
	}
}

// browserLang聊天 zh-CN、签到 en-US。两套确实不同，不是笔误。
func (o QueryOpts) browserLang() string {
	if o.Signin {
		return "en-US"
	}
	return "zh-CN"
}

// signQuery签名用的参数序列（签到含 op_ticket=undefined）。
func (o QueryOpts) signQuery(ms int64) []pair {
	p := o.commonHead(ms)
	p = append(p,
		pair{"os_name", "Windows"},
		pair{"browser_name", "Chrome"},
		pair{"device_memory", "16"},
		pair{"cpu_core_num", "8"},
		pair{"browser_language", o.browserLang()},
		pair{"browser_platform", "Win32"},
		pair{"user_id", o.UserID},
	)
	if o.Signin {
		//仅签名串包含；请求串由 realQuery剔除。
		p = append(p, pair{"op_ticket", "undefined"})
	}
	p = append(p,
		pair{"screen_width", "1920"},
		pair{"screen_height", "1080"},
	)
	if o.Token != "" {
		p = append(p, pair{"token", o.Token})
	}
	p = append(p, pair{"client", "web"})
	if !o.Signin {
		p = append(p, pair{"region", "cn"})
	}
	return p
}

// realQuery实际发出的参数序列（签到不含 op_ticket）。
func (o QueryOpts) realQuery(ms int64) []pair {
	all := o.signQuery(ms)
	out := make([]pair, 0, len(all))
	for _, x := range all {
		if o.Signin && x.k == "op_ticket" {
			continue
		}
		out = append(out, x)
	}
	return out
}

// joinQuery把 pair序列拼成 query串（不排序、不改写值）。
func joinQuery(p []pair) string {
	if len(p) == 0 {
		return ""
	}
	buf := make([]byte, 0, len(p)*24)
	for i, x := range p {
		if i > 0 {
			buf = append(buf, '&')
		}
		buf = append(buf, x.k...)
		buf = append(buf, '=')
		buf = append(buf, x.v...)
	}
	return string(buf)
}

// SignAndRealQuery返回（签名用 query，实际请求用 query）。
//
// 非签到两者相同；签到前者多 op_ticket=undefined。
func (o QueryOpts) SignAndRealQuery(ms int64) (signQ, realQ string) {
	return joinQuery(o.signQuery(ms)), joinQuery(o.realQuery(ms))
}
