# 架构

本文描述 Serval 基于 MyGo 1.0 保留式响应式 UI 架构的当前代码结构。加功能前先找到它属于哪一层、走哪条数据流，再看“扩展点”一节有没有现成的做法。

## 总览

```mermaid
flowchart TB
    subgraph app["应用层 package main（只在桌面上运行）"]
        view["视图<br/>view.go · sheets.go · palette.go<br/>hostform.go · keyspanel.go · snippet.go · aipanel.go"]
        state["状态与流程<br/>app.go（连接、标签、窗格）· aiagent.go<br/>library.go（数据层）· knownhosts.go"]
    end
    design["design/<br/>配色 · 字体 · 图标 · 动效 · 斑纹"]
    subgraph core["core/（纯 Go，不依赖 MyGo，可编进移动端）"]
        sshconn["sshconn<br/>连接 · 跳板机 · 代理<br/>主机密钥 · 终端 · SFTP"]
        vault["vault<br/>加密保险库 · 时钟 · 合并"]
        keys["keys<br/>私钥解析与抗量子生成"]
        hosts["hosts<br/>主机结构 · 链路解析"]
        totp["totp<br/>RFC 6238 验证码"]
        syncer["syncer<br/>WebDAV 同步"]
        ai["ai<br/>OpenAI / Anthropic SSE · 并行 Agent · 压缩 · 脱敏 · Diff · 安全分析"]
    end
    mygo["MyGo：窗口、原生 UI、终端插件、玻璃插件、系统安全存储"]
    view --> state
    view --> design
    state --> sshconn & vault & keys & hosts & totp & syncer & ai
    view --> mygo
    state --> mygo
```

依赖只能从上往下：core 包不能引用应用层、`design` 或 MyGo。core 包之间需要互相引用时只能单向，不能成环。`syncer` 不引用其他 core 包，只通过 `Merge` / `Bytes` 接口使用保险库。

## 分层职责

### core/sshconn

| 文件 | 职责 | 关键类型 |
|---|---|---|
| `client.go` | 建立连接：逐跳握手、认证方式组装、超时、保活、ssh-agent 转发与协商算法查询（默认优先 `mlkem768x25519-sha256` 抗量子 KEX） | `Config`、`Client`、`Algorithms`、`IsPostQuantumKEX`、`HopError`、哨兵错误 `ErrAuthFailed` 等 |
| `proxy.go` | SOCKS5、HTTP CONNECT 代理，只用于第一跳 | `Proxy`、`ParseProxy` |
| `hostkey.go` | 主机密钥校验：只读的 `~/.ssh/known_hosts` 加应用提供的信任存储 | `HostKeyPolicy`、`TrustedKeys`、`HostKeyChangedError` |
| `shell.go` | 带 PTY 的交互 shell，实现 `io.ReadWriteCloser` 交给终端插件 | `Shell` |
| `sftp.go` | 目录列表、流式上传下载、递归下载目录、文本文件读写 | `Files`、`Entry` |
| `forward.go` | 本地转发、远程转发、动态转发（SOCKS5 CONNECT） | `Tunnel`、`ErrForwardDenied`、`ErrForwardInUse` |
| `copyid.go` | 将公钥幂等部署到目标主机 `~/.ssh/authorized_keys`（含输入校验） | `DeployPublicKey`、`DeployPublicKeyResult`、`ErrInvalidPublicKey` |

连接链路：`Config.Jumps` 依次是跳板机，最后连目标。第一跳可以走代理，后面每跳经上一跳的 `direct-tcpip` 通道。每跳独立认证、独立校验主机密钥。跳板机出错包成 `HopError{Hop: i}`，目标主机的错误原样返回，界面据此判断该向哪台机器要密码。通道连接不支持 `SetDeadline`，握手超时用 `time.AfterFunc` 实现。

### core/vault

见 [storage.md](storage.md)。要点：

