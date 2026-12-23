package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"serval/core/ai"
	"serval/core/aimcp"
	"serval/core/hosts"
	"serval/core/keys"
	"serval/core/syncer"
	"serval/core/vault"
	"serval/design"
	"serval/locales"

	"github.com/egoist/mygo/plugins/loading"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 外观设置。默认（空值）跟随系统。
const (
	appearanceSystem = ""
	appearanceLight  = "light"
	appearanceDark   = "dark"
)

var appearanceModes = []string{appearanceSystem, appearanceLight, appearanceDark}

var autoLockChoices = []int{0, 5, 15, 30, 60}

var fontSizes = []float32{11, 12, 13, 14, 15, 16}
var fontSizeLabels = []string{"11", "12", "13", "14", "15", "16"}

var lineHeights = []float32{1.0, 1.15, 1.3, 1.5}
var lineHeightLabels = []string{"1.0", "1.15", "1.3", "1.5"}

var cursorStyles = []string{"block", "bar", "underline"}

// cursorStyleLabels 在渲染时取文案，避免包初始化时钉死语言。
func cursorStyleLabels() []string {
	return []string{locales.SetCursorBlock(), locales.SetCursorBar(), locales.SetCursorUnderline()}
}

var rightClickModes = []string{"", "paste", "copy_or_paste"}

func rightClickModeLabels() []string {
	return []string{"右键菜单", "直接粘贴", "有选中则复制/否则粘贴"}
}

// 回滚缓冲区按容量设置：终端插件的 Scrollback 单位是字节，一行占多少字节取决于内容，
// 按“行数”标注会误导。0 表示插件默认的 10 MB。
var scrollbackMB = []int{5, 10, 50, 100}
var scrollbackLabels = []string{"5 MB", "10 MB", "50 MB", "100 MB"}

// 预设配色必须是 terminal.GhosttyThemes() 里存在的名字（TestTerminalThemePresetsExist 保证），
// 找不到时终端会退回默认配色。空字符串表示 Serval 自己的默认配色。
var popularDarkThemes = []string{"", "Dracula", "Nord", "TokyoNight", "Catppuccin Mocha"}

// popularDarkThemeLabels 在渲染时取文案。主题专名不翻译。
func popularDarkThemeLabels() []string {
	return []string{locales.SetThemeDarkDefault(), "Dracula", "Nord", "Tokyo Night", "Catppuccin Mocha"}
}

var popularLightThemes = []string{"", "Catppuccin Latte", "GitHub Light Default", "Atom One Light"}

// popularLightThemeLabels 在渲染时取文案。主题专名不翻译。
func popularLightThemeLabels() []string {
	return []string{locales.SetThemeLightDefault(), "Catppuccin Latte", "GitHub", "One Light"}
}

// indexOr 返回 v 在 list 里的下标，找不到时返回 def。
// 不能写成 max(slices.Index(...), def)：那样会把排在默认项前面的选项也抬成默认项。
func indexOr[T comparable](list []T, v T, def int) int {
	if i := slices.Index(list, v); i >= 0 {
		return i
	}
	return def
}

// settings 是随保险库同步的偏好设置（记录类型 settings，固定 ID settings）。
//
// 外观以及终端字体与主题、代码片段默认值等跨设备一致的偏好都放在这里；
// 写入时通过 JSONChange 保留其他版本客户端增加的字段。
type settings struct {
	Appearance string `json:"appearance,omitempty"`

	// 终端设置（随同步）
	TerminalFontFamily string  `json:"terminalFontFamily,omitempty"`
	TerminalFontSize   float32 `json:"terminalFontSize,omitempty"`
	TerminalLineHeight float32 `json:"terminalLineHeight,omitempty"`
	TerminalCursor     string  `json:"terminalCursor,omitempty"`
	// TerminalScrollbackMB 是回滚缓冲区容量（MB），0 表示终端插件默认的 10 MB。
	TerminalScrollbackMB int    `json:"terminalScrollbackMB,omitempty"`
	TerminalThemeLight   string `json:"terminalThemeLight,omitempty"`
	TerminalThemeDark    string `json:"terminalThemeDark,omitempty"`
	TerminalCopyOnSelect bool   `json:"terminalCopyOnSelect,omitempty"`
	TerminalRightClick   string `json:"terminalRightClick,omitempty"`

	// AI 助手设置（随加密保险库同步）
	AIBaseURL        string               `json:"aiBaseURL,omitempty"`
	AIModel          string               `json:"aiModel,omitempty"`
	AIKey            string               `json:"aiKey,omitempty"`
	AIProfiles       []aiProfile          `json:"aiProfiles,omitempty"`
	ActiveAIProfile  string               `json:"activeAIProfile,omitempty"`
	AIRules          string               `json:"aiRules,omitempty"`
	AIAllowRules     []string             `json:"aiAllowRules,omitempty"`
	AIDenyRules      []string             `json:"aiDenyRules,omitempty"`
	AIRedactRules    []string             `json:"aiRedactRules,omitempty"`
	AISlashPlaybooks []aiCustomSlash      `json:"aiSlashPlaybooks,omitempty"`
	AIMCPServers     []aimcp.ServerConfig `json:"aiMCPServers,omitempty"`

	// 侧栏空自定义分组（随保险库同步）
	CustomGroups []string `json:"customGroups,omitempty"`
}

// aiCustomSlash 保存用户自定义的 / 快捷运维剧本（随保险库加密同步）。
type aiCustomSlash struct {
	Cmd    string `json:"cmd"`
	Title  string `json:"title"`
	Prompt string `json:"prompt"`
}

// aiProfile 保存单个 AI 服务商与模型配置，密钥随保险库加密存储。
type aiProfile struct {
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	BaseURL          string            `json:"baseURL"`
	Model            string            `json:"model"`
	APIKey           string            `json:"apiKey,omitempty"`
	Models           []string          `json:"models,omitempty"`
	Disabled         bool              `json:"disabled,omitempty"`
	ProxyID          string            `json:"proxyId,omitempty"`
	Headers          map[string]string `json:"headers,omitempty"`
	ContextWindow    int               `json:"contextWindow,omitempty"`
	MaxSteps         int               `json:"maxSteps,omitempty"`
	ReasoningEffort  string            `json:"reasoningEffort,omitempty"`
	ToolsUnsupported bool              `json:"toolsUnsupported,omitempty"`
}

// deviceSettings 是只属于当前这台设备的设置，保存在配置目录下的 device.json，
// 不写进 vault.json，也不随保险库同步。
type deviceSettings struct {
	// RecentHosts 是本机最近连接过的主机 ID，按时间从近到远排列。
	RecentHosts []string `json:"recentHosts,omitempty"`
	// AutoLockMinutes 是闲置指定分钟后自动锁定的时间，0 表示不自动锁定。
	AutoLockMinutes int `json:"autoLockMinutes,omitempty"`
	// DisableRestoreSession 为真时不在启动时恢复上次会话。
	DisableRestoreSession bool `json:"disableRestoreSession,omitempty"`
	// SessionLog 为真时把远程终端输出写到 SessionLogDir。默认关闭。路径只属于这台机器。
	SessionLog    bool   `json:"sessionLog,omitempty"`
	SessionLogDir string `json:"sessionLogDir,omitempty"`
	// SavedSession 是本机退出时保存的标签与窗格布局。
	SavedSession *savedSession `json:"savedSession,omitempty"`
	// CollapsedGroups 是侧栏里折叠起来的分组名。只记在本机，不随保险库同步。
	CollapsedGroups []string `json:"collapsedGroups,omitempty"`
	// SidebarWidth 是本机侧栏宽度（DIP），0 表示使用默认值 240。
	SidebarWidth float32 `json:"sidebarWidth,omitempty"`
	// SidebarCollapsed 记录本机左侧主机侧栏是否已收起，默认展开。
	SidebarCollapsed bool `json:"sidebarCollapsed,omitempty"`
	// FilesWidth 是本机文件抽屉宽度（DIP），0 表示使用默认值 560。
	FilesWidth float32 `json:"filesWidth,omitempty"`
	// AIWidth 是本机 AI 助理侧栏宽度（DIP），0 表示使用默认值 460。
	AIWidth float32 `json:"aiWidth,omitempty"`
	// AIMode 是本机记住的 AI Agent 权限模式（0 自动执行、1 确认执行、2 只读观察）。
	AIMode uint8 `json:"aiMode,omitempty"`
	// DisableAIRedact 为真时关闭发送给 AI 前的私钥/Token/密码自动脱敏。默认开启脱敏。
	DisableAIRedact bool `json:"disableAIRedact,omitempty"`
	// AIMinimalContext 为真时默认只发送最小主机上下文（隐藏 IP、跳板链路与端口转发拓扑）。
	AIMinimalContext bool `json:"aiMinimalContext,omitempty"`
	// AIAuditFile 为真时将 AI 操作审计记录追加写入本机配置目录下的 ai-audit.jsonl (0600)。
	AIAuditFile bool `json:"aiAuditFile,omitempty"`
	// AIMCPServerOn 为真时在本机 127.0.0.1 开启 Serval 内置 MCP Server。
	AIMCPServerOn bool `json:"aiMCPServerOn,omitempty"`
	// AIMCPPort 指定内置 MCP Server 监听端口，保存在本机设置里，重启应用仍生效。
	// 0 表示未设置，加载时规范化为默认固定端口（见 defaultAIMCPPort）；端口可在
	// 设置页 MCP 集成区修改，修改后即时重启监听。
	AIMCPPort int `json:"aiMCPPort,omitempty"`
	// AIMCPCapability 是内置 MCP Server 的能力档位："readonly"/"standard"/"full"。
	// 空值按 standard 处理（兼容旧配置）。完整档位才会开放 sessions_open 等建连工具。
	AIMCPCapability string `json:"aiMCPCapability,omitempty"`
	// SyncAIChats 为真时将独立的 AI 会话加密分片（aichat.vault.json）纳入云同步与同步文件夹。默认关闭（仅本机加密保存）。
	SyncAIChats bool `json:"syncAIChats,omitempty"`
	// DisableDefaultMonitor 为真时，新建 SSH 会话不默认开启顶栏服务器监控。
	DisableDefaultMonitor bool `json:"disableDefaultMonitor,omitempty"`
	// HostMonitor 记录各台主机上次的监控开关状态。
	HostMonitor map[string]bool `json:"hostMonitor,omitempty"`
	// DisableDistroProbe 为真时，不在首次连接时执行发行版探测命令。
	DisableDistroProbe bool `json:"disableDistroProbe,omitempty"`
	// SyncKind 为同步提供商类型："webdav"、"s3"、空（根据 SyncURL 自动识别）
	SyncKind string `json:"syncKind,omitempty"`
	// SyncURL 是 WebDAV 或 S3 上 vault.json 的统一地址。密码/私钥在系统安全存储。
	SyncURL string `json:"syncURL,omitempty"`
	// SyncUser 是 WebDAV 账号或 S3 的 AccessKeyId。密码在系统安全存储的 sync-password。
	SyncUser string `json:"syncUser,omitempty"`
	// SyncSubDir 是远程根目录（如 serval、cc-switch-sync 等，默认为 serval）。
	SyncSubDir string `json:"syncSubDir,omitempty"`
	// SyncVendor 是预设服务商名称（如 "坚果云"、"AWS S3"、"Cloudflare R2" 等）。
	SyncVendor string `json:"syncVendor,omitempty"`
	// SyncOn 为真时，解锁后、本地修改后和每隔几分钟会同步。
	SyncOn bool `json:"syncOn,omitempty"`
	// SyncDir 是本机的同步文件夹（iCloud Drive、Dropbox、Syncthing）。只存路径，不存秘密。
	SyncDir string `json:"syncDir,omitempty"`
	// DisableAutoCheckUpdate 为真时启动时不自动检查更新。默认自动检查（值为 false）。
	DisableAutoCheckUpdate bool `json:"disableAutoCheckUpdate,omitempty"`
	// SkippedVersion 记录用户选择“跳过此版本”的更新版本号（不阻止手动检查更新）。
	SkippedVersion string `json:"skippedVersion,omitempty"`
	// LegacyAIKey 仅用于将旧版本明文保存在 device.json 的密钥迁移进加密保险库，迁移后即清空。
	LegacyAIKey string `json:"aiKey,omitempty"`
	// AIKeyMigrated 标记已完成一次性旧版 AI Key 迁移检查，避免每次启动都读取系统钥匙串。
	AIKeyMigrated bool `json:"aiKeyMigrated,omitempty"`
	// EditorNoWrap 为真时内置文本编辑器不自动折行，长行可横向滚动。
	EditorNoWrap bool `json:"editorNoWrap,omitempty"`
}

// savedPane 保存一个窗格或窗格拆分。叶子窗格（终端）时 First 和 Second 为空。
type savedPane struct {
	Vertical bool       `json:"vertical,omitempty"`
	Percent  float32    `json:"percent,omitempty"`
	First    *savedPane `json:"first,omitempty"`
	Second   *savedPane `json:"second,omitempty"`
}

func (p *savedPane) leaves() int {
	if p == nil || (p.First == nil && p.Second == nil) {
		return 1
	}
	n := 0
	if p.First != nil {
		n += p.First.leaves()
	}
	if p.Second != nil {
		n += p.Second.leaves()
	}
	if n == 0 {
		return 1
	}
	return n
}

// savedTab 保存一个标签页的主机与窗格布局。
type savedTab struct {
	HostID string     `json:"hostID"`
	Root   *savedPane `json:"root,omitempty"`
}

// savedSession 保存退出时的全部标签和激活位置。只保存在本机设置 device.json。
type savedSession struct {
	Tabs   []savedTab `json:"tabs,omitempty"`
	Active int        `json:"active,omitempty"`
}

const maxRecentHosts = 20

type settingsTab int

const (
	settingsTabGeneral settingsTab = iota
	settingsTabSecurity
	settingsTabTerminal
	settingsTabSync
	settingsTabAI
	settingsTabAbout
)

// settingsPanel 是“设置”浮层面板的状态。
type settingsPanel struct {
	open        *ui.Signal[bool]
	active      bool
	revealKnown bool
	tab         *ui.Signal[settingsTab]
	err         *ui.Signal[string]

	rememberDevice *ui.Signal[bool]
	sessionLog     *ui.Signal[bool]

	// 修改主密码表单
	changePwOpen    *ui.Signal[bool]
	currentPassword *ui.Signal[string]
	newPassword     *ui.Signal[string]
	confirmPassword *ui.Signal[string]
	showCurrentPw   *ui.Signal[bool]
	showNewPw       *ui.Signal[bool]
	showConfirmPw   *ui.Signal[bool]
	changePwErr     *ui.Signal[string]
	// changePwBusy 表示正在后台派生密钥（两次 Argon2id），期间按钮禁用。
	changePwBusy   *ui.Signal[bool]
	restoreSession *ui.Signal[bool]

	// 同步页与恢复页共享的云同步草稿配置
	syncDraft
	syncOn           *ui.Signal[bool]
	probeBusy        *ui.Signal[bool]
	probeOK          *ui.Signal[bool]
	probeMsg         *ui.Signal[string]
	askSyncMerge     *ui.Signal[bool]
	allowMerge       bool
	showSyncPassword *ui.Signal[bool]
	showS3Secret     *ui.Signal[bool]

	// AI 助手页草稿
	editingProfileID   *ui.Signal[string]
	aiProfileName      *ui.Signal[string]
	aiBaseURL          *ui.Signal[string]
	aiModel            *ui.Signal[string]
	aiKey              *ui.Signal[string]
	aiProxyIdx         *ui.Signal[int]
	aiReasoningIdx     *ui.Signal[int]
	aiContextWinText   *ui.Signal[string]
	aiMaxStepsText     *ui.Signal[string]
	aiHeadersText      *ui.Signal[string]
	aiToolsUnsupported *ui.Signal[bool]
	aiShowAdv          *ui.Signal[bool]
	aiShowRules        *ui.Signal[bool]
	aiShowMCP          *ui.Signal[bool]
	aiRulesDraft       *ui.Signal[string]
	aiAllowDraft       *ui.Signal[string]
	aiDenyDraft        *ui.Signal[string]
	aiRedactDraft      *ui.Signal[string]
	aiMCPNewName       *ui.Signal[string]
	aiMCPNewURL        *ui.Signal[string]
	aiMCPPortText      *ui.Signal[string]
	aiMCPStatusMsg     *ui.Signal[string]
	showAIKey          *ui.Signal[bool]
	aiModels           *ui.Signal[[]string]
	aiManualModel      *ui.Signal[bool]
	aiFetchBusy        *ui.Signal[bool]
	aiTestBusy         *ui.Signal[bool]
	aiTestOK           *ui.Signal[bool]
	aiTestMsg          *ui.Signal[string]

	// WebDAV 专用字段
	webdavServer   *ui.Signal[string]
	webdavUser     *ui.Signal[string]
	webdavPassword *ui.Signal[string]

	// S3 专用字段
	s3AccessID *ui.Signal[string]
	s3Secret   *ui.Signal[string]

	// 兼容老字段
	syncURL      *ui.Signal[string]
	syncUser     *ui.Signal[string]
	syncPassword *ui.Signal[string]

	// 加密备份与恢复（跨库解锁合并状态）
	backupPromptOpen *ui.Signal[bool]
	backupPassword   *ui.Signal[string]
	showBackupPw     *ui.Signal[bool]
	backupBusy       *ui.Signal[bool]
	backupErr        *ui.Signal[string]
	backupVault      *vault.Vault
}

