# WB2Hub

把 CodeBuddy、Trae、Qoder、MonkeyCode、MiniMax 的账号合成一个 OpenAI 兼容 API，可打成 Android App。

本项目把这几个平台的接口适配成 OpenAI 格式，客户端改个 `base_url` 就能用。
账号之间自动轮转，出错的跳过去，过期的自己续。附带一个 Android 端，
可以直接用外部 Clash，也可以自行编译 mihomo 内核内置进去。

只用网关也可以，Linux / macOS / 树莓派都行，单个二进制无外部服务依赖。

> [!WARNING]
> 各平台接口均为逆向实现，随时可能失效。使用前请自行确认符合对应平台的服务条款。

## 功能

- OpenAI 兼容：`/v1/chat/completions`、`/v1/models`、`/v1/images/generations`
- 账号池：轮转、冷却、熔断、多轮对话会话粘性
- 保活：定时签到，Cookie 失效自动重登（MonkeyCode 走 Cap.js PoW）
- 图片：走 ChatGPT 网页版，`gpt-image` 系列
- Android：外部 Clash / 自编内核 / 直连 三选，运行时切换

## 安装

从源码构建：

```bash
cd src
go build -o wb2hub ./cmd/server
```

依赖 Go 1.22.5+。Redis 可选，不接就走纯内存。

打包 APK 需要 JDK 17 和 build-tools 34，见下方“构建 APK”。

## 使用

```bash
cp config.example.json config.json
# 添上 api_key
./wb2hub
```

首次登录（设备码授权，两步）：

```bash
go run ./cmd/login --realm=cn url     # 打印授权链接
go run ./cmd/login --realm=cn poll    # 等授权完成，凭证写入 auths/
```

`--realm` 取 `cn` 或 `global`，看账号在哪个站。

验证：

```bash
curl http://127.0.0.1:7863/v1/models \
  -H "Authorization: Bearer <你的 api_key>"
```

作为 OpenAI 客户端使用：

```python
from openai import OpenAI

client = OpenAI(base_url="http://127.0.0.1:7863/v1", api_key="<你的 api_key>")
print(client.chat.completions.create(
    model="...",
    messages=[{"role": "user", "content": "hi"}],
).choices[0].message.content)
```

可用模型名调 `/v1/models` 查，随账号池里实际可用的账号变化。

## 配置

只有一项必须改：

```json
{
  "listen": ":7863",
  "api_key": "换成你自己的"
}
```

其余字段都有默认值，完整列表见 `src/config.example.json`。
常改的有 `schedule.checkin_hours`（每日签到时刻，24 小时制）、
`pool.max_in_flight`（单账号并发上限）、`session_sticky.ttl`（粘性时长）。

## 构建 APK

```bash
# 网关本体（Android 用 arm64 静态）
cd src
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
  go build -trimpath -ldflags='-s -w' -o /tmp/libwb2hub.so ./cmd/server

# 打包
cd ../apk-src
SO_PATH=/tmp/libwb2hub.so DIST_DIR=./dist bash build.sh
```

`libc2a.so`（图片）和 `libmihomo.so`（内核）**不随本仓库提供**，需要自行准备。缺了也能跑，
只是对应功能不可用：图片接口会 503，内核会退到外部 Clash（探测 `127.0.0.1:7890`）。

mihomo 是 GPL-3.0，与本项目的 MIT 不兼容，所以不随发布物分发其二进制。
详见 [THANKS.md](THANKS.md)。

自带的是调试签名，正式使用请换成自己的 keystore。

## 目录结构

```
src/
  cmd/server/          服务入口
  cmd/login/           设备码登录
  cmd/signin/          批量签到
  internal/server/     HTTP 路由与处理器
  internal/pool/       账号池、冷却、熔断
  internal/upstream/   各平台适配器
  internal/monkeycode/ MonkeyCode（含 Cap.js PoW）
  internal/androidtls/ Android 根证书与出站代理
  internal/androiddns/ Android DNS 修正
apk-src/
  app/src/main/        界面与进程托管
  build.sh             aapt2 → javac → d8 → apksigner
```

## 注意事项

- 图片功能依赖 ChatGPT 网页版会话，token 约 10 天，靠保活续
- 各平台接口随时可能变，不保证长期可用
- 免费代理节点域名轮换很快，建议自备

## License

MIT。第三方组件与协议来源见 [THANKS.md](THANKS.md)。