- 一个文件 `vault.json`，记录逐条用 XChaCha20-Poly1305 加密，保险库密钥（VK）由主密码经 Argon2id 包裹。
- 三种状态：`Unprotected`（没设主密码，记录明文，只允许没有秘密的数据）、`Locked`、`Unlocked`。
- `VerifyPassword` 在锁外执行主密码 Argon2id 派生核验（不改变保险库锁定状态），供查看/导出私钥前做二次验证。
- `Apply` 原子写入一组修改，写盘失败时内存回滚；`JSONChange` 写入时保留不认识的字段。
- 版本号是混合逻辑时钟；删除留墓碑，90 天后清理并推进水位；`Merge` 按记录合并另一台设备的文件。
- 所有方法并发安全（内部一把锁）。

### core/totp

`totp.Parse` 接受 `otpauth://totp/` 链接或 Base32 密钥，`totp.Code` 按 RFC 6238 计算当前验证码。不支持 HOTP。应用层在多步验证的问题像验证码时调用它，算不出来才询问用户。

### core/keys、core/hosts

- `keys.Key`：名称、类型、PEM/PKCS#8 私钥、公钥、指纹、可选口令。`Parse` 导入时就校验口令（支持 OpenSSH 格式与标准 PKCS#8 `ML-DSA`）；`Generate` 支持 `Ed25519`、`ML-DSA-44 + Ed25519`（复合抗量子 OpenSSH）、`ML-DSA-87`（FIPS 204 Level 5 PKCS#8）与 `RSA 4096`；并提供 `SupportsPassphrase`、`IsPostQuantum` 与 `FormatLabel`。
- `hosts.Host`：主机记录（包括密码、多标签、登录脚本与 SFTP 书签）。`ResolveRoute` 把 `ProxyJump` 展开成跳板机链路，处理名称引用、`[user@]host[:port]` 写法、环路和级数上限。
- `hosts.Forward`：端口转发规则。监听地址空着时只使用 127.0.0.1。

### core/syncer

下载远端 `vault.json`，调用保险库的 `Merge`，再用 ETag（`If-Match` / `If-None-Match`）上传。空设备的新文件不能合并进另一份保险库，这时用 `Vault.Adopt` 整份换上。WebDAV 只用 GET、PUT 和 PROPFIND。地址规范、冲突重试和断网错误都在这一层，应用层负责何时触发、把密码放进系统安全存储。

### 应用层（package main）

