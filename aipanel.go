package main

import (
	"cmp"
	"context"
	"encoding/base64"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"serval/core/ai"
	"serval/core/hosts"
	"serval/core/sshconn"
	"serval/core/vault"
	"serval/design"
	"serval/locales"

	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/plugins/loading"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

type aiToolStatus uint8

const (
	toolRunning aiToolStatus = iota
	toolWaitingApproval
	toolDone
	toolError
	toolDenied
	toolUnknown
)

type aiFileRollback struct {
	Path       string
	Existed    bool
	Before     string
	IsLocal    bool
	TabID      int
	Mode       fs.FileMode
	RolledBack bool
}

type aiToolRecord struct {
	ID            string
	Name          string
	Summary       string
	Args          string
	Output        string
	Status        aiToolStatus
	Expanded      bool
	RedactedCount int
	StepNum       int
	PaneLabel     string
	Rollback      *aiFileRollback
	StartedAt     time.Time

	expandedSig *ui.Signal[bool]
	revSig      *ui.Signal[int]
}

func (r *aiToolRecord) init() {
	if r == nil {
		return
	}
	if r.expandedSig == nil {
		r.expandedSig = ui.NewSignal(r.Expanded)
	}
	if r.revSig == nil {
		r.revSig = ui.NewSignal(0)
	}
}

func (r *aiToolRecord) syncUI() {
	if r == nil {
		return
	}
	r.init()
	r.expandedSig.Set(r.Expanded)
	r.revSig.Update(func(n int) int { return n + 1 })
}

type aiStepRecord struct {
	Step            int
	Thinking        string
	ThinkingSeconds int
	ThinkExpanded   bool
	Content         string
	Tools           []*aiToolRecord

	thinkExpandedSig *ui.Signal[bool]
	contentSig       *ui.Signal[string]
	doneSig          *ui.Signal[bool]
	thinkRevSig      *ui.Signal[int]
	toolsRevSig      *ui.Signal[int]
}

func (s *aiStepRecord) init(done bool) {
	if s == nil {
		return
	}
	if s.thinkExpandedSig == nil {
		s.thinkExpandedSig = ui.NewSignal(s.ThinkExpanded)
	}
	if s.contentSig == nil {
		s.contentSig = ui.NewSignal(s.Content)
	}
	if s.doneSig == nil {
		s.doneSig = ui.NewSignal(done)
	}
	if s.thinkRevSig == nil {
		s.thinkRevSig = ui.NewSignal(0)
	}
	if s.toolsRevSig == nil {
		s.toolsRevSig = ui.NewSignal(0)
	}
	for _, tl := range s.Tools {
		tl.init()
	}
}

func (s *aiStepRecord) syncContent(done bool) {
	if s == nil {
		return
	}
	s.init(done)
	s.contentSig.Set(s.Content)
	s.doneSig.Set(done)
}

func (s *aiStepRecord) syncThinking() {
	if s == nil {
		return
	}
	s.init(false)
	s.thinkExpandedSig.Set(s.ThinkExpanded)
	s.thinkRevSig.Update(func(n int) int { return n + 1 })
}

func (s *aiStepRecord) syncTools() {
	if s == nil {
		return
	}
	s.init(false)
	for _, tl := range s.Tools {
		tl.init()
	}
	s.toolsRevSig.Update(func(n int) int { return n + 1 })
}

type aiTurn struct {
	query             string
	prompt            string
	attachedIDs       []string
	extraErr          string
	contextTags       []string
	steps             []*aiStepRecord
	usage             ai.Usage
	running           bool
	startedAt         time.Time
	modelName         string
	err               string
	historyStart      int
	reachedMax        bool
	compactedNotice   string
	retryNotice       string
	hadMutatingTool   bool
	hasUnknownOutcome bool

	// 兼容字段：从最终回答同步提取的主解释与可执行命令块
	explanation string
	commands    []string

	statusRevSig *ui.Signal[int]
	stepsRevSig  *ui.Signal[int]
}

func (t *aiTurn) init() {
	if t == nil {
		return
	}
	if t.statusRevSig == nil {
		t.statusRevSig = ui.NewSignal(0)
	}
	if t.stepsRevSig == nil {
		t.stepsRevSig = ui.NewSignal(0)
	}
	for _, s := range t.steps {
		s.init(!t.running)
	}
}

func (t *aiTurn) syncStatus() {
	if t == nil {
		return
	}
	t.init()
	t.statusRevSig.Update(func(n int) int { return n + 1 })
}

func (t *aiTurn) syncSteps() {
	if t == nil {
		return
	}
	t.init()
	t.stepsRevSig.Update(func(n int) int { return n + 1 })
}

type aiApprovalKind uint8

const (
	approvalExec aiApprovalKind = iota
	approvalFileWrite
	approvalInsert
)

type aiApprovalDecision struct {
	approved     bool
	editedCmd    string
	allowSession bool
	feedback     string
}

type aiApproval struct {
	seq             uint64
	tool            *aiToolRecord
	kind            aiApprovalKind
	command         string
	reason          string
	target          string
	diff            string
	filePath        string
	baseProg        string
	editing         bool
	dangerous       bool
	production      bool
	riskReasons     []string
	suspiciousChars bool
	showDenyInput   bool
	denyFeedback    string
	answer          chan aiApprovalDecision
	scroll          *ui.ScrollState

	commandSig       *ui.Signal[string]
	editingSig       *ui.Signal[bool]
	showDenyInputSig *ui.Signal[bool]
	denyFeedbackSig  *ui.Signal[string]
}

func (ap *aiApproval) init() {
	if ap == nil {
		return
	}
	if ap.scroll == nil {
		ap.scroll = ui.NewScrollState()
	}
	if ap.commandSig == nil {
		ap.commandSig = ui.NewSignal(ap.command)
	}
	if ap.editingSig == nil {
		ap.editingSig = ui.NewSignal(ap.editing)
	}
	if ap.showDenyInputSig == nil {
		ap.showDenyInputSig = ui.NewSignal(ap.showDenyInput)
	}
	if ap.denyFeedbackSig == nil {
		ap.denyFeedbackSig = ui.NewSignal(ap.denyFeedback)
	}
}

func (ap *aiApproval) commandText() string {
	if ap == nil {
		return ""
	}
	if ap.commandSig != nil {
		return ap.commandSig.Peek()
	}
	return ap.command
}

func (ap *aiApproval) denyText() string {
	if ap == nil {
		return ""
	}
	if ap.denyFeedbackSig != nil {
		return ap.denyFeedbackSig.Peek()
	}
	return ap.denyFeedback
}

type aiPlanStatus string

const (
	planPending    aiPlanStatus = "pending"
	planInProgress aiPlanStatus = "in_progress"
	planCompleted  aiPlanStatus = "completed"
	planFailed     aiPlanStatus = "failed"
)

type aiPlanStep struct {
	Title  string       `json:"title"`
	Status aiPlanStatus `json:"status"`
	Note   string       `json:"note,omitempty"`
}

// aiConversation 表示某个终端标签页内的一条独立历史/当前 AI 对话会话。
type aiConversation struct {
	ID                  string
	Title               string
	Pinned              bool
	CreatedAt           time.Time
	UpdatedAt           time.Time
	Turns               []aiTurn
	ChatHistory         []ai.Message
	Plan                []aiPlanStep
	PlanExpanded        bool
	Explanation         string
	Command             string
	Commands            []string
	Loading             bool
	Cancel              context.CancelFunc
	ReqSeq              uint64
	Err                 string
	ContextError        string
	Attached            []string
	QueuedPrompts       []string
	InputHistory        []string
	PendingApproval     *aiApproval
	OutputStore         *ai.ToolOutputStore
	SessionAllowedProgs map[string]bool
	ProviderID          string
	Takeover            bool
	ScrollY             float32
}

type aiSavedTool struct {
	ID      string `json:"id,omitempty"`
	Name    string `json:"name,omitempty"`
	Summary string `json:"summary,omitempty"`
	Args    string `json:"args,omitempty"`
	Output  string `json:"output,omitempty"`
	Status  uint8  `json:"status,omitempty"`
}

type aiSavedStep struct {
	Step            int           `json:"step"`
	Thinking        string        `json:"thinking,omitempty"`
	ThinkingSeconds int           `json:"thinkingSeconds,omitempty"`
	Content         string        `json:"content,omitempty"`
	Tools           []aiSavedTool `json:"tools,omitempty"`
}

type aiSavedTurn struct {
	Query       string        `json:"query,omitempty"`
	Prompt      string        `json:"prompt,omitempty"`
	AttachedIDs []string      `json:"attachedIds,omitempty"`
	ExtraErr    string        `json:"extraErr,omitempty"`
	ContextTags []string      `json:"contextTags,omitempty"`
	Steps       []aiSavedStep `json:"steps,omitempty"`
	Usage       ai.Usage      `json:"usage,omitempty"`
	Err         string        `json:"err,omitempty"`
	Explanation string        `json:"explanation,omitempty"`
	Commands    []string      `json:"commands,omitempty"`
}

// aiChatRecord 是持久化到加密保险库中的 AI 历史会话记录。
type aiChatRecord struct {
	ID          string        `json:"id"`
	Scope       string        `json:"scope"`
	Title       string        `json:"title"`
	Pinned      bool          `json:"pinned,omitempty"`
	CreatedAt   time.Time     `json:"createdAt"`
	UpdatedAt   time.Time     `json:"updatedAt"`
	Turns       []aiSavedTurn `json:"turns,omitempty"`
	ChatHistory []ai.Message  `json:"chatHistory,omitempty"`
	Plan        []aiPlanStep  `json:"plan,omitempty"`
	Explanation string        `json:"explanation,omitempty"`
	Command     string        `json:"command,omitempty"`
	Commands    []string      `json:"commands,omitempty"`
}

// aiPanel 是右侧停靠的 AI Agent 侧栏状态（每个标签页各自拥有独立的一份）。
type aiPanel struct {
	open         *ui.Signal[bool]
	query        *ui.Signal[string]
	loading      bool
	loadingSig   *ui.Signal[bool]
	cancel       context.CancelFunc
	reqSeq       uint64
	mode         *ui.Signal[aiPermissionMode]
	explanation  string
	command      string
	commands     []string
	turns        []aiTurn
	chatHistory  []ai.Message
	err          string
	contextError string
	targetOS     string

	// 会话管理：每个终端可保存多条历史对话并自由新开或切换
	convID        string
	convTitle     string
	convPinned    bool
	convCreated   time.Time
	convs         []*aiConversation
	showHistory   *ui.Signal[bool]
	historySearch *ui.Signal[string]
	convSeq       int

	// @ 上下文引用、/ 快捷命令、队列与输入历史
	attachedContexts   []string // "terminal", "host", "sftp", "clipboard", "snippets", "monitor"
	queuedPrompts      []string
	inputHistory       []string
	inputHistIdx       int
	showMentions       *ui.Signal[bool]
	showSlash          *ui.Signal[bool]
	popupIdx           *ui.Signal[int]
	providerID         string
	takeover           *ui.Signal[bool]
	contextSource      string
	showSendPreview    *ui.Signal[bool]
	prevConvSummary    string
	providerSwitchFrom string

	// 历史会话行内重命名状态
	renamingConvID  *ui.Signal[string]
	renameConvDraft *ui.Signal[string]

	// 等待人工审批的工具执行请求
	pendingApproval *aiApproval

	// 结构化执行计划（Plan / Todo）
	plan         []aiPlanStep
	planExpanded *ui.Signal[bool]

	// 工具组折叠、完整输出弹窗、Diff 放大弹窗、审计日志与回滚确认
	expandedToolGroups map[string]bool
	fullOutputOpen     *ui.Signal[bool]
	fullOutputTitle    *ui.Signal[string]
	fullOutputText     *ui.Signal[string]
	fullOutputScroll   *ui.ScrollState
	diffModalOpen      *ui.Signal[bool]
	diffModalTitle     *ui.Signal[string]
	diffModalText      *ui.Signal[string]
	diffModalScroll    *ui.ScrollState
	rollbackTool       *aiToolRecord
	rollbackOpen       *ui.Signal[bool]
	auditOpen          *ui.Signal[bool]
	auditRev           *ui.Signal[int]
	auditScroll        *ui.ScrollState
	attachedImages     []ai.ImageAttachment

	// 滚动状态
	scroll       *ui.ScrollState
	savedScrollY float32

	// confirmDanger 用于代码块点击“填入终端”触发高危命令时的二次确认框
	confirmDanger *ui.Signal[bool]
	pendingCmd    string
	pendingCmdSig *ui.Signal[string]

	// 细粒度视图刷新信号
	streamRev   *ui.Signal[int]
	headerRev   *ui.Signal[int]
	planRev     *ui.Signal[int]
	historyRev  *ui.Signal[int]
	approvalRev *ui.Signal[int]
	composerRev *ui.Signal[int]
	clockTick   *ui.Signal[int]
}

func (s *aiPanel) init() {
	if s == nil {
		return
	}
	if s.open == nil {
		s.open = ui.NewSignal(false)
	}
	if s.query == nil {
		s.query = ui.NewSignal("")
	}
	if s.loadingSig == nil {
		s.loadingSig = ui.NewSignal(s.loading)
	}
	if s.mode == nil {
		s.mode = ui.NewSignal(aiModeAuto)
	}
	if s.showHistory == nil {
		s.showHistory = ui.NewSignal(false)
	}
	if s.historySearch == nil {
		s.historySearch = ui.NewSignal("")
	}
	if s.showMentions == nil {
		s.showMentions = ui.NewSignal(false)
	}
	if s.showSlash == nil {
		s.showSlash = ui.NewSignal(false)
	}
	if s.popupIdx == nil {
		s.popupIdx = ui.NewSignal(0)
	}
	if s.takeover == nil {
		s.takeover = ui.NewSignal(false)
	}
	if s.showSendPreview == nil {
		s.showSendPreview = ui.NewSignal(false)
	}
	if s.renamingConvID == nil {
		s.renamingConvID = ui.NewSignal("")
	}
	if s.renameConvDraft == nil {
		s.renameConvDraft = ui.NewSignal("")
	}
	if s.planExpanded == nil {
		s.planExpanded = ui.NewSignal(false)
	}
	if s.fullOutputOpen == nil {
		s.fullOutputOpen = ui.NewSignal(false)
	}
	if s.fullOutputTitle == nil {
		s.fullOutputTitle = ui.NewSignal("")
	}
	if s.fullOutputText == nil {
		s.fullOutputText = ui.NewSignal("")
	}
	if s.fullOutputScroll == nil {
		s.fullOutputScroll = ui.NewScrollState()
	}
	if s.diffModalOpen == nil {
		s.diffModalOpen = ui.NewSignal(false)
	}
	if s.diffModalTitle == nil {
		s.diffModalTitle = ui.NewSignal("")
	}
	if s.diffModalText == nil {
		s.diffModalText = ui.NewSignal("")
	}
	if s.diffModalScroll == nil {
		s.diffModalScroll = ui.NewScrollState()
	}
	if s.rollbackOpen == nil {
		s.rollbackOpen = ui.NewSignal(false)
	}
	if s.auditOpen == nil {
		s.auditOpen = ui.NewSignal(false)
	}
	if s.auditRev == nil {
		s.auditRev = ui.NewSignal(0)
	}
	if s.auditScroll == nil {
		s.auditScroll = ui.NewScrollState()
	}
	if s.scroll == nil {
		s.scroll = ui.NewScrollState()
	}
	if s.confirmDanger == nil {
		s.confirmDanger = ui.NewSignal(false)
	}
	if s.pendingCmdSig == nil {
		s.pendingCmdSig = ui.NewSignal(s.pendingCmd)
	}
	if s.streamRev == nil {
		s.streamRev = ui.NewSignal(0)
	}
	if s.headerRev == nil {
		s.headerRev = ui.NewSignal(0)
	}
	if s.planRev == nil {
		s.planRev = ui.NewSignal(0)
	}
	if s.historyRev == nil {
		s.historyRev = ui.NewSignal(0)
	}
	if s.approvalRev == nil {
		s.approvalRev = ui.NewSignal(0)
	}
	if s.composerRev == nil {
		s.composerRev = ui.NewSignal(0)
	}
	if s.clockTick == nil {
		s.clockTick = ui.NewSignal(0)
	}
}

func (s *aiPanel) touchHeader() {
	if s != nil {
		s.init()
		s.headerRev.Update(func(n int) int { return n + 1 })
	}
}

func (s *aiPanel) touchStream() {
	if s != nil {
		s.init()
		s.streamRev.Update(func(n int) int { return n + 1 })
	}
}

func (s *aiPanel) touchHistory() {
	if s != nil {
		s.init()
		s.historyRev.Update(func(n int) int { return n + 1 })
	}
}

func (s *aiPanel) touchPlan() {
	if s != nil {
		s.init()
		s.planRev.Update(func(n int) int { return n + 1 })
	}
}

func (s *aiPanel) touchApproval() {
	if s != nil {
		s.init()
		s.approvalRev.Update(func(n int) int { return n + 1 })
	}
}

func (s *aiPanel) touchComposer() {
	if s != nil {
		s.init()
		s.composerRev.Update(func(n int) int { return n + 1 })
	}
}

func (s *aiPanel) touch() {
	if s == nil {
		return
	}
	s.touchHeader()
	s.touchStream()
	s.touchHistory()
	s.touchPlan()
	s.touchApproval()
	s.touchComposer()
}

func (s *aiPanel) setLoading(v bool) {
	if s == nil {
		return
	}
	s.init()
	changed := s.loading != v || s.loadingSig.Peek() != v
	s.loading = v
	s.loadingSig.Set(v)
	if changed {
		s.touchHeader()
		if s.showHistory.Peek() {
			s.touchHistory()
		}
	}
}

func (s *aiPanel) syncLastTurnStatus() {
	if s == nil || len(s.turns) == 0 {
		return
	}
	s.turns[len(s.turns)-1].syncStatus()
}

func (s *aiPanel) setPendingApproval(ap *aiApproval) {
	if s == nil {
		return
	}
	s.init()
	if ap != nil {
		ap.init()
	}
	if s.pendingApproval == ap {
		return
	}
	s.pendingApproval = ap
	s.syncLastTurnStatus()
	s.touchApproval()
	s.touchHeader()
}

func (s *aiPanel) scrollToBottom() {
	if s == nil {
		return
	}
	s.init()
	s.scroll.ScrollTo(0, math.MaxFloat32)
}

func snapshotAIPanel(src *aiPanel) *aiPanel {
	if src == nil {
		return nil
	}
	src.init()
	cp := &aiPanel{
		loading:            src.loading,
		cancel:             src.cancel,
		reqSeq:             src.reqSeq,
		explanation:        src.explanation,
		command:            src.command,
		commands:           src.commands,
		turns:              src.turns,
		chatHistory:        src.chatHistory,
		err:                src.err,
		contextError:       src.contextError,
		targetOS:           src.targetOS,
		convID:             src.convID,
		convTitle:          src.convTitle,
		convPinned:         src.convPinned,
		convCreated:        src.convCreated,
		convs:              src.convs,
		convSeq:            src.convSeq,
		attachedContexts:   src.attachedContexts,
		queuedPrompts:      src.queuedPrompts,
		inputHistory:       src.inputHistory,
		inputHistIdx:       src.inputHistIdx,
		providerID:         src.providerID,
		contextSource:      src.contextSource,
		prevConvSummary:    src.prevConvSummary,
		providerSwitchFrom: src.providerSwitchFrom,
		pendingApproval:    src.pendingApproval,
		plan:               src.plan,
		expandedToolGroups: src.expandedToolGroups,
		rollbackTool:       src.rollbackTool,
		attachedImages:     src.attachedImages,
		savedScrollY:       src.scroll.Y(),
		pendingCmd:         src.pendingCmd,
	}
	cp.init()
	cp.open.Set(src.open.Peek())
	cp.query.Set(src.query.Peek())
	cp.loadingSig.Set(src.loading)
	cp.mode.Set(src.mode.Peek())
	cp.showHistory.Set(src.showHistory.Peek())
	cp.historySearch.Set(src.historySearch.Peek())
	cp.showMentions.Set(src.showMentions.Peek())
	cp.showSlash.Set(src.showSlash.Peek())
	cp.popupIdx.Set(src.popupIdx.Peek())
	cp.takeover.Set(src.takeover.Peek())
	cp.showSendPreview.Set(src.showSendPreview.Peek())
	cp.renamingConvID.Set(src.renamingConvID.Peek())
	cp.renameConvDraft.Set(src.renameConvDraft.Peek())
	cp.planExpanded.Set(src.planExpanded.Peek())
	cp.fullOutputOpen.Set(src.fullOutputOpen.Peek())
	cp.fullOutputTitle.Set(src.fullOutputTitle.Peek())
	cp.fullOutputText.Set(src.fullOutputText.Peek())
	cp.diffModalOpen.Set(src.diffModalOpen.Peek())
	cp.diffModalTitle.Set(src.diffModalTitle.Peek())
	cp.diffModalText.Set(src.diffModalText.Peek())
	cp.rollbackOpen.Set(src.rollbackOpen.Peek())
	cp.auditOpen.Set(src.auditOpen.Peek())
	cp.confirmDanger.Set(src.confirmDanger.Peek())
	cp.pendingCmdSig.Set(src.pendingCmd)
	return cp
}

// restoreFrom 将另一个会话快照的值写回 dst，但始终保持 dst 上各 *ui.Signal / *ui.ScrollState 的指针身份不变，
// 避免保留式视图树中的绑定在切换标签页或新开会话时失效。
func (dst *aiPanel) restoreFrom(src *aiPanel) {
	if dst == nil {
		return
	}
	dst.init()
	if src == nil {
		blank := &aiPanel{}
		blank.init()
		src = blank
	} else {
		src.init()
	}
	dst.loading = src.loading
	dst.cancel = src.cancel
	dst.reqSeq = src.reqSeq
	dst.explanation = src.explanation
	dst.command = src.command
	dst.commands = src.commands
	dst.turns = src.turns
	dst.chatHistory = src.chatHistory
	dst.err = src.err
	dst.contextError = src.contextError
	dst.targetOS = src.targetOS
	dst.convID = src.convID
	dst.convTitle = src.convTitle
	dst.convPinned = src.convPinned
	dst.convCreated = src.convCreated
	dst.convs = src.convs
	dst.convSeq = src.convSeq
	dst.attachedContexts = src.attachedContexts
	dst.queuedPrompts = src.queuedPrompts
	dst.inputHistory = src.inputHistory
	dst.inputHistIdx = src.inputHistIdx
	dst.providerID = src.providerID
	dst.contextSource = src.contextSource
	dst.prevConvSummary = src.prevConvSummary
	dst.providerSwitchFrom = src.providerSwitchFrom
	dst.pendingApproval = src.pendingApproval
	dst.plan = src.plan
	dst.expandedToolGroups = src.expandedToolGroups
	dst.rollbackTool = src.rollbackTool
	dst.attachedImages = src.attachedImages
	dst.savedScrollY = src.savedScrollY
	dst.pendingCmd = src.pendingCmd

	dst.open.Set(src.open.Peek())
	dst.query.Set(src.query.Peek())
	dst.loadingSig.Set(src.loading)
	dst.mode.Set(src.mode.Peek())
	dst.showHistory.Set(src.showHistory.Peek())
	dst.historySearch.Set(src.historySearch.Peek())
	dst.showMentions.Set(src.showMentions.Peek())
	dst.showSlash.Set(src.showSlash.Peek())
	dst.popupIdx.Set(src.popupIdx.Peek())
	dst.takeover.Set(src.takeover.Peek())
	dst.showSendPreview.Set(src.showSendPreview.Peek())
	dst.renamingConvID.Set(src.renamingConvID.Peek())
	dst.renameConvDraft.Set(src.renameConvDraft.Peek())
	dst.planExpanded.Set(src.planExpanded.Peek())
	dst.fullOutputOpen.Set(src.fullOutputOpen.Peek())
	dst.fullOutputTitle.Set(src.fullOutputTitle.Peek())
	dst.fullOutputText.Set(src.fullOutputText.Peek())
	dst.diffModalOpen.Set(src.diffModalOpen.Peek())
	dst.diffModalTitle.Set(src.diffModalTitle.Peek())
	dst.diffModalText.Set(src.diffModalText.Peek())
	dst.rollbackOpen.Set(src.rollbackOpen.Peek())
	dst.auditOpen.Set(src.auditOpen.Peek())
	dst.confirmDanger.Set(src.confirmDanger.Peek())
	dst.pendingCmdSig.Set(src.pendingCmd)
	dst.scroll.ScrollTo(0, src.savedScrollY)
	dst.touch()
}

func (s *aiPanel) convByID(id string) *aiConversation {
	if s == nil || id == "" {
		return nil
	}
	for _, c := range s.convs {
		if c != nil && c.ID == id {
			return c
		}
	}
	return nil
}

type aiSlashCommand struct {
	Cmd       string
	Title     string
	Desc      string
	Prompt    string
	Attach    []string
	IsClear   bool
	IsNew     bool
	IsCompact bool
}

var aiSlashCommands = []aiSlashCommand{
	{
		Cmd:    "/inspect",
		Title:  "服务器配置体检",
		Desc:   "全面检查系统、CPU、内存、磁盘、网络与监听端口",
		Prompt: "这台服务器配置和当前运行状态如何？请主动检查系统内核、CPU、内存、磁盘、网络接口、关键进程与监听端口并汇总成表格。",
		Attach: []string{"host"},
	},
	{
		Cmd:    "/diagnose",
		Title:  "终端报错诊断",
		Desc:   "结合终端最近输出分析报错根因与排查修复方案",
		Prompt: "请读取当前终端最近的输出和报错信息，分析根因并给出排查与修复建议。",
		Attach: []string{"terminal", "host"},
	},
	{
		Cmd:    "/ports",
		Title:  "端口与进程排查",
		Desc:   "查看监听端口、对应服务进程与网络连接状态",
		Prompt: "请检查当前服务器正在监听的端口和主要进程占用情况，列出端口、协议与对应服务。",
		Attach: []string{"host"},
	},
	{
		Cmd:    "/logs",
		Title:  "排查近期异常日志",
		Desc:   "检查系统日志与常见服务异常记录",
		Prompt: "请检查这台主机最近的系统与服务错误日志，定位是否有明显异常或告警。",
		Attach: []string{"host"},
	},
	{
		Cmd:    "/diff-hosts",
		Title:  "对比多机差异",
		Desc:   "只读对比已打开终端会话的系统配置或目录差异",
		Prompt: "请调用 sessions_list 与 session_read / 只读检查，对比当前已打开的多个主机终端会话的关键配置或状态差异，并在表格中注明每条差异来自哪台主机。",
	},
	{
		Cmd:       "/compact",
		Title:     "压缩上下文历史",
		Desc:      "浓缩较早轮次对话为摘要，释放上下文窗口空间",
		IsCompact: true,
	},
	{
		Cmd:   "/new",
		Title: "新开会话",
		Desc:  "保存当前对话到历史并开启新会话",
		IsNew: true,
	},
	{
		Cmd:     "/clear",
		Title:   "清空当前对话",
		Desc:    "重置当前 AI Agent 会话历史与上下文",
		IsClear: true,
	},
}

type aiMentionOption struct {
	ID    string
	Label string
	Desc  string
}

var aiMentionOptions = []aiMentionOption{
	{ID: "terminal", Label: "终端输出", Desc: "附加当前活动终端最近 80 行内容"},
	{ID: "host", Label: "主机信息", Desc: "附加当前主机名、系统、登录用户与工作目录"},
	{ID: "sftp", Label: "SFTP目录", Desc: "附加当前 SFTP 浏览目录与远端路径"},
	{ID: "clipboard", Label: "最近复制", Desc: "附加最近一次复制的终端文本"},
	{ID: "snippets", Label: "代码片段", Desc: "附加已保存的运维代码片段供参考"},
	{ID: "monitor", Label: "监控指标", Desc: "附加当前实时 CPU、内存、磁盘与负载"},
}

func (a *app) activeTargetOS() string {
	t := a.current()
	if t == nil {
		return ""
	}
	if t.local {
		return localOSName()
	}
	return t.host.Distro
}

func (a *app) currentAITabID() int {
	if t := a.current(); t != nil && t.id > 0 {
		return t.id
	}
	return 0
}

// syncAITab 在切换标签页后把当前 a.ai 状态保存回旧标签，并切出新标签独立的 AI 会话与抽屉开关状态。
func (a *app) syncAITab() {
	a.ai.init()
	curID := a.currentAITabID()
	if curID == a.aiActiveTabID {
		return
	}
	if a.aiSessions == nil {
		a.aiSessions = map[int]*aiPanel{}
	}
	saveActiveConversation(&a.ai)

	// 若从空状态（0）打开了第一个真实标签页，且空状态里已有对话或已展开面板，则迁移到新标签页避免会话丢失。
	if a.aiActiveTabID == 0 && curID > 0 {
		hasContent := a.ai.open.Peek() || len(a.ai.turns) > 0 || a.ai.loading || strings.TrimSpace(a.ai.query.Peek()) != ""
		next, exists := a.aiSessions[curID]
		nextEmpty := !exists || next == nil || (!next.open.Peek() && len(next.turns) == 0 && !next.loading)
		if hasContent && nextEmpty {
			a.ai.targetOS = a.activeTargetOS()
			if a.aiTabRedirects == nil {
				a.aiTabRedirects = map[int]int{}
			}
			a.aiTabRedirects[0] = curID
			delete(a.aiSessions, 0)
			a.aiActiveTabID = curID
			a.mergePersistedConvsInto(&a.ai, a.aiScopeKeyForTabID(curID))
			if c := a.ai.convByID(a.ai.convID); c != nil && len(c.Turns) > 0 {
				a.persistAIConversation(curID, c)
			}
			a.ai.touch()
			a.emitAIActivity()
			return
		}
	}

	prev := snapshotAIPanel(&a.ai)
	a.aiSessions[a.aiActiveTabID] = prev

	mode := a.ai.mode.Peek()
	if next, ok := a.aiSessions[curID]; ok && next != nil {
		a.ai.restoreFrom(next)
	} else {
		blank := &aiPanel{
			targetOS: a.activeTargetOS(),
		}
		blank.init()
		blank.mode.Set(mode)
		a.mergePersistedConvsInto(blank, a.aiScopeKeyForTabID(curID))
		a.ai.restoreFrom(blank)
	}
	a.aiActiveTabID = curID
	a.emitAIActivity()
}

// aiSessionForTab 返回指定标签页对应的 AI 会话状态指针，后台协程更新仅作用于发起该轮对话的标签页。
func (a *app) aiSessionForTab(tabID int) *aiPanel {
	a.syncAITab()
	if tabID == 0 {
		if redir, ok := a.aiTabRedirects[0]; ok && redir > 0 {
			tabID = redir
		} else {
			// 无重定向时 0 表示“当前活动标签的 AI 会话”（如外部 MCP 打开新会话的审批归属）；
			// 落到键 0 的孤儿会话上，审批卡片将无处渲染、调用方无限等待。
			tabID = a.aiActiveTabID
		}
	}
	if tabID == a.aiActiveTabID {
		a.ai.init()
		return &a.ai
	}
	if a.aiSessions == nil {
		a.aiSessions = map[int]*aiPanel{}
	}
	if s, ok := a.aiSessions[tabID]; ok && s != nil {
		s.init()
		return s
	}
	s := &aiPanel{}
	s.init()
	a.aiSessions[tabID] = s
	return s
}

func markPendingToolsStopped(turns []aiTurn) {
	for i := range turns {
		turns[i].running = false
		for j := range turns[i].steps {
			for k := range turns[i].steps[j].Tools {
				tl := turns[i].steps[j].Tools[k]
				if tl.Status == toolRunning {
					tl.Status = toolError
					if strings.TrimSpace(tl.Output) == "" {
						tl.Output = "（已中止执行）"
					}
					tl.syncUI()
				} else if tl.Status == toolWaitingApproval {
					tl.Status = toolDenied
					tl.syncUI()
				}
			}
			turns[i].steps[j].init(true)
			turns[i].steps[j].syncContent(true)
			turns[i].steps[j].syncTools()
		}
		turns[i].syncStatus()
	}
}

func stopAIConversation(c *aiConversation) {
	if c == nil {
		return
	}
	c.ReqSeq++
	if c.Cancel != nil {
		c.Cancel()
		c.Cancel = nil
	}
	if c.PendingApproval != nil {
		if c.PendingApproval.tool != nil && c.PendingApproval.tool.Status == toolWaitingApproval {
			c.PendingApproval.tool.Status = toolDenied
			c.PendingApproval.tool.syncUI()
		}
		select {
		case c.PendingApproval.answer <- aiApprovalDecision{}:
		default:
		}
		c.PendingApproval = nil
	}
	c.Loading = false
	markPendingToolsStopped(c.Turns)
}

func stopActiveAIConversation(s *aiPanel) {
	if s == nil {
		return
	}
	s.init()
	s.reqSeq++
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	if s.pendingApproval != nil {
		if s.pendingApproval.tool != nil && s.pendingApproval.tool.Status == toolWaitingApproval {
			s.pendingApproval.tool.Status = toolDenied
			s.pendingApproval.tool.syncUI()
		}
		select {
		case s.pendingApproval.answer <- aiApprovalDecision{}:
		default:
		}
		s.setPendingApproval(nil)
	}
	s.setLoading(false)
	markPendingToolsStopped(s.turns)
}

func stopAISession(s *aiPanel) {
	if s == nil {
		return
	}
	stopActiveAIConversation(s)
	for _, c := range s.convs {
		stopAIConversation(c)
	}
}

func (a *app) closeAISessionForTab(tabID int) {
	if tabID <= 0 {
		return
	}
	a.stopBackgroundJobsForTab(tabID)
	if tabID == a.aiActiveTabID {
		stopAISession(&a.ai)
		mode := a.ai.mode.Peek()
		blank := &aiPanel{}
		blank.init()
		blank.mode.Set(mode)
		a.ai.restoreFrom(blank)
		a.aiActiveTabID = 0
	}
	if s, ok := a.aiSessions[tabID]; ok {
		stopAISession(s)
		delete(a.aiSessions, tabID)
	}
	a.emitAIActivity()
}

func (a *app) stopAllAISessions() {
	a.stopAllBackgroundJobs()
	a.clearAIAudit()
	stopAISession(&a.ai)
	for id, s := range a.aiSessions {
		stopAISession(s)
		delete(a.aiSessions, id)
	}
	a.aiSessions = nil
	a.aiActiveTabID = 0
	blank := &aiPanel{}
	blank.init()
	a.ai.restoreFrom(blank)
	a.emitAIActivity()
	a.closeInlineAI()
}

func convTitleFromTurns(turns []aiTurn) string {
	for _, t := range turns {
		q := strings.TrimSpace(strings.ReplaceAll(t.query, "\n", " "))
		if q == "" {
			continue
		}
		r := []rune(q)
		if len(r) > 36 {
			return string(r[:36]) + "…"
		}
		return q
	}
	return "新会话"
}

func (c *aiConversation) syncFromPanel(s *aiPanel) {
	s.init()
	c.Pinned = s.convPinned
	c.Turns = s.turns
	c.ChatHistory = s.chatHistory
	c.Plan = s.plan
	c.PlanExpanded = s.planExpanded.Peek()
	c.Explanation = s.explanation
	c.Command = s.command
	c.Commands = s.commands
	c.Loading = s.loading
	c.Cancel = s.cancel
	c.ReqSeq = s.reqSeq
	c.Err = s.err
	c.ContextError = s.contextError
	c.Attached = s.attachedContexts
	c.QueuedPrompts = s.queuedPrompts
	c.InputHistory = s.inputHistory
	c.PendingApproval = s.pendingApproval
	c.ProviderID = s.providerID
	c.Takeover = s.takeover.Peek()
	c.ScrollY = s.scroll.Y()
}

func (s *aiPanel) syncFromConv(c *aiConversation) {
	s.init()
	s.convPinned = c.Pinned
	s.turns = c.Turns
	s.chatHistory = c.ChatHistory
	s.plan = c.Plan
	s.planExpanded.Set(c.PlanExpanded)
	s.explanation = c.Explanation
	s.command = c.Command
	s.commands = c.Commands
	s.setLoading(c.Loading)
	s.cancel = c.Cancel
	s.reqSeq = c.ReqSeq
	s.err = c.Err
	s.contextError = c.ContextError
	s.attachedContexts = c.Attached
	s.queuedPrompts = c.QueuedPrompts
	s.inputHistory = c.InputHistory
	if s.pendingApproval != c.PendingApproval {
		s.setPendingApproval(c.PendingApproval)
	}
	s.providerID = c.ProviderID
	s.takeover.Set(c.Takeover)
}

func saveActiveConversation(s *aiPanel) {
	if s == nil {
		return
	}
	s.init()
	if len(s.turns) == 0 && !s.loading && s.convID == "" {
		return
	}
	now := time.Now()
	if s.convID == "" {
		s.convSeq++
		s.convID = vault.NewID()
		s.convCreated = now
	}
	if s.convTitle == "" && len(s.turns) > 0 {
		s.convTitle = convTitleFromTurns(s.turns)
	}
	title := s.convTitle
	if title == "" {
		title = "新会话"
	}
	created := s.convCreated
	if created.IsZero() {
		created = now
	}
	c := s.convByID(s.convID)
	if c == nil {
		c = &aiConversation{ID: s.convID, CreatedAt: created}
		s.convs = append([]*aiConversation{c}, s.convs...)
	}
	c.Title = title
	c.UpdatedAt = now
	c.syncFromPanel(s)
}

func loadConversationInto(s *aiPanel, c *aiConversation) {
	if s == nil || c == nil {
		return
	}
	s.init()
	for i := range c.Turns {
		c.Turns[i].init()
	}
	s.convID = c.ID
	s.convTitle = c.Title
	s.convPinned = c.Pinned
	s.convCreated = c.CreatedAt
	s.syncFromConv(c)
	s.savedScrollY = c.ScrollY
	s.scroll.ScrollTo(0, c.ScrollY)
	s.showHistory.Set(false)
	s.showMentions.Set(false)
	s.showSlash.Set(false)
	s.confirmDanger.Set(false)
	s.pendingCmd = ""
	s.pendingCmdSig.Set("")
	s.inputHistIdx = len(s.inputHistory)
	s.touch()
}

func resetActiveConversationDraft(s *aiPanel, targetOS string) {
	if s == nil {
		return
	}
	s.init()
	open, mode, convs, seq := s.open.Peek(), s.mode.Peek(), s.convs, s.convSeq
	blank := &aiPanel{
		targetOS: targetOS,
		convs:    convs,
		convSeq:  seq,
	}
	blank.init()
	blank.open.Set(open)
	blank.mode.Set(mode)
	s.restoreFrom(blank)
}

// newAIConversation 保存当前会话到本终端历史记录并开启一个新的空白会话。
func (a *app) newAIConversation() {
	a.syncAITab()
	saveActiveConversation(&a.ai)
	resetActiveConversationDraft(&a.ai, a.activeTargetOS())
	a.emitAIActivity()
}

// selectAIConversation 在当前终端内切换到指定历史会话。
func (a *app) selectAIConversation(id string) {
	a.syncAITab()
	if id == a.ai.convID {
		a.ai.showHistory.Set(false)
		return
	}
	saveActiveConversation(&a.ai)
	c := a.ai.convByID(id)
	if c == nil {
		return
	}
	loadConversationInto(&a.ai, c)
}

// deleteAIConversation 删除当前终端内的一条历史会话（若为当前会话则切换回新空白页）。
func (a *app) deleteAIConversation(id string) {
	a.syncAITab()
	idx := slices.IndexFunc(a.ai.convs, func(c *aiConversation) bool { return c != nil && c.ID == id })
	if idx >= 0 {
		stopAIConversation(a.ai.convs[idx])
		a.ai.convs = slices.Delete(a.ai.convs, idx, idx+1)
	}
	if a.ai.convID == id {
		showHist := a.ai.showHistory.Peek()
		stopActiveAIConversation(&a.ai)
		resetActiveConversationDraft(&a.ai, a.activeTargetOS())
		a.ai.showHistory.Set(showHist)
	}
	a.ai.touchHistory()
	a.ai.touchStream()
	a.deletePersistedAIConversation(id)
	a.emitAIActivity()
}

// openAI 打开 AI Agent 侧栏并定位到当前活动环境（保留该标签页自己的对话记录与权限模式）。
func (a *app) openAI() {
	a.syncTabDrawers()
	a.syncAITab()
	a.mergePersistedConvsInto(&a.ai, a.aiScopeKeyForTabID(a.aiActiveTabID))
	a.lastDrawer.Set("ai")
	if cur := a.current(); cur != nil {
		cur.lastDrawer = "ai"
	}
	a.ai.open.Set(true)
	a.ai.targetOS = a.activeTargetOS()
	a.ai.touchHeader()
}

func aiScopeKeyForTab(t *tab) string {
	if t == nil {
		return "global"
	}
	if t.local {
		return "local"
	}
	if id := strings.TrimSpace(t.host.ID); id != "" {
		return "host:" + id
	}
	port := t.host.Port
	if port == 0 {
		port = 22
	}
	return fmt.Sprintf("addr:%s@%s:%d", t.host.User, t.host.Address, port)
}

func (a *app) aiScopeKeyForTabID(tabID int) string {
	if tabID <= 0 {
		return "global"
	}
	return aiScopeKeyForTab(a.tabByID(tabID))
}

func sortAIConversations(convs []*aiConversation) {
	slices.SortStableFunc(convs, func(x, y *aiConversation) int {
		if x == nil && y == nil {
			return 0
		}
		if x == nil {
			return 1
		}
		if y == nil {
			return -1
		}
		if x.Pinned != y.Pinned {
			if x.Pinned {
				return -1
			}
			return 1
		}
		if c := y.UpdatedAt.Compare(x.UpdatedAt); c != 0 {
			return c
		}
		if c := y.CreatedAt.Compare(x.CreatedAt); c != 0 {
			return c
		}
		return cmp.Compare(x.ID, y.ID)
	})
}

func conversationToRecord(scope string, c *aiConversation) aiChatRecord {
	turns := make([]aiSavedTurn, 0, len(c.Turns))
	for _, t := range c.Turns {
		steps := make([]aiSavedStep, 0, len(t.steps))
		for _, s := range t.steps {
			if s == nil {
				continue
			}
			th, thTrunc := sanitizeToolText(s.Thinking, 2048)
			if thTrunc {
				th += "\n...[思考过程已截断]"
			}
			tools := make([]aiSavedTool, 0, len(s.Tools))
			for _, tl := range s.Tools {
				if tl == nil {
					continue
				}
				st := tl.Status
				if st == toolRunning {
					st = toolError
				} else if st == toolWaitingApproval {
					st = toolDenied
				}
				out, outTrunc := sanitizeToolText(tl.Output, 3072)
				if outTrunc {
					out += "\n...[历史保存已截断]"
				}
				tools = append(tools, aiSavedTool{
					ID:      tl.ID,
					Name:    tl.Name,
					Summary: tl.Summary,
					Args:    tl.Args,
					Output:  out,
					Status:  uint8(st),
				})
			}
			steps = append(steps, aiSavedStep{
				Step:            s.Step,
				Thinking:        th,
				ThinkingSeconds: s.ThinkingSeconds,
				Content:         s.Content,
				Tools:           tools,
			})
		}
		turns = append(turns, aiSavedTurn{
			Query:       t.query,
			Prompt:      t.prompt,
			AttachedIDs: slices.Clone(t.attachedIDs),
			ExtraErr:    t.extraErr,
			ContextTags: slices.Clone(t.contextTags),
			Steps:       steps,
			Usage:       t.usage,
			Err:         t.err,
			Explanation: t.explanation,
			Commands:    slices.Clone(t.commands),
		})
	}
	hist := ai.SanitizeMessageSequence(compressChatHistory(c.ChatHistory))
	if len(hist) > 24 {
		hist = ai.SanitizeMessageSequence(hist[len(hist)-24:])
	}
	cleanHist := make([]ai.Message, len(hist))
	for i, m := range hist {
		m.ReasoningContent = ""
		m.ReasoningDetails = nil
		m.Images = nil
		cleanHist[i] = m
	}
	return aiChatRecord{
		ID:          c.ID,
		Scope:       scope,
		Title:       c.Title,
		Pinned:      c.Pinned,
		CreatedAt:   c.CreatedAt,
		UpdatedAt:   c.UpdatedAt,
		Turns:       turns,
		ChatHistory: cleanHist,
		Plan:        slices.Clone(c.Plan),
		Explanation: c.Explanation,
		Command:     c.Command,
		Commands:    slices.Clone(c.Commands),
	}
}

func recordToConversation(rec aiChatRecord) *aiConversation {
	turns := make([]aiTurn, 0, len(rec.Turns))
	for _, st := range rec.Turns {
		steps := make([]*aiStepRecord, 0, len(st.Steps))
		for _, ss := range st.Steps {
			tools := make([]*aiToolRecord, 0, len(ss.Tools))
			for _, tl := range ss.Tools {
				tr := &aiToolRecord{
					ID:      tl.ID,
					Name:    tl.Name,
					Summary: tl.Summary,
					Args:    tl.Args,
					Output:  tl.Output,
					Status:  aiToolStatus(tl.Status),
				}
				tr.init()
				tools = append(tools, tr)
			}
			sr := &aiStepRecord{
				Step:            ss.Step,
				Thinking:        ss.Thinking,
				ThinkingSeconds: ss.ThinkingSeconds,
				Content:         ss.Content,
				Tools:           tools,
			}
			sr.init(true)
			steps = append(steps, sr)
		}
		tr := aiTurn{
			query:       st.Query,
			prompt:      st.Prompt,
			attachedIDs: slices.Clone(st.AttachedIDs),
			extraErr:    st.ExtraErr,
			contextTags: slices.Clone(st.ContextTags),
			steps:       steps,
			usage:       st.Usage,
			err:         st.Err,
			explanation: st.Explanation,
			commands:    slices.Clone(st.Commands),
		}
		tr.init()
		turns = append(turns, tr)
	}
	return &aiConversation{
		ID:           rec.ID,
		Title:        rec.Title,
		Pinned:       rec.Pinned,
		CreatedAt:    rec.CreatedAt,
		UpdatedAt:    rec.UpdatedAt,
		Turns:        turns,
		ChatHistory:  slices.Clone(rec.ChatHistory),
		Plan:         slices.Clone(rec.Plan),
		PlanExpanded: len(rec.Plan) > 0,
		Explanation:  rec.Explanation,
		Command:      rec.Command,
		Commands:     slices.Clone(rec.Commands),
	}
}

func (a *app) persistAIConversation(tabID int, c *aiConversation) {
	a.syncAIVaultState()
	if c == nil || c.ID == "" || len(c.Turns) == 0 || a.aiVault == nil || a.aiVault.State() != vault.Unlocked {
		return
	}
	scope := a.aiScopeKeyForTabID(tabID)
	rec := conversationToRecord(scope, c)
	if err := a.aiVault.Apply([]vault.Change{aiChatChange(rec)}); err != nil {
		return
	}
	if idx := slices.IndexFunc(a.aiChats, func(x aiChatRecord) bool { return x.ID == rec.ID }); idx >= 0 {
		a.aiChats[idx] = rec
	} else {
		a.aiChats = append(a.aiChats, rec)
	}
	slices.SortStableFunc(a.aiChats, func(x, y aiChatRecord) int {
		if cmpRes := y.UpdatedAt.Compare(x.UpdatedAt); cmpRes != 0 {
			return cmpRes
		}
		if cmpRes := y.CreatedAt.Compare(x.CreatedAt); cmpRes != 0 {
			return cmpRes
		}
		return cmp.Compare(x.ID, y.ID)
	})
	a.prunePersistedAIChats()
	a.emitAIChats()
	a.noteAIVaultChanged()

	syncTarget := func(s *aiPanel, sTabID int) {
		if s == nil || sTabID == tabID || a.aiScopeKeyForTabID(sTabID) != scope {
			return
		}
		s.init()
		existing := s.convByID(rec.ID)
		if existing == nil {
			s.convs = append(s.convs, recordToConversation(rec))
			sortAIConversations(s.convs)
			s.touchHistory()
			s.touchStream()
			return
		}
		if existing.Loading {
			return
		}
		cp := recordToConversation(rec)
		*existing = *cp
		sortAIConversations(s.convs)
		if s.convID == rec.ID {
			loadConversationInto(s, existing)
		} else {
			s.touchHistory()
		}
	}
	syncTarget(&a.ai, a.aiActiveTabID)
	for tid, s := range a.aiSessions {
		if tid != a.aiActiveTabID {
			syncTarget(s, tid)
		}
	}
	if s := a.aiSessionForTab(tabID); s != nil {
		s.touchHistory()
	}
}

func (a *app) deletePersistedAIConversation(id string) {
	a.syncAIVaultState()
	if id == "" || a.aiVault == nil || a.aiVault.State() != vault.Unlocked {
		return
	}
	inMem := slices.ContainsFunc(a.aiChats, func(x aiChatRecord) bool { return x.ID == id })
	_, inVault, _ := a.aiVault.Get(id)
	if !inMem && !inVault {
		return
	}
	if err := a.aiVault.Apply([]vault.Change{{Kind: kindAIChat, ID: id, Delete: true}}); err != nil {
		return
	}
	a.aiChats = slices.DeleteFunc(a.aiChats, func(x aiChatRecord) bool { return x.ID == id })
	a.emitAIChats()
	a.noteAIVaultChanged()

	dropFrom := func(s *aiPanel) {
		if s == nil {
			return
		}
		s.init()
		if idx := slices.IndexFunc(s.convs, func(c *aiConversation) bool { return c != nil && c.ID == id }); idx >= 0 {
			stopAIConversation(s.convs[idx])
			s.convs = slices.Delete(s.convs, idx, idx+1)
			s.touchHistory()
			s.touchStream()
		}
		if s.convID == id {
			stopActiveAIConversation(s)
			resetActiveConversationDraft(s, s.targetOS)
		}
	}
	for tid, s := range a.aiSessions {
		if tid != a.aiActiveTabID {
			dropFrom(s)
		}
	}
	a.emitAIActivity()
}

// prunePersistedAIChats 限制独立 AI 分片中会话历史的数量上限（单作用域最多 15 条、全局最多 60 条），避免分片体积无限膨胀。
// 已置顶的会话豁免自动淘汰。
func (a *app) prunePersistedAIChats() {
	const (
		maxPerScope = 15
		maxTotal    = 60
	)
	if a.aiVault == nil || a.aiVault.State() != vault.Unlocked || len(a.aiChats) <= maxPerScope {
		return
	}
	scopeCount := make(map[string]int)
	var changes []vault.Change
	dropIDs := make(map[string]bool)
	kept := 0
	for _, rec := range a.aiChats {
		if rec.Pinned {
			continue
		}
		scopeCount[rec.Scope]++
		if scopeCount[rec.Scope] > maxPerScope || kept >= maxTotal {
			dropIDs[rec.ID] = true
			changes = append(changes, vault.Change{Kind: kindAIChat, ID: rec.ID, Delete: true})
			continue
		}
		kept++
	}
	if len(changes) == 0 {
		return
	}
	if err := a.aiVault.Apply(changes); err != nil {
		return
	}
	a.aiChats = slices.DeleteFunc(a.aiChats, func(x aiChatRecord) bool { return dropIDs[x.ID] })
	dropFrom := func(s *aiPanel) {
		if s == nil {
			return
		}
		prev := len(s.convs)
		s.convs = slices.DeleteFunc(s.convs, func(c *aiConversation) bool {
			return c != nil && dropIDs[c.ID] && c.ID != s.convID && !c.Loading
		})
		if len(s.convs) != prev {
			s.touchHistory()
		}
	}
	dropFrom(&a.ai)
	for tid, s := range a.aiSessions {
		if tid != a.aiActiveTabID {
			dropFrom(s)
		}
	}
}

func (a *app) mergePersistedConvsInto(s *aiPanel, scope string) {
	if s == nil || len(a.aiChats) == 0 {
		return
	}
	s.init()
	seen := make(map[string]bool, len(s.convs))
	for _, c := range s.convs {
		if c != nil && c.ID != "" {
			seen[c.ID] = true
		}
	}
	added := false
	for _, rec := range a.aiChats {
		if rec.Scope != scope || rec.ID == "" || seen[rec.ID] {
			continue
		}
		s.convs = append(s.convs, recordToConversation(rec))
		seen[rec.ID] = true
		added = true
	}
	if added {
		sortAIConversations(s.convs)
		s.touchHistory()
		s.touchStream()
	}
}

func (a *app) hydrateAISessionsFromVault() {
	a.mergePersistedConvsInto(&a.ai, a.aiScopeKeyForTabID(a.aiActiveTabID))
	for tid, s := range a.aiSessions {
		if tid != a.aiActiveTabID {
			a.mergePersistedConvsInto(s, a.aiScopeKeyForTabID(tid))
		}
	}
}

func (a *app) flushAIConversationsOnExit() {
	saveActiveConversation(&a.ai)
	flushPanel := func(s *aiPanel, tabID int) {
		if s == nil {
			return
		}
		for _, c := range s.convs {
			if c != nil && c.Loading && len(c.Turns) > 0 {
				a.persistAIConversation(tabID, c)
			}
		}
	}
	flushPanel(&a.ai, a.aiActiveTabID)
	for tid, s := range a.aiSessions {
		if tid != a.aiActiveTabID {
			flushPanel(s, tid)
		}
	}
}

// toggleAI 切换 AI Agent 侧栏展开与收起，不丢失已有对话。
func (a *app) toggleAI() {
	a.syncTabDrawers()
	a.ai.init()
	if a.ai.open.Peek() {
		a.ai.open.Set(false)
		a.focusWorkspace()
		return
	}
	a.openAI()
}

// clearAIChat 清空当前正在查看的对话并停止该对话进行中的请求（保留其他历史会话）。
func (a *app) clearAIChat() {
	a.syncAITab()
	if a.ai.convID != "" {
		a.deleteAIConversation(a.ai.convID)
		a.ai.showHistory.Set(false)
		return
	}
	a.stopAIRequest()
	resetActiveConversationDraft(&a.ai, a.activeTargetOS())
	a.emitAIActivity()
}

// openAIExplain 打开 AI Agent 并立即分析传入的报错文本。
func (a *app) openAIExplain(errorText string) {
	a.openAI()
	a.ai.contextError = strings.TrimSpace(errorText)
	a.ai.touchStream()
	a.ai.touchComposer()
	if a.ai.contextError != "" {
		a.attachAIContext("terminal")
		a.runAIExplain()
	}
}

// openAIExplainFromActivePane 优先提取当前终端选区，其次为同窗格近期复制内容，最后回退到活动终端末尾 80 行并启动分析。
func (a *app) openAIExplainFromActivePane() {
	cur := a.current()
	tabID, paneID, paneIdx, paneTotal := 0, 0, 1, 1
	if cur != nil {
		tabID = cur.id
		if cur.focus != nil {
			paneID = cur.focus.id
		}
		if cur.root != nil && paneID > 0 {
			_, idx, total := paneLeafIndexAndFind(cur.root, paneID)
			if total > 0 {
				paneTotal = total
			}
			if idx > 0 {
				paneIdx = idx
			}
		}
	}
	paneName := "当前窗格"
	if paneTotal > 1 {
		paneName = fmt.Sprintf("窗格 #%d", paneIdx)
	}

	var text, src string
	if cur != nil && cur.focus != nil && cur.focus.term != nil {
		if sel := cur.focus.term.Selection(); sel.Selected {
			if trimmed := strings.TrimSpace(sel.Text); trimmed != "" {
				text = trimmed
				src = paneName + " · 当前选区"
			}
		}
	}
	if text == "" {
		sameTab := a.lastCopiedTabID == 0 || (tabID > 0 && a.lastCopiedTabID == tabID)
		samePane := a.lastCopiedPaneID == 0 || (paneID > 0 && a.lastCopiedPaneID == paneID)
		if !a.lastCopiedAt.IsZero() && time.Since(a.lastCopiedAt) <= 15*time.Second && sameTab && samePane {
			text = strings.TrimSpace(a.lastCopiedText)
			if text != "" {
				src = paneName + " · 最近复制"
			}
		}
	}
	if text == "" {
		text = a.captureActiveTerminalTail(80)
		if text != "" {
			src = paneName + " · 末尾 80 行"
		}
	}
	a.openAI()
	a.ai.contextSource = src
	a.openAIExplain(text)
}

func (a *app) captureActiveTerminalTail(maxLines int) string {
	t := a.current()
	if t == nil || t.focus == nil || t.focus.term == nil {
		return ""
	}
	return captureTermTail(t.focus.term.Text(), maxLines)
}

func (a *app) attachAIContext(id string) {
	a.ai.init()
	for _, existing := range a.ai.attachedContexts {
		if existing == id {
			return
		}
	}
	a.ai.attachedContexts = append(a.ai.attachedContexts, id)
	a.ai.touchComposer()
}

func (a *app) removeAIContext(id string) {
	a.ai.init()
	var out []string
	for _, existing := range a.ai.attachedContexts {
		if existing != id {
			out = append(out, existing)
		}
	}
	a.ai.attachedContexts = out
	a.ai.touchComposer()
}

func mentionLabel(id string) string {
	for _, opt := range aiMentionOptions {
		if opt.ID == id {
			return "@" + opt.Label
		}
	}
	return "@" + id
}

func (a *app) buildAttachedContextBlock(snap aiSessionSnapshot, attached []string, extraErr string) (tags []string, block string) {
	var parts []string
	seen := map[string]bool{}
	for _, id := range attached {
		if seen[id] {
			continue
		}
		seen[id] = true
		switch id {
		case "terminal":
			tags = append(tags, "@终端输出")
			tail := strings.TrimSpace(extraErr)
			if tail == "" {
				if t := a.targetTabForSnapshot(snap); t != nil && t.focus != nil && t.focus.term != nil {
					tail = captureTermTail(t.focus.term.Text(), 80)
				}
			}
			if tail != "" {
				if !a.local.DisableAIRedact {
					tail, _ = ai.RedactSecrets(tail)
				}
				parts = append(parts, "[附加终端输出]\n"+tail)
			}
		case "host":
			tags = append(tags, "@主机信息")
			if snap.hasTab {
				parts = append(parts, fmt.Sprintf("[附加主机信息]\n名称=%s 地址=%s:%d 用户=%s 目录=%s 系统=%s 生产环境=%v",
					snap.hostName, snap.hostAddr, snap.hostPort, snap.liveUser, snap.liveDir, snap.distro, snap.production))
			}
		case "sftp":
			tags = append(tags, "@SFTP目录")
			if snap.sftpDir != "" {
				parts = append(parts, "[附加 SFTP 目录]\n当前 SFTP 路径="+snap.sftpDir)
			} else if snap.liveDir != "" {
				parts = append(parts, "[附加 SFTP 目录]\n当前工作目录="+snap.liveDir)
			}
		case "clipboard":
			tags = append(tags, "@最近复制")
			if clip := strings.TrimSpace(a.lastCopiedText); clip != "" {
				if !a.local.DisableAIRedact {
					clip, _ = ai.RedactSecrets(clip)
				}
				parts = append(parts, "[附加最近复制内容]\n"+clip)
			}
		case "snippets":
			tags = append(tags, "@代码片段")
			if len(a.snippets) > 0 {
				var sb strings.Builder
				sb.WriteString("[附加已保存代码片段]\n")
				limit := min(len(a.snippets), 20)
				for i := 0; i < limit; i++ {
					sn := a.snippets[i]
					body := sn.Body
					if !a.local.DisableAIRedact {
						body, _ = ai.RedactSecrets(body)
					}
					sb.WriteString(fmt.Sprintf("- %s:\n%s\n", sn.Name, body))
				}
				parts = append(parts, strings.TrimSpace(sb.String()))
			}
		case "monitor":
			tags = append(tags, "@监控指标")
			st := snap.monitorStats
			if st.HasCPU || st.MemTotalBytes > 0 || st.DiskTotalBytes > 0 {
				parts = append(parts, fmt.Sprintf("[附加实时监控指标]\nCPU=%.1f%% 内存=%s/%s 根分区=%s/%s Load1=%.2f 网络Rx=%s Tx=%s",
					st.CPUPercent, formatBytes(st.MemUsedBytes), formatBytes(st.MemTotalBytes),
					formatBytes(st.DiskUsedBytes), formatBytes(st.DiskTotalBytes),
					st.Load1, formatRate(st.NetRxBytesPerSec), formatRate(st.NetTxBytesPerSec)))
			}
		}
	}
	if extraErr != "" && !seen["terminal"] {
		if !a.local.DisableAIRedact {
			extraErr, _ = ai.RedactSecrets(extraErr)
		}
		parts = append(parts, "[终端报错输出]\n"+extraErr)
	}
	return tags, strings.Join(parts, "\n\n")
}

// compressChatHistory 对早期工具返回消息做摘要截断，避免长会话把大量 12~32KB 工具输出持续塞入上下文窗口。
func compressChatHistory(msgs []ai.Message) []ai.Message {
	if len(msgs) <= 6 {
		return msgs
	}
	cutoff := len(msgs) - 6
	out := make([]ai.Message, len(msgs))
	for i, m := range msgs {
		if i < cutoff && m.Role == "tool" && len(m.Content) > 600 {
			runes := []rune(m.Content)
			if len(runes) > 300 {
				m.Content = string(runes[:300]) + "\n...[早期工具输出已摘要折叠]"
			}
		}
		out[i] = m
	}
	return out
}

// runAIGenerate 发起一轮多步流式 Agent 执行。
func (a *app) runAIGenerate() {
	a.syncAITab()
	query := strings.TrimSpace(a.ai.query.Peek())
	if query == "" {
		return
	}
	if len(a.ai.inputHistory) == 0 || a.ai.inputHistory[len(a.ai.inputHistory)-1] != query {
		a.ai.inputHistory = append(a.ai.inputHistory, query)
		if len(a.ai.inputHistory) > 50 {
			a.ai.inputHistory = a.ai.inputHistory[len(a.ai.inputHistory)-50:]
		}
	}
	a.ai.inputHistIdx = len(a.ai.inputHistory)
	a.startAgentRun(query, query, a.ai.attachedContexts, "")
	a.ai.query.Set("")
	a.ai.attachedContexts = nil
	a.ai.showMentions.Set(false)
	a.ai.showSlash.Set(false)
	a.ai.touchComposer()
}

// runAIExplain 异步调用 AI 分析终端报错。
func (a *app) runAIExplain() {
	a.syncAITab()
	errText := strings.TrimSpace(a.ai.contextError)
	if errText == "" {
		return
	}
	a.startAgentRun("分析终端报错", "请分析以下终端报错输出的原因，如需要可继续检查主机状态并给出修复建议。", []string{"terminal"}, errText)
	a.ai.contextError = ""
	a.ai.touchStream()
	a.ai.touchComposer()
}

func (a *app) startAgentRun(displayQuery, promptText string, attached []string, extraErr string) {
	a.startAgentRunAt(displayQuery, promptText, attached, extraErr, -1)
}

func (a *app) startAgentRunAt(displayQuery, promptText string, attached []string, extraErr string, replaceTurnIdx int) {
	a.startAgentRunAtWithMode(displayQuery, promptText, attached, extraErr, replaceTurnIdx, nil)
}

func (a *app) startAgentRunAtWithMode(displayQuery, promptText string, attached []string, extraErr string, replaceTurnIdx int, overrideMode *aiPermissionMode) {
	a.syncAITab()
	targetTabID := a.currentAITabID()
	a.ai.showHistory.Set(false)

	if a.ai.cancel != nil {
		a.ai.cancel()
		a.ai.cancel = nil
	}
	if a.ai.pendingApproval != nil {
		if a.ai.pendingApproval.tool != nil && a.ai.pendingApproval.tool.Status == toolWaitingApproval {
			a.ai.pendingApproval.tool.Status = toolDenied
			a.ai.pendingApproval.tool.syncUI()
		}
		select {
		case a.ai.pendingApproval.answer <- aiApprovalDecision{}:
		default:
		}
		a.ai.setPendingApproval(nil)
	}

	cfg := a.activeAIConfig()
	if curConv := a.ai.convByID(a.ai.convID); curConv != nil && curConv.ProviderID != "" && cfg.ID != "" && curConv.ProviderID != cfg.ID && len(a.ai.chatHistory) > 0 {
		a.isolateConversationOnProviderChange(curConv.ProviderID, cfg.ID)
	}

	client := a.aiClient()
	parentCtx := a.vaultCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithCancel(parentCtx)

	a.ai.reqSeq++
	seq := a.ai.reqSeq
	a.ai.setLoading(true)
	a.ai.cancel = cancel
	a.ai.err = ""

	snap := a.captureAISessionSnapshot()
	if snap.hostAIPolicy == hosts.AIPolicyDisabled {
		cancel()
		a.ai.setLoading(false)
		a.ai.cancel = nil
		a.ai.err = "当前主机已配置「禁止 AI 访问」策略，可在主机编辑 → 高级中修改。"
		a.ai.touchStream()
		a.emitAIActivity()
		return
	}
	if snap.hostAIPolicy == hosts.AIPolicyLocalOnly && !isLoopbackAIBaseURL(cfg.BaseURL) {
		cancel()
		a.ai.setLoading(false)
		a.ai.cancel = nil
		a.ai.err = "当前主机仅允许使用本地 AI 模型（如 Ollama 127.0.0.1），禁止发送至云端端点。"
		a.ai.touchStream()
		a.emitAIActivity()
		return
	}

	mode := a.ai.mode.Peek()
	if overrideMode != nil {
		mode = *overrideMode
	}
	if snap.hostAIPolicy == hosts.AIPolicyReadOnly {
		mode = aiModeObserver
	}
	redact := !a.local.DisableAIRedact
	allowRx, denyRx, redactRx := a.compiledAIRegexes()
	tags, ctxBlock := a.buildAttachedContextBlock(snap, attached, extraErr)
	if a.ai.contextSource != "" && extraErr != "" {
		tags = append([]string{a.ai.contextSource}, tags...)
	}
	imgs := slices.Clone(a.ai.attachedImages)
	a.ai.attachedImages = nil
	if len(imgs) > 0 {
		tags = append(tags, fmt.Sprintf("图片×%d", len(imgs)))
	}

	userContent := promptText
	if ctxBlock != "" {
		userContent = ctxBlock + "\n\n用户请求：" + promptText
	}
	if redact {
		redactedUser, nRedacted := ai.RedactSecretsWithCustom(userContent, redactRx)
		userContent = redactedUser
		if nRedacted > 0 {
			tags = append(tags, fmt.Sprintf("已脱敏 %d 处", nRedacted))
		}
		displayQuery, _ = ai.RedactSecretsWithCustom(displayQuery, redactRx)
	}
	a.ai.providerID = cfg.ID
	a.ai.prevConvSummary = ""
	a.ai.providerSwitchFrom = ""

	if replaceTurnIdx >= 0 && replaceTurnIdx < len(a.ai.turns) {
		hs := a.ai.turns[replaceTurnIdx].historyStart
		if hs >= 0 && hs <= len(a.ai.chatHistory) {
			a.ai.chatHistory = slices.Clone(a.ai.chatHistory[:hs])
		}
	}
	historyStart := len(a.ai.chatHistory)

	modelName := strings.TrimSpace(cfg.Model)
	if modelName == "" {
		modelName = strings.TrimSpace(cfg.Name)
	}

	newTurn := aiTurn{
		query:        displayQuery,
		prompt:       promptText,
		attachedIDs:  slices.Clone(attached),
		extraErr:     extraErr,
		contextTags:  tags,
		running:      true,
		startedAt:    time.Now(),
		modelName:    modelName,
		historyStart: historyStart,
	}
	newTurn.init()
	turnIdx := len(a.ai.turns)
	if replaceTurnIdx >= 0 && replaceTurnIdx < len(a.ai.turns) {
		turnIdx = replaceTurnIdx
		a.ai.turns[turnIdx] = newTurn
	} else {
		a.ai.turns = append(a.ai.turns, newTurn)
	}
	saveActiveConversation(&a.ai)
	a.ai.touchStream()
	a.ai.touchComposer()
	a.ai.touchHeader()
	a.ai.scrollToBottom()
	a.emitAIActivity()

	targetConvID := a.ai.convID
	curConv := a.ai.convByID(targetConvID)
	if curConv != nil && curConv.OutputStore == nil {
		curConv.OutputStore = ai.NewToolOutputStore()
	}
	var turnStore *ai.ToolOutputStore
	var allowedProgs map[string]bool
	if curConv != nil {
		turnStore = curConv.OutputStore
		allowedProgs = maps.Clone(curConv.SessionAllowedProgs)
	}
	if turnStore == nil {
		turnStore = ai.NewToolOutputStore()
	}

	sysMsg := ai.Message{Role: "system", Content: agentSystemPrompt(snap, mode)}
	compressed := compressChatHistory(a.ai.chatHistory)
	history := make([]ai.Message, 0, len(compressed)+2)
	history = append(history, sysMsg)
	history = append(history, compressed...)
	history = append(history, ai.Message{Role: "user", Content: userContent, Images: imgs})
	tools := append(agentToolDefinitions(), a.externalMCPToolDefinitions()...)
	if cfg.ToolsUnsupported {
		tools = nil
	}
	ctxWin := a.effectiveAIContextWindow()
	maxSteps := a.effectiveAIMaxSteps()

	updateConv := func(fn func(c *aiConversation)) {
		sess := a.aiSessionForTab(targetTabID)
		c := sess.convByID(targetConvID)
		if c == nil || seq != c.ReqSeq {
			return
		}
		fn(c)
		c.UpdatedAt = time.Now()
		if sess.convID == targetConvID {
			prevErr := sess.err
			prevTurns := len(sess.turns)
			sess.syncFromConv(c)
			if sess.err != prevErr || len(sess.turns) != prevTurns {
				sess.touchStream()
			}
		}
	}

	ensureStep := func(c *aiConversation, stepNum int) *aiStepRecord {
		if turnIdx >= len(c.Turns) {
			return nil
		}
		for _, s := range c.Turns[turnIdx].steps {
			if s.Step == stepNum {
				s.init(false)
				return s
			}
		}
		s := &aiStepRecord{Step: stepNum}
		s.init(false)
		c.Turns[turnIdx].steps = append(c.Turns[turnIdx].steps, s)
		c.Turns[turnIdx].syncSteps()
		return s
	}

	go func() {
		var mu sync.Mutex
		lastProgressPost := time.Time{}
		toolByID := map[string]*aiToolRecord{}
		turnState := &aiTurnExecState{
			outputStore:    turnStore,
			sessionAllowed: allowedProgs,
			redact:         redact,
			allowRegex:     allowRx,
			denyRegex:      denyRx,
			customRedact:   redactRx,
		}
		defer turnState.close()

		hbDone := make(chan struct{})
		defer close(hbDone)
		if a.post != nil {
			go func() {
				ticker := time.NewTicker(time.Second)
				defer ticker.Stop()
				for {
					select {
					case <-hbDone:
						return
					case <-ctx.Done():
						return
					case <-ticker.C:
						a.post(func() {
							a.ai.init()
							a.ai.clockTick.Update(func(n int) int { return n + 1 })
						})
					}
				}
			}()
		}

		res, err := ai.RunAgent(ctx, ai.AgentRunConfig{
			Client:           client,
			Messages:         history,
			Tools:            tools,
			MaxSteps:         maxSteps,
			ContextWindow:    ctxWin,
			EnableCompaction: true,
			IsReadOnlyTool:   isReadOnlyAgentTool,
			ExecuteToolStream: func(tctx context.Context, call ai.ToolCall, onProgress func(string)) (string, bool) {
				mu.Lock()
				rec := toolByID[call.ID]
				mu.Unlock()
				return a.executeAgentToolStream(tctx, targetConvID, seq, snap, mode, turnState, rec, call, onProgress)
			},
			OnEvent: func(ev ai.AgentEvent) {
				switch ev.Kind {
				case ai.EventCompacted:
					notice := ev.CompactedNotice
					a.post(func() {
						updateConv(func(c *aiConversation) {
							if turnIdx < len(c.Turns) {
								c.Turns[turnIdx].compactedNotice = notice
								c.Turns[turnIdx].syncStatus()
							}
						})
					})
				case ai.EventRetrying:
					notice := ev.RetryNotice
					a.post(func() {
						updateConv(func(c *aiConversation) {
							if turnIdx < len(c.Turns) {
								c.Turns[turnIdx].retryNotice = notice
								c.Turns[turnIdx].syncStatus()
							}
						})
					})
				case ai.EventStepStart:
					stepNum := ev.Step
					a.post(func() {
						updateConv(func(c *aiConversation) {
							if turnIdx < len(c.Turns) {
								c.Turns[turnIdx].retryNotice = ""
								_ = ensureStep(c, stepNum)
								c.Turns[turnIdx].syncStatus()
							}
						})
					})
				case ai.EventStepProgress:
					now := time.Now()
					mu.Lock()
					shouldPost := now.Sub(lastProgressPost) >= 45*time.Millisecond
					if shouldPost {
						lastProgressPost = now
					}
					mu.Unlock()
					if !shouldPost {
						return
					}
					stepNum := ev.Step
					th, thSec, ct, usage := ev.Thinking, ev.ThinkingSeconds, ev.Content, ev.TotalUsage
					a.post(func() {
						updateConv(func(c *aiConversation) {
							s := ensureStep(c, stepNum)
							if s == nil {
								return
							}
							prevPhase, prevKind := aiTurnActivityStatus(&c.Turns[turnIdx], c.PendingApproval)
							prevThink, prevSec := s.Thinking, s.ThinkingSeconds
							s.Thinking = th
							s.ThinkingSeconds = thSec
							s.Content = ct
							c.Turns[turnIdx].usage = usage
							s.syncContent(false)
							if th != prevThink || thSec != prevSec {
								s.syncThinking()
							}
							nextPhase, nextKind := aiTurnActivityStatus(&c.Turns[turnIdx], c.PendingApproval)
							if nextPhase != prevPhase || nextKind != prevKind {
								c.Turns[turnIdx].syncStatus()
							}
						})
					})
				case ai.EventToolStart:
					summary, args := summarizeToolCall(ev.ToolCall)
					paneLbl := "主窗格"
					if snap.paneCount > 1 && snap.paneIndex > 0 {
						paneLbl = fmt.Sprintf("窗格 #%d", snap.paneIndex)
					}
					mutating := !isReadOnlyAgentTool(ev.ToolCall)
					rec := &aiToolRecord{
						ID:        ev.ToolCall.ID,
						Name:      ev.ToolCall.Function.Name,
						Summary:   summary,
						Args:      args,
						Status:    toolRunning,
						StepNum:   ev.Step,
						PaneLabel: paneLbl,
						StartedAt: time.Now(),
					}
					mu.Lock()
					toolByID[ev.ToolCall.ID] = rec
					mu.Unlock()
					stepNum := ev.Step
					a.post(func() {
						updateConv(func(c *aiConversation) {
							s := ensureStep(c, stepNum)
							if s == nil {
								return
							}
							rec.init()
							s.Tools = append(s.Tools, rec)
							if mutating && turnIdx < len(c.Turns) {
								c.Turns[turnIdx].hadMutatingTool = true
							}
							s.syncTools()
							c.Turns[turnIdx].syncStatus()
						})
					})
				case ai.EventToolProgress:
					mu.Lock()
					rec := toolByID[ev.ToolCall.ID]
					mu.Unlock()
					partial := ev.ToolOutput
					a.post(func() {
						updateConv(func(c *aiConversation) {
							if rec == nil || rec.Status != toolRunning {
								return
							}
							rec.Output = partial
							rec.syncUI()
						})
					})
				case ai.EventToolDone:
					mu.Lock()
					rec := toolByID[ev.ToolCall.ID]
					mu.Unlock()
					out, isErr := ev.ToolOutput, ev.ToolError
					a.post(func() {
						updateConv(func(c *aiConversation) {
							if rec == nil {
								return
							}
							prevStatus := rec.Status
							rec.Output = out
							if rec.Status != toolDenied && rec.Status != toolUnknown {
								if isErr {
									rec.Status = toolError
								} else {
									rec.Status = toolDone
								}
							} else if rec.Status == toolUnknown && turnIdx < len(c.Turns) {
								c.Turns[turnIdx].hasUnknownOutcome = true
							}
							rec.syncUI()
							if rec.Status != prevStatus {
								if s := ensureStep(c, rec.StepNum); s != nil {
									s.syncTools()
								}
							}
							c.Turns[turnIdx].syncStatus()
						})
					})
				case ai.EventStepDone:
					stepNum := ev.Step
					th, thSec, ct, usage := ev.Thinking, ev.ThinkingSeconds, ev.Content, ev.TotalUsage
					a.post(func() {
						updateConv(func(c *aiConversation) {
							s := ensureStep(c, stepNum)
							if s == nil {
								return
							}
							s.Thinking = th
							s.ThinkingSeconds = thSec
							s.Content = ct
							c.Turns[turnIdx].usage = usage
							s.syncContent(true)
							s.syncThinking()
							c.Turns[turnIdx].syncStatus()
						})
					})
				}
			},
		})

		a.post(func() {
			canceled := ctx.Err() == context.Canceled
			cancel()
			if !a.vaultOpen() {
				return
			}
			if canceled {
				// 即使中途停止，也将已完成的工具调用与部分上下文保留并落盘，方便用户追问继续。
				// 校验 ReqSeq，避免旧请求取消回调覆写新发起重试的对话历史（stopAIConversation 会将 ReqSeq 递增 1）。
				sess := a.aiSessionForTab(targetTabID)
				if c := sess.convByID(targetConvID); c != nil && !c.Loading && (c.ReqSeq == seq || c.ReqSeq == seq+1) {
					if res != nil && len(res.Messages) > 1 {
						c.ChatHistory = ai.SanitizeMessageSequence(res.Messages[1:])
					} else {
						c.ChatHistory = append(c.ChatHistory,
							ai.Message{Role: "user", Content: userContent},
							ai.Message{Role: "assistant", Content: "（该轮回复已被用户中止）"},
						)
					}
					if sess.convID == targetConvID {
						sess.chatHistory = c.ChatHistory
						sess.touchHeader()
					}
					a.persistAIConversation(targetTabID, c)
					a.emitAIActivity()
				}
				return
			}
			updateConv(func(c *aiConversation) {
				c.Loading = false
				c.Cancel = nil
				c.PendingApproval = nil
				if turnIdx < len(c.Turns) {
					c.Turns[turnIdx].running = false
					for _, s := range c.Turns[turnIdx].steps {
						s.syncContent(true)
						s.syncThinking()
					}
				}
				if err != nil {
					msg := friendlyAIError(err)
					c.Err = msg
					if turnIdx < len(c.Turns) {
						c.Turns[turnIdx].err = msg
						c.Turns[turnIdx].syncStatus()
					}
					a.persistAIConversation(targetTabID, c)
					a.emitAIActivity()
					return
				}
				finishConversationTurn(c, turnIdx, userContent, res)
				if turnIdx < len(c.Turns) {
					c.Turns[turnIdx].syncStatus()
				}
				a.persistAIConversation(targetTabID, c)
				if sess := a.aiSessionForTab(targetTabID); sess != nil {
					var nextPrompt string
					if len(c.QueuedPrompts) > 0 {
						nextPrompt = c.QueuedPrompts[0]
						c.QueuedPrompts = c.QueuedPrompts[1:]
						if sess.convID == targetConvID {
							sess.queuedPrompts = c.QueuedPrompts
							sess.touchComposer()
						}
					}
					if sess.convID == targetConvID {
						sess.syncFromConv(c)
						sess.touchHeader()
						if turnIdx < len(c.Turns) && len(c.Turns[turnIdx].steps) == 0 {
							sess.touchStream()
						}
					}
					a.emitAIActivity()
					if nextPrompt != "" && targetTabID == a.aiActiveTabID && sess.convID == targetConvID {
						a.startAgentRun(nextPrompt, nextPrompt, nil, "")
					}
				}
			})
		})
	}()
}

func finishConversationTurn(c *aiConversation, turnIdx int, userContent string, res *ai.AgentRunResult) {
	if c == nil || res == nil {
		return
	}
	parsed := ai.ParseMarkdown(res.FinalText)
	var cmds []string
	var explain string
	// 如果模型（或测试桩）返回经典 JSON {"explanation":..., "command":...}，转换为可渲染 Markdown
	if parsedResult := ai.ParseCommandText(res.FinalText); parsedResult != nil && (parsedResult.Command != "" || parsedResult.Explanation != "") {
		if strings.HasPrefix(strings.TrimSpace(res.FinalText), "{") {
			var md strings.Builder
			if parsedResult.Explanation != "" {
				md.WriteString(parsedResult.Explanation)
			}
			for _, cmd := range parsedResult.Commands {
				if md.Len() > 0 {
					md.WriteString("\n\n")
				}
				md.WriteString("```bash\n" + cmd + "\n```")
			}
			if turnIdx < len(c.Turns) {
				steps := c.Turns[turnIdx].steps
				if len(steps) > 0 {
					steps[len(steps)-1].Content = md.String()
					steps[len(steps)-1].syncContent(true)
				}
			}
			explain = parsedResult.Explanation
			cmds = parsedResult.Commands
		}
	}
	if len(cmds) == 0 {
		for _, blk := range parsed {
			if blk.Kind == ai.BlockCode && strings.TrimSpace(blk.Code) != "" {
				cmds = append(cmds, strings.TrimSpace(blk.Code))
			} else if blk.Kind == ai.BlockParagraph && explain == "" {
				explain = blk.Text
			}
		}
		if explain == "" {
			explain = res.FinalText
		}
	}

	c.Explanation = explain
	c.Commands = cmds
	if len(cmds) > 0 {
		c.Command = cmds[0]
	} else {
		c.Command = ""
	}
	if turnIdx < len(c.Turns) {
		c.Turns[turnIdx].explanation = explain
		c.Turns[turnIdx].commands = cmds
		c.Turns[turnIdx].usage = res.Usage
		c.Turns[turnIdx].reachedMax = res.ReachedMax
		if res.ReachedMax {
			c.Turns[turnIdx].err = "已达到单轮最大工具调用步数（20 步），可点击「继续执行」或追问让我深入排查。"
		}
		c.Turns[turnIdx].syncStatus()
	}

	// 将本轮消息写入上下文历史（保留多轮 tool/assistant 记录，剥离临时 system 提示）
	if len(res.Messages) > 1 {
		c.ChatHistory = append([]ai.Message(nil), res.Messages[1:]...)
	} else {
		c.ChatHistory = append(c.ChatHistory,
			ai.Message{Role: "user", Content: userContent},
			ai.Message{Role: "assistant", Content: res.FinalText},
		)
	}
}

func (a *app) stopAIRequest() {
	a.syncAITab()
	if c := a.ai.convByID(a.ai.convID); c != nil {
		stopAIConversation(c)
	}
	a.ai.reqSeq++
	if a.ai.cancel != nil {
		a.ai.cancel()
		a.ai.cancel = nil
	}
	if a.ai.pendingApproval != nil {
		if a.ai.pendingApproval.tool != nil && a.ai.pendingApproval.tool.Status == toolWaitingApproval {
			a.ai.pendingApproval.tool.Status = toolDenied
			a.ai.pendingApproval.tool.syncUI()
		}
		select {
		case a.ai.pendingApproval.answer <- aiApprovalDecision{}:
		default:
		}
		a.ai.setPendingApproval(nil)
	}
	a.ai.setLoading(false)
	markPendingToolsStopped(a.ai.turns)
	a.emitAIActivity()
}

// insertCommandToTerminal 将单行命令安全填入当前激活窗格的终端，绝不自动执行（不发送回车换行）。
func (a *app) insertCommandToTerminal(cmd string) {
	a.ai.init()
	a.insertCommandToTerminalWithConfirm(cmd, a.ai.confirmDanger.Peek())
}

func (a *app) insertCommandToTerminalWithConfirm(cmd string, confirmed bool) {
	a.ai.init()
	cmd = strings.TrimSpace(strings.TrimRight(cmd, "\r\n"))
	if cmd == "" {
		return
	}

	// 多行脚本禁止直接填入终端（在未开启 bracketed paste 的 shell 里换行会直接触发执行）
	if strings.ContainsAny(cmd, "\r\n") {
		a.toast(ui.Toast{Title: "多行脚本不支持直接填入，请使用「复制命令」后核对执行"})
		return
	}

	// 高危单行命令二次拦截
	if ai.IsDangerousCommand(cmd) && !confirmed {
		a.ai.pendingCmd = cmd
		a.ai.pendingCmdSig.Set(cmd)
		a.ai.confirmDanger.Set(true)
		return
	}

	a.ai.confirmDanger.Set(false)
	a.ai.pendingCmd = ""
	a.ai.pendingCmdSig.Set("")

	t := a.current()
	if t == nil || t.focus == nil || t.focus.term == nil {
		a.toast(ui.Toast{Title: "当前没有活动的终端窗格"})
		return
	}

	// 兜底剥离所有换行符，保证绝不自动敲击回车
	safeCmd := strings.NewReplacer("\r", "", "\n", "").Replace(cmd)
	t.focus.term.Paste(safeCmd)
	a.toast(ui.Toast{Title: "已将命令填入终端，请核对后回车执行"})
}

func (a *app) submitAIInput() {
	a.syncAITab()
	q := strings.TrimSpace(a.ai.query.Peek())
	if a.ai.loading {
		if q == "" {
			a.toast(ui.Toast{Title: "AI 正在回复中，请等待完成或点击「停止」"})
			return
		}
		if len(a.ai.queuedPrompts) >= 5 {
			a.toast(ui.Toast{Title: "待发送队列已满（最多 5 条）"})
			return
		}
		a.ai.queuedPrompts = append(a.ai.queuedPrompts, q)
		if c := a.ai.convByID(a.ai.convID); c != nil {
			c.QueuedPrompts = a.ai.queuedPrompts
		}
		a.ai.query.Set("")
		a.ai.touchComposer()
		a.toast(ui.Toast{Title: "已加入待发送队列，当前轮次完成后自动发送"})
		return
	}
	if strings.HasPrefix(q, "/") {
		for _, sc := range aiSlashCommands {
			if strings.EqualFold(q, sc.Cmd) {
				a.runSlashCommand(sc)
				return
			}
		}
	}
	if len(a.ai.turns) == 0 && a.ai.contextError != "" && q == "" {
		a.runAIExplain()
		return
	}
	a.runAIGenerate()
}

func (a *app) runSlashCommand(sc aiSlashCommand) {
	a.ai.init()
	a.ai.showSlash.Set(false)
	a.ai.query.Set("")
	a.ai.touchComposer()
	if sc.IsNew {
		a.newAIConversation()
		return
	}
	if sc.IsClear {
		a.clearAIChat()
		return
	}
	if sc.IsCompact {
		a.compactCurrentAIConversation()
		return
	}
	for _, att := range sc.Attach {
		a.attachAIContext(att)
	}
	a.startAgentRun(sc.Cmd+" · "+sc.Title, sc.Prompt, a.ai.attachedContexts, "")
	a.ai.attachedContexts = nil
	a.ai.touchComposer()
}

func (a *app) aiTabActivity(tabID int) (running, waiting bool) {
	checkPanel := func(s *aiPanel) {
		if s == nil {
			return
		}
		if s.loading {
			running = true
		}
		if s.pendingApproval != nil {
			waiting = true
		}
		for _, c := range s.convs {
			if c == nil {
				continue
			}
			if c.Loading {
				running = true
			}
			if c.PendingApproval != nil {
				waiting = true
			}
		}
	}
	if tabID == a.aiActiveTabID {
		checkPanel(&a.ai)
		return
	}
	if s, ok := a.aiSessions[tabID]; ok {
		checkPanel(s)
	}
	return
}

func (a *app) aiGlobalPendingCount() (running, waiting, firstWaitingTabID int) {
	checkPanel := func(tid int, s *aiPanel) {
		r, w := false, false
		if s == nil {
			return
		}
		if s.loading {
			r = true
		}
		if s.pendingApproval != nil {
			w = true
		}
		for _, c := range s.convs {
			if c == nil {
				continue
			}
			if c.Loading {
				r = true
			}
			if c.PendingApproval != nil {
				w = true
			}
		}
		if r {
			running++
		}
		if w {
			waiting++
			if firstWaitingTabID == 0 {
				firstWaitingTabID = tid
			}
		}
	}
	checkPanel(a.aiActiveTabID, &a.ai)
	for tid, s := range a.aiSessions {
		if tid != a.aiActiveTabID {
			checkPanel(tid, s)
		}
	}
	return
}

func (a *app) aiContextUsageInfo() (used, window, pct int) {
	window = a.effectiveAIContextWindow()
	if window <= 0 {
		window = 64000
	}
	used = ai.EstimateMessagesTokens(a.ai.chatHistory)
	if used > 0 {
		pct = min(100, max(1, used*100/window))
	}
	return
}

func (a *app) pickAIImageAttachment() {
	if len(a.ai.attachedImages) >= 3 {
		a.toast(ui.Toast{Title: "单次最多附加 3 张图片"})
		return
	}
	if a.chooseAIImage == nil {
		return
	}
	tabID := a.currentAITabID()
	go func() {
		p, err := a.chooseAIImage()
		if err != nil || strings.TrimSpace(p) == "" {
			return
		}
		ext := strings.ToLower(filepath.Ext(p))
		var mediaType string
		switch ext {
		case ".png":
			mediaType = "image/png"
		case ".jpg", ".jpeg":
			mediaType = "image/jpeg"
		case ".webp":
			mediaType = "image/webp"
		default:
			a.post(func() { a.toast(ui.Toast{Title: "仅支持 PNG、JPEG 或 WebP 图片"}) })
			return
		}
		data, rErr := os.ReadFile(p)
		if rErr != nil {
			a.post(func() { a.toast(ui.Toast{Title: "读取图片失败：" + rErr.Error()}) })
			return
		}
		if len(data) > 4<<20 {
			a.post(func() { a.toast(ui.Toast{Title: "单张图片不能超过 4 MB"}) })
			return
		}
		b64 := base64.StdEncoding.EncodeToString(data)
		a.post(func() {
			sess := a.aiSessionForTab(tabID)
			if len(sess.attachedImages) >= 3 {
				a.toast(ui.Toast{Title: "单次最多附加 3 张图片"})
				return
			}
			sess.attachedImages = append(sess.attachedImages, ai.ImageAttachment{
				Name:       filepath.Base(p),
				MediaType:  mediaType,
				DataBase64: b64,
			})
			sess.touchComposer()
		})
	}()
}

func (a *app) toggleAITakeover() {
	a.syncAITab()
	next := !a.ai.takeover.Peek()
	a.ai.takeover.Set(next)
	if c := a.ai.convByID(a.ai.convID); c != nil {
		c.Takeover = next
	}
	if next {
		if a.ai.pendingApproval != nil {
			a.resolveAgentApproval(a.ai.pendingApproval, aiApprovalDecision{
				approved: false,
				feedback: "用户已人工接管终端",
			})
		}
		if t := a.current(); t != nil && t.focus != nil {
			t.focus.termEl.Focus()
		}
		a.toast(ui.Toast{Title: "已人工接管终端，AI 写入已暂停"})
	} else {
		a.toast(ui.Toast{Title: "已交回 AI 继续辅助"})
	}
}

func buildRedactedConversationSummary(turns []aiTurn, redactFn func(string) (string, int)) string {
	if len(turns) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("以下是之前会话的脱敏摘要（供继续排查参考）：\n")
	start := max(0, len(turns)-4)
	for i := start; i < len(turns); i++ {
		tr := turns[i]
		q := strings.TrimSpace(tr.query)
		if redactFn != nil && q != "" {
			q, _ = redactFn(q)
		}
		ans := strings.TrimSpace(turnAnswerText(&tr))
		if redactFn != nil && ans != "" {
			ans, _ = redactFn(ans)
		}
		if len([]rune(ans)) > 220 {
			ans = string([]rune(ans)[:220]) + "…"
		}
		if q != "" {
			b.WriteString("- 问：" + q + "\n")
		}
		if ans != "" {
			b.WriteString("  答：" + ans + "\n")
		}
	}
	return strings.TrimSpace(b.String())
}

func (a *app) isolateConversationOnProviderChange(oldProviderID, newProviderID string) {
	if oldProviderID == "" || newProviderID == "" || oldProviderID == newProviderID {
		return
	}
	a.syncAITab()
	if len(a.ai.chatHistory) == 0 && len(a.ai.turns) == 0 {
		a.ai.providerID = newProviderID
		return
	}
	var redactFn func(string) (string, int)
	if !a.disableAIRedact.Load() {
		_, _, redactRx := a.compiledAIRegexes()
		redactFn = func(s string) (string, int) {
			return ai.RedactSecretsWithCustom(s, redactRx)
		}
	}
	summary := buildRedactedConversationSummary(a.ai.turns, redactFn)
	a.newAIConversation()
	a.ai.providerID = newProviderID
	a.ai.prevConvSummary = summary
	a.ai.providerSwitchFrom = oldProviderID
	a.ai.touchStream()
	a.ai.touchComposer()
}

func (a *app) togglePinAIConversation(id string) {
	a.syncAITab()
	c := a.ai.convByID(id)
	if c == nil {
		return
	}
	if !c.Pinned {
		pinnedCount := 0
		for _, item := range a.ai.convs {
			if item != nil && item.Pinned {
				pinnedCount++
			}
		}
		if pinnedCount >= 5 {
			a.toast(ui.Toast{Title: "单个终端最多置顶 5 条会话"})
			return
		}
	}
	c.Pinned = !c.Pinned
	if a.ai.convID == id {
		a.ai.convPinned = c.Pinned
	}
	sortAIConversations(a.ai.convs)
	a.ai.touchHistory()
	a.persistAIConversation(a.currentAITabID(), c)
}

func (a *app) forkAIConversationAt(turnIdx int) {
	a.syncAITab()
	if turnIdx < 0 || turnIdx >= len(a.ai.turns) {
		return
	}
	saveActiveConversation(&a.ai)
	turnsCopy := slices.Clone(a.ai.turns[:turnIdx+1])
	for i := range turnsCopy {
		turnsCopy[i].running = false
		turnsCopy[i].statusRevSig = nil
		turnsCopy[i].stepsRevSig = nil
		turnsCopy[i].init()
	}
	var histCopy []ai.Message
	if turnIdx+1 < len(a.ai.turns) {
		end := a.ai.turns[turnIdx+1].historyStart
		if end > 0 && end <= len(a.ai.chatHistory) {
			histCopy = slices.Clone(a.ai.chatHistory[:end])
		}
	} else {
		histCopy = slices.Clone(a.ai.chatHistory)
	}
	histCopy = ai.SanitizeMessageSequence(histCopy)
	now := time.Now()
	forked := &aiConversation{
		ID:          vault.NewID(),
		Title:       "分支 · " + convTitleFromTurns(turnsCopy),
		CreatedAt:   now,
		UpdatedAt:   now,
		Turns:       turnsCopy,
		ChatHistory: histCopy,
		Plan:        slices.Clone(a.ai.plan),
		OutputStore: ai.NewToolOutputStore(),
	}
	a.ai.convs = append([]*aiConversation{forked}, a.ai.convs...)
	sortAIConversations(a.ai.convs)
	loadConversationInto(&a.ai, forked)
	a.persistAIConversation(a.currentAITabID(), forked)
	a.toast(ui.Toast{Title: "已从该轮分叉为新会话"})
}

func (a *app) compactCurrentAIConversation() {
	a.syncAITab()
	if a.ai.loading || len(a.ai.chatHistory) < 4 {
		a.toast(ui.Toast{Title: "当前对话上下文较短，暂无需压缩"})
		return
	}
	targetTabID := a.currentAITabID()
	targetConvID := a.ai.convID
	client := a.aiClient()
	cfg := a.activeAIConfig()
	win := ai.ModelContextWindow(cfg.Model)
	hist := slices.Clone(a.ai.chatHistory)
	beforeTokens := ai.EstimateMessagesTokens(hist)
	parentCtx := a.vaultCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	go func() {
		ctx, cancel := context.WithTimeout(parentCtx, 45*time.Second)
		defer cancel()
		compacted, ok := ai.CompactMessages(ctx, client, hist, win/2)
		afterTokens := ai.EstimateMessagesTokens(compacted)
		a.post(func() {
			sess := a.aiSessionForTab(targetTabID)
			c := sess.convByID(targetConvID)
			if !ok || c == nil {
				a.toast(ui.Toast{Title: "上下文压缩未触发或已保持精简"})
				return
			}
			c.ChatHistory = compacted
			if sess.convID == targetConvID {
				sess.chatHistory = compacted
				sess.touchHeader()
			}
			a.persistAIConversation(targetTabID, c)
			a.toast(ui.Toast{Title: fmt.Sprintf("已压缩上下文：%d → %d 估算 Token", beforeTokens, afterTokens)})
		})
	}()
}

func (a *app) exportAIConversationMarkdown() {
	a.syncAITab()
	if len(a.ai.turns) == 0 {
		a.toast(ui.Toast{Title: "当前会话暂无可导出内容"})
		return
	}
	var sb strings.Builder
	title := a.ai.convTitle
	if title == "" {
		title = convTitleFromTurns(a.ai.turns)
	}
	sb.WriteString("# " + title + "\n\n")
	if cur := a.current(); cur != nil {
		sb.WriteString("- 目标环境：" + tabLabel(cur) + "\n")
	}
	sb.WriteString("- 导出时间：" + time.Now().Format("2006-01-02 15:04:05") + "\n\n")
	if len(a.ai.plan) > 0 {
		sb.WriteString("## 执行计划\n\n")
		for i, st := range a.ai.plan {
			mark := " "
			if st.Status == planCompleted {
				mark = "x"
			}
			sb.WriteString(fmt.Sprintf("%d. [%s] %s", i+1, mark, st.Title))
			if st.Note != "" {
				sb.WriteString(" — " + st.Note)
			}
			sb.WriteString("\n")
		}
		sb.WriteString("\n")
	}
	for idx, tr := range a.ai.turns {
		sb.WriteString(fmt.Sprintf("## 第 %d 轮\n\n**用户：** %s\n\n", idx+1, tr.query))
		for _, st := range tr.steps {
			for _, tl := range st.Tools {
				sb.WriteString(fmt.Sprintf("- 工具 `%s`：`%s`\n", tl.Name, tl.Summary))
			}
			if strings.TrimSpace(st.Content) != "" {
				sb.WriteString("\n" + st.Content + "\n\n")
			}
		}
	}
	content := sb.String()
	if !a.local.DisableAIRedact {
		content, _ = ai.RedactSecrets(content)
	}
	if a.chooseSavePath == nil {
		a.toast(ui.Toast{Title: "当前环境不支持文件保存框", Type: "error"})
		return
	}
	choose := a.chooseSavePath
	defaultName := "serval-ai-report-" + time.Now().Format("20060102-150405") + ".md"
	go func() {
		savePath, err := choose(defaultName)
		if err != nil || savePath == "" {
			return
		}
		wErr := os.WriteFile(savePath, []byte(content), 0600)
		a.post(func() {
			if wErr != nil {
				a.toast(ui.Toast{Title: "导出失败", Description: wErr.Error(), Type: "error"})
				return
			}
			a.toast(ui.Toast{Title: "排查报告已导出", Description: savePath})
		})
	}()
}

func (a *app) executeAIRollback(tool *aiToolRecord) {
	if tool == nil || tool.Rollback == nil || tool.Rollback.RolledBack {
		return
	}
	rb := tool.Rollback
	parentCtx := a.vaultCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	var client *sshconn.Client
	if !rb.IsLocal {
		if t := a.tabByID(rb.TabID); t != nil {
			client = t.client
		}
		if client == nil {
			a.toast(ui.Toast{Title: "原 SSH 会话已断开，无法自动回滚", Type: "error"})
			return
		}
	}
	go func() {
		ctx, cancel := context.WithTimeout(parentCtx, 15*time.Second)
		defer cancel()
		var err error
		if rb.IsLocal {
			if rb.Existed {
				size, mod, _, sErr := localAgentFS{}.Stat(rb.Path)
				if sErr != nil {
					err = sErr
				} else {
					err = writeLocalFileAtomic(rb.Path, []byte(rb.Before), true, size, mod.Unix(), rb.Mode)
				}
			} else {
				err = os.Remove(rb.Path)
			}
		} else {
			files, fErr := client.OpenFiles()
			if fErr != nil {
				err = fErr
			} else {
				defer files.Close()
				if rb.Existed {
					size, mod, _, sErr := files.Stat(rb.Path)
					if sErr != nil {
						err = sErr
					} else {
						err = files.WriteOrCreateFile(ctx, rb.Path, []byte(rb.Before), true, size, mod.Unix(), rb.Mode, false)
					}
				} else {
					err = files.Remove(rb.Path)
				}
			}
		}
		a.post(func() {
			if err != nil {
				a.toast(ui.Toast{Title: "回滚文件失败", Description: err.Error(), Type: "error"})
				return
			}
			rb.RolledBack = true
			tool.syncUI()
			a.toast(ui.Toast{Title: "已回滚修改：" + rb.Path})
		})
	}()
}

// aiDrawer 在右侧渲染可拖拽调节宽度的 AI Agent 停靠面板。
func (a *app) aiDrawer(widthFn, maxWFn func() float32) {
	a.ai.init()
	p := &a.ai
	clampedMaxW := func() float32 {
		return max(340, maxWFn())
	}

	// 左侧拖拽手柄（不做宽度动画，避免终端连续收到 SIGWINCH）
	verticalResizeHandle(resizeHandleConfig{
		key:          "aiDrawerResize",
		label:        "调整 AI 面板宽度",
		width:        8,
		margin:       style.Margin(design.Gap/2, -4),
		justify:      style.Center,
		lineWidth:    1,
		lineMarginV:  8,
		defaultWidth: 460,
		minWidth:     340,
		maxWidth:     clampedMaxW,
		step:         20,
		invertDrag:   true,
		getWidth:     widthFn,
		setWidth:     func(w float32) { a.aiWidth.Set(w) },
		onCommit: func() {
			if a.devicePath != "" {
				next := a.local
				next.AIWidth = a.aiWidth.Peek()
				_ = a.saveLocal(next)
			}
		},
	})

	drawer := raised(ui.Column().Key("aiDrawer").Style(style.Width(widthFn), style.NoShrink(true), style.Margin(design.Gap/2), style.Overflow(style.Clip), design.SlideIn(18)), design.RadiusCard)
	drawer.Children(func() {
		a.aiDrawerHeader()
		ui.Show(p.showHistory, func() {
			ui.Show(func() bool {
				_ = p.approvalRev.Get()
				return p.pendingApproval != nil
			}, func() {
				ui.DynamicOn(p.approvalRev.Get, func(_ int) {
					if p.pendingApproval != nil {
						a.aiApprovalCard(p.pendingApproval)
					}
				})
			})
			a.aiHistoryView()
		})
		ui.Show(func() bool {
			return !p.showHistory.Get()
		}, func() {
			ui.Show(func() bool {
				_ = p.planRev.Get()
				return len(p.plan) > 0
			}, func() {
				ui.DynamicOn(p.planRev.Get, func(_ int) {
					a.aiPlanBar()
				})
			})
			a.aiMessageStream()
			ui.Show(func() bool {
				_ = p.approvalRev.Get()
				return p.pendingApproval != nil
			}, func() {
				ui.DynamicOn(p.approvalRev.Get, func(_ int) {
					if p.pendingApproval != nil {
						a.aiApprovalCard(p.pendingApproval)
					}
				})
			})
			a.aiComposer()
		})
	})
}

// aiDialogs 将 AI 面板的模态确认与审阅弹窗挂载到顶层解锁视图，避免依赖抽屉开关或遗漏全局快捷键拦截。
func (a *app) aiDialogs() {
	p := &a.ai
	p.init()
	c := ui.Current()
	size := c.Size()

	// 按 Esc 关闭高危命令确认框或文件回滚确认框时同样清理暂存状态。
	ui.Watch(p.confirmDanger.Get, func(cur, prev bool) {
		if prev && !cur {
			p.pendingCmd = ""
			p.pendingCmdSig.Set("")
		}
	})
	ui.Watch(p.rollbackOpen.Get, func(cur, prev bool) {
		if prev && !cur {
			p.rollbackTool = nil
		}
	})

	// 代码块填入高危命令的弹窗二次确认（默认按钮放取消）
	ui.AlertDialog(
		p.confirmDanger,
		"执行高危命令确认",
		func() string {
			return fmt.Sprintf("该命令包含高危操作：\n\n%s\n\n是否仍将其填入终端？（填入后仍需在终端人工敲击回车执行）", p.pendingCmdSig.Get())
		},
		ui.AlertButton{Label: "确认填入", Destructive: true, OnClick: func() {
			cmd := p.pendingCmd
			p.pendingCmd = ""
			p.pendingCmdSig.Set("")
			a.insertCommandToTerminalWithConfirm(cmd, true)
		}},
		ui.AlertButton{Label: locales.Cancel(), OnClick: func() {
			p.pendingCmd = ""
			p.pendingCmdSig.Set("")
		}},
	)

	ui.AlertDialog(
		p.rollbackOpen,
		"回滚文件修改",
		func() string {
			if !p.rollbackOpen.Get() || p.rollbackTool == nil || p.rollbackTool.Rollback == nil {
				return ""
			}
			rb := p.rollbackTool.Rollback
			if !rb.Existed {
				return fmt.Sprintf("该文件由 AI 新建，确认回滚将删除：\n\n%s", rb.Path)
			}
			return fmt.Sprintf("将恢复文件到本次 AI 修改前的状态：\n\n%s", rb.Path)
		},
		ui.AlertButton{Label: "确认回滚", Destructive: true, OnClick: func() {
			tl := p.rollbackTool
			p.rollbackTool = nil
			a.executeAIRollback(tl)
		}},
		ui.AlertButton{Label: locales.Cancel(), OnClick: func() {
			p.rollbackTool = nil
		}},
	)

	a.sheet(p.fullOutputOpen, 680, 16, nil, func() {
		ui.Column().Style(style.Gap(10)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Text(p.fullOutputTitle).Style(style.FontSize(design.TextHeading), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
				design.Button("复制全部").Key("aiFullOutCopy").Style(style.Height(26), style.Padding(0, 10)).OnClick(func() {
					c.WriteClipboard(p.fullOutputText.Peek())
					a.toast(ui.Toast{Title: "完整输出已复制到剪贴板"})
				})
				iconButton("x", "关闭完整输出", func() {
					p.fullOutputOpen.Set(false)
				})
			})
			ui.Box().Style(style.Height(func() float32 {
				if h := size.Get().Height; h > 0 {
					return min(max(h-160, 160), 380)
				}
				return 380
			}), style.Radius(8), style.Background(design.ColorCard), style.BorderWidth(1), style.BorderColor(design.ColorCardBorder), style.Overflow(style.Clip)).Children(func() {
				ui.ScrollView().Key("aiFullOutScroll").Style(style.Width(style.Fill), style.Height(style.Fill)).TrackScroll(p.fullOutputScroll).Children(func() {
					ui.Box().Style(style.Padding(10, design.ScrollGutter, 10, 10)).Children(func() {
						ui.Text(p.fullOutputText).Style(style.FontSize(design.TextSmall), style.Font(design.FontTerminal), style.BreakAll(true)).Selectable()
					})
				})
			})
		})
	})

	a.sheet(p.diffModalOpen, 740, 16, nil, func() {
		ui.Column().Style(style.Gap(10)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Text(func() string {
					return "变更 Diff 审阅 · " + p.diffModalTitle.Get()
				}).Style(style.FontSize(design.TextHeading), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
				design.Button("复制 Diff").Key("aiDiffModalCopy").Style(style.Height(26), style.Padding(0, 10)).OnClick(func() {
					c.WriteClipboard(p.diffModalText.Peek())
					a.toast(ui.Toast{Title: "Diff 已复制到剪贴板"})
				})
				iconButton("x", "关闭 Diff 审阅", func() {
					p.diffModalOpen.Set(false)
				})
			})
			ui.Box().Style(style.Height(func() float32 {
				if h := size.Get().Height; h > 0 {
					return min(max(h-160, 160), 420)
				}
				return 420
			}), style.Radius(8), style.Background(design.ColorCard), style.BorderWidth(1), style.BorderColor(design.ColorCardBorder), style.Overflow(style.Clip)).Children(func() {
				ui.ScrollView().Key("aiDiffModalScroll").Style(style.Width(style.Fill), style.Height(style.Fill)).TrackScroll(p.diffModalScroll).Children(func() {
					ui.Box().Style(style.Padding(8, design.ScrollGutter, 8, 8)).Children(func() {
						ui.DynamicOn(p.diffModalText.Get, func(txt string) {
							if txt != "" {
								renderUnifiedDiffLines(txt)
							}
						})
					})
				})
			})
		})
	})

	a.aiAuditModal()
}

