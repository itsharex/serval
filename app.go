package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"serval/core/ai"
	"serval/core/hosts"
	"serval/core/keys"
	"serval/core/serial"
	"serval/core/sshconn"
	"serval/core/telnet"
	"serval/core/totp"
	"serval/core/vault"
	"serval/design"
	"serval/locales"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// knownHostsResult 缓存已信任主机记录解析结果，供 knownHostsMemo 使用。
type knownHostsResult struct {
	items []knownHost
	err   error
}

// app 是窗口显示的全部状态。所有字段与 Signal 只在主线程读写，后台 goroutine 必须通过 post 回到主线程。
type app struct {
	post          func(func())
	uiCtx         *ui.Context
	pendingToasts []ui.Toast

	// vault 是全部用户数据（主机、私钥、密码、代码片段、同步设置）的唯一来源，
	// hosts、keys、snippets、settings 是它解密后的副本，并通过单点 emit 通知界面。
	vault       *vault.Vault
	aiVault     *vault.Vault // 独立加密分片（aichat.vault.json），与主 vault 共享 VK，按需同步
	vaultCtx    context.Context
	vaultCancel context.CancelFunc

	// 响应式数据与派生视图（由 MyGo 1.0 Memo 自动按依赖精确重算）。
	vaultLocked     *ui.Signal[bool]
	hostsSig        *ui.Signal[[]hosts.Host]
	keysSig         *ui.Signal[[]keys.Key]
	proxiesSig      *ui.Signal[[]hosts.Proxy]
	snippetsSig     *ui.Signal[[]snippet]
	forwardsSig     *ui.Signal[[]hosts.Forward]
	settingsSig     *ui.Signal[settings]
	localSig        *ui.Signal[deviceSettings]
	customGroupsSig *ui.Signal[[]string]
	aiChatsSig      *ui.Signal[[]aiChatRecord]
	knownHostsRev   *ui.Signal[int]
	appearanceSig   *ui.Signal[string]
	collapsedGroups *ui.Set[string]

	allTagsMemo       *ui.Memo[[]string]
	groupsMemo        *ui.Memo[[]string]
	filteredHostsMemo *ui.Memo[map[string][]hosts.Host]
	knownHostsMemo    *ui.Memo[knownHostsResult]
	aiProfilesMemo    *ui.Memo[[]aiProfile]

	autoLockMinutes atomic.Int32
	vaultUnlocked   atomic.Bool
	disableAIRedact atomic.Bool
	aiAuditFile     atomic.Bool
	hosts           []hosts.Host
	keys            []keys.Key
	proxies         []hosts.Proxy
	snippets        []snippet
	forwards        []hosts.Forward
	settings        settings
	hostsError      *ui.Signal[string]
	// local 是只属于本机的设置（device.json），不进保险库、不参与同步。
	local      deviceSettings
	devicePath string
	// device 是系统安全存储，只用来“在这台设备上记住”保险库密钥。
	device            deviceStore
	deviceSupported   bool
	rememberedKnown   bool
	rememberedValue   bool
	rememberedVaultID string
	rememberedDev     deviceStore
	syncPassCached    bool
	syncPassValue     string
	syncPassDev       deviceStore
	knownHosts        []string
	// localUser 是本机用户名。主机和跳板机没写用户名时用它，和 OpenSSH 一致。
	localUser string

	// activeTag 是侧栏选中的标签过滤条件，空表示不过滤。
	activeTag *ui.Signal[string]
	// health 记录各主机最近的异步连通性探测状态；probeCancel 取消尚未完成的批量探测。
	health      map[string]hostHealth
	healthSigs  map[string]*ui.Signal[hostHealth]
	healthRev   *ui.Signal[int]
	probeCancel context.CancelFunc
	// 文件抽屉当前是否处于行内路径编辑模式，以及“仅打开 SFTP”连接完成后待展开的主机 ID。
	editingRemotePath  *ui.Signal[bool]
	remotePathDraft    *ui.Signal[string]
	remotePathFocused  bool
	editingLocalPath   *ui.Signal[bool]
	localPathDraft     *ui.Signal[string]
	localPathFocused   bool
	localQuickCacheKey string
	localQuickCached   []localQuickDir
	openFilesOnHostID  string

	// syncDelay、syncEvery 用于测试缩短去抖和周期，零值使用 3 秒和 5 分钟。
	// syncTimer、syncLoopStop、syncing 只在主线程读写；同步本身在后台做。
	syncDelay           time.Duration
	syncEvery           time.Duration
	syncTimer           *time.Timer
	syncLoopStop        context.CancelFunc
	syncing             bool
	syncAgain           bool
	syncManual          bool
	syncErr             string
	syncDifferentVault  bool
	syncOverwriteAsk    bool
	syncOverwriteAskSig *ui.Signal[bool]
	lastSync            time.Time
	syncRev             *ui.Signal[int]
	// syncDirEvery 用于测试缩短同步文件夹的轮询间隔，零值是 5 秒。
	syncDirEvery     time.Duration
	syncDirStop      context.CancelFunc
	askConflicts     bool
	askConflictsSig  *ui.Signal[bool]
	pendingConflicts []syncConflict
	ignoredConflicts map[string]string

	// pingInterval、reconnectBaseDelay、openShellTimeout 用于测试调节保活、重连退避与终端打开超时，零值使用默认值。
	pingInterval time.Duration
	// restoreActive 是恢复会话时上次激活的标签位置（从 1 开始），见 insertRestoredTab。
	restoreActive      int
	reconnectBaseDelay time.Duration
	openShellTimeout   time.Duration

	sidebarOpen *ui.Signal[bool]
	// sidebarWidth 是左侧主机列表宽度（DIP），默认 240，范围 200~360。
	sidebarWidth     *ui.Signal[float32]
	sidebarResizing  *ui.Signal[bool]
	filesOpen        *ui.Signal[bool]
	filesActiveTabID int
	// filesWidth 是文件抽屉的宽度（DIP），filesSplit 是抽屉内本地栏所占百分比。
	filesWidth    *ui.Signal[float32]
	filesSplit    *ui.Signal[float32]
	filesResizing *ui.Signal[bool]
	// aiWidth 是右侧 AI Agent 侧栏的宽度（DIP）。
	aiWidth    *ui.Signal[float32]
	aiResizing *ui.Signal[bool]
	// lastDrawer 记录当前标签最近一次主动打开的右侧抽屉（"files" 或 "ai"），窄窗口两者放不下时保留它。
	lastDrawer *ui.Signal[string]
	// hostFilter 是侧栏过滤框的内容，只留在内存里，重启后清空。
	hostFilter *ui.Signal[string]

	tabs          []*tab
	active        int
	tabsSig       *ui.Signal[[]*tab]
	activeSig     *ui.Signal[int]
	activeTabMemo *ui.Memo[*tab]
	nextID        int

	// connecting 记录正在进行的连接和取消函数（键为连接标识，同一台主机已有会话后可并行发起多个新标签）。
	connecting          map[string]context.CancelFunc
	connectingPhase     map[string]string
	connectingHost      map[string]hosts.Host
	connectingKeys      *ui.Signal[[]string]
	connectingPhaseRev  *ui.Signal[int]
	nextConnSeq         int
	clickOpenedHostID   string
	clickOpenedAt       time.Time
	skipNextClickHostID string
	skipNextClickAt     time.Time
	lastScrolledTabID   int
	sidebarScroll       *ui.ScrollState
	customGroups        []string
	groupSheet          groupDialogState
	// notice 显示最近一次连接失败的原因。
	notice *ui.Signal[string]

	prompts        []*hostKeyPrompt
	promptsHead    *ui.Signal[*hostKeyPrompt]
	filesPromptRev *ui.Signal[int]

	fileOp     fileOpState
	fileDelete *ui.Signal[*fileDeleteState]
	// editor 是正在编辑的远端文本。锁定保险库时清空，避免内存里留下文件内容。
	editor editorState

	auth authSheet
	form hostForm
	// deleting 是等待确认删除的主机。
	deleting     *ui.Signal[*hosts.Host]
	keyPanel     keyPanel
	proxyPanel   proxyPanel
	snippetPanel snippetPanel
	forwardPanel forwardPanel
	// tunnels 是正在监听的转发，键是规则 ID。forwardErr 是最近一次启动失败的说明。
	tunnels        map[string]*liveTunnel
	forwardErr     map[string]string
	forwardRev     *ui.Signal[int]
	dragReadyRev   *ui.Signal[int]
	settingsPanel  settingsPanel
	aiFetchSeq     uint64
	aiFetchTimer   *time.Timer
	ai             aiPanel
	aiInline       aiInlineState
	aiJobs         *aiJobRegistry
	aiAudit        *aiAuditLog
	aiMCP          *aiMCPState
	aiSessions     map[int]*aiPanel // 按标签页 id 隔离各自的 AI 对话与流式任务状态
	aiTabRedirects map[int]int      // 空状态(0)迁移到首个标签页后的映射，保证运行中的后台回调能找到目标会话
	aiActiveTabID  int              // 当前绑定到 a.ai 的标签页 id（0 表示未连接终端标签页）
	aiChats        []aiChatRecord   // 保险库中持久化保存的 AI 历史会话
	aiActivityRev  *ui.Signal[int]
	aiMdOpts       *markdown.Options
	updateURL      string
	httpClient     *http.Client
	updater        appUpdater
	update         updateModel
	// lastCopiedText 记录最近一次从终端复制的文字，供 AI 报错分析直接引用。
	lastCopiedText   string
	lastCopiedAt     time.Time
	lastCopiedTabID  int
	lastCopiedPaneID int
	restore          restorePanel
	setup            setupSheet
	unlock           unlockState
	pal              palette
	askingLock       *ui.Signal[bool]
	// broadcastOn 为真时，当前焦点窗格的键盘输入会同时发到 broadcast 里的其他窗格。
	broadcastOn *ui.Signal[bool]
	// broadcast 是参与广播的窗格 id，只在主线程读写。
	broadcast *ui.Set[int]
	// broadcastAsk 是等待确认加入的生产环境窗格。
	broadcastAsk *ui.Signal[*broadcastAsk]
	// broadcastSource 是正在接收键盘的窗格 id。主线程写，终端输入 goroutine 只读。
	// 0 表示不镜像。被 Send 进去的窗格 id 不同，所以不会再转发出去。
	broadcastSource atomic.Int64
	// idleTime 返回用户多久没有使用键盘和鼠标（系统级，正式运行时是 mygo.Power.IdleTime）。
	// 自动锁定按它判断：不能用“界面最后一次重绘”的时间，终端输出、动画、定时器都会触发重绘。
	idleTime func() time.Duration
	// 系统文件选择框，返回选中的路径（取消时为空）。正式运行时由 installSystemDialogs 设置，测试里替换掉。
	// chooseKeyFile 选私钥（默认打开 ~/.ssh）；chooseUploadFile 选要上传的文件；chooseSavePath 选下载保存的位置。
	chooseKeyFile    func() (string, error)
	chooseUploadFile func() (string, error)
	// chooseUploadFiles 选要用 rz 上传的文件（可多选）；chooseFolder 选 sz 收到的文件存放的文件夹。
	chooseUploadFiles func() ([]string, error)
	chooseFolder      func() (string, error)
	// chooseUploadFolder 选要上传的本地文件夹；chooseDownloadFolder 选文件夹下载到哪里。
	chooseUploadFolder   func() (string, error)
	chooseDownloadFolder func() (string, error)
	chooseSavePath       func(defaultName string) (string, error)
	chooseKeySavePath    func(defaultName string) (string, error)
	// chooseLogDir 选会话日志存放的文件夹。和 sz 的选择框分开，标题不能混用。
	chooseLogDir func() (string, error)
	// chooseBackupFile 选要恢复或合并的保险库备份文件。
	chooseBackupFile func() (string, error)
	// chooseAIImage 为 AI 提问选择截图图片附件。
	chooseAIImage func() (string, error)
	// openURL 打开外部链接。正式运行时由 installSystemDialogs 设置为 mygo.Shell.OpenExternal，测试里替换掉。
	openURL func(url string) error
	// sessionLogNoted 避免每个输出包都弹出同一次写入失败。
	sessionLogNoted bool
	// sessionLogPicking 表示文件夹选择框还开着，忽略重复点击。
	sessionLogPicking bool
	// dragRoot 是拖到桌面之前临时下载的目录。dragCopies 按标签和远程路径记下准备好的副本：
	// 同一路径在不同主机上是不同的文件。只在主线程读写。
	dragRoot   string
	dragCopies map[dragKey]*dragCopy
	// localDir 是文件抽屉左侧列出的本机目录。localGen 用来丢掉过期的列举结果。
	localDir        string
	localDirSig     *ui.Signal[string]
	localFailedDir  string
	localEntries    []localEntry
	localEntriesSig *ui.Signal[[]localEntry]
	localErr        string
	localErrSig     *ui.Signal[string]
	localGen        int
	localLoadingDir string
	localFilter     *ui.Signal[string]
	localSortBy     *ui.Signal[int]
	localSortDesc   *ui.Signal[bool]
	localHideHidden *ui.Signal[bool]
	localQuickRev   *ui.Signal[int]
	// pendingUploads 是等待确认替换远端同名文件的上传，一次拖进多个文件时逐个询问。
	pendingUploads     []*pendingUpload
	pendingUploadsHead *ui.Signal[*pendingUpload]
	// pendingDownloads 是拖放下载到本地已有同名普通文件时等待确认替换的队列。
	pendingDownloads     []*pendingDownload
	pendingDownloadsHead *ui.Signal[*pendingDownload]
	// pendingFolders 是等用户决定如何处理同名文件的文件夹上传。
	pendingFolders     []*folderPlan
	pendingFoldersHead *ui.Signal[*folderPlan]
	// challenges 是等待用户回答的多步验证（keyboard-interactive）询问，依次显示。
	// 经跳板机连接时，跳板机和目标主机可能先后都要求验证码。
	challenges     []*challengeSheet
	challengesHead *ui.Signal[*challengeSheet]
	// transferHideDelay 为传输全部完成后的浮层自动收起延迟（测试可覆盖；<=0 时使用默认值）。
	transferHideDelay time.Duration
	// secretClipTimer / secretClipValue 控制复制私钥或口令后定时自动清空剪贴板；
	// secretClipTTL 与 secretRevealTTL 供测试覆盖默认 30s / 60s 定时器时长。
	secretClipTimer *time.Timer
	secretClipValue string
	secretClipTTL   time.Duration
	secretRevealTTL time.Duration
	// resolveUserHome 已被替换为 resolveUserInfo：查询远程指定用户的主目录与 UID/GID（测试可覆盖；为 nil 时走 resolveRemoteUserInfo）。
	resolveUserInfo func(ctx context.Context, client *sshconn.Client, files *sshconn.Files, user string) (remoteUserInfo, error)
}

// hostKeyPrompt 是等待用户回答的未知主机询问。
type hostKeyPrompt struct {
	info   sshconn.HostKeyInfo
	answer chan bool
}

// credential 是链路上某一台机器的密码和私钥口令，只在一次连接尝试中有效。
// 内容可能是用户刚输入的，也可能是保险库里保存的（stored 为 true）。
type credential struct {
	password, passphrase string
	// storedPassword、storedPassphrase 表示内容来自保险库，失败时要告诉用户“保存的密码已失效”。
	storedPassword, storedPassphrase bool
	// savePassword、savePassphrase 表示用户勾选了记住，连接成功后再存进保险库。
	// 不在输入时就存：输错的密码不该留下来。
	savePassword, savePassphrase bool
}

// authSheet 是向用户询问密码或私钥口令的面板。
//
// 经跳板机连接时，链路上每台机器的密码可能都不同，所以要记住是在为哪一跳询问（hop），
// 以及前面几跳已经输入过的内容（creds），重试时不必让用户再输一遍。
type authSheet struct {
	open *ui.Signal[bool]
	// target 是要连接的主机，host 是这次询问的对象（目标主机本身，或者途中的跳板机）。
	target hosts.Host
	host   hosts.Host
	// hop 是 host 在链路中的位置：跳板机按顺序为 0、1、…，目标主机等于跳板机数量。
	hop    int
	via    bool
	creds  map[int]credential
	secret *ui.Signal[string]
	// showSecret 控制当前是否明文显示输入的密码或口令。
	showSecret *ui.Signal[bool]
	// passphrase 为 true 时询问的是私钥口令，否则是登录密码。
	// 两者不能混用：把私钥口令当密码发给服务器会造成泄露。
	passphrase bool
	message    string
	// remember 对应“记住密码”勾选框，默认勾选。
	remember *ui.Signal[bool]
}

func (s *authSheet) init() {
	if s.open != nil {
		return
	}
	s.open = ui.NewSignal(false)
	s.secret = ui.NewSignal("")
	s.showSecret = ui.NewSignal(false)
	s.remember = ui.NewSignal(true)
}

func (s *authSheet) reset() {
	s.init()
	s.open.Set(false)
	s.target = hosts.Host{}
	s.host = hosts.Host{}
	s.hop = 0
	s.via = false
	s.creds = nil
	s.secret.Set("")
	s.showSecret.Set(false)
	s.passphrase = false
	s.message = ""
	s.remember.Set(true)
}

// challengeSheet 是服务器要求多步验证时的弹窗状态。
type challengeSheet struct {
	host        hosts.Host
	name        string
	instruction string
	questions   []sshconn.Question
	answers     []string
	showAnswers []bool
	answerSigs  []*ui.Signal[string]
	showSigs    []*ui.Signal[bool]
	answerChan  chan challengeResult
}

func (c *challengeSheet) ensureSignals() {
	if len(c.answerSigs) == len(c.questions) && len(c.showSigs) == len(c.questions) {
		return
	}
	c.answerSigs = make([]*ui.Signal[string], len(c.questions))
	c.showSigs = make([]*ui.Signal[bool], len(c.questions))
	for i := range c.questions {
		initVal := ""
		if i < len(c.answers) {
			initVal = c.answers[i]
		}
		showVal := false
		if i < len(c.showAnswers) {
			showVal = c.showAnswers[i]
		}
		c.answerSigs[i] = ui.NewSignal(initVal)
		c.showSigs[i] = ui.NewSignal(showVal)
	}
}

type challengeResult struct {
	answers []string
	err     error
}