| 文件 | 职责 |
|---|---|
| `main.go` | 启动：配置目录、设备 ID、打开保险库、自动解锁、加载本机设置、创建窗口、接上 `a.post`、探测系统安全存储可用性与后台主机连通性 |
| `app.go` | `app` 状态结构、保险库会话生命周期树（`vaultCtx`/`vaultCancel`）与派生数据缓存版本号（`dataRev`）；连接流程（`connect`、`connectFailed`、`askSecret`、`submitSecret`、`rememberCredentials`）；敏感剪贴板限时自动清空（`copySecretToClipboard`）；标签和窗格树（拆分、关闭、重连）；保活；文件抽屉；登录后脚本触发 |
| `components.go` | 跨面板共享 UI 组件与通用状态更新辅助（`panelScroll`、`panelTitle`、`configChoice`、`configDisclosure`、`confirmDeleteDialog`、`secretClearField`、`listSheet`、`updateSettings`） |
| `library.go` | 保险库与界面之间的数据层：`reload`、`apply`、`hostChange`/`keyChange`/`settingsChange`；本机设置（`device.json`）读写；设置主密码（`requireProtection`、`submitSetup`）；解锁和“在这台设备上记住”；探测系统安全存储是否受支持（`ErrUnsupported` 降级） |
| `sync.go`、`syncdir.go` | WebDAV 同步的触发，以及同步文件夹：本地写入后导出、轮询合并、冲突副本确认后删除。密码只进出系统安全存储，文件夹路径在本机设置 |
| `knownhosts.go` | 用保险库实现 `sshconn.TrustedKeys`；已知主机列表、指纹摘要与重置/删除主机密钥 |
| `hostform.go` | 主机表单（添加、编辑、复制、已有分组/标签胶囊、生产模式说明、内联导入私钥、登录脚本）、删除确认、主机右键菜单 |
| `hostactions.go` | 主机异步连通性/延迟探测、等价连接命令生成、公钥单机与并发批量部署（支持多选、取消、重试与成功绑定主机）、分屏/SFTP 快捷打开、标签解析与聚合 |
| `hostroute.go` | 主机表单中的跳板机选择链（丰富地址展示与链路可视化预览）及代理按需展开/选择控件 |
| `hostorder.go` | 主机排序、跨组移动、最近一次移动的撤销与标签页顺序移动 |
| `proxypanel.go` | 代理独立管理面板（列表、添加、编辑、删除、密码管理） |
| `forwardpanel.go` | 端口转发面板：规则的增删改、手动启停；绑定主机的规则随连接自动开启 |
| `keyspanel.go` | 密钥面板（列表、4 算法卡片网格生成含抗量子密钥、导入、详情、主密码核验后查看/限时隐藏/自动清空剪贴板与 `0600`/`0644` 原子导出、多主机筛选批量部署页） |
| `settings.go` | 设置结构（随同步 `settings`含空自定义分组，与本机 `deviceSettings` 含侧栏宽度与收起状态）、六分页设置面板（通用、安全、终端、同步、AI、关于）与最近使用主机记录 |
| `update.go` | `mygo.Updater` 签名增量自更新（下载进度、取消重试、重启切换）与 GitHub Releases 最新版本检查、语义化版本比对、关于与更新设置区 |
| `sessionlog.go` | 远程终端输出的纯文本会话日志；开关和目录在本机 `device.json`，默认关闭 |
| `view.go` | 根视图、可拖拽调整宽度的侧栏、标签/分组过滤、可横向滚动标签栏与 `+` 新建、连接中胶囊、窗格状态栏（含 `PQ` 抗量子 KEX 指示）、窗格卡片与自适应文件/AI 抽屉调度、快捷键 |
| `files.go`、`folderupload.go`、`dragout.go`、`dualpane.go`、`dialogs.go` | 传输队列（含重试、移除与清理已完成）、文件夹上传下载、拖出到桌面、双栏本机右键操作与系统文件/密钥导出保存对话框接线（`chooseKeySavePath`） |
| `editor.go` | 远端文本编辑：随窗口自适应尺寸、快捷键提示、读取上限、拒绝二进制、保存前核对大小和修改时间 |
| `sheets.go` | 玻璃浮层 `sheet`、带显隐切换的 `passwordInput` 控件、主机指纹确认、密码询问、设置主密码、锁定页面 |
| `palette.go` | 命令面板（⌘K）、主机组合筛选、会话定位与操作快捷键 |
| `snippet.go` | 代码片段：侧栏/面板入口、列表行直接执行与更多菜单、变量替换、发送到当前窗格 |
| `broadcast.go` | 广播输入：工作区控制条（窗格编号芯片与全选当前窗格）、生产环境确认、把当前窗格的键盘输入镜像到其他窗格 |
| `paths.go` | `~/` 展开 |
| `e2e.go` | 只在 `-tags e2e` 构建里引入自动化插件 |
| `aiagent_fs.go` | `agentFS` 统一文件操作抽象（`localAgentFS` 与 `sftpAgentFS`） |
| `aiagent_exec.go`、`aiagent_exec_unix.go`、`aiagent_exec_windows.go` | AI Agent 跨平台本地命令流式执行与输出限流（Unix 进程组隔离 / Windows job 清理） |
| `locales/` | 界面文案（简体中文、英文）。源语言是 `zh-Hans`，`catalog_gen.go` 由 `go tool mygo generate` 生成 |

### core/engine/ 与 core/ai/ 安全/流式核心