func (a *app) aiPlanBar() {
	p := &a.ai
	plan := p.plan
	if len(plan) == 0 {
		return
	}

	total := len(plan)
	done, failed := 0, 0
	activeTitle := ""
	for _, st := range plan {
		switch st.Status {
		case planCompleted:
			done++
		case planFailed:
			failed++
		case planInProgress:
			if activeTitle == "" {
				activeTitle = st.Title
			}
		}
	}
	barColor := style.Palette.Accent
	if done == total {
		barColor = design.ColorLive
	} else if failed > 0 {
		barColor = design.ColorDanger
	}
	hasActive := activeTitle != ""

	ui.Column().Key("aiPlanBar").Style(style.Padding(8, 12), style.Gap(6), style.Background(design.ColorHover), style.BorderColor(design.ColorHairline), style.NoShrink(true), style.BorderWidth(0, 0, 1, 0)).Children(func() {
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			toggle := ui.ButtonBase().Key("aiPlanToggle").Expanded(p.planExpanded).Label("展开或折叠执行计划").
				Style(style.Grow(1), style.MinWidth(0)).OnClick(func() {
				next := !p.planExpanded.Peek()
				p.planExpanded.Set(next)
				if conv := p.convByID(p.convID); conv != nil {
					conv.PlanExpanded = next
				}
			})
			toggle.Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Grow(1), style.MinWidth(0)).Children(func() {
					ui.Icon(design.Icon("activity")).Style(style.FontSize(13), style.TextColor(barColor), style.NoShrink(true))
					ui.Text("执行计划").Style(style.FontSize(design.TextSmall), style.FontWeight(600), style.NoShrink(true))
					ui.DynamicOn(p.planExpanded.Get, func(expanded bool) {
						if !expanded && activeTitle != "" {
							ui.Text("· "+activeTitle).Style(style.FontSize(design.TextSmall-0.5), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
						} else {
							ui.Spacer()
						}
					})
					ui.Textf("%d/%d", done, total).Style(style.FontSize(design.TextSmall-0.5), style.TextColor(barColor), style.FontFeatures("tnum"), style.NoShrink(true))
					disclosureArrow(p.planExpanded, 12)
				})
			})
			iconButton("x", "清除执行计划", func() {
				p.plan = nil
				p.planExpanded.Set(false)
				if conv := p.convByID(p.convID); conv != nil {
					conv.Plan = nil
					conv.PlanExpanded = false
					a.persistAIConversation(a.currentAITabID(), conv)
				}
				p.touchPlan()
			}).Tooltip("清除执行计划")
		})

		// 4px 细进度条
		ui.Box().Style(style.Height(4), style.Radius(2), style.Background(design.ColorChip)).Draw(func(painter *ui.Painter, r ui.Rect) {
			if r.W <= 0 || r.H <= 0 || total <= 0 {
				return
			}
			fillW := r.W * float32(done) / float32(total)
			if done == 0 && hasActive {
				fillW = min(r.W*0.08, 24)
			}
			if fillW > 0 {
				painter.Fill(ui.Rect{X: r.X, Y: r.Y, W: min(fillW, r.W), H: r.H}, barColor, 2)
			}
		})

		ui.Show(p.planExpanded, func() {
			ui.ScrollView().Key("aiPlanScroll").Style(style.MaxHeight(160)).Children(func() {
				ui.Column().Style(style.Gap(4), style.Padding(2, design.ScrollGutter, 0, 0)).Children(func() {
					for _, st := range plan {
						step := st
						ui.Row().Style(style.Gap(7), style.Align(style.Center)).Children(func() {
							switch step.Status {
							case planCompleted:
								ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(design.ColorLive), style.NoShrink(true))
							case planInProgress:
								loading.Arc(loading.Options{Size: 11, Color: style.Palette.Accent}).Label("进行中").Style(style.NoShrink(true))
							case planFailed:
								ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(design.ColorDanger), style.NoShrink(true))
							default:
								ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.BorderWidth(1), style.BorderColor(design.ColorTextFaint), style.NoShrink(true))
							}
							titleColor := style.Palette.TextMuted
							titleWeight := style.Weight(400)
							switch step.Status {
							case planInProgress:
								titleWeight = 600
								titleColor = style.Palette.Text
							case planFailed:
								titleColor = design.ColorDanger
							}
							ui.Text(step.Title).Style(style.FontSize(design.TextSmall), style.FontWeight(titleWeight), style.TextColor(titleColor), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
							if step.Note != "" {
								ui.Text(step.Note).Style(style.FontSize(design.TextSmall-1), style.TextColor(design.ColorTextFaint), style.SingleLine(true), style.Ellipsis("…"), style.MaxWidth(140), style.NoShrink(true))
							}
						})
					}
				})
			})
		})
	})
}

