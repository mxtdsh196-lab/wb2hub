# WB2Hub

把手机变成一个 AI 账号池。

CodeBuddy、Trae、Qoder、MonkeyCode、MiniMax 这几个平台的账号挂在同一个地方，
对外只给一个 OpenAI 兼容接口：`http://127.0.0.1:7863/v1`。

不靠服务器。一个二进制跑起来就是一个网关，Redis 想要就接，不接就全放内存。

---

## 为什么做这个

手上陆陆续续开了五个平台的账号。每个平台都要单独登录，单独看额度，单独处理过期。
真正想写代码的时候，先得想“今天哪个还能用”。

这些平台的接口各不相同，但对外提供的其实是一回事：一个模型，一段对话，返回一堆 token。
所以把它们都适配成 OpenAI 格式，剩下的事就好办了——账号按状态排队，坏的自动跳过，
过期的自己去续，客户端那边永远只看到一个地址。

顺手把图片生成也接上了。这一块走的是 ChatGPT 网页版，跟自己搭一个反代效果差不多。

---

## 能做什么

- 一个 `/v1/chat/completions`，现有 SDK 和工具直接改 base_url 就能用
- 多账号轮转，单个号报错自动换下一个，连续失败进冷却，避免在一个坑里反复撞
- 多轮对话粘在同一个账号上，不会说到一半跳号
- 每天定时签到、保活；Cookie 过期了用 Cap.js 的 PoW 自动重登，不用去浏览器重贴
- 图片：`/v1/images/generations`，走 ChatGPT 网页版
- Android 端内置 mihomo 内核，不用额外装 Clash。当然你想用 Clash 也行，设置里能切

---

## 跑起来

### 当服务跑

```bash
cd src
go build -o wb2hub ./cmd/server
cp config.example.json config.json
```

改一下 `config.json` 里的 `api_key`，然后 `./wb2hub`。

首次登录走设备码授权，两步：

```bash
# 1. 打印授权链接，浏览器里确认
go run ./cmd/login --realm=cn url

# 2. 轮询到授权完成，凭证落到 auths/
go run ./cmd/login --realm=cn poll
```

`--realm` 选 cn 还是 global，取决于账号在哪个站（`realm` 子命令可以交互式选）。

确认一下有没有通：

```bash
curl http://127.0.0.1:7863/v1/models -H "Authorization: Bearer 你的_api_key"
```

### 打成 APK

需要 JDK 17 和 build-tools 34。JDK 21 会在 d8 那一步报 NPE，报错类名还会飘，别用。

```bash
# 网关本体
cd src
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
  go build -trimpath -ldflags='-s -w' -o /tmp/libwb2hub.so ./cmd/server

# 打包
cd ../apk-src
SO_PATH=/tmp/libwb2hub.so DIST_DIR=./dist bash build.sh
```

`libc2a.so`（图片）和 `libmihomo.so`（内核）是可选的，缺了不影响文本链路：
没图片就只是 `/v1/images/*` 不可用，没内核就自动去找外部的 `127.0.0.1:7890`。

签名用自己的 keystore，`debug.keystore` 没入库。

---

## 配置

大部分字段留空就行，都有默认值。真正要改的只有两个：

```json
{
  "listen": ":7863",
  "api_key": "换成你自己的",
  "schedule": {
    "checkin_hours": [9, 21]
  }
}
```

`api_key` 是客户端调你时用的，不是上游的。
`checkin_hours` 是每日签到时刻，24 小时制，可以写多个。

完整字段看 `src/config.example.json`。

---

## 目录

```
src/
  cmd/server/          服务入口
  cmd/login/           设备码登录
  cmd/signin/          一次性批量签到
  internal/
    server/            路由与处理器
    pool/              账号池、冷却、熔断
    upstream/          各平台适配器
    monkeycode/        MonkeyCode（含 Cap.js PoW 重登）
    androidtls/        Android 根证书 + 出站代理
    androiddns/        Android DNS 修复
apk-src/
  app/src/main/        界面与托管逻辑
  build.sh             aapt2 → javac → d8 → apksigner
```

---

## 踩过的坑（写在这免得你也踩）

**静态 Go 程序在 Android 上读不到根证书。** `crypto/tls` 用的是编译时内置的 CA，
不是系统的，所以 HTTPS 请求会直接 `x509: certificate signed by unknown authority`。
得把 `/system/etc/security/cacerts` 里的证书手工聚合进 `RootCAs`。

**DNS 也会被投毒。** 同样因为不走系统解析器，`chatgpt.com` 会解到一个看着很奇怪的外国 IP，
然后请求莫名其妙地 EOF。用 `udp4` 指明服务器能绕过一部分，剩下的得靠 DoH。

**走 CONNECT 隧道时 ALPN 只能给 `http/1.1`。** 如果同时宣告 `h2`，服务端会选 h2，
但上层 `net/http` 还是按 HTTP/1.1 发帧，两边对不上，立刻断——表现为 EOF，且耗时比超时短。
这个问题花了很久才定位到，因为所有日志都只说“连接被重置”。

**用 TUN 模式时不能在容器里直连节点端口判死活。** 流量会被 TUN 挟走再交给代理，
形成回环，怎么测都是失败。判网络用域名，判节点用代理自己的面板。

---

## 已知问题

- 各平台的接口都是逆的，上游改一个字段就得跟着改，不保证随时可用
- 图片用的 ChatGPT 网页版会话，token 大概 10 天，靠保活续
- 免费节点域名分钟级轮换，失效很快，建议自备

---

## 免责

仅供学习和个人使用。用之前先看看各家平台的服务条款，自己承担责任。

## License

MIT