- **`core/engine/`**：无 `mygo` 依赖的后台引擎层，包含远程监控指标解析（`monitor.go`）、缓冲节流会话日志（`sessionlog.go`）与基于保险库的主机信任存储（`trust.go`），便于未来移动端（gomobile）复用与独立竞态测试。
- **`core/ai/`**：`safety.go` 基于 `mvdan.cc/sh/v3/syntax`（BSD-3）提供完整 Bash/POSIX AST 安全分析（支撑 `IsDangerousCommand` / `IsDangerousExecCommand` / `IsReadOnlyProbeCommand` 穿透函数、heredoc、`[[ ... ]]`、`if`/`for`/`while`/子 shell/重定向/ANSI-C 引号）；`markdown.go` 基于 `github.com/yuin/goldmark`（MIT）保留在纯 Go 核心层且不依赖 UI（应用层 `aipanel.go` 使用 MyGo 1.0 原生 `ui/markdown` 进行增量流式渲染与代码块复制交互）；`diff.go` 基于 `github.com/hexops/gotextdiff`（BSD-3）生成 Myers Unified Diff；`sse.go` 统一 OpenAI Chat/Responses 与 Anthropic SSE 流扫描与 30ms 节流。
- **`core/serial/`**：基于 `go.bug.st/serial`（BSD-3，纯 Go 无 CGO）提供跨平台串口通信与端口枚举。
- **质量护城河**：`core/ai`、`core/telnet`、`core/zmodem` 与 `core/vault` 均配有 Go Fuzzing 目标与 CRDT 三方收敛属性测试；`core/vault`、`core/zmodem`、`core/sshconn` 与根包配有吞吐与帧渲染基准测试（`go test -bench=... -benchmem`）。

### design/

`tokens.go` 定义自适应亮暗颜色令牌（`design.Color*`、`style.Palette` 与 `style.LightDark`，业务视图通过声明式 `style` 直接绑定，无需每帧重建颜色表），同时保留 `design.Of(dark)` 供终端 16 色主题、应用图标生成等需要具体 RGBA 数值的场景使用；另有 `Theme`、`Terminal` 主题、字体与图标加载、`motion.go`（`Hover`、`Glide`、`Pop`、`SlideIn`、`Arrival`、`Breathe` 等声明式动画/过渡）及 `coat.go`（由主机 ID 生成的斑纹图案，生产环境固定红色）。`tokens_test.go` 验证主按钮各状态、侧栏文字与终端调色板的对比度。终端的黑色和亮黑色按暗淡文字或背景单独校验。

窗口、侧栏、首页和浮层分别使用 `Wash`、`SidebarWash`、`HomeWash`、`SheetWash`。终端和抽屉的标题栏共用 `PanelHeader`，正文保持纯色。浅色主操作用墨黑，深色用近白，输入焦点、链接及选框仍用靛蓝。常规操作使用 `design/buttons.go` 的 `design.Button`、`design.PrimaryButton`，保留 MyGo 控件的键盘、焦点及禁用语义。

## 线程模型

MyGo 1.0 采用保留式响应式 UI：根视图树只在挂载时构建一次，界面状态通过 `*ui.Signal[T]`、`ui.NewMemo`、`ui.Watch`、`ui.Show`、`ui.For` 与 `ui.DynamicOn` 局部细粒度驱动更新，稳态帧渲染零树重建、零堆分配。视图函数和事件回调均在主线程运行，规则依然只有一条：**`app` 的字段及响应式 `Signal` 只在主线程读写**。

```mermaid
sequenceDiagram
    participant UI as 主线程（视图、事件）
    participant BG as 后台 goroutine
    UI->>BG: go func() { sshconn.Dial(...) }
    BG-->>BG: 握手（可能阻塞几秒）
    BG->>UI: 需要确认指纹：a.post(追加 prompts)，然后在 channel 上等待回答
    UI-->>BG: 用户点“信任并连接”，answer <- true
    BG->>UI: a.post(func(){ 失败 → connectFailed / 成功 → addTab })
```