func (a *app) aiDrawerHeader() {
	ui.Row().Style(design.PanelHeader, style.Padding(10, 12), style.Gap(8), style.Align(style.Center), style.BorderColor(design.ColorHairline), style.NoShrink(true), style.BorderWidth(0, 0, 1, 0)).Children(func() {
		ui.Icon(design.Icon("sparkles")).Style(style.FontSize(15), style.TextColor(style.Palette.Accent))
		ui.Text("AI Agent").Style(style.FontSize(design.TextBody), style.FontWeight(600))

		type aiHeaderTargetKey struct {
			target   string
			isProd   bool
			aiPolicy string
		}
		ui.DynamicOn(func() aiHeaderTargetKey {
			_ = a.activeSig.Get()
			_ = a.tabsSig.Get()
			cur := a.current()
			k := aiHeaderTargetKey{target: "未连接终端"}
			if cur != nil {
				h := cur.hostSig.Get()
				f := cur.focusSig.Get()
				k.target = tabLabel(cur)
				if root := cur.rootSig.Get(); root != nil && f != nil {
					if _, pIdx, pTotal := paneLeafIndexAndFind(root, f.id); pTotal > 1 && pIdx > 0 {
						k.target += fmt.Sprintf(" · 窗格 #%d", pIdx)
					}
				}
				k.isProd = h.Production
				k.aiPolicy = h.AIPolicy
			}
			return k
		}, func(k aiHeaderTargetKey) {
			chipBg, chipFg := design.ColorChip, style.Palette.TextMuted
			targetText := k.target
			if k.isProd {
				chipBg, chipFg = design.ColorDangerSoft, design.ColorDanger
				targetText = "生产 · " + targetText
			}
			ui.Box().Style(style.Padding(2, 8), style.Radius(design.RadiusChip), style.Background(chipBg), style.Shrink(1), style.MinWidth(0)).Children(func() {
				ui.Text(targetText).Style(style.FontSize(design.TextSmall), style.TextColor(chipFg), style.SingleLine(true), style.Ellipsis("…"))
			})
		})

		type aiHeaderModeKey struct {
			mode   aiPermissionMode
			isProd bool
		}
		ui.DynamicOn(func() aiHeaderModeKey {
			_ = a.activeSig.Get()
			_ = a.tabsSig.Get()
			isProd := false
			if cur := a.current(); cur != nil {
				isProd = cur.hostSig.Get().Production
			}
			return aiHeaderModeKey{mode: a.ai.mode.Get(), isProd: isProd}
		}, func(k aiHeaderModeKey) {
			modeShort := "自动"
			modeBg, modeFg := design.ColorChip, style.Palette.TextMuted
			switch k.mode {
			case aiModeObserver:
				modeShort = "只读"
				modeBg, modeFg = style.Palette.Accent.Alpha(0.12), style.Palette.Accent
			case aiModeConfirm:
				modeShort = "需确认"
			default:
				if k.isProd {
					modeBg, modeFg = design.ColorDangerSoft, design.ColorDanger
				}
			}
			ui.Box().Key("aiHeaderModePill").Style(style.Padding(2, 6), style.Radius(design.RadiusChip), style.Background(modeBg), style.NoShrink(true)).Children(func() {
				ui.Text(modeShort).Style(style.FontSize(design.TextSmall-1), style.FontWeight(500), style.TextColor(modeFg), style.NoWrap(true))
			})
		})

		ui.DynamicOn(func() string {
			_ = a.activeSig.Get()
			_ = a.tabsSig.Get()
			if cur := a.current(); cur != nil {
				return cur.hostSig.Get().AIPolicy
			}
			return ""
		}, func(pol string) {
			if pol == "" {
				return
			}
			polLabel := ""
			polBg, polFg := design.ColorChip, style.Palette.TextMuted
			switch pol {
			case hosts.AIPolicyDisabled:
				polLabel = "禁用 AI"
				polBg, polFg = design.ColorDangerSoft, design.ColorDanger
			case hosts.AIPolicyReadOnly:
				polLabel = "只读"
			case hosts.AIPolicyLocalOnly:
				polLabel = "仅本地"
			}
			if polLabel != "" {
				chip(polLabel, polFg, polBg)
			}
		})

		ui.Show(a.ai.loadingSig, func() {
			ui.Row().Key("aiHeaderRunning").Style(style.Padding(2, 7), style.Gap(5), style.Radius(design.RadiusChip), style.Background(style.Palette.
				Accent.Alpha(0.12)), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				loading.Pulse(loading.Options{Size: 10, Color: style.Palette.Accent}).Label("AI 执行中").Style(style.NoShrink(true))
				ui.Text("执行中").Style(style.FontSize(design.TextSmall-1), style.FontWeight(500), style.TextColor(style.Palette.Accent), style.NoWrap(true))
			})
		})

		ui.Show(func() bool {
			_ = a.ai.headerRev.Get()
			used, _, _ := a.aiContextUsageInfo()
			return used > 0
		}, func() {
			type ctxMeterKey struct {
				used, win, pct int
			}
			ui.DynamicOn(func() ctxMeterKey {
				_ = a.ai.headerRev.Get()
				u, w, pct := a.aiContextUsageInfo()
				return ctxMeterKey{u, w, pct}
			}, func(k ctxMeterKey) {
				ctxCol := style.Palette.TextMuted
				ctxBg := design.ColorChip
				if k.pct >= 75 {
					ctxCol = design.ColorDanger
					ctxBg = design.ColorDangerSoft
				}
				ctxBtn := ui.ButtonBase().Key("aiContextMeterBtn").Label("上下文占用").
					Tooltip(fmt.Sprintf("估算上下文 %d / %d Token（%d%%），点击立即压缩", k.used, k.win, k.pct)).
					Style(style.Padding(2, 6), style.Radius(design.RadiusChip), style.Background(ctxBg), style.NoShrink(true)).
					OnClick(a.compactCurrentAIConversation)
				ctxBtn.Children(func() {
					ui.Textf("%d%%", k.pct).Style(style.FontSize(design.TextSmall-1), style.TextColor(ctxCol), style.FontFeatures("tnum"), style.NoWrap(true))
				})
			})
		})

		ui.Spacer()

		ui.Show(func() bool {
			_ = a.ai.streamRev.Get()
			return len(a.ai.turns) > 0 && !a.ai.showHistory.Get()
		}, func() {
			iconButton("external-link", "导出排查报告", a.exportAIConversationMarkdown)
		})
		iconButton("info", "操作审计日志", func() {
			a.ai.auditOpen.Set(true)
		})
		iconButton("history", locales.AiHistoryTitle(), func() {
			saveActiveConversation(&a.ai)
			a.ai.showHistory.Update(func(v bool) bool { return !v })
			a.ai.touchHistory()
		}).Style(style.Dynamic(func() style.Attr {
			if a.ai.showHistory.Get() {
				return style.Of(style.Background(design.ColorHover))
			}
			return style.Of()
		}))

		ui.Show(func() bool {
			_ = a.aiActivityRev.Get()
			_, globalWaiting, _ := a.aiGlobalPendingCount()
			return globalWaiting > 0
		}, func() {
			waitBtn := ui.ButtonBase().Key("aiWaitBadgeBtn").Label("有会话等待审批").
				Tooltip("有后台会话等待确认操作，点击跳转").
				Style(style.Padding(2, 6), style.Radius(design.RadiusChip), style.Background(design.ColorDangerSoft), style.NoShrink(true)).
				OnClick(func() {
					_, _, waitTabID := a.aiGlobalPendingCount()
					if waitTabID > 0 {
						if idx := slices.IndexFunc(a.tabs, func(tb *tab) bool { return tb.id == waitTabID }); idx >= 0 {
							a.setActiveTab(idx)
							a.syncAITab()
							a.ai.open.Set(true)
						}
					}
					for _, conv := range a.ai.convs {
						if conv != nil && conv.PendingApproval != nil {
							a.selectAIConversation(conv.ID)
							break
						}
					}
				})
			waitBtn.Children(func() {
				ui.Text(func() string {
					_ = a.aiActivityRev.Get()
					_, globalWaiting, _ := a.aiGlobalPendingCount()
					return fmt.Sprintf("待批 %d", globalWaiting)
				}).Style(style.FontSize(design.TextSmall-1), style.FontWeight(600), style.TextColor(design.ColorDanger), style.NoWrap(true))
			})
		})

		ui.Show(func() bool {
			_ = a.ai.streamRev.Get()
			return len(a.ai.turns) > 0 || a.ai.showHistory.Get()
		}, func() {
			iconButton("plus", locales.AiNewChat(), a.newAIConversation)
		})
		iconButton("x", locales.AiClosePanel(), a.toggleAI)
	})
}

