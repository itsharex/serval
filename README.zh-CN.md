<div align="center">

<img src="resources/icon.png" width="96" alt="Serval 图标">

# Serval

**基于 Go 与 [MyGo](https://github.com/egoist/mygo) 构建的轻量、安全、原生跨平台 SSH 与 SFTP 工作台。**

支持 SSH、Telnet、串口与本机终端，提供多标签与任意比例分屏终端、多级跳板机与 SOCKS5 / HTTP 代理、本地／远程／动态端口转发、可拖拽调节的双栏 SFTP 文件抽屉、终端内 `rz` / `sz`（ZMODEM）高速传输、TOTP 自动验证码、多窗格广播输入、参数化代码片段与右侧停靠式 AI Agent —— 全部主机、密钥与凭据均保存在端到端加密保险库中，支持通过 WebDAV、S3 兼容对象存储与本地同步文件夹跨设备无感合并。

[![Checks](https://github.com/jhzhang09/serval/actions/workflows/check.yml/badge.svg)](https://github.com/jhzhang09/serval/actions/workflows/check.yml)
[![Release](https://img.shields.io/github/v/release/jhzhang09/serval?include_prereleases&sort=semver)](https://github.com/jhzhang09/serval/releases)
[![Go](https://img.shields.io/github/go-mod/go-version/jhzhang09/serval)](go.mod)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
![Platforms](https://img.shields.io/badge/platform-macOS%20%7C%20Windows%20%7C%20Linux-lightgrey)
[![Listed on Awesome MyGo](https://awesomemygo.dev/badge.svg)](https://awesomemygo.dev/apps/serval)

[English](README.md) · **简体中文**

</div>

![Serval 工作区预览](docs/screenshots/workspace.png)

## 为什么选择 Serval

- **纯正的原生桌面界面，彻底告别 WebView。** 基于 [MyGo](https://github.com/egoist/mygo) 原生 GPU 渲染构建：纯 Go 实现，不含 Electron、WebView、Node.js，无任何外部运行时依赖。macOS 安装包仅约 5.7 MB，多会话常驻内存约 100 MB，空闲 CPU 接近 0%。
- **端到端加密保险库与多端无冲突同步。** 主机、私钥、密码、口令、TOTP 密钥、代理、端口转发与代码片段全部存储在 `vault.json` 中：主密码经 **Argon2id** 派生密钥，每条记录使用 **XChaCha20-Poly1305** 独立加密（磁盘文件中连主机名与 IP 地址都不以明文出现）。内置混合逻辑时钟（HLC）按记录合并算法，支持通过 **WebDAV**、**S3 兼容对象存储**（AWS S3、Cloudflare R2、MinIO、阿里云 OSS、腾讯云 COS 等）或**本地同步文件夹**（iCloud Drive、Dropbox、Syncthing）在多台设备间安全同步。
- **外观与主机识别。** 浅色模式用天蓝侧栏、白色工作区、雾灰输入框和墨黑主按钮。深色模式用夜蓝侧栏、石墨色工作区和浅色主按钮。每台主机按 ID 生成独立斑纹，生产环境保留红色警示，非活动窗格适度淡化。
- **丝滑的终端、SFTP 与 ZMODEM 协同体验。** 打开或收起侧栏、双栏文件抽屉时宽度一步到位，绝不触发连续 `SIGWINCH` 重绘风暴；双栏 SFTP 抽屉跟随终端工作目录（OSC 7），支持调整抽屉总宽度与左右分栏比例、文件与文件夹双向拖拽传输、远端 UTF-8 文本就地编辑以及纯 Go 原生 `rz` / `sz`（ZMODEM）收发。
- **严格的主机指纹与安全边界。** 首次连接未知主机必须人工核对指纹（加密存入保险库并随设备同步，`~/.ssh/known_hosts` 仅只读参考）；主机密钥发生变化时一律阻断连接，绝不提供带风险的“忽略并继续”。

## 功能一览

| 模块 | 核心能力 |
|---|---|
| **加密保险库与同步** | Argon2id + XChaCha20-Poly1305 逐条记录加密；首次保存秘密时引导设置主密码；设置“安全”分页集中管理闲置自动锁定、本机安全存储自动解锁、修改主密码、已知主机与本地加密备份导出／导入恢复／跨库合并；所有密码与密钥输入框支持明文显隐切换（关闭或锁定时自动清零）；支持 **WebDAV**、**S3 兼容对象存储**与**本地同步文件夹**同步（切换分页或关闭时自动保存草稿，一键“立即同步”双向按记录合并与 ETag 乐观锁冲突防护）。 |
| **首页** | 直接添加主机、打开本地终端或搜索主机和操作。最近连接最多显示五台主机，名称和地址分行显示，悬停可查看完整内容。窗口较矮时可以滚动。 |
| **主机、分组与命令面板** | 左侧栏支持拖动调整宽度并持久化；支持添加、编辑、复制、删除主机，以及可持久保存的空自定义分组与跨组拖拽排序（折叠分组带在线绿点与数量提示）；主机行内直接显示 `#tag` 标签芯片并支持多标签横向滚动筛选与搜索快速清空；主机表单支持粘贴 `user@host[:port]` 自动拆分、可折叠高级选项与表单内“测试连接”（SSH/Telnet/串口）；异步连通性探测校验 `SSH-` 版本横幅并穿透代理隧道，状态直接呈现在主机图标上（不可达置灰、可达保持饱满彩色），右侧绿点专用于表示已打开会话；已打开主机支持多次双击开启多个并行标签；每台主机可标记“生产环境”（红框警示与广播二次确认）；`⌘K` 命令面板支持快速连接与全部操作直达。 |
| **认证、MFA 与密钥** | 支持“自动”（依次尝试私钥、`ssh-agent`、密码，支持预先填入可选回退密码）、“仅密码”、“仅私钥”三种策略；内置密钥管理器支持导入或生成 **Ed25519**、复合抗量子 **ML-DSA-44 + Ed25519**、纯后量子 **ML-DSA-87**（NIST L5）与 **RSA 4096** 私钥及主机表单内联导入，支持主密码二次核验后查看私钥/口令（60 秒自动隐藏、30 秒防覆盖自动清空剪贴板与 `0600`/`0644` 原子导出），并支持多主机搜索与分组筛选的并发批量公钥部署（一键全部部署、实时进度、取消/重试失败项与自动绑定私钥）；默认协商抗量子混合密钥交换（`mlkem768x25519-sha256`）并在窗格状态栏展示 `PQ` 徽章；支持 `keyboard-interactive` 多步验证（PAM / OTP）与 **RFC 6238 TOTP**（`otpauth://` 或 Base32）；支持按主机开启 `ssh-agent` 转发与登录后自动执行脚本。 |
| **多级跳板机与代理** | 可视化串联最多 **8 级跳板机**（含地址展示与链路预览，自动展开并检测环路），逐跳独立核对指纹与询问密码；内置 **SOCKS5** 与 **HTTP** 代理管理（支持加密保存代理密码），多台主机一键复用。 |
| **端口转发** | 统一管理**本地转发（Local）**、**远程转发（Remote）**与**动态转发（SOCKS5）**；列表支持紧凑启停与删除，编辑表单使用下拉框绑定主机（连接后自动开启、断开后自动关闭），终端窗格栏显示可点击活跃转发徽章，亦可手动启停并实时查看监听地址与双向流量统计。 |
| **多标签与分屏终端** | 支持远程 **SSH、Telnet、串口（Serial）**与**本机终端（Local Shell）**混排；标签栏支持横向滚动、`⌘T` / `+` 键快速新建本机终端、同主机多次双击多开与无遮挡连接状态胶囊指示，支持拖拽与快捷键切换/排序（`⌘1..9`、`⌘[`/`]`）；水平／垂直任意比例拆分窗格并支持快捷键焦点切换（`⌘⌥←`/`→`）、终端内查找（`⌘F`）、带 CPU/内存/磁盘进度条的轻量级 SSH 服务器状态监控栏、断线指数退避自动重连、启动时按原窗格布局恢复上次会话；支持字号、行高、光标样式、选中自动复制、右键行为、回滚缓冲区（MB）与多套深浅色终端主题即时切换。 |
| **广播输入与代码片段** | **广播输入**开启时自动展示顶部控制条，可直接点击窗格编号芯片（`#1..N`）或“全选当前窗格”控制同步范围（生产环境窗格加入前强制二次确认）；**代码片段**支持从侧栏快捷入口直接打开与列表搜索筛选，列表行提供一键直接执行与“更多”菜单，并支持 `{{变量名}}` / `{{变量名=默认值}}` 模板占位符与多行确认。 |
| **双栏 SFTP 文件抽屉** | `⌘J` 呼出左右双栏（窄窗口下与 AI 抽屉自动互斥），顶部带关闭按钮并支持点击输入路径、对称文件名筛选、隐藏文件切换与按名称/大小/时间排序；提供本机常用目录快捷菜单、远程目录书签、固定远程目录（暂停跟随终端切换）与“在终端进入此目录”；支持拖动调整抽屉总宽度与内部分栏比例；支持文件与递归文件夹双向拖拽（本机同名替换确认）、新建空文件（`+ 新建文件`）、本地与远程递归删除、传输队列失败重试／单项移除／一键清理已完成项，以及双击或右键打开的带行数/大小/换行符状态栏、自动换行开关与外部修改冲突检测的**本地与远端 UTF-8 文本在线编辑**。 |
| **ZMODEM（`rz` / `sz`）与日志** | 纯 Go 自研 ZMODEM 协议栈，在远程终端直接运行 `rz` 或 `sz` 即可弹出原生文件／目录选择框高速传输，带实时进度、速率与取消支持；可选开启远程会话纯文本日志记录。 |
| **AI Agent 助手** | `⌘I` 呼出右侧停靠式 AI Agent、`⌘⇧I` 呼出终端行内快捷 AI，以及同窗格绑定的一键报错分析（`⌘E`）；支持多提供商（代理、自定义 Headers、推理强度、多模态图片与“对话/流式/工具”三项能力探测及纯聊天降级）；标题栏显示 `窗格 #N` 与实时权限状态，支持统一出站脱敏与发送前预览、人工接管、跨服务商历史隔离、最小主机拓扑开关、四层防 OOM 与只读资源炸弹护栏（远端资源沙箱、输出洪水早停、无边界扫描软拦截自修正、STW 调试工具拦截与高负载动态刹车）、后台长任务（`exec_start`/`exec_poll`/`exec_stop`）、`sftp_grep`/`sftp_find`、`sftp_write`/`sftp_edit` 带 Diff 审批与一键回滚、多机金丝雀执行与 `/diff-hosts` 只读对比、断连写操作“结果未知”安全提示、主机级 AI 策略（只读/禁用/仅本地）、AST Fail-Closed 安全门控、操作审计日志与双向 MCP。 |

## 界面预览

| 欢迎页与主机侧栏（[深色预览](docs/screenshots/welcome-dark.png)） | SSH 会话与 AI 助手 |
|---|---|
| ![欢迎页与主机侧栏](docs/screenshots/welcome.png) | ![AI Agent 侧边抽屉](docs/screenshots/ai-agent.png) |

| [终端设置](docs/screenshots/settings-terminal.png) | [安全设置与已知主机](docs/screenshots/settings-known.png) |
|---|---|
| 字号、行高、光标与配色分组排列，可用方向键切换。 | 超过五条记录时可按主机名、地址或端口筛选。滚动条与操作区域分开。 |

## 安装指南

### Homebrew（macOS）

```bash
# 桌面应用（macOS 13+）—— 安装 Serval.app、配置 `serval` 命令并自动移除隔离属性
brew install --cask jhzhang09/tap/serval
```

### 手动下载安装包

前往 [**GitHub Releases**](https://github.com/jhzhang09/serval/releases) 页面下载对应平台的最新版本：

| 平台 | 安装包 |
|---|---|
| macOS 13+（Apple Silicon 与 Intel 通用） | `serval-<version>.dmg` |
| Windows 10 1809+ / Windows 11 | `serval-setup-<version>-<arch>.exe`（安装版）或 `serval-<version>-windows-<arch>-portable.zip`（免安装版） |
| Linux（glibc 2.28+，GTK 3） | `serval_<version>_<arch>.deb` 或 `serval-<version>-linux-<arch>.tar.gz` |

所有发布版本均附带 `SHA256SUMS.txt` 与 [GitHub 构建来源证明（Build Provenance Attestation）](https://docs.github.com/actions/security-for-github-actions/using-artifact-attestations)，可通过以下命令校验真实性：

```bash
gh attestation verify <文件名> --repo jhzhang09/serval
```

<a id="macos-gatekeeper"></a>
<details>
<summary><b>手动下载 <code>.dmg</code> 后 macOS 提示“无法打开 Serval”</b></summary>

发布构建使用临时签名（通过 Homebrew Cask 安装时会自动移除隔离属性）。若从浏览器手动下载 `.dmg` 安装，只需在终端执行一次以下命令即可正常打开：

```bash
xattr -dr com.apple.quarantine /Applications/Serval.app
```

或者先尝试打开一次，随后前往 **系统设置 → 隐私与安全性** 点击 **仍要打开**。
</details>

<details>
<summary><b>Windows 出现 SmartScreen 警告</b></summary>

点击 **更多信息 → 仍要运行** 即可。
</details>

<details>
<summary><b>Linux</b></summary>

```bash
sudo apt install ./serval_<version>_amd64.deb
# 或直接解压运行（也可执行包内的 install.sh 安装到 ~/.local）：
tar xzf serval-<version>-linux-amd64.tar.gz && ./serval
```
</details>

### 从源码构建

需要 Go 1.27.3+，支持 macOS 13+、Windows 10 1809+ 或 Linux（glibc 2.28+，GTK 3）。

```bash
git clone https://github.com/jhzhang09/serval.git
cd serval
go tool mygo dev      # 开发模式运行
go test ./...         # 运行全部测试
go tool mygo build    # 打包当前平台原生安装包到 build/（macOS 生成 Serval.app 与 .dmg）
go run ./cmd/genicon  # 重新生成应用图标
```

## 查找、切换与撤销

- 主机侧栏和[命令面板](docs/screenshots/palette.png)都支持空格组合条件。输入 `研发环境 #ci` 可查找匹配“研发环境”且带有完整 `ci` 标签的主机。筛选时分组会暂时展开，用 ↑ ↓ 选择，按回车打开。焦点在侧栏输入框时，按 `⌘K` 将筛选条件带入命令面板。
- 命令面板可以只看主机、会话、片段或操作。搜索框有内容时按 `Esc` 清空，再按一次关闭。多标签时点击标签栏的向下箭头可直达会话列表。同名会话按标签栏编号区分，选择后切回原会话。选中主机或片段后点击“编辑”可直接修改，回车仍按底部提示连接或发送。
- 拖动主机或用菜单移动后，可在 8 秒内点击提示中的“撤销”恢复最近一次调整。如果相关分组成员或顺序已变化，撤销会停止。关闭 AI 或文件面板后，输入焦点回到原终端窗格。

## 外观主题与快捷键

- **折叠设置**　点击整行标题或按 `Enter`、空格展开与收起。AI 设置里的安全规则和 MCP 可同时展开，用 ↑ ↓ 切换标题。折叠或切换分页会保留草稿，关闭设置前请点击“保存安全规则”或“应用端口”提交修改。[浅色示例](docs/screenshots/settings-mcp.png) · [深色示例](docs/screenshots/settings-mcp-dark.png)

点击侧栏底部「**设置**」、按 `⌘,`（Windows / Linux 为 `Ctrl+Shift+,`），或通过命令面板（`⌘K`）可在**通用、安全、终端、同步、AI、关于**六个分页中配置偏好设置：

- **外观与语言**：支持**浅色、深色、跟随系统**外观（含原生毛玻璃透明效果），界面根据系统语言自动适配 **English** 与**简体中文**。
- **终端配色**：内置系统默认及 **Dracula**、**Nord**、**Tokyo Night**、**Catppuccin Mocha**、**Catppuccin Latte**、**GitHub**、**One Light** 等配色方案，支持实时调节字号、行高、光标样式、选中自动复制、右键行为与回滚行数限制。

macOS 使用 `⌘`；Windows 与 Linux 使用 `Ctrl+Shift`，避免与终端内常用的 `Ctrl+D`、`Ctrl+W`、`Ctrl+K` 冲突：

| 操作 | macOS | Windows / Linux |
|---|---|---|
| 打开设置 | `⌘,` | `Ctrl+Shift+,` |
| 打开命令面板（终端聚焦时也生效） | `⌘K` | `Ctrl+Shift+K` |
| 在面板搜索框切换全部、主机、会话、片段、操作 | `⌘1`–`⌘5` | `Ctrl+Shift+1`–`5` |
| 在面板搜索框编辑选中的主机或片段 | `⌘E` | `Ctrl+Shift+E` |
| 添加主机 | `⌘N` | `Ctrl+Shift+N` |
| 新建本机终端 | `⌘T` | `Ctrl+Shift+T` |
| 在当前终端窗格中查找 | `⌘F` | `Ctrl+Shift+F` |
| 向右拆分终端窗格 | `⌘D` | `Ctrl+Shift+D` |
| 向下拆分终端窗格 | `⌘⌥D` | `Ctrl+Shift+Alt+D` |
| 切换上一／下一分屏窗格焦点 | `⌘⌥←` / `⌘⌥→` | `Ctrl+Shift+Alt+←` / `→` |
| 关闭当前终端窗格 | `⌘W` | `Ctrl+Shift+W` |
| 切换到第 1–8 / 末尾标签页 | `⌘1`–`⌘9` | `Ctrl+Shift+1`–`9` |
| 切换上一／下一标签页 | `⌘[` / `⌘]` | `Ctrl+Shift+[` / `]` |
| 左移／右移当前标签页顺序 | `⌘⌥[` / `⌘⌥]` | `Ctrl+Shift+Alt+[` / `]` |
| 显示或收起双栏 SFTP 文件抽屉 | `⌘J` | `Ctrl+Shift+J` |
| 显示或收起 AI Agent 侧边抽屉 | `⌘I` | `Ctrl+Shift+I` |
| 终端行内快捷 AI 命令生成 | `⌘⇧I` | `Ctrl+Alt+I` |
| AI 分析当前窗格终端报错 | `⌘E` | `Ctrl+Shift+E` |
| 显示或收起左侧主机栏 | `⌘\` | `Ctrl+Shift+\` |
| 保存本地或远端在线编辑的文本 | `⌘S` | `Ctrl+S` |

## 安全与同步机制

所有主机、私钥、密码、口令、TOTP 密钥、代理、端口转发规则与代码片段均存储在跨平台统一的加密文件 `vault.json` 中，详细格式与演进规则见 [docs/storage.md](docs/storage.md)。

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/diagrams/vault-encryption-zh-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="docs/diagrams/vault-encryption-zh-light.svg">
  <img alt="Serval 保险库加密与密钥派生架构图" src="docs/diagrams/vault-encryption-zh-light.svg">
</picture>

*存储路径：`%AppData%\Serval\vault.json`（Windows）· `~/Library/Application Support/Serval/vault.json`（macOS）。双层信封加密将主密码（经 Argon2id 派生 KEK，永不落盘）与随机 32B 保险库主密钥（VK，用于逐条 XChaCha20-Poly1305 + AAD 认证加密）解耦；系统安全存储仅缓存 VK 供启动自动解锁，改主密码只重新包裹 VK 而无需重加密业务记录。*

- **逐条记录独立加密。** 主密码经 **Argon2id** 派生密钥加密保护随机保险库密钥，每条记录再使用 **XChaCha20-Poly1305** 单独加密。磁盘文件中只有记录 ID、类型和版本号是明文，看不到任何主机名、IP 地址、密码或私钥。
- **绝不妥协的主机密钥校验。** `~/.ssh/known_hosts` 仅作只读参考；首次连接确认的主机指纹加密写入保险库随设备同步，主机密钥变更时一律强制拒绝连接。
- **可选本机安全存储自动解锁。** 默认勾选“在这台设备上记住”，仅将本机保险库密钥（不包含业务数据）存进 macOS 钥匙串、Windows 凭据管理器或 Linux Secret Service；无 Secret Service 的无头 Linux 环境自动优雅降级为主密码解锁。
- **多端无冲突合并。** 每条记录携带混合逻辑时钟（HLC）版本号及 90 天删除墓碑，不同设备或客户端版本并发修改均可安全按记录合并，不丢失新字段。支持 **WebDAV**（坚果云、Nextcloud、群晖 NAS 等）、**S3 兼容对象存储**（纯 Go SigV4 签名，支持 AWS S3、Cloudflare R2、MinIO、阿里云 OSS、腾讯云 COS 等）与**本地同步文件夹**（iCloud Drive、OneDrive、Syncthing），配合 ETag 乐观锁保障多端并发安全。
- Serval 不读取 `~/.ssh/config`，也不从第三方 SSH 工具导入明文配置。

## 验证结果（Apple M2 Max，MyGo v0.10.0）

| 项目 | 结果 |
|---|---|
| 打包体积 | `Serval.app` 20.1 MB，安装镜像 `.dmg` 6.3 MB |
| 2 个会话、3 个终端 | 物理内存约 116 MB；空闲 CPU 约 0.1%（会话稳定后），无会话 0.15% |
| 10 个会话（空闲） | 物理内存约 100 MB，CPU 约 0% |
| 100 万行、约 66 MB 输出 | 1.62 秒（本机回环吞吐测量） |
| 反复开关会话 6 轮 | 内存平稳不持续增长，TCP 连接全部释放 |
| 终端渲染 | 24 位真彩色、中文宽字符、`vim` 分屏、`top` 全屏正常 |
| 私钥与保险库安全 | 带口令私钥导入、主密码派生、XChaCha20-Poly1305 加密落盘；`vault.json` 中无任何明文主机名、地址、密码或私钥 |
| 跳板机、代理与转发 | 多跳指纹与密码逐跳验证、SOCKS5 / HTTP 代理、本地／远程／动态端口转发往返验证通过 |

> **MyGo 1.0（已升级至 `v1.0.0-beta.15`）保留式响应式 UI 说明**：在 `v1.0.0-beta.4` 迁入保留式响应式树（`Signal`/`Memo`/`Watch`/`Show`/`For`/`DynamicOn`）、自适应亮暗令牌、声明式 `style` 与原生菜单样式的实测（Linux amd64 无头虚拟机基准）中，`BenchmarkUIFrameRender`（50 台主机稳态重绘）从 v0.11.1 的约 **1.30 ms/op、101,661 B/op、1,563 allocs/op** 降至 **9,123–9,190 ns/op（约 9.2 µs）、0 B/op、0 allocs/op**，并通过 `go tool mygo vet .` 零警告与响应式泄漏全零诊断。此前升级至 `v1.0.0-beta.7`（启用 `ui.ZStack`、CSS Grid `Columns`/`RepeatAutoFit` 与 `Size`/`Insets` 简写）及 `golang.org/x/crypto v0.60.0`（默认抗量子 KEX 与 `ML-DSA` 密钥）。

在 `beta.11` 中，AI 回复会随内容增长或窗口缩小自动跟到底部。向上滚动可暂停跟随，点击“回到底部”即可恢复。主机、代理和转发表单会为地址和端口请求字母数字或数字输入模式。升级至 `beta.15` 后，终端右键行为更改会即时生效（`SetRightClick`），复制时默认省略 SGR 8 隐藏文本（`CopyVisibleOnly`），密码/数字/ASCII 技术字段禁用输入法组词（`InputMethod(false)`），AI 报错分析（`⌘E` / `Ctrl+Shift+E`）优先提取当前终端选区，Markdown 内部 `#anchor` 链接交由内置锚点滚动处理。

## 文档与代码结构

| 文档 / 路径 | 说明 |
|---|---|
| [AGENTS.md](AGENTS.md) | 开发约定、常用命令、硬性约束与测试要求 |
| [docs/architecture.md](docs/architecture.md) | 架构分层、线程模型、数据流与扩展点 |
| [docs/storage.md](docs/storage.md) | 加密保险库格式、混合逻辑时钟与多端合并规范 |
| [docs/roadmap.md](docs/roadmap.md) | 功能演进路线图与验收标准 |
| [docs/releasing.md](docs/releasing.md) | GitHub Actions 自动发版与 Homebrew Cask 更新流程 |
| [docs/review-checklist.md](docs/review-checklist.md) | 交付自查与代码审查清单 |
| `core/sshconn` | SSH 连接、跳板机、代理、主机密钥校验、终端、SFTP（不依赖 UI） |
| `core/vault` | 加密保险库、Argon2id 派生、混合逻辑时钟、按记录合并（不依赖 UI） |
| `core/syncer` | WebDAV、S3 兼容对象存储（SigV4）与同步文件夹传输层（不依赖 UI） |
| `core/keys` | 私钥解析、Ed25519 / RSA 4096 / ML-DSA-44+Ed25519 / ML-DSA-87 生成与指纹计算（不依赖 UI） |
| `core/hosts` | 主机、代理、转发模型、发行版识别与跳板机链路解析（不依赖 UI） |
| `core/totp` | RFC 6238 TOTP 动态验证码（不依赖 UI） |
| `core/zmodem` | 纯 Go 自研 ZMODEM 协议实现（`rz` / `sz`，不依赖 UI） |
| `core/ai` | OpenAI/Anthropic SSE 流式客户端、多模态支持、AST Fail-Closed 安全门控、脱敏与 Markdown 解析（不依赖 UI） |
| `core/aimcp` | 纯 Go 回环 JSON-RPC 2.0 MCP Server（Bearer 鉴权）与 HTTP/stdio MCP Client（不依赖 UI） |
| `core/telnet` / `core/serial` | Telnet 协议与跨平台串口（Serial）传输层（不依赖 UI） |
| `design/` | 视觉规范：配色、字体、Lucide 图标、动效与主机斑纹生成 |

## 参与贡献

欢迎提交 Issue、功能建议与 Pull Request！在提交代码前请先阅读 [AGENTS.md](AGENTS.md) 与 [docs/review-checklist.md](docs/review-checklist.md)，并确保本地通过全部静态检查与测试：

```bash
go vet ./... && gofmt -l .                      # gofmt 应当无任何输出
go tool mygo vet .
go test -race -count=1 ./core/... ./design/... && go test -count=1 .
```

## 致谢

衷心感谢以下开源项目及其作者：

- **[MyGo](https://github.com/egoist/mygo)**（作者 [@egoist](https://github.com/egoist)）—— 纯 Go 原生桌面 UI 框架，为 Serval 提供了跨 macOS、Windows 与 Linux 的 GPU 渲染窗口、虚拟化列表、终端插件与毛玻璃视觉效果。
- **[Netcatty](https://github.com/binaricat/Netcatty)** 与 **[Kero](https://github.com/egoist/kero)** —— 提供了产品交互与冷调玻璃视觉设计的灵感参考（Serval 完全独立实现，未复用任何 GPL 代码）。
- **[golang.org/x/crypto](https://pkg.go.dev/golang.org/x/crypto)** 与 **[pkg/sftp](https://github.com/pkg/sftp)** —— 提供 SSH、Argon2id、XChaCha20-Poly1305 与 SFTP 协议基础能力。
- **[JetBrains Mono](https://www.jetbrains.com/lp/mono/)**（SIL OFL 1.1）与 **[Lucide Icons](https://lucide.dev/)**（ISC）。

## 作者与许可证

由 **[jhzhang09](https://github.com/jhzhang09)** 开发与维护（[github.com/jhzhang09/serval](https://github.com/jhzhang09/serval)）。

本项目基于 [MIT 许可证](LICENSE) 开源。