// syncDraft 是设置页与恢复页共享的云端同步配置草稿。
type syncDraft struct {
	syncKind       *ui.Signal[string] // "WebDAV" 或 "S3 兼容存储"
	syncVendor     *ui.Signal[string] // 厂商预设
	lastS3Vendor   string
	lastS3Endpoint string
	s3Region       *ui.Signal[string]
	s3Bucket       *ui.Signal[string]
	s3Endpoint     *ui.Signal[string]
	syncSubDir     *ui.Signal[string] // 远程根目录，如 serval
	showSyncGuide  *ui.Signal[bool]
}

func (d *syncDraft) init() {
	if d.syncKind != nil {
		return
	}
	d.syncKind = ui.NewSignal("")
	d.syncVendor = ui.NewSignal("")
	d.s3Region = ui.NewSignal("")
	d.s3Bucket = ui.NewSignal("")
	d.s3Endpoint = ui.NewSignal("")
	d.syncSubDir = ui.NewSignal("")
	d.showSyncGuide = ui.NewSignal(false)
}

func (d *syncDraft) reset() {
	d.init()
	d.syncKind.Set("")
	d.syncVendor.Set("")
	d.lastS3Vendor = ""
	d.lastS3Endpoint = ""
	d.s3Region.Set("")
	d.s3Bucket.Set("")
	d.s3Endpoint.Set("")
	d.syncSubDir.Set("")
	d.showSyncGuide.Set(false)
}

func (p *settingsPanel) init() {
	if p.open != nil {
		return
	}
	p.open = ui.NewSignal(false)
	p.tab = ui.NewSignal(settingsTabGeneral)
	p.err = ui.NewSignal("")
	p.rememberDevice = ui.NewSignal(false)
	p.sessionLog = ui.NewSignal(false)
	p.changePwOpen = ui.NewSignal(false)
	p.currentPassword = ui.NewSignal("")
	p.newPassword = ui.NewSignal("")
	p.confirmPassword = ui.NewSignal("")
	p.showCurrentPw = ui.NewSignal(false)
	p.showNewPw = ui.NewSignal(false)
	p.showConfirmPw = ui.NewSignal(false)
	p.changePwErr = ui.NewSignal("")
	p.changePwBusy = ui.NewSignal(false)
	p.restoreSession = ui.NewSignal(false)

	p.syncDraft.init()
	p.syncOn = ui.NewSignal(false)
	p.probeBusy = ui.NewSignal(false)
	p.probeOK = ui.NewSignal(false)
	p.probeMsg = ui.NewSignal("")
	p.askSyncMerge = ui.NewSignal(false)
	p.showSyncPassword = ui.NewSignal(false)
	p.showS3Secret = ui.NewSignal(false)

	p.editingProfileID = ui.NewSignal("")
	p.aiProfileName = ui.NewSignal("")
	p.aiBaseURL = ui.NewSignal("")
	p.aiModel = ui.NewSignal("")
	p.aiKey = ui.NewSignal("")
	p.aiProxyIdx = ui.NewSignal(0)
	p.aiReasoningIdx = ui.NewSignal(0)
	p.aiContextWinText = ui.NewSignal("")
	p.aiMaxStepsText = ui.NewSignal("")
	p.aiHeadersText = ui.NewSignal("")
	p.aiToolsUnsupported = ui.NewSignal(false)
	p.aiShowAdv = ui.NewSignal(false)
	p.aiShowRules = ui.NewSignal(false)
	p.aiShowMCP = ui.NewSignal(false)
	p.aiRulesDraft = ui.NewSignal("")
	p.aiAllowDraft = ui.NewSignal("")
	p.aiDenyDraft = ui.NewSignal("")
	p.aiRedactDraft = ui.NewSignal("")
	p.aiMCPNewName = ui.NewSignal("")
	p.aiMCPNewURL = ui.NewSignal("")
	p.aiMCPPortText = ui.NewSignal(strconv.Itoa(defaultAIMCPPort))
	p.aiMCPStatusMsg = ui.NewSignal("")
	p.showAIKey = ui.NewSignal(false)
	p.aiModels = ui.NewSignalFunc[[]string](nil, slices.Equal)
	p.aiManualModel = ui.NewSignal(false)
	p.aiFetchBusy = ui.NewSignal(false)
	p.aiTestBusy = ui.NewSignal(false)
	p.aiTestOK = ui.NewSignal(false)
	p.aiTestMsg = ui.NewSignal("")

	p.webdavServer = ui.NewSignal("")
	p.webdavUser = ui.NewSignal("")
	p.webdavPassword = ui.NewSignal("")
	p.s3AccessID = ui.NewSignal("")
	p.s3Secret = ui.NewSignal("")
	p.syncURL = ui.NewSignal("")
	p.syncUser = ui.NewSignal("")
	p.syncPassword = ui.NewSignal("")

	p.backupPromptOpen = ui.NewSignal(false)
	p.backupPassword = ui.NewSignal("")
	p.showBackupPw = ui.NewSignal(false)
	p.backupBusy = ui.NewSignal(false)
	p.backupErr = ui.NewSignal("")
}

func (p *settingsPanel) reset() {
	p.init()
	p.open.Set(false)
	p.active = false
	p.revealKnown = false
	p.tab.Set(settingsTabGeneral)
	p.err.Set("")
	p.rememberDevice.Set(false)
	p.sessionLog.Set(false)
	p.changePwOpen.Set(false)
	p.currentPassword.Set("")
	p.newPassword.Set("")
	p.confirmPassword.Set("")
	p.showCurrentPw.Set(false)
	p.showNewPw.Set(false)
	p.showConfirmPw.Set(false)
	p.changePwErr.Set("")
	p.changePwBusy.Set(false)
	p.restoreSession.Set(false)

	p.syncDraft.reset()
	p.syncOn.Set(false)
	p.probeBusy.Set(false)
	p.probeOK.Set(false)
	p.probeMsg.Set("")
	p.askSyncMerge.Set(false)
	p.allowMerge = false
	p.showSyncPassword.Set(false)
	p.showS3Secret.Set(false)

	p.editingProfileID.Set("")
	p.aiProfileName.Set("")
	p.aiBaseURL.Set("")
	p.aiModel.Set("")
	p.aiKey.Set("")
	p.aiProxyIdx.Set(0)
	p.aiReasoningIdx.Set(0)
	p.aiContextWinText.Set("")
	p.aiMaxStepsText.Set("")
	p.aiHeadersText.Set("")
	p.aiToolsUnsupported.Set(false)
	p.aiShowAdv.Set(false)
	p.aiShowRules.Set(false)
	p.aiShowMCP.Set(false)
	p.aiRulesDraft.Set("")
	p.aiAllowDraft.Set("")
	p.aiDenyDraft.Set("")
	p.aiRedactDraft.Set("")
	p.aiMCPNewName.Set("")
	p.aiMCPNewURL.Set("")
	p.aiMCPPortText.Set(strconv.Itoa(defaultAIMCPPort))
	p.aiMCPStatusMsg.Set("")
	p.showAIKey.Set(false)
	p.aiModels.Set(nil)
	p.aiManualModel.Set(false)
	p.aiFetchBusy.Set(false)
	p.aiTestBusy.Set(false)
	p.aiTestOK.Set(false)
	p.aiTestMsg.Set("")

	p.webdavServer.Set("")
	p.webdavUser.Set("")
	p.webdavPassword.Set("")
	p.s3AccessID.Set("")
	p.s3Secret.Set("")
	p.syncURL.Set("")
	p.syncUser.Set("")
	p.syncPassword.Set("")

	p.backupPromptOpen.Set(false)
	p.backupPassword.Set("")
	p.showBackupPw.Set(false)
	p.backupBusy.Set(false)
	p.backupErr.Set("")
	p.backupVault = nil
}

// restorePanel 是空设备“从同步恢复”的面板。
type restorePanel struct {
	open *ui.Signal[bool]
	syncDraft
	url          *ui.Signal[string]
	user         *ui.Signal[string]
	password     *ui.Signal[string]
	showPassword *ui.Signal[bool]
	busy         *ui.Signal[bool]
	err          *ui.Signal[string]
}

func (p *restorePanel) init() {
	if p.open != nil {
		return
	}
	p.open = ui.NewSignal(false)
	p.syncDraft.init()
	p.url = ui.NewSignal("")
	p.user = ui.NewSignal("")
	p.password = ui.NewSignal("")
	p.showPassword = ui.NewSignal(false)
	p.busy = ui.NewSignal(false)
	p.err = ui.NewSignal("")
}

func (p *restorePanel) reset() {
	p.init()
	p.open.Set(false)
	p.syncDraft.reset()
	p.url.Set("")
	p.user.Set("")
	p.password.Set("")
	p.showPassword.Set(false)
	p.busy.Set(false)
	p.err.Set("")
}

// openSettings 打开设置面板。
func (a *app) openSettings() {
	a.openSettingsAt(settingsTabGeneral, false)
}

// 先确定目标页再挂载面板，避免从命令面板直达其他页时键盘焦点还留在“通用”。
func (a *app) openSettingsAt(tab settingsTab, revealKnown bool) {
	p := &a.settingsPanel
	p.reset()
	p.rememberDevice.Set(a.isRememberedOnDevice())
	p.restoreSession.Set(!a.local.DisableRestoreSession)
	p.sessionLog.Set(a.local.SessionLog)
	p.syncURL.Set(a.local.SyncURL)
	p.syncUser.Set(a.local.SyncUser)
	p.syncOn.Set(a.local.SyncOn)

	subDir := a.local.SyncSubDir
	if subDir == "" {
		subDir = "serval"
	}
	vendor := a.local.SyncVendor
	if syncer.IsS3URL(a.local.SyncURL) {
		p.syncKind.Set("S3 兼容存储")
		target, err := syncer.ParseS3URL(a.local.SyncURL)
		if err == nil {
			p.s3Bucket.Set(target.Bucket)
			p.s3Region.Set(target.Region)
			p.s3Endpoint.Set(target.Endpoint)
			p.lastS3Endpoint = target.Endpoint
			p.s3AccessID.Set(a.local.SyncUser)
			keyDir := path.Dir(target.Key)
			if keyDir != "." && keyDir != "/" && keyDir != "" {
				subDir = keyDir
			}
		}
		if vendor == "" {
			vendor = "AWS S3"
		}
	} else {
		p.syncKind.Set("WebDAV")
		if a.local.SyncURL != "" {
			if a.local.SyncSubDir != "" {
				subDir = a.local.SyncSubDir
				server := strings.TrimSuffix(a.local.SyncURL, "/"+subDir+"/vault.json")
				p.webdavServer.Set(strings.TrimSuffix(server, "/vault.json"))
			} else {
				subDir = ""
				p.webdavServer.Set(strings.TrimSuffix(a.local.SyncURL, "/vault.json"))
			}
		}
		p.webdavUser.Set(a.local.SyncUser)
		if vendor == "" {
			vendor = "自定义"
		}
	}
	p.syncSubDir.Set(subDir)
	p.syncVendor.Set(vendor)
	p.lastS3Vendor = vendor

	profiles, activeID := dedupAIProfiles(a.settings.AIProfiles, a.settings.ActiveAIProfile)
	if len(profiles) > 0 {
		for _, prof := range profiles {
			if prof.ID == activeID {
				norm := normalizeAIProfile(prof)
				if !isAIProfileConfigured(norm) || (len(norm.Models) == 0 && norm.Model == "") {
					models := mergeModelLists(norm.Models)
					p.editingProfileID.Set(norm.ID)
					p.aiProfileName.Set(norm.Name)
					p.aiBaseURL.Set(norm.BaseURL)
					p.aiModel.Set(norm.Model)
					p.aiKey.Set(norm.APIKey)
					p.aiModels.Set(models)
					p.aiManualModel.Set(len(models) == 0)
				}
				break
			}
		}
	} else if a.settings.AIBaseURL != "" || a.settings.AIModel != "" || a.settings.AIKey != "" {
		cfg := a.activeAIConfig()
		models := mergeModelLists(cfg.Models)
		p.editingProfileID.Set(cfg.ID)
		p.aiProfileName.Set(cfg.Name)
		p.aiBaseURL.Set(cfg.BaseURL)
		p.aiModel.Set(cfg.Model)
		p.aiKey.Set(cfg.APIKey)
		p.aiModels.Set(models)
		p.aiManualModel.Set(len(models) == 0)
	}
	// 草稿只在打开设置时初始化，折叠和切换分页不等于放弃编辑。
	p.aiRulesDraft.Set(a.settings.AIRules)
	p.aiAllowDraft.Set(strings.Join(a.settings.AIAllowRules, "\n"))
	p.aiDenyDraft.Set(strings.Join(a.settings.AIDenyRules, "\n"))
	p.aiRedactDraft.Set(strings.Join(a.settings.AIRedactRules, "\n"))
	p.aiMCPPortText.Set(strconv.Itoa(effectiveAIMCPPort(a.local.AIMCPPort)))
	p.tab.Set(tab)
	p.revealKnown = revealKnown
	p.active = true
	p.open.Set(true)
	if tab == settingsTabAI && p.editingProfileID.Peek() != "" && len(p.aiModels.Peek()) == 0 {
		a.fetchAIModels(false)
	}
}

// setAppearance 切换外观并写入保险库，让所有已打开的终端立即跟着更新。
func (a *app) setAppearance(mode string) {
	a.updateSettings(true, func(s *settings) bool {
		if s.Appearance == mode {
			return false
		}
		s.Appearance = mode
		return true
	})
}

func (a *app) setTerminalFontSize(size float32) {
	a.updateSettings(false, func(s *settings) bool {
		if s.TerminalFontSize == size {
			return false
		}
		s.TerminalFontSize = size
		return true
	})
}

func (a *app) setTerminalLineHeight(lh float32) {
	a.updateSettings(false, func(s *settings) bool {
		if s.TerminalLineHeight == lh {
			return false
		}
		s.TerminalLineHeight = lh
		return true
	})
}

func (a *app) setTerminalCursor(cursor string) {
	a.updateSettings(false, func(s *settings) bool {
		if s.TerminalCursor == cursor {
			return false
		}
		s.TerminalCursor = cursor
		return true
	})
}

func (a *app) setTerminalScrollbackMB(mb int) {
	a.updateSettings(false, func(s *settings) bool {
		if s.TerminalScrollbackMB == mb {
			return false
		}
		s.TerminalScrollbackMB = mb
		return true
	})
}

func (a *app) setTerminalThemeDark(theme string) {
	a.updateSettings(false, func(s *settings) bool {
		if s.TerminalThemeDark == theme {
			return false
		}
		s.TerminalThemeDark = theme
		return true
	})
}

func (a *app) setTerminalThemeLight(theme string) {
	a.updateSettings(false, func(s *settings) bool {
		if s.TerminalThemeLight == theme {
			return false
		}
		s.TerminalThemeLight = theme
		return true
	})
}

func (a *app) setTerminalCopyOnSelect(enabled bool) {
	a.updateSettings(false, func(s *settings) bool {
		if s.TerminalCopyOnSelect == enabled {
			return false
		}
		s.TerminalCopyOnSelect = enabled
		return true
	})
}

func (a *app) setTerminalRightClick(mode string) {
	a.updateSettings(false, func(s *settings) bool {
		if s.TerminalRightClick == mode {
			return false
		}
		s.TerminalRightClick = mode
		return true
	})
}

func syncedSignal[T comparable](compute func() T) *ui.Signal[T] {
	sig := ui.NewSignal(ui.Untrack(compute))
	ui.Watch(compute, func(v, _ T) {
		sig.Set(v)
	})
	return sig
}

// recordRecentHost 在本机设置里记下最近打开的主机。
func (a *app) recordRecentHost(id string) {
	if id == "" {
		return
	}
	recent := slices.DeleteFunc(slices.Clone(a.local.RecentHosts), func(x string) bool { return x == id })
	recent = append([]string{id}, recent...)
	if len(recent) > maxRecentHosts {
		recent = recent[:maxRecentHosts]
	}
	if slices.Equal(recent, a.local.RecentHosts) {
		return
	}
	next := a.local
	next.RecentHosts = recent
	if err := a.saveLocal(next); err != nil {
		a.notice.Set(locales.SetRecentSaveFailed(err.Error()))
	}
}

// removeRecentHost 从本机最近使用列表里移除已删除的主机。
func (a *app) removeRecentHost(id string) {
	if !slices.Contains(a.local.RecentHosts, id) {
		return
	}
	next := a.local
	next.RecentHosts = slices.DeleteFunc(slices.Clone(a.local.RecentHosts), func(x string) bool { return x == id })
	if err := a.saveLocal(next); err != nil {
		a.notice.Set(locales.SetRecentSaveFailed(err.Error()))
	}
}