// tab 是一个会话标签：一条 SSH 连接，加上其上的终端窗格和文件抽屉。
type tab struct {
	id     int
	host   hosts.Host
	client *sshconn.Client
	root   *pane
	focus  *pane
	stop   context.CancelFunc
	// splitting 表示有一个拆分请求正在打开新的 shell。
	splitting bool

	// latency 是最近一次保活的往返时间；stalled 表示服务器长时间没有响应。
	latency time.Duration
	stalled bool
	// local 为真表示运行在本机伪终端的本地 shell。
	local bool

	// restoreSlot 是恢复会话时这个标签在上次会话里的位置（从 1 开始），普通标签为 0。
	restoreSlot int

	filesOpen  *ui.Signal[bool]
	lastDrawer string

	reconnecting     bool
	reconnectAttempt int
	reconnectCancel  context.CancelFunc
	reconnectTimer   *time.Timer

	files          *sshconn.Files
	filesBusy      bool
	filesError     string
	filesFailedDir string
	// filesWaiting 是等文件通道打开后再执行的操作（例如通道还没打开时拖进来的文件）。
	filesWaiting    []func()
	scanningFolders int
	dir             string
	entries         []sshconn.Entry
	followed        string
	// listGen 用来丢弃过期的目录结果：用户连续切换目录时，只有最后一次请求生效。
	listGen         int
	loadingDir      string
	filesFilter     *ui.Signal[string]
	filesSortBy     *ui.Signal[int]
	filesSortDesc   *ui.Signal[bool]
	filesHideHidden *ui.Signal[bool]
	filesPinned     *ui.Signal[bool]

	transfers         []*fileTransfer
	remoteHome        string
	userInfos         map[string]remoteUserInfo
	floatingQueue     *ui.Signal[bool]
	transferHideTimer *time.Timer
	transferHideGen   int

	monitorOpen        *ui.Signal[bool]
	monitorPopoverOpen *ui.Signal[bool]
	monitorStop        chan struct{}
	stats              ServerStats

	// conn 是非 SSH（如 Telnet、串口）连接的底层资源，关闭标签时释放。
	conn io.Closer

	// 响应式 Signal（由 initSignals 初始化，ui 绑定只读这些 Signal）。
	hostSig             *ui.Signal[hosts.Host]
	rootSig             *ui.Signal[*pane]
	focusSig            *ui.Signal[*pane]
	splittingSig        *ui.Signal[bool]
	latencySig          *ui.Signal[time.Duration]
	stalledSig          *ui.Signal[bool]
	reconnectingSig     *ui.Signal[bool]
	reconnectAttemptSig *ui.Signal[int]
	filesBusySig        *ui.Signal[bool]
	filesErrorSig       *ui.Signal[string]
	filesFailedDirSig   *ui.Signal[string]
	scanningFoldersSig  *ui.Signal[int]
	dirSig              *ui.Signal[string]
	entriesSig          *ui.Signal[[]sshconn.Entry]
	transfersSig        *ui.Signal[[]*fileTransfer]
	transferRev         *ui.Signal[int]
	statsSig            *ui.Signal[ServerStats]
}

func (t *tab) initSignals() {
	if t == nil || t.hostSig != nil {
		return
	}
	t.filesOpen = ui.NewSignal(false)
	t.filesFilter = ui.NewSignal("")
	t.filesSortBy = ui.NewSignal(0)
	t.filesSortDesc = ui.NewSignal(false)
	t.filesHideHidden = ui.NewSignal(false)
	t.filesPinned = ui.NewSignal(false)
	t.floatingQueue = ui.NewSignal(false)
	t.monitorOpen = ui.NewSignal(false)
	t.monitorPopoverOpen = ui.NewSignal(false)

	t.hostSig = ui.NewSignalFunc(t.host, nil)
	t.rootSig = ui.NewSignalFunc[*pane](t.root, nil)
	t.focusSig = ui.NewSignalFunc(t.focus, func(a, b *pane) bool { return a == b })
	t.splittingSig = ui.NewSignal(t.splitting)
	t.latencySig = ui.NewSignal(t.latency)
	t.stalledSig = ui.NewSignal(t.stalled)
	t.reconnectingSig = ui.NewSignal(t.reconnecting)
	t.reconnectAttemptSig = ui.NewSignal(t.reconnectAttempt)
	t.filesBusySig = ui.NewSignal(t.filesBusy)
	t.filesErrorSig = ui.NewSignal(t.filesError)
	t.filesFailedDirSig = ui.NewSignal(t.filesFailedDir)
	t.scanningFoldersSig = ui.NewSignal(t.scanningFolders)
	t.dirSig = ui.NewSignal(t.dir)
	t.entriesSig = ui.NewSignalFunc(slices.Clone(t.entries), nil)
	t.transfersSig = ui.NewSignalFunc(slices.Clone(t.transfers), nil)
	t.transferRev = ui.NewSignal(0)
	t.statsSig = ui.NewSignalFunc(t.stats, nil)
}

func (t *tab) emitTree() {
	t.initSignals()
	t.rootSig.Set(t.root)
}

func (t *tab) setFocus(p *pane) {
	t.initSignals()
	t.focus = p
	t.focusSig.Set(p)
}

func (t *tab) setHost(h hosts.Host) {
	t.initSignals()
	t.host = h
	t.hostSig.Set(h)
}

func (t *tab) emitReconnect() {
	t.initSignals()
	t.reconnectingSig.Set(t.reconnecting)
	t.reconnectAttemptSig.Set(t.reconnectAttempt)
}

func (t *tab) emitFilesState() {
	t.initSignals()
	t.filesBusySig.Set(t.filesBusy)
	t.filesErrorSig.Set(t.filesError)
	t.filesFailedDirSig.Set(t.filesFailedDir)
	t.scanningFoldersSig.Set(t.scanningFolders)
	t.dirSig.Set(t.dir)
	t.entriesSig.Set(slices.Clone(t.entries))
}

func (t *tab) emitTransfers() {
	t.initSignals()
	t.transfersSig.Set(slices.Clone(t.transfers))
	t.transferRev.Update(func(n int) int { return n + 1 })
}

func (t *tab) emitStats() {
	t.initSignals()
	t.statsSig.Set(t.stats)
}

// pane 是窗格树的节点：叶子节点持有一个终端，内部节点持有两个子窗格。
type pane struct {
	id    int
	term  *terminal.Terminal
	ended bool
	// shell 是这个窗格的远程 shell（本地终端为 nil），用来在终端结束时判断是断线还是远端自己退出。
	shell *sshconn.Shell
	// conn 是窗格实际对接的字符流（可能是 *sshconn.Shell、*telnet.Conn 或 *serial.Port）。
	conn shellConn
	// zconn 位于 shell 和终端之间，处理 rz/sz；zmodem 是正在进行的 rz/sz 传输，界面显示进度。
	zconn  *zmodemConn
	zmodem *zmodemTransfer
	// log 记录这个窗格的远程输出。本地窗格没有字节流，文件保持关闭。
	log *sessionLog

	monitorPopoverOpen *ui.Signal[bool]

	searchOpen  *ui.Signal[bool]
	searchQuery *ui.Signal[string]
	// searchInput / termEl 持有已挂载元素引用，打开查找或关闭查找/取消重连时请求焦点并全选。
	searchInput  *ui.TextInputElement
	termEl       ui.Element
	searchStatus *ui.Signal[terminal.SearchStatus]
	// fileDrag 表示有文件从其他程序拖到这个窗格上方。
	fileDrag *ui.Signal[bool]

	endedSig      *ui.Signal[bool]
	termSig       *ui.Signal[*terminal.Terminal]
	zmodemSig     *ui.Signal[*zmodemTransfer]
	zmodemRev     *ui.Signal[int]
	promptUserSig *ui.Signal[string]
	promptDirSig  *ui.Signal[string]

	lastCols, lastRows int
	sizeChangedAt      time.Time

	promptUser    string
	promptDir     string
	lastTermDir   string
	lastTermTitle string
	prompt        *promptTracker

	first, second *pane
	vertical      bool
	percent       *ui.Signal[float32]
}

func (p *pane) initSignals() {
	if p == nil || p.endedSig != nil {
		return
	}
	p.monitorPopoverOpen = ui.NewSignal(false)
	p.searchOpen = ui.NewSignal(false)
	p.searchQuery = ui.NewSignal("")
	p.searchStatus = ui.NewSignal(terminal.SearchStatus{})
	p.fileDrag = ui.NewSignal(false)
	p.endedSig = ui.NewSignal(p.ended)
	p.termSig = ui.NewSignalFunc(p.term, func(a, b *terminal.Terminal) bool { return a == b })
	p.zmodemSig = ui.NewSignalFunc(p.zmodem, func(a, b *zmodemTransfer) bool { return a == b })
	p.zmodemRev = ui.NewSignal(0)
	p.promptUserSig = ui.NewSignal(p.promptUser)
	p.promptDirSig = ui.NewSignal(p.promptDir)
	p.percent = ui.NewSignal[float32](50)
}

func (p *pane) setTerm(term *terminal.Terminal) {
	p.initSignals()
	p.term = term
	p.termSig.Set(term)
}

func (p *pane) setEnded(v bool) {
	p.initSignals()
	p.ended = v
	p.endedSig.Set(v)
}

func (p *pane) setZmodem(tr *zmodemTransfer) {
	p.initSignals()
	p.zmodem = tr
	p.zmodemSig.Set(tr)
	p.zmodemRev.Update(func(n int) int { return n + 1 })
}

func (p *pane) setPrompt(user, dir string) {
	p.initSignals()
	p.promptUser = user
	p.promptDir = dir
	p.promptUserSig.Set(user)
	p.promptDirSig.Set(dir)
}

func newApp() *app {
	vctx, vcancel := context.WithCancel(context.Background())
	a := &app{
		vaultCtx:        vctx,
		vaultCancel:     vcancel,
		deviceSupported: true,
		health:          map[string]hostHealth{},
		healthSigs:      map[string]*ui.Signal[hostHealth]{},
		connecting:      map[string]context.CancelFunc{},
		connectingPhase: map[string]string{},
		connectingHost:  map[string]hosts.Host{},
		tunnels:         map[string]*liveTunnel{},
		forwardErr:      map[string]string{},
		updateURL:       defaultUpdateURL,

		vaultLocked:          ui.NewSignal(false),
		hostsSig:             ui.NewSignalFunc[[]hosts.Host](nil, nil),
		keysSig:              ui.NewSignalFunc[[]keys.Key](nil, nil),
		proxiesSig:           ui.NewSignalFunc[[]hosts.Proxy](nil, nil),
		snippetsSig:          ui.NewSignalFunc[[]snippet](nil, nil),
		forwardsSig:          ui.NewSignalFunc[[]hosts.Forward](nil, nil),
		settingsSig:          ui.NewSignalFunc(settings{}, nil),
		localSig:             ui.NewSignalFunc(deviceSettings{}, nil),
		customGroupsSig:      ui.NewSignalFunc[[]string](nil, slices.Equal),
		aiChatsSig:           ui.NewSignalFunc[[]aiChatRecord](nil, nil),
		knownHostsRev:        ui.NewSignal(0),
		appearanceSig:        ui.NewSignal(""),
		collapsedGroups:      ui.NewSet[string](),
		hostsError:           ui.NewSignal(""),
		activeTag:            ui.NewSignal(""),
		healthRev:            ui.NewSignal(0),
		editingRemotePath:    ui.NewSignal(false),
		remotePathDraft:      ui.NewSignal(""),
		editingLocalPath:     ui.NewSignal(false),
		localPathDraft:       ui.NewSignal(""),
		syncOverwriteAskSig:  ui.NewSignal(false),
		syncRev:              ui.NewSignal(0),
		askConflictsSig:      ui.NewSignal(false),
		sidebarOpen:          ui.NewSignal(true),
		sidebarWidth:         ui.NewSignal[float32](240),
		sidebarResizing:      ui.NewSignal(false),
		filesOpen:            ui.NewSignal(false),
		filesWidth:           ui.NewSignal[float32](560),
		filesSplit:           ui.NewSignal[float32](50),
		filesResizing:        ui.NewSignal(false),
		aiWidth:              ui.NewSignal[float32](460),
		aiResizing:           ui.NewSignal(false),
		lastDrawer:           ui.NewSignal(""),
		hostFilter:           ui.NewSignal(""),
		tabsSig:              ui.NewSignalFunc[[]*tab](nil, slices.Equal),
		activeSig:            ui.NewSignal(0),
		connectingKeys:       ui.NewSignalFunc[[]string](nil, slices.Equal),
		connectingPhaseRev:   ui.NewSignal(0),
		sidebarScroll:        ui.NewScrollState(),
		notice:               ui.NewSignal(""),
		promptsHead:          ui.NewSignalFunc[*hostKeyPrompt](nil, func(x, y *hostKeyPrompt) bool { return x == y }),
		filesPromptRev:       ui.NewSignal(0),
		fileDelete:           ui.NewSignalFunc[*fileDeleteState](nil, func(x, y *fileDeleteState) bool { return x == y }),
		deleting:             ui.NewSignalFunc[*hosts.Host](nil, func(x, y *hosts.Host) bool { return x == y }),
		forwardRev:           ui.NewSignal(0),
		dragReadyRev:         ui.NewSignal(0),
		aiActivityRev:        ui.NewSignal(0),
		askingLock:           ui.NewSignal(false),
		broadcastOn:          ui.NewSignal(false),
		broadcast:            ui.NewSet[int](),
		broadcastAsk:         ui.NewSignalFunc[*broadcastAsk](nil, func(x, y *broadcastAsk) bool { return x == y }),
		localDirSig:          ui.NewSignal(""),
		localEntriesSig:      ui.NewSignalFunc[[]localEntry](nil, nil),
		localErrSig:          ui.NewSignal(""),
		localFilter:          ui.NewSignal(""),
		localSortBy:          ui.NewSignal(0),
		localSortDesc:        ui.NewSignal(false),
		localHideHidden:      ui.NewSignal(false),
		localQuickRev:        ui.NewSignal(0),
		pendingUploadsHead:   ui.NewSignalFunc[*pendingUpload](nil, func(x, y *pendingUpload) bool { return x == y }),
		pendingDownloadsHead: ui.NewSignalFunc[*pendingDownload](nil, func(x, y *pendingDownload) bool { return x == y }),
		pendingFoldersHead:   ui.NewSignalFunc[*folderPlan](nil, func(x, y *folderPlan) bool { return x == y }),
		challengesHead:       ui.NewSignalFunc[*challengeSheet](nil, func(x, y *challengeSheet) bool { return x == y }),
	}
	a.allTagsMemo = ui.NewMemoFunc(func() []string {
		return computeAllTags(a.hostsSig.Get())
	}, slices.Equal)
	a.groupsMemo = ui.NewMemoFunc(func() []string {
		return computeGroups(a.hostsSig.Get(), a.customGroupsSig.Get())
	}, slices.Equal)
	a.filteredHostsMemo = ui.NewMemoFunc(func() map[string][]hosts.Host {
		return computeFilteredHosts(a.hostsSig.Get(), a.hostFilter.Get(), a.activeTag.Get())
	}, nil)
	a.knownHostsMemo = ui.NewMemoFunc(func() knownHostsResult {
		_ = a.knownHostsRev.Get()
		list, err := a.loadKnownHosts()
		return knownHostsResult{items: list, err: err}
	}, nil)
	a.aiProfilesMemo = ui.NewMemoFunc(func() []aiProfile {
		return computeConfiguredAIProfiles(a.settingsSig.Get())
	}, nil)
	a.activeTabMemo = ui.NewMemoFunc(func() *tab {
		tabs := a.tabsSig.Get()
		idx := a.activeSig.Get()
		if idx < 0 || idx >= len(tabs) {
			return nil
		}
		return tabs[idx]
	}, func(x, y *tab) bool { return x == y })
	a.initPanels()
	return a
}

func (a *app) initPanels() {
	a.auth.init()
	a.setup.init()
	a.unlock.init()
	a.groupSheet.init()
	a.fileOp.init()
	a.editor.init()
	a.form.init()
	a.keyPanel.init()
	a.proxyPanel.init()
	a.snippetPanel.init()
	a.forwardPanel.init()
	a.settingsPanel.init()
	a.restore.init()
	a.pal.init()
	a.update.init()
	a.ai.init()
	a.aiInline.init()
}

func (a *app) now() time.Time {
	if a.uiCtx != nil {
		return a.uiCtx.Now()
	}
	return time.Now()
}

func (a *app) currentTab() *tab {
	return a.activeTabMemo.Get()
}

func (a *app) emitVaultData() {
	a.vaultLocked.Set(a.vault != nil && a.vault.State() == vault.Locked)
	a.hostsSig.Set(slices.Clone(a.hosts))
	a.keysSig.Set(slices.Clone(a.keys))
	a.proxiesSig.Set(slices.Clone(a.proxies))
	a.snippetsSig.Set(slices.Clone(a.snippets))
	a.forwardsSig.Set(slices.Clone(a.forwards))
	a.settingsSig.Set(a.settings)
	a.customGroupsSig.Set(slices.Clone(a.customGroups))
	a.aiChatsSig.Set(slices.Clone(a.aiChats))
	a.appearanceSig.Set(a.settings.Appearance)
	a.knownHostsRev.Update(func(n int) int { return n + 1 })
}

func (a *app) emitLocalData() {
	a.localSig.Set(a.local)
	a.collapsedGroups.Replace(a.local.CollapsedGroups...)
}

func (a *app) emitCustomGroups() {
	a.customGroupsSig.Set(slices.Clone(a.customGroups))
}

func (a *app) emitAIChats() {
	a.aiChatsSig.Set(slices.Clone(a.aiChats))
}

func (a *app) emitKnownHosts() {
	a.knownHostsRev.Update(func(n int) int { return n + 1 })
}

func (a *app) emitTabs() {
	a.tabsSig.Set(slices.Clone(a.tabs))
	a.activeSig.Set(a.active)
	a.syncTabDrawers()
	a.syncBroadcastSource()
}

func (a *app) setTabs(tabs []*tab, active int) {
	a.tabs = tabs
	if len(a.tabs) == 0 {
		a.active = 0
	} else {
		a.active = min(max(active, 0), len(a.tabs)-1)
	}
	a.emitTabs()
}

func (a *app) setActiveTab(idx int) {
	if len(a.tabs) == 0 {
		a.active = 0
	} else {
		a.active = min(max(idx, 0), len(a.tabs)-1)
	}
	a.activeSig.Set(a.active)
	a.syncTabDrawers()
	a.syncBroadcastSource()
}