- `a.post` 在正式运行时是 `win.Update`，在测试里是一个队列，由 `harness.pump` 在测试线程执行。
- 后台 goroutine 可以直接调用并发安全的对象（`vault.Vault`、`sshconn.Client`），但不能碰 `a.hosts`、`a.tabs` 或任何 `*ui.Signal`。`vaultTrust` 就是这样：它在连接 goroutine 里读写保险库，不碰界面。
- 需要阻塞的系统调用（文件选择框 `mygo.Dialog.Open`）也放在后台，结果用 `a.post` 送回来（见 `pickKeyFile`）。
- 取消：每个连接有一个 `context`。`cancel` 只能在回到主线程之后调用，否则 `connectFailed` 会把真正的失败误判成用户取消。所有绑定保险库会话的后台任务派生自 `a.vaultCtx`，锁定保险库时统一调用 `a.vaultCancel()` 级联中止。
- 派生缓存：侧栏分组列表、标签聚合、已知主机列表与命令面板条目等视图派生数据结合 `a.dataRev`（`*ui.Signal[int]`）与 `ui.NewMemo` / `ui.For` 缓存，仅在保险库数据或查询信号变更时重算，消除无效分配。

## 关键数据流

### 启动

`main` → `vault.DeviceID` → `vault.Open`（打不开就退出，绝不新建空保险库覆盖它）→ `a.device = mygo.Secrets` → `unlockWithRemembered()`（本机记住了 VK 就自动解锁）→ `reload()` → 创建窗口。保险库仍是 `Locked` 时，`view()` 只渲染锁定页面。

### 连接一台主机

1. `open(h)`：已有标签就切过去，否则 `connect(h, nil)`。
2. `connect`：按 ID 从保险库取最新的主机（调用方手里可能是旧副本）→ `ResolveRoute` 得到跳板机链路 → 解析代理 → 为链路上每台机器生成 `sshconn.Config`：认证方式决定用哪些方法（`hopConfig`），没输入的密码和口令从保险库补上（`fillSaved`）。
3. 后台 `Dial` 加 `OpenShell`。
4. 失败：`connectFailed` 判断出错的是哪一跳，按错误类型给出提示，或者为那一跳弹出密码、口令询问（`askSecret`）。之前几跳输入过的内容带着，重试时不用再输。
5. 成功：`rememberCredentials` 把勾选了“记住”的密码存到主机上、口令存到私钥上（只在连接成功后保存，输错的不会留下）→ `addTab` 创建标签和第一个窗格。

### 保存秘密

任何会保存密码、私钥、口令的入口（主机表单、密钥面板、密码询问里的“记住”）都先调用 `requireProtection(then)`：

- 保险库已加密：直接执行 `then`。
- 未加密：打开“设置主密码”面板，原来的面板让位但内容保留；设置成功后执行 `then`，取消则什么都不做。

### 写数据

界面状态不直接修改 `a.hosts`、`a.keys`。所有修改走 `a.apply(changes...)`：写入保险库 → `reload()` 重新读出 → 更新标签里的主机副本。写盘失败时列表保持原样，错误显示给用户。

## 界面结构

```
view()
├── backdrop                       窗口底色渐变
├── lockScreen                     保险库锁定时只渲染它（ui.Show）
└── Row
    ├── sidebar                    可调整宽度、过滤主机/标签、可折叠分组、新建菜单、密钥/代理/转发/片段/AI/设置
    └── Column
        ├── tabBar                 侧栏收起/展开按钮、可横向滚动标签、+ 新建本机终端、连接中胶囊、AI 运行/待批状态点
        └── workspace              ui.For(a.tabsSig) + .Hidden 保持标签挂载；paneView 扁平挂载叶子与拆分分隔线 + 自适应文件抽屉 / AI Agent 抽屉（窄窗互斥），无标签时挂载 emptyState
浮层（按 ui.Show 条件挂载顺序，后面的盖在上面）：
hostKeyDialog → authDialog → challengeDialog → hostDialog → proxiesDialog → forwardsDialog → keysDialog → snippetsDialog → settingsDialog → setupDialog → deleteDialog → uploadConfirmDialog → folderConflictDialog → lockConfirmDialog → fileOpDialog → fileDeleteDialog → editorDialog → aiDialogs（aiConfirmDanger / aiRollbackDialog / aiFullOutputDialog / aiDiffDialog / aiAuditDialog） → toasts → paletteDialog → broadcastDialog
```