// submitChangePassword 在后台修改主密码：要做两次 Argon2id，不能在主线程上执行。
func (a *app) submitChangePassword() {
	p := &a.settingsPanel
	if p.changePwBusy.Peek() {
		return
	}
	if p.newPassword.Peek() != p.confirmPassword.Peek() {
		p.changePwErr.Set(locales.SetPasswordMismatch())
		return
	}
	current, next := p.currentPassword.Peek(), p.newPassword.Peek()
	p.changePwBusy.Set(true)
	p.changePwErr.Set("")
	vctx := a.vaultContext()
	go func() {
		err := a.vault.ChangePassword(current, next)
		a.post(func() {
			p := &a.settingsPanel
			p.changePwBusy.Set(false)
			if !a.vaultOpen() || vctx.Err() != nil || !p.open.Peek() {
				return
			}
			switch {
			case errors.Is(err, vault.ErrWrongPassword):
				p.changePwErr.Set(locales.SetPasswordWrong())
			case err != nil:
				p.changePwErr.Set(err.Error())
			default:
				p.changePwOpen.Set(false)
				p.currentPassword.Set("")
				p.newPassword.Set("")
				p.confirmPassword.Set("")
				p.changePwErr.Set("")
				p.showCurrentPw.Set(false)
				p.showNewPw.Set(false)
				p.showConfirmPw.Set(false)
				a.noteVaultChanged()
				a.toast(ui.Toast{Title: locales.SetPasswordChanged()})
			}
		})
	}()
}

func (a *app) switchSettingsTab(nextTab settingsTab) {
	p := &a.settingsPanel
	prevTab := p.tab.Peek()
	if prevTab == nextTab {
		return
	}
	if prevTab == settingsTabAI {
		a.commitAISettings()
	}
	if prevTab == settingsTabSync {
		a.commitSyncDraft()
	}
	p.tab.Set(nextTab)
	if nextTab == settingsTabAI && p.editingProfileID.Peek() != "" && len(p.aiModels.Peek()) == 0 {
		a.fetchAIModels(false)
	}
}

// settingsDialog 是设置面板。设置主密码面板打开时让位。
func (a *app) settingsDialog() {
	c := ui.Current()
	p := &a.settingsPanel
	size := c.Size()
	maxH := func() float32 {
		if h := size.Get().Height; h > 0 {
			return max(min(h-170, 480), 120)
		}
		return 420
	}

	ui.Watch(p.open.Get, func(cur, prev bool) {
		if cur {
			p.active = true
			return
		}
		if prev && p.active {
			if a.setup.open.Peek() {
				p.open.Set(true)
				p.active = true
				return
			}
			a.closeSettings()
		}
	})

	ui.Show(func() bool {
		return !a.setup.open.Get() && !a.restore.open.Get() && !a.update.sheetOpen.Get()
	}, func() {
		showSheetBase(p.open, []style.Attr{style.Width(688), style.Padding(22)}, func() {
			tabIdx := syncedSignal(func() int { return int(p.tab.Get()) })
			ui.Column().Style(style.Gap(14)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(12)).Children(func() {
					panelTitle("settings", locales.Settings)
					ui.Spacer()
					tabs := configChoice(tabIdx, locales.SetGeneral(), "安全", locales.SetTerminal(), "同步", "AI", "关于")
					tabs.Choice(tabIdx.Peek()).AutoFocus()
					tabs.Key("settingsTab").Style(style.Width(426)).
						OnChange(func() {
							a.switchSettingsTab(settingsTab(tabIdx.Peek()))
						})
				})
				ui.DynamicOn(p.tab.Get, func(tab settingsTab) {
					panelScroll().Key(fmt.Sprintf("settingsScroll:%d", tab)).Style(style.Height(maxH), style.MinHeight(0)).Children(func() {
						ui.Column().Style(style.Gap(11)).Children(func() {
							switch tab {
							case settingsTabGeneral:
								a.settingsGeneralSection()
							case settingsTabSecurity:
								a.settingsSecuritySection()
							case settingsTabSync:
								a.syncSettingsSection()
							case settingsTabAI:
								a.aiSettingsSection()
							case settingsTabAbout:
								a.settingsAboutSection()
							default:
								a.settingsTerminalSection()
							}
						})
					})
				})
				ui.Show(func() bool { return p.err.Get() != "" }, func() {
					ui.Text(p.err).Key("settingsError").Style(style.TextColor(style.Palette.Danger))
				})
				ui.Row().Style(style.Justify(style.End)).Children(func() {
					design.PrimaryButton(locales.Done).Key("settingsClose").Style(style.MinWidth(76)).OnClick(a.closeSettings)
				})
			})
		})
	})
}

func (a *app) settingsGeneralSection() {
	p := &a.settingsPanel
	ui.Form(func() {
		ui.Column().Style(design.ConfigGroup).Children(func() {
			mode := syncedSignal(func() int {
				return max(slices.Index(appearanceModes, a.settingsSig.Get().Appearance), 0)
			})
			ui.Field(locales.SetAppearance(), func() {
				configChoice(mode, locales.FollowSystem(), locales.AppearanceLight(), locales.AppearanceDark()).
					Key("settingsAppearance").
					OnChange(func() {
						p.err.Set("")
						a.setAppearance(appearanceModes[mode.Peek()])
					})
			}).Description(locales.SetAppearanceHint())
		})
		ui.Column().Style(design.ConfigGroup).Children(func() {
			ui.Field(locales.SetSessionRestore(), func() {
				ui.Checkbox(p.restoreSession, locales.SetRestoreOnLaunch()).
					Key("settingsRestoreSession").
					OnChange(func() {
						on := p.restoreSession.Peek()
						next := a.local
						next.DisableRestoreSession = !on
						if next.DisableRestoreSession {
							next.SavedSession = nil
						}
						if err := a.saveLocal(next); err != nil {
							p.err.Set(err.Error())
						}
					})
			}).Description(locales.SetRestoreHint())

			ui.Field("会话日志", func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Checkbox(p.sessionLog, "记录终端输出").
						Key("settingsSessionLog").
						OnChange(func() {
							a.setSessionLog(p.sessionLog.Peek())
						})
					design.Button("选择日志文件夹").Key("settingsLogDir").OnClick(func() {
						a.pickSessionLogDir(false)
					})
					ui.Text(func() string {
						if d := a.localSig.Get().SessionLogDir; d != "" {
							return d
						}
						return "还没有选择"
					}).Style(style.TextColor(style.Palette.TextMuted), style.FontSize(design.TextSmall), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0)).
						TruncateStart().TooltipTruncated()
				})
			}).Description("默认关闭。只记录远程会话的输出，存成纯文本并去掉颜色和控制字符。文件在所选文件夹里，不进保险库。本机终端不记录。")
		})
		ui.Column().Style(design.ConfigGroup).Children(func() {
			defMon := syncedSignal(func() bool { return !a.localSig.Get().DisableDefaultMonitor })
			ui.Field("服务器监控", func() {
				ui.Checkbox(defMon, "新建 SSH 会话时默认开启顶栏监控").
					Key("settingsDefaultMonitor").
					OnChange(func() {
						next := a.local
						next.DisableDefaultMonitor = !defMon.Peek()
						if err := a.saveLocal(next); err != nil {
							p.err.Set(err.Error())
						}
					})
			}).Description("默认开启。每次连接 SSH 服务器都会自动探测并展示 CPU、内存等轻量状态。仅保存在本机。")

			probeOn := syncedSignal(func() bool { return !a.localSig.Get().DisableDistroProbe })
			ui.Field("系统识别", func() {
				ui.Checkbox(probeOn, "首次连接时自动识别操作系统发行版").
					Key("settingsDistroProbe").
					OnChange(func() {
						next := a.local
						next.DisableDistroProbe = !probeOn.Peek()
						if err := a.saveLocal(next); err != nil {
							p.err.Set(err.Error())
						}
					})
			}).Description("连接后会在远端执行一次只读命令读取 /etc/os-release。对审计严格的服务器可关闭此项，改在主机编辑里手动指定。")
		})
	})
}

func (a *app) settingsTerminalSection() {
	p := &a.settingsPanel
	ui.Form(func() {
		ui.Column().Style(design.ConfigGroup).Children(func() {
			sizeIdx := syncedSignal(func() int {
				curSize := a.settingsSig.Get().TerminalFontSize
				if curSize <= 0 {
					curSize = 13
				}
				return indexOr(fontSizes, curSize, 2)
			})
			ui.Field(locales.SetFontSize(), func() {
				configChoice(sizeIdx, fontSizeLabels...).
					Key("settingsFontSize").
					OnChange(func() {
						p.err.Set("")
						a.setTerminalFontSize(fontSizes[sizeIdx.Peek()])
					})
			})

			lhIdx := syncedSignal(func() int {
				curLH := a.settingsSig.Get().TerminalLineHeight
				if curLH <= 0 {
					curLH = 1.15
				}
				return indexOr(lineHeights, curLH, 1)
			})
			ui.Field(locales.SetLineHeight(), func() {
				configChoice(lhIdx, lineHeightLabels...).
					Key("settingsLineHeight").
					OnChange(func() {
						p.err.Set("")
						a.setTerminalLineHeight(lineHeights[lhIdx.Peek()])
					})
			})

			cursorIdx := syncedSignal(func() int {
				return indexOr(cursorStyles, a.settingsSig.Get().TerminalCursor, 0)
			})
			ui.Field(locales.SetCursor(), func() {
				configChoice(cursorIdx, cursorStyleLabels()...).
					Key("settingsCursor").
					OnChange(func() {
						p.err.Set("")
						a.setTerminalCursor(cursorStyles[cursorIdx.Peek()])
					})
			})

			scrollIdx := syncedSignal(func() int {
				curScroll := a.settingsSig.Get().TerminalScrollbackMB
				if curScroll <= 0 {
					curScroll = 10
				}
				return indexOr(scrollbackMB, curScroll, 1)
			})
			ui.Field(locales.SetScrollback(), func() {
				configChoice(scrollIdx, scrollbackLabels...).
					Key("settingsScrollback").
					OnChange(func() {
						p.err.Set("")
						a.setTerminalScrollbackMB(scrollbackMB[scrollIdx.Peek()])
					})
			}).Description(locales.SetScrollbackHint())
		})
		ui.Column().Style(design.ConfigGroup).Children(func() {
			copyOnSelect := syncedSignal(func() bool { return a.settingsSig.Get().TerminalCopyOnSelect })
			ui.Field("鼠标选中", func() {
				ui.Checkbox(copyOnSelect, "选中文本时自动复制到剪贴板").
					Key("settingsCopyOnSelect").
					OnChange(func() {
						p.err.Set("")
						a.setTerminalCopyOnSelect(copyOnSelect.Peek())
					})
			}).Description("开启后，在终端里鼠标拖选文字松开即自动复制；同时也会更新 AI 的“最近复制”上下文。")

			rightClickIdx := syncedSignal(func() int {
				return indexOr(rightClickModes, a.settingsSig.Get().TerminalRightClick, 0)
			})
			ui.Field("右键点击行为", func() {
				configChoice(rightClickIdx, rightClickModeLabels()...).
					Key("settingsRightClick").
					OnChange(func() {
						p.err.Set("")
						a.setTerminalRightClick(rightClickModes[rightClickIdx.Peek()])
					})
			}).Description("选择“右键菜单”可进行复制、粘贴等操作；更改后已打开的终端立即生效。")
		})
		ui.Column().Style(design.ConfigGroup).Children(func() {
			darkThemeIdx := syncedSignal(func() int {
				return indexOr(popularDarkThemes, a.settingsSig.Get().TerminalThemeDark, 0)
			})
			ui.Field(locales.SetDarkTheme(), func() {
				configChoice(darkThemeIdx, popularDarkThemeLabels()...).
					Key("settingsDarkTheme").
					OnChange(func() {
						p.err.Set("")
						a.setTerminalThemeDark(popularDarkThemes[darkThemeIdx.Peek()])
					})
			}).Description(func() string { return themeNote(a.settingsSig.Get().TerminalThemeDark) })

			lightThemeIdx := syncedSignal(func() int {
				return indexOr(popularLightThemes, a.settingsSig.Get().TerminalThemeLight, 0)
			})
			ui.Field(locales.SetLightTheme(), func() {
				configChoice(lightThemeIdx, popularLightThemeLabels()...).
					Key("settingsLightTheme").
					OnChange(func() {
						p.err.Set("")
						a.setTerminalThemeLight(popularLightThemes[lightThemeIdx.Peek()])
					})
			}).Description(func() string { return themeNote(a.settingsSig.Get().TerminalThemeLight) })
		})
	})
}

func (a *app) closeSettings() {
	p := &a.settingsPanel
	if !p.active && !p.open.Peek() {
		return
	}
	if a.aiFetchTimer != nil {
		a.aiFetchTimer.Stop()
		a.aiFetchTimer = nil
	}
	a.commitAISettings()
	a.commitSyncDraft()
	if a.setup.open.Peek() {
		p.open.Set(true)
		p.active = true
		prevThen := a.setup.then
		a.setup.then = func() {
			if prevThen != nil {
				prevThen()
			}
			if a.settingsPanel.err.Peek() == "" {
				a.aiFetchSeq++
				a.clearBackupState()
				a.settingsPanel.reset()
			}
		}
		return
	}
	a.aiFetchSeq++
	a.clearBackupState()
	p.active = false
	p.reset()
}

func (a *app) clearBackupState() {
	p := &a.settingsPanel
	p.backupPromptOpen.Set(false)
	p.backupPassword.Set("")
	p.showBackupPw.Set(false)
	p.backupBusy.Set(false)
	p.backupErr.Set("")
	p.backupVault = nil
}

// settingsSecuritySection 是设置里的“安全”页：自动锁定、设备记住密钥、修改主密码、已知主机、加密备份与恢复。
func (a *app) settingsSecuritySection() {
	p := &a.settingsPanel
	autoLockIdx := syncedSignal(func() int {
		idx := slices.Index(autoLockChoices, a.localSig.Get().AutoLockMinutes)
		if idx < 0 {
			return 0
		}
		return idx
	})
	ui.Column().Style(design.ConfigGroup).Children(func() {
		ui.Field(locales.SetAutoLock(), func() {
			configChoice(autoLockIdx, locales.SetNever(), locales.SetLock5Min(), locales.SetLock15Min(), locales.SetLock30Min(), locales.SetLock1Hour()).
				Key("settingsAutoLock").
				OnChange(func() {
					next := a.local
					next.AutoLockMinutes = autoLockChoices[autoLockIdx.Peek()]
					if err := a.saveLocal(next); err != nil {
						p.err.Set(err.Error())
					}
				})
		}).Description(locales.SetAutoLockHint())

		ui.DynamicOn(func() bool {
			_ = a.vaultLocked.Get()
			return a.vault != nil && a.vault.State() != vault.Unprotected
		}, func(protected bool) {
			if !protected {
				return
			}
			if a.deviceAvailable() {
				ui.Field(locales.SetRememberMasterPassword(), func() {
					ui.Checkbox(p.rememberDevice, locales.SetRememberOnDevice()).
						Key("settingsRemember").
						OnChange(func() {
							rem := p.rememberDevice.Peek()
							a.rememberOnDevice(rem)
							if rem {
								a.toast(ui.Toast{Title: locales.SetRemembered()})
							} else {
								a.toast(ui.Toast{Title: locales.SetRememberCleared()})
							}
						})
				}).Description(locales.SetRememberHint())
			}

			ui.Show(func() bool { return !p.changePwOpen.Get() }, func() {
				ui.Row().Children(func() {
					design.Button(locales.SetChangeMasterPassword()).Key("settingsOpenChangePw").OnClick(func() {
						p.currentPassword.Set("")
						p.newPassword.Set("")
						p.confirmPassword.Set("")
						p.showCurrentPw.Set(false)
						p.showNewPw.Set(false)
						p.showConfirmPw.Set(false)
						p.changePwErr.Set("")
						p.changePwOpen.Set(true)
					})
				})
			}, func() {
				form := ui.Column().Key("settingsChangePwForm").Style(style.Gap(10), style.Padding(12), style.Radius(design.RadiusRow), style.Background(design.ColorHover))
				form.Children(func() {
					ui.Text(locales.SetChangeMasterPasswordTitle).Style(style.FontWeight(600))
					ui.Field(locales.SetCurrentMasterPassword(), func() {
						passwordInput("settingsCurrentPw", locales.SetCurrentMasterPassword(), p.currentPassword, p.showCurrentPw, func(el *ui.TextInputElement) {
							el.OnSubmit(a.submitChangePassword).AutoFocus()
						})
					})
					ui.Field(locales.SetNewMasterPassword(), func() {
						passwordInput("settingsNewPw", locales.SetNewMasterPassword(), p.newPassword, p.showNewPw, func(el *ui.TextInputElement) {
							el.OnSubmit(a.submitChangePassword)
						})
					}).Description(locales.PasswordMin(vault.MinPasswordLength))
					ui.Field(locales.SetConfirmMasterPassword(), func() {
						passwordInput("settingsConfirmPw", locales.SetConfirmMasterPassword(), p.confirmPassword, p.showConfirmPw, func(el *ui.TextInputElement) {
							el.OnSubmit(a.submitChangePassword)
						})
					})
					ui.Show(func() bool { return p.changePwErr.Get() != "" }, func() {
						ui.Text(p.changePwErr).Key("settingsChangePwError").Style(style.TextColor(design.ColorDanger), style.FontSize(design.TextSmall))
					})
					ui.Row().Style(style.Justify(style.End), style.Gap(8)).Children(func() {
						design.Button(locales.Cancel).Key("settingsCancelPw").OnClick(func() {
							p.changePwOpen.Set(false)
							p.currentPassword.Set("")
							p.newPassword.Set("")
							p.confirmPassword.Set("")
							p.showCurrentPw.Set(false)
							p.showNewPw.Set(false)
							p.showConfirmPw.Set(false)
							p.changePwErr.Set("")
						})
						loadingButton("settingsSavePw", func() string {
							if p.changePwBusy.Get() {
								return locales.SetSaving()
							}
							return locales.SetSaveNewPassword()
						}, true, p.changePwBusy, a.submitChangePassword)
					})
				})
				form.ScrollIntoView(ui.ScrollIntoViewOptions{})
			})
		})

	})
	ui.Column().Style(design.ConfigGroup).Children(a.vaultBackupSection)
	known := ui.Column().Style(design.ConfigGroup).Children(a.knownHostsSection)
	if p.revealKnown {
		p.revealKnown = false
		known.ScrollIntoView(ui.ScrollIntoViewOptions{Align: style.Start, NearestContainer: true})
	}
}

