# 致谢与许可

## 本项目基于

**[workbuddy2api](https://github.com/HanawaBanana/workbuddy2api)** ——
Copyright (c) 2026 Sliverkiss, MIT License。

本项目在其基础上扩展了 trae / qoder / monkeycode / minimax / codearts 五个上游，
并增加了 Android 客户端与图片生成链路。

原始仓库 `Sliverkiss/workbuddy2api` 已于 2026-09-24 从 GitHub 下线，
上面的链接是其延续副本。

## 协议实现参考

以下项目均为 MIT，本项目的对应模块是它们的 Go 移植或直接参考：

| 项目 | 用途 |
|---|---|
| [RobbsLuo/Coding2API](https://github.com/RobbsLuo/Coding2API) | qoder 契约、COSY 签名协议、设备码登录 |
| [connectedGraph/trae2api-web](https://github.com/connectedGraph/trae2api-web) | trae 请求头与登录流程 |
| [misakano7545/monkeycode2api-panel](https://github.com/misakano7545/monkeycode2api-panel) | monkeycode 端点与会话常量 |
| [MiniMax-AI/minimax-code](https://github.com/MiniMax-AI/minimax-code) | minimax 协议（官方开源，无需逆向） |
| iJetLi/deepseek-harness-codearts | codearts IAM OAuth / SDK-HMAC 签名（仓库已下线） |
| [basketikun/chatgpt2api](https://github.com/basketikun/chatgpt2api) | 图片生成上游：ChatGPT 官网文本/图片/编辑接口逆向。本项目在此基础上增加了 Android 根证书聚合、DoH 解析、CONNECT 隧道的 ALPN 分流，以及 OAI-Device-Id 与会话绑定 |

## 图片上游的溯源依据

图片上游 `chatgpt2api` 与本项目包内的副本对得上，判定依据：

- `pow.go` 里的浏览器指纹字段高度重合：上游 47 个字符串常量中有 **42 个**在本项目里逐字出现，
  包括 `"gAAAAAB"` / `"gAAAAAC"` 这类 sentinel token 前缀
- 公开端点一致：`/v1/images/generations`、`/v1/images/edits`、`/v1/models`
- PoW 实现同用 `sha3`
- README 自述均为「ChatGPT 官网图片生成/编辑接口的逆向封装」

本项目在其之上增加了：Android 根证书聚合、DoH 解析、ALPN 按是否走代理分流、
`OAI-Device-Id` 与会话绑定、token 池重登。

## 运行时组件（不随本仓库分发）

这两个组件体积大且各自独立，本仓库不包含它们的二进制。
自己编译 APK 时需要自行准备：

| 组件 | 许可证 | 说明 |
|---|---|---|
| [metacubex/mihomo](https://github.com/metacubex/mihomo) | **GPL-3.0** | Android 内置代理内核。以独立进程调用，本项目未修改其源码。如需内置，请自行编译后放入 `apk-src/`，或直接使用外部 Clash |
| [basketikun/chatgpt2api](https://github.com/basketikun/chatgpt2api) | MIT | 图片生成上游，须自行编译后放入 `apk-src/` |

> mihomo 是 GPL-3.0，与本项目的 MIT 不兼容。所以**不随本仓库/发布物分发其二进制**，
> 需要内置内核的用户请自行编译获取。

## Go 依赖

均为宽松许可：

| 模块 | 许可证 |
|---|---|
| `github.com/redis/go-redis/v9` | BSD-2-Clause |
| `github.com/cespare/xxhash/v2` | MIT |
| `github.com/dgryski/go-rendezvous` | MIT |
| `go.uber.org/atomic` | MIT |