func (a *app) aiHistoryView() {
	p := &a.ai

	ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Padding(12), style.Gap(10)).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8), style.NoShrink(true)).Children(func() {
			ui.Text(func() string {
				_ = p.historyRev.Get()
				return fmt.Sprintf("本终端历史会话（%d）", len(p.convs))
			}).Style(style.FontSize(design.TextBody), style.FontWeight(600), style.Grow(1), style.MinWidth(0))
			design.Button("新建会话").Key("aiHistoryNewBtn").Style(style.Height(26), style.Padding(0, 10)).OnClick(a.newAIConversation)
			design.Button("返回对话").Key("aiHistoryBackBtn").Style(style.Height(26), style.Padding(0, 10)).OnClick(func() {
				p.showHistory.Set(false)
			})
		})
		ui.Show(func() bool {
			_ = p.historyRev.Get()
			return len(p.convs) > 0
		}, func() {
			ui.SearchField(p.historySearch).
				Placeholder("搜索历史会话标题或内容…").Key("aiHistorySearchInput").
				Style(style.NoShrink(true))
		})
		ui.ScrollView().Key("aiHistoryScroll").Style(style.Grow(1), style.MinHeight(0), style.PaddingRight(design.ScrollGutter)).Children(func() {
			ui.Show(func() bool {
				_ = p.historyRev.Get()
				return len(p.convs) == 0
			}, func() {
				ui.Box().Style(style.Padding(14), style.Radius(design.RadiusRow), style.Background(design.ColorHover)).Children(func() {
					ui.Text("当前终端暂无历史会话，发送消息后会自动记录在这里。").
						Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted))
				})
			})
			ui.Show(func() bool {
				_ = p.historyRev.Get()
				return len(p.convs) > 0
			}, func() {
				type aiHistoryKey struct {
					rev        int
					needle     string
					renamingID string
					curConvID  string
				}
				ui.DynamicOn(func() aiHistoryKey {
					return aiHistoryKey{
						rev:        p.historyRev.Get(),
						needle:     strings.ToLower(strings.TrimSpace(p.historySearch.Get())),
						renamingID: p.renamingConvID.Get(),
						curConvID:  p.convID,
					}
				}, func(hk aiHistoryKey) {
					ui.Column().Style(style.Gap(6)).Children(func() {
						shown := 0
						for _, conv := range p.convs {
							if conv == nil {
								continue
							}
							if hk.needle != "" && !aiConvMatchesSearch(conv, hk.needle) {
								continue
							}
							shown++
							item := conv
							isCur := item.ID == hk.curConvID
							rowBg := design.ColorHover
							rowBorder := design.ColorHairline
							if isCur {
								rowBg = style.Palette.Accent.Alpha(0.12)
								rowBorder = style.Palette.Accent.Alpha(0.35)
							}
							row := ui.Row().Style(style.Gap(6), style.Padding(8, 10), style.Radius(design.RadiusRow), style.Align(style.Center), style.Background(rowBg), style.BorderWidth(1), style.BorderColor(rowBorder))
							row.Children(func() {
								if hk.renamingID == item.ID {
									saveRename := func() {
										name := strings.TrimSpace(p.renameConvDraft.Peek())
										if name != "" {
											item.Title = name
											item.UpdatedAt = time.Now()
											if item.ID == p.convID {
												p.convTitle = name
											}
											a.persistAIConversation(a.currentAITabID(), item)
										}
										p.renamingConvID.Set("")
										p.touchHistory()
									}
									cancelRename := func() {
										p.renamingConvID.Set("")
									}
									ui.TextInput(p.renameConvDraft).
										Placeholder("输入会话名称").
										OnSubmit(saveRename).
										Key("aiRenameConvInput").
										Style(style.Grow(1), style.MinWidth(0)).
										OnShortcut(0, ui.KeyEscape, cancelRename)
									design.Button("保存").Key("aiRenameSaveBtn:"+item.ID).Style(style.Height(24), style.Padding(0, 8)).OnClick(saveRename)
									iconButton("x", "取消重命名", cancelRename)
									return
								}
								openBtn := ui.ButtonBase().Key("aiConv:"+item.ID).Label("打开会话 "+item.Title).
									Style(style.Grow(1), style.MinWidth(0)).OnClick(func() {
									a.selectAIConversation(item.ID)
								})
								openBtn.Children(func() {
									ui.Column().Style(style.Gap(2)).Children(func() {
										ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
											if item.Pinned {
												ui.Icon(design.Icon("pin")).Style(style.FontSize(11), style.TextColor(style.Palette.Accent), style.NoShrink(true))
											}
											ui.Text(item.Title).Style(style.FontSize(design.TextBody), style.FontWeight(600), style.TextColor(style.Palette.
												Text), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
										})
										meta := fmt.Sprintf("%d 轮 · %s", len(item.Turns), item.UpdatedAt.Format("15:04"))
										if isCur {
											meta += " · 当前"
										}
										if item.PendingApproval != nil {
											meta += " · 等待审批"
										} else if item.Loading {
											meta += " · 进行中"
										}
										ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
											if item.Loading {
												loading.BouncingDots(loading.Options{Size: 10, Color: style.Palette.Accent}).Label("会话执行中").Style(style.NoShrink(true))
											}
											ui.Text(meta).Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
										})
									})
								})
								pinTip := "置顶该会话"
								if item.Pinned {
									pinTip = "取消置顶"
								}
								pinBtn := iconButton("pin", pinTip+" "+item.ID, func() {
									a.togglePinAIConversation(item.ID)
								}).Tooltip(pinTip)
								if item.Pinned {
									pinBtn.Style(style.Background(style.Palette.Accent.Alpha(0.14)))
								}
								iconButton("pencil", "重命名会话 "+item.ID, func() {
									p.renameConvDraft.Set(item.Title)
									p.renamingConvID.Set(item.ID)
								}).Tooltip("重命名该会话")
								iconButton("trash-2", "删除会话 "+item.ID, func() {
									a.deleteAIConversation(item.ID)
								}).Tooltip("删除该会话")
							})
						}
						if shown == 0 && hk.needle != "" {
							ui.Text("没有匹配该关键词的历史会话。").Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted))
						}
					})
				})
			})
		})
	})
}