func (a *app) vaultBackupSection() {
	p := &a.settingsPanel

	ui.Field(locales.SetBackupTitle(), func() {
		ui.Row().Style(style.Gap(8)).Children(func() {
			design.Button(locales.SetBackupExport).Key("settingsBackupExport").Disabled(p.backupBusy).OnClick(a.exportVaultBackup)
			design.Button(locales.SetBackupRestore).Key("settingsBackupRestore").Disabled(p.backupBusy).OnClick(a.startRestoreBackup)
		})
	}).Description(locales.SetBackupDesc())

	ui.Show(p.backupPromptOpen, func() {
		form := ui.Column().Key("settingsBackupPrompt").Style(style.Gap(10), style.Padding(12), style.Radius(design.RadiusRow), style.Background(design.ColorHover))
		form.Children(func() {
			ui.Text(locales.SetBackupEnterPassword).Style(style.FontWeight(600))
			ui.Text(locales.SetBackupOtherVaultHint).
				Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted))
			ui.Field(locales.SetBackupPassword(), func() {
				passwordInput("settingsBackupPw", locales.SetBackupPassword(), p.backupPassword, p.showBackupPw, func(el *ui.TextInputElement) {
					el.OnSubmit(a.submitBackupPassword).AutoFocus()
				})
			})
			ui.Show(func() bool { return p.backupErr.Get() != "" }, func() {
				ui.Text(p.backupErr).Key("settingsBackupError").Style(style.TextColor(design.ColorDanger), style.FontSize(design.TextSmall))
			})
			ui.Row().Style(style.Justify(style.End), style.Gap(8)).Children(func() {
				design.Button(locales.Cancel).Key("settingsBackupCancel").Disabled(p.backupBusy).OnClick(a.clearBackupState)
				loadingButton("settingsBackupSubmit", func() string {
					if p.backupBusy.Get() {
						return locales.SheetUnlocking()
					}
					return locales.SetBackupUnlockMerge()
				}, true, p.backupBusy, a.submitBackupPassword)
			})
		})
		form.ScrollIntoView(ui.ScrollIntoViewOptions{})
		ui.Watch(p.backupErr.Get, func(err, _ string) {
			if err != "" {
				form.ScrollIntoView(ui.ScrollIntoViewOptions{})
			}
		})
	})
}

func (a *app) exportVaultBackup() {
	if a.vault == nil {
		return
	}
	if a.vault.State() == vault.Unprotected {
		a.requireProtection(a.exportVaultBackup)
		return
	}
	if a.vault.State() == vault.Locked || a.chooseSavePath == nil {
		return
	}
	p := &a.settingsPanel
	p.err.Set("")
	defaultName := fmt.Sprintf("serval-backup-%s.json", time.Now().Format("20060102"))
	savePath, err := a.chooseSavePath(defaultName)
	if err != nil {
		p.err.Set("无法打开保存对话框：" + err.Error())
		return
	}
	if savePath == "" {
		return
	}
	data, err := a.vault.Bytes()
	if err != nil {
		p.err.Set("导出备份失败：" + err.Error())
		return
	}
	if err := os.MkdirAll(filepath.Dir(savePath), 0o700); err != nil {
		p.err.Set("导出备份失败：" + err.Error())
		return
	}
	if err := writePrivateFile(savePath, data); err != nil {
		p.err.Set("导出备份失败：" + err.Error())
		return
	}
	a.toast(ui.Toast{Title: locales.SetBackupExported(), Description: filepath.Base(savePath)})
}

func (a *app) startRestoreBackup() {
	p := &a.settingsPanel
	if p.backupBusy.Peek() || a.vault == nil || a.chooseBackupFile == nil {
		return
	}
	p.err.Set("")
	backupPath, err := a.chooseBackupFile()
	if err != nil {
		p.err.Set("选择备份文件失败：" + err.Error())
		return
	}
	if backupPath == "" {
		return
	}
	raw, err := os.ReadFile(backupPath)
	if err != nil {
		p.err.Set("读取备份文件失败：" + err.Error())
		return
	}
	bv, err := openVaultBytes(raw)
	if err != nil {
		p.err.Set(err.Error())
		return
	}

	if a.vault.Empty() {
		if err := a.vault.Adopt(raw); err != nil {
			p.err.Set(err.Error())
			return
		}
		a.clearBackupState()
		a.settingsPanel.reset()
		a.hosts, a.keys, a.proxies, a.snippets, a.forwards = nil, nil, nil, nil, nil
		a.settings = settings{}
		a.emitVaultData()
		if a.vault.State() == vault.Locked {
			a.unlock.reset(a.deviceAvailable())
			a.toast(ui.Toast{Title: locales.SetBackupImported(), Description: locales.SetBackupUnlockHint()})
			return
		}
		a.reload()
		a.noteVaultChanged()
		a.toast(ui.Toast{Title: locales.SetBackupRestored()})
		return
	}

	if bv.ID() == a.vault.ID() {
		changed, err := a.vault.Merge(raw)
		if err == nil {
			a.clearBackupState()
			if changed {
				a.reload()
				a.noteVaultChanged()
				a.toast(ui.Toast{Title: locales.SetBackupMergedSame()})
			} else {
				a.toast(ui.Toast{Title: locales.SetBackupAlreadyUpToDate()})
			}
			return
		}
		if !strings.Contains(err.Error(), "不是同一把保险库密钥") {
			p.err.Set(err.Error())
			return
		}
	}

	if bv.State() == vault.Unlocked {
		a.applyBackupRecords(bv)
		return
	}

	p.backupPassword.Set("")
	p.showBackupPw.Set(false)
	p.backupBusy.Set(false)
	p.backupErr.Set("")
	p.backupVault = bv
	p.backupPromptOpen.Set(true)
}

// submitBackupPassword 在后台用 Argon2id 解锁另一个保险库的备份文件，避免阻塞主线程。
func (a *app) submitBackupPassword() {
	p := &a.settingsPanel
	if p.backupBusy.Peek() || p.backupVault == nil {
		return
	}
	pw := p.backupPassword.Peek()
	bv := p.backupVault
	p.backupBusy.Set(true)
	p.backupErr.Set("")
	go func() {
		err := bv.Unlock(pw)
		a.post(func() {
			p := &a.settingsPanel
			if !p.open.Peek() || !p.backupPromptOpen.Peek() || p.backupVault != bv {
				return
			}
			p.backupBusy.Set(false)
			if err != nil {
				if errors.Is(err, vault.ErrWrongPassword) {
					p.backupErr.Set(locales.SetBackupWrongPassword())
				} else {
					p.backupErr.Set(err.Error())
				}
				return
			}
			p.backupPassword.Set("")
			p.showBackupPw.Set(false)
			a.applyBackupRecords(bv)
		})
	}()
}

func (a *app) applyBackupRecords(bv *vault.Vault) {
	if bv == nil || a.vault == nil {
		return
	}
	var (
		bHosts      []hosts.Host
		bKeys       []keys.Key
		bProxies    []hosts.Proxy
		bForwards   []hosts.Forward
		bSnippets   []snippet
		bKnownHosts []knownHost
		bAIChats    []aiChatRecord
	)
	for _, fn := range []func() error{
		func() error { return decodeAll(bv, kindHost, &bHosts) },
		func() error { return decodeAll(bv, kindKey, &bKeys) },
		func() error { return decodeAll(bv, kindProxy, &bProxies) },
		func() error { return decodeAll(bv, kindForward, &bForwards) },
		func() error { return decodeAll(bv, kindSnippet, &bSnippets) },
		func() error { return decodeAll(bv, kindKnownHost, &bKnownHosts) },
		func() error { return decodeAll(bv, kindAIChat, &bAIChats) },
	} {
		if err := fn(); err != nil {
			a.settingsPanel.backupErr.Set(err.Error())
			a.settingsPanel.err.Set(err.Error())
			return
		}
	}

	var changes []vault.Change
	hasSecrets := false

	usedKeyNames := make(map[string]bool, len(a.keys))
	for _, k := range a.keys {
		usedKeyNames[k.Name] = true
	}
	for _, k := range bKeys {
		if _, exists := a.keyByID(k.ID); exists {
			continue
		}
		k.Name = uniqueImportedName(k.Name, usedKeyNames)
		if k.PrivateKey != "" || k.Passphrase != "" {
			hasSecrets = true
		}
		changes = append(changes, keyChange(k))
	}

	usedProxyNames := make(map[string]bool, len(a.proxies))
	for _, px := range a.proxies {
		usedProxyNames[px.Name] = true
	}
	for _, px := range bProxies {
		if _, exists := a.proxyByID(px.ID); exists {
			continue
		}
		px.Name = uniqueImportedName(px.Name, usedProxyNames)
		if px.Password != "" {
			hasSecrets = true
		}
		changes = append(changes, proxyChange(px))
	}

	usedHostNames := make(map[string]bool, len(a.hosts))
	for _, h := range a.hosts {
		usedHostNames[h.Name] = true
	}
	for _, h := range bHosts {
		if _, exists := a.hostByID(h.ID); exists {
			continue
		}
		h.Name = uniqueImportedName(h.Name, usedHostNames)
		if h.Password != "" || h.TOTPSecret != "" {
			hasSecrets = true
		}
		changes = append(changes, hostChange(h))
	}

	for _, fw := range bForwards {
		if slices.ContainsFunc(a.forwards, func(x hosts.Forward) bool { return x.ID == fw.ID }) {
			continue
		}
		changes = append(changes, forwardChange(fw))
	}

	usedSnippetNames := make(map[string]bool, len(a.snippets))
	for _, sn := range a.snippets {
		usedSnippetNames[sn.Name] = true
	}
	for _, sn := range bSnippets {
		if _, exists := a.snippetByID(sn.ID); exists {
			continue
		}
		sn.Name = uniqueImportedName(sn.Name, usedSnippetNames)
		hasSecrets = true
		changes = append(changes, snippetChange(sn))
	}

	for _, kh := range bKnownHosts {
		id := knownHostID(kh.Host)
		if _, ok, _ := a.vault.Get(id); ok {
			continue
		}
		ch, err := vault.JSONChange(kindKnownHost, id, kh)
		if err != nil {
			a.settingsPanel.backupErr.Set(err.Error())
			a.settingsPanel.err.Set(err.Error())
			return
		}
		changes = append(changes, ch)
	}

	var aiChatChanges []vault.Change
	for _, ch := range bAIChats {
		if ch.ID == "" || slices.ContainsFunc(a.aiChats, func(x aiChatRecord) bool { return x.ID == ch.ID }) {
			continue
		}
		hasSecrets = true
		aiChatChanges = append(aiChatChanges, aiChatChange(ch))
	}

	if _, hasSettings, _ := a.vault.Get(settingsID); !hasSettings {
		var bs settings
		if err := decodeSettings(bv, &bs); err == nil && hasNonEmptySettings(bs) {
			if bs.AIKey != "" || slices.ContainsFunc(bs.AIProfiles, func(pr aiProfile) bool { return pr.APIKey != "" }) {
				hasSecrets = true
			}
			changes = append(changes, settingsChange(bs))
		}
	}

	totalNew := len(changes) + len(aiChatChanges)
	if totalNew == 0 {
		a.clearBackupState()
		a.toast(ui.Toast{Title: locales.SetBackupNothingToAdd()})
		return
	}

	if hasSecrets && a.vault.State() == vault.Unprotected {
		a.requireProtection(func() { a.applyBackupRecords(bv) })
		return
	}

	if len(aiChatChanges) > 0 {
		a.syncAIVaultState()
		if a.aiVault != nil && a.aiVault.State() == vault.Unlocked {
			if err := a.aiVault.Apply(aiChatChanges); err != nil {
				a.settingsPanel.backupErr.Set(err.Error())
				a.settingsPanel.err.Set(err.Error())
				return
			}
			a.noteAIVaultChanged()
		}
	}
	if len(changes) > 0 {
		if err := a.apply(changes...); err != nil {
			a.settingsPanel.backupErr.Set(err.Error())
			a.settingsPanel.err.Set(err.Error())
			return
		}
	} else {
		a.reload()
	}
	a.clearBackupState()
	a.toast(ui.Toast{Title: locales.SetBackupMergedCount(totalNew)})
}

func uniqueImportedName(name string, used map[string]bool) string {
	if name == "" || !used[name] {
		used[name] = true
		return name
	}
	candidate := name + " (备份)"
	for i := 2; used[candidate]; i++ {
		candidate = fmt.Sprintf("%s (备份 %d)", name, i)
	}
	used[candidate] = true
	return candidate
}

func hasNonEmptySettings(s settings) bool {
	return s.Appearance != "" || s.TerminalFontFamily != "" || s.TerminalFontSize != 0 ||
		s.TerminalLineHeight != 0 || s.TerminalCursor != "" || s.TerminalScrollbackMB != 0 ||
		s.TerminalThemeLight != "" || s.TerminalThemeDark != "" || s.TerminalCopyOnSelect ||
		s.TerminalRightClick != "" || s.AIBaseURL != "" || s.AIModel != "" || s.AIKey != "" ||
		len(s.AIProfiles) > 0 || len(s.CustomGroups) > 0
}

func openVaultBytes(raw []byte) (*vault.Vault, error) {
	dir, err := os.MkdirTemp("", "serval-backup-*")
	if err != nil {
		return nil, fmt.Errorf("无法读取备份文件: %w", err)
	}
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "vault.json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		return nil, fmt.Errorf("无法读取备份文件: %w", err)
	}
	bv, err := vault.Open(p, "backup")
	if err != nil {
		return nil, err
	}
	if bv.ID() == "" {
		return nil, errors.New("备份文件格式无效或已损坏")
	}
	return bv, nil
}

var (
	syncKindOptions = []string{"WebDAV", "S3 兼容存储"}
	webdavVendors   = []string{"自定义", "坚果云", "Nextcloud", "群晖 NAS"}
	s3Vendors       = []string{"AWS S3", "MinIO", "Cloudflare R2", "阿里云 OSS", "腾讯云 COS", "华为云 OBS", "S3 兼容服务（自定义）"}
)