- 浮层的可见状态由 `app` 上的 `*ui.Signal[bool]`（如 `a.form.open`、`a.keyPanel.open`、`a.auth.open`、`a.setup.open`）及 `aiDialogs()` 控制按需挂载与卸载（关闭即运行 `OnCleanup`，不再逐帧重跑构建函数）；同时所有全局模态及 AI 弹窗均纳入 `hasModalOpenState` 屏蔽 `⌘K` / `⌘W` 等终端外快捷键，并通过 `ui.Watch` 在 Escape 关窗时清理暂存审批上下文。
- `showSheetBase` 与各类列表型浮层（命令面板、审计记录、完整输出、Diff 审阅、主机表单等）按当前窗口视口尺寸（`ui.Current().Size()` / `c.Size()`，已在组件函数顶部提升 `winSize`）自适应限高；侧栏、文件抽屉与 AI 抽屉统一使用 `verticalResizeHandle`（声明 `ui.RoleSplitter`、支持聚焦高亮、方向键步进及双击 / `Enter` / `Space` 重置默认宽度）。
- 侧栏和命令面板使用 `matchesHostTerms` 匹配多词和精确标签，命令面板额外保留普通单词的模糊匹配。会话结果以标签 ID 为键，使用 `activateTab` 定位。终端的 `OnKey` 先处理工作区快捷键，避免 MyGo 默认清屏键覆盖命令面板。打开设置前先确定目标页，再为对应的分段选项设置焦点。
- 主机排序和跨分组移动通过 `vault.JSONChange` 仅修改分组和排序字段。撤销提示只持有主机位置，撤销前验证保险库会话与相关分组位置，锁定时关闭提示。
- 配置面板复用 `design.ConfigGroup`，同列字段用 `ui.Form` 对齐。分段选项用 `configChoice` 保留 MyGo 的原生单选与方向键行为，以 `MinWidth(MaxContent)` 容纳长标签。高级选项用 `configDisclosure`。单组使用 MyGo 的 `CollapsibleBase`，相邻配置使用 `AccordionBase`。标题和内容共用卡片边框，整行标题负责开合，子控件不嵌入标题。
- 展开时只滚动最近的容器，按整组高度计算可见范围。浏览长表单时标题仅在本组内吸顶，正文获得焦点后让出空间。折叠会卸载正文，安全规则和 MCP 端口草稿由 `settingsPanel` 持有，在打开设置时初始化，关闭时清理。
- MyGo 的滚动条覆盖在视口边缘。浮层内用 `panelScroll()` 从右边距借出 `design.ScrollGutter`（16 个逻辑像素），覆盖默认 12 宽的拖动区域，并让卡片与页脚右对齐。抽屉、文件列表与内嵌文本区在内容侧留出同样的空间。不要在悬停时动态更改宽度。
- 无标签时，`emptyState` 根据工作区实际尺寸居中显示快捷操作和最近连接。窄窗隐藏快捷键提示，内容超高时整页滚动。主机名和地址分行截断，悬停可查看完整信息。
- AI 消息区通过 `ScrollView.FollowEnd` 在布局时跟随最新输出，向上滚动即暂停跟随。`TrackScroll` 恢复非零偏移，卸载时额外记录首行位置，避免从历史列表返回时跳到底部。
- 工作区使用 `ui.For(a.tabsSig)` + `.Hidden(...)` 保持已打开标签挂载，并在 `paneView` 中用 `ui.For(leafList)` + `ui.For(splitList)` + `p.termSig` 扁平定位窗格与拆分分隔线，使标签切换、分屏与关闭窗格均不销毁重挂正在运行的 `terminal.View`。
- 入场动画由 `design.Pop` / `design.SheetMotion` 等声明式入离场 `Transition` 与 `ui.AnimateTo` 驱动，不再手写 `fresh` 标记。
- 关闭浮层或锁定时清空其输入信号与密码明文显隐开关，不把输入过的秘密或显隐偏好留在内存里。