func aiConvMatchesSearch(conv *aiConversation, needle string) bool {
	if strings.Contains(strings.ToLower(conv.Title), needle) {
		return true
	}
	for _, tr := range conv.Turns {
		if strings.Contains(strings.ToLower(tr.query), needle) {
			return true
		}
		for _, st := range tr.steps {
			if st != nil && strings.Contains(strings.ToLower(st.Content), needle) {
				return true
			}
		}
	}
	return false
}

func (a *app) aiMessageStream() {
	p := &a.ai

	ui.Box().Style(style.Grow(1), style.MinHeight(0), style.Overflow(style.Clip)).Children(func() {
		// TrackScroll 只自动恢复非零偏移。回看首行时也要显式保存，避免重挂时 FollowEnd 跳到底部。
		ui.OnCleanup(func() {
			if p.scroll.Y() == 0 && p.scroll.MaxY() > 0 {
				p.scroll.ScrollTo(0, 0)
			}
		})
		// 让布局引擎在内容增长或视口缩小时跟随末尾，向上回看时保留阅读位置。
		ui.ScrollView().Key("aiScroll").Style(style.Size(style.Fill)).FollowEnd().TrackScroll(p.scroll).Children(func() {
			ui.Column().Style(style.Padding(12, design.ScrollGutter, 12, 12), style.Gap(14)).Children(func() {
				ui.Show(func() bool {
					_ = p.streamRev.Get()
					return len(p.turns) == 0 && p.contextError == ""
				}, a.aiWelcomeView)

				ui.Show(func() bool {
					_ = p.streamRev.Get()
					return p.contextError != "" && len(p.turns) == 0
				}, func() {
					ui.DynamicOn(p.streamRev.Get, func(_ int) {
						if p.contextError == "" || len(p.turns) > 0 {
							return
						}
						ui.Column().Style(style.Padding(10), style.Gap(6), style.Radius(design.RadiusRow), style.Background(design.ColorHover), style.BorderWidth(1), style.BorderColor(design.ColorHairline)).Children(func() {
							title := "已捕获终端输出上下文"
							if p.contextSource != "" {
								title += " · " + p.contextSource
							}
							ui.Text(title).Style(style.FontSize(design.TextSmall), style.FontWeight(600), style.TextColor(style.Palette.Accent))
							ui.Text(p.contextError).Style(style.FontSize(design.TextSmall), style.Font(design.FontTerminal), style.BreakAll(true), style.TextColor(style.Palette.TextMuted)).Selectable()
						})
					})
				})

				ui.Show(func() bool {
					_ = p.streamRev.Get()
					return p.prevConvSummary != "" && len(p.turns) == 0
				}, func() {
					ui.Row().Key("aiProviderSwitchBanner").Style(style.Padding(8, 10), style.Gap(8), style.Align(style.Center), style.Radius(design.RadiusRow), style.Background(style.Palette.
						Accent.Alpha(0.08)), style.BorderWidth(1), style.BorderColor(style.Palette.
						Accent.Alpha(0.24))).Children(func() {
						ui.Text("已切换模型服务商，已开启新会话防止旧历史外发。").Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.Text), style.Grow(1), style.MinWidth(0))
						design.Button("迁入脱敏摘要").Key("aiMigrateSummaryBtn").Style(style.Height(24), style.Padding(0, 8), style.NoShrink(true)).OnClick(func() {
							p.query.Set(p.prevConvSummary)
							p.prevConvSummary = ""
							p.touchStream()
						})
					})
				})

				ui.Show(p.takeover, func() {
					ui.Row().Key("aiTakeoverBanner").Style(style.Padding(8, 10), style.Gap(8), style.Align(style.Center), style.Radius(design.RadiusRow), style.Background(design.ColorDangerSoft), style.BorderWidth(1), style.BorderColor(design.ColorDanger.Alpha(0.35))).Children(func() {
						ui.Text("已人工接管终端（Agent 已暂停派发命令与写入）").Style(style.FontSize(design.TextSmall), style.FontWeight(500), style.TextColor(design.ColorDanger), style.Grow(1), style.MinWidth(0))
						design.Button("交回 AI").Key("aiResumeFromTakeoverBtn").Style(style.Height(24), style.Padding(0, 8), style.NoShrink(true)).OnClick(a.toggleAITakeover)
					})
				})

				ui.DynamicOn(p.streamRev.Get, func(_ int) {
					for i := range p.turns {
						p.turns[i].init()
						a.renderAITurn(i, &p.turns[i])
					}
				})

				ui.Show(func() bool {
					_ = p.streamRev.Get()
					return p.err != "" && (len(p.turns) == 0 || p.turns[len(p.turns)-1].err == "")
				}, func() {
					ui.DynamicOn(p.streamRev.Get, func(_ int) {
						if p.err == "" || (len(p.turns) > 0 && p.turns[len(p.turns)-1].err != "") {
							return
						}
						ui.Text(p.err).Key("aiError").Style(style.TextColor(design.ColorDanger), style.FontSize(design.TextSmall)).Selectable()
						ui.Show(func() bool {
							_ = a.settingsSig.Get()
							_ = a.localSig.Get()
							return len(a.configuredAIProfiles()) == 0
						}, func() {
							ui.Row().Style(style.Justify(style.Start)).Children(func() {
								design.Button("前往配置模型").Key("aiGoSettingsBtn").Style(style.Height(26), style.Padding(0, 10)).OnClick(a.openAISettings)
							})
						})
					})
				})
			})
		})
		ui.Show(func() bool {
			return p.scroll.Y() > 2
		}, func() {
			ui.Box().Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Height(18)).PassThrough(true).AccessHidden(true).
				Material(glass.ScrollEdge{Background: design.ColorCard})
		})
		ui.Show(func() bool {
			my := p.scroll.MaxY()
			return my > 0 && p.scroll.Y() < my-2
		}, func() {
			ui.Box().Style(style.Position(style.Absolute), style.Bottom(0), style.Left(0), style.Right(0), style.Height(18)).PassThrough(true).AccessHidden(true).
				Material(glass.ScrollEdge{Bottom: true, Background: design.ColorCard})
		})
		ui.Show(func() bool {
			_ = p.streamRev.Get()
			my := p.scroll.MaxY()
			return p.scroll.Y() < my-0.5 && len(p.turns) > 0
		}, func() {
			btn := ui.ButtonBase().Key("aiScrollBottom").Style(style.Position(style.Absolute), style.Right(14), style.Bottom(12), style.Height(28), style.Padding(0, 12), style.Gap(5), style.Radius(14), style.Align(style.Center), style.Justify(style.Center), style.BorderWidth(1), style.BorderColor(design.ColorCardBorder), style.Shadow(style.BoxShadow{X: 0, Y: 4, Blur: 14, Spread: -4, Color: design.ColorCardShadow})).Label("回到底部").Tooltip("滚动到最新消息").
				Material(glass.Glass{Interactive: true})

			btn.Children(func() {
				ui.Icon(design.Icon("arrow-down")).Style(style.FontSize(12), style.TextColor(style.Palette.Accent))
				ui.Text("回到底部").Style(style.FontSize(design.TextSmall), style.FontWeight(500), style.TextColor(style.Palette.Text), style.NoWrap(true))
			}).OnClick(func() {
				p.scrollToBottom()
			})
		})
	})
}

