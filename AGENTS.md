# AGENTS.md

给在这个仓库里工作的 AI agent 和开发者。先读完这一页，再按“必读文档”的顺序读相关部分。

## 项目一句话

Serval 是用 Go 和 [MyGo](https://github.com/egoist/mygo) 原生 UI（GPU 绘制，没有 WebView）写的 SSH 客户端，目标是功能对齐 [Netcatty](https://github.com/binaricat/Netcatty)，但更轻、更好看、更易用，数据加密并可以在 Windows、macOS、Linux（以后还有 iOS、安卓）之间同步。协议 MIT。当前是早期开发版本（0.1.0）。

## 必读文档

| 文档 | 什么时候读 |
|---|---|
| 本页 | 每次开始工作前 |
| [docs/architecture.md](docs/architecture.md) | 改任何代码之前：分层、线程模型、数据流、扩展点 |
| [docs/roadmap.md](docs/roadmap.md) | 领任务时：每个任务的范围、涉及文件、验收标准、依赖 |
| [docs/storage.md](docs/storage.md) | 碰保险库、密码、私钥、同步时：加密格式和演进规则 |
| [docs/review-checklist.md](docs/review-checklist.md) | 交付前自查；验收方按它检查 |
| [README.md](README.md) | 面向用户的功能说明和验证数据，功能变化时要同步更新 |

## 常用命令

所有命令在仓库根目录执行。需要 Go 1.27.3+。

```bash
go tool mygo dev                                                                      # 开发运行
go test -race -count=1 ./core/... ./design/...                                        # 核心包全量竞态测试（约 1 分钟）
go test -count=1 .                                                                    # 根包全部界面测试（约 45 秒）
go test -race -count=1 ./core/... ./design/... && go test -count=1 .                  # 合并/发版前完整验证（约 2 分钟）
go test -race -run 'Key|Vault' ./...                                                  # 开发中只跑相关测试与竞态，几十秒
go vet ./... && go tool mygo vet . && gofmt -l .                                      # 静态检查、MyGo 响应式检查和格式，gofmt 不应输出任何文件
go tool mygo build                                                                    # 打包到 build/<平台>/（macOS 出 .app 和 .dmg）
go run ./cmd/genicon                                                                  # 重新生成应用图标
```

真机验收（需要 macOS 桌面会话，见 [tools/e2e](tools/e2e)）：

```bash
tools/e2e/run.sh /tmp/serval-e2e                        # 终端 1：启动开发 SSH 服务器和可自动化的 Serval
python3 tools/e2e/serval_e2e.py /tmp/serval-e2e smoke   # 终端 2：冒烟流程，通过时打印“smoke 通过”
```

**不要在仓库根目录运行 `go build .`**：它会在根目录生成一个 20 MB 的 `serval` 可执行文件。检查能否编译用 `go vet ./...`，需要二进制时用 `go build -o <别处>`。

## 目录地图

| 路径 | 内容 |
|---|---|
| `core/sshconn` | SSH 连接、跳板机、代理、主机密钥校验、终端、SFTP。不依赖 UI |
| `core/vault` | 加密保险库、混合逻辑时钟、按记录合并（同步核心）。不依赖 UI |
| `core/keys` | 私钥解析、生成、指纹。不依赖 UI |
| `core/hosts` | 主机结构、跳板机链路解析。不依赖 UI |
| `core/totp` | RFC 6238 验证码。不依赖 UI |
| `core/zmodem` | ZMODEM 协议（rz/sz），自己按协议文档实现，不能参考 lrzsz（GPL）。不依赖 UI |
| `design/` | 设计规范：配色、字体、图标、动效、主机斑纹 |
| `*.go`（根目录） | 应用层（package main）：状态、视图、面板，见架构文档 |
| `internal/devsshd`、`cmd/devsshd` | 测试用 SSH 服务器，只监听回环地址 |
| `internal/devproxy` | 测试用 SOCKS5、HTTP 代理 |
| `tools/e2e` | 真机验收脚本 |
| `docs/` | 设计和计划文档 |

## 硬性约束

违反下面任何一条的改动都不会被验收。

**许可证**
1. **不要复制或改写 GPL、AGPL 或没有声明许可证的代码**，包括 Netcatty（GPL-3.0）本身。可以参考它的公开功能和交互，实现必须自己写。复用 MIT、BSD、Apache-2.0 代码要保留版权声明。
2. 新增依赖必须是宽松协议（MIT、BSD、Apache-2.0、ISC），并且在交付说明里写明理由。能用标准库、`golang.org/x/...` 或 MyGo 自带能力解决的，不加新依赖。

**数据与安全**
3. **所有用户数据只存进保险库**（`core/vault`，含独立 AI 会话加密分片 `aichat.vault.json`），不写到别的文件，也不存进系统钥匙串。系统安全存储（`mygo.Secrets`）只用来“在这台设备上记住”保险库密钥。
4. **秘密（密码、私钥、口令、令牌）不能写进未加密的保险库**。保存秘密前调用 `a.requireProtection(...)`，由它弹出“设置主密码”。
5. 写记录用 `hostChange`、`keyChange` 或 `vault.JSONChange`，不要手拼 `vault.Change{Data: ...}`：前者会保留其他版本客户端加的字段。新增记录类型、字段时遵守 [storage.md 的“格式演进”](docs/storage.md)。
6. 不在日志、错误提示、toast、测试输出里打印密码、私钥、口令。
7. 主机密钥校验的行为不能放松：未知主机必须由用户确认；密钥变化一律拒绝，不提供“继续连接”。
8. 开发服务器和代理只能监听、转发回环地址。

**线程与界面**
9. `app` 的字段只在主线程读写。后台 goroutine 只能通过 `a.post(func(){...})` 回到主线程修改状态（见架构文档“线程模型”）。
10. **不要对侧栏、文件抽屉等会改变终端宽度的元素做宽度动画**：终端每次改尺寸都会通知服务器重绘，动画会让远端收到几十次 SIGWINCH。用 `design.SlideIn` 这类只动内容不动布局的过渡。
11. 按钮不能嵌套在按钮里：内层按钮对读屏软件和自动化都不可见。需要“行 + 行尾按钮”时，用外层容器包两个并排的按钮（参考 `hostRow`）。
12. 浮层用 `sheet(...)`（玻璃面板）；需要先完成另一个浮层时（例如设置主密码），原浮层在渲染函数开头判断 `a.setup.open` 让位，不要叠两层模态。安全确认（主机指纹、删除）用 `ui.AlertDialog`，默认按钮放“取消”。

**设计与文案**
13. 视觉风格是冷调玻璃、科技感。**不要使用大地色、暖黄、橙褐等暖色**（项目所有者明确不喜欢）。颜色优先使用自适应亮暗令牌（`design.Color*`、`style.Palette.*` 与 `style.LightDark`），仅在终端配色、应用图标生成等需要具体 RGBA 数值时调用 `design.Of(dark)`，不在业务代码里硬编码颜色值；强调色只有靛蓝一种，红色只用于生产环境和危险操作。
14. 界面文案、代码注释、错误信息用简体中文。错误提示要说清楚发生了什么、用户该怎么做，不要直接显示底层错误（如 `handshake failed`）。按钮文字写动作本身（“添加私钥”，不写“确定”）。
15. 同一个界面里，可点击元素的文字不要重复（测试按文字点击，重复会点错）；必须重复时给元素设 `Key`。

**工程**
16. 只改任务需要的范围，不顺手重构、改名、格式化无关代码。保持既有行为兼容，除非任务就是改行为。
17. 改了行为就同步更新相关注释、README 和 docs；文档和代码不一致视为未完成。

## 编码约定

- Go 代码遵循 `gofmt` 和标准库风格。注释解释**为什么**和边界条件，不重复代码字面意思。
- 错误向上传递时用 `fmt.Errorf("…: %w", err)` 保留原因；面向用户的文字在应用层组织，core 包返回可判断的哨兵错误（如 `sshconn.ErrAuthFailed`、`vault.ErrWrongPassword`）。
- 界面元素：需要被测试或自动化定位的输入框、按钮设 `Key`（如 `addAddress`、`keySubmit`），命名为“面板前缀 + 用途”。图标按钮必须有 `Label` 和 `Tooltip`。
- 新图标从 [Lucide](https://lucide.dev)（ISC）取 SVG 放进 `design/icons/`，格式和现有文件一致。
- core 包不能 import `github.com/egoist/mygo`：它们要能编进移动端（gomobile），也要能在没有窗口的环境里测试。

## 测试要求

| 改动 | 至少需要 |
|---|---|
| core 包逻辑 | 单元测试，覆盖正常路径、错误路径和边界条件 |
| 应用层流程（新面板、新连接行为） | `ui.NewTester` + harness 的流程测试（见 `main_test.go`、`hostform_test.go`） |
| 能看到的界面变化 | 真机运行截图（`tools/e2e`），交付时附上 |
| 修复缺陷 | 先写能复现问题的回归测试 |

- 测试 harness（`newHarness`）会启动真实的开发 SSH 服务器、在临时目录建保险库并设好主密码；`newBareHarness` 是还没设主密码的版本。测试里不要用开发者自己的 ssh-agent（harness 已清空 `SSH_AUTH_SOCK`）。
- 测试里的 Argon2 参数已经调低（`vault.DefaultKDF`），不要在测试里改回正式参数。
- 什么时候跑什么（MyGo 软件光栅器在 `-race` 下慢约 8~10 倍，根包 200+ 界面测试全开 `-race` 需 25+ 分钟，因此按包拆分验证）：

| 时机 | 跑什么 |
|---|---|
| 开发中 | 只跑相关测试：`go test -race -run '<相关测试>' ./<相关包>`，几十秒 |
| 合并进 main / 发版前 | `go tool mygo vet . && go test -race -count=1 ./core/... ./design/... && go test -count=1 .`（约 2 分钟）；若改了 `app.go` 后台并发或新增异步流程，补跑 `go test -race -run '<相关UI用例>' .` |
| 只改文档、注释或打包配置 | 不跑测试；改了 `mygo.json` 这类配置要打包验证 |

  连续做的一组改动，最后合并前跑一次就够，不必每个提交都跑。全量根包 `go test -p 1 -race -count=1 -timeout 35m .` 仅在大改全局并发调度等极少数场景下按需执行。偶发失败要查清原因，不能靠重跑掩盖。`newBareHarness` 会在 `t.Cleanup` 自动断言 MyGo 1.0 响应式诊断计数器（`Untracked`、`StaticEffects`、`OwnedWrites`、`StoreWrites`）全部为 0。

## 工作流程

1. 从 [roadmap](docs/roadmap.md) 领一个任务，确认它的依赖都已完成。范围不清楚或者需要“项目所有者决策”的，先问，不要自己定。
2. 从 `main` 新建分支：`feat/<任务编号>-<简短英文>`，例如 `feat/S1-webdav`；修复用 `fix/…`，文档用 `docs/…`。
3. 小步提交，提交信息用中文，第一行概括改动（50 字以内），正文写原因和影响。
4. **不要推送、不要合并到 main、不要发布**，除非项目所有者明确要求。
5. 删除文件、删除用户数据、改动保险库格式这类不可逆操作，先说明影响并得到确认。

## 交付

完成一个任务后，交回以下内容，由验收方按 [review-checklist](docs/review-checklist.md) 检查：

1. 分支名和提交列表。
2. 改了什么、为什么这样做；有取舍的地方写出备选方案和选择理由。
3. 验证结果：实际运行的命令和输出摘要，真机截图路径。
4. 没做完的、没验证的、已知限制，明确列出来。不要把局部验证说成完整验证。
5. 更新过的文档列表。

**缺少下面任何一项，验收方不看代码、直接退回**（第一批 14 个分支里有 4 个因此带着严重缺陷交付，见 [docs/reviews](docs/reviews)）：

- 合并前验证命令全部通过：`go tool mygo vet .`、`go test -race -count=1 ./core/... ./design/...` 与 `go test -count=1 .`（涉及应用层异步并发改动时附带相关 `go test -race -run ... .` 结果）。
- `tools/e2e` 冒烟流程的输出（`smoke 通过`），以及新功能的真机截图。界面上能点的新入口，都要在真机上点一遍：只在测试里注入的函数（如 `chooseKeyFile`、`chooseFolder`）在正式运行时可能根本没有设置。
- 任务验收标准逐条对应的测试名或截图。

**测试要模拟真实条件**：
- 依赖时间的逻辑（自动锁定、重试、超时），测试里推进时钟的同时要照常渲染帧（`h.tt.Frame()`），真实运行时每次 `a.post` 和动画都会触发重绘。
- 声称“不阻塞主线程”的改动，要用正式参数测量主线程上的耗时，测试里调低过的 Argon2 参数不能证明这一点。
- 改动认证、连接流程时，先跑一遍全部现有的连接测试，再写新测试。

**不要替项目所有者做决定**：roadmap 里标“需决策”的事项，提交备选方案后等确认，不要自行选定并标为已完成。

## 常见坑

- **Unix socket 路径太长**：macOS 上 socket 路径上限约 104 字节。自动化 socket 在工作目录里用相对路径（`tools/e2e` 已处理）。
- **devsshd 每次启动都生成新的主机密钥**：重启开发服务器后 Serval 会按“密钥已变化”拒绝连接，这是正确行为。需要跨重启验证时保持 devsshd 常驻，或者先“重置主机密钥”。
- **自动化操作后元素还没出现**：界面变化要到下一帧才生效，按 key 操作新出现的元素前先 `wait` 一段相邻文字。
- **测试按文字点击点到了标题**：标题和按钮同名时会点错，按钮文字要和标题不同。
- **AlertDialog 弹在面板上面时**：面板里的同名按钮也在树里，点击会报“不是输入目标”，按钮改名或用 Key。
- **主密码派生**：Argon2id 很慢，`vault` 在锁外派生（`keySnapshot`）。新增需要派生的方法时照此处理，否则派生期间所有线程调用 `State()` 都会等锁。
- **rz/sz 的互通测试需要 lrzsz**：`brew install lrzsz`（或 `apt install lrzsz`）。没有安装时 `core/zmodem` 和根目录的相关测试会跳过，交付说明里要写明是否跑过。lrzsz 只在测试时作为外部程序运行，不能链接或复制它的代码。
- **终端的 Conn 不要在持锁时写终端**：终端读输出时会把应答（比如光标位置）写回 Conn。`zmodemConn` 用单独的 `wmu` 保证写终端的顺序，`mu` 持有期间不做阻塞的写，否则两边互相等待。
- **长文字截断用 `style.SingleLine(true)` + `style.Ellipsis("…")`**：MyGo 的 `Ellipsis` 只在 `SingleLine`/`MaxLines` 截断时生效，`style.NoWrap(true)` 单独使用不会截断，文字会画出布局框、压住旁边的元素，而布局矩形看起来完全正常。测试布局时要看像素（参考 `TestHostRowLongTextIsCutWithEllipsis`）。
- **`Element.Size()` 在作用域顶部提升**：`el.Size()` 每次调用都会注册新的布局监听与 `Signal`；必须在组件函数顶部先 `sz := el.Size()` 提升为局部变量，禁止在响应式样式闭包或 `Children` 回调内部反复调用。
- **`Signal.Set` 同步刷新依赖**：`Signal.Set` 会在处理器外同步通知观察器并触发 `ui.Show`/`ui.DynamicOn` 挂载切换；像 `lastDrawer` 这类辅助状态信号须在 `ai.open` / `filesOpen` 之前设置，窗格焦点 `setFocus` 须在 `replace` 前完成，且禁止销毁重挂正在运行的 `terminal.View`。
- **只在测试里注入的函数字段**：`app` 上的 `chooseKeyFile`、`chooseSavePath` 这类字段，测试里会替换，正式运行时由 `main.go` 设置。新增这类字段时同时在 `main.go` 接线，并在真机上触发一次。
