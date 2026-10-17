# VariMail 项目记忆

> 本文件是 VariMail 项目的持久化项目记忆，随仓库存放。更换 IDE 或账号后，
> 让 AI 助手"从项目读取项目记忆"，即以本文件为准。

## 部署（用户明确要求记住，每次要求部署就执行到这里）

- 正式服务器：codefarm.site，SSH 端口 50022，用户 root
- **服务器密码不写入本文件**：部署需要密码时先向用户询问一次；用户在本轮会话告知后，本次会话内的后续部署直接使用、无需重复询问；任何情况下都不要把密码写入文件或提交到 git
- 服务器上已有正在运行的万脉邮箱（systemd 服务名 varmail，安装目录 /opt/varmail，数据目录 /var/lib/varmail，端口 8947），含用户正常使用的数据
- 部署流程（用户指定，必须遵守）：先停止原有服务 → 替换二进制文件 → 再启动服务
- Windows 本机无 plink，用 Posh-SSH PowerShell 模块做非交互 SSH/SFTP（已装，用户级）
- 交叉编译：$env:GOOS="linux"; $env:GOARCH="amd64"; go build -o <输出> .（rsrc.syso 在 linux 构建下自动忽略）
- 数据库 schema 用 CREATE TABLE IF NOT EXISTS 自动迁移，升级不破坏现有数据

## 版本号规则（用户指定，必须遵守）

- 三段式 x.y.z：第一段固定为 1；第二段由第三段进位决定；第三段从 0 开始、最大 9
- 触发时机：每次用户要求提交/推送到 git 之前，先把第三段版本号 +1，再推送；第三段为 9 时再升级则第二段 +1、第三段归 0（如 1.2.9 → 1.3.0）
- 服务端（Server）与 Windows 托盘客户端（Notifier）各自独立计数，按本次改动涉及的组件递增，两端都改则都加
- 版本号唯一来源：internal/version/version.go 的 Server / Notifier 常量（2026-10-17 基线：Server 1.2.3，Notifier 1.2.7）

## 功能记录

- 2026-10-17：新增手机微信提醒（PushPlus / Server酱 / WxPusher 三渠道），internal/push 渠道包 + /api/push/* 接口 + 设置页"手机提醒"卡片；30 秒聚合窗口、免打扰时段、token AES-GCM 加密落库（push_configs 表）
- 设置页手机提醒图标：优先使用单色渲染的铃铛符号 🔔︎，避免彩色 emoji 或风格不统一的符号

## 注意事项

- gofmt 仓库约定 CRLF 换行，gofmt -l 会报全仓库文件属正常
- 测试/临时产物放 %TEMP%，不要留在仓库目录