func (a *app) aiWelcomeView() {
	ui.Column().Style(style.Gap(10), style.Padding(8, 2)).Children(func() {
		ui.Row().Style(style.Gap(10), style.Align(style.Center), style.Padding(2, 0, 4, 0)).Children(func() {
			ui.Box().Style(style.Width(30), style.Height(30), style.Radius(8), style.Background(style.Palette.Accent.Alpha(0.12)), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
				ui.Icon(design.Icon("sparkles")).Style(style.FontSize(15), style.TextColor(style.Palette.Accent))
			})
			ui.Column().Style(style.Gap(2), style.Grow(1), style.MinWidth(0)).Children(func() {
				ui.Text("AI 运维助手").Style(style.FontSize(design.TextBody), style.FontWeight(600))
				ui.Text("自动探测主机、读取终端并总结结论").Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"))
			})
		})
		ui.Show(func() bool {
			_ = a.settingsSig.Get()
			_ = a.localSig.Get()
			return len(a.configuredAIProfiles()) == 0
		}, func() {
			ui.Column().Style(style.Padding(10), style.Gap(8), style.Radius(design.RadiusRow), style.Background(design.ColorHover), style.BorderWidth(1), style.BorderColor(design.ColorHairline)).Children(func() {
				ui.Text("尚未配置 AI 模型。可连接本机 Ollama（离线可用）或添加云端服务商：").
					Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted))
				ui.Row().Style(style.Gap(8)).Children(func() {
					design.Button("使用本地 Ollama").Key("aiOnboardOllamaBtn").Style(style.Height(26), style.Padding(0, 10)).OnClick(func() {
						a.openAISettings()
						if pr, ok := aiPresetByID("ollama"); ok {
							a.addOrEditAIProvider(pr)
						}
					})
					design.Button("连接服务商").Key("aiOnboardCloudBtn").Style(style.Height(26), style.Padding(0, 10)).OnClick(a.openAISettings)
				})
			})
		})
		ui.Text("常用快捷排查：").
			Style(style.FontSize(design.TextSmall), style.TextColor(design.ColorTextFaint))
		type aiStarterItem struct {
			key    string
			label  string
			desc   string
			prompt string
			attach []string
		}
		ui.DynamicOn(func() int {
			_ = a.activeSig.Get()
			_ = a.tabsSig.Get()
			curTab := a.current()
			if curTab == nil {
				return 0
			}
			if curTab.local {
				return 1
			}
			curHost := curTab.hostSig.Get()
			proto := (&curHost).EffectiveProtocol()
			if proto == hosts.ProtocolTelnet || proto == hosts.ProtocolSerial {
				return 2
			}
			return 3
		}, func(kind int) {
			var starters []aiStarterItem
			switch kind {
			case 0:
				starters = []aiStarterItem{
					{"starterInspect", "如何排查服务器高负载", "获取 CPU、内存、I/O 通用排查思路与命令", "请给出一套通用的 Linux 服务器 CPU、内存、磁盘 I/O 高负载排查步骤与关键命令。", nil},
					{"starterDiagnose", "生成常用运维脚本", "快速编写安全的系统巡检或日志清理命令", "请帮我编写一个只读的系统健康巡检 Shell 脚本，包含磁盘、内存与服务检查。", nil},
				}
			case 1:
				starters = []aiStarterItem{
					{"starterInspect", "检查本机系统与环境", "查看本机 OS、CPU、内存、磁盘与常用工具", "请检查本机系统版本、CPU、内存、磁盘空间以及常见开发工具状态并汇总。", []string{"host"}},
					{"starterDiagnose", "分析当前终端报错", "读取最近终端输出并定位根因与修复方案", "请读取当前终端最近的输出和报错信息，分析根因并给出排查与修复建议。", []string{"terminal", "host"}},
					{"starterPorts", "查看本机监听端口", "列出本机监听端口与对应进程占用", "请检查本机当前正在监听的端口和对应进程，列出端口、协议与进程名。", []string{"host"}},
				}
			case 2:
				starters = []aiStarterItem{
					{"starterDiagnose", "分析当前屏幕输出", "结合串口/Telnet 屏幕输出分析状态或报错", "请读取当前终端屏幕输出，分析设备当前状态、报错原因并给出下一步建议命令。", []string{"terminal"}},
					{"starterInspect", "生成设备排查命令", "针对当前串口/网络设备生成只读检查命令", "请根据当前终端上下文，生成适合在当前设备上执行的只读状态检查命令并填入终端供我确认。", []string{"terminal"}},
				}
			default:
				starters = []aiStarterItem{
					{"starterInspect", "这台服务配置如何", "检查内核、CPU、内存、磁盘与监听端口", "这台服务器配置和当前运行状态如何？请主动检查系统内核、CPU、内存、磁盘、网络接口、关键进程与监听端口并汇总成表格。", []string{"host"}},
					{"starterDiagnose", "分析当前终端报错", "读取最近终端输出并定位根因与修复方案", "请读取当前终端最近的输出和报错信息，分析根因并给出排查与修复建议。", []string{"terminal", "host"}},
					{"starterPorts", "查看监听端口与进程", "列出端口、协议与对应服务进程占用", "请检查当前服务器正在监听的端口和主要进程占用情况，列出端口、协议与对应服务。", []string{"host"}},
					{"starterDisk", "排查磁盘与内存占用", "定位大目录、分区使用率与高内存进程", "请排查这台主机的磁盘分区使用率、大目录及内存占用最高的进程。", []string{"host"}},
				}
			}
			for _, st := range starters {
				item := st
				b := ui.ButtonBase().Key(item.key).Label(item.label).Style(
					style.Padding(8, 10),
					style.Radius(design.RadiusRow),
					style.Background(design.ColorHover),
					style.BorderWidth(1),
					style.BorderColor(design.ColorHairline),
					design.Hover,
					style.Hover(style.Background(design.ColorSelected)),
				)
				b.Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Grow(1), style.MinWidth(0)).Children(func() {
						ui.Icon(design.Icon("sparkles")).Style(style.FontSize(13), style.TextColor(style.Palette.Accent), style.NoShrink(true))
						ui.Column().Style(style.Gap(1), style.Grow(1), style.MinWidth(0)).Children(func() {
							ui.Text(item.label).Style(style.FontSize(design.TextBody), style.FontWeight(500), style.SingleLine(true), style.Ellipsis("…"))
							ui.Text(item.desc).Style(style.FontSize(design.TextSmall-0.5), style.TextColor(design.ColorTextFaint), style.SingleLine(true), style.Ellipsis("…"))
						})
					})
				}).OnClick(func() {
					for _, att := range item.attach {
						a.attachAIContext(att)
					}
					a.startAgentRun(item.label, item.prompt, a.ai.attachedContexts, "")
					a.ai.attachedContexts = nil
					a.ai.touchComposer()
				})
			}
		})

		ui.Show(func() bool {
			_ = a.ai.historyRev.Get()
			return len(a.ai.convs) > 0
		}, func() {
			ui.DynamicOn(a.ai.historyRev.Get, func(_ int) {
				if len(a.ai.convs) == 0 {
					return
				}
				ui.Column().Style(style.Gap(6), style.Padding(6, 0, 0, 0)).Children(func() {
					ui.Row().Style(style.Align(style.Center)).Children(func() {
						ui.Text("最近会话").Style(style.FontSize(design.TextSmall), style.FontWeight(600), style.TextColor(style.Palette.TextMuted), style.Grow(1))
						if len(a.ai.convs) > 3 {
							design.Button("查看全部历史").Key("aiWelcomeAllHistory").Style(style.Height(22), style.Padding(0, 8)).OnClick(func() {
								saveActiveConversation(&a.ai)
								a.ai.showHistory.Set(true)
								a.ai.touchHistory()
							})
						}
					})
					limit := min(3, len(a.ai.convs))
					for i := 0; i < limit; i++ {
						conv := a.ai.convs[i]
						if conv == nil {
							continue
						}
						item := conv
						rb := ui.ButtonBase().Key("aiRecentConv:"+item.ID).Label("恢复会话 "+item.Title).
							Style(
								style.Padding(7, 10),
								style.Radius(design.RadiusRow),
								style.Background(design.ColorHover),
								style.BorderWidth(1),
								style.BorderColor(design.ColorHairline),
								design.Hover,
								style.Hover(style.Background(design.ColorSelected)),
							)
						rb.Children(func() {
							ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
								ui.Icon(design.Icon("history")).Style(style.FontSize(12), style.TextColor(style.Palette.TextMuted))
								ui.Text(item.Title).Style(style.FontSize(design.TextSmall), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
								ui.Textf("%d 轮", len(item.Turns)).Style(style.FontSize(design.TextSmall-1), style.TextColor(design.ColorTextFaint), style.NoShrink(true))
							})
						}).OnClick(func() {
							a.selectAIConversation(item.ID)
						})
					}
				})
			})
		})
	})
}

func turnAnswerText(turn *aiTurn) string {
	var parts []string
	for _, s := range turn.steps {
		if txt := strings.TrimSpace(s.Content); txt != "" {
			parts = append(parts, txt)
		}
	}
	if len(parts) == 0 && strings.TrimSpace(turn.explanation) != "" {
		parts = append(parts, strings.TrimSpace(turn.explanation))
	}
	return strings.Join(parts, "\n\n")
}

func aiTurnActivityStatus(turn *aiTurn, pendingApproval *aiApproval) (phase string, kind string) {
	if pendingApproval != nil {
		return "等待确认下方操作…", "approval"
	}
	if turn != nil && len(turn.steps) > 0 {
		last := turn.steps[len(turn.steps)-1]
		if last != nil {
			var runningTools []*aiToolRecord
			for _, tl := range last.Tools {
				if tl != nil && tl.Status == toolRunning {
					runningTools = append(runningTools, tl)
				}
			}
			if len(runningTools) > 1 {
				return fmt.Sprintf("正在并行执行 %d 项工具…", len(runningTools)), "tool"
			}
			if len(runningTools) == 1 {
				summary := strings.TrimSpace(runningTools[0].Summary)
				if summary == "" {
					summary = runningTools[0].Name
				}
				return "正在执行：" + summary, "tool"
			}
			if strings.TrimSpace(last.Content) != "" {
				return "正在生成回复…", "stream"
			}
			if strings.TrimSpace(last.Thinking) != "" {
				return fmt.Sprintf("第 %d 步 · 深度思考中…", max(last.Step, 1)), "think"
			}
			if len(turn.steps) > 1 {
				return fmt.Sprintf("第 %d 步 · 正在分析工具结果…", max(last.Step, 1)), "think"
			}
		}
	}
	return "正在连接模型并分析需求…", "connect"
}

func (a *app) renderAITurn(turnIdx int, turn *aiTurn) {
	c := ui.Current()
	turn.init()
	ui.Column().Style(style.Gap(10)).Children(func() {
		// 用户消息气泡
		ui.Row().Style(style.Justify(style.End), style.Gap(4), style.Align(style.End)).Children(func() {
			if turn.prompt != "" {
				forkIdx := turnIdx
				editPrompt, editAtt := turn.prompt, slices.Clone(turn.attachedIDs)
				ui.Show(func() bool {
					_ = turn.statusRevSig.Get()
					return !turn.running && !a.ai.loadingSig.Get()
				}, func() {
					iconButton("columns-2", locales.AiForkChat(), func() {
						a.forkAIConversationAt(forkIdx)
					}).Tooltip(locales.AiForkChat())
					iconButton("pencil", "编辑重发", func() {
						a.ai.query.Set(editPrompt)
						a.ai.attachedContexts = slices.Clone(editAtt)
						a.ai.touchComposer()
					}).Tooltip("填入输入框编辑后重发")
				})
			}
			ui.Column().Style(style.MaxWidth(340), style.Padding(8, 12), style.Gap(4), style.Radius(design.RadiusRow), style.Background(style.Palette.
				Accent.Alpha(0.13)), style.BorderWidth(1), style.BorderColor(style.Palette.
				Accent.Alpha(0.24))).Children(func() {
				if len(turn.contextTags) > 0 {
					ui.Row().Style(style.Gap(4), style.Wrap(true)).Children(func() {
						for _, tag := range turn.contextTags {
							ui.Box().Style(style.Padding(1, 6), style.Radius(4), style.Background(design.ColorCard)).Children(func() {
								ui.Text(tag).Style(style.FontSize(design.TextSmall-1), style.TextColor(style.Palette.Accent))
							})
						}
					})
				}
				ui.Text(turn.query).Style(style.FontSize(design.TextBody)).Selectable()
			})
		})

		ui.Show(func() bool {
			_ = turn.statusRevSig.Get()
			_ = turn.stepsRevSig.Get()
			return turn.running || len(turn.steps) > 0 || turn.explanation != "" || len(turn.commands) > 0 || turn.err != ""
		}, func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Icon(design.Icon("sparkles")).Style(style.FontSize(13), style.TextColor(style.Palette.Accent), style.NoShrink(true))
				ui.Text("AI Agent").Style(style.FontSize(design.TextSmall), style.FontWeight(600), style.TextColor(style.Palette.Text), style.NoShrink(true))
				if turn.modelName != "" {
					ui.Text(turn.modelName).Style(style.FontSize(design.TextSmall-1), style.TextColor(design.ColorTextFaint), style.SingleLine(true), style.Ellipsis("…"), style.MinWidth(0))
				}
			})
		})

		// 多轮推理与工具步骤
		ui.Show(func() bool {
			_ = turn.statusRevSig.Get()
			return turn.compactedNotice != ""
		}, func() {
			ui.Row().Style(style.Padding(4, 8), style.Radius(6), style.Background(style.Palette.Accent.Alpha(0.08)), style.BorderWidth(1), style.BorderColor(style.Palette.Accent.Alpha(0.22))).Children(func() {
				ui.Text(func() string {
					_ = turn.statusRevSig.Get()
					return turn.compactedNotice
				}).Style(style.FontSize(design.TextSmall-0.5), style.TextColor(style.Palette.Accent))
			})
		})

		type aiStepEntry struct {
			idx  int
			step *aiStepRecord
		}
		ui.For(func() []aiStepEntry {
			_ = turn.stepsRevSig.Get()
			out := make([]aiStepEntry, 0, len(turn.steps))
			for sIdx, step := range turn.steps {
				if step == nil {
					continue
				}
				step.init(!turn.running)
				out = append(out, aiStepEntry{idx: sIdx, step: step})
			}
			return out
		}, func(e aiStepEntry) *aiStepRecord { return e.step }, func(e aiStepEntry) {
			sIdx := e.idx
			step := e.step
			step.init(!turn.running)

			ui.Show(func() bool {
				_ = step.thinkRevSig.Get()
				return strings.TrimSpace(step.Thinking) != ""
			}, func() {
				ui.Column().Key(fmt.Sprintf("aiThink:%d:%d", turnIdx, sIdx)).Style(style.Padding(6, 10), style.Radius(design.RadiusRow), style.Background(design.ColorHover)).Children(func() {
					ui.DynamicOn(func() string {
						_ = step.thinkRevSig.Get()
						_ = turn.statusRevSig.Get()
						if step.ThinkingSeconds > 0 {
							return fmt.Sprintf("思考了 %ds", step.ThinkingSeconds)
						}
						if !turn.running {
							return "思考过程"
						}
						return "正在思考…"
					}, func(label string) {
						ui.Collapsible(label, step.thinkExpandedSig, func() {
							ui.Text(func() string {
								_ = step.thinkRevSig.Get()
								return step.Thinking
							}).Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted)).Selectable()
						})
					})
				})
			})

			a.renderStepTools(turnIdx, sIdx, step)

			ui.Show(func() bool {
				return strings.TrimSpace(step.contentSig.Get()) != ""
			}, func() {
				markdown.Stream(step.contentSig, step.doneSig, a.aiMarkdownOptions())
			})
		})

		// 兼容旧结构直接填充 explanation / commands 的情况
		ui.Show(func() bool {
			_ = turn.statusRevSig.Get()
			_ = turn.stepsRevSig.Get()
			return len(turn.steps) == 0 && !turn.running && (turn.explanation != "" || len(turn.commands) > 0)
		}, func() {
			ui.DynamicOn(func() int {
				_ = turn.statusRevSig.Get()
				return len(turn.explanation) + len(turn.commands)*31
			}, func(_ int) {
				var md strings.Builder
				if turn.explanation != "" {
					md.WriteString(turn.explanation)
				}
				for _, cmd := range turn.commands {
					if md.Len() > 0 {
						md.WriteString("\n\n")
					}
					md.WriteString("```bash\n" + cmd + "\n```")
				}
				markdown.View(md.String(), a.aiMarkdownOptions())
			})
		})

		// 运行中始终展示明确阶段反馈与动态指示器（包括首包等待、思考停顿与工具间隙）
		ui.Show(func() bool {
			_ = turn.statusRevSig.Get()
			return turn.running
		}, func() {
			type turnStatusKey struct {
				phase string
				kind  string
			}
			ui.Row().Key(fmt.Sprintf("aiTurnStatus:%d", turnIdx)).Style(style.Padding(7, 10), style.Gap(8), style.Align(style.Center), style.Radius(design.RadiusRow), style.Background(style.Palette.
				Accent.Alpha(0.08)), style.BorderWidth(1), style.BorderColor(style.Palette.
				Accent.Alpha(0.22))).Children(func() {
				ui.DynamicOn(func() turnStatusKey {
					_ = turn.statusRevSig.Get()
					_ = a.ai.approvalRev.Get()
					var activeApproval *aiApproval
					if turnIdx == len(a.ai.turns)-1 {
						activeApproval = a.ai.pendingApproval
					}
					phase, kind := aiTurnActivityStatus(turn, activeApproval)
					if turn.retryNotice != "" && activeApproval == nil {
						phase = turn.retryNotice
					}
					return turnStatusKey{phase: phase, kind: kind}
				}, func(sk turnStatusKey) {
					switch sk.kind {
					case "think":
						loading.Orbit(loading.Options{Size: 14, Color: style.Palette.Accent}).Label(sk.phase).Style(style.NoShrink(true))
					case "tool":
						loading.Arc(loading.Options{Size: 13, Color: style.Palette.Accent}).Label(sk.phase).Style(style.NoShrink(true))
					case "approval":
						loading.Pulse(loading.Options{Size: 13, Color: style.Palette.Accent}).Label(sk.phase).Style(style.NoShrink(true))
					default:
						loading.BouncingDots(loading.Options{Size: 13, Color: style.Palette.Accent}).Label(sk.phase).Style(style.NoShrink(true))
					}
					ui.Text(sk.phase).Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.Text), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
				})
				ui.Show(func() bool {
					_ = a.ai.clockTick.Get()
					return !turn.startedAt.IsZero() && int(time.Since(turn.startedAt).Seconds()) > 0
				}, func() {
					ui.Text(func() string {
						_ = a.ai.clockTick.Get()
						return fmt.Sprintf("%ds", int(time.Since(turn.startedAt).Seconds()))
					}).Style(style.FontSize(design.TextSmall-1), style.TextColor(design.ColorTextFaint), style.FontFeatures("tnum"), style.NoShrink(true))
				})
			})
		})

		ui.Show(func() bool {
			_ = turn.statusRevSig.Get()
			return turn.err != ""
		}, func() {
			ui.Column().Style(style.Gap(6)).Children(func() {
				ui.Text(func() string {
					_ = turn.statusRevSig.Get()
					return turn.err
				}).Style(style.FontSize(design.TextSmall), style.TextColor(design.ColorDanger)).Selectable()
				ui.Show(func() bool {
					_ = turn.statusRevSig.Get()
					return !turn.running && !a.ai.loadingSig.Get()
				}, func() {
					type errActionsKey struct {
						rev        int
						noProfiles bool
						isLast     bool
						mutating   bool
						unknown    bool
						reachedMax bool
						hasPrompt  bool
					}
					ui.DynamicOn(func() errActionsKey {
						_ = a.settingsSig.Get()
						_ = a.localSig.Get()
						return errActionsKey{
							rev:        turn.statusRevSig.Get(),
							noProfiles: len(a.configuredAIProfiles()) == 0,
							isLast:     turnIdx == len(a.ai.turns)-1,
							mutating:   turn.hadMutatingTool,
							unknown:    turn.hasUnknownOutcome,
							reachedMax: turn.reachedMax,
							hasPrompt:  turn.prompt != "",
						}
					}, func(k errActionsKey) {
						ui.Row().Style(style.Gap(8)).Children(func() {
							if k.hasPrompt {
								retryPrompt, retryQuery, retryAtt, retryExtra := turn.prompt, turn.query, turn.attachedIDs, turn.extraErr
								replaceIdx := -1
								if k.isLast {
									replaceIdx = turnIdx
								}
								if k.mutating || k.unknown {
									design.Button("仅重生成解释").Key(fmt.Sprintf("aiRetryExplain:%d", turnIdx)).Style(style.Height(24), style.Padding(0, 10)).OnClick(func() {
										obs := aiModeObserver
										a.startAgentRunAtWithMode(retryQuery, retryPrompt, retryAtt, retryExtra, replaceIdx, &obs)
									})
									if k.unknown {
										design.Button("先检查远端状态").Key(fmt.Sprintf("aiCheckStateBtn:%d", turnIdx)).Style(style.Height(24), style.Padding(0, 10)).OnClick(func() {
											obs := aiModeObserver
											a.startAgentRunAtWithMode("检查上次中断操作的远端实际状态", "上次操作过程中连接中断导致结果未知，请仅使用只读工具检查目标文件/服务当前实际状态，不要重复执行变更。", nil, "", -1, &obs)
										})
									}
								} else {
									design.Button(locales.AiRetry()).Key(fmt.Sprintf("aiRetryTurn:%d", turnIdx)).Style(style.Height(24), style.Padding(0, 10)).OnClick(func() {
										a.startAgentRunAt(retryQuery, retryPrompt, retryAtt, retryExtra, replaceIdx)
									})
								}
							}
							if k.reachedMax && k.isLast {
								design.PrimaryButton("继续执行").Key("aiContinueBtn").Style(style.Height(24), style.Padding(0, 10)).OnClick(func() {
									a.startAgentRun("继续执行排查", "请基于上面的排查进度继续执行剩余步骤。", nil, "")
								})
							}
							if k.noProfiles {
								design.Button("前往配置模型").Key(fmt.Sprintf("aiTurnGoSettings:%d", turnIdx)).Style(style.Height(24), style.Padding(0, 10)).OnClick(a.openAISettings)
							}
						})
					})
				})
			})
		})

		ui.Show(func() bool {
			_ = turn.statusRevSig.Get()
			return !turn.running && (turn.usage.TotalTokens > 0 || turnAnswerText(turn) != "")
		}, func() {
			type footerKey struct {
				statusRev int
				loading   bool
				isLast    bool
			}
			ui.DynamicOn(func() footerKey {
				return footerKey{
					statusRev: turn.statusRevSig.Get(),
					loading:   a.ai.loadingSig.Get(),
					isLast:    turnIdx == len(a.ai.turns)-1,
				}
			}, func(k footerKey) {
				answerText := turnAnswerText(turn)
				if turn.usage.TotalTokens == 0 && answerText == "" {
					return
				}
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					if turn.usage.TotalTokens > 0 {
						u := turn.usage
						usageLine := fmt.Sprintf("Token %s · 输入 %s · 输出 %s",
							formatIntComma(u.TotalTokens), formatIntComma(u.PromptTokens), formatIntComma(u.CompletionTokens))
						if u.CachedTokens > 0 {
							usageLine += " · 缓存 " + formatIntComma(u.CachedTokens)
						}
						if u.ReasoningTokens > 0 {
							usageLine += " · 推理 " + formatIntComma(u.ReasoningTokens)
						}
						ui.Text(usageLine).Style(style.FontSize(design.TextSmall-0.5), style.TextColor(design.ColorTextFaint), style.FontFeatures("tnum"), style.Grow(1), style.MinWidth(0))
					} else {
						ui.Box().Style(style.Grow(1))
					}
					if !k.loading && k.isLast && turn.prompt != "" {
						regenPrompt, regenQuery, regenAtt, regenExtra := turn.prompt, turn.query, turn.attachedIDs, turn.extraErr
						design.Button("重新生成").Key(fmt.Sprintf("aiRegenerateTurn:%d", turnIdx)).Style(style.Height(22), style.Padding(0, 8), style.NoShrink(true)).OnClick(func() {
							a.startAgentRunAt(regenQuery, regenPrompt, regenAtt, regenExtra, turnIdx)
						})
					}
					if answerText != "" {
						design.Button(locales.AiCopyAnswer()).Key(fmt.Sprintf("aiCopyAnswer:%d", turnIdx)).Style(style.Height(22), style.Padding(0, 8), style.NoShrink(true)).OnClick(func() {
							c.WriteClipboard(answerText)
							a.toast(ui.Toast{Title: "回答已复制到剪贴板"})
						})
					}
				})
			})
		})
	})
}

