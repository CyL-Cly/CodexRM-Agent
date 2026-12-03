# CodexRM Agent

Windows / Linux 连接器：负责连接 Codex、本机设置页、安装和更新，以及 QQ / 微信机器人。Android 本机 Codex 通过 `agent/` 包复用同一实现。

## QQ 官方机器人（Windows / Linux）

打开本机 Agent 设置 → **QQ 机器人 → QQ 官方机器人**。点击生成绑定二维码，用手机 QQ 在腾讯页面创建新机器人或选择已有机器人，再确认绑定。也可以从 [QQ 开放平台](https://q.qq.com/) 先创建机器人。连接成功后，私聊机器人并发送 `/help`。机器人不需要 NapCat、Node.js 或公网入站端口；Agent 对 QQ 开放平台发起出站请求与 WebSocket 连接。

一次绑定一台机器人，仅允许扫码账号的 OpenID 进行文字私聊；Codex 使用仅文本模式，不开放群聊、附件和工作区工具。凭据保存在 Agent 配置目录的 `qqbot.json`，设置页不会回显密钥。重新扫码成功才会替换旧绑定；解除本机绑定不会删除腾讯平台上的机器人。Linux 原有 OneBot 11 与微信入口不受影响。

## 开发

```sh
go test ./...
node --test internal/agenthost/settings.test.mjs
go build ./cmd/codexrm-agent
```

`integration/relay` 验证真实 Agent 和 Server 的互操作；`go.mod` 固定测试使用的 Server 版本。升级 Server 依赖后，请重新运行这些测试。Windows 引导安装器在 `cmd/codexrm-setup`，离线安装器定义在 `build/installer`。正式更新前在 `internal/release/release.go` 递增 Agent 版本号和版本码，并在主仓库更新版本锁定。

**本仓库不发布 GitHub Releases**。安装包和更新统一从 [CodexRM 主仓库](https://github.com/CyL-Cly/CodexRM) 构建与发布，拆分前的提交历史也保留在主仓库。
