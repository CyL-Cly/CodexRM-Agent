# CodexRM Agent

Windows / Linux 连接器：负责连接 Codex、本机设置页、安装和更新，以及 QQ / 微信机器人。Android 本机 Codex 通过 `agent/` 包复用同一实现。

## Agent CLI（Windows / Linux）

先启动 Agent，再用**运行 Agent 的同一系统用户**执行以下命令。使用自定义配置文件时，在子命令后加 `--config PATH`，指向 Agent 启动时使用的同一个 `connection.json`。命令不会打开浏览器，也不会在 Agent 未运行时直接改文件。

```bash
./codexrm-agent config set-endpoint https://relay.example.com
./codexrm-agent pair                  # 输出一次性配对码、完整链接、有效期和终端二维码
./codexrm-agent pair --json           # 适合脚本；expiresAt 为 Unix 秒

read -rs -p '设置页新密码: ' password; printf '\n'
printf '%s\n' "$password" | ./codexrm-agent config set-settings-password --stdin
unset password
```

Windows 托盘版是 GUI 程序。在 PowerShell 中通过管道读取结果或接 `Out-Host`，确保 Shell 等待命令完成：

```powershell
$agent = 'C:\path\to\bin\codexrm-agent.exe'   # 换成实际安装路径
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
& $agent config set-endpoint https://relay.example.com | Out-Host
$secret = Read-Host '设置页新密码' -AsSecureString
([System.Net.NetworkCredential]::new('', $secret).Password) |
    & $agent config set-settings-password --stdin | Out-Host
$secret.Dispose()
& $agent pair --json | ConvertFrom-Json
```

- 修改端点会保存配置并让 Agent 用新中继重连；成功保存不代表已连上新中继。私有中继若需要注册密钥，给 `set-endpoint` 加 `--enrollment-key-stdin`，从 stdin 提供一行密钥（空行清除）；切换端点时不会沿用旧中继密钥。连通后再生成配对码。
- 设置密码须为 16–128 个不含空格的可打印 ASCII 字符，建议使用随机密码。新密码立即生效，旧登录失效。命令会输出本机设置页地址，不会回显密码；密码存于连接配置旁的私有 `settings-access.json`，重启后继续可用。设置密码**不会开启 LAN 监听**。
- 配对码及完整链接都是短期凭据；每个待授权设备生成一个，用 CodexRM 手机端扫码或输入。旧的启动参数 `--server` 和兼容命令 `--pair` 保持不变；管理正在运行的 Agent 请使用上述子命令。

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