// syncSettingsSection 是设置里的“同步”页。
func (a *app) syncSettingsSection() {
	p := &a.settingsPanel
	clearProbe := func() {
		p.probeMsg.Set("")
		p.probeOK.Set(false)
	}

	ui.Form(func() {
		ui.Field("同步方式", func() {
			ui.Select(p.syncKind, syncKindOptions).Key("syncKind").OnChange(func() {
				clearProbe()
			})
		})

		ui.DynamicOn(func() bool { return p.syncKind.Get() == "S3 兼容存储" }, func(isS3 bool) {
			if isS3 {
				a.s3ConfigFields(s3FieldKeys{
					vendor:   "s3Vendor",
					region:   "s3Region",
					bucket:   "s3Bucket",
					accessID: "s3AccessID",
					secret:   "s3Secret",
					endpoint: "s3Endpoint",
					subDir:   "syncSubDir",
				}, p.syncVendor, &p.lastS3Vendor, &p.lastS3Endpoint,
					p.s3Region, p.s3Bucket, p.s3AccessID, p.s3Secret, p.showS3Secret, p.s3Endpoint, p.syncSubDir,
					p.showSyncGuide, "留空则保持现有密钥", clearProbe)
			} else {
				a.webdavConfigFields(webdavFieldKeys{
					vendor:   "webdavVendor",
					server:   "webdavServer",
					user:     "webdavUser",
					password: "webdavPassword",
					subDir:   "syncSubDir",
				}, p.syncVendor, p.webdavServer, p.webdavUser, p.webdavPassword, p.showSyncPassword, p.syncSubDir,
					p.showSyncGuide, "应用密码（坚果云请使用“第三方应用密码”）", "默认 serval", true, clearProbe)
			}
		})

	}).Style(design.ConfigGroup)
	ui.Column().Style(design.ConfigGroup).Children(func() {
		ui.Checkbox(p.syncOn, "自动同步").Key("syncEnabled")
		ui.Text(func() string {
			_ = a.hostsSig.Get()
			_ = a.keysSig.Get()
			_ = a.proxiesSig.Get()
			_ = a.forwardsSig.Get()
			_ = a.snippetsSig.Get()
			_ = a.settingsSig.Get()
			if a.vault != nil && a.vault.Empty() {
				return "这台设备还没有数据。要下载另一台设备上的保险库，用侧栏的“从同步恢复”。"
			}
			return "开启后，每次修改或启动解锁时都会自动合并与同步。"
		}).Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted))

		ui.Row().Style(style.Gap(8)).Children(func() {
			loadingButton("syncTest", func() string {
				if p.probeBusy.Get() {
					return "正在测试连接"
				}
				return "测试连接"
			}, false, p.probeBusy, a.testSyncFromPanel)
			design.PrimaryButton("保存配置").Key("syncSave").OnClick(a.saveSyncSettings)
			ui.Show(func() bool {
				l := a.localSig.Get()
				return l.SyncOn || l.SyncURL != ""
			}, func() {
				design.Button("清除配置").Key("syncClear").OnClick(func() {
					p.syncOn.Set(false)
					p.syncURL.Set("")
					p.syncUser.Set("")
					p.syncPassword.Set("")
					p.webdavServer.Set("")
					p.webdavUser.Set("")
					p.webdavPassword.Set("")
					p.s3Bucket.Set("")
					p.s3AccessID.Set("")
					p.s3Secret.Set("")
					p.s3Endpoint.Set("")
					p.showSyncPassword.Set(false)
					p.showS3Secret.Set(false)
					clearProbe()
					_ = a.configureSync("", "", "", false)
					a.toast(ui.Toast{Title: "已清除同步配置"})
				})
			})
		})

		ui.Show(func() bool { return p.probeMsg.Get() != "" }, func() {
			ui.Text(p.probeMsg).Key("syncProbe").Style(style.FontSize(design.TextSmall), style.TextColor(func() style.Color {
				if p.probeOK.Get() {
					return design.ColorLive
				}
				return design.ColorDanger
			})).Selectable()
		})
		ui.DynamicOn(func() int {
			_ = a.syncRev.Get()
			if a.syncing {
				return 1
			}
			if !a.lastSync.IsZero() {
				return 2
			}
			return 0
		}, func(st int) {
			switch st {
			case 1:
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					loading.Arc(loading.Options{Size: 12, Color: style.Palette.Accent}).Label("正在同步").Style(style.NoShrink(true))
					ui.Text("正在同步…").Key("syncProgress").Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted))
				})
			case 2:
				ui.Text(func() string {
					_ = a.syncRev.Get()
					return "上次同步 " + formatSyncTime(a.lastSync)
				}).Key("syncLast").Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted))
			}
		})
		ui.Show(func() bool {
			_ = a.syncRev.Get()
			return a.syncErr != ""
		}, func() {
			ui.Text(func() string {
				_ = a.syncRev.Get()
				return a.syncErr
			}).Key("syncError").Style(style.FontSize(design.TextSmall), style.TextColor(design.ColorDanger)).Selectable()
			ui.Show(func() bool {
				_ = a.syncRev.Get()
				_ = a.hostsSig.Get()
				return a.syncDifferentVault && a.vault != nil && !a.vault.Empty()
			}, func() {
				design.Button("用本机覆盖远端").Key("syncOverwriteBtn").OnClick(func() {
					a.syncOverwriteAsk = true
					a.emitSync()
				})
			})
		})

		ui.Show(func() bool {
			l := a.localSig.Get()
			return l.SyncOn && strings.TrimSpace(l.SyncURL) != ""
		}, func() {
			ui.Row().Style(style.Gap(10), style.Align(style.Center)).Children(func() {
				design.PrimaryButton("立即同步").Key("syncNowBtn").Disabled(func() bool {
					_ = a.syncRev.Get()
					return a.syncing
				}).OnClick(func() {
					a.syncNow(true)
				})
				ui.Text("基于记录版本自动与远端双向合并同步").Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted))
			})
		})

	})
	ui.Column().Style(design.ConfigGroup, style.Gap(4)).Children(func() {
		syncAI := syncedSignal(func() bool { return a.localSig.Get().SyncAIChats })
		ui.Checkbox(syncAI, "同步 AI 会话历史（独立加密分片）").Key("syncAIChatsToggle").OnChange(func() {
			on := syncAI.Peek()
			next := a.local
			next.SyncAIChats = on
			_ = a.saveLocal(next)
			if on && a.vaultOpen() {
				a.exportSyncDir()
				if a.syncConfigured() {
					a.syncNow(false)
				}
			}
		})
		ui.Text("AI 对话加密保存在独立的 aichat.vault.json 中；开启后随云同步与同步文件夹双向合并，关闭时仅在本机加密保存。").
			Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted))
	})

	ui.Column().Style(design.ConfigGroup).Children(func() {
		// 本地同步文件夹（独立解耦，用于本地离线/云盘同步备份）
		ui.Field("本地同步文件夹", func() {
			ui.Text(func() string {
				if d := a.localSig.Get().SyncDir; d != "" {
					return d
				}
				return "未选择文件夹"
			}).Key("syncDirPath").Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…")).
				TruncateStart().TooltipTruncated()
		}).Description("将加密的保险库镜像保存至 iCloud Drive、Dropbox 或 Syncthing 文件夹。与云同步独立运作。")
		ui.Row().Style(style.Gap(8)).Children(func() {
			design.Button("选择同步文件夹").Key("syncDirChoose").OnClick(a.chooseSyncDir)
			ui.Show(func() bool { return a.localSig.Get().SyncDir != "" }, func() {
				design.Button("停止使用此文件夹").Key("syncDirStop").OnClick(func() {
					if err := a.setSyncDir(""); err != nil {
						p.err.Set(err.Error())
					}
				})
			})
		})
	})
}

func (a *app) knownHostsSection() {
	filter := ui.NewSignal("")
	ui.Field(locales.KnownHosts(), func() {
		ui.Dynamic(func() {
			known, err := a.knownHostsList()
			if err != nil {
				ui.Text(locales.SetKnownHostsLoadFailed(err.Error())).Style(style.FontSize(design.TextSmall), style.TextColor(design.ColorDanger))
				return
			}
			if len(known) == 0 {
				ui.Text(locales.SetKnownHostsEmpty).
					Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted))
				return
			}
			ui.Show(func() bool { return filter.Get() != "" || len(known) > 5 }, func() {
				ui.SearchField(filter).Placeholder("按主机名、地址或端口筛选").Key("knownFilter").Label("筛选已知主机")
			})
			matches := ui.NewMemoFunc(func() []knownHost {
				q := strings.ToLower(strings.TrimSpace(filter.Get()))
				if q == "" {
					return known
				}
				var rows []knownHost
				for _, k := range known {
					if strings.Contains(strings.ToLower(k.Host), q) {
						rows = append(rows, k)
					}
				}
				return rows
			}, nil)
			ui.Show(func() bool { return len(matches.Get()) == 0 }, func() {
				ui.Text("没有匹配的已知主机").Style(design.TextMutedStyle, design.TextSmallStyle)
			})
			ui.Column().Children(func() {
				ui.For(matches, func(k knownHost) string { return k.Host }, a.knownHostRow)
			})
		})
	}).Description(locales.SetKnownHostsHint())
}

func (a *app) knownHostRow(k knownHost) {
	host := k.Host
	ui.Row().Key("known:"+host).Style(style.Padding(9, 4), style.Gap(10), style.Align(style.Center), style.BorderWidth(0, 0, 1, 0), style.BorderColor(design.ColorHairline), style.Hover(style.Background(design.ColorHover))).Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(host).Style(style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"), style.MinWidth(0), style.Grow(1)).TooltipTruncated()
				if !k.Added.IsZero() {
					ui.Text(k.Added.Local().Format("2006-01-02 15:04")).
						Style(style.FontSize(design.TextSmall), style.TextColor(design.ColorTextFaint), style.FontFeatures("tnum"), style.NoShrink(true))
				}
			})
			for _, sum := range k.KeySummaries() {
				ui.Text(sum).Style(style.Font(design.FontTerminal), style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…")).TooltipTruncated().Selectable()
			}
		})
		design.Button(locales.Delete).Key("knownDelete:"+host).Tooltip("删除已知主机 "+host).Style(style.NoShrink(true), style.Height(26), style.Padding(0, 9), style.TextColor(design.ColorDanger), style.Background(style.Transparent), style.BorderWidth(0), style.Hover(style.Background(design.ColorDangerSoft))).OnClick(func() {
			a.deleteKnownHost(host)
		})
	})
}

// themeNote 是终端配色字段的说明。保存的配色在本机找不到时（例如另一台设备上的新版本选了
// 这个版本没有的主题）要说清楚正在用默认配色，而不是静默地没有效果。
func themeNote(name string) string {
	if name == "" {
		return ""
	}
	if _, err := terminal.GhosttyTheme(name); err != nil {
		return locales.SetThemeMissing(name)
	}
	return ""
}

type aiPreset struct {
	ID      string
	Name    string
	Short   string
	BaseURL string
}