### AI Agent 安全、并发与 MCP 架构

- **AST Fail-Closed 安全门控与统一出站脱敏（`core/ai/safety.go`、`core/ai/sanitize.go`、`core/ai/redact.go`）**：Unix Shell 命令通过 `mvdan.cc/sh/v3` 解析 AST，解析失败一律按危险处理（Fail-Closed）；支持 Windows 规则、自定义允许/禁止正则、`IsSensitiveReadPath` 敏感路径读拦截与本机 Serval 配置/保险库目录硬阻断；工具返回前剥离 ANSI/双向控制字符并包裹 `<untrusted_tool_output>`；`Client.RedactFunc` 在 `Chat` 与 `streamChatWithRetry` 唯一出站关口对用户输入、历史消息、工具参数与压缩摘要统一执行内置及自定义脱敏。
- **四层防 OOM 与只读资源炸弹护栏（`core/ai/safety.go`、`core/sshconn/client.go`、`aiagent.go`）**：远端 `ssh_exec` 自动包裹 `timeout -k 3`、`ionice -c 3`、`nice -n 19`，并为经典文本/扫描工具施加单进程 `ulimit -v` 内存硬顶（排除 Go/Java/Node/Python 等大虚拟地址空间运行时），同时 `ExecContextStream` 在输出流量超过硬上限时主动早停远端会话；对无边界 `grep -r`/`cat *.log`/`find /`/`journalctl`/`docker logs`/`redis-cli KEYS`/`lsof`/`du`/`sort` 采用软拦截打回给 AI 自我改写（不打扰用户，连续两次升级人工确认），并将 `strace`/`gdb`/`jmap`/`jstack -F`/无 `-c` 的 `tcpdump` 等 STW 扰动工具列为高危；结合 `monitorStats` 在高内存（≥80%）或高磁盘（≥90%）时触发动态刹车确认。
- **窗格固定、实时权限同步与跨服务商隔离（`aiagent.go`、`aipanel.go`）**：`aiSessionSnapshot` 绑定发起时的 `paneID` 与 `pinnedClient`，防止分屏切换或 SSH 重连导致目标漂移；每次工具调用实时同步收紧的权限模式、撤销会话授权与“人工接管”状态，审批卡片编辑命令后强制重跑 AST 与保险库检查；切换模型服务商时自动开启新会话隔离旧历史（可选迁入脱敏摘要），最小上下文模式默认隐藏 IP/跳板/转发拓扑。
- **能力探测与断连安全（`core/ai/client.go`）**：`ProbeCapabilities` 独立探测对话、流式与工具调用三项能力，不支持工具的模型自动降级为纯聊天模式；非只读命令或文件写入发生连接中断/超时时标记 `toolUnknown`（“结果未知”），区分“仅重生成解释”与“先检查远端状态”。
- **后台长任务与多机协同（`aiagent_jobs.go`、`aiagent_tools.go`）**：`exec_start` / `exec_poll` / `exec_stop` 绑定 `a.vaultCtx` 并在关闭标签或锁定时自动取消；Windows 本地命令通过 Job Object 清理进程树；`multi_host_exec` 采用金丝雀首台试跑与逐批确认机制。
- **操作审计与双向 MCP（`aiaudit.go`、`core/aimcp/`、`aimcp.go`）**：所有命令执行、文件修改与 MCP 调用记录脱敏后的审计条目（内存 200 条 + 可选 `0600` `ai-audit.jsonl`）；内置 MCP Server 仅监听 `127.0.0.1` 并校验 `mygo.Secrets` 中的 Bearer 令牌，默认监听本机设置中的固定端口（默认 `18765`，可在设置页 MCP 集成区修改，修改即时重启监听，重启应用仍是同一端口、不再随机），外部调用写/执行类工具强制降级为原生确认卡片审批。