func (a *app) emitPrompts() {
	var head *hostKeyPrompt
	if len(a.prompts) > 0 {
		head = a.prompts[0]
	}
	a.promptsHead.Set(head)
}

func (a *app) emitChallenges() {
	var head *challengeSheet
	if len(a.challenges) > 0 {
		head = a.challenges[0]
		head.ensureSignals()
	}
	a.challengesHead.Set(head)
}

func (a *app) emitPendingUploads() {
	var head *pendingUpload
	if len(a.pendingUploads) > 0 {
		head = a.pendingUploads[0]
	}
	a.pendingUploadsHead.Set(head)
}

func (a *app) emitPendingDownloads() {
	var head *pendingDownload
	if len(a.pendingDownloads) > 0 {
		head = a.pendingDownloads[0]
	}
	a.pendingDownloadsHead.Set(head)
}

func (a *app) emitPendingFolders() {
	var head *folderPlan
	if len(a.pendingFolders) > 0 {
		head = a.pendingFolders[0]
	}
	a.pendingFoldersHead.Set(head)
}

func (a *app) emitConnecting() {
	keys := slices.Sorted(maps.Keys(a.connecting))
	a.connectingKeys.Set(keys)
	a.connectingPhaseRev.Update(func(n int) int { return n + 1 })
}

func (a *app) emitSync() {
	a.syncOverwriteAskSig.Set(a.syncOverwriteAsk)
	a.askConflictsSig.Set(a.askConflicts)
	a.syncRev.Update(func(n int) int { return n + 1 })
}

func (a *app) emitForward() {
	a.forwardRev.Update(func(n int) int { return n + 1 })
}

func (a *app) emitDragReady() {
	a.dragReadyRev.Update(func(n int) int { return n + 1 })
}

func (a *app) emitAIActivity() {
	a.aiActivityRev.Update(func(n int) int { return n + 1 })
}

func (a *app) emitLocalFiles() {
	a.localDirSig.Set(a.localDir)
	a.localEntriesSig.Set(slices.Clone(a.localEntries))
	a.localErrSig.Set(a.localErr)
}

func (a *app) healthSig(id string) *ui.Signal[hostHealth] {
	if sig, ok := a.healthSigs[id]; ok {
		return sig
	}
	sig := ui.NewSignal(a.health[id])
	a.healthSigs[id] = sig
	return sig
}

func (a *app) setHostHealth(id string, h hostHealth) {
	if a.health == nil {
		a.health = map[string]hostHealth{}
	}
	a.health[id] = h
	a.healthSig(id).Set(h)
	a.healthRev.Update(func(n int) int { return n + 1 })
}

func (a *app) clearHealth() {
	a.health = map[string]hostHealth{}
	for _, sig := range a.healthSigs {
		sig.Set(hostHealth{})
	}
	a.healthRev.Update(func(n int) int { return n + 1 })
}

func (a *app) vaultContext() context.Context {
	if a.vaultCtx == nil {
		a.vaultCtx, a.vaultCancel = context.WithCancel(context.Background())
	}
	return a.vaultCtx
}

func (a *app) resetVaultContext() {
	if a.vaultCancel != nil {
		a.vaultCancel()
	}
	a.vaultCtx, a.vaultCancel = context.WithCancel(context.Background())
}

// checkAutoLock 在用户闲置超过设定时间后锁定保险库。由 startAutoLock 定时调用。
func (a *app) checkAutoLock() {
	if a.local.AutoLockMinutes <= 0 || a.idleTime == nil || a.vault == nil || a.vault.State() != vault.Unlocked {
		return
	}
	if a.idleTime() >= time.Duration(a.local.AutoLockMinutes)*time.Minute {
		a.lockVault()
	}
}

func (a *app) askLockVault() {
	if a.vault == nil || a.vault.State() != vault.Unlocked {
		return
	}
	if len(a.tabs) > 0 {
		a.askingLock.Set(true)
		return
	}
	a.lockVault()
}

// lockVault 关闭全部会话并锁定保险库。内存里不留下任何秘密和主机信息：
// 包括还没提交的密码询问（a.auth 里可能有用户刚输入的密码）、表单、待确认的操作。
func (a *app) lockVault() {
	a.resetVaultContext()
	if a.uiCtx != nil {
		a.uiCtx.CloseToast(hostOrderToast)
	}
	a.vaultUnlocked.Store(false)
	remembered := a.isRememberedOnDevice()
	a.syncPassCached = false
	a.syncPassValue = ""
	a.syncPassDev = nil
	a.stopSyncLoop()
	a.stopSyncDir()
	a.syncErr = ""
	a.syncDifferentVault = false
	a.syncOverwriteAsk = false
	a.askConflicts = false
	a.ignoredConflicts = nil
	a.stopAllAISessions()
	a.stopAIMCPServer()
	if a.aiFetchTimer != nil {
		a.aiFetchTimer.Stop()
		a.aiFetchTimer = nil
	}
	if a.update.installCancel != nil {
		a.update.installCancel()
		a.update.installCancel = nil
	}
	a.update.resetSheet()
	a.filesOpen.Set(false)
	a.filesActiveTabID = 0
	a.lastDrawer.Set("")
	a.lastCopiedText = ""
	a.lastCopiedAt = time.Time{}
	a.lastCopiedTabID = 0
	a.lastCopiedPaneID = 0
	a.clearSecretClipboardNow()
	if a.probeCancel != nil {
		a.probeCancel()
		a.probeCancel = nil
	}
	a.closeAll()
	if a.vault != nil {
		a.vault.Lock()
	}
	if a.aiVault != nil {
		a.aiVault.Lock()
		a.aiVault = nil
	}
	a.hosts = nil
	a.keys = nil
	a.knownHosts = nil
	a.stopAllTunnels()
	a.proxies = nil
	a.snippets = nil
	a.forwards = nil
	a.aiChats = nil
	a.proxyPanel.reset()
	a.snippetPanel.reset()
	a.forwardPanel.reset()
	a.forwardErr = map[string]string{}
	a.emitForward()
	a.settings = settings{}
	a.hostsError.Set("")
	a.notice.Set("")
	a.hostFilter.Set("")
	a.activeTag.Set("")
	a.clearHealth()
	a.editingRemotePath.Set(false)
	a.remotePathDraft.Set("")
	a.editingLocalPath.Set(false)
	a.localPathDraft.Set("")
	a.openFilesOnHostID = ""
	a.auth.reset()
	if a.form.testCancel != nil {
		a.form.testCancel()
	}
	a.form.reset()
	a.deleting.Set(nil)
	a.prompts = nil
	a.emitPrompts()
	// 验证码对话框里可能有用户输了一半的答案；逐个取消，让等待的连接 goroutine 立即结束。
	for _, ch := range a.challenges {
		ch.answerChan <- challengeResult{err: errChallengeCancelled} // channel 有 1 个缓冲，每个询问只发送一次
	}
	a.challenges = nil
	a.emitChallenges()
	a.keyPanel.reset()
	a.setup.reset()
	a.clearBackupState()
	a.settingsPanel.reset()
	a.restore.reset()
	a.pal.reset()
	a.groupSheet.reset()
	a.customGroups = nil
	a.connecting = map[string]context.CancelFunc{}
	a.connectingPhase = map[string]string{}
	a.connectingHost = map[string]hosts.Host{}
	a.emitConnecting()
	a.clickOpenedHostID = ""
	a.clickOpenedAt = time.Time{}
	a.skipNextClickHostID = ""
	a.skipNextClickAt = time.Time{}
	a.lastScrolledTabID = 0
	a.clearBroadcast()
	a.unlock.reset(remembered)
	a.askingLock.Set(false)
	a.editor.reset()
	a.fileOp.reset()
	a.fileDelete.Set(nil)
	a.pendingUploads = nil
	a.emitPendingUploads()
	a.pendingDownloads = nil
	a.emitPendingDownloads()
	a.pendingFolders = nil
	a.emitPendingFolders()
	a.localDir = ""
	a.localEntries = nil
	a.localErr = ""
	a.emitLocalFiles()
	a.localFilter.Set("")
	a.sidebarResizing.Set(false)
	a.filesResizing.Set(false)
	a.aiResizing.Set(false)
	a.emitSync()
	a.emitVaultData()
	a.pendingToasts = nil
	a.toast(ui.Toast{Title: locales.AppVaultLocked()})
}

func (a *app) startAutoLock() {
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			if a.autoLockMinutes.Load() <= 0 || !a.vaultUnlocked.Load() {
				continue
			}
			if a.post != nil {
				a.post(func() {
					a.checkAutoLock()
				})
			}
		}
	}()
}

func (a *app) current() *tab {
	if a.active < 0 || a.active >= len(a.tabs) {
		return nil
	}
	return a.tabs[a.active]
}

func (a *app) isDark(systemDark bool) bool {
	switch a.settings.Appearance {
	case appearanceLight:
		return false
	case appearanceDark:
		return true
	}
	return systemDark
}

// isSavedHost 判断主机是否已保存在保险库中。临时快速连接的主机不在保险库里。
func (a *app) isSavedHost(id string) bool {
	_, ok := a.hostByID(id)
	return ok
}

func (a *app) hasTabForHost(hostID string) bool {
	return slices.ContainsFunc(a.tabs, func(t *tab) bool { return t.host.ID == hostID })
}

func (a *app) isHostConnecting(hostID string) bool {
	for id, ch := range a.connectingHost {
		if ch.ID == hostID {
			if _, ok := a.connecting[id]; ok {
				return true
			}
		}
	}
	_, ok := a.connecting[hostID]
	return ok
}

func (a *app) beginConnect(h hosts.Host, ctx context.Context, cancel context.CancelFunc, phase string) string {
	connKey := h.ID
	if _, exists := a.connecting[connKey]; exists || connKey == "" {
		a.nextConnSeq++
		connKey = fmt.Sprintf("%s#%d", h.ID, a.nextConnSeq)
	}
	if a.connecting == nil {
		a.connecting = make(map[string]context.CancelFunc)
	}
	if a.connectingPhase == nil {
		a.connectingPhase = make(map[string]string)
	}
	if a.connectingHost == nil {
		a.connectingHost = make(map[string]hosts.Host)
	}
	a.connecting[connKey] = cancel
	a.connectingHost[connKey] = h
	a.connectingPhase[connKey] = phase
	a.emitConnecting()
	return connKey
}

func (a *app) endConnect(connKey string) {
	delete(a.connecting, connKey)
	delete(a.connectingPhase, connKey)
	delete(a.connectingHost, connKey)
	a.emitConnecting()
}

// open 打开主机：已有会话时切换过去，否则新建连接。
func (a *app) open(h hosts.Host) {
	// 先保留当前同名会话，也允许返回串口、Telnet 和重连中的标签。
	t := a.current()
	if t == nil || t.host.ID != h.ID {
		t = nil
		for _, candidate := range a.tabs {
			if candidate.host.ID == h.ID {
				t = candidate
				break
			}
		}
	}
	if t != nil {
		a.activateTab(t)
		if a.isSavedHost(h.ID) {
			a.recordRecentHost(h.ID)
		}
		return
	}
	a.connect(h, nil)
}

// activateTab 在点击标签、从主机返回或搜索定位时统一恢复焦点，不重建终端。
func (a *app) activateTab(t *tab) {
	if idx := slices.Index(a.tabs, t); idx >= 0 {
		if a.active != idx {
			a.setActiveTab(idx)
		}
		if t.focus != nil {
			t.focus.termEl.Focus()
		}
		a.saveSessionLayout()
	}
}

// clickHost 处理侧栏主机行的单击：未打开时发起连接，已打开时切换到对应标签；
// 并配合 doubleClickHost，避免首次双击的第一下与第二下重复打开两个标签。
func (a *app) clickHost(h hosts.Host) {
	now := a.now()
	if a.skipNextClickHostID == h.ID && now.Sub(a.skipNextClickAt) < 500*time.Millisecond {
		a.skipNextClickHostID = ""
		return
	}
	a.skipNextClickHostID = ""
	hadTabOrConnecting := a.hasTabForHost(h.ID) || a.isHostConnecting(h.ID)
	a.open(h)
	if !hadTabOrConnecting && a.isHostConnecting(h.ID) {
		a.clickOpenedHostID = h.ID
		a.clickOpenedAt = now
	} else {
		a.clickOpenedHostID = ""
	}
}

// doubleClickHost 处理侧栏主机行的双击：若主机已打开（或正在后续连接），每次双击都新建一个标签。
func (a *app) doubleClickHost(h hosts.Host) {
	now := a.now()
	a.skipNextClickHostID = h.ID
	a.skipNextClickAt = now
	if a.clickOpenedHostID == h.ID && now.Sub(a.clickOpenedAt) < 600*time.Millisecond {
		// 首次双击的第一下点击刚刚发起了首个连接，第二下不重复打开第二个标签。
		a.clickOpenedHostID = ""
		return
	}
	a.clickOpenedHostID = ""
	a.connect(h, nil)
}

// connect 在后台建立连接，有跳板机时逐跳连接。creds 是用户刚输入的密码或口令，
// 按链路位置（见 authSheet.hop）索引，只用于这一次连接尝试；没输入的部分用保险库里保存的。
func (a *app) connect(h hosts.Host, creds map[int]credential) {
	a.connectWithLayout(h, creds, nil, 0)
}

// connectWithLayout 在后台建立连接，并按 layout 恢复窗格结构（为 nil 时打开单个窗格）。
// slot 是恢复会话时这个标签在上次会话里的位置（从 1 开始），普通连接为 0。
func (a *app) connectWithLayout(h hosts.Host, creds map[int]credential, layout *savedPane, slot int) {
	if !a.hasTabForHost(h.ID) && a.isHostConnecting(h.ID) {
		return
	}
	switch h.EffectiveProtocol() {
	case hosts.ProtocolTelnet:
		a.connectTelnet(h)
		return
	case hosts.ProtocolSerial:
		a.connectSerial(h)
		return
	}

	a.notice.Set("")
	ctx, cancel := context.WithCancel(context.Background())
	cfg, route, used, chain, err := a.prepareDialConfig(ctx, h, creds)
	if err != nil {
		cancel()
		a.notice.Set(err.Error())
		return
	}
	connKey := a.beginConnect(h, ctx, cancel, "正在建立连接与验证身份…")

	leafCount := 1
	if layout != nil {
		leafCount = layout.leaves()
	}
	if leafCount < 1 {
		leafCount = 1
	}

	shellTimeout := a.shellTimeout()

	// cancel 只能在回到主线程之后调用：connectFailed 靠 ctx 区分“用户主动取消”和
	// 真正的连接失败，提前调用会把失败误判成取消，错误提示就丢了。
	go func() {
		client, err := sshconn.Dial(ctx, cfg)
		var shells []*sshconn.Shell
		if err == nil {
			a.post(func() {
				if !a.vaultOpen() || a.connectingPhase == nil {
					return
				}
				if _, ok := a.connecting[connKey]; ok {
					a.connectingPhase[connKey] = "正在打开远程终端…"
					a.emitConnecting()
				}
			})
			shells = make([]*sshconn.Shell, leafCount)
			for i := 0; i < leafCount; i++ {
				shellCtx, cancelShell := context.WithTimeout(ctx, shellTimeout)
				shells[i], err = client.OpenShellContext(shellCtx, 80, 24)
				cancelShell()
				if err != nil {
					for j := 0; j < i; j++ {
						shells[j].Close()
					}
					client.Close()
					shells = nil
					break
				}
			}
		}
		a.post(func() {
			defer cancel()
			a.endConnect(connKey)
			if err != nil {
				a.connectFailed(ctx, h, route, used, err)
				return
			}
			if ctx.Err() != nil {
				// 用户在连接刚好完成时取消了，不再打开会话。
				go func() {
					for _, s := range shells {
						s.Close()
					}
					client.Close()
				}()
				return
			}
			a.rememberCredentials(chain, used)
			if !a.local.DisableDistroProbe && h.Distro == "" {
				a.probeDistroAsync(h, client)
			}
			if layout != nil {
				a.addTabWithLayout(h, client, shells, layout, slot)
			} else {
				a.addTab(h, client, shells[0])
			}
		})
	}()
}

// probeDistroAsync 在后台探测目标主机的系统/发行版，并在识别到之后静默更新保险库记录与标签。
func (a *app) probeDistroAsync(h hosts.Host, client *sshconn.Client) {
	if client == nil || h.ID == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		res, err := client.ExecContext(ctx, "cat /etc/os-release 2>/dev/null; echo '---SERV-OS---'; uname -s 2>/dev/null", 16<<10)
		if err != nil || len(res.Stdout) == 0 {
			return
		}
		raw := res.Stdout
		osRelease, unameStr, _ := strings.Cut(raw, "---SERV-OS---")
		distro := hosts.DetectDistro(strings.TrimSpace(osRelease), strings.TrimSpace(unameStr))
		if distro == "" {
			return
		}
		a.post(func() {
			cur, ok := a.hostByID(h.ID)
			if !ok || cur.Distro != "" {
				return
			}
			cur.Distro = distro
			_ = a.apply(hostChange(cur))
			for _, tb := range a.tabs {
				if tb.host.ID == cur.ID {
					upd := tb.host
					upd.Distro = distro
					tb.setHost(upd)
				}
			}
		})
	}()
}

// prepareDialConfig 准备连接一台主机所需的全部跳板机和认证配置。必须在主线程调用。
func (a *app) prepareDialConfig(ctx context.Context, h hosts.Host, creds map[int]credential) (sshconn.Config, []hosts.Host, map[int]credential, []hosts.Host, error) {
	return a.prepareDialConfigForHost(ctx, h, creds, true)
}

