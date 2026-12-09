package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"serval/core/ai"
	"serval/core/hosts"
)

// 本文件实现内置 MCP Server 的能力分级（Capability Tier）、
// 按 tab_id 寻址、保险库主机目录枚举与受控建连（sessions_open/close）。
// 所有对外文本错误以稳定的小写 code 前缀开头（如 tab_not_found:），
// 方便外部 AI 客户端据此决定下一步，而不是靠自然语言猜测。

// MCP 能力档位（设置 -> AI -> MCP 集成 中可切换），自低到高：
// readonly 只读工具；standard 只读 + 执行/写入类（均走审批）；
// full 再加建连与批量/转发创建。空字符串（旧配置）按 standard 处理以保持兼容。
const (
	mcpTierReadOnly = "readonly"
	mcpTierStandard = "standard"
	mcpTierFull     = "full"
)

// MCP 错误语义前缀（错误文本以此前缀开头）。
const (
	mcpErrCapabilityDenied = "capability_denied"
	mcpErrTabNotFound      = "tab_not_found"
	mcpErrHostNotFound     = "host_not_found"
	mcpErrPolicyDisabled   = "policy_disabled"
	mcpErrNeedsUserAction  = "needs_user_action"
	mcpErrApprovalDenied   = "approval_denied"
	mcpErrNotMCPOwned      = "not_mcp_owned"
	mcpErrSessionLimit     = "session_limit"
	mcpErrConnectionFailed = "connection_failed"
)

// mcpReadOnlyTools 是只读档位包含的内部 Agent 工具。
var mcpReadOnlyTools = map[string]bool{
	"sessions_list":    true,
	"session_read":     true,
	"host_info":        true,
	"terminal_read":    true,
	"sftp_list":        true,
	"sftp_read":        true,
	"sftp_grep":        true,
	"sftp_find":        true,
	"tool_output_read": true,
	"forward_list":     true,
}

// mcpStandardExtraTools 在只读基础上增加执行与写入类工具（均受各自审批/策略约束）。
var mcpStandardExtraTools = map[string]bool{
	"ssh_exec":   true,
	"exec_start": true,
	"exec_poll":  true,
	"exec_stop":  true,
	"sftp_write": true,
	"sftp_edit":  true,
	"hosts_list": true,
}

// mcpFullExtraTools 在标准基础上增加建连、批量执行与转发创建。
var mcpFullExtraTools = map[string]bool{
	"multi_host_exec": true,
	"forward_create":  true,
	"sessions_open":   true,
	"sessions_close":  true,
}

const (
	// maxMCPOpenedSessions 限制由 MCP 打开且尚未关闭/过期的会话数量，防止外部客户端无限开标签。
	maxMCPOpenedSessions = 5
	// mcpOpenedIdleTTL 是 MCP 打开会话的空闲自动回收时间；每次在该标签上的 MCP 调用都会刷新活跃时间。
	mcpOpenedIdleTTL = 30 * time.Minute
	// mcpOpenWaitTimeout 是 sessions_open 等待新标签就绪的最长时间，超时返回 needs_user_action 而非挂起。
	mcpOpenWaitTimeout = 20 * time.Second
)

func normalizeMCPCapabilityTier(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case mcpTierReadOnly:
		return mcpTierReadOnly
	case mcpTierFull:
		return mcpTierFull
	default:
		return mcpTierStandard
	}
}

func (a *app) mcpCapabilityTier() string {
	return normalizeMCPCapabilityTier(a.local.AIMCPCapability)
}

// mcpToolAllowed 判断指定档位是否放行工具；未登记的工具一律拒绝（默认关闭）。
func mcpToolAllowed(tier, tool string) bool {
	if mcpReadOnlyTools[tool] {
		return true
	}
	tier = normalizeMCPCapabilityTier(tier)
	if tier == mcpTierReadOnly {
		return false
	}
	if mcpStandardExtraTools[tool] {
		return true
	}
	if tier == mcpTierFull && mcpFullExtraTools[tool] {
		return true
	}
	return false
}