func isDoneReadOnlyToolRecord(tl *aiToolRecord) bool {
	if tl == nil || tl.Status != toolDone {
		return false
	}
	switch tl.Name {
	case "host_info", "terminal_read", "sftp_list", "sftp_read", "tool_output_read":
		return true
	default:
		return false
	}
}

func (a *app) renderStepTools(turnIdx, sIdx int, step *aiStepRecord) {
	if step == nil {
		return
	}
	step.init(false)
	groupRev := ui.NewSignal(0)
	ui.DynamicOn(func() string {
		_ = step.toolsRevSig.Get()
		_ = groupRev.Get()
		var sb strings.Builder
		for i, tl := range step.Tools {
			if tl == nil {
				sb.WriteByte('?')
				continue
			}
			tl.init()
			_ = tl.revSig.Get()
			sb.WriteByte(byte('0' + tl.Status))
			groupKey := fmt.Sprintf("%d:%d:%d", turnIdx, sIdx, i)
			if a.ai.expandedToolGroups != nil && a.ai.expandedToolGroups[groupKey] {
				sb.WriteByte('+')
			}
		}
		return sb.String()
	}, func(_ string) {
		tools := step.Tools
		n := len(tools)
		i := 0
		for i < n {
			if isDoneReadOnlyToolRecord(tools[i]) {
				j := i
				for j < n && isDoneReadOnlyToolRecord(tools[j]) {
					j++
				}
				if j-i >= 3 {
					groupKey := fmt.Sprintf("%d:%d:%d", turnIdx, sIdx, i)
					expanded := a.ai.expandedToolGroups != nil && a.ai.expandedToolGroups[groupKey]
					ui.Column().Style(style.Padding(7, 10), style.Gap(6), style.Radius(design.RadiusRow), style.Background(design.ColorHover), style.BorderWidth(1), style.BorderColor(design.ColorHairline)).Children(func() {
						hdr := ui.ButtonBase().Key("aiToolGroup:" + groupKey).Expanded(expanded).OnClick(func() {
							if a.ai.expandedToolGroups == nil {
								a.ai.expandedToolGroups = map[string]bool{}
							}
							a.ai.expandedToolGroups[groupKey] = !a.ai.expandedToolGroups[groupKey]
							groupRev.Update(func(n int) int { return n + 1 })
						})
						hdr.Children(func() {
							ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
								ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(design.ColorLive), style.NoShrink(true))
								ui.Textf("已完成 %d 项只读探测", j-i).Style(style.FontSize(design.TextSmall), style.FontWeight(500), style.Grow(1), style.MinWidth(0))
								disclosureArrow(expanded, 12)
							})
						})
						if expanded {
							for k := i; k < j; k++ {
								a.renderToolCard(turnIdx, sIdx, k, tools[k])
							}
						}
					})
					i = j
					continue
				}
			}
			a.renderToolCard(turnIdx, sIdx, i, tools[i])
			i++
		}
	})
}

func (a *app) renderToolCard(turnIdx, sIdx, tIdx int, tool *aiToolRecord) {
	if tool == nil {
		return
	}
	tool.init()
	c := ui.Current()

	ui.Column().Style(style.Padding(7, 10), style.Gap(6), style.Radius(design.RadiusRow), style.Background(design.ColorHover), style.BorderWidth(1), style.BorderColor(design.ColorHairline)).Children(func() {
		hdr := ui.ButtonBase().Key(fmt.Sprintf("aiTool:%d:%d:%d", turnIdx, sIdx, tIdx)).Expanded(tool.expandedSig).
			OnClick(func() {
				tool.Expanded = !tool.Expanded
				tool.expandedSig.Set(tool.Expanded)
			})
		hdr.Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.DynamicOn(func() aiToolStatus {
					_ = tool.revSig.Get()
					return tool.Status
				}, func(st aiToolStatus) {
					switch st {
					case toolRunning:
						loading.Arc(loading.Options{Size: 12, Color: style.Palette.Accent}).Label("工具执行中").Style(style.NoShrink(true))
					case toolWaitingApproval:
						loading.Pulse(loading.Options{Size: 12, Color: style.Palette.Accent}).Label("等待确认").Style(style.NoShrink(true))
					default:
						dotColor := style.Palette.Accent
						switch st {
						case toolDone:
							dotColor = design.ColorLive
						case toolError, toolDenied, toolUnknown:
							dotColor = design.ColorDanger
						}
						ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(dotColor), style.NoShrink(true))
					}
				})
				if tool.PaneLabel != "" {
					ui.Text(tool.PaneLabel).Style(style.FontSize(design.TextSmall-1), style.TextColor(design.ColorTextFaint), style.NoShrink(true))
				}
				ui.Text(func() string {
					_ = tool.revSig.Get()
					return tool.Summary
				}).Style(style.FontSize(design.TextSmall), style.Font(design.FontTerminal), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
				ui.Text(func() string {
					_ = tool.revSig.Get()
					if tool.Status == toolRunning {
						_ = a.ai.clockTick.Get()
					}
					switch tool.Status {
					case toolWaitingApproval:
						return "待确认"
					case toolDone:
						return "完成"
					case toolError:
						return "异常"
					case toolDenied:
						return "已拒绝"
					case toolUnknown:
						return "结果未知"
					default:
						if !tool.StartedAt.IsZero() {
							if sec := int(time.Since(tool.StartedAt).Seconds()); sec >= 1 {
								return fmt.Sprintf("执行中 %ds", sec)
							}
						}
						return "执行中"
					}
				}).Style(style.FontSize(design.TextSmall-1), style.TextColor(design.ColorTextFaint), style.FontFeatures("tnum"), style.NoShrink(true))
				disclosureArrow(tool.expandedSig, 12)
			})
		})
		ui.Show(func() bool {
			_ = tool.revSig.Get()
			return tool.Status == toolRunning && !tool.expandedSig.Get() && captureTermTail(tool.Output, 5) != ""
		}, func() {
			ui.Box().Style(style.Padding(5, 8), style.Radius(6), style.Background(design.ColorCard), style.BorderWidth(1), style.BorderColor(design.ColorHairline)).Children(func() {
				ui.Text(func() string {
					_ = tool.revSig.Get()
					return captureTermTail(tool.Output, 5)
				}).Style(style.FontSize(design.TextSmall-0.5), style.Font(design.FontTerminal), style.BreakAll(true), style.TextColor(style.Palette.TextMuted)).Selectable()
			})
		})
		ui.Show(tool.expandedSig, func() {
			ui.DynamicOn(tool.revSig.Get, func(_ int) {
				if tool.RedactedCount > 0 {
					ui.Row().Style(style.Gap(6)).Children(func() {
						chip(fmt.Sprintf("已自动脱敏 %d 处机密", tool.RedactedCount), style.Palette.Accent, style.Palette.Accent.Alpha(0.12))
					})
				}
				if strings.TrimSpace(tool.Args) != "" {
					ui.Text(tool.Args).Style(style.FontSize(design.TextSmall-0.5), style.Font(design.FontTerminal), style.BreakAll(true), style.TextColor(style.Palette.TextMuted)).Selectable()
				}
				if strings.TrimSpace(tool.Output) != "" {
					out := tool.Output
					truncatedPreview := false
					if len(out) > 2400 {
						truncatedPreview = true
						cut := 2400
						for cut > 0 && !utf8.RuneStart(out[cut]) {
							cut--
						}
						out = out[:cut] + "\n...[展开预览已截断]"
					}
					ui.Box().Style(style.Padding(6, 8), style.Radius(6), style.Background(design.ColorCard), style.BorderWidth(1), style.BorderColor(design.ColorHairline)).Children(func() {
						ui.Text(out).Style(style.FontSize(design.TextSmall-0.5), style.Font(design.FontTerminal), style.BreakAll(true), style.TextColor(style.Palette.TextMuted)).Selectable()
					})
					ui.Row().Style(style.Gap(6), style.Justify(style.End)).Children(func() {
						design.Button(locales.AiCopyOutput()).Key(fmt.Sprintf("aiToolCopyOut:%d:%d:%d", turnIdx, sIdx, tIdx)).Style(style.Height(22), style.Padding(0, 8)).OnClick(func() {
							c.WriteClipboard(tool.Output)
							a.toast(ui.Toast{Title: "工具输出已复制到剪贴板"})
						})
						if truncatedPreview || len(tool.Output) > 600 {
							design.Button(locales.AiViewFullOutput()).Key(fmt.Sprintf("aiToolFullOut:%d:%d:%d", turnIdx, sIdx, tIdx)).Style(style.Height(22), style.Padding(0, 8)).OnClick(func() {
								a.ai.fullOutputTitle.Set(tool.Summary)
								a.ai.fullOutputText.Set(tool.Output)
								a.ai.fullOutputScroll.ScrollTo(0, 0)
								a.ai.fullOutputOpen.Set(true)
							})
						}
					})
				}
			})
		})
		ui.Show(func() bool {
			_ = tool.revSig.Get()
			return tool.Status == toolDone && tool.Rollback != nil
		}, func() {
			ui.DynamicOn(func() bool {
				_ = tool.revSig.Get()
				return tool.Rollback != nil && tool.Rollback.RolledBack
			}, func(rolledBack bool) {
				ui.Row().Style(style.Gap(6), style.Justify(style.End)).Children(func() {
					if rolledBack {
						ui.Text(locales.AiRolledBack()).Style(style.FontSize(design.TextSmall-0.5), style.TextColor(design.ColorTextFaint))
					} else {
						rbTool := tool
						design.Button(locales.AiRollback()).Key(fmt.Sprintf("aiToolRollback:%d:%d:%d", turnIdx, sIdx, tIdx)).Style(style.Height(22), style.Padding(0, 8)).OnClick(func() {
							a.ai.rollbackTool = rbTool
							a.ai.rollbackOpen.Set(true)
						})
					}
				})
			})
		})
	})
}

func isShellCodeLang(lang string) bool {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "", "sh", "bash", "zsh", "shell", "console", "fish", "ash", "dash":
		return true
	default:
		return false
	}
}

func (a *app) aiMarkdownOptions() *markdown.Options {
	if a.aiMdOpts == nil {
		c := ui.Current()
		a.aiMdOpts = &markdown.Options{
			Theme: &markdown.Theme{
				FontSize:            design.TextBody,
				CodeFont:            design.FontTerminal,
				CodeBlockBackground: design.ColorCard,
				CodeBlockBorder:     design.ColorCardBorder,
				CodeBlockRadius:     8,
			},
			WrapCode: true,
			Reveal:   &markdown.Reveal{Unit: markdown.AtOnce, Fade: -1},
			OnLink: func(url string) bool {
				if strings.HasPrefix(url, "#") {
					return false
				}
				if a.openURL == nil || a.openURL(url) != nil {
					if c != nil {
						c.WriteClipboard(url)
					}
					a.toast(ui.Toast{Title: "无法打开浏览器，已复制链接"})
				}
				return true
			},
			CodeBlock: func(b *markdown.CodeBlockView) {
				curCtx := ui.Current()
				if curCtx == nil {
					curCtx = c
				}
				isShell := isShellCodeLang(b.Language)
				langLabel := strings.TrimSpace(b.Language)
				if langLabel == "" {
					if isShell {
						langLabel = "shell"
					} else {
						langLabel = "code"
					}
				}
				copyLabel := locales.AiCopyCode()
				copyToast := "代码已复制到剪贴板"
				if isShell {
					copyLabel = locales.AiCopyCommand()
					copyToast = "命令已复制到剪贴板"
				}
				isMultiline := func() bool {
					return strings.ContainsAny(strings.TrimRight(b.Code(), "\r\n"), "\r\n")
				}
				ui.Column().Style(style.Radius(8), style.Background(design.ColorCard), style.BorderWidth(1), style.BorderColor(design.ColorCardBorder), style.Overflow(style.Clip)).Children(func() {
					ui.Row().Style(style.Padding(5, 8), style.Gap(6), style.Align(style.Center), style.Background(design.ColorHover), style.BorderColor(design.ColorHairline), style.BorderWidth(0, 0, 1, 0)).Children(func() {
						ui.Text(langLabel).Style(style.FontSize(design.TextSmall-1), style.Font(design.FontTerminal), style.TextColor(design.ColorTextFaint), style.SingleLine(true), style.NoShrink(true))
						ui.Spacer()
						ui.Show(func() bool {
							return isShell && isMultiline()
						}, func() {
							ui.Text("多行脚本请复制后核对执行").Style(style.FontSize(design.TextSmall-1), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"))
						})
						design.Button(copyLabel).Key(fmt.Sprintf("aiCopyBtn:%p", b)).Style(style.Height(22), style.Padding(0, 8), style.NoShrink(true)).OnClick(func() {
							code := strings.TrimRight(b.Code(), "\r\n")
							if curCtx != nil {
								curCtx.WriteClipboard(code)
							}
							a.toast(ui.Toast{Title: copyToast})
						})
						ui.Show(func() bool {
							return isShell && strings.TrimSpace(b.Code()) != ""
						}, func() {
							design.Button(locales.AiSaveAsSnippet()).Key(fmt.Sprintf("aiSaveSnippet:%p", b)).Style(style.Height(22), style.Padding(0, 8), style.NoShrink(true)).OnClick(func() {
								code := strings.TrimSpace(b.Code())
								a.openSnippets()
								a.startAddSnippet()
								a.snippetPanel.body.Set(code)
							})
						})
						ui.Show(func() bool {
							return isShell && !isMultiline() && strings.TrimSpace(b.Code()) != ""
						}, func() {
							design.PrimaryButton(locales.AiInsertTerminal()).Key(fmt.Sprintf("aiInsertBtn:%p", b)).Style(style.Height(22), style.Padding(0, 8), style.NoShrink(true)).OnClick(func() {
								a.insertCommandToTerminal(strings.TrimRight(b.Code(), "\r\n"))
							})
						})
					})
					b.Body()
				})
			},
		}
	}
	return a.aiMdOpts
}

// aiApprovalCmdMaxHeight 根据窗口高度计算审批卡片内命令预览区的最大高度，避免长脚本把确认按钮挤出视口。
func aiApprovalCmdMaxHeight(windowH float32) float32 {
	if windowH <= 0 {
		return 220
	}
	return max(min(min(windowH*0.32, 260), windowH-360), 72)
}

func diffAddDelCounts(diffText string) (adds, dels int) {
	for _, line := range strings.Split(diffText, "\n") {
		switch {
		case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
			adds++
		case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
			dels++
		}
	}
	return
}

func renderUnifiedDiffLines(diffText string) {
	lines := strings.Split(diffText, "\n")
	ui.Column().Style(style.Gap(1)).Children(func() {
		for idx, line := range lines {
			col := style.Palette.Text
			var rowBg style.Color
			hasBg := false
			switch {
			case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
				col = design.ColorLive
				rowBg = design.ColorLive.Alpha(0.10)
				hasBg = true
			case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
				col = design.ColorDanger
				rowBg = design.ColorDanger.Alpha(0.10)
				hasBg = true
			case strings.HasPrefix(line, "@@"):
				col = style.Palette.Accent
				rowBg = style.Palette.Accent.Alpha(0.08)
				hasBg = true
			case strings.HasPrefix(line, "---") || strings.HasPrefix(line, "+++"):
				col = style.Palette.TextMuted
			}
			rowAttrs := []style.Attr{style.Gap(6), style.Padding(1, 4), style.Radius(3)}
			if hasBg {
				rowAttrs = append(rowAttrs, style.Background(rowBg))
			}
			ui.Row().Style(rowAttrs...).Children(func() {
				ui.Textf("%3d", idx+1).Style(style.FontSize(design.TextSmall-1.5), style.Font(design.FontTerminal), style.TextColor(design.ColorTextFaint), style.FontFeatures("tnum"), style.Width(24), style.NoShrink(true))
				ui.Text(line).Style(style.FontSize(design.TextSmall-0.5), style.Font(design.FontTerminal), style.BreakAll(true), style.TextColor(col), style.Grow(1), style.MinWidth(0)).Selectable()
			})
		}
	})
}

func (a *app) aiApprovalCard(ap *aiApproval) {
	ap.init()
	c := ui.Current()
	bg := design.ColorHover
	border := style.Palette.Accent.Alpha(0.45)
	title := "请求执行命令确认"
	approveLabel := locales.AiApproveExec()
	if ap.kind == approvalFileWrite {
		title = "修改文件确认"
		approveLabel = "允许写入"
	}
	titleColor := style.Palette.Accent
	if ap.dangerous || ap.production {
		bg = design.ColorDangerSoft
		border = design.ColorDanger.Alpha(0.55)
		titleColor = design.ColorDanger
		if ap.kind == approvalFileWrite {
			if ap.dangerous {
				title = "高危文件修改确认"
			} else {
				title = "生产环境文件修改确认"
			}
		} else if ap.dangerous {
			title = "高危命令拦截确认"
		} else {
			title = "生产环境命令确认"
		}
	}
	winSize := c.Size()
	cmdMaxH := func() float32 { return aiApprovalCmdMaxHeight(winSize.Get().Height) }
	card := ui.Column().Style(style.Margin(0, 10, 6, 10), style.Padding(10), style.Gap(8), style.Radius(design.RadiusRow), style.Background(bg), style.BorderWidth(1), style.BorderColor(border), style.NoShrink(true))
	card.OnShortcut(0, ui.KeyEscape, func() {
		if ap.editingSig.Peek() || ap.showDenyInputSig.Peek() {
			return
		}
		a.resolveAgentApproval(ap, aiApprovalDecision{})
	})
	if ap.kind == approvalExec {
		card.OnShortcut(0, ui.KeyE, func() {
			if ap.editingSig.Peek() || ap.showDenyInputSig.Peek() {
				return
			}
			ap.editing = true
			ap.editingSig.Set(true)
		})
	}
	if !ap.dangerous && !ap.production {
		card.OnShortcut(chromeShortcut(), ui.KeyEnter, func() {
			if ap.editingSig.Peek() || ap.showDenyInputSig.Peek() {
				return
			}
			a.resolveAgentApproval(ap, aiApprovalDecision{
				approved:  true,
				editedCmd: ap.commandText(),
			})
		})
	}
	card.Children(func() {
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Text(title).Style(style.FontSize(design.TextSmall), style.FontWeight(600), style.TextColor(titleColor), style.Grow(1), style.MinWidth(0))
			if ap.target != "" {
				ui.Text(ap.target).Style(style.FontSize(design.TextSmall-0.5), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"))
			}
			if ap.diff != "" {
				adds, dels := diffAddDelCounts(ap.diff)
				ui.Textf("+%d / -%d", adds, dels).Style(style.FontSize(design.TextSmall-1), style.Font(design.FontTerminal), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
				if strings.Count(ap.diff, "\n") > 12 {
					design.Button(locales.AiExpandDiff()).Key("aiApprovalExpandDiffBtn").Style(style.Height(20), style.Padding(0, 7), style.NoShrink(true)).OnClick(func() {
						a.ai.diffModalTitle.Set(ap.filePath)
						a.ai.diffModalText.Set(ap.diff)
						a.ai.diffModalScroll.ScrollTo(0, 0)
						a.ai.diffModalOpen.Set(true)
					})
				}
			}
			design.Button("复制").Key("aiApprovalCopyBtn").Style(style.Height(20), style.Padding(0, 7), style.NoShrink(true)).OnClick(func() {
				copyContent := ap.commandText()
				if ap.diff != "" {
					copyContent = ap.diff
				}
				c.WriteClipboard(copyContent)
				a.toast(ui.Toast{Title: "已复制到剪贴板"})
			})
			if ap.kind == approvalExec {
				design.Button(func() string {
					if ap.editingSig.Get() {
						return "完成编辑"
					}
					return "编辑"
				}).Key("aiApprovalEditBtn").Style(style.Height(20), style.Padding(0, 7), style.NoShrink(true)).OnClick(func() {
					next := !ap.editingSig.Peek()
					ap.editing = next
					ap.editingSig.Set(next)
				})
			}
		})
		if ap.reason != "" {
			ui.Text(ap.reason).Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted))
		}
		if len(ap.riskReasons) > 0 || ap.suspiciousChars {
			ui.Row().Style(style.Gap(4), style.Wrap(true)).Children(func() {
				if ap.suspiciousChars {
					chip("含隐藏控制字符", design.ColorDanger, design.ColorDangerSoft)
				}
				for _, rr := range ap.riskReasons {
					chip(rr, design.ColorDanger, design.ColorDangerSoft)
				}
			})
		}
		if ap.filePath != "" {
			ui.Text(ap.filePath).Style(style.FontSize(design.TextSmall-0.5), style.Font(design.FontTerminal), style.TextColor(style.Palette.Accent), style.SingleLine(true), style.Ellipsis("…"))
		}
		ui.Box().Style(style.Radius(6), style.Background(design.ColorCard), style.BorderWidth(1), style.BorderColor(design.ColorCardBorder), style.Overflow(style.Clip)).Children(func() {
			ui.ScrollView().Key("aiApprovalCmdScroll").
				Style(style.MaxHeight(cmdMaxH)).
				TrackScroll(ap.scroll).
				KeepScrollbars(true).
				Children(func() {
					ui.Box().Style(style.Padding(6, design.ScrollGutter, 6, 8)).Children(func() {
						if ap.kind == approvalExec {
							ui.DynamicOn(ap.editingSig.Get, func(editing bool) {
								if editing {
									ui.TextArea(ap.commandSig).Key("aiApprovalEditArea").
										Style(style.Height(func() float32 {
											return max(cmdMaxH()-16, 96)
										}), style.Font(design.FontTerminal), style.FontSize(design.TextSmall))
								} else if ap.diff != "" {
									renderUnifiedDiffLines(ap.diff)
								} else {
									displayCmd := ap.commandText()
									if esc, susp := ai.EscapeSuspiciousForDisplay(displayCmd); susp {
										displayCmd = esc
									}
									ui.Text(displayCmd).Style(style.FontSize(design.TextSmall), style.Font(design.FontTerminal), style.BreakAll(true)).Selectable()
								}
							})
						} else if ap.diff != "" {
							renderUnifiedDiffLines(ap.diff)
						} else {
							displayCmd := ap.command
							if esc, susp := ai.EscapeSuspiciousForDisplay(ap.command); susp {
								displayCmd = esc
							}
							ui.Text(displayCmd).Style(style.FontSize(design.TextSmall), style.Font(design.FontTerminal), style.BreakAll(true)).Selectable()
						}
					})
				})
		})
		ui.Show(ap.showDenyInputSig.Get, func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.TextInput(ap.denyFeedbackSig).
					Placeholder("告诉 AI 为什么拒绝或希望如何修改…").
					OnSubmit(func() {
						a.resolveAgentApproval(ap, aiApprovalDecision{feedback: strings.TrimSpace(ap.denyText())})
					}).
					Key("aiDenyFeedbackInput").
					Style(style.Grow(1), style.MinWidth(0)).AutoFocus()
				design.Button("提交拒绝").Key("aiDenyFeedbackSendBtn").Style(style.Height(26), style.Padding(0, 10)).OnClick(func() {
					a.resolveAgentApproval(ap, aiApprovalDecision{feedback: strings.TrimSpace(ap.denyText())})
				})
			})
		})
		ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
			design.Button(locales.AiDenyExec()).Key("aiDenyBtn").Style(style.Height(26), style.Padding(0, 12)).OnClick(func() {
				a.resolveAgentApproval(ap, aiApprovalDecision{})
			})
			design.Button(locales.AiDenyWithFeedback()).Key("aiDenyFeedbackToggleBtn").Style(style.Height(26), style.Padding(0, 10)).OnClick(func() {
				next := !ap.showDenyInputSig.Peek()
				ap.showDenyInput = next
				ap.showDenyInputSig.Set(next)
			})
			if !ap.dangerous && ap.kind == approvalExec && ap.baseProg != "" {
				design.Button("本会话允许 "+ap.baseProg).Key("aiAllowSessionBtn").Style(style.Height(26), style.Padding(0, 10)).OnClick(func() {
					a.resolveAgentApproval(ap, aiApprovalDecision{
						approved:     true,
						editedCmd:    ap.commandText(),
						allowSession: true,
					})
				})
			}
			if ap.dangerous || ap.production {
				btn := design.Button("").Key("aiApproveBtn").Label(approveLabel).Style(style.Height(26), style.Padding(0, 12), style.Background(design.ColorDangerSoft), style.BorderWidth(1), style.BorderColor(design.ColorDanger.Alpha(0.55))).
					OnClick(func() {
						a.resolveAgentApproval(ap, aiApprovalDecision{
							approved:  true,
							editedCmd: ap.commandText(),
						})
					})
				btn.Children(func() {
					ui.Text(approveLabel).Style(style.FontWeight(600), style.TextColor(design.ColorDanger))
				})
			} else {
				design.PrimaryButton(approveLabel).Key("aiApproveBtn").Style(style.Height(26), style.Padding(0, 12)).OnClick(func() {
					a.resolveAgentApproval(ap, aiApprovalDecision{
						approved:  true,
						editedCmd: ap.commandText(),
					})
				})
			}
		})
	})
}

