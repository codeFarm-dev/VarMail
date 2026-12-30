# Varmail 项目记忆

> 本文件是 Varmail 项目的持久化项目记忆，随仓库存放。更换 IDE 或账号后，
> 让 AI 助手"从项目读取项目记忆"，即以本文件为准。
> **同步要求（用户 2026-10-17 指定）：助手每次更新项目记忆，都必须同步写入本文件，两份保持一致。**

## 部署（用户明确要求记住，每次要求部署就执行到这里）

- 正式服务器：主机名 `starlord-s`（或 `10.126.126.6`，EasyTier 内网直连），SSH 端口 `22`，用户 `root`（`ssh root@starlord-s` / `ssh root@10.126.126.6`；已配置本机 ED25519 公钥免密登录）
- 注：2026-11-24 起已关闭公网 `codefarm.site:50022` 的 lucky 端口转发（Web 对外域名仍为 `codefarm.site`）；若项目根目录存在未入库的 `server.local.txt`，需同步将其中的 `HOST` 改为 `starlord-s`（或 `10.126.126.6`）、`PORT` 改为 `22`
- **服务器连接信息（含密码）统一存放在项目根目录的 `server.local.txt`（用户 2026-10-19 指定）**：该文件已加入 .gitignore、绝不提交；每次部署/运维都先从这个文件读取服务器信息（若当前机器无该文件则直接用 `root@starlord-s:22` 免密连接），不要再向用户询问密码
- `server.local.txt` 字段：HOST/PORT/USER/PASSWORD，以及 SERVICE=varmail、INSTALL_DIR=/opt/varmail、DATA_DIR=/var/lib/varmail、BIN_PATH、HTTP_PORT=8947
- 服务器上已有正在运行的万脉邮箱（systemd 服务名 varmail，安装目录 /opt/varmail，数据目录 /var/lib/varmail，端口 8947），含用户正常使用的数据
- 部署流程（用户指定，必须遵守）：先停止原有服务 → 替换二进制文件 → 再启动服务
- **自动部署规则（用户 2026-12-10 指定）**：每次完成代码修改并通过验证后，直接自动执行部署到 `starlord-s`，无需再询问用户确认
- Windows 本机无 plink，用 Posh-SSH PowerShell 模块做非交互 SSH/SFTP（已装，用户级）
- 交叉编译：$env:GOOS="linux"; $env:GOARCH="amd64"; go build -o <输出> .（rsrc.syso 在 linux 构建下自动忽略）
- 数据库 schema 用 CREATE TABLE IF NOT EXISTS 自动迁移，升级不破坏现有数据

## 版本号规则（用户指定，必须遵守）

- 四段式 `a.b.c.d`（2026-12-10 起由三段式切换，基线重置为 `1.0.0.0`；2026-12-12 调整为仅第四位自动递增）：
  - 前三位（`a`、`b`、`c`）：**均不自动修改、也不自动进位，只有用户明确要求升级时才修改**
  - 第四位（`d`）：**唯一自动递增的位**，从 `0` 开始、**无最大数值限制**（不向第三位进位，如 `1.0.0.9 → 1.0.0.10`、`1.0.0.99 → 1.0.0.100`）
- 触发时机：**每完成一个功能修改或问题修复后，立即把第四位版本号 +1**（不等提交 git），这样部署到服务器的二进制始终显示当前版本；提交 git 时不再额外递增，直接随提交入库
- 服务端（Server）与 Windows 托盘客户端（Notifier）各自独立计数，按本次改动涉及的组件递增，两端都改则都加
- 版本号唯一来源：`internal/version/version.go` 的 `Server` / `Notifier` 常量（2026-12-10 四段式基线：Server `1.0.0.0`，Notifier `1.0.0.0`）

## Git 提交规则（用户指定，必须遵守）

- 不要把所有改动合成一条提交：按功能拆分，每个独立的新功能或修复的问题各作为一条提交，提交信息用 feat:/fix:/test: 等前缀写清该条内容
- 每条提交后立即推送到远程仓库（origin/main），不要攒批
- **推送确认规则（用户 2026-12-10 指定）**：推送到远程仓库前必须先询问用户确认，经用户同意后再提交推送
- **发布并提交到 GitHub 全量同步规则（用户 2026-12-29 指定，必须遵守）**：以后每次用户要求「发布并提交到 GitHub」时，**所有与版本相关的项必须一起同步更新、提交并发布**，不得遗漏任何一环：
  1. 代码与 `internal/version/version.go`（Server / Notifier 版本号）；
  2. 仓库根目录 `version.json`（版本号、更新说明与对应 Release 附件下载链接一致）；
  3. 若客户端（Notifier）版本有变化：编译最新 `dist/varmail-notifier-windows-amd64.exe`，在 GitHub 创建/更新对应 `v<Notifier版本>` Release 并上传可执行文件附件，同时触发 `https://purge.jsdelivr.net/gh/codeFarm-dev/VarMail@main/version.json` 刷新 CDN 缓存；
  4. 同步更新飞牛打包元信息（`fnos/fpk/varmail/manifest`、`fnos/docs/store/app-intro.txt`），并按需重新生成双架构 `.fpk`；
  5. 同步更新 `PROJECT_MEMORY.md` 变更记录后提交并推送到 `origin/main`。
- 配合版本号规则：版本号在**功能完成时**已递增（见版本号规则），提交 git 时直接使用当前版本号，不再重复递增

## 功能记录

