# Varmail 万脉邮箱

Varmail（万脉邮箱）是一个纯 Web 的邮件客户端，采用 Go 单二进制 + 内嵌网页前端 + SQLite 的极简架构，通过标准 IMAP/SMTP 直连邮箱服务商，无需依赖任何第三方邮件网关。一个可执行文件即可拥有完整的收信、发信、联系人与新邮件提醒体验。

## 功能特性

- **多账号统一管理**：所有邮箱账号纵向并列展示，可同时展开多个账号的文件夹，无需切换账号；支持自定义备注名与发件人昵称
- **17 个服务商预设**：163 / QQ / Foxmail / Gmail / Outlook / iCloud / Yahoo / Yandex 等开箱即用，未知域名自动探测 IMAP/SMTP 主机
- **Outlook OAuth2**：采用微软设备码授权流程（Device Code Flow），无需回调地址，本地与服务器部署均可用；兼容不支持基本认证的现代邮箱
- **完整收发体验**：附件收发、草稿保存、已发送自动归档、HTML 邮件沙箱渲染（外网图片经代理转发防 IP 泄露）、签名、星标
- **全局搜索**：跨所有邮箱账号搜索，支持按主题 / 发件人 / 收件人 / 正文 / 附件名多选范围（胶囊标签切换），不选则全范围搜索，结果标注命中字段
- **历史邮件收取**：按周 / 月 / 季 / 全部设置收取范围，设置页可随时扩大范围增量补收；列表滚动到底自动加载更多，无更多时提示去设置中收取历史邮件
- **增量同步**：拉取服务器新增邮件的同时，自动清理在其他客户端已删除的邮件，并全量对齐已读 / 星标状态
- **高效邮件操作**：列表编辑模式批量标已读/移动/删除、一键全部已读、未读计数实时刷新
- **联系人**：自动从往来邮件采集、手工维护，支持 CardDAV 同步
- **亮暗主题**：设置中一键切换亮色 / 暗色外观，本地记忆，刷新不闪屏
- **Windows 托盘提醒客户端**：新邮件 Toast 弹窗（多邮箱区分发件人）、开机自启、彩色连接状态；右键菜单按「邮箱未读」与「操作」分组，未读数定时校准；GUI 子系统构建，无命令行窗口；服务端内嵌客户端，网页一键下载
- **版本号管理**：服务端与客户端各自独立的四段式版本号（a.b.c.d），网页侧栏展示服务端版本，托盘菜单展示客户端版本，旧版客户端连接后自动提示更新
- **移动端适配**：窄屏抽屉式侧栏 + 底部标签栏
- **数据目录可配置**：支持命令行参数 / 环境变量 / 引导配置文件指定，内置迁移工具（SQLite 一致性快照）与网页端重启入口

## 快速开始

### 下载运行（Windows）

1. 运行 `varmail.exe`（双击或命令行启动），服务监听 `http://localhost:8947`
2. 浏览器打开后注册 Varmail 本地账号，再添加你的邮箱账号（密码 / 客户端授权码 / OAuth2 授权）
3. 侧栏底部「下载客户端」可获取 Windows 托盘提醒程序（需与服务端在同一台电脑运行）

### 源码构建

依赖 Go 1.27+，无需 CGO：

```powershell
# 1. 先编译客户端到 assets/（服务端通过 go:embed 内嵌它，顺序不能颠倒）
go build -ldflags "-H windowsgui -s -w" -o assets/varmail-notifier.exe ./cmd/notifier

# 2. 再编译服务端
go build -o varmail.exe .
```

Linux 交叉编译：

```powershell
$env:GOOS="linux"; $env:GOARCH="amd64"; $env:CGO_ENABLED="0"
go build -ldflags "-s -w" -o varmail .
$env:GOOS=""; $env:GOARCH=""; $env:CGO_ENABLED=""
```

### Linux 服务器一键部署

上传发布包（`varmail` 二进制 + `deploy.sh`）到服务器同一目录后执行：

```bash
sudo bash deploy.sh
```

脚本自动完成：安装二进制到 `/opt/varmail`、写入 systemd 服务（开机自启、崩溃自动重启）、放行防火墙端口。数据保存在 `/var/lib/varmail`。重复执行即可升级版本，数据不受影响。

## 数据目录

默认位于 `%AppData%\Varmail`（Windows）或 `~/.config/Varmail`（Linux），包含：

| 文件 | 说明 |
|------|------|
| `varmail.db` | 全部用户、邮箱账号、邮件缓存、联系人 |
| `key.secret` | AES-256-GCM 主密钥（加密存储邮箱密码），**务必备份且不可外泄** |

指定数据目录的优先级：`-data-dir` 参数 > `VARMAIL_DATA_DIR` 环境变量 > `varmail.conf` 引导配置 > 默认目录。

## 安全说明

- 邮箱密码经 AES-256-GCM 加密落库，Varmail 登录密码使用 PBKDF2-HMAC-SHA256 散列
- 服务为纯 HTTP，公网部署建议前置 Nginx 等反代并配置 HTTPS；反代 `/api/notifier/stream`（SSE）时需关闭 `proxy_buffering`
- 邮件正文在禁用脚本的沙箱 iframe 中渲染，外网图片经服务端代理加载

## 项目结构

```
main.go              入口：路由、go:embed、后台同步
internal/api         REST API（认证、账号、邮件、联系人、SSE、OAuth2）
internal/mailbox     IMAP/SMTP 客户端、MIME 解析、UTF-7、同步引擎
internal/store       SQLite 存储层（用户/账号/邮件/联系人/附件）
internal/cryptox     AES-256-GCM 凭证加解密
internal/preset      服务商预设与主机探测
internal/oauth2      微软设备码授权流程
internal/contacts    CardDAV 联系人同步
internal/appconf     引导配置与数据目录解析
internal/version     版本常量（服务端/客户端独立四段式版本号，驱动更新检测）
cmd/notifier         Windows 托盘提醒客户端（源码）
scripts/deploy.sh    Linux 一键部署脚本
web/                 网页前端（原生 HTML/CSS/JS，构建时内嵌）
```

## 开源许可

仅供学习与个人使用。