var aiPresets = []aiPreset{
	{ID: "openai", Name: "OpenAI", Short: "OA", BaseURL: "https://api.openai.com/v1"},
	{ID: "anthropic", Name: "Claude (Anthropic)", Short: "CL", BaseURL: "https://api.anthropic.com/v1"},
	{ID: "deepseek", Name: "DeepSeek", Short: "DS", BaseURL: "https://api.deepseek.com/v1"},
	{ID: "qwen", Name: "通义千问", Short: "QW", BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1"},
	{ID: "kimi", Name: "Kimi", Short: "KM", BaseURL: "https://api.moonshot.cn/v1"},
	{ID: "google", Name: "Google", Short: "GG", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai"},
	{ID: "minimax", Name: "MiniMax", Short: "MM", BaseURL: "https://api.minimaxi.com/v1"},
	{ID: "ollama", Name: "Ollama", Short: "OL", BaseURL: "http://localhost:11434/v1"},
	{ID: "openrouter", Name: "OpenRouter", Short: "OR", BaseURL: "https://openrouter.ai/api/v1"},
	{ID: "zhipu", Name: "智谱 GLM", Short: "ZP", BaseURL: "https://open.bigmodel.cn/api/paas/v4"},
	{ID: "doubao", Name: "豆包", Short: "DB", BaseURL: "https://ark.cn-beijing.volces.com/api/v3"},
	{ID: "mimo", Name: "小米 MiMo", Short: "MI", BaseURL: "https://api.xiaomimimo.com/v1"},
	{ID: "custom", Name: "自定义", Short: "AI", BaseURL: ""},
}

func aiPresetByID(id string) (aiPreset, bool) {
	for _, pr := range aiPresets {
		if pr.ID == id {
			return pr, true
		}
	}
	return aiPreset{}, false
}

func providerIDFor(name, baseURL string) string {
	lowURL := strings.ToLower(strings.TrimSpace(baseURL))
	switch {
	case strings.Contains(lowURL, "anthropic"):
		return "anthropic"
	case strings.Contains(lowURL, "deepseek"):
		return "deepseek"
	case strings.Contains(lowURL, "dashscope") || strings.Contains(lowURL, "aliyuncs"):
		return "qwen"
	case strings.Contains(lowURL, "moonshot"):
		return "kimi"
	case strings.Contains(lowURL, "generativelanguage.googleapis.com"):
		return "google"
	case strings.Contains(lowURL, "minimax"):
		return "minimax"
	case strings.Contains(lowURL, ":11434") || strings.Contains(lowURL, "ollama"):
		return "ollama"
	case strings.Contains(lowURL, "openrouter"):
		return "openrouter"
	case strings.Contains(lowURL, "bigmodel"):
		return "zhipu"
	case strings.Contains(lowURL, "volces"):
		return "doubao"
	case strings.Contains(lowURL, "xiaomimimo"):
		return "mimo"
	case strings.Contains(lowURL, "openai"):
		return "openai"
	}
	lowName := strings.ToLower(strings.TrimSpace(name))
	switch lowName {
	case "deepseek":
		return "deepseek"
	case "anthropic", "claude", "claude (anthropic)":
		return "anthropic"
	case "openai":
		return "openai"
	case "通义千问", "qwen":
		return "qwen"
	case "kimi", "moonshot":
		return "kimi"
	case "google", "google ai", "google gemini", "gemini":
		return "google"
	case "minimax":
		return "minimax"
	case "ollama":
		return "ollama"
	case "openrouter":
		return "openrouter"
	case "智谱 glm", "智谱", "zhipu":
		return "zhipu"
	case "豆包", "doubao":
		return "doubao"
	case "小米 mimo", "mimo":
		return "mimo"
	default:
		return "custom"
	}
}

func inferAIProviderName(baseURL string) string {
	if id := providerIDFor("", baseURL); id != "custom" {
		if pr, ok := aiPresetByID(id); ok {
			return pr.Name
		}
	}
	return "自定义"
}

func providerShortLabel(prof aiProfile) string {
	if pr, ok := aiPresetByID(prof.ID); ok && pr.Short != "" {
		return pr.Short
	}
	pid := providerIDFor(prof.Name, prof.BaseURL)
	if pr, ok := aiPresetByID(pid); ok && pr.Short != "" {
		return pr.Short
	}
	return "AI"
}

func mergeModelLists(lists ...[]string) []string {
	var out []string
	seen := map[string]bool{}
	for _, list := range lists {
		for _, item := range list {
			m := strings.TrimSpace(item)
			if m == "" || seen[m] {
				continue
			}
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

func normalizeAIProfile(prof aiProfile) aiProfile {
	baseURL := strings.TrimSpace(prof.BaseURL)
	if baseURL == "" {
		if pr, ok := aiPresetByID(prof.ID); ok && pr.BaseURL != "" {
			baseURL = pr.BaseURL
		}
	}
	name := strings.TrimSpace(prof.Name)
	if name == "" {
		if pr, ok := aiPresetByID(prof.ID); ok && prof.ID != "custom" {
			name = pr.Name
		} else if baseURL != "" {
			name = inferAIProviderName(baseURL)
		} else {
			name = "自定义"
		}
	}
	id := strings.TrimSpace(prof.ID)
	if id == "" {
		id = providerIDFor(name, baseURL)
	} else if !strings.HasPrefix(id, "custom-") {
		if _, ok := aiPresetByID(id); !ok {
			if inferred := providerIDFor(name, baseURL); inferred != "custom" {
				id = inferred
			}
		}
	}
	return aiProfile{
		ID:               id,
		Name:             name,
		BaseURL:          baseURL,
		Model:            strings.TrimSpace(prof.Model),
		APIKey:           strings.TrimSpace(prof.APIKey),
		Models:           mergeModelLists(prof.Models),
		Disabled:         prof.Disabled,
		ProxyID:          prof.ProxyID,
		Headers:          prof.Headers,
		ContextWindow:    prof.ContextWindow,
		MaxSteps:         prof.MaxSteps,
		ReasoningEffort:  prof.ReasoningEffort,
		ToolsUnsupported: prof.ToolsUnsupported,
	}
}

func isAIProfileConfigured(prof aiProfile) bool {
	if strings.TrimSpace(prof.APIKey) != "" {
		return true
	}
	baseURL := strings.TrimSpace(prof.BaseURL)
	return baseURL != "" && ai.IsLocalEndpoint(baseURL)
}

func isAIProfileActive(prof aiProfile) bool {
	return !prof.Disabled && isAIProfileConfigured(prof)
}

func dedupAIProfiles(profiles []aiProfile, activeID string) ([]aiProfile, string) {
	if len(profiles) == 0 {
		return nil, ""
	}
	type slot struct {
		profile aiProfile
		active  bool
	}
	slots := make(map[string]*slot, len(profiles))
	var order []string
	var resolvedActive string

	for _, raw := range profiles {
		isActive := activeID != "" && raw.ID == activeID
		pid := strings.TrimSpace(raw.ID)
		if !strings.HasPrefix(pid, "custom-") {
			if _, ok := aiPresetByID(pid); !ok {
				if inferred := providerIDFor(raw.Name, raw.BaseURL); inferred != "custom" {
					pid = inferred
				} else if pid == "" {
					pid = "custom"
				}
			}
		}
		if isActive {
			resolvedActive = pid
		}
		cur, exists := slots[pid]
		if !exists {
			s := &slot{
				profile: aiProfile{
					ID:               pid,
					Name:             strings.TrimSpace(raw.Name),
					BaseURL:          strings.TrimSpace(raw.BaseURL),
					Model:            strings.TrimSpace(raw.Model),
					APIKey:           strings.TrimSpace(raw.APIKey),
					Models:           mergeModelLists(raw.Models),
					Disabled:         raw.Disabled,
					ProxyID:          raw.ProxyID,
					Headers:          raw.Headers,
					ContextWindow:    raw.ContextWindow,
					MaxSteps:         raw.MaxSteps,
					ReasoningEffort:  raw.ReasoningEffort,
					ToolsUnsupported: raw.ToolsUnsupported,
				},
				active: isActive,
			}
			if s.profile.Name == "" {
				if pr, ok := aiPresetByID(pid); ok && pid != "custom" {
					s.profile.Name = pr.Name
				} else {
					s.profile.Name = inferAIProviderName(s.profile.BaseURL)
				}
			}
			slots[pid] = s
			order = append(order, pid)
			continue
		}

		mergedModels := mergeModelLists(cur.profile.Models, raw.Models)
		newKey := strings.TrimSpace(raw.APIKey)
		replace := false
		switch {
		case isActive:
			replace = true
		case !cur.active && (newKey != "" || cur.profile.APIKey == ""):
			replace = true
		}
		if replace {
			fallbackKey := cur.profile.APIKey
			cur.profile = aiProfile{
				ID:               pid,
				Name:             strings.TrimSpace(raw.Name),
				BaseURL:          strings.TrimSpace(raw.BaseURL),
				Model:            strings.TrimSpace(raw.Model),
				APIKey:           newKey,
				Models:           mergedModels,
				Disabled:         raw.Disabled,
				ProxyID:          raw.ProxyID,
				Headers:          raw.Headers,
				ContextWindow:    raw.ContextWindow,
				MaxSteps:         raw.MaxSteps,
				ReasoningEffort:  raw.ReasoningEffort,
				ToolsUnsupported: raw.ToolsUnsupported,
			}
			if cur.profile.APIKey == "" {
				cur.profile.APIKey = fallbackKey
			}
			if cur.profile.Name == "" {
				if pr, ok := aiPresetByID(pid); ok && pid != "custom" {
					cur.profile.Name = pr.Name
				} else {
					cur.profile.Name = inferAIProviderName(cur.profile.BaseURL)
				}
			}
			if isActive {
				cur.active = true
			}
		} else {
			cur.profile.Models = mergedModels
			if cur.profile.APIKey == "" && newKey != "" {
				cur.profile.APIKey = newKey
			}
		}
	}

	out := make([]aiProfile, 0, len(order))
	for _, pid := range order {
		out = append(out, slots[pid].profile)
	}
	if resolvedActive == "" && activeID != "" {
		if _, ok := slots[activeID]; ok {
			resolvedActive = activeID
		}
	}
	return out, resolvedActive
}

func (a *app) startEditingAIProfile(prof aiProfile) {
	p := &a.settingsPanel
	norm := normalizeAIProfile(prof)
	a.aiFetchSeq++
	p.aiFetchBusy.Set(false)
	p.editingProfileID.Set(norm.ID)
	p.aiProfileName.Set(norm.Name)
	p.aiBaseURL.Set(norm.BaseURL)
	p.aiModel.Set(norm.Model)
	p.aiKey.Set(norm.APIKey)
	proxyIdx := 0
	if norm.ProxyID != "" {
		for i, pr := range a.proxies {
			if pr.ID == norm.ProxyID {
				proxyIdx = i + 1
				break
			}
		}
	}
	p.aiProxyIdx.Set(proxyIdx)
	reasonIdx := 0
	switch norm.ReasoningEffort {
	case "low":
		reasonIdx = 1
	case "medium":
		reasonIdx = 2
	case "high":
		reasonIdx = 3
	}
	p.aiReasoningIdx.Set(reasonIdx)
	if norm.ContextWindow > 0 {
		p.aiContextWinText.Set(strconv.Itoa(norm.ContextWindow))
	} else {
		p.aiContextWinText.Set("")
	}
	if norm.MaxSteps > 0 {
		p.aiMaxStepsText.Set(strconv.Itoa(norm.MaxSteps))
	} else {
		p.aiMaxStepsText.Set("")
	}
	p.aiHeadersText.Set(formatAIHeadersText(norm.Headers))
	p.aiToolsUnsupported.Set(norm.ToolsUnsupported)
	p.aiShowAdv.Set(norm.ProxyID != "" || norm.ReasoningEffort != "" || norm.ContextWindow > 0 || norm.MaxSteps > 0 || len(norm.Headers) > 0 || norm.ToolsUnsupported)
	models := mergeModelLists(norm.Models)
	p.aiModels.Set(models)
	p.aiManualModel.Set(len(models) == 0)
	p.aiTestMsg.Set("")
	if len(models) == 0 && (norm.APIKey != "" || (norm.BaseURL != "" && ai.IsLocalEndpoint(norm.BaseURL))) {
		a.fetchAIModels(false)
	}
}

func (a *app) toggleEditAIProfile(id string) {
	p := &a.settingsPanel
	if p.editingProfileID.Peek() == id {
		a.commitAISettings()
		p.editingProfileID.Set("")
		p.aiTestMsg.Set("")
		return
	}
	if p.editingProfileID.Peek() != "" {
		a.commitAISettings()
		if p.err.Peek() != "" {
			return
		}
	}
	profiles, _ := dedupAIProfiles(a.settings.AIProfiles, a.settings.ActiveAIProfile)
	for _, prof := range profiles {
		if prof.ID == id {
			a.startEditingAIProfile(prof)
			return
		}
	}
}

func (a *app) addOrEditAIProvider(preset aiPreset) {
	p := &a.settingsPanel
	if p.editingProfileID.Peek() != "" && strings.TrimSpace(p.aiKey.Peek()) != "" && a.vault != nil && a.vault.State() == vault.Unprotected {
		a.requireProtection(func() { a.addOrEditAIProvider(preset) })
		return
	}
	if p.editingProfileID.Peek() != "" {
		a.commitAISettings()
		if p.err.Peek() != "" {
			return
		}
	}

	profiles, activeID := dedupAIProfiles(a.settings.AIProfiles, a.settings.ActiveAIProfile)
	if preset.ID != "custom" {
		for _, prof := range profiles {
			if prof.ID == preset.ID {
				a.startEditingAIProfile(prof)
				return
			}
		}
	}

	id := preset.ID
	if id == "custom" {
		id = fmt.Sprintf("custom-%d", time.Now().UnixNano())
	}
	newProf := aiProfile{
		ID:      id,
		Name:    preset.Name,
		BaseURL: preset.BaseURL,
	}
	profiles = append(profiles, newProf)

	next := a.settings
	next.AIProfiles = profiles
	if activeID == "" && isAIProfileConfigured(newProf) {
		activeID = newProf.ID
		next.AIBaseURL = newProf.BaseURL
		next.AIModel = newProf.Model
		next.AIKey = newProf.APIKey
	}
	next.ActiveAIProfile = activeID
	if err := a.saveSettings(next); err != nil {
		p.err.Set(err.Error())
		return
	}
	a.startEditingAIProfile(newProf)
}

func (a *app) toggleAIProfileInSettings(id string, on bool) {
	p := &a.settingsPanel
	if p.editingProfileID.Peek() == id {
		a.commitAISettings()
		if p.err.Peek() != "" {
			return
		}
	}
	profiles, activeID := dedupAIProfiles(a.settings.AIProfiles, a.settings.ActiveAIProfile)
	idx := slices.IndexFunc(profiles, func(prof aiProfile) bool { return prof.ID == id })
	if idx < 0 {
		return
	}
	if on && !isAIProfileConfigured(profiles[idx]) {
		profiles[idx].Disabled = false
		next := a.settings
		next.AIProfiles = profiles
		_ = a.saveSettings(next)
		a.startEditingAIProfile(profiles[idx])
		p.aiTestOK.Set(false)
		p.aiTestMsg.Set("请先填写 API Key，保存后即可在 AI 面板中使用")
		return
	}

	profiles[idx].Disabled = !on
	if !on && activeID == id {
		activeID = ""
		for _, pr := range profiles {
			if isAIProfileActive(pr) {
				activeID = pr.ID
				break
			}
		}
	} else if on {
		curActiveIdx := slices.IndexFunc(profiles, func(pr aiProfile) bool { return pr.ID == activeID })
		if activeID == "" || curActiveIdx < 0 || !isAIProfileActive(profiles[curActiveIdx]) {
			activeID = id
		}
	}

	next := a.settings
	next.AIProfiles = profiles
	next.ActiveAIProfile = activeID
	next.AIBaseURL = ""
	next.AIModel = ""
	next.AIKey = ""
	for _, pr := range profiles {
		if pr.ID == activeID {
			norm := normalizeAIProfile(pr)
			next.AIBaseURL = norm.BaseURL
			next.AIModel = norm.Model
			next.AIKey = norm.APIKey
			break
		}
	}
	if err := a.saveSettings(next); err != nil {
		p.err.Set(err.Error())
	}
}

func (a *app) deleteAIProfileInSettings(id string) {
	p := &a.settingsPanel
	profiles, activeID := dedupAIProfiles(a.settings.AIProfiles, a.settings.ActiveAIProfile)
	var kept []aiProfile
	deletedName := ""
	for _, prof := range profiles {
		if prof.ID != id {
			kept = append(kept, prof)
		} else {
			deletedName = normalizeAIProfile(prof).Name
		}
	}

	next := a.settings
	next.AIProfiles = kept
	if activeID == id {
		next.ActiveAIProfile = ""
		next.AIBaseURL = ""
		next.AIModel = ""
		next.AIKey = ""
		for _, prof := range kept {
			if isAIProfileActive(prof) {
				norm := normalizeAIProfile(prof)
				next.ActiveAIProfile = norm.ID
				next.AIBaseURL = norm.BaseURL
				next.AIModel = norm.Model
				next.AIKey = norm.APIKey
				break
			}
		}
	}
	if err := a.saveSettings(next); err != nil {
		p.err.Set(err.Error())
		return
	}
	if deletedName != "" {
		a.toast(ui.Toast{Title: "已删除 AI 配置 " + deletedName})
	} else {
		a.toast(ui.Toast{Title: "已删除 AI 配置"})
	}

	if p.editingProfileID.Peek() == id || len(kept) == 0 {
		if a.aiFetchTimer != nil {
			a.aiFetchTimer.Stop()
			a.aiFetchTimer = nil
		}
		a.aiFetchSeq++
		p.aiFetchBusy.Set(false)
		p.editingProfileID.Set("")
		p.aiProfileName.Set("")
		p.aiBaseURL.Set("")
		p.aiModel.Set("")
		p.aiKey.Set("")
		p.aiModels.Set(nil)
		p.aiManualModel.Set(false)
		p.aiTestMsg.Set("")
	}
}

func (a *app) commitAISettings() {
	p := &a.settingsPanel
	if !p.open.Peek() && !p.active {
		return
	}
	baseURL := strings.TrimSpace(p.aiBaseURL.Peek())
	model := strings.TrimSpace(p.aiModel.Peek())
	key := strings.TrimSpace(p.aiKey.Peek())
	name := strings.TrimSpace(p.aiProfileName.Peek())

	profiles, activeID := dedupAIProfiles(a.settings.AIProfiles, a.settings.ActiveAIProfile)

	// 若未展开任何卡片，仅当测试或外部直接向草稿字段写入了值时才落盘。
	if p.editingProfileID.Peek() == "" {
		if baseURL == "" && model == "" && key == "" && name == "" {
			return
		}
		if len(profiles) > 0 && activeID != "" {
			p.editingProfileID.Set(activeID)
		} else {
			if baseURL == "" {
				baseURL = ai.DefaultBaseURL
			}
			if name == "" {
				name = inferAIProviderName(baseURL)
			}
			p.editingProfileID.Set(providerIDFor(name, baseURL))
			p.aiProfileName.Set(name)
			p.aiBaseURL.Set(baseURL)
		}
	}

	editingID := p.editingProfileID.Peek()
	idx := slices.IndexFunc(profiles, func(prof aiProfile) bool { return prof.ID == editingID })
	if idx < 0 && baseURL == "" && model == "" && key == "" {
		return
	}

	hdrs := parseAIHeadersText(p.aiHeadersText.Peek())
	if (key != "" || len(hdrs) > 0) && a.vault != nil && a.vault.State() == vault.Unprotected {
		a.requireProtection(func() { a.commitAISettings() })
		return
	}

	if idx >= 0 {
		if baseURL == "" {
			baseURL = profiles[idx].BaseURL
		}
		if name == "" {
			name = profiles[idx].Name
		}
	}
	if baseURL == "" {
		if pr, ok := aiPresetByID(editingID); ok && pr.BaseURL != "" {
			baseURL = pr.BaseURL
		} else {
			baseURL = ai.DefaultBaseURL
		}
	}
	if name == "" {
		if pr, ok := aiPresetByID(editingID); ok && editingID != "custom" {
			name = pr.Name
		} else {
			name = inferAIProviderName(baseURL)
		}
	}

	disabled := false
	if idx >= 0 {
		disabled = profiles[idx].Disabled
	}
	var proxyID string
	proxyIdx := p.aiProxyIdx.Peek()
	if proxyIdx > 0 && proxyIdx-1 < len(a.proxies) {
		proxyID = a.proxies[proxyIdx-1].ID
	}
	var reasoning string
	switch p.aiReasoningIdx.Peek() {
	case 1:
		reasoning = "low"
	case 2:
		reasoning = "medium"
	case 3:
		reasoning = "high"
	}
	ctxWin, _ := strconv.Atoi(strings.TrimSpace(p.aiContextWinText.Peek()))
	maxSteps, _ := strconv.Atoi(strings.TrimSpace(p.aiMaxStepsText.Peek()))

	updated := aiProfile{
		ID:               editingID,
		Name:             name,
		BaseURL:          baseURL,
		Model:            model,
		APIKey:           key,
		Models:           mergeModelLists(p.aiModels.Peek()),
		Disabled:         disabled,
		ProxyID:          proxyID,
		Headers:          hdrs,
		ContextWindow:    ctxWin,
		MaxSteps:         maxSteps,
		ReasoningEffort:  reasoning,
		ToolsUnsupported: p.aiToolsUnsupported.Peek(),
	}

	wasActive := activeID == updated.ID
	if activeID == "" && isAIProfileActive(updated) {
		activeID = updated.ID
		wasActive = true
	}

	if idx >= 0 {
		old := profiles[idx]
		if old.Name == updated.Name &&
			old.BaseURL == updated.BaseURL &&
			old.Model == updated.Model &&
			old.APIKey == updated.APIKey &&
			old.Disabled == updated.Disabled &&
			old.ProxyID == updated.ProxyID &&
			old.ContextWindow == updated.ContextWindow &&
			old.MaxSteps == updated.MaxSteps &&
			old.ReasoningEffort == updated.ReasoningEffort &&
			old.ToolsUnsupported == updated.ToolsUnsupported &&
			maps.Equal(old.Headers, updated.Headers) &&
			slices.Equal(old.Models, updated.Models) &&
			a.settings.ActiveAIProfile == activeID &&
			len(profiles) == len(a.settings.AIProfiles) &&
			(!wasActive || (a.settings.AIBaseURL == updated.BaseURL && a.settings.AIModel == updated.Model && a.settings.AIKey == updated.APIKey)) {
			return
		}
		profiles[idx] = updated
	} else {
		profiles = append(profiles, updated)
	}

	next := a.settings
	next.AIProfiles = profiles
	next.ActiveAIProfile = activeID
	if wasActive {
		next.AIBaseURL = updated.BaseURL
		next.AIModel = updated.Model
		next.AIKey = updated.APIKey
	}
	if err := a.saveSettings(next); err != nil {
		p.err.Set(err.Error())
	}
}

func (a *app) scheduleAIKeyModelRefresh() {
	if a.aiFetchTimer != nil {
		a.aiFetchTimer.Stop()
	}
	a.aiFetchTimer = time.AfterFunc(450*time.Millisecond, func() {
		a.post(func() {
			p := &a.settingsPanel
			if !p.open.Peek() || p.editingProfileID.Peek() == "" || strings.TrimSpace(p.aiKey.Peek()) == "" {
				return
			}
			a.commitAISettings()
			a.fetchAIModels(false)
		})
	})
}

func (a *app) fetchAIModels(manual bool) {
	p := &a.settingsPanel
	editingID := p.editingProfileID.Peek()
	baseURL := strings.TrimSpace(p.aiBaseURL.Peek())
	if baseURL == "" && editingID != "" {
		if pr, ok := aiPresetByID(editingID); ok {
			baseURL = pr.BaseURL
		}
	}
	if baseURL == "" {
		if manual {
			p.aiTestOK.Set(false)
			p.aiTestMsg.Set("请先填写 Base URL")
		}
		return
	}
	key := strings.TrimSpace(p.aiKey.Peek())
	if key == "" && !ai.IsLocalEndpoint(baseURL) {
		if manual {
			p.aiTestOK.Set(false)
			p.aiTestMsg.Set("请先填写 API Key 后再获取模型列表")
		}
		return
	}

	a.aiFetchSeq++
	seq := a.aiFetchSeq
	targetID := editingID
	p.aiFetchBusy.Set(true)
	if manual {
		p.aiTestMsg.Set("")
	}

	client := ai.NewClient(ai.Config{
		BaseURL: baseURL,
		APIKey:  key,
		Timeout: 8 * time.Second,
	})
	parentCtx := a.vaultCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	go func() {
		ctx, cancel := context.WithTimeout(parentCtx, 8*time.Second)
		models, err := client.ListModels(ctx)
		cancel()
		a.post(func() {
			p := &a.settingsPanel
			if !p.open.Peek() || seq != a.aiFetchSeq {
				return
			}
			p.aiFetchBusy.Set(false)
			if err != nil {
				if manual {
					p.aiTestOK.Set(false)
					p.aiTestMsg.Set("获取模型失败：" + friendlyAIError(err))
				}
				return
			}
			ordered := mergeModelLists(models)
			p.aiModels.Set(ordered)
			p.aiManualModel.Set(false)
			curModel := strings.TrimSpace(p.aiModel.Peek())
			if curModel == "" || !slices.Contains(ordered, curModel) {
				p.aiModel.Set(ai.ChoosePreferredModel(ordered))
			}
			if targetID != "" && p.editingProfileID.Peek() == targetID {
				a.commitAISettings()
			} else if targetID != "" {
				a.syncFetchedAIModels(targetID, ordered)
			}
			if manual {
				p.aiTestOK.Set(true)
				p.aiTestMsg.Set(fmt.Sprintf("已从接口获取 %d 个可用模型", len(ordered)))
			}
		})
	}()
}

func (a *app) syncFetchedAIModels(providerID string, models []string) {
	if a.vault == nil || a.vault.State() == vault.Locked {
		return
	}
	profiles, activeID := dedupAIProfiles(a.settings.AIProfiles, a.settings.ActiveAIProfile)
	idx := slices.IndexFunc(profiles, func(prof aiProfile) bool { return prof.ID == providerID })
	if idx < 0 || slices.Equal(profiles[idx].Models, models) {
		return
	}
	profiles[idx].Models = append([]string(nil), models...)
	if (profiles[idx].Model == "" || !slices.Contains(models, profiles[idx].Model)) && len(models) > 0 {
		profiles[idx].Model = ai.ChoosePreferredModel(models)
	}
	next := a.settings
	next.AIProfiles = profiles
	if activeID != "" {
		next.ActiveAIProfile = activeID
		if activeID == providerID {
			next.AIModel = profiles[idx].Model
		}
	}
	_ = a.saveSettings(next)
}

func resolvedAIProfilesFrom(s settings) []aiProfile {
	profiles, _ := dedupAIProfiles(s.AIProfiles, s.ActiveAIProfile)
	if len(profiles) == 0 && (s.AIBaseURL != "" || s.AIModel != "" || s.AIKey != "") {
		cfg := activeAIConfigFrom(s)
		if cfg.BaseURL != "" || cfg.Model != "" || cfg.APIKey != "" {
			profiles = []aiProfile{cfg}
		}
	}
	return profiles
}

func aiProfilesEqual(x, y aiProfile) bool {
	return x.ID == y.ID &&
		x.Name == y.Name &&
		x.BaseURL == y.BaseURL &&
		x.Model == y.Model &&
		x.APIKey == y.APIKey &&
		x.Disabled == y.Disabled &&
		x.ProxyID == y.ProxyID &&
		x.ContextWindow == y.ContextWindow &&
		x.MaxSteps == y.MaxSteps &&
		x.ReasoningEffort == y.ReasoningEffort &&
		x.ToolsUnsupported == y.ToolsUnsupported &&
		maps.Equal(x.Headers, y.Headers) &&
		slices.Equal(x.Models, y.Models)
}

const (
	aiListEmpty = iota
	aiListDraftOnly
	aiListProfiles
)

var (
	aiCardBaseStyle = style.Of(
		style.Padding(12, 14), style.Gap(12), style.Radius(design.RadiusRow),
		style.Background(design.ColorHover), style.BorderWidth(1), style.BorderColor(design.ColorCardBorder),
	)
	aiCardActiveStyle = style.Of(
		style.Background(style.Palette.Accent.Alpha(0.08)),
		style.BorderColor(style.Palette.Accent.Alpha(0.35)),
	)
	aiBadgeBaseStyle = style.Of(
		style.Radius(8), style.Background(design.ColorChip),
		style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
	)
	aiBadgeActiveStyle = style.Of(
		style.Background(style.Palette.Accent.Alpha(0.18)),
	)
)

func (a *app) aiSettingsSection() {
	p := &a.settingsPanel

	// 顶栏：左“提供商”，右“+ 添加提供商”下拉菜单
	ui.Row().Style(style.Align(style.Center)).Children(func() {
		ui.Text("提供商").Style(style.FontSize(design.TextBody), style.FontWeight(600), style.Grow(1))
		ui.PopoverMenuButton("+ 添加提供商", func(m *ui.Menu) {
			styleGlassMenu(m)
			for _, pr := range aiPresets {
				preset := pr
				m.Item(preset.Name).ID("addProvider:" + preset.ID).OnClick(func() {
					a.addOrEditAIProvider(preset)
				})
			}
		}, menuButtonOptions()).Key("aiAddProviderBtn").Style(style.Height(28), style.Padding(0, 12))
	})

	listMode := ui.NewMemo(func() int {
		profiles := resolvedAIProfilesFrom(a.settingsSig.Get())
		if len(profiles) > 0 {
			return aiListProfiles
		}
		if p.editingProfileID.Get() != "" ||
			strings.TrimSpace(p.aiBaseURL.Get()) != "" ||
			strings.TrimSpace(p.aiModel.Get()) != "" ||
			strings.TrimSpace(p.aiKey.Get()) != "" {
			return aiListDraftOnly
		}
		return aiListEmpty
	})

	ui.DynamicOn(listMode.Get, func(mode int) {
		switch mode {
		case aiListEmpty:
			ui.Column().Style(design.ConfigGroup).Children(func() {
				ui.Text("尚未添加 AI 提供商").Style(style.FontWeight(600))
				ui.Text("点击右上角「+ 添加提供商」选择 OpenAI、DeepSeek、通义千问、Kimi、Ollama 或自定义兼容接口，填入 API Key 后即可自动获取模型列表。").
					Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted))
			})
		case aiListDraftOnly:
			ui.Column().Style(design.ConfigGroup).Children(func() {
				a.renderAIProfileEditor()
			})
		case aiListProfiles:
			profileIDs := ui.NewMemoFunc(func() []string {
				profiles := resolvedAIProfilesFrom(a.settingsSig.Get())
				ids := make([]string, 0, len(profiles))
				for _, prof := range profiles {
					ids = append(ids, normalizeAIProfile(prof).ID)
				}
				return ids
			}, slices.Equal)

			ui.Column().Style(style.Gap(10)).Children(func() {
				ui.For(profileIDs, func(id string) string { return id }, func(id string) {
					isEditing := ui.NewMemo(func() bool { return p.editingProfileID.Get() == id })
					cardItem := ui.NewMemoFunc(func() aiProfile {
						profiles := resolvedAIProfilesFrom(a.settingsSig.Get())
						var item aiProfile
						for _, prof := range profiles {
							norm := normalizeAIProfile(prof)
							if norm.ID == id {
								item = norm
								break
							}
						}
						if isEditing.Get() {
							if nm := strings.TrimSpace(p.aiProfileName.Get()); nm != "" {
								item.Name = nm
							}
							item.BaseURL = strings.TrimSpace(p.aiBaseURL.Get())
							item.Model = strings.TrimSpace(p.aiModel.Get())
							item.APIKey = strings.TrimSpace(p.aiKey.Get())
							if ms := p.aiModels.Get(); len(ms) > 0 {
								item.Models = mergeModelLists(ms)
							}
						}
						return item
					}, aiProfilesEqual)
					isActive := ui.NewMemo(func() bool { return isAIProfileActive(cardItem.Get()) })
					keyKind := ui.NewMemo(func() int {
						it := cardItem.Get()
						if it.APIKey != "" {
							return 1
						}
						if it.BaseURL != "" && ai.IsLocalEndpoint(it.BaseURL) {
							return 2
						}
						return 0
					})

					ui.Column().Key("aiCard:"+id).
						Style(aiCardBaseStyle, style.When(isActive, aiCardActiveStyle)).
						Children(func() {
							// 卡片头：左侧图标与状态摘要，右侧编辑、删除、启用开关
							ui.Row().Style(style.Gap(10), style.Align(style.Center)).Children(func() {
								ui.Box().
									Style(style.Width(34), style.Height(34), aiBadgeBaseStyle, style.When(isActive, aiBadgeActiveStyle)).
									Children(func() {
										ui.Text(func() string { return providerShortLabel(cardItem.Get()) }).
											Style(style.FontSize(design.TextSmall), style.FontWeight(700), style.TextColor(func() style.Color {
												if isActive.Get() {
													return style.Palette.Accent
												}
												return style.Palette.TextMuted
											}))
									})

								ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
									ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
										ui.Text(func() string { return cardItem.Get().Name }).
											Style(style.FontSize(design.TextBody), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"))
										ui.Show(isActive, func() {
											chip("活跃", style.Palette.Accent, style.Palette.Accent.Alpha(0.15))
										})
									})

									ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
										ui.Text(func() string {
											switch keyKind.Get() {
											case 1:
												return "API Key 已配置"
											case 2:
												return "本地服务"
											default:
												return "未设置 API Key"
											}
										}).Style(style.FontSize(design.TextSmall), style.TextColor(func() style.Color {
											if keyKind.Get() != 0 {
												return design.ColorLive
											}
											return style.Palette.TextMuted
										}), style.NoShrink(true))

										ui.Dynamic(func() {
											it := cardItem.Get()
											switch {
											case len(it.Models) > 0:
												ui.Textf("|  已获取 %d 个模型", len(it.Models)).Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
											case it.Model != "":
												ui.Text("|  "+it.Model).Style(style.FontSize(design.TextSmall), style.Font(design.FontTerminal), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
											case isAIProfileConfigured(it):
												ui.Text("|  待获取模型列表").Style(style.FontSize(design.TextSmall), style.TextColor(design.ColorTextFaint), style.NoShrink(true))
											}
										})
									})
								})

								iconButton("pencil", func() string { return "编辑 " + cardItem.Get().Name }, func() {
									a.toggleEditAIProfile(id)
								})
								iconButton("trash-2", func() string { return "删除 " + cardItem.Get().Name }, func() {
									a.deleteAIProfileInSettings(id)
								})

								sw := syncedSignal(isActive.Get)
								initName := ui.Untrack(func() string { return cardItem.Get().Name })
								ui.Switch(sw, "启用 "+initName).
									Label(func() string { return "启用 " + cardItem.Get().Name }).
									Key("aiSwitch:" + id).
									OnChange(func() {
										a.toggleAIProfileInSettings(id, sw.Peek())
									})
							})

							ui.Show(isEditing, func() {
								ui.Divider()
								a.renderAIProfileEditor()
							})
						})
				})
			})
		}
	})

	ui.Column().Style(design.ConfigGroup).Children(func() {
		redactOn := syncedSignal(func() bool { return !a.localSig.Get().DisableAIRedact })
		ui.Checkbox(redactOn, "发送给 AI 前自动脱敏私钥、Token 与密码").
			Key("aiRedactToggle").
			OnChange(func() {
				next := a.local
				next.DisableAIRedact = !redactOn.Peek()
				_ = a.saveLocal(next)
			})
		ui.Text("读取终端输出、日志文件和剪贴板内容时自动遮蔽常见私钥与凭据（保存在本机设置）。").
			Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted))

		minCtx := syncedSignal(func() bool { return a.localSig.Get().AIMinimalContext })
		ui.Checkbox(minCtx, "仅发送最小主机上下文（默认隐藏 IP、跳板与端口转发拓扑）").
			Key("aiMinimalCtxToggle").
			OnChange(func() {
				next := a.local
				next.AIMinimalContext = minCtx.Peek()
				_ = a.saveLocal(next)
			})

		auditFile := syncedSignal(func() bool { return a.localSig.Get().AIAuditFile })
		ui.Checkbox(auditFile, "将 AI 工具与文件变更审计写入本机日志文件（ai-audit.jsonl）").
			Key("aiAuditFileToggle").
			OnChange(func() {
				next := a.local
				next.AIAuditFile = auditFile.Peek()
				_ = a.saveLocal(next)
			})
	})

	a.aiRulesAndMCPSection()
}