- 2026-10-17：新增手机微信提醒（PushPlus / Server酱 / WxPusher 三渠道），internal/push 渠道包 + /api/push/* 接口 + 设置页"手机提醒"卡片；30 秒聚合窗口、免打扰时段、token AES-GCM 加密落库（push_configs 表）
- 设置页手机提醒图标：优先使用单色渲染的铃铛符号 🔔︎，避免彩色 emoji 或风格不统一的符号
- 2026-10-17：修复移动端搜索面板不显示：app.css 移动端媒体查询（640px）里 .search-modal 被改为 position:fixed 但未重设 top，继承了桌面的 top:100%（视口高度）导致面板被定位到屏幕外；改回 position:absolute 锚在头部下方（左 8px 右 8px 保留），桌面端行为不变
- 2026-10-17：列表头部邮箱徽标的底色与文字色改为与账号头像圆标一致（colorOf(备注名||邮箱) 哈希配色），切换账号时颜色跟随
- 2026-10-17：新增邮箱主题色：7 个预设色（色相 0/35/80/140/200/260/330，底 hsl(h 52% 91%) 文字 hsl(h 48% 31%)）+ "自动"（名称哈希）；accounts 表新增 color 列（-1=自动），添加邮箱表单与设置页账号面板均有色点选择器，选中即保存（/naming 接口仅带 color 字段时只更新颜色不覆盖备注）；应用于侧边栏头像、设置页头像、列表头部徽标
- 注意：浏览器可能缓存旧版 app.js，验证前端改动时需 Ctrl+F5 强制刷新
- 2026-10-17：新增用户反馈功能，侧边栏版本号旁悬浮小图标，点击自动打开写信窗口，预填收件人 code_farm@outlook.com、主题"万脉邮箱问题反馈"、发件人为账号第一个邮箱
- 2026-10-17：新增左侧邮箱账号拖拽排序功能，sort_order 字段持久化到 accounts 表，拖拽后即时生效并保存，刷新重启保持顺序
- 2026-10-17：邮件列表顶部标题行新增当前邮箱备注名徽标（无备注/备注为空白/纯空格时显示邮箱地址），服务手机端侧边栏不可见的场景，电脑端同样显示；通讯录视图隐藏；后改为徽标在上/文件夹名在下的紧凑两行布局，标题区可收缩，长备注不会把右侧按钮顶出界，行高基本不变；文字对齐方案：徽标药丸保持原位，文件夹名行右移一个内边距宽度（8px），使下方文字与徽标内文字精确对齐（用户否决了药丸左移的方案）
- 2026-10-17：统一文件夹显示名：列表顶部标题与"移动到"对话框改用 mailboxShortName（与左侧侧边栏一致：INBOX 显示"收件箱"，其余文件夹用 displayName），修复列表标题显示原始 INBOX 的不一致
- 2026-10-17：列表顶部布局最终定稿：邮箱徽标在上、文件夹名与"xx 封"在下的紧凑两行布局（徽标与文件夹名文字通过 title-row 左移 8px 对齐，即 1.3.3 时的状态）；中间试验过的"文件夹名独占一行""左右两列"方案均被用户否决后回退
- 2026-10-17：统一设置页间距（Server 1.4.1）：.s-account 改为 flex column + gap:14px 统一区块间距（账号头部/收取历史/备注名昵称/主题色/邮件签名），区块内标签-控件间距统一 8px；.s-syncprog、.s-sig 的散乱 margin 归零交给父级 gap；.s-naming 补上缺失的样式（此前无任何 CSS 规则导致区块贴死）；.s-sig-label 全局 margin-bottom 6px→8px，.s-range/.s-naming 内 label margin 归零避免与 gap 叠加；CSS 缓存参数升为 app.css?v=20261017a
- 2026-10-17：Windows 托盘客户端新增未读邮件图标变色（Notifier 1.2.8）：预生成常态（白 V 折线）/未读（橙红 #E8563D V 折线）双图标，按 fetchAccounts 未读总数 >0 切换；tooltip 同步显示"N 封未读"；未读刷新沿用现有时点（连接成功/新邮件/30s 轮询）；服务端二进制重新编译以嵌入新 notifier.exe（Server 保持 1.4.1）
- 2026-10-19：写信窗口"发件人"头像配色改为跟随该账号主题色（Server 1.4.2）：renderFromPicker 里触发按钮头像与下拉各账号头像均由内联样式取 accColor(a) 的 bg/fg，取代原先固定 var(--brand)+白字；与侧边栏账号头像配色统一；index.html 的 app.js 缓存参数升为 v=20261019a
- 2026-10-19：修复写邮件窗口粘贴的表格只能居中、无法靠左（Server 1.4.3）：根因是 CKEditor 5 内置内容样式给表格容器 `figure.table` 设了 `display:table`（收缩到内容宽）+ `.ck-content .table:not(.layout-table){margin:.9em auto}`，窄表格被 auto 边距自动居中；且 alignment（text-align）工具栏在表格内 isEnabled=false、对表格无效，界面上也没有"表格属性"按钮，所以用户没有任何手段改成靠左。修复：app.css 加 `.editor-shell .ck-content .table:not(.layout-table){margin-left:0;margin-right:auto}`（4 类选择器，特异性高于 CKEditor 内置的 3 类，压过它）→ 表格默认贴左；index.html 的 app.css 缓存参数升为 v=20261019b。已用本地测试页（%TEMP%\cktest，加载同版本 ckeditor5.umd.js）验证：修复前 figure 边距 203/203px（居中），修复后 0/406px（贴左）
- 2026-10-19：修复"编辑时表格正常、发出去后内线变粗且整体缩进"（Server 1.4.4）：根因是编辑器里的观感由 `.ck-content` 样式提供，而这两条样式邮件客户端里没有——①`figure.table` 在邮件客户端用浏览器默认 `margin:1em 40px`，导致表格相对正文左缩进约 41px、上下各 17px 留白；②CKEditor 的 `.ck-content ... >table{border-collapse:collapse}` 缺失，客户端默认 `separate`，相邻单元格各自 1px 边框叠成 2px 的"粗线"。修复：app.js 的 fixPastedTables（发送/存草稿前对 getData() 输出做归一化）新增两步——把 `<figure class="table">` 外壳替换为其中的 `<table>`；给没有 border-collapse 的 `<table>` 补上内联 `border-collapse:collapse;border-spacing:0`。本地验证（%TEMP%\cktest2，裸渲染模拟邮件客户端）：修复前 border-collapse=separate、相邻格间隙 2px、左偏移 41px/上偏移 17px；修复后 collapse、间隙 0、偏移 1px。index.html 的 app.js 缓存参数升为 v=20261019b
- 2026-11-24：修复粘贴纯文本误转表格，并统一外部粘贴保真度与预览/发送一致性（Server 1.4.5）：
  1) 原 `ClipboardPipeline.inputTransformation` 的 `buildTableFromPlainText` 只要任意一行出现 `\t` 就把整段纯文本甚至富文本强行替换成 `<table>`（导致外部复制带换行的普通文本自动变表格）。现改为仅当剪贴板 HTML 明确带电子表格标记（Excel/WPS ET）且不含 `<table>`、同时纯文本为至少 2 行且每行列数一致的矩形 TSV 时才触发兜底；纯文本（无 `text/html`）直接按默认文本格式显示，并在 `clipboardInput` 保留行首缩进空格不被折叠；
  2) `fontFamily` 与 `fontSize` 开启 `supportAllValues: true`，`inlineOfficeStyles` 跳过 `@page/@font-face/@media print`、优先用 `el.matches()` 精确匹配选择器、把 `<body>` 可继承字体/字号/颜色/行高下发到子元素，并统一替换 `windowtext` 为 `#000000`；
  3) 统一编辑区预览与发出邮件样式：`app.css` 统一 `.editor-shell .ck-content` 基础字体为 `var(--font)`（14.5px / 行高 1.75），恢复 `* { margin:0; padding:0 }` 抹掉的 `ul/ol` 缩进与 `h1-h6` 间距，修复暗色模式 `.mail-iframe` 拼写错误为 `.mail-frame`；`app.js` 将 `fixPastedTables` 升级为 `normalizeComposeHTML`，在拆 `<figure class="table">` 时继承尺寸与对齐类、为无内联样式的 `p/ul/ol/h1-h6/blockquote/pre/code/hr/a/table/td/th/.c-signature` 补齐与编辑区一致的内联样式（不覆盖外部粘贴自带样式）；`internal/mailbox/send.go` 的 `wrapHTML` 同步设置匹配的基础字体、字号、行高与正文色。index.html 的 `app.css`、`app.js` 缓存参数升为 `v=20261124a`

- 2026-12-03：修复「标记已读类操作点击后无任何提示」（Server 1.4.6）：
  1) 根因不在代码——线上前端 app.js 与本地逐字节一致，后端 /read-all、/flags 接口在 outlook/bycctec/126 账号实测 200 且 0.08–3.2s 内返回；只有 foxmail 账号（imap.qq.com，121.14.22.61/183.47.102.176:993）TCP 可连但不返回 IMAP greeting，请求稳定挂起 100s 无响应，journalctl 全天每 8 分钟报一次 i/o timeout。两个按钮共用「先连 IMAP 设 \Seen，成功后才写本地库」路径，故一起失效。
  2) 前端改造（app.js）：toast 增加第三参数 ms=0 表示常驻；request 增加可选 timeoutMs，用 AbortController 超时中断，超时抛中文提示「邮箱服务器响应超时（25 秒），操作可能未生效，请检查该邮箱账号的连接后重试」；新增常量 IMAP_OP_TIMEOUT=25000，所有 IMAP 写操作（read-all、flags read/unread/star、move、delete）均传该超时；read-all/多选 read/delete/move 点击后立即 toast「正在…请稍候…」（常驻直到结果提示替换），失败提示延长到 6s。index.html 的 app.js 缓存参数升为 v=20261203a。
  3) 未改后端：web 资源 go:embed 进二进制，需重新编译部署才能让前端改动生效（版本号已升 1.4.6，待部署）。后续可考虑把 connect 阶段纳入后端总超时，避免账号锁被长期占用。
  4) 排查时用现有会话实测触发了真实标记操作：账号1 outlook 收件箱 8 封未读被标为已读、账号2 一封被标为已读（已如实告知用户）。

- 2026-12-03：新增邮箱账号连接健康状态与侧栏异常提示（Server 1.4.7）：
  1) 后端 `internal/mailbox/health.go`：Manager 新增 healthMu/health map；`withClientTimeout` 用命名返回值 + defer 统一记录每次 IMAP 连接结果（后台同步、打开邮件、标记/删除/移动均覆盖）；错误按 OAuth2 授权、TLS 握手、授权码/密码、超时、网络/DNS、网易 IMAP ID 等归类，生成 `reason`（原因）+ `hint`（处理建议）+ 原始错误详情 + 最后检测时间；成功时自动清除异常。
  2) `CheckConnection` 用独立的完整登录探测（TCP dial 6s、总 deadline 15s），不复用持久连接、不影响现有会话；新增 `POST /api/accounts/{id}/health-check`；`GET /api/accounts` 为每个账号附带 `health` 字段（store.Account 新增非落库字段 AccountHealth）。
  3) 前端：侧栏账号头对 `health.status==='error'` 显示红色警告图标与左侧红边，点击弹出连接状态窗口（原因/建议/最后检测/原始错误），可「重新检测」；每 30 秒轮询 `/api/accounts` 刷新状态（仅状态变化时重绘侧栏）；app.js/app.css 缓存参数升为 v=20261203b。
  4) 用途：foxmail（imap.qq.com）这类服务器连不上时，用户无需点击操作即可在侧栏看到异常标记及原因/建议，不必再遇到「点了没反应」。
  5) 1.4.8 修正：首次部署实测发现 foxmail 的 health-check 超过 70 秒仍不返回。根因是 go-imap v2 的 `imapclient.read()` 会调用 `SetReadDeadline(30s)` / `SetReadDeadline(0)`，覆盖探测连接上预先设置的绝对 deadline，服务器静默时探测无限挂起。修复：新增 `boundedConn`，把 SetDeadline/SetReadDeadline/SetWriteDeadline 全部钳制到同一个绝对截止时间，探测连接先经它包装再交给 tls.Client / imapclient；新增 clamp 单测。主动检测现在稳定在 15 秒内返回。

- 2026-12-03：后台账号同步改为并行（Server 1.5.0）：`main.go` 的 `backgroundSync` 原先串行遍历账号，`TrySyncAccount` 遇到无响应账号（如 foxmail 的 imap.qq.com）会阻塞整轮，其他账号的健康状态也因此延迟刷新。现抽出 `syncAccountsParallel`，每账号一个 goroutine，通过信号量限制最多 4 个并发（避免国内邮箱服务商对同 IP 连接数风控），单账号 panic 被 recover 隔离；每轮独立起 goroutine 调度，卡住的账号不会延迟其他账号的下一轮（`TrySyncAccount` 的 TryLock 保证同账号不重叠）；每轮结束打印账号数与耗时日志。新增 `main_test.go` 验证并行启动、并发上限与 panic 隔离；`go test ./...` 全部通过。线上部署后 `ss` 可见 4 个账号同时建立 993 连接，确认并行生效。

- 2026-12-03：修复「删除账号点了没反应、删不掉」（Server 1.5.1）：
  1) 根因：`api.deleteAccount` 在删库前调用 `mgr.CloseAll()`，该方法逐个账号同步等待 `connEntry.mu`。线上 foxmail（imap.qq.com）自动同步每轮卡约 8 分钟并持有连接锁（journalctl 可见 8m0s 的同步轮次），CloseAll 卡在等待该锁上，DELETE 请求一直挂起；前端 `api.del` 无超时也无"处理中"提示，表现为点了没反应。线上数据库实测 4 个账号仍在，删除确未生效。
  2) 后端：`internal/mailbox/client.go` 新增 `CloseAccount(id)`——只关闭被删账号的连接，从 entries/health/progress 中清理该账号状态；若连接正被操作占用则用 goroutine 异步等锁关闭，绝不阻塞调用方。`api.deleteAccount` 改用该方法（保留 CloseAll 仅用于进程退出）。
  3) 前端：`api.del` 支持 timeoutMs；`removeAccount` 点击后立即 toast「正在删除账号，请稍候…」常驻提示，DELETE 超时 15 秒并在失败时恢复按钮状态、延长错误提示；index.html 缓存参数升为 v=20261203c。
  4) 新增 `internal/mailbox/client_close_test.go` 验证连接被占用时 CloseAccount 不阻塞；`go test ./...` 全部通过。
  5) 已部署（2026-12-03 19:45）：交叉编译后按「停服 → 备份 → 替换 → 启动」流程上线，原二进制备份为 `/opt/varmail/varmail.bak-20261203-194546`；服务 active、HTTP 200，线上二进制含 1.5.1 与 v=20261203c 资源。

- 2026-12-03：修复「添加邮箱时服务器连不上，界面一直显示正在验证并连接」（Server 1.5.2）：
  1) 根因：`addAccount` / `oauthStatus` 保存前调用 `mgr.TestConnection`，它走 `connEntry.connect` + `idleTimeoutConn`（120s 静默超时），但 go-imap 登录阶段会调用 `SetReadDeadline(0)` 覆盖它；foxmail（imap.qq.com）接受 TCP 后静默无 greeting 时登录可挂数分钟，前端 `api.post` 无超时，按钮一直转圈。
  2) 后端：`probeConnection` 增加 dialTimeout/totalTimeout 参数，供健康检测与添加账号共用；`TestConnection` 改为复用这条 boundedConn 路径，拨号 20s、总时限 30s，超时返回中文提示「连接邮箱服务器超时（30s）…」，不再误报授权码错误。
  3) 前端：添加账号请求带 35s 超时（留 5s 余量），按钮文案改为「正在验证并连接（最多 30 秒）…」；缓存参数升为 v=20261203d。
  4) 新增 `internal/mailbox/test_connection_test.go`：用「接受 TCP 但永不回 greeting」的本地服务器验证 300ms 内返回错误；`go test ./...` 全通过。**尚未部署**，需重新编译部署。

- 2026-12-03：优化添加邮箱页手动设置（Server 1.5.3）：
  1) 需求：邮箱地址能自动识别服务商时，服务器参数要预填到「手动设置服务器参数」面板里；未识别则留空。
  2) `app.js` 新增 `findPreset()`（复用 `detectHint` 的查找逻辑）与 `fillAdvancedFromEmail()`，监听 `#fEmail` 的 input 事件按域名匹配 `window.__presets`，命中则回填 IMAP/SMTP 主机、端口、加密共 6 个字段，未命中全部清空（后端仍按通用 `imap.域名/smtp.域名` 默认值处理，行为不变）。
  3) 用 `advancedFilledDomain` 记录上次填充的域名：域名不变时不重复覆盖，避免改邮箱前缀或手动微调参数后被冲掉；`resetAddForm()` 重置该状态。
  4) `index.html` 给两个加密下拉框加 `<option value="">请选择</option>` 作为默认项（空值后端会回落到预设加密方式）；`app.js`/`app.css` 缓存参数升为 v=20261203e。未改后端。
  5) Node 桩测验证：qq.com 命中回填 imap.qq.com/993/ssl 与 smtp.qq.com/465/ssl；未知域名 6 项全空；同域名手动改动不被覆盖；outlook.com 回填 587/starttls。`node --check` 通过。
  6) 已部署（2026-12-03 20:07）：交叉编译后按「停服 → 备份 → 替换 → 启动」流程上线，原二进制备份为 `/opt/varmail/varmail.bak-20261203-200731`；本次线上从 1.5.1 直接升到 1.5.3（含此前未部署的 1.5.2 连接超时修复）。验证：服务 active（PID 1008507）、HTTP 200、首页缓存参数 v=20261203e、运行二进制含 1.5.3、journalctl 重启日志干净无报错。

- 2026-12-10：防风控 IMAP 同步降频与失败退避优化（Server 1.5.4）：
  1) 背景：原后台同步每 1 分钟遍历全部文件夹执行 `LIST` + `SELECT` + `STATUS` + `UID SEARCH NOT SEEN` + `UID SEARCH ALL` + `FETCH FLAGS`，且失败后无退避持续重连，极易触发 QQ/Foxmail 等邮箱服务商的频率限制或静默丢包。
  2) 新增 `internal/mailbox/throttle.go` 与 `throttle_test.go`：
     - 后台同步周期由 1 分钟调整为 3 分钟（`BackgroundSyncInterval`，`main.go` 引用）；
     - 账号级连续失败指数退避（5m → 15m → 30m → 1h → 2h），冷却期内后台同步直接跳过不建连；手动同步、健康检测成功或任意 IMAP 操作成功时自动清零退避；删除账号时同步清理节流状态；
     - `withClientTimeout` 仅在复用旧持久连接且非超时错误时才自动重连重试一次，避免刚建连或服务端超时时立即二次重连；
     - 后台分级同步：文件夹列表 `LIST` 缓存 15 分钟复用；`INBOX` 每轮检查，非 `INBOX` 文件夹至少间隔 15 分钟再同步；手动同步（`SyncAccount`）与首次同步（`InitialSync`）仍执行全量同步；
     - 文件夹 `STATUS` 优先快速跳过：后台同步先查 `STATUS`，若 `UIDVALIDITY/UIDNEXT/Total/Unread` 均无变化且距上次深度对齐不足 30 分钟，直接更新同步时间返回，跳过 `SELECT` / `UID SEARCH ALL` / `FETCH FLAGS`（不返回 `UIDNEXT` 的网易 Coremail 不会误跳过）；
     - 为 QQ/Foxmail 账号在服务端支持 `ID` 扩展时发送可选 `IMAP ID` 客户端身份声明（使用 `version.Server`），失败不中断连接。
  3) 验证：`go test ./... -count=1` 与 `go build ./...` 全部通过。

- 2026-12-10：参考主流开源邮件客户端进一步增强防风控能力（Server 1.5.5）：
  1) 认证失败熔断 + 退避随机抖动（`internal/mailbox/throttle.go`）：
     - `recordBackoffFailure` 区分明确认证失败（授权码/密码错误、OAuth2 失效，排除超时）与网络/超时失败：认证失败直接熔断后台自动同步（`authPaused=true`），不再反复用错误凭据敲服务器导致封 IP；手动同步、重新检测或任意操作恢复成功时自动解除；
     - 普通网络/超时退避阶梯（5m → 15m → 30m → 1h → 2h）叠加 ±20% 随机抖动（`jitteredBackoff`），防止多账号同时重连。
  2) 增量同步大邮件按需懒加载正文（`internal/mailbox/client.go`）：
     - 新增 `fetchSmart` / `selectAutoFullUIDs` / `fetchFullUIDs`，常规与增量同步先拉轻量元数据，仅对体积 `<= 256KB`（`maxAutoFullFetchBytes`）的小邮件自动预拉全文；含大附件的大邮件仅缓存元数据，点开时由 `OpenMessage` 懒加载正文，避免后台同步突发大流量触发国内邮箱风控；全文预拉失败时自动降级保留元数据不中断同步。
  3) 测试：`internal/mailbox/throttle_test.go` 补充抖动区间、认证失败熔断与解除、`selectAutoFullUIDs` 大小过滤单测，`go test ./... -count=1` 全部通过。
  4) 已部署（2026-12-10 13:18）：交叉编译 `GOOS=linux GOARCH=amd64`（sha256 `b26bfd94…`，33.2MB），按「备份 → 停服 → 替换 → 启动」上线至 `starlord-s`，备份 `/opt/varmail/varmail.bak-20261210-131802`；本次线上从 `1.5.3` 直升 `1.5.5`（含 `1.5.4` 与 `1.5.5` 全部防风控改动）。验证：服务 `active`（PID 1039364）、HTTP `200`、二进制含 `1.5.5`。

- 2026-12-10：定位并根治 Foxmail / QQ 邮箱连接稳定超时 30s 的真正原因（Server 1.5.6）：
  1) **真正根因（并非 IP 被封！）**：在 `starlord-s` 上实测 `openssl s_client -connect imap.qq.com:993` 及带 `DebugWriter` 的 Go 探针发现，TLS 握手与 `* OK ... QQMail XMIMAP4Server ready` 均在 200ms 内正常返回；真正原因是 `client.go` 与 `health.go` 为了包装 `idleTimeoutConn`/`boundedConn`，改用 `imapclient.New(tlsConn, opts)` 后**漏调了 `c.WaitGreeting()`**！`go-imap/v2` 的 `imapclient.New` 不等待服务端 greeting 就会立即返回，导致客户端在收到 `* OK` 前抢先发出 `T1 LOGIN ...`（RFC 3501 early-talker 违规）。Outlook/126 宽容缓冲了抢跑命令，而 QQ 邮箱（`XMIMAP4Server`）启用了防抢跑保护，直接静默丢弃提前发出的 `LOGIN`，导致后续一直干等直至超时。
  2) 修复：`internal/mailbox/client.go`（`connEntry.connect`）与 `internal/mailbox/health.go`（`probeConnection`）在 `imapclient.New` 后统一显式调用 `c.WaitGreeting()`，确认收到 greeting 后再发 `LOGIN` / `AUTHENTICATE`。
  3) 验证：在 `starlord-s` 实测加 `WaitGreeting()` 后 `imap.qq.com:993` 341ms 即返回 `LOGIN` 响应；`internal/mailbox/test_connection_test.go` 新增 `TestProbeConnectionWaitsForGreetingBeforeLogin` 模拟防抢跑服务器防回归；`go test ./... -count=1` 全部通过。
  4) 已部署（2026-12-10 13:50）：交叉编译 Linux amd64（sha256 `156e1614…`），按「备份 → 停服 → 替换 → 启动」上线至 `starlord-s`，备份 `/opt/varmail/varmail.bak-20261210-135038`；服务 `active`（PID 1040255）、HTTP `200`、二进制含 `1.5.6`。用户实测添加并登录 Foxmail 邮箱已恢复正常。
  5) 同步将 `starlord-s` 主机信息写入并重构为规范表格格式的 `D:\workspace\dev\host_env.txt`。

- 2026-12-10：垃圾邮件文件夹未读角标改为低调灰底样式（Server 1.5.7）：
  1) `web/static/js/app.js` 新增 `isJunkFolder(f)`（优先判断 `f.special === 'junk'`，并兼容常见中英文垃圾邮件夹名称回退），在 `folderItemHTML()` 中为垃圾邮件文件夹的 `.fi-badge` 添加 `is-muted` 类。
  2) `web/static/css/app.css` 调整 `.folder-item .fi-badge.is-muted` 为半透明浅灰底色（浅色 `rgba(98, 116, 138, .14)`、暗色 `rgba(147, 160, 176, .16)`）、`color: var(--muted)` 与 `font-weight: 500`，与收件箱的绿色高亮角标形成区分。
  3) `web/index.html` 将 `app.css`/`app.js` 缓存参数升为 `v=20261210a`。
  4) 已部署（2026-12-10 14:02）：交叉编译 Linux amd64（sha256 `4f1e522f…`，33.3MB），按「备份 → 停服 → 替换 → 启动」上线至 `starlord-s`，备份 `/opt/varmail/varmail.bak-20261210-140209`；服务 `active`（PID `1040404`）、HTTP `200`、首页含 `v=20261210a`、二进制含 `1.5.7`。

- 2026-12-10：新增「将邮件移出垃圾邮箱」功能（Server 1.5.8）：
  1) 前端（`web/static/js/app.js`、`web/index.html`、`web/static/css/app.css`）：新增 `isJunkMailbox(mailboxName, accId)` 与 `inboxFolderName(accId)`；在垃圾邮件阅读区工具栏新增「移出垃圾箱」按钮，正文顶部新增垃圾邮件提示横幅及快捷「移出垃圾箱」按钮；批量操作栏在垃圾邮件夹或选中邮件均为垃圾邮件时显示「移出垃圾箱」图标按钮，一键将单封/多封邮件移至对应账号的收件箱；`app.css`/`app.js` 缓存参数升为 `v=20261210b`。
  2) 后端（`internal/mailbox/client.go`、`internal/store/store.go`）：优化 `MoveMessages`，在 IMAP `MOVE` 返回 `COPYUID` 且目标文件夹 `UIDVALIDITY` 一致时，直接将本地 SQLite 缓存迁移至目标文件夹新 UID（无 `COPYUID` 时退化为删除源缓存），并立即刷新源/目标文件夹未读计数，确保移出后切到收件箱立即可见且侧边栏未读角标实时更新。
  3) 测试：新增 `internal/store/move_test.go`，`go test ./... -count=1` 与 `go build ./...` 全部通过。
  4) 已部署（2026-12-10 15:17）：交叉编译 Linux amd64（sha256 `771f859a…`，33.3MB），按「备份 → 停服 → 替换 → 启动」上线至 `starlord-s`，备份 `/opt/varmail/varmail.bak-20261210-151701`；服务 `active`（PID `1041082`）、HTTP `200`、首页含 `v=20261210b`（2 处）、二进制含 `1.5.8`。

- 2026-12-10：将「移出垃圾箱」改为邮件列表自定义右键菜单（Server 1.5.9）：
  1) 移除阅读区工具栏/横幅与批量操作栏中的「移出垃圾箱」按钮，保留后端 `MoveMessages` 缓存迁移与未读计数刷新逻辑。
  2) `web/static/js/app.js` 屏蔽页面默认鼠标右键（全局 `contextmenu` 阻止默认行为）；在邮件列表项（`#listScroll .mail-item`）上右键弹出自定义菜单（自动防溢出视口边界，支持 Esc/失焦/滚动关闭并高亮目标行）：普通邮件显示「标记已读」（已读邮件置灰禁用）与「删除」（回收站二次确认），垃圾邮件额外显示「这不是垃圾邮件」，点击后移出垃圾邮件文件夹至收件箱。
  3) `web/static/css/app.css` 新增 `.ctx-menu`/`.ctx-item`/`.mail-item.is-ctx-target` 样式（适配浅色/暗色主题）；`web/index.html` 缓存参数升为 `v=20261210c`。
  4) 已部署（2026-12-10 15:38）：交叉编译 Linux amd64（sha256 `0c029cd2…`，33.3MB），按「备份 → 停服 → 替换 → 启动」上线至 `starlord-s`，备份 `/opt/varmail/varmail.bak-20261210-153846`；服务 `active`（PID `1041261`）、HTTP `200`、首页含 `v=20261210c`（2 处）、二进制含 `1.5.9`。

- 2026-12-10：版本号规则由三段式切换为四段式，基线重置为 `1.0.0.0`（Server `1.0.0.0` / Notifier `1.0.0.0`）：
  1) `internal/version/version.go` 更新规则注释，将 `Server` 与 `Notifier` 均置为 `1.0.0.0`，新增 `Next(current string)` 封装四段式进位逻辑（第四位每次功能修改 `+1`，到 `9` 时第三位 `+1` 且第四位归 `0`，第三位无上限，第一、二位保持不变），并新增 `internal/version/version_test.go` 单测覆盖进位与异常输入。
  2) `internal/api/notifier.go` 的 `parseClientVersion` 放宽长度上限至 32（适配第三位无上限的四段式版本串）。
  3) `web/static/js/app.js` 的 `semverTuple` / `semverLt` 改为四段式比较，并向后兼容旧版单数字（`8 → 0.0.0.8`）与三段式（`1.2.8 → 0.1.2.8`）客户端；`web/index.html` 的 `app.js` 缓存参数升为 `v=20261210d`。
  4) 同步更新 `README.md` 与 `PROJECT_MEMORY.md` 的版本号规则说明；重新编译内嵌客户端 `assets/varmail-notifier.exe`；`go test ./... -count=1` 与 `go build ./...` 全部通过。
  5) 已部署（2026-12-10 16:00）：交叉编译 Linux amd64（sha256 `89a5ffa0…`，26.6MB），按「备份 → 停服 → 替换 → 启动」上线至 `starlord-s`；服务 `active`（PID `1041463`）、HTTP `200`、二进制含 `1.0.0.0`。

- 2026-12-10：优化邮件阅读区 HTML iframe 高度自适应与布局（Server `1.0.0.1`）：
  1) `web/static/css/app.css` 将 `.reading-inner` 与 `.mail-frame-wrap` 改为 Flex 纵向布局（`min-height: 100%` / `flex: 1`），`.mail-frame` 设为 `display: block; flex: 1 0 auto; min-height: 240px`，移除 `.mail-text` 多余顶边距。
  2) `web/static/js/app.js` 重构 `renderReading` 中 HTML 邮件 iframe 的高度计算：不再等待所有远程图片 `load` 才调整高度，通过 `requestAnimationFrame`（`watchDoc`）在 `srcdoc` 文档解析后立即绑定 `DOMContentLoaded`、图片 `load`/`error` 与 `ResizeObserver`，测量时先归零高度并保持滚动位置 `scrollTop` 不跳动。
  3) `web/index.html` 的 `app.css` / `app.js` 缓存参数升为 `v=20261210e`；`go test ./... -count=1` 与 `go build ./...` 全部通过。
  4) 已部署（2026-12-10 16:36）：交叉编译 Linux amd64（sha256 `df31a057…`，26.6MB），按「备份 → 停服 → 替换 → 启动」上线至 `starlord-s`；服务 `active`（PID `1041668`）、HTTP `200`、首页含 `v=20261210e`（2 处）、二进制含 `1.0.0.1`。

- 2026-12-12：修复 QQ 等邮箱首次同步“有文件夹无邮件/静默失败”问题并完善主界面同步联动（Server `1.0.0.2`）：
  1) 后端（`internal/mailbox/initial.go`、`internal/mailbox/client.go`）：
     - `InitialSync` 不再静默吞掉文件夹同步错误：打印服务端日志、在 `SyncProgress.Error` 透出可读错误摘要，且无邮件入库并伴随失败时不提升 `max_synced_range`；
     - `initialSyncLimited` / `syncAccountLocked` 优先同步 `INBOX`，并在第一轮 `SEARCH SINCE` 失败时跳过该文件夹（避免空拉后误推进 `LastUID` 导致永久漏收）；若全部文件夹均失败则向 `withClientTimeout` 返回错误以重置断连并更新健康状态；
     - 重构 `initialSyncFolderRange`：先按新到旧分批（100 封/批）拉取并立即落库全部元数据（遇到非标准 `BODYSTRUCTURE` 解析失败自动降级重试 `metaFallbackOptions`），再仅对近期 60 封中 `<= 256KB` 的小邮件按 10 封/批尽力预拉正文（失败保留元数据、点开懒加载），避免单次 `UID FETCH` 拉 60 封大邮件触发 QQ 邮箱断连导致整批作废。
  2) 前端（`web/index.html`、`web/static/js/app.js`、`web/static/css/app.css`）：
     - 邮件列表顶部新增 `#listSyncBanner` 与 `watchCurrentSync` 轮询，进入/切换账号或触发历史补收时实时展示同步进度条与错误重试按钮，并在有新邮件/文件夹完成时自动刷新列表；手动刷新遇到 409（正在后台收取）时自动衔接进度条；
     - 空列表状态在同步中显示「正在同步邮件…」，对 QQ/Foxmail/网易等默认仅开放近 30 天 IMAP 窗口的邮箱及非全量收取范围账号给出清晰提示与「前往设置调整收取范围」快捷入口；`app.css` / `app.js` 缓存参数升为 `v=20261212a`。
  3) 测试与部署：新增 `internal/mailbox/initial_test.go`，`go test ./... -count=1` 与 `go build ./...` 全部通过；交叉编译 Linux amd64（sha256 `dcc43079…`，31.8MB），按「停服 → 备份 → 替换 → 启动」部署至 `starlord-s`，备份 `/opt/varmail/varmail.bak-20261212-182108`，验证服务 `active`（PID `1053395`）、HTTP `200`、首页含 `v=20261212a`（2 处）。

- 2026-12-12：修复首次添加邮箱仅显示“收件箱/星标”两个文件夹，新增 Web 前端 SSE 实时推送（Server `1.0.0.3`）：
  1) 根因：`addAccount`/`oauthStatus` 异步启动 `InitialSync` 时 `startProgress` 在 goroutine 内调用，存在竞态——前端进入主界面立即查 `/sync-progress` 可能拿到 `running: false` 从而停止轮询；且 `initialSyncLimited` 落库全部文件夹后未立即更新 `FoldersTotal`，前端也不会在 `SEARCH` 阶段刷新侧边栏。
  2) 后端实时推送与竞态消除（`internal/mailbox/client.go`、`internal/mailbox/initial.go`、`internal/api/api.go`、`internal/api/notifier.go`、`main.go`）：
     - 新增 `Manager.StartInitialSync`，在返回 HTTP 响应前先同步将进度置为 `running: true`；
     - 新增 `Manager.OnSyncEvent` 回调，在文件夹 `LIST` 落库、`initialSyncFolderRange` 每批邮件入库、文件夹状态更新、同步进度变化与同步完成时触发 `SyncEvent`；
     - 新增需登录鉴权的 Web SSE 接口 `GET /api/events`（独立 `webBroker`，不干扰桌面客户端的 `/api/notifier/stream`），实时推送 `folders`/`messages`/`progress`/`done` 事件；后台常规增量同步发现新邮件（`PublishNewMail`）也同步推送至 Web SSE。
  3) 前端实时刷新与首加兜底（`web/static/js/app.js`、`web/index.html`）：
     - 进入主界面自动建立 `EventSource('/api/events')`，收到 `folders`/`messages`/`done` 事件后防抖（250ms）自动刷新侧边栏文件夹列表、当前邮件列表与顶部同步进度条；登出时自动断开；
     - `watchCurrentSync` 增加 `foldersTotal` 变化检测与 `newlyAdded` 模式（15 秒宽限期）：即使在反代缓冲 SSE 或极速同步完成的场景下，新加账号也会自动补刷文件夹与邮件列表；`app.js` 缓存参数升为 `v=20261212b`。
  4) 测试与部署：`internal/api/notifier_test.go` 新增 `TestWebEventStream`，`go test ./... -count=1` 与 `go build ./...` 全部通过；交叉编译 Linux amd64（sha256 `7b8a9553…`，26.7MB），按「停服 → 备份 → 替换 → 启动」部署至 `starlord-s`，备份 `/opt/varmail/varmail.bak-20261212-192032`，验证服务 `active`（PID `1053824`）、HTTP `200`、首页含 `v=20261212b`。

- 2026-12-12：首次安装无账号时认证页默认定位到「注册」标签（Server `1.0.1.1`，原 `1.0.0.4` 后按用户指令升级为 `1.0.1.1`）：
  1) 后端：`internal/store/store.go` 新增 `HasAnyUser()`；`internal/api/auth.go` 与 `internal/api/api.go` 新增公开接口 `GET /api/auth/status` 返回 `{"hasUsers": bool}`。
  2) 前端：`web/static/js/app.js` 的 `showAuth()` 在显示认证页前查询 `/api/auth/status`，`hasUsers === false` 时默认切到「注册」标签并聚焦 `#rUsername`，已有账号（或请求异常兜底）时切到「登录」标签并聚焦 `#lUsername`；`web/index.html` 的 `app.js` 缓存参数升为 `v=20261212c`。
  3) 测试与部署：`internal/api/notifier_test.go` 新增 `TestAuthStatus`，`go test ./... -count=1` 与 `go build ./...` 全部通过；交叉编译 Linux amd64（sha256 `1e9deaa6…`，26.7MB），按「停服 → 备份 → 替换 → 启动」部署至 `starlord-s`，备份 `/opt/varmail/varmail.bak-20261212-192803`，验证服务 `active`（PID `1053989`）、HTTP `200`、`/api/auth/status` 返回 `{"hasUsers":true}`、首页含 `v=20261212c`。

- 2026-12-12：修复注册/登录页每 5 秒光标自动跳回用户名输入框（保持 Server `1.0.1.1` 不变）：
  1) 根因：`boot()` 中 `bindEvents()` 在检查登录态之前就立即调用了 `loadServerVer()` 与 `checkNotifierUpdate()`，两者均请求需鉴权的 `/api/notifier/client-version`；未登录时返回 401，全局 `request()` 拦截器触发 `showAuth()` 把焦点强行拉回 `#rUsername` / `#lUsername`，且 `loadServerVer()` 捕获错误后每 5 秒循环重试，导致填写昵称/密码时光标反复被抢回用户名框。
  2) 修复（`web/static/js/app.js`、`web/index.html`）：将 `loadServerVer()` / `checkNotifierUpdate()` 的首轮调用移至登录后的 `init()`，并在两函数内增加 `if (!state.user) return;` 守卫；同时在 `showAuth()` 入口判断认证页已可见时直接返回，不再重复切换标签或抢夺焦点；`app.js` 缓存参数升为 `v=20261212d`。
  3) 验证与部署：`go test ./... -count=1` 全通过；交叉编译 Linux amd64（sha256 `3968e1d2…`，26.7MB），按「停服 → 备份 → 替换 → 启动」部署至 `starlord-s`，备份 `/opt/varmail/varmail.bak-20261212-193636`，验证服务 `active`（PID `1054265`）、HTTP `200`、首页含 `v=20261212d`。

- 2026-12-13 / 2026-12-14：修复 Outlook OAuth2 重连瞬态错误未重试及误触发永久熔断（Server `1.0.1.2`，commit `ea88aae`）：
  1) 线上排查（`starlord-s`）：`Variazioni@outlook.com` 在 12-12 21:30、12-13 12:33、12-13 22:48 多次于旧持久连接断开重连时命中微软后端瞬态错误 `imap: NO User is authenticated but not connected.`；线上仍运行 `1.0.1.1`（`Dec 12 19:36`，PID `1054265`），旧版重连路径未走强制刷新与重试，且 `isAuthFailure` 将该错误误判为永久认证失败并置 `authPaused=true`，导致整夜暂停后台同步、次日打开页面持续红标报错（需手动点击重新检测才恢复）。`code_farm@outlook.com` 因邮箱轻（37 封邮件 vs 4254 封、无桌面端多客户端并发）且所在微软后端分片不同，期间未命中该瞬态错误。
  2) 修复（已于 2026-12-13 提交 `ea88aae`）：`internal/mailbox/client.go` 统一建连与重连入口为 `connectEntry`（遇 OAuth2 拒绝等待 1.5s 强制刷新 token 重试，瞬态错误再重试一次）；`internal/mailbox/throttle.go` 的 `isAuthFailure` 排除 `isTransientOAuth2Error`（改为退避自动恢复而非永久熔断）；`internal/mailbox/health.go` 优化错误归类并在 `CheckConnection` 中对瞬态错误自动重试。
  3) 验证与部署（2026-12-14 07:49）：`go test ./... -count=1` 全部通过；交叉编译 Linux amd64（sha256 `2963a7e6…`，31.8MB），按「备份 → 停服 → 替换 → 启动」上线至 `starlord-s`；服务 `active`（PID `1060958`）、HTTP `200`、二进制含 `1.0.1.2`、启动日志干净无报错。

- 2026-12-14：所有未读邮件提示默认排除垃圾邮件文件夹（Server `1.0.1.3`）：
  1) 后端：`internal/mailbox/special.go` 新增 `IsJunkFolder(rawName, attrs)`（优先匹配 `\Junk` 属性，缺失时按 UTF-7 解码后的中英文常见垃圾邮件夹名回退匹配）；`internal/store/store.go` 的 `UnreadSummaryByUser` 支持排除回调；`internal/api/notifier.go` 的 `/api/notifier/accounts` 传入 `mailbox.IsJunkFolder`，使 Windows 托盘图标变色、悬浮提示与右键菜单各邮箱未读数均不再计入垃圾邮件；`internal/api/api.go` 的 `specialKind` 同步回退 `mailbox.IsJunkFolder`。注：新邮件弹窗/微信推送（`emitNewMail`）原本即仅限 `INBOX`，不含垃圾邮件。
  2) 前端（`web/static/js/app.js`、`web/index.html`）：侧边栏垃圾邮件文件夹行不再显示未读角标，账号头部未读总数合计排除垃圾邮件文件夹；`app.js` 缓存参数升为 `v=20261214a`。
  3) 测试与部署：`internal/api/notifier_test.go` 新增 `TestNotifierAccountsExcludesJunkUnread`，`go test ./... -count=1` 与 `go build ./...` 全部通过；交叉编译 Linux amd64（sha256 `a51e87fb…`，31.8MB），按「备份 → 停服 → 替换 → 启动」部署至 `starlord-s`；服务 `active`（PID `1061050`）、HTTP `200`、首页含 `v=20261214a`、二进制含 `1.0.1.3`。

- 2026-12-14：修复 Windows 托盘提醒客户端菜单悬停文字闪烁（Notifier `1.0.0.1`，Server 保持 `1.0.1.3`）：
  1) 根因：`cmd/notifier/menu.go` 调用 `walk.NewCustomWidgetPixels(mw, uint(walk.PaintNoErase), m.paint)` 时误把 `PaintNoErase` 当作 Win32 窗口 `style` 参数传入，导致 `paintMode` 保持零值 `PaintNormal`——每次悬停切换触发 `Invalidate()` 时系统先执行 `WM_ERASEBKGND` 擦屏，再单缓冲直绘整屏底色与逐行文字，引发明显闪烁。
  2) 修复：`cmd/notifier/menu.go` 改传 `style=0` 并调用 `cw.SetPaintMode(walk.PaintBuffered)` 开启 `walk` 内置双缓冲，同时在 `setHover` 中将不可悬停行（`info`/`sep`/`disabled`）归一化为 `-1` 避免无效重绘；`cmd/notifier/settings.go` 的自绘标题栏与按钮同步升级为 `PaintBuffered`；`internal/version/version.go` 将 `Notifier` 升至 `1.0.0.1`。
  3) 编译与部署：先编译内嵌客户端 `assets/varmail-notifier.exe`（sha256 `b7c14712…`）并同步更新根目录 `varmail-notifier.exe` 与 `varmail.exe`；`go test ./... -count=1` 全通过；重新交叉编译内嵌新版客户端的 Linux amd64 服务端（sha256 `08d420a8…`，26.7MB），按「备份 → 停服 → 替换 → 启动」部署至 `starlord-s`；服务 `active`（PID `1061203`）、HTTP `200`、二进制含 `1.0.0.1` 客户端。

- 2026-12-14：修复 Windows 托盘提醒客户端右键菜单在后台刷新时跟随鼠标漂移（Notifier `1.0.0.2`，Server 保持 `1.0.1.3`）：
  1) 根因：菜单打开期间，30 秒未读轮询（`startUnreadPoll`）或新邮件/SSE 状态变化会调用 `syncMenu()` → `popMenu.Refresh()`，而 `Refresh()` 直接复用了 `layoutAndPlace()`，重新调用 `GetCursorPos` 把菜单移动到了鼠标当前位置。
  2) 修复：`cmd/notifier/menu.go` 新增 `xpx`/`ypx` 记录菜单当前位置，将 `layoutAndPlace()` 拆为 `layoutRows()`（仅算行高与尺寸）和 `placeAtCursor()`（仅 `Show()` 弹出时按鼠标定位）；`Refresh()` 保持原位置不变，仅在尺寸变化时原地调整大小、防越界并重设圆角，且保留有效悬停态；`internal/version/version.go` 将 `Notifier` 升至 `1.0.0.2`。
  3) 编译与部署：重新编译 `assets/varmail-notifier.exe`（sha256 `aa07d9f1…`）并同步更新根目录 `varmail-notifier.exe` 与 `varmail.exe`；`go test ./... -count=1` 全通过；交叉编译内嵌 `1.0.0.2` 客户端的 Linux amd64 服务端（sha256 `d8911c60…`），按「备份 → 停服 → 替换 → 启动」部署至 `starlord-s`；服务 `active`（PID `1061402`）、HTTP `200`、二进制含 `1.0.0.2` 客户端。

- 2026-12-14：优化 Windows 托盘提醒客户端多邮箱菜单展示，超出阈值自动折叠汇总（Notifier `1.0.0.3`，Server 保持 `1.0.1.3`）：
  1) 实现：`cmd/notifier/tray.go` 新增 `maxMenuAccounts = 8` 与 `buildAccountMenuItems()`：账号数 ≤ 8 时沿用原平铺展示；账号数 > 8 时仅展开有未读的邮箱（最多 8 个），其余折叠为汇总行（全部无未读显示「全部 N 个邮箱均无未读」、部分有未读显示「其余 M 个邮箱无未读」、未读邮箱超 8 个显示可点击的「另有 K 个未读，共 N 个邮箱…」），确保菜单高度恒定可控、底部操作项始终可点击；`internal/version/version.go` 将 `Notifier` 升至 `1.0.0.3`。
  2) 测试与部署：新增 `cmd/notifier/tray_test.go` 覆盖 5 种边界场景，`go test ./... -count=1` 全通过；重新编译内嵌客户端 `assets/varmail-notifier.exe`（sha256 `d353bc70…`）并同步根目录 `varmail-notifier.exe` 与 `varmail.exe`；交叉编译内嵌 `1.0.0.3` 客户端的 Linux amd64 服务端（sha256 `5aa65988…`），按「备份 → 停服 → 替换 → 启动」部署至 `starlord-s`；服务 `active`（PID `1061540`）、HTTP `200`、二进制含 `1.0.0.3` 客户端。

- 2026-12-14：按用户指令升级版本号（Server `1.0.2.0`，Notifier `1.0.1.0`）：
  1) 修改 `internal/version/version.go`：`Server` 由 `1.0.1.3` 升级为 `1.0.2.0`，`Notifier` 由 `1.0.0.3` 升级为 `1.0.1.0`。
  2) 编译与部署：重新编译内嵌客户端 `assets/varmail-notifier.exe`（sha256 `ff5995b5…`）并同步根目录 `varmail-notifier.exe` 与 `varmail.exe`；`go test ./... -count=1` 全通过；交叉编译 Linux amd64 服务端（sha256 `feee4a50…`，25.5MB），按「备份 → 停服 → 替换 → 启动」部署至 `starlord-s`（备份 `/opt/varmail/varmail.bak-20261214-082229`）；服务 `active`（PID `1061743`）、HTTP `200`。

- 2026-12-14：恢复侧边栏垃圾邮件文件夹未读角标并新增「将发件人所有邮件移出垃圾箱」（Server `1.0.2.1`）：
  1) 前端恢复显示垃圾邮件文件夹自身未读数：`folderItemHTML` 不再隐藏垃圾邮件文件夹的 `.fi-badge`，并为其加上 `is-muted` 保持灰底弱化样式；账号头部未读总数仍通过 `isJunkFolder(f) ? 0 : ...` 排除垃圾邮件，托盘提醒接口 `/api/notifier/accounts` 也继续排除垃圾邮件，未读总数不受影响。
  2) 后端新增 `POST /api/accounts/{id}/move-sender`（请求 `{mailbox, fromAddr, dest}`，返回 `{"moved": n}`）：`internal/mailbox/client.go` 新增 `MoveSenderMessages`，在源文件夹执行 `UID SEARCH HEADER From <发件人地址>` 得到候选 UID 后，`FETCH ENVELOPE` 按 From 地址精确比对（忽略大小写，避免子串误匹配），再复用 `MoveMessages` 完成 IMAP 移动、已读标记保持与本地缓存迁移；`internal/api/api.go` 注册路由并校验参数。
  3) 前端邮件列表右键菜单在垃圾邮件文件夹且邮件带发件人地址时新增「将发件人所有邮件移出垃圾箱」选项，点击后调用上述接口，移除当前列表中同一发件人的邮件、清理对应选中与阅读区状态并刷新文件夹未读；`web/index.html` 的 `app.js` 缓存参数升为 `v=20261214b`。
  4) 测试与部署：新增 `internal/mailbox/sender_test.go` 覆盖精确/大小写/多地址/子串不误匹配；`go test ./... -count=1` 全通过；重新构建 Windows `varmail.exe` 与 Linux amd64 服务端（sha256 `f5b545b7…`，26MB），按「备份 → 停服 → 替换 → 启动」部署至 `starlord-s`，备份 `/opt/varmail/varmail.bak-20261214-213630`；服务 `active`（PID `1064102`）、HTTP `200`、首页含 `v=20261214b`、新路由未认证返回 401（路由已注册）、二进制含 `move-sender`。

## 注意事项

- gofmt 仓库约定 CRLF 换行，gofmt -l 会报全仓库文件属正常
- 测试/临时产物放 %TEMP%，不要留在仓库目录


- 2026-12-28：全面产品体验升级（Server `1.1.0.0`，Notifier 保持 `1.0.1.0`）：
  1) 后端（`internal/store/store.go`、`internal/store/rules.go`、`internal/store/models.go`、`internal/mailbox/folders.go`、`internal/mailbox/ics.go`、`internal/mailbox/utf7.go`、`internal/api/auth.go`、`internal/api/api.go`、`internal/api/extra.go`）：
     - 新增跨账号聚合视图接口 `GET /api/unified/{inbox|unread|starred}` 与列表筛选 `?filter=unread|attach|flagged`；
     - 新增自定义文件夹 CRUD（`POST/PUT/DELETE /api/accounts/{id}/folders`，支持 IMAP UTF-7 双向编解码）与清空回收站/垃圾箱（`POST /api/accounts/{id}/folders/empty`）；
     - 新增已有邮箱凭证/服务器配置在线编辑（`PUT /api/accounts/{id}/config`，保存前校验连接）、修改 Varmail 登录密码（`POST /api/auth/password`）、关闭新用户开放注册（`GET/PUT /api/system/settings`）；
     - 新增附件在线预览支持（`?inline=1`）、附件全部打包下载（`GET /api/accounts/{id}/attachments.zip`）、邮件原文/头信息查看与 `.eml` 导出（`GET /api/accounts/{id}/raw`）；
     - 新增草稿续写覆盖删除旧草稿（`replaceMailbox`/`replaceUid`）、`.ics` 日历会议邀请解析（`ParseICS`）、收信自动过滤规则（`mail_rules` 表 + `/api/rules` CRUD + 收件箱新邮件异步匹配执行）。
  2) 前端（`web/index.html`、`web/static/css/app.css`、`web/static/js/app.js`，缓存参数升为 `v=20261228a`）：
     - 侧栏新增「全部邮箱」聚合视图（全部收件箱/全部未读/全部星标）、账号新建文件夹（`+`）与文件夹右键菜单（重命名/删除/清空），浏览器标签页标题实时显示未读数；
     - 列表新增筛选胶囊（全部/未读/有附件/星标）、会话聚合视图、悬浮快捷操作（已读/未读/删除）、完整右键菜单（回复/回复全部/转发/已读未读/星标/移动/标记垃圾邮件/删除）与紧凑密度模式；
     - 写信窗口新增草稿续写、45 秒自动保存、未保存防误关、最小化到底栏浮条（可边浏览其他邮件边写信）、最大化、拖拽添加附件、`Ctrl+Enter` 发送与 5 秒撤销发送；
     - 阅读区新增草稿继续编辑横幅、附件图片/PDF/文本在线预览弹窗、多附件一键打包下载、上一封/下一封、更多菜单（打印/导出 `.eml`/查看原文/标记垃圾邮件）、外部图片默认拦截与信任发件人、`.ics` 会议卡片；
     - 新增三栏可拖拽调节宽度、全局键盘快捷键（`j/k/c/r/a/f/s/u/Delete/?`）与快捷键说明面板、浏览器桌面通知与提示音；
     - 设置页新增富文本签名编辑器、邮箱连接与凭证修改、收信规则管理、修改登录密码与关闭开放注册开关。
  3) 测试与部署：新增 `internal/mailbox/ics_test.go`、`internal/store/rules_test.go`，`go test ./... -count=1` 与 `go build ./...` 全部通过；交叉编译 Linux amd64（sha256 `F2D98433…`），按「备份 → 停服 → 替换 → 启动」上线至 `starlord`，备份 `/opt/varmail/varmail.bak-20261228-191500`；验证服务 `active`（PID `1253484`）、HTTP `200`、`/api/auth/status` 返回 `{"hasUsers":true,"registrationDisabled":false}`、首页含 `v=20261228a`（2 处）。

- 2026-12-28：客户端与服务端解耦，改为 GitHub Release + 国内镜像加速下载（Server `1.1.0.0`，Notifier `1.1.0.0`）：
  1) 移除服务端 `go:embed assets/varmail-notifier.exe`，`main.go` 与 `internal/api/api.go` 不再内嵌或本地提供客户端 exe，Linux 服务端体积降至 16.1 MB。
  2) 新增仓库根目录 `version.json` 与 `internal/api/client_release.go`（含 `client_release_test.go`）：客户端仍将自身版本号通过 `/api/notifier/stream?v=...` 上报给服务端；服务端拉取 GitHub `codeFarm-dev/VarMail` 的 `version.json`（优先 jsDelivr CDN，失败回退 GitHub Releases API `/releases/latest` 并缓存 5 分钟）对比最新版本。
  3) `GET /api/notifier/client-version` 与 `GET /download/notifier` 自动识别客户端系统（`windows` / `linux` / `darwin`）与架构（`amd64` / `arm64`），并按 `ghfast.top` / `ghproxy.net` / `gh-proxy.com` / 直连顺序测速后 302 重定向到最快可用镜像下载对应平台客户端。
  4) 前端 `web/index.html` 与 `web/static/js/app.js`（`v=20261228b`）新增 `detectBrowserPlatform()` 精准透传 OS 与架构给服务端，并在版本提示条与下载入口展示平台信息与不支持提示。
  5) 客户端版本号 `version.Notifier` 同步升级至 `1.1.0.0`，并编译生成 `dist/varmail-notifier-windows-amd64.exe`。

- 2026-12-28：桌面提醒客户端交互与原生 WinRT Toast 全面升级（保持 Server `1.1.0.0`、Notifier `1.1.0.0` 并替换 GitHub Release `v1.1.0.0`）：
  1) **原生 WinRT COM Toast**（`cmd/notifier/toast_winrt_windows.go`）：纯 Go 调用 `combase.dll`（`XmlDocument` + `ToastNotificationManager`）弹出 Toast，消除 `powershell.exe` 冷启动延迟（保留 PowerShell 作为兜底）。
  2) **通知直达邮件与弹窗直接标已读**：`varmailnotifier://open?acc=...&mb=...&uid=...` 经 `/auto-login?next=...` 与前端 `enterApp` 直达对应账号与邮件；Toast 新增「标为已读」按钮（`varmailnotifier://read?...`）直接调用 `POST /api/notifier/mark-read`。
  3) **防轰炸合并与免打扰**：2.5 秒防抖合并短时间多封新邮件为汇总通知（`FormatBatchNotification`）；托盘菜单新增「免打扰（暂停提醒）」开关（`cfg.Muted` 持久化）。
  4) **托盘菜单增强**：点击具体邮箱行直达对应账号网页；新增「立即检查新邮件」（`POST /api/notifier/sync`）；客户端自检 `GET /api/notifier/version` 在菜单顶部提示「发现新版本 vX.X.X.X（点击下载）」。

- 2026-12-29：优化 Windows 桌面提醒客户端 Toast 通知标题与品牌小 Logo（Notifier `1.1.0.1`，Server 保持 `1.1.0.0`）：
  1) 将 `cmd/notifier/notify_windows.go` 中的 `appID` 切换为 `Varmail.Mail`（绕开 Windows WPN 对旧版未注册 `Varmail.Notifier` 的持久化缓存），启动时幂等在 `HKCU\Software\Classes\AppUserModelId\Varmail.Mail` 注册 `DisplayName="万脉邮箱"` 与 `IconUri="%AppData%\VarmailNotifier\app-icon.png"`（由 `notifiercore.RenderTrayIconPNG` 自动生成 128×128 品牌 PNG），并调用 `SetCurrentProcessExplicitAppUserModelID` 绑定进程。
  2) 通知正文 XML 不附加 `appLogoOverride`，避免占用正文空间；仅在通知顶部标题栏左侧展示品牌小 Logo 与「万脉邮箱」标题。
  3) 新增 `cmd/notifier/notify_windows_test.go`，`internal/version/version.go` 的 `Notifier` 与 `version.json` 同步升至 `1.1.0.1`，重新编译 `dist/varmail-notifier-windows-amd64.exe`。

- 2026-12-29：合并飞牛 fnOS 打包工程至本仓库 `fnos/` 并修复默认 IPv6 通配监听（Server `1.1.0.1`，fnOS `1.1.0-1`）：
  1) **修复公网 IPv6 监听风险**：`main.go` 将默认监听方式由 `srv.ListenAndServe()`（`:8947`，在 Linux 上创建双栈 socket 监听 `[::]:8947` / `*:8947`）改为 `net.Listen("tcp4", "0.0.0.0:8947")` + `srv.Serve(ln)`，默认仅监听 IPv4；同时支持 `-listen` / `VARMAIL_LISTEN_ADDR` 与 `-enable-ipv6` / `VARMAIL_ENABLE_IPV6` 按需显式开启；`main_test.go` 新增 `TestResolveListenConfig` 单元测试。
  2) **回补前端登录页弹窗残留修复**：同步合并原 `VarMail-fnOS/src/web/static/js/app.js` 中 `showAuth()` / `logout()` 自动关闭 `.modal-overlay` 与 popover 的 5 行修复，`web/index.html` 的 `app.js` 缓存参数升为 `v=20261229c`。
  3) **飞牛打包工程并入主仓库**：原独立仓库 `D:\workspace\dev\VarMail-fnOS` 废弃，所需打包文件、工具、签名证书（不入库）、商店素材与历史项目记忆全部迁入本仓库 `fnos/` 目录与本文档；新增 `.gitattributes` 锁定 `fnos/fpk/varmail/cmd/*`、`manifest`、`wizard/*`、`config/*` 为 LF，更新 `.gitignore` 忽略 `fnos/cert/`、`fnos/tools/fnpack.exe`、`fnos/fpk/varmail/app/varmail`、`fnos/dist/` 与 `*.fpk`；新增一键双架构签名打包脚本 `fnos/build-fpk.ps1`。
  4) **移除邮件列表悬浮快捷按钮**（版本号保持 `1.1.0.1` / fnOS `1.1.0-1`）：删除 `web/static/js/app.js` 中 `.mi-hover-acts` 渲染及 `[data-hact]` 点击逻辑，删除 `web/static/css/app.css` 对应样式，`web/index.html` 缓存参数升为 `v=20261229d`，并重新打包双架构 `.fpk`。
  5) **修复客户端版本检测被 jsDelivr CDN 长缓存卡住的问题**（Server 升至 `1.1.0.2`，Notifier `1.1.0.1`，fnOS `1.1.0-2`）：`internal/api/client_release.go` 改为优先查询 GitHub Releases API（`/releases/latest`）实时获取最新已发布客户端与附件，失败再回退 `raw.githubusercontent.com` → `jsdelivr` → 内置兜底；同步在 GitHub 发布 `v1.1.0.1` Release 并上传 `varmail-notifier-windows-amd64.exe`，同时刷新 jsDelivr 缓存。

- 2026-12-30：重构 Windows 桌面提醒客户端服务器设置界面、适配 Tab 键切换并修复开机自启失效（Notifier `1.1.0.2`，Server 保持 `1.1.0.2`）：
  1) **修复开机自启失效**（`cmd/notifier/autostart_windows.go`、`cmd/notifier/autostart_windows_test.go`、`cmd/notifier/main.go`、`cmd/notifier/tray.go`）：原 `isAutostart()` 仅检查注册表值非空而不比对当前可执行文件路径，导致升级/重命名 exe（如 `varmail-notifier.exe` → `varmail-notifier-windows-amd64.exe`）后注册表仍指向已删除的旧文件且保存设置时不覆盖。现改为严格比对规范化绝对路径并检查 `StartupApproved\Run` 启用态；开启时始终写入当前 exe 路径并恢复被任务管理器禁用的启动项；程序启动时若 `cfg.Autostart=true` 自动自愈同步注册表；托盘图标 `SetVisible(true)` 增加开机初期 Explorer 未就绪重试。
  2) **重构设置窗口视觉与键盘导航**（`cmd/notifier/settings.go`）：修复 `PaintBuffered` 下自绘按钮未先填充背景导致圆角四角发黑的问题，改用单次 `RoundRect` 描边消除锯齿；统一采用 `Microsoft YaHei UI` 字体、分组表单间距、柔和浅灰底部操作栏与矢量关闭按钮，并将服务器地址占位示例脱敏为 `https://mail.example.com` / `192.0.2.1:8947`；保留 `WS_EX_CONTROLPARENT` 并为全部输入项与复选框绑定 `Tab` / `Shift+Tab` 顺序切换（切换后自动全选输入框文本）、`Enter` 保存、`Esc` 关闭，通过 `comctl32` 子类化静音原生 `EDIT` 按键提示音。
  3) **版本与发布**：`internal/version/version.go` 的 `Notifier` 与 `version.json` 升至 `1.1.0.2`，编译 `dist/varmail-notifier-windows-amd64.exe`，发布 GitHub Release `v1.1.0.2` 并刷新 jsDelivr 缓存。

---

## 飞牛 fnOS 应用打包（原 `VarMail-fnOS` 合并，以后统一在本仓库 `fnos/` 执行）

### 1. 应用概览
- **应用标识**：`site.codefarm.varmail`
- **显示名称**：万脉邮箱
- **当前版本**：`1.1.0-1`（对应服务端 `1.1.0.1`，配套 Windows 提醒客户端 `1.1.0.1`）
- **开发者 / 发布者**：代码农场
- **服务端口**：`8947`（默认仅监听 IPv4 `0.0.0.0:8947`，纯 HTTP，公网部署建议前置反代配置 HTTPS）
- **目标平台 / 最低系统**：`x86` / `arm`（ARM64）/ fnOS `1.2.0`

### 2. 目录结构（`fnos/`）
- `fnos/fpk/varmail/`：fnOS `.fpk` 打包项目目录
  - `manifest`：应用元信息（标识、版本、描述、端口、更新日志）
  - `cmd/`：生命周期脚本（必须保持 LF 换行符）
  - `config/privilege`：以 `run-as=package`（非 root 用户 `varmail`）运行
  - `wizard/install` / `wizard/uninstall`：安装向导提示与卸载向导（默认保留数据，可选完全删除）
  - `app/varmail`：交叉编译后的 Linux 服务端二进制（构建产物，不入库）
  - `ICON.PNG` / `ICON_256.PNG`：应用图标（满幅 64×64 / 256×256，约 21% 圆角平滑抗锯齿，不留外圈透明边距）
- `fnos/tools/`：`fnpack.exe`（1.3.4，本地保留不入库）及 `fixfpk/main.go`（修复 Windows 打包后全 666 权限位）
- `fnos/cert/`：飞牛开发者签名证书与私钥（本地保留，严禁入库）
- `fnos/docs/store/`：飞牛应用中心上架素材（应用介绍文案与 4 张 1920×1080 宣传图）
- `fnos/build-fpk.ps1`：一键构建 `x86` + `arm` 双架构 `.fpk` 并签名 + 修正权限脚本（输出到 `fnos/dist/`，不入库）

### 3. 核心规范与打包必做项
- **版本映射规则**：主仓库采用 `a.b.c.d` 四段式（以 `internal/version/version.go` 为准），`fnos/fpk/varmail/manifest` 映射为 `a.b.c-d`；仅第四位 `d` 自动递增且无上限，前三位由用户手动升级。
- **打包产物命名规则**：`site.codefarm.varmail-<platform>-<manifest_version>.fpk`（如 `site.codefarm.varmail-x86-1.1.0-1.fpk`、`site.codefarm.varmail-arm-1.1.0-1.fpk`）。
- **打包必做项**：
  1. `fnos/fpk/varmail/cmd/*`、`manifest`、`wizard/*`、`config/*` 必须为 LF 换行符（已通过根目录 `.gitattributes` 锁定）；
  2. Windows 上 `fnpack build` 后必须执行 `go run ./fnos/tools/fixfpk/main.go` 修正外层权限位（签名包保持 `app.tgz`/`manifest`/`META-INF/*` 逐字节不变，不破坏开发者签名）；
  3. 图标必须满幅绘制（无外圈透明留白）；`manifest` 的 `desc` 支持 `<br>` / `<b>` HTML 排版；
  4. **应用介绍与更新说明编写规则（用户 2026-12-29 指定，必须遵守）**：面向终端用户编写 `manifest`（`desc`、`changelog`）和 `docs/store/app-intro.txt`，只写用户可直接感知的功能新增、体验优化与问题修复，**不写底层实现原理、技术术语或审核整改细节**（如协议栈/IPv4 监听、GitHub API/CDN/多镜像机制、内部实现方式等）；
  5. 数据目录（`varmail.db`、`key.secret`、`varmail.log`）位于 fnOS 应用 var 目录，升级默认保留，卸载时由 `wizard/uninstall` 让用户选择保留或彻底清除。

### 4. 飞牛打包历史变更记录（迁移自原 `VarMail-fnOS/PROJET_MEMORY.md`）
- **2026-12-10**：初始化飞牛打包工程；重写应用中心介绍文案（`docs/store/app-intro.txt`）与 4 张 1920×1080 宣传图；使用开发者证书签名打包并通过 `fixfpk` 修正外层脚本权限位。
- **2026-12-12**：
  - 使用 SDF 抗锯齿重绘满幅 256×256 / 64×64 应用图标；将 `manifest` 的 `desc` 升级为 HTML 多行加粗排版；
  - 同步 `1.0.0-2`（QQ 等邮箱首次同步防断连/进度条）；新增卸载向导 `wizard/uninstall`（`wizard_delete_data`，默认保留，可选清空 `$TRIM_PKGVAR`）；
  - 同步 `1.0.0-3`（Web SSE 实时推送、重点突出专属 Windows 托盘客户端与第三方微信推送）；同步 `1.0.1-1`（首次安装默认定位注册标签）。
- **2026-12-13**：修复登录页/退出登录时 `.modal-overlay` 弹窗残留（`1.0.1-2`）；开始产出双架构包（`x86` 与 `arm`）。
- **2026-12-14**：同步 `1.0.2-0`，确立双架构命名规范 `site.codefarm.varmail-<platform>-<manifest_version>.fpk`。
- **2026-12-29（上午）**：同步主仓库 `1.1.0.0`（跨账号聚合视图、一键全部已读、主题色标签、客户端解耦多镜像下载等），打包 `1.1.0-0` 双架构包。
- **2026-12-29（下午）**：正式废弃独立仓库 `VarMail-fnOS`，将打包工程合并入本仓库 `fnos/`；修复默认监听 IPv6 通配地址（`*:8947`）导致审核驳回的问题，升级为 `1.1.0-1`（服务端 `1.1.0.1`），仅监听 IPv4 `0.0.0.0:8947`，重新签名打包双架构 `.fpk`。
