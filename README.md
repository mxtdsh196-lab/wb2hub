# WB2Hub

> 把多个 AI 编码平台（CodeBuddy / Trae / Qoder / MonkeyCode / MiniMax）的账号，
> 聚合成一个 **OpenAI 兼容 API**，并打包成自带内核的 Android App。

纯自托管：网关跑在手机里，账号池在你自己的设备上，不经过任何第三方服务器。

---

## 它解决什么问题

手上有好几个 AI 编码账号，但每个平台各自一套登录、各自的额度、各自会失效。
WB2Hub 把它们的共同点抽出来：

- **一个端点**：`/v1/chat/completions` 对客户端，SDK 和现成工具零改造接入
- **一个池子**：多账号自动轮转，单号故障自动换号，冷却 / 熔断防止雪崩
- **一套保活**：Cookie 过期自动重登（含 Cap.js PoW），不用手动去浏览器重贴
- **一个 App**：内置 mihomo 内核，不需要额外装代理软件

---

## 架构

```
   客户端（任意 OpenAI SDK）
            │  http://127.0.0.1:7863/v1
            ▼
  ┌───────────────────────────────┐
  │  网关（Go, libwb2hub.so）     │
  │  · 账号池 / 冷却 / 熔断       │
  │  · 会话粘性 / 额度调度        │
  │  · 定时签到 / 保活            │
  └───────┬───────────────┬───────┘
          │               │
          ▼               ▼
  ┌──────────────┐  ┌──────────────┐
  │ 上游适配器    │  │ 图片上游     │
  │ codebuddy    │  │ c2a (18090)  │
  │ trae / qoder │  └──────┬───────┘
  │ monkeycode   │         │
  │ minimax      │         │
  └──────────────┘         │
          │                │
          └────────┬───────┘
                   ▼
        ┌─────────────────────┐
        │ 代理内核 mihomo     │
        │ socks/http 127.0.0.1:17910 │
        └─────────────────────┘
```

---

## 快速开始

### 一、只用网关（Linux / macOS / 树莓派）

```bash
cd src
go build -o wb2hub ./cmd/server
cp config.example.json config.json
# 编辑 config.json，把 api_key 换成你自己的
./wb2hub
```

登录账号（OAuth 设备码）：

```bash
go run ./cmd/login --realm=cn realm    # 打印设备码与授权链接
go run ./cmd/login --realm=cn poll    # 轮询到授权完成，写入 auths/
```

验证：

```bash
curl http://127.0.0.1:7863/v1/models \
  -H "Authorization: Bearer 你的_api_key"
```

### 二、打成 Android App

```bash
# 1. 编网关二进制（Android 用 arm64 静态）
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
  go build -trimpath -ldflags='-s -w' -o /tmp/libwb2hub.so ./cmd/server

# 2. 准备 libc2a.so（图片上游）与 libmihomo.so（代理内核）
#    两者都是可选组件，缺了不影响文本链路：
#      · 图片上游缺失 → /v1/images/* 不可用
#      · 代理内核缺失 → App 自动回退到外部 Clash（探测 127.0.0.1:7890）

# 3. 打包（需要 JDK 17 + build-tools 34）
cd apk-src
SO_PATH=/tmp/libwb2hub.so DIST_DIR=./dist bash build.sh
```

产物在 `dist/WB2Hub-<version>.apk`。用你自己的 keystore 签名后再安装。

---

## 配置要点

| 宏 | 作用 | 默认 |
|---|---|---|
| `listen` | 网关监听地址 | `:7863` |
| `api_key` | 客户端鉴权 key，**必须改** | `test_key` |
| `schedule.checkin_hours` | 每日签到时刻（24h） | `[9, 21]` |
| `pool.max_in_flight` | 单账号并发上限 | `3` |
| `session_sticky` | 多轮对话粘同一账号 | 开，TTL 12h |

完整字段见 `src/config.example.json`（每一项都有默认值，留空也能跑）。

---

## 目录

```
src/                 Go 网关
  cmd/server/        入口
  internal/
    server/          HTTP 路由与处理器
    pool/            账号池、冷却、熔断
    upstream/        各平台适配器
    monkeycode/      MonkeyCode（含 Cap.js PoW 重登）
    androidtls/      Android 根证书聚合 + 出站代理
    androiddns/      Android DNS 修复
apk-src/             Android 工程
  app/src/main/      Java + 资源
  build.sh           离线打包脚本（aapt2/javac/d8/apksigner）
```

---

## 已知限制

- **图片生成**依赖 ChatGPT 网页版会话，token 约 10 天寿命，需要保活
- **代理内核**需要自备订阅；免费节点域名分钟级轮换，失效快
- 各上游平台的接口都是逆向的，**随时可能变**，请以实测为准

---

## 安全提示

- `api_key` 泄露 = 别人能用你的账号额度，**不要提交到 git**
- 凭据落盘在 `auths/`，已加进 `.gitignore`
- 导出凭据等同于账号密码，别发给别人

---

## License

MIT