func (a *app) aiProxyURLForProfile(prof aiProfile) string {
	if prof.ProxyID == "" {
		return ""
	}
	pr, ok := a.proxyByID(prof.ProxyID)
	if !ok || pr.Address == "" || pr.Port <= 0 {
		return ""
	}
	kind := pr.Kind
	if kind == "" {
		kind = hosts.ProxySOCKS5
	}
	u := &url.URL{
		Scheme: kind,
		Host:   net.JoinHostPort(pr.Address, strconv.Itoa(pr.Port)),
	}
	if pr.User != "" {
		if pr.Password != "" {
			u.User = url.UserPassword(pr.User, pr.Password)
		} else {
			u.User = url.User(pr.User)
		}
	}
	return u.String()
}

func (a *app) compiledAIRegexes() (allow, deny, redact []*regexp.Regexp) {
	compileList := func(lines []string) []*regexp.Regexp {
		var out []*regexp.Regexp
		for _, ln := range lines {
			ln = strings.TrimSpace(ln)
			if ln == "" {
				continue
			}
			if re, err := regexp.Compile(ln); err == nil {
				out = append(out, re)
			}
		}
		return out
	}
	return compileList(a.settings.AIAllowRules), compileList(a.settings.AIDenyRules), compileList(a.settings.AIRedactRules)
}

func (a *app) effectiveAIContextWindow() int {
	cfg := a.activeAIConfig()
	if cfg.ContextWindow > 0 {
		return cfg.ContextWindow
	}
	return ai.ModelContextWindow(cfg.Model)
}

func (a *app) effectiveAIMaxSteps() int {
	cfg := a.activeAIConfig()
	if cfg.MaxSteps > 0 && cfg.MaxSteps <= 60 {
		return cfg.MaxSteps
	}
	return 20
}

func formatAIHeadersText(hdrs map[string]string) string {
	if len(hdrs) == 0 {
		return ""
	}
	keys := make([]string, 0, len(hdrs))
	for k := range hdrs {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, k+": "+hdrs[k])
	}
	return strings.Join(lines, "\n")
}

