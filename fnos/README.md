# 万脉邮箱 · 飞牛 fnOS 应用包

将 [万脉邮箱（Varmail）](../README.md) 打包为飞牛 fnOS（fnnas）可安装的 `.fpk` 应用的打包目录（已从原独立仓库 `VarMail-fnOS` 合并入主仓库 `fnos/` 目录）。

| | |
|---|---|
| 应用标识 | `site.codefarm.varmail` |
| 应用名称 | 万脉邮箱 |
| 当前版本 | `1.1.0-2`（对应服务端 `1.1.0.2`，配套 Windows 提醒客户端 `1.1.0.1`） |
| 开发者 / 发布者 | 代码农场 |
| 端口 | `8947`（默认仅监听 IPv4 `0.0.0.0:8947`，关闭 IPv6 通配监听） |
| 平台 / 最低系统 | x86 / ARM64 / fnOS `1.2.0` |

交付包 `*.fpk` 为构建产物，**不入库**（见仓库根目录 [.gitignore](../.gitignore)），在本地执行打包脚本后生成到 `fnos/dist/`。

## 安装

1. fnOS「应用中心」→**手动安装** → 选择 `site.codefarm.varmail.fpk`
2. 安装后桌面出现「万脉邮箱」图标，点击即打开 `http://NAS地址:8947`；也可在应用中心点「打开」
3. 首次访问需注册万脉邮箱本地账号，再添加你的邮箱账号（密码 / 客户端授权码 / OAuth2 授权）

> 服务为**纯 HTTP**，建议仅在可信内网使用；公网部署请前置反向代理并配置 HTTPS。

## 数据与日志

服务以 `VARMAIL_DATA_DIR` 指向应用的 var 目录运行，数据库、密钥与日志都保存在其中：

| 内容 | 路径 |
|------|------|
| 数据（`varmail.db`、`key.secret`） | 应用 var 目录，通常为 `/vol*/@appdata/site.codefarm.varmail/` |
| 运行日志 | 应用 var 目录下的 `varmail.log` |

升级默认**不会删除**该目录，卸载时可在卸载向导中自主选择「保留应用数据（默认）」或「完全删除所有数据与配置」。其中 `key.secret` 是邮箱密码的加密主密钥，**务必备份且不可外泄**。

## 目录结构

```
fnos/
  fpk/varmail/            fpk 打包项目
    manifest              应用元信息（标识、版本、端口、平台、更新日志）
    cmd/                  fnOS 生命周期脚本（bash，必须 LF）
      main                  启动 / 停止 / 状态（fnOS 据此拉起与守护服务）
      install_*            安装前、安装后（补可执行权限）
      upgrade_*            升级前、升级后（补可执行权限）
      uninstall_*          卸载前后（支持按卸载向导选择保留或清空数据目录）
      config_*             配置钩子
    config/
      privilege             运行身份：run-as=package，用户/组 varmail
      resource              资源限额（空）
    wizard/
      install              安装向导页面（访问方式、数据说明、安全提示）
      uninstall            卸载向导页面（数据保留/完全删除选项）
    app/
      varmail               Linux 服务端二进制（构建产物，不入库）
      ui/                   桌面图标入口（.url 指向 :8947）与图标
    ICON.PNG / ICON_256.PNG 应用图标（64 / 256）
  tools/
    fnpack.exe             官方打包工具 1.3.4（本地工具，不入库）
    fixfpk/main.go         修正 fpk 内权限位的工具
  cert/                    飞牛开发者签名证书与私钥（本地保存，严禁入库）
  docs/store/              飞牛应用中心上架素材（文案与宣传图）
  build-fpk.ps1            一键交叉编译 + 签名打包 + 修正权限脚本（x86 + arm）
```

## 构建与打包

在仓库根目录（`d:\workspace\dev\VarMail`）执行一键脚本即可同时打包 `x86` 与 `arm`（ARM64）双架构 `.fpk`（需要 Go 1.24+，无需 CGO）：