func (a *app) prepareDialConfigForHost(ctx context.Context, h hosts.Host, creds map[int]credential, refreshSaved bool) (sshconn.Config, []hosts.Host, map[int]credential, []hosts.Host, error) {
	// 调用方手里的可能是旧副本（例如标签里的主机，之后又保存了密码），以保险库里的为准；
	// 表单“测试连接”则直接使用表单当前未保存的候选配置。
	if refreshSaved {
		if fresh, ok := a.hostByID(h.ID); ok {
			h = fresh
		}
	}
	route, err := hosts.ResolveRoute(h, a.hosts, a.localUser)
	if err != nil {
		return sshconn.Config{}, nil, nil, nil, fmt.Errorf("%s%w", locales.ConnectFailed(h.Name), err)
	}
	// 代理只用于第一跳。目标主机没设代理时，沿用第一台跳板机自己的代理设置：
	// 那台跳板机单独连接时要走这个代理，经由它连接时自然也要。
	proxyOwner := h
	if !hasProxy(h) && len(route) > 0 {
		proxyOwner = route[0]
	}
	proxy, err := a.dialProxy(proxyOwner)
	if err != nil {
		return sshconn.Config{}, nil, nil, nil, fmt.Errorf("%s%w", locales.ConnectFailed(h.Name), err)
	}

	// 所有跳共用一个主机密钥策略：每台机器都要核对指纹，信任记录也存在同一处。
	policy := &sshconn.HostKeyPolicy{
		ReadOnlyFiles: a.knownHosts,
		Trusted:       vaultTrust{Vault: a.vault},
		Confirm:       func(info sshconn.HostKeyInfo) bool { return a.confirmHostKey(ctx, info) },
	}
	chain := append(slices.Clone(route), h) // 链路上的全部机器，最后一台是目标
	used := make(map[int]credential, len(chain))
	configs := make([]sshconn.Config, len(chain))
	for i, hh := range chain {
		key, hasKey := a.keyByID(hh.KeyID)
		if hh.Auth == hosts.AuthKey && !hasKey {
			return sshconn.Config{}, nil, nil, nil, errors.New(locales.AppSelectedKeyDeleted(hh.Name))
		}
		c := creds[i]
		fillSaved(hh, key, hasKey, &c)
		used[i] = c
		configs[i] = hopConfig(hh, key, hasKey, c, a.localUser, policy)
		if i < len(route) {
			configs[i].ForwardAgent = false
		}
		who := hh
		configs[i].Challenge = func(name, instruction string, questions []sshconn.Question) ([]string, error) {
			return a.askChallenge(ctx, who, name, instruction, questions)
		}
	}
	cfg := configs[len(route)]
	cfg.Jumps = configs[:len(route)]
	cfg.Proxy = proxy
	return cfg, route, used, chain, nil
}

// hasProxy 报告主机是否设置了代理（引用的代理配置或旧版直接填写的地址）。
func hasProxy(h hosts.Host) bool { return h.ProxyID != "" || h.Proxy != "" }

// dialProxy 把主机的代理设置转成连接用的配置。没有代理时返回 nil。
// 引用的代理已被删除时报错，而不是悄悄直连：用户可能就是靠代理才能出网。
func (a *app) dialProxy(h hosts.Host) (*sshconn.Proxy, error) {
	if h.ProxyID != "" {
		p, ok := a.proxyByID(h.ProxyID)
		if !ok {
			return nil, errors.New(locales.AppSelectedProxyDeleted(h.Name))
		}
		kind := p.Kind
		if kind == "" {
			kind = hosts.ProxySOCKS5
		}
		return &sshconn.Proxy{Kind: kind, Addr: net.JoinHostPort(p.Address, strconv.Itoa(p.Port)),
			User: p.User, Password: p.Password}, nil
	}
	proxy, err := sshconn.ParseProxy(h.Proxy)
	if err != nil {
		return nil, fmt.Errorf("%s%w", locales.AppProxyInvalid(), err)
	}
	return proxy, nil
}

// hopConfig 生成连接链路上一台机器的配置。认证方式决定尝试哪些登录方法。
func hopConfig(h hosts.Host, key keys.Key, hasKey bool, c credential, localUser string, policy *sshconn.HostKeyPolicy) sshconn.Config {
	user := h.User
	if user == "" {
		user = localUser
	}
	cfg := sshconn.Config{Host: h.Address, Port: h.Port, User: user, UseAgent: true,
		ForwardAgent: h.ForwardAgent,
		HostKeys:     policy, Password: c.password, KeyPassphrase: c.passphrase}
	if hasKey && h.Auth != hosts.AuthPassword {
		cfg.KeyPEM = []byte(key.PrivateKey)
	}
	switch h.Auth {
	case hosts.AuthPassword:
		cfg.UseAgent, cfg.KeyPassphrase = false, ""
	case hosts.AuthKey:
		cfg.UseAgent, cfg.Password = false, ""
	}
	return cfg
}

// fillSaved 用保险库里保存的内容补上用户这次没输入的密码和口令。
func fillSaved(h hosts.Host, key keys.Key, hasKey bool, c *credential) {
	if c.password == "" && h.Auth != hosts.AuthKey && h.Password != "" {
		c.password, c.storedPassword = h.Password, true
	}
	if c.passphrase == "" && hasKey && h.Auth != hosts.AuthPassword && key.Passphrase != "" {
		c.passphrase, c.storedPassphrase = key.Passphrase, true
	}
}

// rememberCredentials 在连接成功后处理“记住密码”：勾选了的存进保险库（密码存在主机上，
// 口令存在私钥上）；这次手动输入却没勾选的，清掉保险库里的旧内容，取消勾选就是不想让它记住。
// 临时写在跳板机列表里的地址（不是保存的主机）没有地方存，跳过。
func (a *app) rememberCredentials(chain []hosts.Host, used map[int]credential) {
	var changes []vault.Change
	for i, hh := range chain {
		c := used[i]
		saved, isSaved := a.hostByID(hh.ID)
		if !isSaved {
			continue
		}
		if c.password != "" && !c.storedPassword {
			if next := choose(c.savePassword, c.password); next != saved.Password {
				saved.Password = next
				changes = append(changes, hostChange(saved))
			}
		}
		if key, ok := a.keyByID(saved.KeyID); ok && c.passphrase != "" && !c.storedPassphrase {
			if next := choose(c.savePassphrase, c.passphrase); next != key.Passphrase {
				key.Passphrase = next
				changes = append(changes, keyChange(key))
			}
		}
	}
	if len(changes) == 0 || a.vault.State() == vault.Unprotected {
		return // 保存秘密前一定已经设置了主密码（见 submitSecret），这里只是兜底，不把秘密写进未加密的保险库
	}
	if err := a.apply(changes...); err != nil {
		a.toast(ui.Toast{Title: locales.AppSavePasswordFailed(), Description: err.Error(), Type: "error"})
	}
}

func choose(keep bool, value string) string {
	if keep {
		return value
	}
	return ""
}

func (a *app) cancelConnect(id string) {
	hostID := id
	if ch, ok := a.connectingHost[id]; ok && ch.ID != "" {
		hostID = ch.ID
	}
	if a.openFilesOnHostID == hostID {
		a.openFilesOnHostID = ""
	}
	if cancel, ok := a.connecting[id]; ok {
		cancel()
	}
}

func (a *app) connectFailed(ctx context.Context, h hosts.Host, route []hosts.Host, creds map[int]credential, err error) {
	if ctx.Err() != nil {
		return // 用户主动取消，无需提示
	}
	// 先弄清楚是哪一台机器出的错：跳板机的错误包在 HopError 里，其余都属于目标主机。
	hop, who := len(route), h
	var hopErr *sshconn.HopError
	if errors.As(err, &hopErr) && hopErr.Hop < len(route) {
		hop, who = hopErr.Hop, route[hopErr.Hop]
	}
	c := creds[hop]
	var changed *sshconn.HostKeyChangedError
	switch {
	case errors.As(err, &changed):
		// 最需要讲清楚的安全事件：说明风险，并给出确实需要时的处理办法。
		a.notice.Set(locales.AppHostKeyMismatch(who.Name, changed.Host))
	case errors.Is(err, sshconn.ErrHostKeyRejected):
		a.notice.Set(locales.AppHostKeyNotTrusted(who.Name))
	case errors.Is(err, sshconn.ErrKeyEncrypted):
		a.askSecret(h, who, hop, creds, true, locales.AppKeyEncryptedContinue())
		return
	case errors.Is(err, sshconn.ErrBadPassphrase):
		message := locales.AppPassphraseWrong()
		if c.storedPassphrase {
			message = locales.AppSavedPassphraseWrong()
		}
		a.askSecret(h, who, hop, creds, true, message)
		return
	case errors.Is(err, errChallengeCancelled):
		a.notice.Set(locales.AppChallengeIncomplete(who.Name))
	case errors.Is(err, sshconn.ErrNoAuthMethod):
		a.askSecret(h, who, hop, creds, false, "")
		return
	case errors.Is(err, sshconn.ErrAgentUnavailable):
		a.notice.Set(fmt.Sprintf("没有连接 %s：这台主机开启了转发 ssh-agent，但本机没有可用的 ssh-agent。先启动 ssh-agent，或编辑这台主机关掉转发。", who.Name))
	case errors.Is(err, sshconn.ErrAgentForwardDenied):
		a.notice.Set(fmt.Sprintf("%s 拒绝转发 ssh-agent。请在主机设置里关掉“转发 ssh-agent”，或换一台允许转发的服务器。", who.Name))
	case errors.Is(err, sshconn.ErrAuthFailed):
		// 这次带了密码还失败，说明是密码本身不对；否则只是还没输入过。
		message := ""
		switch {
		case c.storedPassword:
			message = locales.AppSavedPasswordWrong()
		case c.password != "":
			message = locales.AppPasswordWrong()
		}
		a.askSecret(h, who, hop, creds, false, message)
		return
	default:
		a.notice.Set(friendlySSHConnectError(who.Name, err))
	}
	if a.openFilesOnHostID == h.ID {
		a.openFilesOnHostID = ""
	}
}

// askSecret 为链路上的一台机器询问密码或口令。之前几跳的内容原样带着；
// 这一跳要问的那一项（已经证明不对或者缺失）丢掉，另一项保留。
func (a *app) askSecret(target, who hosts.Host, hop int, creds map[int]credential, passphrase bool, message string) {
	kept := maps.Clone(creds)
	c := kept[hop]
	if passphrase {
		c.passphrase, c.storedPassphrase = "", false
	} else {
		c.password, c.storedPassword = "", false
	}
	kept[hop] = c
	a.auth.reset()
	a.auth.target = target
	a.auth.host = who
	a.auth.hop = hop
	a.auth.via = who.ID != target.ID
	a.auth.creds = kept
	a.auth.passphrase = passphrase
	a.auth.message = message
	a.auth.remember.Set(true)
	a.auth.open.Set(true)
}

// submitSecret 用输入的密码或口令重新连接，然后立刻清空面板。勾选了“记住”而保险库还没有
// 主密码时，先设置主密码：秘密不能写进未加密的保险库。
func (a *app) submitSecret() {
	remember := a.auth.remember.Peek()
	if _, saved := a.hostByID(a.auth.host.ID); remember && saved && a.vault.State() == vault.Unprotected {
		a.requireProtection(a.submitSecret)
		return
	}
	creds := maps.Clone(a.auth.creds)
	if creds == nil {
		creds = map[int]credential{}
	}
	secret := a.auth.secret.Peek()
	c := creds[a.auth.hop]
	if a.auth.passphrase {
		c.passphrase, c.savePassphrase = secret, remember
	} else {
		c.password, c.savePassword = secret, remember
	}
	creds[a.auth.hop] = c
	target := a.auth.target
	a.auth.reset()
	a.connect(target, creds)
}

func (a *app) addTab(h hosts.Host, client *sshconn.Client, shell *sshconn.Shell) {
	a.nextID++
	ctx, stop := context.WithCancel(context.Background())
	t := &tab{id: a.nextID, host: h, client: client, stop: stop}
	t.initSignals()
	leaf, err := a.newPane(t, shell)
	if err != nil {
		stop()
		go func() {
			shell.Close()
			client.Close()
		}()
		a.notice.Set(locales.AppTerminalStartFailed(friendlyTerminalError(err)))
		return
	}
	t.root = leaf
	t.setFocus(leaf)
	t.emitTree()
	a.setTabs(append(slices.Clone(a.tabs), t), len(a.tabs))
	if _, ok := a.hostByID(h.ID); ok {
		a.recordRecentHost(h.ID)
	}
	go a.watchLatency(ctx, t, t.client, a.pingInterval)
	if a.openFilesOnHostID != "" && a.openFilesOnHostID == h.ID {
		a.openFilesOnHostID = ""
		t.lastDrawer = "files"
		a.lastDrawer.Set("files")
		a.setFilesOpen(t, true)
	}
	if t.filesOpen.Peek() {
		a.ensureFiles(t)
	}
	a.syncTabDrawers()
	a.saveSessionLayout()
	a.syncHostForwards(h.ID)
	if a.shouldAutoMonitor(h.ID) {
		t.monitorOpen.Set(true)
		a.startTabMonitor(t)
	}
}

func (a *app) addTabWithConn(h hosts.Host, conn shellConn, closer io.Closer) {
	a.nextID++
	_, stop := context.WithCancel(context.Background())
	t := &tab{id: a.nextID, host: h, conn: closer, stop: stop}
	t.initSignals()
	leaf, err := a.newPaneWithConn(t, nil, conn)
	if err != nil {
		stop()
		if closer != nil {
			_ = closer.Close()
		}
		a.notice.Set(locales.AppTerminalStartFailed(friendlyTerminalError(err)))
		return
	}
	t.root = leaf
	t.setFocus(leaf)
	t.emitTree()
	a.setTabs(append(slices.Clone(a.tabs), t), len(a.tabs))
	if _, ok := a.hostByID(h.ID); ok {
		a.recordRecentHost(h.ID)
	}
	a.saveSessionLayout()
}

func (a *app) connectTelnet(h hosts.Host) {
	if !a.hasTabForHost(h.ID) && a.isHostConnecting(h.ID) {
		return
	}
	a.notice.Set("")
	ctx, cancel := context.WithCancel(context.Background())
	connKey := a.beginConnect(h, ctx, cancel, "正在连接 Telnet…")

	port := h.Port
	if port <= 0 {
		port = 23
	}
	addr := net.JoinHostPort(h.Address, strconv.Itoa(port))

	go func() {
		tConn, err := telnet.DialContext(ctx, addr)
		a.post(func() {
			defer cancel()
			a.endConnect(connKey)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				a.notice.Set(friendlyTelnetError(err))
				return
			}
			if ctx.Err() != nil {
				_ = tConn.Close()
				return
			}
			a.addTabWithConn(h, tConn, tConn)
		})
	}()
}

func (a *app) connectSerial(h hosts.Host) {
	if a.isHostConnecting(h.ID) {
		return
	}
	a.notice.Set("")
	ctx, cancel := context.WithCancel(context.Background())
	connKey := a.beginConnect(h, ctx, cancel, "正在打开串口…")

	stopBits := serial.StopBits1
	if h.EffectiveStopBits() == 2 {
		stopBits = serial.StopBits2
	}
	cfg := serial.Config{
		Name:     h.Address,
		BaudRate: h.EffectiveBaudRate(),
		DataBits: h.EffectiveDataBits(),
		Parity:   serial.Parity(h.EffectiveParity()),
		StopBits: stopBits,
	}

	go func() {
		port, err := serial.Open(cfg)
		a.post(func() {
			defer cancel()
			a.endConnect(connKey)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				a.notice.Set(friendlySerialError(err, h.Address))
				return
			}
			if ctx.Err() != nil {
				_ = port.Close()
				return
			}
			a.addTabWithConn(h, port, port)
		})
	}()
}

func (a *app) openSearch(t *tab) {
	if t == nil || t.focus == nil {
		return
	}
	p := t.focus
	p.initSignals()
	p.searchOpen.Set(true)
	if p.searchInput != nil && p.searchInput.Valid() {
		p.searchInput.Focus()
		p.searchInput.SetTextSelection(0, len([]rune(p.searchQuery.Peek())))
	}
	if q := p.searchQuery.Peek(); q != "" {
		p.term.Search(q)
	}
}

func (a *app) closeSearch(p *pane) {
	p.initSignals()
	p.searchOpen.Set(false)
	p.termEl.Focus()
	p.term.EndSearch()
}

func (a *app) terminalFont() terminal.Font {
	return design.TerminalFontWith(
		a.settings.TerminalFontFamily,
		a.settings.TerminalFontSize,
		a.settings.TerminalLineHeight,
	)
}

func (a *app) terminalCursor() terminal.CursorStyle {
	switch a.settings.TerminalCursor {
	case "bar":
		return terminal.CursorBar
	case "underline":
		return terminal.CursorUnderline
	default:
		return terminal.CursorBlock
	}
}

// terminalScrollback 返回终端插件的 Scrollback 选项（单位是字节；0 表示插件默认的 10 MB）。
func (a *app) terminalScrollback() int {
	if mb := a.settings.TerminalScrollbackMB; mb > 0 {
		return mb << 20
	}
	return 0
}

func (a *app) terminalCopyOnSelect() terminal.CopyOnSelect {
	if a.settings.TerminalCopyOnSelect {
		return terminal.CopyOnSelectClipboard
	}
	return terminal.CopyOnSelectNone
}

func (a *app) terminalRightClick() terminal.RightClickAction {
	switch a.settings.TerminalRightClick {
	case "paste":
		return terminal.RightClickPaste
	case "copy_or_paste":
		return terminal.RightClickCopyOrPaste
	default:
		return terminal.RightClickContextMenu
	}
}

func (a *app) addTabWithLayout(h hosts.Host, client *sshconn.Client, shells []*sshconn.Shell, layout *savedPane, slot int) {
	a.nextID++
	ctx, stop := context.WithCancel(context.Background())
	t := &tab{id: a.nextID, host: h, client: client, stop: stop, restoreSlot: slot}
	t.initSignals()
	idx := 0
	root, err := a.restorePaneNode(t, shells, &idx, layout)
	if err != nil {
		stop()
		go func() {
			for _, s := range shells {
				s.Close()
			}
			client.Close()
		}()
		a.notice.Set(locales.AppTerminalStartFailed(friendlyTerminalError(err)))
		return
	}
	t.root = root
	t.setFocus(firstLeaf(root))
	t.emitTree()
	a.insertRestoredTab(t)
	if _, ok := a.hostByID(h.ID); ok {
		a.recordRecentHost(h.ID)
	}
	go a.watchLatency(ctx, t, t.client, a.pingInterval)
	if a.openFilesOnHostID != "" && a.openFilesOnHostID == h.ID {
		a.openFilesOnHostID = ""
		t.lastDrawer = "files"
		if a.current() == t {
			a.lastDrawer.Set("files")
		}
		a.setFilesOpen(t, true)
	}
	if t.filesOpen.Peek() {
		a.ensureFiles(t)
	}
	a.syncTabDrawers()
	a.saveSessionLayout()
	a.syncHostForwards(h.ID)
	if a.shouldAutoMonitor(h.ID) {
		t.monitorOpen.Set(true)
		a.startTabMonitor(t)
	}
}