func parseAIHeadersText(raw string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k != "" && v != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func splitNonEmptyLines(raw string) []string {
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (a *app) aiRulesAndMCPSection() {
	p := &a.settingsPanel

	group := ui.AccordionBase()
	group.Root.Style(style.Gap(10)).Children(func() {
		configDisclosure(group, "aiRulesToggleBtn", "shield-check", "安全策略与全局规则", p.aiShowRules, a.aiRulesFields)
		configDisclosure(group, "aiMCPToggleBtn", "globe", "MCP 集成（内置 Server 与外部 MCP）", p.aiShowMCP, a.aiMCPFields)
	})
}

func (a *app) aiRulesFields() {
	p := &a.settingsPanel
	ui.Field("全局 Agent 规则（随保险库同步）", func() {
		ui.TextArea(p.aiRulesDraft).
			Placeholder("例如：优先使用只读命令，修改 Nginx 前必须先执行 nginx -t").
			Key("setAIRules").
			Style(style.Height(64), style.FontSize(design.TextSmall))
	})
	ui.Field("命令 Allowlist 正则（每行一条）", func() {
		ui.TextArea(p.aiAllowDraft).
			Placeholder("^systemctl status ").
			Key("setAIAllowRules").
			Style(style.Height(48), style.Font(design.FontTerminal), style.FontSize(design.TextSmall))
	})
	ui.Field("命令 Denylist 正则（每行一条，强制拦截）", func() {
		ui.TextArea(p.aiDenyDraft).
			Placeholder("\\bdrop\\s+database\\b").
			Key("setAIDenyRules").
			Style(style.Height(48), style.Font(design.FontTerminal), style.FontSize(design.TextSmall))
	})
	ui.Field("自定义脱敏正则（每行一条）", func() {
		ui.TextArea(p.aiRedactDraft).
			Placeholder("internal-token-[A-Za-z0-9]+").
			Key("setAIRedactRules").
			Style(style.Height(48), style.Font(design.FontTerminal), style.FontSize(design.TextSmall))
	})
	ui.Row().Style(style.Justify(style.End)).Children(func() {
		design.PrimaryButton("保存安全规则").Key("saveAIRulesBtn").Style(style.Height(26), style.Padding(0, 12)).OnClick(func() {
			next := a.settings
			next.AIRules = strings.TrimSpace(p.aiRulesDraft.Peek())
			next.AIAllowRules = splitNonEmptyLines(p.aiAllowDraft.Peek())
			next.AIDenyRules = splitNonEmptyLines(p.aiDenyDraft.Peek())
			next.AIRedactRules = splitNonEmptyLines(p.aiRedactDraft.Peek())
			if err := a.saveSettings(next); err != nil {
				p.err.Set(err.Error())
				return
			}
			a.toast(ui.Toast{Title: "AI 安全规则已保存"})
		})
	})
}

func (a *app) aiMCPFields() {
	c := ui.Current()
	p := &a.settingsPanel
	type mcpServerRow struct {
		idx  int
		id   string
		name string
		url  string
	}
	mcpRows := ui.NewMemoFunc(func() []mcpServerRow {
		srvs := a.settingsSig.Get().AIMCPServers
		rows := make([]mcpServerRow, 0, len(srvs))
		for idx, srv := range srvs {
			rows = append(rows, mcpServerRow{
				idx:  idx,
				id:   srv.ID,
				name: srv.Name,
				url:  srv.URL,
			})
		}
		return rows
	}, slices.Equal)

	mcpOn := syncedSignal(func() bool { return a.localSig.Get().AIMCPServerOn })
	ui.Checkbox(mcpOn, "开启本地内置 MCP Server（仅监听 127.0.0.1，需 Bearer Token）").
		Key("aiMCPServerSwitch").
		OnChange(func() {
			next := a.local
			next.AIMCPServerOn = mcpOn.Peek()
			_ = a.saveLocal(next)
			a.syncAIMCPServer()
		})
	tierOpts := []string{mcpTierReadOnly, mcpTierStandard, mcpTierFull}
	curTier := syncedSignal(func() string {
		return normalizeMCPCapabilityTier(a.localSig.Get().AIMCPCapability)
	})
	ui.Field("能力档位", func() {
		ui.Select(curTier, tierOpts).Key("aiMCPCapabilitySelect").OnChange(func() {
			next := a.local
			next.AIMCPCapability = curTier.Peek()
			_ = a.saveLocal(next)
			a.syncAIMCPServer()
		})
	})
	ui.Text("能力档位：readonly=只读查询；standard=只读+执行/写入（走审批，默认）；full=再开放打开/关闭会话、批量执行与转发创建").Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted))
	applyPort := func() {
		port, changed, err := a.applyAIMCPPort(p.aiMCPPortText.Peek())
		if err != nil {
			a.toast(ui.Toast{Title: err.Error()})
			p.aiMCPPortText.Set(strconv.Itoa(effectiveAIMCPPort(a.local.AIMCPPort)))
			return
		}
		p.aiMCPPortText.Set(strconv.Itoa(port))
		if !changed {
			a.toast(ui.Toast{Title: "MCP 监听端口未变化"})
			return
		}
		a.toast(ui.Toast{Title: fmt.Sprintf("MCP 监听端口已更新：%d", port)})
	}
	ui.Field("监听端口（仅 127.0.0.1）", func() {
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.TextInput(p.aiMCPPortText).Keyboard(ui.KeyboardNumber).InputMethod(false).Placeholder(strconv.Itoa(defaultAIMCPPort)).
				OnSubmit(func() { applyPort() }).
				Key("aiMCPPortInput").
				Style(style.Width(120))
			design.Button("应用端口").Key("aiMCPPortApplyBtn").Style(style.Height(24), style.Padding(0, 8)).OnClick(func() { applyPort() })
		})
	})
	ui.Text("固定端口重启应用后仍生效，客户端配置无需重抄；留空恢复默认端口。改端口会即时重启监听，端口被占用时设置页会提示。").Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted))
	ui.Show(func() bool {
		return a.localSig.Get().AIMCPServerOn && a.aiMCPServerAddr() == ""
	}, func() {
		ui.Text(func() string {
			_ = a.localSig.Get()
			if errText := a.aiMCPLastErr(); errText != "" {
				return "监听未启动：" + errText
			}
			return "监听未启动（保险库未解锁时不会启动）"
		}).Style(style.FontSize(design.TextSmall), style.TextColor(design.ColorDanger))
	})
	ui.Show(func() bool {
		return a.localSig.Get().AIMCPServerOn && a.aiMCPServerAddr() != ""
	}, func() {
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Text(func() string {
				_ = a.localSig.Get()
				return "监听地址：http://" + a.aiMCPServerAddr() + "/mcp"
			}).Style(style.FontSize(design.TextSmall), style.Font(design.FontTerminal), style.TextColor(design.ColorLive), style.Grow(1), style.MinWidth(0))
			design.Button("复制配置 JSON").Key("aiMCPCopyCfgBtn").Style(style.Height(24), style.Padding(0, 8)).OnClick(func() {
				c.WriteClipboard(a.aiMCPClientConfigJSON())
				a.toast(ui.Toast{Title: "MCP 客户端配置 JSON 已复制"})
			})
			design.Button("重置令牌").Key("aiMCPResetTokenBtn").Style(style.Height(24), style.Padding(0, 8)).OnClick(func() {
				a.resetAIMCPToken()
				a.toast(ui.Toast{Title: "已重置 MCP 访问令牌"})
			})
		})
	})
	ui.Divider()
	ui.Text(func() string {
		return fmt.Sprintf("外部 MCP 服务（%d）", len(a.settingsSig.Get().AIMCPServers))
	}).Style(style.FontSize(design.TextSmall), style.FontWeight(600), style.TextColor(style.Palette.TextMuted))

	ui.For(mcpRows, func(r mcpServerRow) string { return fmt.Sprintf("%d:%s:%s", r.idx, r.id, r.name) }, func(r mcpServerRow) {
		row := r
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Text(row.name+" ("+row.url+")").Style(style.FontSize(design.TextSmall), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
			iconButton("trash-2", "删除 MCP "+row.name, func() {
				if row.idx >= len(a.settings.AIMCPServers) {
					return
				}
				next := a.settings
				next.AIMCPServers = slices.Delete(slices.Clone(a.settings.AIMCPServers), row.idx, row.idx+1)
				_ = a.saveSettings(next)
				a.refreshExternalMCPTools()
			})
		})
	})

	ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
		ui.TextInput(p.aiMCPNewName).Placeholder("名称").Key("aiMCPNewName").Style(style.Width(100))
		ui.TextInput(p.aiMCPNewURL).Keyboard(ui.KeyboardURL).InputMethod(false).Placeholder("HTTP MCP URL (如 http://127.0.0.1:8080/mcp)").Key("aiMCPNewURL").Style(style.Grow(1), style.MinWidth(0))
		design.Button("添加").Key("aiMCPAddBtn").Style(style.Height(26), style.Padding(0, 10)).OnClick(func() {
			nm := strings.TrimSpace(p.aiMCPNewName.Peek())
			u := strings.TrimSpace(p.aiMCPNewURL.Peek())
			if nm == "" || u == "" {
				return
			}
			next := a.settings
			next.AIMCPServers = append(slices.Clone(a.settings.AIMCPServers), aimcp.ServerConfig{
				ID:      strings.ToLower(strings.ReplaceAll(nm, " ", "_")),
				Name:    nm,
				Kind:    "http",
				URL:     u,
				Enabled: true,
			})
			if err := a.saveSettings(next); err == nil {
				p.aiMCPNewName.Set("")
				p.aiMCPNewURL.Set("")
				a.refreshExternalMCPTools()
			}
		})
	})
}

func (a *app) renderAIProfileEditor() {
	p := &a.settingsPanel

	ui.Field("显示名称", func() {
		ui.TextInput(p.aiProfileName).Placeholder("例如：OpenAI、DeepSeek").OnSubmit(func() {
			a.commitAISettings()
		}).Key("setAIProfileName")
	})

	ui.Field("API Key", func() {
		passwordInput("setAIKey", "API Key", p.aiKey, p.showAIKey, func(el *ui.TextInputElement) {
			el.Placeholder(func() string {
				if p.editingProfileID.Get() == "ollama" || (p.aiBaseURL.Get() != "" && ai.IsLocalEndpoint(p.aiBaseURL.Get())) {
					return "本地服务可留空"
				}
				return "输入 API Key"
			}).OnSubmit(func() {
				a.commitAISettings()
				a.fetchAIModels(false)
			}).OnChange(a.scheduleAIKeyModelRefresh)
		})
	}).Description("密钥会加密保存进保险库（随同步），填入后将自动通过接口获取模型列表。")

	ui.Field("Base URL", func() {
		ui.TextInput(p.aiBaseURL).Keyboard(ui.KeyboardURL).InputMethod(false).Placeholder(ai.DefaultBaseURL).OnSubmit(func() {
			a.commitAISettings()
		}).Key("setAIBaseURL")
	})

	fetchLabel := func() string {
		if p.aiFetchBusy.Get() {
			return "获取中…"
		}
		if len(p.aiModels.Get()) > 0 {
			return "刷新模型"
		}
		return "获取模型"
	}

	ui.DynamicOn(func() bool {
		return len(p.aiModels.Get()) > 0 && !p.aiManualModel.Get()
	}, func(showAuto bool) {
		if showAuto {
			ui.Field("可用模型", func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Text(func() string {
						return fmt.Sprintf("已自动获取 %d 个可用模型，可在 AI 面板底部菜单直接选择", len(p.aiModels.Get()))
					}).Style(style.FontSize(design.TextSmall), style.TextColor(design.ColorLive), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
					loadingButton("aiFetchModelsBtn", fetchLabel, false, p.aiFetchBusy, func() {
						a.fetchAIModels(true)
					}).Style(style.NoShrink(true))
					design.Button("手动输入").Key("aiToggleManualModel").Style(style.NoShrink(true)).OnClick(func() {
						p.aiManualModel.Set(true)
					})
				})
			})
		} else {
			ui.Field("模型名称（可选）", func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.TextInput(p.aiModel).Keyboard(ui.KeyboardASCII).InputMethod(false).Placeholder("自动获取失败或不支持列表时可手动填写模型名").OnSubmit(func() {
						a.commitAISettings()
					}).Key("setAIModel").Style(style.Grow(1), style.MinWidth(0))

					loadingButton("aiFetchModelsBtn", fetchLabel, false, p.aiFetchBusy, func() {
						a.fetchAIModels(true)
					}).Style(style.NoShrink(true))
					ui.Show(func() bool { return len(p.aiModels.Get()) > 0 }, func() {
						design.Button("使用自动列表").Key("aiToggleManualModel").Style(style.NoShrink(true)).OnClick(func() {
							p.aiManualModel.Set(false)
						})
					})
				})
			}).Description("填入 API Key 后自动拉取模型列表；仅在接口不支持自动获取时手动输入。")
		}
	})

	configDisclosure(nil, "aiProfileAdvToggle", "settings", "高级选项（代理、推理强度、请求头）", p.aiShowAdv, func() {
		proxyOpts := ui.NewMemoFunc(func() []string {
			proxies := a.proxiesSig.Get()
			opts := make([]string, 1, len(proxies)+1)
			opts[0] = "直连（不使用代理）"
			for _, pr := range proxies {
				opts = append(opts, pr.Name+" ("+pr.Target()+")")
			}
			return opts
		}, slices.Equal)
		curProxy := syncedSignal(func() string {
			opts := proxyOpts.Get()
			idx := p.aiProxyIdx.Get()
			if idx >= 0 && idx < len(opts) {
				return opts[idx]
			}
			return opts[0]
		})
		ui.Field("网络代理", func() {
			ui.Select(curProxy, proxyOpts).Key("setAIProxy").OnChange(func() {
				sel := curProxy.Peek()
				opts := proxyOpts.Peek()
				idx := 0
				for i, opt := range opts {
					if opt == sel {
						idx = i
						break
					}
				}
				p.aiProxyIdx.Set(idx)
				a.commitAISettings()
			})
		})

		reasonOpts := []string{"默认", "low", "medium", "high"}
		curReason := syncedSignal(func() string {
			idx := p.aiReasoningIdx.Get()
			if idx >= 0 && idx < len(reasonOpts) {
				return reasonOpts[idx]
			}
			return reasonOpts[0]
		})
		ui.Row().Style(style.Gap(8)).Children(func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
				ui.Field("推理强度", func() {
					ui.Select(curReason, reasonOpts).Key("setAIReasoning").OnChange(func() {
						sel := curReason.Peek()
						idx := 0
						for i, opt := range reasonOpts {
							if opt == sel {
								idx = i
								break
							}
						}
						p.aiReasoningIdx.Set(idx)
						a.commitAISettings()
					})
				})
			})
			ui.Column().Style(style.Width(110)).Children(func() {
				ui.Field("上下文上限", func() {
					ui.TextInput(p.aiContextWinText).Keyboard(ui.KeyboardNumber).InputMethod(false).Placeholder("如 128000").OnSubmit(a.commitAISettings).Key("setAIContextWin")
				})
			})
			ui.Column().Style(style.Width(90)).Children(func() {
				ui.Field("最大步数", func() {
					ui.TextInput(p.aiMaxStepsText).Keyboard(ui.KeyboardNumber).InputMethod(false).Placeholder("20").OnSubmit(a.commitAISettings).Key("setAIMaxSteps")
				})
			})
		})
		ui.Field("自定义 HTTP Headers（每行 Key: Value，随保险库加密）", func() {
			ui.TextArea(p.aiHeadersText).
				Placeholder("X-Custom-Header: value").
				Key("setAIHeaders").
				Style(style.Height(48), style.Font(design.FontTerminal), style.FontSize(design.TextSmall))
		})
		ui.Checkbox(p.aiToolsUnsupported, "禁用工具调用（仅用于聊天与选区解释）").
			Key("setAIToolsUnsupported").
			OnChange(a.commitAISettings)
	})

	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		loadingButton("aiTestBtn", func() string {
			if p.aiTestBusy.Get() {
				return "正在测试连接"
			}
			return "测试连接"
		}, false, p.aiTestBusy, func() {
			a.commitAISettings()
			p.aiTestBusy.Set(true)
			p.aiTestMsg.Set("")
			targetID := p.editingProfileID.Peek()
			baseURL := p.aiBaseURL.Peek()
			model := p.aiModel.Peek()
			key := p.aiKey.Peek()
			manualModel := p.aiManualModel.Peek()
			cachedModels := append([]string(nil), p.aiModels.Peek()...)
			parentCtx := a.vaultCtx
			if parentCtx == nil {
				parentCtx = context.Background()
			}
			go func() {
				ctx, cancel := context.WithTimeout(parentCtx, 15*time.Second)
				defer cancel()
				probeClient := ai.NewClient(ai.Config{
					BaseURL: baseURL,
					Model:   model,
					APIKey:  key,
					Timeout: 10 * time.Second,
				})
				var fetchedModels []string
				models, listErr := probeClient.ListModels(ctx)
				if listErr == nil && len(models) > 0 {
					fetchedModels = models
				}
				candidates := fetchedModels
				if len(candidates) == 0 {
					candidates = cachedModels
				}

				testModel := strings.TrimSpace(model)
				if !manualModel && len(candidates) > 0 {
					if testModel == "" || !slices.Contains(candidates, testModel) {
						testModel = ai.ChoosePreferredModel(candidates)
					}
				}

				var err error
				var capRep *ai.CapabilityReport
				if testModel != "" {
					chatClient := ai.NewClient(ai.Config{
						BaseURL: baseURL,
						Model:   testModel,
						APIKey:  key,
						Timeout: 12 * time.Second,
					})
					rep := chatClient.ProbeCapabilities(ctx)
					capRep = &rep
					err = rep.Err
					if err != nil && !manualModel && len(candidates) > 1 {
						var apiErr *ai.APIError
						if errors.As(err, &apiErr) && (apiErr.StatusCode == 400 || apiErr.StatusCode == 404 || apiErr.StatusCode == 422) {
							tries := 0
							for _, alt := range candidates {
								if alt == "" || alt == testModel {
									continue
								}
								tries++
								altClient := ai.NewClient(ai.Config{
									BaseURL: baseURL,
									Model:   alt,
									APIKey:  key,
									Timeout: 10 * time.Second,
								})
								altRep := altClient.ProbeCapabilities(ctx)
								if altRep.Err == nil {
									testModel = alt
									capRep = &altRep
									err = nil
									break
								}
								if tries >= 2 {
									break
								}
							}
						}
					}
				} else {
					err = probeClient.Probe(ctx)
				}

				a.post(func() {
					p := &a.settingsPanel
					p.aiTestBusy.Set(false)
					openAndEditing := p.open.Peek() && p.editingProfileID.Peek() == targetID
					if len(fetchedModels) > 0 && openAndEditing {
						p.aiModels.Set(mergeModelLists(fetchedModels))
					}
					if capRep != nil && capRep.Err == nil && openAndEditing {
						p.aiToolsUnsupported.Set(!capRep.ToolsOK)
					}
					if testModel != "" && openAndEditing && !p.aiManualModel.Peek() {
						p.aiModel.Set(testModel)
						a.commitAISettings()
					} else if len(fetchedModels) > 0 && targetID != "" {
						a.syncFetchedAIModels(targetID, mergeModelLists(fetchedModels))
					} else if capRep != nil && capRep.Err == nil && openAndEditing {
						a.commitAISettings()
					}
					if err != nil {
						p.aiTestOK.Set(false)
						p.aiTestMsg.Set("连接测试失败：" + friendlyAIError(err))
					} else {
						p.aiTestOK.Set(true)
						if capRep != nil && testModel != "" {
							mark := func(ok bool) string {
								if ok {
									return "✓"
								}
								return "✗"
							}
							p.aiTestMsg.Set(fmt.Sprintf("连接测试成功（%s）：对话 %s · 流式 %s · 工具调用 %s",
								testModel, mark(capRep.ChatOK), mark(capRep.StreamOK), mark(capRep.ToolsOK)))
						} else if testModel != "" {
							p.aiTestMsg.Set(fmt.Sprintf("连接测试成功，模型 %s 响应正常。", testModel))
						} else {
							p.aiTestMsg.Set("连接测试成功，AI 服务响应正常。")
						}
					}
				})
			}()
		})
		ui.Show(func() bool { return p.editingProfileID.Get() != "" }, func() {
			design.Button("收起").Key("aiCollapseEditBtn").OnClick(func() {
				a.commitAISettings()
				p.editingProfileID.Set("")
				p.aiTestMsg.Set("")
			})
		})
	})

	ui.Show(func() bool { return p.aiTestMsg.Get() != "" }, func() {
		ui.Text(p.aiTestMsg).Key("aiTestResult").Style(style.FontSize(design.TextSmall), style.TextColor(func() style.Color {
			if p.aiTestOK.Get() {
				return style.Palette.Accent
			}
			return design.ColorDanger
		}))
	})
}