```powershell
# 默认使用 fnos/cert/ 开发者证书签名，输出到 fnos/dist/
.\fnos\build-fpk.ps1

# 仅构建单个架构，或本地无签名测试包：
.\fnos\build-fpk.ps1 -Platforms x86
.\fnos\build-fpk.ps1 -NoSign
```

脚本会自动：
1. 从仓库根目录交叉编译 Linux `amd64` / `arm64` 服务端二进制到 `fnos/fpk/varmail/app/varmail`；
2. 切换 `manifest` 的 `platform` 字段（打包完成后恢复为 `x86`）；
3. 调用 `fnos/tools/fnpack.exe build` 签名打包，并经 `go run ./fnos/tools/fixfpk/main.go` 修正外层权限位；
4. 输出 `fnos/dist/site.codefarm.varmail-<platform>-<manifest_version>.fpk`。

升级版本时重复以上流程即可，fnOS 侧为覆盖升级，数据不受影响。

### 版本号规则

版本号以 [internal/version/version.go](../internal/version/version.go) 的 `Server` / `Notifier` 常量为唯一来源。由于 fnOS `fnpack` 校验要求 `manifest` 的 `version` 格式必须为 `x.y.z[-r]`（整数），`fnos/fpk/varmail/manifest` 按 `a.b.c-d` 逐位映射服务端版本号（如 `1.0.0.0` → `1.0.0-0`、`1.0.0.9` → `1.0.0-9`、`1.0.1.0` → `1.0.1-0`）：

- **前三位（a / b / c）**：均不自动修改、也不自动进位，只有明确要求升级时才修改；
- **第四位（d）**：唯一自动递增的位，从 `0` 开始、无最大数值限制；每完成一个功能修改或问题修复 `+1`（如 `1.0.0.9 → 1.0.0.10`）。

### 打包要点（踩过的坑）

- **换行符必须 LF**：`cmd/*`、`wizard/install` 是 bash 脚本，CRLF 会让打包出的应用在 Linux 上无法执行。仓库用 [.gitattributes](.gitattributes) 锁定这些文件为 LF，克隆后不会被转换成 CRLF。
- **权限位必须修正**：fnpack 在 Windows 上打出的包会把**所有文件权限写成 666**，脚本与二进制缺可执行位，装到飞牛上会启动失败。因此打包后必须经 `tools/fixfpk` 重打一遍（外层 `cmd/*` 与目录、内层 `varmail` 二进制均为 0755）。
- **图标须满幅输出**：fnOS 应用中心与桌面图标容器直接按 100% 画布尺寸展示，切勿人为缩圈留透明边距（否则会比其他应用图标小一圈）。`ICON.PNG`、`ICON_256.PNG`、`app/ui/images/icon-64.png`、`app/ui/images/icon-256.png` 需满幅绘制（圆角约 21%，带平滑抗锯齿）。
- **应用介绍多行排版**：`manifest` 的 `desc` 字段为单行 INI 值，但支持 `<br>`、`<b>` 等基础 HTML 标签，可用 `<br>` 实现多行与分段排版。
- **改名要三处同步**：修改 `appname` 时，`manifest` 的 `appname`、`desktop_applaunchname` 与 `app/ui/config` 中 `.url` 的 key 必须一致（key 以 appname 为前缀）；`config/privilege` 中要显式写 `username`/`groupname`，因为含点的 appname 不能作为 Linux 用户名。
- **进程判断要双保险**：`cmd/main` 用 pid 文件加 `pgrep -f` 双重判断——应用支持网页端自重启，重启后 pid 文件会过期。

## 关于万脉邮箱

万脉邮箱是一个纯 Web 邮件客户端，采用 Go 单二进制 + 内嵌网页前端 + SQLite 的极简架构，通过标准 IMAP/SMTP 直连邮箱服务商，无需第三方邮件网关。核心特性：多账号统一管理、17 个服务商预设、Outlook OAuth2 设备码授权、完整收发与附件、跨文件夹搜索、CardDAV 联系人同步、Windows 托盘提醒客户端、移动端适配。详见 [src/README.md](src/README.md)。

## 许可

仅供学习与个人使用。