// insertRestoredTab 把标签放进标签栏。恢复会话的连接是并行建立的，先连上的不一定排在前面：
// 按上次会话里的位置插入，只有上次激活的那个标签连上时才切换过去，
// 免得恢复过程中用户刚切换的标签被抢走。普通连接（slot 为 0）照常放到最后并切换过去。
func (a *app) insertRestoredTab(t *tab) {
	t.initSignals()
	if t.restoreSlot == 0 {
		a.setTabs(append(slices.Clone(a.tabs), t), len(a.tabs))
		return
	}
	at := 0
	for _, other := range a.tabs {
		if other.restoreSlot > 0 && other.restoreSlot < t.restoreSlot {
			at++
		}
	}
	current := a.current()
	nextTabs := slices.Insert(slices.Clone(a.tabs), at, t)
	var nextActive int
	switch {
	case t.restoreSlot == a.restoreActive || current == nil:
		nextActive = at
	default:
		nextActive = slices.Index(nextTabs, current)
	}
	a.setTabs(nextTabs, nextActive)
}

func (a *app) restorePaneNode(t *tab, shells []*sshconn.Shell, idx *int, layout *savedPane) (*pane, error) {
	if layout == nil || (layout.First == nil && layout.Second == nil) {
		if *idx >= len(shells) {
			return nil, errors.New(locales.AppNotEnoughShells())
		}
		shell := shells[*idx]
		*idx++
		return a.newPane(t, shell)
	}
	first, err := a.restorePaneNode(t, shells, idx, layout.First)
	if err != nil {
		return nil, err
	}
	second, err := a.restorePaneNode(t, shells, idx, layout.Second)
	if err != nil {
		first.each(func(p *pane) { p.term.Close() })
		return nil, err
	}
	pct := layout.Percent
	if pct <= 0 || pct >= 100 {
		pct = 50
	}
	a.nextID++
	sp := &pane{
		id:       a.nextID,
		first:    first,
		second:   second,
		vertical: layout.Vertical,
	}
	sp.initSignals()
	sp.percent.Set(pct)
	return sp, nil
}

// openLocalTerminal 打开本机终端标签。
func (a *app) openLocalTerminal() {
	a.nextID++
	t := &tab{
		id:    a.nextID,
		local: true,
		// 标签名不用“本地终端”：侧栏的按钮已经叫这个名字，同一界面里可点击的文字不能重复。
		host: hosts.Host{
			ID:   "local",
			Name: "本机",
		},
	}
	t.initSignals()
	leaf, err := a.newPane(t, nil)
	if err != nil {
		a.notice.Set(locales.AppLocalTerminalStartFailed(friendlyTerminalError(err)))
		return
	}
	t.root = leaf
	t.setFocus(leaf)
	t.emitTree()
	a.setTabs(append(slices.Clone(a.tabs), t), len(a.tabs))
}

// createTerminal 创建终端控件。conn 为 nil 时是本地终端：插件在伪终端里运行本机 shell。
func (a *app) createTerminal(t *tab, p *pane, conn shellConn, shell *sshconn.Shell) (*terminal.Terminal, error) {
	p.initSignals()
	opts := terminal.Options{
		Font:             a.terminalFont(),
		Theme:            a.terminalTheme(false),
		DarkTheme:        a.terminalTheme(true),
		Cursor:           a.terminalCursor(),
		Scrollback:       a.terminalScrollback(),
		CopyOnSelect:     a.terminalCopyOnSelect(),
		CopyVisibleOnly:  true, // 复制时省略 SGR 8 隐藏文本，避免把隐藏字符带入剪贴板
		RightClick:       a.terminalRightClick(),
		Padding:          terminal.Padding{X: 10, Y: 8},
		ShellIntegration: true, // 支持 OSC 133 提示符标记：本地 zsh 自动注入，远端发送标记时在改宽前先清旧提示符避免重影
		NoExitMessage:    true, // Serval 已在顶栏和断开横幅显示会话结束并支持回车重连
		OnTitle: func(string) {
			a.post(func() { a.syncPanePrompt(t, p) })
		},
		OnExit: func(int) {
			a.post(func() { a.paneEnded(t, p, shell) })
		},
		OnCopy: func(text string, by terminal.CopySource) {
			a.post(func() {
				if strings.TrimSpace(text) != "" {
					a.lastCopiedText = text
					a.lastCopiedAt = time.Now()
					a.lastCopiedTabID = t.id
					a.lastCopiedPaneID = p.id
				}
				a.copied(by)
			})
		},
		OnSearch: func(s terminal.SearchStatus) {
			a.post(func() {
				p.initSignals()
				p.searchStatus.Set(s)
			})
		},
		OnDrop: func(paths []string) bool {
			if len(paths) == 0 || t.local || t.client == nil || p.ended {
				return false
			}
			a.uploadDropped(t, p, paths)
			p.fileDrag.Set(false)
			return true
		},
	}
	opts.OnKey = func(mods ui.Modifiers, key ui.Key) bool {
		// MyGo 先处理终端键位，macOS 的 ⌘K 默认清屏。工作区快捷键优先，复制粘贴及普通终端按键仍交给插件。
		if mods != 0 && a.handleChromeShortcut(mods, key) {
			return true
		}
		// 会话已结束且不在自动重连中时，在终端按 Enter 直接触发重连。
		if mods == 0 && key == ui.KeyEnter && p.ended && !t.reconnecting && slices.Contains(a.tabs, t) {
			a.reconnect(t)
			return true
		}
		// 远程字符流会经 Conn 的 onInput 镜像，只有本地终端需要在这里捕获键盘按键。
		if conn != nil || a.broadcastSource.Load() != int64(p.id) {
			return false
		}
		if b := localBroadcastBytes(mods, key); len(b) > 0 {
			a.mirrorBroadcast(p.id, b)
		}
		return false
	}
	// 避免 typed nil (*sshconn.Shell)(nil) 赋给 interface 导致 conn != nil 误判
	if s, ok := conn.(*sshconn.Shell); ok && s == nil {
		conn = nil
	}
	// 只在有远程字符流时设置 Conn：值为 nil 的接口并不是 nil，
	// 终端插件会以为有连接，本地终端就打不开了。远程字符流外面套一层 zmodemConn 处理 rz/sz。
	if conn != nil {
		var z *zmodemConn
		z = newZmodemConn(conn, func(s *zmodemSession) {
			a.post(func() { a.startZmodem(t, p, z, s) })
		})
		p.prompt = newPromptTracker()
		var sendLogon func()
		if shell != nil && strings.TrimSpace(t.host.LogonScript) != "" {
			script := strings.ReplaceAll(strings.TrimRight(t.host.LogonScript, "\r\n"), "\r\n", "\n") + "\n"
			var logonOnce sync.Once
			sendLogon = func() {
				logonOnce.Do(func() {
					time.AfterFunc(120*time.Millisecond, func() {
						if a.post == nil {
							return
						}
						a.post(func() {
							if p.term == nil || p.ended || !slices.Contains(a.tabs, t) {
								return
							}
							p.term.Send([]byte(script))
						})
					})
				})
			}
			time.AfterFunc(400*time.Millisecond, sendLogon)
		}
		z.onOutput = func(b []byte) {
			if sendLogon != nil && len(b) > 0 {
				sendLogon()
			}
			if p.prompt != nil {
				if u, d, changed := p.prompt.feed(b); changed {
					a.post(func() {
						p.setPrompt(u, d)
						if t.filesOpen != nil && t.filesOpen.Peek() && t.focus == p {
							a.followCwd(t)
						}
					})
				} else if bytes.Contains(b, []byte("\x1b]7;")) {
					a.post(func() { a.syncPanePrompt(t, p) })
				}
			}
			if p.log == nil {
				return
			}
			if err := p.log.write(b); err != nil {
				a.post(a.noteSessionLogError)
			}
		}
		// 回调在终端的输入 goroutine 上：只比较原子里的窗格 id，把字节拷走再回到主线程。
		z.onInput = func(b []byte) {
			if a.broadcastSource.Load() != int64(p.id) {
				return
			}
			cp := append([]byte(nil), b...)
			a.post(func() { a.mirrorBroadcast(p.id, cp) })
		}
		opts.Conn = z
		p.zconn = z
	}
	return terminal.New(opts)
}

func (a *app) newPane(t *tab, shell *sshconn.Shell) (*pane, error) {
	var conn shellConn
	if shell != nil {
		conn = shell
	}
	return a.newPaneWithConn(t, shell, conn)
}

func (a *app) newPaneWithConn(t *tab, shell *sshconn.Shell, conn shellConn) (*pane, error) {
	a.nextID++
	p := &pane{id: a.nextID, log: &sessionLog{}, shell: shell, conn: conn}
	p.initSignals()
	term, err := a.createTerminal(t, p, conn, shell)
	if err != nil {
		return nil, err
	}
	p.setTerm(term)
	a.ensureSessionLog(t, p)
	return p, nil
}

// terminalTheme 返回 windowDark 外观的窗口里终端应使用的配色。
// 用户手动指定外观时，无论窗口实际是明是暗都用同一套。
func (a *app) terminalTheme(windowDark bool) *terminal.Theme {
	dark := windowDark
	switch a.settings.Appearance {
	case appearanceLight:
		dark = false
	case appearanceDark:
		dark = true
	}
	themeName := a.settings.TerminalThemeLight
	if dark {
		themeName = a.settings.TerminalThemeDark
	}
	if themeName != "" {
		if th, err := terminal.GhosttyTheme(themeName); err == nil && th != nil {
			return th
		}
	}
	return design.Terminal(dark)
}

// refreshTerminals 让所有运行中的终端应用最新的字体、配色、选中复制与右键行为设置。
func (a *app) refreshTerminals() {
	font := a.terminalFont()
	light := a.terminalTheme(false)
	dark := a.terminalTheme(true)
	copyOnSelect := a.terminalCopyOnSelect()
	rightClick := a.terminalRightClick()
	for _, t := range a.tabs {
		t.root.each(func(p *pane) {
			if p.term == nil {
				return
			}
			p.term.SetTheme(light, dark)
			p.term.SetFont(font)
			p.term.SetCopyOnSelect(copyOnSelect)
			p.term.SetRightClick(rightClick)
		})
	}
}