## 测试架构

| 层次 | 做法 | 例子 |
|---|---|---|
| core 单元测试 | 直接调用，连接测试起真实的 `devsshd` 和 `devproxy` | `core/sshconn/route_test.go`、`core/vault/sync_test.go` |
| 界面流程测试 | `ui.NewTester` 无窗口渲染，`harness` 提供真实 SSH 服务器、临时保险库、内存版系统安全存储，`pump` 执行后台结果；`newBareHarness` 在 `t.Cleanup` 中断言 MyGo 1.0 响应式诊断计数器（`Untracked`、`StaticEffects`、`OwnedWrites`、`StoreWrites`）全为 0，并配合 `go tool mygo vet .` 做静态检查 | `main_test.go`、`hostform_test.go`、`keyspanel_test.go` |
| 真机验收 | e2e 构建开启自动化 socket，Python 驱动按 Key 或文字操作、截图 | `tools/e2e/` |

## 扩展点

**新增一种保险库记录**（例如代码片段）：定义结构体（带 `json` 标签）→ 在 `library.go` 加 `kind` 常量和 `xxxChange`（用 `mustJSONChange`）→ `reload` 里 `decodeAll` 到 `a.xxx` → 如果含秘密，保存前 `requireProtection` → 在 [storage.md](storage.md) 的记录类型表里登记。不用改 `core/vault`。

**新增一个浮层面板**：状态结构放 `app` 上（`open *ui.Signal[bool]`，输入字段同样用 `*ui.Signal[T]`）→ 在 `view()` 中用 `ui.Show(state.open, ...)` 挂载 `sheet(...)`（需要向另一前置浮层让位时在组合布尔条件中排除，如 `func() bool { return a.form.open.Get() && !a.setup.open.Get() }`）→ 关闭时清空信号与敏感字段。

**新增一种连接行为**（认证方式、协议选项）：能力放 `core/sshconn` 的 `Config` 里并写单元测试；应用层只负责从主机记录映射到 `Config`（`hopConfig`）和处理新的错误类型（`connectFailed`）。

**新增设置项**：跨设备一致的偏好加进 `settings.go` 的 `settings` 结构体，通过 `a.saveSettings` 写进保险库（固定 ID `settings`）；只属于当前设备的配置加进 `deviceSettings` 结构体，通过 `a.saveLocal` 写入配置目录下的 `device.json`。

## 依赖

| 依赖 | 用途 | 协议 |
|---|---|---|
| `github.com/egoist/mygo` v1.0.0-beta.15 | 保留式响应式原生 UI（`Signal`/`Memo`/`Watch`/`Show`/`For`/`DynamicOn`）、CSS Grid（`Columns`/`RepeatAutoFit`）、`ZStack`、声明式 `style`（含 `Size`/`Insets`/`BreakAll`）、原生菜单（`ItemStyle`/`SeparatorStyle`）、`ui/markdown`、窗口、终端插件（libghostty-vt）、玻璃插件、系统安全存储、自动化插件 | MIT |
| `golang.org/x/crypto` v0.61.0 | SSH（含 `mlkem768x25519-sha256`、`ssh-mldsa44-ed25519`、`ssh-mldsa-87`）、Argon2id、XChaCha20-Poly1305、knownhosts、agent | BSD-3 |
| `golang.org/x/net/proxy` | SOCKS5 | BSD-3 |
| `github.com/pkg/sftp` | SFTP 客户端，以及测试服务器的 SFTP 子系统 | BSD-2 |
| `github.com/creack/pty` | 只给开发服务器用（真实 shell） | MIT |

MyGo v1.0.0-beta.15 支持 macOS、Windows、Linux、浏览器以及 iOS / Android 原生 UI（`ui/mobile`），其终端插件（`plugins/terminal` / `libghostty-vt`）也已加入 iOS / Android 的 `Options.Conn` 远程流支持；但预编译移动端 `libghostty-vt` 产物以及移动端触控滚动、选字、软键盘交互仍待补齐与适配。