func (a *app) mcpToolAllowed(tool string) bool {
	return mcpToolAllowed(a.mcpCapabilityTier(), tool)
}

func mcpTabTargetArgs(raw json.RawMessage) (tabID, paneID int, hasTab bool) {
	var p struct {
		TabID  *int `json:"tab_id"`
		PaneID *int `json:"pane_id"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &p) != nil {
		return 0, 0, false
	}
	if p.PaneID != nil {
		paneID = *p.PaneID
	}
	if p.TabID != nil && *p.TabID > 0 {
		return *p.TabID, paneID, true
	}
	return 0, paneID, false
}

func mcpMultiTabIDs(raw json.RawMessage) []int {
	var p struct {
		TabIDs []int `json:"tab_ids"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &p) != nil {
		return nil
	}
	return p.TabIDs
}

// buildMCPSnapshotForTab 在主线程内为指定标签（可指定窗格）构造 Agent 快照，
// 与 captureAISessionSnapshot 的口径一致，只是目标不再是活动标签。
// paneID<=0 时使用标签当前焦点窗格；窗格已关闭时 snapshotFromTabPane 会标记 paneClosed。
func (a *app) buildMCPSnapshotForTab(t *tab, paneID int) aiSessionSnapshot {
	snap := snapshotFromTabPane(t, paneID)
	snap.pinnedClient = snap.client
	snap.activeForwards = a.activeForwardsForTab(t.id)
	if a.vault != nil && a.vault.Path() != "" {
		snap.servalConfigDir = filepath.Dir(a.vault.Path())
	}
	snap.globalAIRules = strings.TrimSpace(a.settings.AIRules)
	snap.minimalTopology = a.local.AIMinimalContext || snap.production
	if sess := a.aiSessionForTab(t.id); sess != nil {
		sess.init()
		snap.liveMode = sess.mode.Peek()
		snap.takeover = sess.takeover.Peek()
		if conv := sess.convByID(sess.convID); conv != nil && len(conv.SessionAllowedProgs) > 0 {
			snap.liveSessionAllowed = cloneIntBoolMap(conv.SessionAllowedProgs)
		}
	}
	if snap.hostAIPolicy == hosts.AIPolicyReadOnly {
		snap.liveMode = aiModeObserver
	}
	if t.monitorOpen.Peek() {
		snap.monitorStats = t.stats
	}
	return snap
}