// watchLatency 定期保活并记录延迟，直到会话关闭。
//
// 每次通知界面都会重建并重绘整个窗口，所以只在显示出来的内容真正变化时才通知：
// 实测 2 个会话每 5 秒各通知一次，空闲 CPU 从 0.15% 涨到 1.15%，而延迟显示其实一直没变。
//
// client 由调用方在主线程上传入：t.client 会在重连时被主线程替换，后台不能读它。
func (a *app) watchLatency(ctx context.Context, t *tab, client *sshconn.Client, pingInterval time.Duration) {
	interval := 5 * time.Second
	if pingInterval > 0 {
		interval = pingInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	shown, wasStalled, first := "", false, true
	for {
		pingCtx, cancel := context.WithTimeout(ctx, 2*interval)
		rtt, err := client.Ping(pingCtx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		stalled := err != nil
		text := shown
		if !stalled {
			text = formatLatency(rtt)
		}
		if first || stalled != wasStalled || text != shown {
			first, shown, wasStalled = false, text, stalled
			a.post(func() {
				if ctx.Err() != nil {
					return // 这路保活已被取消（会话关闭或重连换了新连接），结果作废
				}
				t.initSignals()
				t.stalled = stalled
				t.stalledSig.Set(stalled)
				if !stalled {
					t.latency = rtt
					t.latencySig.Set(rtt)
				}
				if stalled && !t.reconnecting {
					a.startAutoReconnect(t)
				}
			})
		}
		if stalled {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// each 遍历所有叶子窗格。
func (p *pane) each(fn func(*pane)) {
	if p.term != nil {
		fn(p)
		return
	}
	p.first.each(fn)
	p.second.each(fn)
}

// leaves 返回所有叶子窗格的数量。
func (p *pane) leaves() int {
	n := 0
	p.each(func(*pane) { n++ })
	return n
}

// leafList 按中序返回所有叶子窗格（保留渲染稳定挂载，不因拆分/关闭重挂兄弟终端）。
func (p *pane) leafList() []*pane {
	if p == nil {
		return nil
	}
	var out []*pane
	p.each(func(leaf *pane) {
		out = append(out, leaf)
	})
	return out
}

// splitList 按先序返回所有拆分内部节点。
func (p *pane) splitList() []*pane {
	if p == nil {
		return nil
	}
	var out []*pane
	var walk func(*pane)
	walk = func(cur *pane) {
		if cur == nil || cur.term != nil {
			return
		}
		out = append(out, cur)
		walk(cur.first)
		walk(cur.second)
	}
	walk(p)
	return out
}

// split 在当前窗格旁边打开一个新终端，复用同一条 SSH 连接。
//
// 同一个标签同时只处理一个拆分请求：连点按钮不应一下子多出好几个窗格，
// 而且上一个新窗格还没出现时，“当前窗格”也还没确定。
func (a *app) split(t *tab, vertical bool) {
	if t == nil || (!t.local && (t.client == nil || t.reconnecting)) || t.splitting {
		return
	}
	t.initSignals()
	client := t.client
	isLocal := t.local
	shellTimeout := a.shellTimeout()
	t.splitting = true
	t.splittingSig.Set(true)
	go func() {
		var shell *sshconn.Shell
		var err error
		if !isLocal && client != nil {
			shellCtx, cancelShell := context.WithTimeout(context.Background(), shellTimeout)
			shell, err = client.OpenShellContext(shellCtx, 80, 24)
			cancelShell()
		}
		a.post(func() {
			t.splitting = false
			t.splittingSig.Set(false)
			if err != nil {
				a.notice.Set("拆分窗格失败：" + strings.TrimPrefix(friendlySSHConnectError("", err), "连接失败："))
				return
			}
			if !slices.Contains(a.tabs, t) || (!isLocal && t.client != client) {
				if shell != nil {
					go shell.Close()
				}
				return
			}
			leaf, err := a.newPane(t, shell)
			if err != nil {
				if shell != nil {
					go shell.Close()
				}
				a.notice.Set(locales.AppTerminalStartFailed(friendlyTerminalError(err)))
				return
			}
			// 叶子节点的指针必须保持不变：它的退出回调捕获了这个指针。
			a.nextID++
			target := t.focus
			sp := &pane{id: a.nextID, first: target, second: leaf, vertical: vertical}
			sp.initSignals()
			sp.percent.Set(50)
			t.setFocus(leaf)
			t.replace(target, sp)
			// 新窗格还没加入广播。焦点已经移走，不能再把原来那个窗格的写入镜像出去。
			a.syncBroadcastSource()
			a.saveSessionLayout()
		})
	}()
}

// replace 把树里的 old 换成 replacement。
func (t *tab) replace(old, replacement *pane) {
	if t.root == old {
		t.root = replacement
		t.emitTree()
		return
	}
	var walk func(*pane)
	walk = func(p *pane) {
		if p.term != nil {
			return
		}
		switch old {
		case p.first:
			p.first = replacement
		case p.second:
			p.second = replacement
		default:
			walk(p.first)
			walk(p.second)
		}
	}
	walk(t.root)
	t.emitTree()
}

// closeFocused 关闭当前窗格；最后一个窗格关闭时关闭整个标签。
func (a *app) closeFocused(t *tab) {
	if t == nil {
		return
	}
	a.closePane(t, t.focus)
}

// closePane 关闭指定窗格；若为标签内唯一窗格则关闭整个标签页。
func (a *app) closePane(t *tab, closing *pane) {
	if t == nil || closing == nil {
		return
	}
	if t.root == closing {
		a.closeTab(t)
		return
	}
	a.removeBroadcast(closing.id)
	var parent *pane
	var walk func(*pane)
	walk = func(p *pane) {
		if p.term != nil {
			return
		}
		if p.first == closing || p.second == closing {
			parent = p
			return
		}
		walk(p.first)
		walk(p.second)
	}
	walk(t.root)
	if parent == nil {
		return
	}
	sibling := parent.first
	if sibling == closing {
		sibling = parent.second
	}
	var nextFocus *pane
	if t.focus == closing || t.focus == nil {
		// 焦点若在已关闭窗格上，落到兄弟分支的第一个叶子。
		sibling.each(func(p *pane) {
			if nextFocus == nil {
				nextFocus = p
			}
		})
	}
	if nextFocus != nil {
		t.setFocus(nextFocus)
	}
	t.replace(parent, sibling)
	if nextFocus != nil {
		nextFocus.termEl.Focus()
	}
	// removeBroadcast 时焦点可能还在要关掉的窗格上，这里按新焦点再算一次镜像源。
	a.syncBroadcastSource()
	a.saveSessionLayout()
	if closing.log != nil {
		closing.log.close()
	}
	term := closing.term
	go term.Close()
}

// countTunnelsForTab 返回指定标签页上当前正在运行的端口转发数量。
func (a *app) countTunnelsForTab(tabID int) int {
	n := 0
	for _, live := range a.tunnels {
		if live.tabID == tabID {
			n++
		}
	}
	return n
}

// focusPaneStep 在当前标签页的分屏叶子窗格之间按前后顺序切换焦点。
func (a *app) focusPaneStep(t *tab, delta int) {
	if t == nil || t.root == nil {
		return
	}
	var leaves []*pane
	t.root.each(func(p *pane) { leaves = append(leaves, p) })
	if len(leaves) < 2 {
		return
	}
	cur := slices.Index(leaves, t.focus)
	if cur < 0 {
		cur = 0
	}
	next := leaves[(cur+delta%len(leaves)+len(leaves))%len(leaves)]
	t.setFocus(next)
	next.termEl.Focus()
	a.syncBroadcastSource()
	a.saveSessionLayout()
}

// duplicateTab 复制标签页：若为本地终端则新建本地终端，若为远程主机则开启新的连接会话。
func (a *app) duplicateTab(t *tab) {
	if t == nil {
		return
	}
	if t.local {
		a.openLocalTerminal()
		return
	}
	a.connect(t.host, nil)
}

// closeOtherTabs 关闭除了指定标签页之外的所有标签页。
func (a *app) closeOtherTabs(keep *tab) {
	if keep == nil {
		return
	}
	// 倒序关闭其他标签页
	for i := len(a.tabs) - 1; i >= 0; i-- {
		t := a.tabs[i]
		if t != keep {
			a.closeTab(t)
		}
	}
}

// closeTabsToRight 关闭指定标签页右侧的所有标签页。
func (a *app) closeTabsToRight(from *tab) {
	idx := slices.Index(a.tabs, from)
	if idx < 0 || idx >= len(a.tabs)-1 {
		return
	}
	for i := len(a.tabs) - 1; i > idx; i-- {
		a.closeTab(a.tabs[i])
	}
}

// closeAllTabs 关闭所有标签页。
func (a *app) closeAllTabs() {
	for len(a.tabs) > 0 {
		a.closeTab(a.tabs[len(a.tabs)-1])
	}
}

func (a *app) closeTab(t *tab) {
	i := slices.Index(a.tabs, t)
	if i < 0 {
		return
	}
	// 这个标签下还开着有未保存修改的文件时，先确认放弃修改，确认后再关标签；
	// 直接关会把编辑器里没保存的内容悄悄丢掉。确认框开着期间不再重复触发。
	if a.editor.open.Peek() && a.editor.tab == t && a.editor.dirty.Peek() {
		if a.editor.askDiscard.Peek() {
			return
		}
		a.editor.askDiscard.Set(true)
		a.editor.closeAfterDiscard = t
		return
	}
	a.dropTabBroadcast(t)
	a.stopTabMonitor(t)
	a.closeAISessionForTab(t.id)
	a.clearTabDragOut(t.id)
	a.cancelFloatingQueueTimer(t)
	if t.id == a.filesActiveTabID {
		a.filesOpen.Set(false)
		a.lastDrawer.Set("")
		a.filesActiveTabID = 0
	}
	hostID := t.host.ID
	nextTabs := slices.Delete(slices.Clone(a.tabs), i, i+1)
	nextActive := a.active
	if nextActive >= len(nextTabs) {
		nextActive = max(0, len(nextTabs)-1)
	}
	a.setTabs(nextTabs, nextActive)
	a.saveSessionLayout()
	// 先关掉这条连接上的转发，再关连接本身；还有同主机会话时，等端口释放后再改挂过去。
	a.stopTunnelsForTab(t.id, func() {
		go t.close()
		if hostID != "" {
			a.syncHostForwards(hostID)
		}
	})
}

func (t *tab) close() {
	for _, tr := range t.transfers {
		if tr.cancel != nil {
			tr.cancel()
		}
	}
	if t.reconnectCancel != nil {
		t.reconnectCancel()
	}
	if t.stop != nil {
		t.stop()
	}
	t.root.each(func(p *pane) {
		if p.log != nil {
			p.log.close()
		}
		p.term.Close()
	})
	if t.files != nil {
		t.files.Close()
	}
	if t.client != nil {
		t.client.Close()
	}
	if t.conn != nil {
		t.conn.Close()
	}
}

// closeAll 在窗口关闭时取消进行中的连接并断开所有会话。
func (a *app) closeAll() {
	if a.probeCancel != nil {
		a.probeCancel()
		a.probeCancel = nil
	}
	a.clearSecretClipboardNow()
	a.keyPanel.stopTimers()
	a.clearDragOut()
	for _, t := range a.tabs {
		a.cancelFloatingQueueTimer(t)
	}
	a.stopAllAISessions()
	a.stopAIMCPServer()
	a.filesOpen.Set(false)
	a.filesActiveTabID = 0
	a.lastDrawer.Set("")
	a.saveSessionLayout()
	byTab := map[int][]*liveTunnel{}
	tabIDs := map[int]bool{}
	for _, t := range a.tabs {
		tabIDs[t.id] = true
	}
	var orphans []*liveTunnel
	for _, live := range a.takeTunnels("", 0) {
		if tabIDs[live.tabID] {
			byTab[live.tabID] = append(byTab[live.tabID], live)
		} else {
			orphans = append(orphans, live)
		}
	}
	if len(orphans) > 0 {
		go closeLiveTunnels(orphans)
	}
	for _, cancel := range a.connecting {
		cancel()
	}
	for _, t := range a.tabs {
		a.stopTabMonitor(t)
		lives := byTab[t.id]
		go func() {
			closeLiveTunnels(lives)
			t.close()
		}()
	}
	a.setTabs(nil, 0)
	a.clearBroadcast()
}

func (a *app) effectiveSecretClipTTL() time.Duration {
	if a.secretClipTTL > 0 {
		return a.secretClipTTL
	}
	return 30 * time.Second
}

func (a *app) effectiveSecretRevealTTL() time.Duration {
	if a.secretRevealTTL > 0 {
		return a.secretRevealTTL
	}
	return 60 * time.Second
}

// copySecretToClipboard 把私钥或口令写入系统剪贴板，并在到期后自动清空（仅当剪贴板内容未被用户覆盖时）。
// 任何通知文案均不携带秘密本身。
func (a *app) copySecretToClipboard(secret, toastTitle string) {
	if secret == "" {
		return
	}
	if a.uiCtx != nil {
		a.uiCtx.WriteClipboard(secret)
	}
	if a.secretClipTimer != nil {
		a.secretClipTimer.Stop()
		a.secretClipTimer = nil
	}
	a.secretClipValue = secret
	ttl := a.effectiveSecretClipTTL()
	if a.post != nil {
		a.secretClipTimer = time.AfterFunc(ttl, func() {
			a.post(func() {
				a.clearSecretClipboardIfMatch(secret)
			})
		})
	}
	desc := "稍后将自动清空剪贴板"
	if ttl >= time.Second {
		sec := max(int(ttl.Round(time.Second).Seconds()), 1)
		desc = fmt.Sprintf("%d 秒后将自动清空剪贴板", sec)
	}
	a.toast(ui.Toast{ID: "copy", Title: toastTitle, Description: desc})
}

func (a *app) clearSecretClipboardIfMatch(expected string) {
	if a.secretClipTimer != nil {
		a.secretClipTimer.Stop()
		a.secretClipTimer = nil
	}
	if a.secretClipValue == expected {
		a.secretClipValue = ""
	}
	if expected == "" || a.uiCtx == nil {
		return
	}
	if a.uiCtx.Clipboard().Text() == expected {
		a.uiCtx.Clipboard().SetText("")
	}
}

func (a *app) clearSecretClipboardNow() {
	if a.secretClipTimer != nil {
		a.secretClipTimer.Stop()
		a.secretClipTimer = nil
	}
	val := a.secretClipValue
	a.secretClipValue = ""
	if val != "" && a.uiCtx != nil && a.uiCtx.Clipboard().Text() == val {
		a.uiCtx.Clipboard().SetText("")
	}
}

// reconnect 用同样的主机信息重新连接，替换已断开的标签。
func (a *app) reconnect(t *tab) {
	if t.local {
		a.closeTab(t)
		if slices.Contains(a.tabs, t) {
			return
		}
		a.openLocalTerminal()
		return
	}
	h := t.host
	a.closeTab(t)
	if slices.Contains(a.tabs, t) {
		return
	}
	a.connect(h, nil)
}

func (a *app) reconnectDelay(attempt int) time.Duration {
	if a.reconnectBaseDelay > 0 {
		return a.reconnectBaseDelay
	}
	sec := 1
	if attempt > 1 {
		sec = 1 << (attempt - 1)
	}
	if sec > 30 {
		sec = 30
	}
	return time.Duration(sec) * time.Second
}

func (a *app) cancelReconnect(t *tab) {
	if t.reconnectTimer != nil {
		t.reconnectTimer.Stop()
		t.reconnectTimer = nil
	}
	if t.reconnectCancel != nil {
		t.reconnectCancel()
		t.reconnectCancel = nil
	}
	t.reconnecting = false
	t.reconnectAttempt = 0
	t.emitReconnect()
	t.root.each(func(p *pane) {
		p.setEnded(true)
	})
	if t.focus != nil {
		t.focus.termEl.Focus()
	}
}

func (a *app) startAutoReconnect(t *tab) {
	if t.reconnecting || !slices.Contains(a.tabs, t) {
		return
	}
	t.reconnecting = true
	t.reconnectAttempt = 1
	t.emitReconnect()
	ctx, cancel := context.WithCancel(context.Background())
	t.reconnectCancel = cancel
	a.retryReconnect(ctx, t, 1)
}

// reconnectRetryable 报告这个错误值不值得自动重试。只有网络类错误会自己好起来；
// 认证失败、主机密钥变化（可能有人冒充服务器）、用户拒绝信任，重试只会重复失败，
// 主机密钥变化时一直重试还会掩盖安全问题。
func reconnectRetryable(err error) bool {
	var changed *sshconn.HostKeyChangedError
	switch {
	case errors.As(err, &changed),
		errors.Is(err, sshconn.ErrHostKeyRejected),
		errors.Is(err, sshconn.ErrAuthFailed),
		errors.Is(err, sshconn.ErrNoAuthMethod),
		errors.Is(err, sshconn.ErrKeyEncrypted),
		errors.Is(err, sshconn.ErrBadPassphrase):
		return false
	}
	return true
}

// stopReconnect 停止自动重连，把原因告诉用户。会话保持“已结束”，用户可以点“重新连接”，
// 走完整的连接流程（重新输入密码、核对指纹）。
func (a *app) stopReconnect(t *tab, err error) {
	a.cancelReconnect(t)
	var changed *sshconn.HostKeyChangedError
	if errors.As(err, &changed) {
		a.notice.Set(locales.AppHostKeyMismatchReconnect(t.host.Name))
		return
	}
	a.notice.Set(locales.AppReconnectStopped(t.host.Name, strings.TrimPrefix(friendlySSHConnectError("", err), "连接失败：")))
}

func (a *app) shellTimeout() time.Duration {
	if a.openShellTimeout > 0 {
		return a.openShellTimeout
	}
	return 15 * time.Second
}

type reconnectPaneSpec struct {
	pane *pane
	cols int
	rows int
}

func (a *app) retryReconnect(ctx context.Context, t *tab, attempt int) {
	if ctx.Err() != nil || !t.reconnecting || !slices.Contains(a.tabs, t) {
		return
	}
	t.reconnectAttempt = attempt
	t.emitReconnect()
	cfg, _, _, _, err := a.prepareDialConfig(ctx, t.host, nil)
	if err != nil {
		// 主机配置本身有问题（私钥被删、跳板机写错），重试不会好转。
		a.stopReconnect(t, err)
		return
	}
	var specs []reconnectPaneSpec
	if t.root != nil {
		t.root.each(func(p *pane) {
			cols, rows := 80, 24
			if p.term != nil {
				if c, r := p.term.Size(); c > 0 && r > 0 {
					cols, rows = c, r
				}
			}
			specs = append(specs, reconnectPaneSpec{pane: p, cols: cols, rows: rows})
		})
	}
	shellTimeout := a.shellTimeout()
	go func() {
		client, err := sshconn.Dial(ctx, cfg)
		var shells map[*pane]*sshconn.Shell
		if err == nil {
			shells = make(map[*pane]*sshconn.Shell, len(specs))
			for _, spec := range specs {
				shellCtx, cancelShell := context.WithTimeout(ctx, shellTimeout)
				sh, sErr := client.OpenShellContext(shellCtx, spec.cols, spec.rows)
				cancelShell()
				if sErr != nil {
					for _, opened := range shells {
						opened.Close()
					}
					client.Close()
					client = nil
					shells = nil
					err = sErr
					break
				}
				shells[spec.pane] = sh
			}
		}
		a.post(func() {
			if ctx.Err() != nil || !t.reconnecting || !slices.Contains(a.tabs, t) {
				if client != nil || len(shells) > 0 {
					go func() {
						for _, sh := range shells {
							sh.Close()
						}
						if client != nil {
							client.Close()
						}
					}()
				}
				return
			}
			if err != nil {
				if !reconnectRetryable(err) {
					a.stopReconnect(t, err)
					return
				}
				delay := a.reconnectDelay(attempt)
				if t.reconnectTimer != nil {
					t.reconnectTimer.Stop()
				}
				t.reconnectTimer = time.AfterFunc(delay, func() {
					a.post(func() { a.retryReconnect(ctx, t, attempt+1) })
				})
				return
			}
			a.finishReconnect(t, client, shells)
		})
	}()
}

func (a *app) finishReconnect(t *tab, client *sshconn.Client, shells map[*pane]*sshconn.Shell) {
	t.initSignals()
	if t.reconnectTimer != nil {
		t.reconnectTimer.Stop()
		t.reconnectTimer = nil
	}
	t.reconnecting = false
	t.reconnectAttempt = 0
	t.stalled = false
	t.stalledSig.Set(false)
	t.emitReconnect()
	if t.reconnectCancel != nil {
		t.reconnectCancel()
		t.reconnectCancel = nil
	}
	oldClient := t.client
	t.client = client
	// 取消远程监听要走旧连接，所以先关转发再关旧连接，端口释放后再在新连接上打开。
	a.stopTunnelsForTab(t.id, func() {
		if oldClient != nil {
			go oldClient.Close()
		}
		if slices.Contains(a.tabs, t) && t.client == client && !t.reconnecting {
			a.syncHostForwards(t.host.ID)
		}
	})
	if t.files != nil {
		oldFiles := t.files
		t.files = nil
		t.listGen++
		t.loadingDir = ""
		go oldFiles.Close()
	}
	t.remoteHome = ""
	t.userInfos = nil
	if t.filesOpen.Peek() && a.current() == t {
		a.ensureFiles(t)
	}
	t.stop()
	ctx, stop := context.WithCancel(context.Background())
	t.stop = stop
	go a.watchLatency(ctx, t, t.client, a.pingInterval)
	if t.monitorOpen.Peek() {
		a.stopTabMonitor(t)
		a.startTabMonitor(t)
	}

	t.root.each(func(p *pane) {
		shell := shells[p]
		delete(shells, p)
		if shell == nil {
			p.setEnded(true)
			return
		}
		oldTerm := p.term
		term, err := a.createTerminal(t, p, shell, shell)
		if err != nil {
			go shell.Close()
			p.setEnded(true)
			return
		}
		p.setTerm(term)
		if oldTerm != nil {
			go oldTerm.Close()
		}
		p.shell = shell
		p.conn = shell
		p.setZmodem(nil)
		p.setEnded(false)
		p.lastTermDir, p.lastTermTitle = "", ""
		p.setPrompt("", "")
		a.ensureSessionLog(t, p)
	})
	t.emitTree()
	if len(shells) > 0 {
		go func() {
			for _, sh := range shells {
				sh.Close()
			}
		}()
	}
	a.saveSessionLayout()
}

func savePane(p *pane) *savedPane {
	if p == nil {
		return nil
	}
	if p.term != nil {
		return &savedPane{}
	}
	pct := float32(50)
	if p.percent != nil {
		pct = p.percent.Peek()
	}
	return &savedPane{
		Vertical: p.vertical,
		Percent:  pct,
		First:    savePane(p.first),
		Second:   savePane(p.second),
	}
}

func (a *app) saveSessionLayout() {
	if a.local.DisableRestoreSession {
		return
	}
	if len(a.tabs) == 0 {
		if a.local.SavedSession != nil {
			next := a.local
			next.SavedSession = nil
			_ = a.saveLocal(next)
		}
		return
	}
	tabs := make([]savedTab, 0, len(a.tabs))
	for _, t := range a.tabs {
		tabs = append(tabs, savedTab{
			HostID: t.host.ID,
			Root:   savePane(t.root),
		})
	}
	next := a.local
	next.SavedSession = &savedSession{
		Tabs:   tabs,
		Active: a.active,
	}
	_ = a.saveLocal(next)
}

func (a *app) restoreSession() {
	if a.post == nil || a.local.DisableRestoreSession || a.local.SavedSession == nil || len(a.local.SavedSession.Tabs) == 0 {
		return
	}
	// 各台主机并行连接。需要密码或核对指纹的主机会各自弹出询问。
	session := a.local.SavedSession
	a.restoreActive = session.Active + 1
	for i, st := range session.Tabs {
		h, ok := a.hostByID(st.HostID)
		if !ok {
			continue
		}
		a.connectWithLayout(h, nil, st.Root, i+1)
	}
}

func firstLeaf(p *pane) *pane {
	if p == nil || p.term != nil {
		return p
	}
	return firstLeaf(p.first)
}

// confirmHostKey 在连接 goroutine 上阻塞，直到用户回答或连接被取消。
func (a *app) confirmHostKey(ctx context.Context, info sshconn.HostKeyInfo) bool {
	answer := make(chan bool, 1)
	prompt := &hostKeyPrompt{info: info, answer: answer}
	a.post(func() {
		a.prompts = append(a.prompts, prompt)
		a.emitPrompts()
	})
	select {
	case v := <-answer:
		return v
	case <-ctx.Done():
		a.post(func() {
			a.prompts = slices.DeleteFunc(a.prompts, func(p *hostKeyPrompt) bool { return p == prompt })
			a.emitPrompts()
		})
		return false
	}
}

// ErrChallengeCancelled 表示用户取消了多步验证。
var errChallengeCancelled = errors.New("已取消多步验证")

// askChallenge 在连接 goroutine 上阻塞，直到用户回答多步验证或连接被取消。
// 询问排队显示：经跳板机时跳板机和目标主机可能先后都要验证码，后来的不能覆盖前面的。
func (a *app) askChallenge(ctx context.Context, host hosts.Host, name, instruction string, questions []sshconn.Question) ([]string, error) {
	// 验证码能全部算出来时不弹面板：连接 goroutine 上就能回答，不必回到主线程。
	if answers, ok := autoTOTP(host, questions, time.Now()); ok {
		return answers, nil
	}
	ch := make(chan challengeResult, 1)
	prompt := &challengeSheet{
		host:        host,
		name:        name,
		instruction: instruction,
		questions:   questions,
		answers:     make([]string, len(questions)),
		answerChan:  ch,
	}
	a.post(func() {
		prompt.ensureSignals()
		a.challenges = append(a.challenges, prompt)
		a.emitChallenges()
	})
	select {
	case res := <-ch:
		return res.answers, res.err
	case <-ctx.Done():
		a.post(func() { a.removeChallenge(prompt) })
		return nil, ctx.Err()
	}
}

// autoTOTP 在每个问题都像验证码、并且主机保存了密钥时，算出全部答案。
// 有一题不像验证码，或者密钥无效，就交给用户，避免把验证码填进不相干的问题。
func autoTOTP(host hosts.Host, questions []sshconn.Question, now time.Time) ([]string, bool) {
	if host.TOTPSecret == "" || len(questions) == 0 {
		return nil, false
	}
	answers := make([]string, len(questions))
	for i, q := range questions {
		if !looksLikeOTP(q.Text) {
			return nil, false
		}
		code, err := totp.Code(totp.Params{
			Secret: host.TOTPSecret, Digits: host.TOTPDigits,
			Period: host.TOTPPeriod, Algorithm: host.TOTPAlgorithm,
		}, now)
		if err != nil {
			return nil, false
		}
		answers[i] = code
	}
	return answers, true
}

// looksLikeOTP 判断多步验证的问题是不是在要一次性验证码。
func looksLikeOTP(q string) bool {
	q = strings.ToLower(q)
	if strings.Contains(q, "password") || strings.Contains(q, "密码") {
		return false
	}
	for _, hint := range []string{
		"otp", "totp", "验证码", "动态口令", "one-time", "one time",
		"authenticator", "verification code", "2fa", "two-factor", "two factor",
	} {
		if strings.Contains(q, hint) {
			return true
		}
	}
	return false
}

// currentChallenge 返回正在显示的多步验证询问。
func (a *app) currentChallenge() *challengeSheet {
	if len(a.challenges) == 0 {
		return nil
	}
	return a.challenges[0]
}

func (a *app) removeChallenge(c *challengeSheet) {
	a.challenges = slices.DeleteFunc(a.challenges, func(x *challengeSheet) bool { return x == c })
	a.emitChallenges()
}

// submitChallenge 交出当前询问的回答。答案只经 channel 交给连接 goroutine，不留在界面状态里。
func (a *app) submitChallenge() {
	ch := a.currentChallenge()
	if ch == nil {
		return
	}
	answers := make([]string, len(ch.questions))
	for i := range ch.questions {
		if i < len(ch.answerSigs) && ch.answerSigs[i] != nil {
			answers[i] = ch.answerSigs[i].Peek()
		} else if i < len(ch.answers) {
			answers[i] = ch.answers[i]
		}
	}
	ch.answers = answers
	a.removeChallenge(ch)
	ch.answerChan <- challengeResult{answers: answers}
}

func (a *app) cancelChallenge() {
	ch := a.currentChallenge()
	if ch == nil {
		return
	}
	a.removeChallenge(ch)
	ch.answerChan <- challengeResult{err: errChallengeCancelled}
}

func (a *app) floatingQueueHideDelay() time.Duration {
	if a.transferHideDelay > 0 {
		return a.transferHideDelay
	}
	return 1800 * time.Millisecond
}

// setFilesOpen 切换标签页的文件抽屉开关，并在收起时仅在仍有活跃传输时交接给右下角浮层。
func (a *app) setFilesOpen(t *tab, open bool) {
	if t == nil {
		a.filesOpen.Set(false)
		return
	}
	t.initSignals()
	t.filesOpen.Set(open)
	if a.current() == t {
		a.filesOpen.Set(open)
	}
	if open {
		t.floatingQueue.Set(false)
		a.cancelFloatingQueueTimer(t)
		a.ensureFiles(t)
		a.ensureLocalList()
		a.followCwd(t)
		return
	}
	if hasActiveTransfer(t) {
		t.floatingQueue.Set(true)
		return
	}
	t.floatingQueue.Set(false)
	a.cancelFloatingQueueTimer(t)
}

// toggleFiles 打开或收起当前标签页的文件抽屉（按标签页隔离）。SFTP 通道到需要时才打开，不用文件的会话不占这份资源。
func (a *app) toggleFiles() {
	a.syncTabDrawers()
	t := a.current()
	if t == nil || t.local || t.client == nil {
		a.filesOpen.Set(false)
		if t != nil {
			t.initSignals()
			t.filesOpen.Set(false)
		}
		return
	}
	t.initSignals()
	open := !t.filesOpen.Peek()
	if open {
		t.lastDrawer = "files"
		a.lastDrawer.Set("files")
	}
	a.setFilesOpen(t, open)
	if !open {
		a.focusWorkspace()
	}
}

// toggleSidebar 切换左侧主机侧栏的展开与收起，并持久化到本机设置。
func (a *app) toggleSidebar() {
	a.setSidebarOpen(!a.sidebarOpen.Peek())
}

func (a *app) setSidebarOpen(open bool) {
	if a.sidebarOpen.Peek() == open {
		return
	}
	if !open {
		a.sidebarResizing.Set(false)
	}
	a.sidebarOpen.Set(open)
	if a.devicePath != "" && a.local.SidebarCollapsed != !open {
		next := a.local
		next.SidebarCollapsed = !open
		_ = a.saveLocal(next)
	}
	if !open {
		a.focusWorkspace()
	}
}

// 只在用户主动收起抽屉时恢复焦点，窄窗自动切换抽屉时不从新抽屉抢走输入。
func (a *app) focusWorkspace() {
	if t := a.current(); t != nil && t.focus != nil && !a.hasModalOpenPeek() {
		t.focus.termEl.Focus()
	}
}

// syncFilesTab 按当前活动标签页隔离 SFTP 文件抽屉的展开状态。
func (a *app) syncFilesTab() {
	curID := a.currentAITabID()
	if curID == a.filesActiveTabID {
		if cur := a.current(); cur != nil && cur.id > 0 {
			cur.initSignals()
			cur.filesOpen.Set(a.filesOpen.Peek())
			cur.lastDrawer = a.lastDrawer.Peek()
		}
		return
	}
	if prev := a.tabByID(a.filesActiveTabID); prev != nil {
		prev.initSignals()
		prev.filesOpen.Set(a.filesOpen.Peek())
		prev.lastDrawer = a.lastDrawer.Peek()
	}
	if cur := a.current(); cur != nil && cur.id > 0 {
		cur.initSignals()
		a.lastDrawer.Set(cur.lastDrawer)
		a.filesOpen.Set(cur.filesOpen.Peek())
	} else {
		a.filesOpen.Set(false)
		a.lastDrawer.Set("")
	}
	a.filesActiveTabID = curID
}

// syncTabDrawers 同步当前活动标签页的 AI 会话与 SFTP 抽屉隔离状态。
func (a *app) syncTabDrawers() {
	a.syncAITab()
	a.syncFilesTab()
}

// wakeUI 在后台传输进度更新时按最小间隔节流唤醒主线程刷新绑定。
func (a *app) wakeUI(lastNano *atomic.Int64, interval time.Duration, onWake ...func()) {
	if a == nil || a.post == nil || lastNano == nil {
		return
	}
	now := time.Now().UnixNano()
	prev := lastNano.Load()
	if now-prev >= int64(interval) && lastNano.CompareAndSwap(prev, now) {
		a.post(func() {
			for _, fn := range onWake {
				if fn != nil {
					fn()
				}
			}
		})
	}
}

func (a *app) ensureFiles(t *tab) {
	t.initSignals()
	if t.local || t.client == nil || t.files != nil || t.filesBusy || t.filesError != "" {
		return
	}
	client := t.client
	t.filesBusy = true
	t.emitFilesState()
	go func() {
		files, err := client.OpenFiles()
		home := ""
		if err == nil {
			home, err = files.Home()
			if err != nil {
				files.Close()
				files = nil
			}
		}
		a.post(func() {
			t.filesBusy = false
			waiting := t.filesWaiting
			t.filesWaiting = nil
			if err != nil {
				reason := transferReason(err)
				t.filesError = locales.AppTransferChannelFailed(reason)
				t.emitFilesState()
				if len(waiting) > 0 {
					a.toast(ui.Toast{Title: locales.AppUploadFailed(), Description: t.filesError, Type: "error"})
				}
				return
			}
			if !slices.Contains(a.tabs, t) || t.client != client {
				t.emitFilesState()
				go files.Close()
				return
			}
			t.files = files
			t.remoteHome = home
			t.emitFilesState()
			if loginUser := strings.TrimSpace(t.host.User); loginUser != "" && home != "" {
				if t.userInfos == nil {
					t.userInfos = map[string]remoteUserInfo{}
				}
				info := t.userInfos[loginUser]
				info.Home = home
				t.userInfos[loginUser] = info
			}
			if !t.filesPinned.Peek() && t.focus != nil && t.focus.term != nil {
				if cwd := t.focus.term.Dir(); cwd != "" && path.IsAbs(cwd) {
					a.followCwd(t)
				} else {
					a.openDir(t, home)
				}
			} else {
				a.openDir(t, home)
			}
			for _, fn := range waiting {
				fn()
			}
		})
	}()
}

// openDir 在后台读取目录，主线程只应用最后一次请求的结果。
func (a *app) openDir(t *tab, dir string) {
	if t.files == nil {
		return
	}
	t.initSignals()
	t.listGen++
	gen := t.listGen
	t.loadingDir = dir
	files := t.files
	go func() {
		entries, err := files.List(dir)
		a.post(func() {
			if gen != t.listGen {
				return
			}
			t.loadingDir = ""
			if err != nil {
				t.filesFailedDir = dir
				t.filesError = transferReason(err)
				t.emitFilesState()
				return
			}
			if t.dir != "" && dir != t.dir {
				t.filesFilter.Set("")
			}
			t.dir, t.entries, t.filesError, t.filesFailedDir = dir, entries, "", ""
			t.emitFilesState()
		})
	}()
}

// refreshRemoteDir 在删除、上传、新建、重命名或保存完成后刷新当前目标目录：
// 若此时已有切换到另一目录的请求在途（loadingDir），改刷新 loadingDir 而非旧的 t.dir，
// 避免后台旧操作回流覆盖用户或终端跟随触发的新目录导航。
func (a *app) refreshRemoteDir(t *tab) {
	if t == nil || t.files == nil {
		return
	}
	target := t.loadingDir
	if target == "" {
		target = t.dir
	}
	if target == "" {
		return
	}
	a.openDir(t, target)
}

// followCwd 让文件抽屉跟随终端的工作目录（远端 shell 通过 OSC 7 上报）。
func (a *app) followCwd(t *tab) {
	t.initSignals()
	if t.filesPinned.Peek() || t.files == nil || t.focus == nil || t.focus.term == nil {
		return
	}
	cwd := t.focus.term.Dir()
	if cwd == "" || cwd == t.followed || !path.IsAbs(cwd) {
		return
	}
	t.followed = cwd
	a.openDir(t, cwd)
}

// groups 按主机出现的顺序返回分组（包含新建的空分组）。按 dataRev 缓存。
func computeAllTags(hostList []hosts.Host) []string {
	var tags []string
	seen := make(map[string]struct{})
	for _, h := range hostList {
		for _, tag := range h.Tags {
			if tag != "" {
				if _, ok := seen[tag]; !ok {
					seen[tag] = struct{}{}
					tags = append(tags, tag)
				}
			}
		}
	}
	slices.SortFunc(tags, func(x, y string) int {
		if c := strings.Compare(strings.ToLower(x), strings.ToLower(y)); c != 0 {
			return c
		}
		return strings.Compare(x, y)
	})
	return tags
}

func computeGroups(hostList []hosts.Host, customGroups []string) []string {
	var names []string
	seen := make(map[string]struct{}, len(hostList)+len(customGroups))
	for _, h := range hostList {
		if _, ok := seen[h.Group]; !ok {
			seen[h.Group] = struct{}{}
			names = append(names, h.Group)
		}
	}
	for _, g := range customGroups {
		if g != "" {
			if _, ok := seen[g]; !ok {
				seen[g] = struct{}{}
				names = append(names, g)
			}
		}
	}
	return names
}

// groups 按主机出现的顺序返回分组（包含新建的空分组），由 groupsMemo 按依赖自动维护。
func (a *app) groups() []string {
	return a.groupsMemo.Get()
}

// groupCollapsed 报告这个分组在本机侧栏里是否折叠。正在过滤时不折叠，否则匹配的主机会被藏起来。
func (a *app) groupCollapsed(name string) bool {
	return strings.TrimSpace(a.hostFilter.Get()) == "" && a.activeTag.Get() == "" && a.collapsedGroups.Has(name)
}

// toggleGroup 折叠或展开一个分组，并把结果写入本机设置。
func (a *app) toggleGroup(name string) {
	next := a.local
	if slices.Contains(a.local.CollapsedGroups, name) {
		next.CollapsedGroups = slices.DeleteFunc(slices.Clone(a.local.CollapsedGroups), func(g string) bool { return g == name })
	} else {
		next.CollapsedGroups = append(slices.Clone(a.local.CollapsedGroups), name)
	}
	if err := a.saveLocal(next); err != nil {
		a.notice.Set("保存分组折叠状态失败：" + err.Error())
	}
}

// 空格分隔的条件可以命中不同字段，#标签要求完整匹配，避免同时命中 prod 和 preprod。
func matchesHostTerms(h hosts.Host, terms []string) bool {
	if len(terms) == 0 {
		return true
	}
	fields := strings.ToLower(h.Name + " " + h.Target() + " " + h.Group + " " + strings.Join(h.Tags, " "))
	for _, term := range terms {
		if tag, ok := strings.CutPrefix(term, "#"); ok && tag != "" {
			if !slices.ContainsFunc(h.Tags, func(t string) bool { return strings.EqualFold(t, tag) }) {
				return false
			}
		} else if !strings.Contains(fields, term) {
			return false
		}
	}
	return true
}

func computeFilteredHosts(hostList []hosts.Host, filter, activeTag string) map[string][]hosts.Host {
	grouped := make(map[string][]hosts.Host)
	terms := strings.Fields(strings.ToLower(filter))
	for _, h := range hostList {
		if !matchesHostTerms(h, terms) {
			continue
		}
		if activeTag != "" && !slices.Contains(h.Tags, activeTag) {
			continue
		}
		grouped[h.Group] = append(grouped[h.Group], h)
	}
	for g, list := range grouped {
		sortHosts(list)
		grouped[g] = list
	}
	return grouped
}

// hostsInGroup 返回这个分组里通过过滤的主机（由 filteredHostsMemo 自动按依赖重算）。
// 优先按 SortOrder 升序；未排序（0）排在后面；相同权重按名称不区分大小写排序。
func (a *app) hostsInGroup(group string) []hosts.Host {
	return a.filteredHostsMemo.Get()[group]
}

func (t *tab) title() string { return t.host.Name }

// shortPath 把远程路径缩短到适合状态栏显示的长度（始终使用 POSIX 正斜杠）。
func shortPath(p string) string {
	const limit = 3
	norm := strings.ReplaceAll(p, "\\", "/")
	parts := strings.Split(strings.Trim(norm, "/"), "/")
	if len(parts) <= limit {
		return p
	}
	return "…/" + path.Join(parts[len(parts)-limit:]...)
}

func formatLatency(d time.Duration) string {
	if d < time.Millisecond {
		return "<1 ms"
	}
	return fmt.Sprintf("%d ms", d.Milliseconds())
}

func formatSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	value, suffix := float64(n), "KMGTPE"
	i := -1
	for value >= unit && i < len(suffix)-1 {
		value /= unit
		i++
	}
	return fmt.Sprintf("%.1f %cB", value, suffix[i])
}

// toast 立即通过窗口 Context 显示提示；视图尚未挂载时先暂存，首帧挂载时一次性发出。
func (a *app) toast(t ui.Toast) {
	if a.uiCtx != nil {
		a.uiCtx.AddToast(t)
		return
	}
	if c := ui.Current(); c != nil {
		c.AddToast(t)
		return
	}
	a.pendingToasts = append(a.pendingToasts, t)
}

// copied 在终端复制内容后给出提示。远端程序写剪贴板（OSC 52）要单独说明：
// 用户没有动手，剪贴板却变了，这件事应该让用户知道。
func (a *app) copied(by terminal.CopySource) {
	if by == terminal.CopyProgram {
		a.toast(ui.Toast{ID: "copy", Title: locales.AppRemoteClipboard()})
		return
	}
	a.toast(ui.Toast{ID: "copy", Title: locales.AppCopied()})
}

// paneEnded 处理窗格里的 shell 退出。
//
// 用户主动关闭窗格或标签时，终端也会退出，但这时窗格已经从树里移除，不应再弹提示；
// 只有“自己结束”的会话才提示。整个标签的窗格都结束时，提示里给出“重新连接”。
//
// shell 是退出的那个终端所连的 shell。重连成功后旧终端才被关闭，它的退出事件会迟到，
// 这时窗格里已经换成了新 shell，必须忽略，否则会把正常工作的新会话当成断线再重连一次。
func (a *app) paneEnded(t *tab, p *pane, shell *sshconn.Shell) {
	if !slices.Contains(a.tabs, t) || !t.root.contains(p) || p.shell != shell {
		return
	}
	p.setEnded(true)
	// 会话已经结束，再往里送命令没有意义。重连成功后不会自动加回广播。
	a.removeBroadcast(p.id)
	if t.reconnecting {
		return
	}
	allEnded := true
	t.root.each(func(q *pane) { allEnded = allEnded && q.ended })
	if !allEnded {
		a.toast(ui.Toast{Title: locales.AppPaneEnded(t.host.Name)})
		return
	}
	// 保活已经失败，肯定是断线。否则看远端有没有发来退出状态：用户输入 exit 时有，断线时没有
	// （见 sshconn.Shell.Exited）。在后台等，不阻塞界面；不靠 ping，高延迟链路上 ping 慢不代表断线。
	if t.stalled {
		a.startAutoReconnect(t)
		return
	}
	if shell == nil {
		a.showSessionEnded(t)
		return
	}
	go func() {
		exited := shell.Exited(3 * time.Second)
		a.post(func() {
			if !slices.Contains(a.tabs, t) || t.reconnecting || p.shell != shell {
				return
			}
			if !exited {
				a.startAutoReconnect(t)
				return
			}
			a.showSessionEnded(t)
		})
	}()
}

// showSessionEnded 提示远端会话已经结束，提供重新连接。
func (a *app) showSessionEnded(t *tab) {
	a.toast(ui.Toast{
		ID:       fmt.Sprintf("ended:%d", t.id),
		Title:    locales.AppSessionEnded(t.host.Name),
		Action:   locales.Reconnect(),
		OnAction: func() { a.reconnect(t) },
		Timeout:  8 * time.Second,
	})
}

// contains 报告 target 是否在这棵窗格树里。
func (p *pane) contains(target *pane) bool {
	found := false
	p.each(func(q *pane) { found = found || q == target })
	return found
}

func (a *app) getAIKey() string {
	return a.activeAIConfig().APIKey
}

func (a *app) activeAIConfig() aiProfile {
	return activeAIConfigFrom(a.settings)
}

func activeAIConfigFrom(s settings) aiProfile {
	profiles, activeID := dedupAIProfiles(s.AIProfiles, s.ActiveAIProfile)
	if len(profiles) > 0 {
		if activeID != "" {
			for _, prof := range profiles {
				if prof.ID == activeID && isAIProfileActive(prof) {
					norm := normalizeAIProfile(prof)
					if norm.Model == "" && len(norm.Models) > 0 {
						norm.Model = ai.ChoosePreferredModel(norm.Models)
					}
					return norm
				}
			}
		}
		for _, prof := range profiles {
			if isAIProfileActive(prof) {
				norm := normalizeAIProfile(prof)
				if norm.Model == "" && len(norm.Models) > 0 {
					norm.Model = ai.ChoosePreferredModel(norm.Models)
				}
				return norm
			}
		}
		return aiProfile{}
	}
	baseURL := strings.TrimSpace(s.AIBaseURL)
	model := strings.TrimSpace(s.AIModel)
	key := strings.TrimSpace(s.AIKey)
	if baseURL == "" && model == "" && key == "" {
		return aiProfile{}
	}
	if baseURL == "" {
		baseURL = ai.DefaultBaseURL
	}
	name := inferAIProviderName(baseURL)
	return aiProfile{
		ID:      providerIDFor(name, baseURL),
		Name:    name,
		BaseURL: baseURL,
		Model:   model,
		APIKey:  key,
	}
}

func (a *app) switchAIProfile(id string) error {
	profiles, _ := dedupAIProfiles(a.settings.AIProfiles, a.settings.ActiveAIProfile)
	if id == "" {
		next := a.settings
		next.AIProfiles = profiles
		next.ActiveAIProfile = ""
		next.AIBaseURL = ""
		next.AIModel = ""
		next.AIKey = ""
		return a.saveSettings(next)
	}
	for i, prof := range profiles {
		if prof.ID != id {
			continue
		}
		norm := normalizeAIProfile(prof)
		norm.Disabled = false
		if norm.Model == "" && len(norm.Models) > 0 {
			norm.Model = ai.ChoosePreferredModel(norm.Models)
		}
		profiles[i] = norm
		next := a.settings
		next.AIProfiles = profiles
		next.ActiveAIProfile = norm.ID
		next.AIBaseURL = norm.BaseURL
		next.AIModel = norm.Model
		next.AIKey = norm.APIKey
		return a.saveSettings(next)
	}
	return nil
}

func (a *app) switchAIProviderModel(providerID, modelName string) error {
	modelName = strings.TrimSpace(modelName)
	if modelName == "" {
		return nil
	}
	profiles, _ := dedupAIProfiles(a.settings.AIProfiles, a.settings.ActiveAIProfile)
	oldProviderID := a.activeAIConfig().ID
	for i, prof := range profiles {
		if prof.ID != providerID {
			continue
		}
		norm := normalizeAIProfile(prof)
		norm.Model = modelName
		norm.Disabled = false
		profiles[i] = norm
		next := a.settings
		next.AIProfiles = profiles
		next.ActiveAIProfile = norm.ID
		next.AIBaseURL = norm.BaseURL
		next.AIModel = norm.Model
		next.AIKey = norm.APIKey
		if err := a.saveSettings(next); err != nil {
			return err
		}
		if a.settingsPanel.open.Peek() && a.settingsPanel.editingProfileID.Peek() == norm.ID {
			a.settingsPanel.aiModel.Set(modelName)
		}
		a.isolateConversationOnProviderChange(oldProviderID, norm.ID)
		return nil
	}
	cfg := a.activeAIConfig()
	if cfg.ID == providerID || providerID == "" {
		next := a.settings
		next.AIModel = modelName
		if err := a.saveSettings(next); err != nil {
			return err
		}
		if a.settingsPanel.open.Peek() {
			a.settingsPanel.aiModel.Set(modelName)
		}
	}
	return nil
}

func (a *app) modelsForProfile(_ string, cachedModels []string, currentModel string) []string {
	list := mergeModelLists(cachedModels)
	if m := strings.TrimSpace(currentModel); m != "" && !slices.Contains(list, m) {
		list = append([]string{m}, list...)
	}
	return list
}

func computeConfiguredAIProfiles(s settings) []aiProfile {
	profiles, _ := dedupAIProfiles(s.AIProfiles, s.ActiveAIProfile)
	if len(profiles) > 0 {
		var out []aiProfile
		for _, prof := range profiles {
			norm := normalizeAIProfile(prof)
			if isAIProfileActive(norm) {
				out = append(out, norm)
			}
		}
		return out
	}
	if cfg := activeAIConfigFrom(s); cfg.BaseURL != "" || cfg.Model != "" || cfg.APIKey != "" {
		return []aiProfile{cfg}
	}
	return nil
}

func (a *app) configuredAIProfiles() []aiProfile {
	return a.aiProfilesMemo.Peek()
}

func (a *app) openAISettings() {
	a.openSettingsAt(settingsTabAI, false)
}

func (a *app) setAIKey(k string) {
	k = strings.TrimSpace(k)
	if k == a.settings.AIKey && a.settings.ActiveAIProfile == "" {
		return
	}
	if k != "" && a.vault != nil && a.vault.State() == vault.Unprotected {
		a.requireProtection(func() { a.setAIKey(k) })
		return
	}
	next := a.settings
	next.AIKey = k
	if next.ActiveAIProfile != "" && len(next.AIProfiles) > 0 {
		profiles := append([]aiProfile(nil), next.AIProfiles...)
		for i := range profiles {
			if profiles[i].ID == next.ActiveAIProfile {
				profiles[i].APIKey = k
				break
			}
		}
		next.AIProfiles = profiles
	}
	if err := a.saveSettings(next); err != nil {
		a.notice.Set("保存 AI 密钥失败：" + err.Error())
		return
	}
	if a.settingsPanel.open.Peek() {
		a.settingsPanel.aiKey.Set(k)
	}
}

// migrateAIKey 将旧版本明文保存在 device.json 或系统安全存储里的 AI Key 迁移到加密保险库并清理旧副本。
func (a *app) migrateAIKey() {
	if a.vault == nil || a.vault.State() != vault.Unlocked || a.local.AIKeyMigrated {
		return
	}
	legacy := strings.TrimSpace(a.local.LegacyAIKey)
	if legacy == "" && a.settings.AIKey == "" && a.device != nil {
		if b, err := a.device.Get("ai-api-key"); err == nil && len(b) > 0 {
			legacy = strings.TrimSpace(string(b))
		}
	}
	if legacy != "" && a.settings.AIKey == "" {
		next := a.settings
		next.AIKey = legacy
		if err := a.saveSettings(next); err != nil {
			return
		}
	}
	if a.device != nil && (legacy != "" || a.settings.AIKey != "") {
		_ = a.device.Delete("ai-api-key")
	}
	if a.local.LegacyAIKey != "" || !a.local.AIKeyMigrated {
		d := a.local
		d.LegacyAIKey = ""
		d.AIKeyMigrated = true
		_ = a.saveLocal(d)
	}
}

func (a *app) shouldAutoMonitor(hostID string) bool {
	if hostID != "" && a.local.HostMonitor != nil {
		if v, ok := a.local.HostMonitor[hostID]; ok {
			return v
		}
	}
	return !a.local.DisableDefaultMonitor
}

// syncPaneTermMeta 从终端同步工作目录和提示符标题到窗格信号（仅在非绑定上下文调用）。
func syncPaneTermMeta(t *tab, p *pane) bool {
	if p == nil || p.term == nil {
		return false
	}
	p.initSignals()
	changed := false
	user, dir := p.promptUser, p.promptDir
	if termDir := p.term.Dir(); termDir != p.lastTermDir {
		p.lastTermDir = termDir
		if termDir != "" && dir != termDir {
			dir = termDir
			changed = true
		}
	}
	if termTitle := p.term.Title(); termTitle != p.lastTermTitle {
		p.lastTermTitle = termTitle
		if u, d, ok := parsePromptTitle(termTitle); ok {
			userChanged := u != user
			if userChanged {
				user = u
				changed = true
			}
			if d != "" && (p.lastTermDir == "" || userChanged) && d != dir {
				dir = d
				changed = true
			}
		}
	}
	if changed || p.promptUserSig.Peek() != user || p.promptDirSig.Peek() != dir {
		p.setPrompt(user, dir)
	}
	return changed
}

// syncPanePrompt 在主线程同步终端提示符状态，并在文件抽屉已展开时跟随最新目录。
func (a *app) syncPanePrompt(t *tab, p *pane) {
	if syncPaneTermMeta(t, p) && t != nil && t.filesOpen != nil && t.filesOpen.Peek() && t.focus == p {
		a.followCwd(t)
	}
}

// panePromptDisplay 为界面绑定只读返回窗格用户与目录（不写任何信号）。
func panePromptDisplay(t *tab, p *pane) (user, dir string) {
	if p != nil {
		p.initSignals()
		user = p.promptUserSig.Get()
		dir = p.promptDirSig.Get()
		if p.term != nil {
			if termDir := p.term.Dir(); termDir != "" && termDir != p.lastTermDir {
				dir = termDir
			}
			if termTitle := p.term.Title(); termTitle != "" && termTitle != p.lastTermTitle {
				if u, d, ok := parsePromptTitle(termTitle); ok {
					if u != "" {
						user = u
					}
					if d != "" && dir == "" {
						dir = d
					}
				}
			}
		}
	}
	if user == "" && t != nil {
		t.initSignals()
		h := t.hostSig.Get()
		if t.local {
			user = localUsername()
		} else {
			user = h.User
		}
	}
	return user, dir
}

// paneUserAndDir 返回窗格当前登录用户和工作目录。
// 优先采用终端上报或提示符解析的实时状态，未识别到用户时回退到会话初始登录用户。
func paneUserAndDir(t *tab, p *pane) (user, dir string) {
	if p != nil {
		syncPaneTermMeta(t, p)
		user, dir = p.promptUser, p.promptDir
	}
	if user == "" && t != nil {
		if t.local {
			user = localUsername()
		} else {
			user = t.host.User
		}
	}
	return user, dir
}

func (a *app) aiClient() *ai.Client {
	cfg := a.activeAIConfig()
	var redactFn func(string) (string, int)
	if !a.disableAIRedact.Load() {
		_, _, redactRx := a.compiledAIRegexes()
		redactFn = func(s string) (string, int) {
			return ai.RedactSecretsWithCustom(s, redactRx)
		}
	}
	return ai.NewClient(ai.Config{
		BaseURL:         cfg.BaseURL,
		APIKey:          cfg.APIKey,
		Model:           cfg.Model,
		ProxyURL:        a.aiProxyURLForProfile(cfg),
		Headers:         cfg.Headers,
		ReasoningEffort: cfg.ReasoningEffort,
		RedactFunc:      redactFn,
	})
}

func friendlyAIError(err error) string {
	switch {
	case errors.Is(err, ai.ErrNoAPIKey):
		return "尚未配置 API Key，请打开「设置 → AI」填写"
	case errors.Is(err, ai.ErrInvalidEndpoint):
		return "API 端点地址格式不正确，请检查是否包含 http:// 或 https://"
	case errors.Is(err, ai.ErrUnauthorized):
		return "API Key 无效或没有权限，请到“设置 → AI”核对密钥"
	case errors.Is(err, ai.ErrRateLimited):
		return "请求过于频繁或账号额度已用尽，请稍后再试"
	case errors.Is(err, ai.ErrBadGateway):
		return "AI 服务暂时不可用，请稍后重试或切换模型"
	case errors.Is(err, ai.ErrTimeout) || errors.Is(err, context.DeadlineExceeded):
		return "AI 服务响应超时，请稍后重试或检查网络与代理设置"
	case errors.Is(err, ai.ErrStreamInterrupted):
		return "AI 响应连接中途断开，请点击重试"
	case errors.Is(err, ai.ErrInvalidResponse):
		return "AI 服务返回了无法解析的数据格式，请检查端点地址是否为 OpenAI 兼容接口"
	case errors.Is(err, ai.ErrEmptyResponse):
		return "AI 服务返回了空内容，请换个描述再试"
	}
	var apiErr *ai.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case http.StatusNotFound:
			if apiErr.Message != "" {
				return "所选模型或接口路径不可用（" + apiErr.Message + "），请切换其他模型或检查 Base URL"
			}
			return "所选模型或接口路径不存在（HTTP 404），请切换其他模型或检查 Base URL"
		case http.StatusBadRequest, http.StatusUnprocessableEntity:
			if apiErr.Message != "" {
				return "AI 服务拒绝了请求（" + apiErr.Message + "），请尝试切换其他模型"
			}
			return "AI 服务请求参数或模型不受支持（HTTP 400），请尝试切换其他模型"
		default:
			if apiErr.Message != "" {
				return fmt.Sprintf("AI 服务返回错误（HTTP %d：%s）", apiErr.StatusCode, apiErr.Message)
			}
			return fmt.Sprintf("AI 服务返回异常状态（HTTP %d）", apiErr.StatusCode)
		}
	}
	var (
		unknownCA x509.UnknownAuthorityError
		hostErr   x509.HostnameError
		certInv   x509.CertificateInvalidError
		recErr    tls.RecordHeaderError
		dnsErr    *net.DNSError
	)
	switch {
	case errors.As(err, &unknownCA), errors.As(err, &hostErr), errors.As(err, &certInv), errors.As(err, &recErr):
		return "AI 服务的 TLS 证书校验失败，请检查系统时间、代理证书或端点地址"
	case errors.As(err, &dnsErr):
		return "无法解析 AI 服务域名，请检查网络、DNS 或端点地址"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "目标 AI 服务拒绝连接，请确认服务已启动且端点端口正确"
	}
	if err != nil && strings.HasPrefix(err.Error(), "AI 服务返回错误") {
		return err.Error()
	}
	return "无法连接到 AI 服务，请检查网络和端点地址"
}

func friendlyTelnetError(err error) string {
	switch {
	case errors.Is(err, telnet.ErrRefused):
		return "目标主机拒绝了 Telnet 连接，请确认端口是否正确且服务端已启动"
	case errors.Is(err, telnet.ErrTimeout):
		return "Telnet 连接超时，请检查目标地址、端口和网络连通性"
	case errors.Is(err, telnet.ErrUnreachable):
		return "网络不可达，无法连接到目标 Telnet 主机"
	default:
		return "Telnet 连接失败，请检查地址和端口设置"
	}
}

func friendlySerialError(err error, dev string) string {
	switch {
	case errors.Is(err, serial.ErrPermission):
		return fmt.Sprintf("没有权限打开串口 %s。Linux 上请将当前用户加入 dialout 组后重新登录", dev)
	case errors.Is(err, serial.ErrNotFound):
		return fmt.Sprintf("找不到串口设备 %s，请确认数据线已插好并刷新设备列表", dev)
	case errors.Is(err, serial.ErrBusy):
		return fmt.Sprintf("串口 %s 正被其他程序占用，请关闭占用程序后再试", dev)
	case errors.Is(err, serial.ErrUnsupportedBaudRate):
		return "系统不支持当前选择的波特率，请尝试 115200 或 9600"
	default:
		return fmt.Sprintf("无法打开串口 %s，请检查设备路径和参数设置", dev)
	}
}

func friendlyTerminalError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	s := strings.TrimPrefix(msg, "terminal: ")
	s = strings.TrimPrefix(s, "ffi: ")
	if before, _, ok := strings.Cut(s, " is missing from the app"); ok && strings.TrimSpace(before) != "" {
		return locales.AppTerminalMissingLibrary(strings.TrimSpace(before))
	}
	return msg
}

func (a *app) isProbingHosts() bool {
	_ = a.healthRev.Get()
	for _, h := range a.health {
		if h.state == probeChecking {
			return true
		}
	}
	return false
}

func (a *app) hasRunningAI() bool {
	if a.ai.loading {
		return true
	}
	for _, s := range a.aiSessions {
		if s != nil && s.loading {
			return true
		}
	}
	return false
}

// friendlySSHConnectError 将底层 SSH/TCP/DNS/代理握手错误转换为清晰的中文提示与排查建议，
// 避免直接暴露 "handshake failed: EOF" 等底层英文细节。
func friendlySSHConnectError(hostName string, err error) string {
	if err == nil {
		return ""
	}
	target := strings.TrimSpace(hostName)
	prefix := "连接失败"
	if target != "" {
		prefix = fmt.Sprintf("无法连接 %s", target)
	}
	raw := err.Error()
	low := strings.ToLower(raw)

	var dnsErr *net.DNSError
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), strings.Contains(low, "handshake failed: eof"), strings.HasSuffix(low, ": eof"):
		return prefix + "：服务器在 SSH 握手阶段断开了连接，请检查 SSH 服务是否正常、端口是否正确，或是否被防火墙/IP 白名单拦截"
	case errors.Is(err, syscall.ECONNREFUSED), strings.Contains(low, "connection refused"):
		return prefix + "：目标端口拒绝连接，请确认 SSH 服务已启动且端口号正确"
	case errors.Is(err, context.DeadlineExceeded), strings.Contains(low, "i/o timeout"), strings.Contains(low, "timed out"):
		return prefix + "：连接超时，请检查主机地址、端口、网络连通性或代理设置"
	case errors.As(err, &dnsErr), strings.Contains(low, "no such host"):
		return prefix + "：无法解析主机域名，请检查地址拼写或 DNS 设置"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH), strings.Contains(low, "no route to host"), strings.Contains(low, "network is unreachable"):
		return prefix + "：网络不可达，请检查网络路由、VPN 或跳板机配置"
	case errors.Is(err, syscall.ECONNRESET), strings.Contains(low, "connection reset by peer"):
		return prefix + "：连接被远端重置，请检查服务器 SSH 配置或网络稳定性"
	case strings.Contains(low, "proxy"), strings.Contains(low, "socks"):
		return prefix + "：代理连接失败，请检查代理地址、端口和认证信息"
	case strings.Contains(low, "handshake failed"), strings.Contains(low, "unable to authenticate"), strings.Contains(low, "ssh:"):
		return prefix + "：SSH 握手失败，请检查端口、加密算法或服务器 SSH 配置"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return prefix + "：连接超时，请检查主机地址、端口、网络连通性或代理设置"
	}
	return prefix + "：" + raw
}