func (a *app) resolveAgentApproval(ap *aiApproval, dec aiApprovalDecision) {
	if a.ai.pendingApproval != ap {
		return
	}
	ap.command = ap.commandText()
	ap.denyFeedback = ap.denyText()
	a.ai.setPendingApproval(nil)
	if c := a.ai.convByID(a.ai.convID); c != nil && c.PendingApproval == ap {
		c.PendingApproval = nil
	}
	a.ai.touchComposer()
	a.emitAIActivity()
	select {
	case ap.answer <- dec:
	default:
	}
}

func aiMentionToken(q string) (start int, needle string, matched bool) {
	idx := strings.LastIndexByte(q, '@')
	if idx < 0 {
		return 0, "", false
	}
	if idx > 0 {
		prev := q[idx-1]
		if prev != ' ' && prev != '\t' && prev != '\n' && prev != '\r' {
			return 0, "", false
		}
	}
	tail := q[idx+1:]
	if strings.ContainsAny(tail, " \t\r\n") {
		return 0, "", false
	}
	return idx, strings.ToLower(tail), true
}

func (a *app) matchingSlashCommands(q string) []aiSlashCommand {
	qTrim := strings.ToLower(strings.TrimSpace(q))
	all := make([]aiSlashCommand, 0, len(aiSlashCommands)+len(a.settings.AISlashPlaybooks))
	all = append(all, aiSlashCommands...)
	for _, pb := range a.settings.AISlashPlaybooks {
		cmd := strings.TrimSpace(pb.Cmd)
		if cmd == "" {
			continue
		}
		if !strings.HasPrefix(cmd, "/") {
			cmd = "/" + cmd
		}
		title := strings.TrimSpace(pb.Title)
		if title == "" {
			title = strings.TrimPrefix(cmd, "/")
		}
		all = append(all, aiSlashCommand{
			Cmd:    cmd,
			Title:  title,
			Desc:   "自定义剧本",
			Prompt: pb.Prompt,
		})
	}
	var out []aiSlashCommand
	for _, sc := range all {
		if strings.HasPrefix(q, "/") && len(q) > 1 && !strings.HasPrefix(strings.ToLower(sc.Cmd), qTrim) {
			continue
		}
		out = append(out, sc)
	}
	return out
}

func matchingMentionOptions(mentionMatched bool, needle string) []aiMentionOption {
	var out []aiMentionOption
	for _, opt := range aiMentionOptions {
		if mentionMatched && needle != "" &&
			!strings.Contains(strings.ToLower(opt.ID), needle) &&
			!strings.Contains(strings.ToLower(opt.Label), needle) {
			continue
		}
		out = append(out, opt)
	}
	return out
}

func aiComposerHeight(q string) float32 {
	if q == "" {
		return 54
	}
	lines := 0
	for _, seg := range strings.Split(q, "\n") {
		n := len([]rune(seg))
		wrapped := max(1, (n+35)/36)
		lines += wrapped
	}
	return min(max(float32(lines)*18+16, 54), 140)
}

func (a *app) aiComposer() {
	p := &a.ai

	type aiMentionViewKey struct {
		needle  string
		matched bool
	}

	ui.Column().Style(style.Padding(6, 8, 8, 8), style.Gap(6), style.BorderColor(design.ColorHairline), style.NoShrink(true), style.BorderWidth(1, 0, 0, 0)).Children(func() {
		showSlash := func() bool {
			return p.showSlash.Get() || strings.HasPrefix(p.query.Get(), "/")
		}
		ui.Show(showSlash, func() {
			ui.Column().Style(style.Padding(6), style.Gap(2), style.Radius(design.RadiusRow), style.Background(design.ColorHover), style.BorderWidth(1), style.BorderColor(design.ColorCardBorder)).Children(func() {
				ui.DynamicOn(func() string {
					_ = p.composerRev.Get()
					return p.query.Get()
				}, func(q string) {
					slashItems := a.matchingSlashCommands(q)
					if len(slashItems) == 0 {
						ui.Text("没有匹配的快捷指令").Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted), style.Padding(4, 8))
						return
					}
					for idx, sc := range slashItems {
						i := idx
						item := sc
						isSelected := func() bool {
							sel := p.popupIdx.Get()
							if sel < 0 {
								sel = 0
							} else if sel >= len(slashItems) {
								sel = len(slashItems) - 1
							}
							return i == sel
						}
						ui.ButtonBase().Key("aiSlash:"+item.Cmd).
							Style(
								style.Padding(5, 8), style.Radius(6), style.Justify(style.Start), style.Align(style.Stretch),
								design.Hover, style.Hover(style.Background(design.ColorSelected)),
								style.Background(func() style.Color {
									if isSelected() {
										return design.ColorSelected
									}
									return style.Color{}
								}),
							).
							OnClick(func() {
								a.runSlashCommand(item)
							}).
							Children(func() {
								ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Grow(1), style.MinWidth(0)).Children(func() {
									ui.Text(item.Cmd).Style(style.FontSize(design.TextSmall), style.Font(design.FontTerminal), style.TextColor(style.Palette.Accent), style.NoShrink(true))
									ui.Text(item.Title).Style(style.FontSize(design.TextSmall), style.FontWeight(500), style.NoShrink(true))
									ui.Text(item.Desc).Style(style.FontSize(design.TextSmall-1), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
								})
							})
					}
				})
			})
		})

		showMentions := func() bool {
			if p.showMentions.Get() {
				return true
			}
			_, _, matched := aiMentionToken(p.query.Get())
			return matched
		}
		ui.Show(showMentions, func() {
			ui.Column().Style(style.Padding(6), style.Gap(2), style.Radius(design.RadiusRow), style.Background(design.ColorHover), style.BorderWidth(1), style.BorderColor(design.ColorCardBorder)).Children(func() {
				ui.DynamicOn(func() aiMentionViewKey {
					_, needle, matched := aiMentionToken(p.query.Get())
					return aiMentionViewKey{needle: needle, matched: matched}
				}, func(k aiMentionViewKey) {
					mentionItems := matchingMentionOptions(k.matched, k.needle)
					if len(mentionItems) == 0 {
						ui.Text("没有匹配的上下文引用").Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted), style.Padding(4, 8))
						return
					}
					for idx, opt := range mentionItems {
						i := idx
						item := opt
						isSelected := func() bool {
							sel := p.popupIdx.Get()
							if sel < 0 {
								sel = 0
							} else if sel >= len(mentionItems) {
								sel = len(mentionItems) - 1
							}
							return i == sel
						}
						ui.ButtonBase().Key("aiMention:"+item.ID).
							Style(
								style.Padding(5, 8), style.Radius(6), style.Justify(style.Start), style.Align(style.Stretch),
								design.Hover, style.Hover(style.Background(design.ColorSelected)),
								style.Background(func() style.Color {
									if isSelected() {
										return design.ColorSelected
									}
									return style.Color{}
								}),
							).
							OnClick(func() {
								q := p.query.Peek()
								if start, _, ok := aiMentionToken(q); ok {
									p.query.Set(q[:start])
								}
								a.attachAIContext(item.ID)
								p.showMentions.Set(false)
								p.popupIdx.Set(0)
							}).
							Children(func() {
								ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Grow(1), style.MinWidth(0)).Children(func() {
									ui.Text("@"+item.Label).Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.Accent), style.FontWeight(500), style.NoShrink(true))
									ui.Text(item.Desc).Style(style.FontSize(design.TextSmall-1), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
								})
							})
					}
				})
			})
		})

		// 待发送队列（运行中继续输入自动排队）
		ui.Show(func() bool {
			_ = p.composerRev.Get()
			return len(p.queuedPrompts) > 0
		}, func() {
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				ui.DynamicOn(p.composerRev.Get, func(_ int) {
					for qIdx, qp := range p.queuedPrompts {
						idx := qIdx
						ui.Row().Style(style.Padding(2, 6), style.Gap(4), style.Align(style.Center), style.Radius(design.RadiusChip), style.Background(design.ColorHover), style.BorderWidth(1), style.BorderColor(design.ColorHairline)).Children(func() {
							ui.Text("排队："+qp).Style(style.FontSize(design.TextSmall-1), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.MaxWidth(220))
							ui.ButtonBase().Key(fmt.Sprintf("aiDropQueue:%d", idx)).Label("取消排队").Style(style.Width(14), style.Height(14), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
								ui.Icon(design.Icon("x")).Style(style.FontSize(10), style.TextColor(design.ColorTextFaint))
							}).OnClick(func() {
								if idx < len(p.queuedPrompts) {
									p.queuedPrompts = slices.Delete(p.queuedPrompts, idx, idx+1)
									if conv := p.convByID(p.convID); conv != nil {
										conv.QueuedPrompts = p.queuedPrompts
									}
									p.touchComposer()
								}
							})
						})
					}
				})
			})
		})

		// 已附加的 @ 上下文标签与图片附件
		ui.Show(func() bool {
			_ = p.composerRev.Get()
			return len(p.attachedContexts) > 0 || len(p.attachedImages) > 0
		}, func() {
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				ui.DynamicOn(p.composerRev.Get, func(_ int) {
					for _, id := range p.attachedContexts {
						ctxID := id
						ui.Row().Style(style.Padding(2, 6), style.Gap(4), style.Align(style.Center), style.Radius(design.RadiusChip), style.Background(style.Palette.Accent.Alpha(0.12)), style.BorderWidth(1), style.BorderColor(style.Palette.Accent.Alpha(0.28))).Children(func() {
							ui.Text(mentionLabel(ctxID)).Style(style.FontSize(design.TextSmall-0.5), style.TextColor(style.Palette.Accent))
							ui.ButtonBase().Key("aiDropCtx:"+ctxID).Label("移除 "+mentionLabel(ctxID)).Style(style.Width(14), style.Height(14), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
								ui.Icon(design.Icon("x")).Style(style.FontSize(10), style.TextColor(style.Palette.Accent))
							}).OnClick(func() {
								a.removeAIContext(ctxID)
							})
						})
					}
					for i, img := range p.attachedImages {
						idx := i
						im := img
						ui.Row().Style(style.Padding(2, 6), style.Gap(4), style.Align(style.Center), style.Radius(design.RadiusChip), style.Background(design.ColorChip), style.BorderWidth(1), style.BorderColor(design.ColorCardBorder)).Children(func() {
							ui.Text("图:"+im.Name).Style(style.FontSize(design.TextSmall-0.5), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.MaxWidth(140))
							ui.ButtonBase().Key(fmt.Sprintf("aiDropImg:%d", idx)).Label("移除图片 "+im.Name).Style(style.Width(14), style.Height(14), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
								ui.Icon(design.Icon("x")).Style(style.FontSize(10), style.TextColor(design.ColorTextFaint))
							}).OnClick(func() {
								if idx < len(p.attachedImages) {
									p.attachedImages = slices.Delete(p.attachedImages, idx, idx+1)
									p.touchComposer()
								}
							})
						})
					}
				})
			})
		})

		// 外发去向与脱敏状态提示条
		ui.Row().Style(style.Padding(0, 2), style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Text(func() string {
				_ = a.settingsSig.Get()
				loc := a.localSig.Get()
				_ = p.composerRev.Get()
				cfgHdr := a.activeAIConfig()
				destKind := "外部端点"
				if isLoopbackAIBaseURL(cfgHdr.BaseURL) {
					destKind = "本地模型"
				}
				destLabel := fmt.Sprintf("发送至：%s", destKind)
				if cfgHdr.Model != "" {
					destLabel += " (" + cfgHdr.Model + ")"
				}
				redactTag := "脱敏开"
				if loc.DisableAIRedact {
					redactTag = "脱敏关"
				}
				return destLabel + " · " + redactTag
			}).Style(style.FontSize(design.TextSmall-1), style.TextColor(design.ColorTextFaint), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
			ui.Show(func() bool {
				_ = p.composerRev.Get()
				return strings.TrimSpace(p.query.Get()) != "" || len(p.attachedContexts) > 0 || p.contextError != ""
			}, func() {
				ui.ButtonBase().Key("aiPreviewOutboundBtn").Style(style.Padding(1, 5), style.Radius(4)).OnClick(func() {
					p.showSendPreview.Set(!p.showSendPreview.Peek())
				}).Children(func() {
					ui.Text(func() string {
						if p.showSendPreview.Get() {
							return "收起预览"
						}
						return "预览外发"
					}).Style(style.FontSize(design.TextSmall-1), style.TextColor(style.Palette.Accent), style.NoWrap(true))
				})
			})
		})
		ui.Show(p.showSendPreview.Get, func() {
			ui.Column().Key("aiOutboundPreviewBox").Style(style.Padding(6, 8), style.Gap(3), style.Radius(6), style.Background(design.ColorCard), style.BorderWidth(1), style.BorderColor(design.ColorCardBorder)).Children(func() {
				ui.Text("即将发送的脱敏内容预览：").Style(style.FontSize(design.TextSmall-1), style.FontWeight(600), style.TextColor(style.Palette.TextMuted))
				ui.Text(func() string {
					_ = p.composerRev.Get()
					_ = a.settingsSig.Get()
					loc := a.localSig.Get()
					_, _, redactRx := a.compiledAIRegexes()
					previewSrc := p.query.Get()
					if p.contextError != "" {
						previewSrc = "[终端上下文]\n" + p.contextError + "\n" + previewSrc
					}
					if !loc.DisableAIRedact {
						previewSrc, _ = ai.RedactSecretsWithCustom(previewSrc, redactRx)
					}
					if len([]rune(previewSrc)) > 360 {
						previewSrc = string([]rune(previewSrc)[:360]) + "…"
					}
					return previewSrc
				}).Style(style.FontSize(design.TextSmall-1), style.Font(design.FontTerminal), style.BreakAll(true), style.TextColor(style.Palette.TextMuted)).Selectable()
			})
		})

		// 输入卡片：多行文本框（Enter 发送，Shift+Enter 换行）+ 底部工具行
		ui.Column().Style(style.Padding(7, 8), style.Gap(6), style.Radius(design.RadiusRow), style.Background(design.ColorHover), style.BorderWidth(1), style.BorderColor(design.ColorCardBorder)).Children(func() {
			placeholder := func() string {
				_ = p.approvalRev.Get()
				_ = p.streamRev.Get()
				_ = p.composerRev.Get()
				if p.pendingApproval != nil {
					return "请先确认或拒绝上方的命令执行请求"
				}
				if p.contextError != "" && len(p.turns) == 0 {
					return "按回车直接诊断报错，或补充说明你想排查的问题"
				}
				return "向 AI Agent 发送消息（Enter 发送，Shift+Enter 换行），@ 引用，/ 快捷命令"
			}
			ui.TextArea(p.query).
				Placeholder(placeholder).
				OnTextKey(func(k ui.TextKey) bool {
					cur := k.Text()
					_, needle, mMatched := aiMentionToken(cur)
					slashOpen := p.showSlash.Peek() || strings.HasPrefix(cur, "/")
					mentionOpen := p.showMentions.Peek() || mMatched
					if k.Key == ui.KeyEscape && (slashOpen || mentionOpen) {
						p.showMentions.Set(false)
						p.showSlash.Set(false)
						p.popupIdx.Set(0)
						return true
					}
					if slashOpen {
						items := a.matchingSlashCommands(cur)
						if len(items) > 0 {
							switch k.Key {
							case ui.KeyUp:
								p.popupIdx.Set((p.popupIdx.Peek() - 1 + len(items)) % len(items))
								return true
							case ui.KeyDown:
								p.popupIdx.Set((p.popupIdx.Peek() + 1) % len(items))
								return true
							case ui.KeyTab, ui.KeyEnter:
								if k.Mods == 0 {
									idx := min(max(p.popupIdx.Peek(), 0), len(items)-1)
									p.query.Set(cur)
									a.runSlashCommand(items[idx])
									k.SetText(p.query.Peek())
									p.popupIdx.Set(0)
									return true
								}
							}
						}
					} else if mentionOpen {
						items := matchingMentionOptions(mMatched, needle)
						if len(items) > 0 {
							switch k.Key {
							case ui.KeyUp:
								p.popupIdx.Set((p.popupIdx.Peek() - 1 + len(items)) % len(items))
								return true
							case ui.KeyDown:
								p.popupIdx.Set((p.popupIdx.Peek() + 1) % len(items))
								return true
							case ui.KeyTab, ui.KeyEnter:
								if k.Mods == 0 {
									idx := min(max(p.popupIdx.Peek(), 0), len(items)-1)
									if start, _, ok := aiMentionToken(cur); ok {
										cur = cur[:start]
										k.SetText(cur)
										p.query.Set(cur)
									}
									a.attachAIContext(items[idx].ID)
									p.showMentions.Set(false)
									p.popupIdx.Set(0)
									return true
								}
							}
						}
					}
					if k.Key == ui.KeyUp && k.Mods == 0 && !slashOpen && !mentionOpen && strings.TrimSpace(cur) == "" && len(p.inputHistory) > 0 {
						if p.inputHistIdx <= 0 || p.inputHistIdx > len(p.inputHistory) {
							p.inputHistIdx = len(p.inputHistory)
						}
						if p.inputHistIdx > 0 {
							p.inputHistIdx--
							val := p.inputHistory[p.inputHistIdx]
							p.query.Set(val)
							k.SetText(val)
							return true
						}
					}
					if k.Key == ui.KeyDown && k.Mods == 0 && !slashOpen && !mentionOpen && len(p.inputHistory) > 0 && p.inputHistIdx < len(p.inputHistory) {
						p.inputHistIdx++
						val := ""
						if p.inputHistIdx < len(p.inputHistory) {
							val = p.inputHistory[p.inputHistIdx]
						}
						p.query.Set(val)
						k.SetText(val)
						return true
					}
					if k.Key == ui.KeyEnter && k.Mods == 0 {
						p.query.Set(cur)
						a.submitAIInput()
						k.SetText(p.query.Peek())
						return true
					}
					return false
				}).
				Key("aiQueryInput").
				Label("AI 提问输入框").
				Style(style.Height(func() float32 { return aiComposerHeight(p.query.Get()) })).
				AutoFocus()

			ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
				design.Button("@").Key("aiMentionBtn").Label("引用上下文").Tooltip("@ 引用终端或主机上下文").
					Style(style.Height(24), style.Padding(0, 7)).OnClick(func() {
					p.showMentions.Set(!p.showMentions.Peek())
					p.showSlash.Set(false)
					p.popupIdx.Set(0)
				})
				design.Button("/").Key("aiSlashBtn").Label("快捷指令").Tooltip("/ 快捷运维指令").
					Style(style.Height(24), style.Padding(0, 7)).OnClick(func() {
					p.showSlash.Set(!p.showSlash.Peek())
					p.showMentions.Set(false)
					p.popupIdx.Set(0)
				})
				iconButton("file-plus", "附加图片（PNG/JPEG/WebP，最多 3 张）", a.pickAIImageAttachment).Style(style.Width(24), style.Height(24))

				modelLabelFn := func() string {
					_ = a.settingsSig.Get()
					_ = p.composerRev.Get()
					cfg := a.activeAIConfig()
					configured := a.configuredAIProfiles()
					if len(configured) == 0 && len(a.settings.AIProfiles) > 0 {
						return "未启用 AI 模型"
					}
					if cfg.Name != "" && cfg.Model != "" {
						return cfg.Name + " · " + cfg.Model
					}
					if cfg.Name != "" {
						return cfg.Name + " · 未选模型"
					}
					if cfg.Model != "" {
						return cfg.Model
					}
					return "选择 AI 模型"
				}
				design.Button(modelLabelFn).
					Key("aiModelSwitchBtn").
					PopoverMenuButton(func(m *ui.Menu) {
						styleGlassMenu(m)
						cfg := a.activeAIConfig()
						configured := a.configuredAIProfiles()
						hasItems := false
						switch len(configured) {
						case 0:
							// 未启用任何提供商时仅显示配置入口
						case 1:
							prof := configured[0]
							models := a.modelsForProfile(prof.ID, prof.Models, prof.Model)
							isCur := cfg.ID == prof.ID
							if len(models) == 0 {
								hasItems = true
								m.Item(prof.Name + "（前往获取模型）").ID("provider:" + prof.ID).OnClick(func() {
									a.openAISettings()
								})
							}
							for _, modelName := range models {
								mv := modelName
								hasItems = true
								m.Item(prof.Name + " · " + mv).ID("model:" + prof.ID + ":" + mv).Radio(isCur && cfg.Model == mv).OnClick(func() {
									_ = a.switchAIProviderModel(prof.ID, mv)
								})
							}
						default:
							for _, prof := range configured {
								item := prof
								isCur := cfg.ID == item.ID
								models := a.modelsForProfile(item.ID, item.Models, item.Model)
								hasItems = true
								switch {
								case len(models) > 1:
									sub := m.Submenu(item.Name, func(sm *ui.Menu) {
										for _, modelName := range models {
											mv := modelName
											sm.Item(mv).ID("model:" + item.ID + ":" + mv).Radio(isCur && cfg.Model == mv).OnClick(func() {
												_ = a.switchAIProviderModel(item.ID, mv)
											})
										}
									}).ID("provider:" + item.ID)
									if isCur {
										sub.Trailing("当前")
									}
								case len(models) == 1:
									mv := models[0]
									m.Item(item.Name + " · " + mv).ID("provider:" + item.ID).Radio(isCur).OnClick(func() {
										_ = a.switchAIProviderModel(item.ID, mv)
									})
								default:
									m.Item(item.Name).ID("provider:" + item.ID).Radio(isCur).OnClick(func() {
										_ = a.switchAIProfile(item.ID)
									})
								}
							}
						}
						if hasItems {
							m.Separator()
						}
						m.Item("配置模型与密钥…").ID("openAISettings").OnClick(func() {
							a.openAISettings()
						})
					}, menuButtonOptions()).
					Style(style.Height(24), style.Padding(0, 8), style.MaxWidth(185), style.Shrink(1), style.MinWidth(0)).
					Tooltip(modelLabelFn)

				ui.Box().Style(style.Grow(1))

				design.Button(func() string { return p.mode.Get().label() }).
					Key("aiModeSwitchBtn").
					PopoverMenuButton(func(m *ui.Menu) {
						styleGlassMenu(m)
						curMode := p.mode.Peek()
						for _, md := range []aiPermissionMode{aiModeObserver, aiModeConfirm, aiModeAuto} {
							modeVal := md
							m.Item(modeVal.label() + " — " + modeVal.description()).Radio(curMode == modeVal).OnClick(func() {
								p.mode.Set(modeVal)
								if a.devicePath != "" {
									next := a.local
									next.AIMode = uint8(modeVal)
									_ = a.saveLocal(next)
								}
							})
						}
						if conv := p.convByID(p.convID); conv != nil && len(conv.SessionAllowedProgs) > 0 {
							m.Separator()
							m.Item("撤销本次会话全部已授权命令").ID("revokeSessionAuth").OnClick(func() {
								conv.SessionAllowedProgs = nil
								a.toast(ui.Toast{Title: "已撤销本次会话全部命令授权"})
							})
						}
					}, menuButtonOptions()).
					Style(style.Height(24), style.Padding(0, 8), style.NoShrink(true))

				ui.Show(p.loadingSig.Get, func() {
					design.Button("接管").Key("aiTakeoverBtn").Style(style.Height(26), style.Padding(0, 8)).OnClick(a.toggleAITakeover)
					stopBtn := design.Button("").Key("aiStopBtn").Label(locales.AiStop()).Style(style.Height(26), style.Padding(0, 10), style.Background(design.ColorDangerSoft), style.BorderWidth(1), style.BorderColor(design.ColorDanger.Alpha(0.45))).OnClick(a.stopAIRequest)
					stopBtn.Children(func() {
						ui.Text(locales.AiStop()).Style(style.FontSize(design.TextSmall), style.FontWeight(600), style.TextColor(design.ColorDanger), style.NoWrap(true))
					})
				}, func() {
					design.PrimaryButton(func() string {
						_ = p.streamRev.Get()
						_ = p.composerRev.Get()
						if len(p.turns) == 0 && p.contextError != "" && strings.TrimSpace(p.query.Get()) == "" {
							return locales.AiAnalyzeError()
						}
						return locales.AiSubmit()
					}).Key("aiSubmitBtn").Style(style.Height(26), style.Padding(0, 12)).OnClick(a.submitAIInput)
				})
			})
		})
	})
}

func formatIntComma(n int) string {
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		return s
	}
	var out []byte
	rem := len(s) % 3
	if rem > 0 {
		out = append(out, s[:rem]...)
	}
	for i := rem; i < len(s); i += 3 {
		if len(out) > 0 {
			out = append(out, ',')
		}
		out = append(out, s[i:i+3]...)
	}
	return string(out)
}
