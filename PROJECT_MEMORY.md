# Varmail 项目记忆

> 本文件是 Varmail 项目的持久化项目记忆，随仓库存放。更换 IDE 或账号后，
> 让 AI 助手"从项目读取项目记忆"，即以本文件为准。
> **同步要求（用户 2026-10-17 指定）：助手每次更新项目记忆，都必须同步写入本文件，两份保持一致。**

## 部署（用户明确要求记住，每次要求部署就执行到这里）

- 正式服务器：codefarm.site，SSH 端口 50022，用户 root
- **服务器连接信息（含密码）统一存放在项目根目录的 `server.local.txt`（用户 2026-10-19 指定）**：该文件已加入 .gitignore、绝不提交；每次部署/运维都先从这个文件读取服务器信息，不要再向用户询问密码
- `server.local.txt` 字段：HOST/PORT/USER/PASSWORD，以及 SERVICE=varmail、INSTALL_DIR=/opt/varmail、DATA_DIR=/var/lib/varmail、BIN_PATH、HTTP_PORT=8947
- 服务器上已有正在运行的万脉邮箱（systemd 服务名 varmail，安装目录 /opt/varmail，数据目录 /var/lib/varmail，端口 8947），含用户正常使用的数据
- 部署流程（用户指定，必须遵守）：先停止原有服务 → 替换二进制文件 → 再启动服务
- Windows 本机无 plink，用 Posh-SSH PowerShell 模块做非交互 SSH/SFTP（已装，用户级）
- 交叉编译：$env:GOOS="linux"; $env:GOARCH="amd64"; go build -o <输出> .（rsrc.syso 在 linux 构建下自动忽略）
- 数据库 schema 用 CREATE TABLE IF NOT EXISTS 自动迁移，升级不破坏现有数据

## 版本号规则（用户指定，必须遵守）

- 三段式 x.y.z：第一段固定为 1；第二段由第三段进位决定；第三段从 0 开始、最大 9
- 触发时机：**每完成一个功能修改或问题修复后，立即把第三段版本号 +1**（不等提交 git），这样部署到服务器的二进制始终显示当前版本；提交 git 时不再额外递增，直接随提交入库；第三段为 9 时再升级则第二段 +1、第三段归 0（如 1.2.9 → 1.3.0）
- 服务端（Server）与 Windows 托盘客户端（Notifier）各自独立计数，按本次改动涉及的组件递增，两端都改则都加
- 版本号唯一来源：internal/version/version.go 的 Server / Notifier 常量（2026-10-17 基线：Server 1.4.1，Notifier 1.2.8）

## Git 提交规则（用户指定，必须遵守）

- 不要把所有改动合成一条提交：按功能拆分，每个独立的新功能或修复的问题各作为一条提交，提交信息用 feat:/fix:/test: 等前缀写清该条内容
- 每条提交后立即推送到远程仓库（origin/main），不要攒批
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

## 注意事项

- gofmt 仓库约定 CRLF 换行，gofmt -l 会报全仓库文件属正常
- 测试/临时产物放 %TEMP%，不要留在仓库目录