func cloneIntBoolMap(m map[string]bool) map[string]bool {
	if m == nil {
		return nil
	}
	out := make(map[string]bool, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// snapshotForTabID 在主线程按 tab_id 构造快照；标签不存在时 found=false。
func (a *app) snapshotForTabID(ctx context.Context, tabID, paneID int) (aiSessionSnapshot, string, bool, error) {
	var snap aiSessionSnapshot
	var hostID string
	var found bool
	err := a.runMainSync(ctx, func() {
		t := a.tabByID(tabID)
		if t == nil {
			return
		}
		found = true
		hostID = t.host.ID
		snap = a.buildMCPSnapshotForTab(t, paneID)
	})
	return snap, hostID, found, err
}

// lockMCPTabs 按 tab_id 升序获取串行锁，保证同一标签上的 MCP 调用不交错；
// 返回的函数须在调用结束后执行以释放（逆序释放）。
func (a *app) lockMCPTabs(ids []int) func() {
	uniq := map[int]bool{}
	var sorted []int
	for _, id := range ids {
		if id > 0 && !uniq[id] {
			uniq[id] = true
			sorted = append(sorted, id)
		}
	}
	slices.Sort(sorted)
	if len(sorted) == 0 {
		return func() {}
	}
	st := a.ensureAIMCPState()
	st.mu.Lock()
	if st.tabLocks == nil {
		st.tabLocks = map[int]*sync.Mutex{}
	}
	locks := make([]*sync.Mutex, 0, len(sorted))
	for _, id := range sorted {
		lk := st.tabLocks[id]
		if lk == nil {
			lk = &sync.Mutex{}
			st.tabLocks[id] = lk
		}
		locks = append(locks, lk)
	}
	st.mu.Unlock()
	for _, lk := range locks {
		lk.Lock()
	}
	return func() {
		for i := len(locks) - 1; i >= 0; i-- {
			locks[i].Unlock()
		}
	}
}

// mcpHostListItem 是 hosts_list 对外投影：只含目录元数据，绝不含密码、TOTP、KeyID 等秘密引用。
type mcpHostListItem struct {
	HostID     string   `json:"host_id"`
	Name       string   `json:"name"`
	Address    string   `json:"address"`
	Port       int      `json:"port"`
	Protocol   string   `json:"protocol"`
	User       string   `json:"user,omitempty"`
	Group      string   `json:"group,omitempty"`
	Production bool     `json:"production,omitempty"`
	AIPolicy   string   `json:"ai_policy,omitempty"`
	Distro     string   `json:"distro,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	HasKey     bool     `json:"has_key,omitempty"`
}

func projectMCPHost(h hosts.Host) mcpHostListItem {
	port := h.Port
	if port <= 0 {
		switch h.EffectiveProtocol() {
		case hosts.ProtocolTelnet:
			port = 23
		default:
			port = 22
		}
	}
	item := mcpHostListItem{
		HostID:     h.ID,
		Name:       h.Name,
		Address:    h.Address,
		Port:       port,
		Protocol:   h.EffectiveProtocol(),
		User:       h.User,
		Group:      h.Group,
		Production: h.Production,
		AIPolicy:   h.AIPolicy,
		Distro:     h.Distro,
		HasKey:     strings.TrimSpace(h.KeyID) != "",
	}
	if len(h.Tags) > 0 {
		item.Tags = slices.Clone(h.Tags)
	}
	return item
}

// handleMCPCustomTool 处理非内部 Agent 的三类 MCP 工具：hosts_list / sessions_open / sessions_close。
func (a *app) handleMCPCustomTool(ctx context.Context, name string, args json.RawMessage) (string, bool) {
	switch name {
	case "hosts_list":
		return a.mcpHostsListJSON(ctx, args)
	case "sessions_open":
		return a.mcpSessionsOpen(ctx, args)
	case "sessions_close":
		return a.mcpSessionsClose(ctx, args)
	default:
		return fmt.Sprintf("%s: 未知工具 %q", mcpErrCapabilityDenied, name), true
	}
}

func (a *app) mcpHostsListJSON(ctx context.Context, args json.RawMessage) (string, bool) {
	var items []mcpHostListItem
	if err := a.runMainSync(ctx, func() {
		items = make([]mcpHostListItem, 0, len(a.hosts))
		for _, h := range a.hosts {
			items = append(items, projectMCPHost(h))
		}
	}); err != nil {
		return "读取主机目录失败：" + err.Error(), true
	}
	b, _ := json.MarshalIndent(items, "", "  ")
	a.recordAIAudit(aiAuditEntry{Source: "mcp", Tool: "hosts_list", ApprovedBy: "mcp-gate", Summary: fmt.Sprintf("%d hosts", len(items)), Outcome: "ok"})
	return string(b), false
}

type mcpSessionsOpenParams struct {
	HostID   string `json:"host_id"`
	Activate *bool  `json:"activate"`
	CWD      string `json:"cwd"`
	Reason   string `json:"reason"`
}

// mcpOpenedTab 记录由 MCP 打开的标签归属与活跃时间，供关闭授权、数量上限和空闲回收使用。
type mcpOpenedTab struct {
	hostID   string
	openedAt time.Time
	lastUsed time.Time
}

func (a *app) mcpPruneOpenedTabsLocked(now time.Time) []int {
	st := a.ensureAIMCPState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.openedTabs) == 0 {
		return nil
	}
	var expired []int
	for tabID, rec := range st.openedTabs {
		if now.Sub(rec.lastUsed) > mcpOpenedIdleTTL {
			expired = append(expired, tabID)
			delete(st.openedTabs, tabID)
		}
	}
	slices.Sort(expired)
	return expired
}

// pruneMCPOpenedTabs 回收空闲超时或已被用户手动关闭的 MCP 标签记录（在主线程执行实际关闭）。
func (a *app) pruneMCPOpenedTabs(ctx context.Context) {
	expired := a.mcpPruneOpenedTabsLocked(time.Now())
	if len(expired) == 0 {
		return
	}
	_ = a.runMainSync(ctx, func() {
		for _, id := range expired {
			if t := a.tabByID(id); t != nil {
				a.closeTab(t)
			}
		}
	})
}

func (a *app) mcpMarkTabUsed(tabID int) {
	if tabID <= 0 {
		return
	}
	st := a.ensureAIMCPState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if rec, ok := st.openedTabs[tabID]; ok {
		rec.lastUsed = time.Now()
		st.openedTabs[tabID] = rec
	}
}

func (a *app) mcpSessionsOpen(ctx context.Context, args json.RawMessage) (string, bool) {
	var p mcpSessionsOpenParams
	if err := json.Unmarshal(args, &p); err != nil || strings.TrimSpace(p.HostID) == "" {
		return fmt.Sprintf("%s: host_id 不能为空（先用 hosts_list 获取）", mcpErrHostNotFound), true
	}
	a.pruneMCPOpenedTabs(ctx)

	// 目标主机必须在保险库目录中；disabled 策略直接拒绝，不发起连接。
	var host hosts.Host
	var found bool
	if err := a.runMainSync(ctx, func() {
		host, found = a.hostByID(strings.TrimSpace(p.HostID))
	}); err != nil {
		return "读取主机目录失败：" + err.Error(), true
	}
	if !found {
		return fmt.Sprintf("%s: 未找到 host_id=%q 的保存主机", mcpErrHostNotFound, p.HostID), true
	}
	if host.AIPolicy == hosts.AIPolicyDisabled {
		a.recordAIAudit(aiAuditEntry{Source: "mcp", Host: host.Name, Tool: "sessions_open", ApprovedBy: "blocked", Summary: "host AIPolicy=disabled", Outcome: "error", HostID: host.ID})
		return fmt.Sprintf("%s: 主机 %s 已配置「禁止 AI 访问」策略，拒绝打开会话", mcpErrPolicyDisabled, host.Name), true
	}

	// 数量上限：只统计仍存在且由 MCP 打开的标签。
	var mcpOpenCount int
	var beforeIDs map[int]bool
	if err := a.runMainSync(ctx, func() {
		st := a.ensureAIMCPState()
		st.mu.Lock()
		for tabID := range st.openedTabs {
			if a.tabByID(tabID) != nil {
				mcpOpenCount++
			} else {
				delete(st.openedTabs, tabID)
			}
		}
		st.mu.Unlock()
	}); err != nil {
		return "打开会话失败：" + err.Error(), true
	}
	if mcpOpenCount >= maxMCPOpenedSessions {
		return fmt.Sprintf("%s: MCP 打开的会话已达上限 %d，请先关闭部分会话", mcpErrSessionLimit, maxMCPOpenedSessions), true
	}

	// 人工审批：复用 Agent 审批链路（弹窗归属当前活动标签的 AI 会话，生产主机标危险）。
	targetDesc := fmt.Sprintf("%s (%s@%s:%d)", host.Name, host.User, host.Address, host.Port)
	reason := strings.TrimSpace(p.Reason)
	if reason == "" {
		reason = "外部 MCP 客户端请求打开会话"
	}
	dec, err := a.requestAgentApproval(ctx, 0, "", 0, &aiToolRecord{Name: "sessions_open", Summary: targetDesc, Args: string(args)}, approvalExec,
		"打开会话："+targetDesc, reason, host.Name, "", "", "", host.Production, host.Production, "通过 MCP 打开新 SSH 会话")
	if err != nil {
		a.recordAIAudit(aiAuditEntry{Source: "mcp", Host: host.Name, Tool: "sessions_open", ApprovedBy: "denied", Summary: reason, Outcome: "error", HostID: host.ID})
		return fmt.Sprintf("%s: 审批未完成：%v", mcpErrApprovalDenied, err), true
	}
	if !dec.approved {
		a.recordAIAudit(aiAuditEntry{Source: "mcp", Host: host.Name, Tool: "sessions_open", ApprovedBy: "denied", Summary: reason, Outcome: "error", HostID: host.ID})
		return fmt.Sprintf("%s: 用户拒绝打开会话", mcpErrApprovalDenied), true
	}

	// 复用 GUI 的连接入口：a.connect 内部走已保存凭据；需要交互补凭据时由 GUI 提示，
	// 这里只等待新标签出现，超时按 needs_user_action 返回而不挂起。
	// beforeIDs 在发起连接的同一主线程回调里采集，避免审批等待期间用户手动开同主机标签被误认成新标签。
	if err := a.runMainSync(ctx, func() {
		beforeIDs = map[int]bool{}
		for _, t := range a.tabs {
			if t != nil {
				beforeIDs[t.id] = true
			}
		}
		a.connect(host, nil)
	}); err != nil {
		return fmt.Sprintf("%s: 发起连接失败：%v", mcpErrConnectionFailed, err), true
	}

	newTabID := 0
	deadline := time.Now().Add(mcpOpenWaitTimeout)
	for time.Now().Before(deadline) {
		var connecting bool
		var notice string
		_ = a.runMainSync(ctx, func() {
			for _, t := range a.tabs {
				if t != nil && t.host.ID == host.ID && !beforeIDs[t.id] {
					newTabID = t.id
					break
				}
			}
			for key, ch := range a.connectingHost {
				_ = key
				if ch.ID == host.ID {
					connecting = true
					break
				}
			}
			if a.notice != nil {
				notice = a.notice.Peek()
			}
		})
		if newTabID > 0 {
			break
		}
		if !connecting {
			a.recordAIAudit(aiAuditEntry{Source: "mcp", Host: host.Name, Tool: "sessions_open", ApprovedBy: "user", Summary: reason, Outcome: "error", HostID: host.ID})
			if notice != "" {
				return fmt.Sprintf("%s: 连接未建立：%s（可能需要补录密码/密钥或确认主机指纹，请在 Serval 界面完成）", mcpErrNeedsUserAction, notice), true
			}
			return fmt.Sprintf("%s: 连接未建立（可能需要补录密码/密钥或确认主机指纹，请在 Serval 界面完成）", mcpErrNeedsUserAction), true
		}
		select {
		case <-ctx.Done():
			return fmt.Sprintf("%s: 等待连接时请求已取消", mcpErrNeedsUserAction), true
		case <-time.After(250 * time.Millisecond):
		}
	}

	if newTabID == 0 {
		// 等待超时仍在连接中（多半是 GUI 侧等着用户补凭据/确认指纹）：按 needs_user_action 返回，
		// 不能把 tab_id=0 登记成已打开会话再走成功路径。
		a.recordAIAudit(aiAuditEntry{Source: "mcp", Host: host.Name, Tool: "sessions_open", ApprovedBy: "user", Summary: reason, Outcome: "error", HostID: host.ID})
		return fmt.Sprintf("%s: 连接仍在进行中、尚未建立标签（可能需要补录密码/密钥或确认主机指纹，请在 Serval 界面完成后用 sessions_list 查看）", mcpErrNeedsUserAction), true
	}

	activate := true
	if p.Activate != nil {
		activate = *p.Activate
	}
	connected := false
	cwdApplied := false
	if err := a.runMainSync(ctx, func() {
		t := a.tabByID(newTabID)
		if t == nil {
			return
		}
		if activate {
			for i, tt := range a.tabs {
				if tt == t {
					a.active = i
					break
				}
			}
		}
		snap := snapshotFromTab(t)
		connected = snap.connected
		if strings.TrimSpace(p.CWD) != "" && snap.connected && t.focus != nil && t.focus.term != nil && !t.focus.ended {
			t.focus.term.Send([]byte("cd -- " + shellQuoteArg(p.CWD) + "\n"))
			cwdApplied = true
		}
	}); err != nil {
		return "打开会话后读取状态失败：" + err.Error(), true
	}

	st := a.ensureAIMCPState()
	st.mu.Lock()
	if st.openedTabs == nil {
		st.openedTabs = map[int]mcpOpenedTab{}
	}
	now := time.Now()
	st.openedTabs[newTabID] = mcpOpenedTab{hostID: host.ID, openedAt: now, lastUsed: now}
	st.mu.Unlock()

	a.recordAIAudit(aiAuditEntry{Source: "mcp", Host: host.Name, Tool: "sessions_open", ApprovedBy: "user", Summary: reason, Outcome: "ok", TabID: newTabID, HostID: host.ID})
	out := map[string]any{
		"tab_id":      newTabID,
		"host_name":   host.Name,
		"host_id":     host.ID,
		"connected":   connected,
		"activated":   activate,
		"cwd_applied": cwdApplied,
	}
	if !connected {
		out["needs_user_action"] = true
		out["message"] = "会话已打开但尚未连接完成，可能需要补录密码/密钥或确认主机指纹，请在 Serval 界面完成登录"
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	return string(b), false
}

func shellQuoteArg(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func (a *app) mcpSessionsClose(ctx context.Context, args json.RawMessage) (string, bool) {
	var p struct {
		TabID  int    `json:"tab_id"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(args, &p); err != nil || p.TabID <= 0 {
		return fmt.Sprintf("%s: tab_id 不能为空", mcpErrTabNotFound), true
	}
	st := a.ensureAIMCPState()
	st.mu.Lock()
	rec, owned := st.openedTabs[p.TabID]
	st.mu.Unlock()
	if !owned {
		return fmt.Sprintf("%s: tab_id=%d 不是由 MCP 打开的会话，拒绝关闭（只允许关闭 MCP 自己打开的标签）", mcpErrNotMCPOwned, p.TabID), true
	}
	var stillThere bool
	if err := a.runMainSync(ctx, func() {
		if t := a.tabByID(p.TabID); t != nil {
			a.closeTab(t)
		}
		stillThere = a.tabByID(p.TabID) != nil
	}); err != nil {
		return "关闭会话失败：" + err.Error(), true
	}
	if stillThere {
		return fmt.Sprintf("%s: 标签 %d 尚未关闭（可能存在未保存修改，请在界面确认）", mcpErrNeedsUserAction, p.TabID), true
	}
	st.mu.Lock()
	delete(st.openedTabs, p.TabID)
	st.mu.Unlock()
	hostName := ""
	if h, ok := func() (hosts.Host, bool) {
		var hh hosts.Host
		var ok bool
		_ = a.runMainSync(ctx, func() { hh, ok = a.hostByID(rec.hostID) })
		return hh, ok
	}(); ok {
		hostName = h.Name
	}
	a.recordAIAudit(aiAuditEntry{Source: "mcp", Host: hostName, Tool: "sessions_close", ApprovedBy: "user", Summary: strings.TrimSpace(p.Reason), Outcome: "ok", TabID: p.TabID, HostID: rec.hostID})
	b, _ := json.MarshalIndent(map[string]any{"tab_id": p.TabID, "host_name": hostName, "closed": true}, "", "  ")
	return string(b), false
}

// mcpSharedOutputStore 返回 MCP 跨调用共享的工具输出缓存（默认按 turn 新建会导致 tool_output_read 跨调用失效）。
func (a *app) mcpSharedOutputStore() *ai.ToolOutputStore {
	st := a.ensureAIMCPState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.outputStore == nil {
		st.outputStore = ai.NewToolOutputStore()
	}
	return st.outputStore
}
