package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"serval/core/ai"
	"serval/core/aimcp"
	"serval/core/hosts"
)

const aiMCPTokenSecretKey = "ai-mcp-token"

type aiMCPExternalTool struct {
	Server   aimcp.ServerConfig
	Spec     aimcp.ToolSpec
	FullName string // mcp__<serverID>__<toolName>
}

type aiMCPState struct {
	mu          sync.Mutex
	server      *aimcp.Server
	token       string
	extTools    []aiMCPExternalTool
	outputStore *ai.ToolOutputStore
	tabLocks    map[int]*sync.Mutex
	openedTabs  map[int]mcpOpenedTab
	lastErr     string
}

func generateRandomMCPToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("serval-mcp-%d", time.Now().UnixNano())
}

func (a *app) ensureAIMCPState() *aiMCPState {
	if a.aiMCP == nil {
		a.aiMCP = &aiMCPState{}
	}
	return a.aiMCP
}

func (a *app) aiMCPToken() string {
	st := a.ensureAIMCPState()
	st.mu.Lock()
	if st.token != "" {
		tok := st.token
		st.mu.Unlock()
		return tok
	}
	st.mu.Unlock()

	if a.device != nil && a.deviceAvailable() {
		if v, err := a.device.Get(aiMCPTokenSecretKey); err == nil && strings.TrimSpace(string(v)) != "" {
			st.mu.Lock()
			st.token = strings.TrimSpace(string(v))
			st.mu.Unlock()
			return st.token
		}
	}
	tok := generateRandomMCPToken()
	if a.device != nil && a.deviceAvailable() {
		_ = a.device.Set(aiMCPTokenSecretKey, []byte(tok))
	}
	st.mu.Lock()
	st.token = tok
	st.mu.Unlock()
	return tok
}

func (a *app) resetAIMCPToken() {
	tok := generateRandomMCPToken()
	if a.device != nil && a.deviceAvailable() {
		_ = a.device.Set(aiMCPTokenSecretKey, []byte(tok))
	}
	st := a.ensureAIMCPState()
	st.mu.Lock()
	st.token = tok
	st.mu.Unlock()
	a.stopAIMCPServer()
	a.syncAIMCPServer()
}

func (a *app) aiMCPServerAddr() string {
	if a.aiMCP == nil {
		return ""
	}
	a.aiMCP.mu.Lock()
	srv := a.aiMCP.server
	a.aiMCP.mu.Unlock()
	if srv == nil {
		return ""
	}
	return srv.Addr()
}

func (a *app) aiMCPClientConfigJSON() string {
	addr := a.aiMCPServerAddr()
	tok := a.aiMCPToken()
	cfg := map[string]any{
		"mcpServers": map[string]any{
			"serval": map[string]any{
				"url": "http://" + addr + "/mcp",
				"headers": map[string]string{
					"Authorization": "Bearer " + tok,
				},
			},
		},
	}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	return string(b)
}

func (a *app) aiMCPLastErr() string {
	st := a.ensureAIMCPState()
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.lastErr
}

func (a *app) setAIMCPLastErr(msg string) {
	st := a.ensureAIMCPState()
	st.mu.Lock()
	st.lastErr = msg
	st.mu.Unlock()
}

// mcpCustomToolSpecs 返回 MCP 专属工具（非内部 Agent 工具）的规格，按档位裁剪。
func mcpCustomToolSpecs(tier string) []aimcp.ToolSpec {
	var specs []aimcp.ToolSpec
	if mcpToolAllowed(tier, "hosts_list") {
		specs = append(specs, aimcp.ToolSpec{
			Name:        "hosts_list",
			Description: "列出保险库中保存的主机目录（名称、地址、端口、协议、用户、生产标记、AI 策略等元数据，不含密码、私钥与验证码秘密）。先用此工具获取 host_id，再用 sessions_open 打开会话。",
			InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
		})
	}
	if mcpToolAllowed(tier, "sessions_open") {
		specs = append(specs, aimcp.ToolSpec{
			Name:        "sessions_open",
			Description: "在 Serval 中为指定已保存主机打开一个新终端会话（需人工审批确认）。只接受 hosts_list 返回的 host_id，不接受任意地址或密码；需要补录凭据或确认主机指纹时返回 needs_user_action 而非挂起。",
			InputSchema: json.RawMessage(`{
				"type":"object",
				"properties":{
					"host_id":{"type":"string","description":"hosts_list 返回的主机 ID"},
					"activate":{"type":"boolean","description":"打开后是否切换到该标签，默认 true"},
					"cwd":{"type":"string","description":"可选初始目录，就绪后在终端执行 cd"},
					"reason":{"type":"string","description":"打开会话的原因（中文）"}
				},
				"required":["host_id"]
			}`),
		})
	}
	if mcpToolAllowed(tier, "sessions_close") {
		specs = append(specs, aimcp.ToolSpec{
			Name:        "sessions_close",
			Description: "关闭一个由 MCP sessions_open 打开的终端标签。只能关闭 MCP 自己打开的标签，用户手动打开的标签会被拒绝。",
			InputSchema: json.RawMessage(`{
				"type":"object",
				"properties":{
					"tab_id":{"type":"integer","description":"sessions_open 返回的 tab_id"},
					"reason":{"type":"string","description":"关闭原因（中文）"}
				},
				"required":["tab_id"]
			}`),
		})
	}
	return specs
}

func (a *app) syncAIMCPServer() {
	if !a.local.AIMCPServerOn || !a.vaultOpen() {
		a.stopAIMCPServer()
		return
	}
	// 每次同步都按当前端口/档位重启监听：避免改端口或改档位后旧监听残留、tools/list 不刷新。
	a.stopAIMCPServer()

	tok := a.aiMCPToken()
	tier := a.mcpCapabilityTier()
	var specs []aimcp.ToolSpec
	for _, td := range agentToolDefinitions() {
		if mcpToolAllowed(tier, td.Function.Name) {
			specs = append(specs, aimcp.ToolSpec{
				Name:        td.Function.Name,
				Description: td.Function.Description,
				InputSchema: td.Function.Parameters,
			})
		}
	}
	specs = append(specs, mcpCustomToolSpecs(tier)...)

	srv := aimcp.NewServer(tok, specs, a.handleBuiltinMCPToolCall)
	srv.Version = appVersion
	if _, err := srv.Start(a.local.AIMCPPort); err != nil {
		a.setAIMCPLastErr(err.Error())
		return
	}
	a.setAIMCPLastErr("")
	st := a.ensureAIMCPState()
	st.mu.Lock()
	st.server = srv
	st.mu.Unlock()
}

func (a *app) stopAIMCPServer() {
	if a.aiMCP == nil {
		return
	}
	a.aiMCP.mu.Lock()
	srv := a.aiMCP.server
	a.aiMCP.server = nil
	a.aiMCP.mu.Unlock()
	if srv != nil {
		_ = srv.Close()
	}
}

func (a *app) handleBuiltinMCPToolCall(ctx context.Context, name string, args json.RawMessage) (string, bool) {
	if !a.vaultOpen() {
		return "vault_locked: Serval 保险库已锁定，无法访问会话", true
	}
	// 档位存于本机设置（主线程写），须在主线程内读取，后台 goroutine 直读会与写侧竞态。
	var tier string
	if err := a.runMainSync(ctx, func() {
		tier = a.mcpCapabilityTier()
	}); err != nil {
		return "读取 MCP 能力档位失败：" + err.Error(), true
	}
	if !mcpToolAllowed(tier, name) {
		return fmt.Sprintf("%s: 工具 %q 未在当前能力档位 (%s) 开放", mcpErrCapabilityDenied, name, tier), true
	}
	switch name {
	case "hosts_list", "sessions_open", "sessions_close":
		a.pruneMCPOpenedTabs(ctx)
		return a.handleMCPCustomTool(ctx, name, args)
	}

	tabID, paneID, hasTabArg := mcpTabTargetArgs(args)
	var snap aiSessionSnapshot
	var mode aiPermissionMode
	var redact bool
	var hostID string
	var tabMissing bool
	if err := a.runMainSync(ctx, func() {
		mode = a.ai.mode.Peek()
		redact = !a.local.DisableAIRedact
		if hasTabArg {
			t := a.tabByID(tabID)
			if t == nil {
				tabMissing = true
				return
			}
			hostID = t.host.ID
			snap = a.buildMCPSnapshotForTab(t, paneID)
			return
		}
		snap = a.captureAISessionSnapshot()
		if cur := a.current(); cur != nil {
			hostID = cur.host.ID
		}
	}); err != nil {
		return "获取活动会话失败：" + err.Error(), true
	}
	if tabMissing {
		a.recordAIAudit(aiAuditEntry{Source: "mcp", Tool: name, Mode: mode.label(), ApprovedBy: "blocked", Summary: fmt.Sprintf("tab_id=%d", tabID), Outcome: "error"})
		return fmt.Sprintf("%s: 未找到 tab_id=%d 的终端标签（先用 sessions_list 查看）", mcpErrTabNotFound, tabID), true
	}
	if snap.hostAIPolicy == hosts.AIPolicyDisabled && name != "sessions_list" {
		a.recordAIAudit(aiAuditEntry{Source: "mcp", Host: snap.hostName, Mode: mode.label(), Tool: name, ApprovedBy: "blocked", Summary: "host AIPolicy=disabled", Outcome: "error", TabID: snap.tabID, HostID: hostID})
		return fmt.Sprintf("%s: 当前主机策略禁止 AI 访问（disabled）", mcpErrPolicyDisabled), true
	}

	// 外部 MCP 调用的非只读操作强制走 Confirm 审批门（绝不静默自动执行）
	mcpMode := mode
	if snap.liveMode > mcpMode {
		mcpMode = snap.liveMode
	}
	if mcpMode == aiModeAuto {
		mcpMode = aiModeConfirm
	}
	if snap.hostAIPolicy == hosts.AIPolicyReadOnly {
		mcpMode = aiModeObserver
	}

	// 按目标标签串行化：同一标签上的 MCP 调用不与彼此交错（与用户/AP 面板为不同通道，仍受其模式约束）。
	lockIDs := mcpLockIDsForTool(name, args, snap)
	unlock := a.lockMCPTabs(lockIDs)
	defer unlock()

	_, denyRe, customRedactRe := a.compiledAIRegexes()
	turnState := &aiTurnExecState{
		outputStore:  a.mcpSharedOutputStore(),
		redact:       redact,
		customRedact: customRedactRe,
		denyRegex:    denyRe,
	}
	defer turnState.close()

	call := ai.ToolCall{
		ID:   "mcp_" + name,
		Type: "function",
		Function: ai.ToolCallFunction{
			Name:      name,
			Arguments: strings.TrimSpace(string(args)),
		},
	}
	if call.Function.Arguments == "" {
		call.Function.Arguments = "{}"
	}

	out, isErr := a.executeAgentToolStream(ctx, "", 0, snap, mcpMode, turnState, nil, call, nil)
	if snap.tabID > 0 {
		a.mcpMarkTabUsed(snap.tabID)
	}
	outcome := "ok"
	if isErr {
		outcome = "error"
	}
	a.recordAIAudit(aiAuditEntry{
		Source:     "mcp",
		Host:       snap.hostName,
		TabID:      snap.tabID,
		HostID:     hostID,
		Mode:       mcpMode.label(),
		Tool:       name,
		ApprovedBy: "mcp-gate",
		Summary:    name + " " + call.Function.Arguments,
		Outcome:    outcome,
	})
	if hasTabArg && !isErr && name != "sessions_list" {
		out = fmt.Sprintf("[tab_id=%d host_name=%s]\n%s", tabID, snap.hostName, out)
	}
	return out, isErr
}

// mcpLockIDsForTool 返回本次调用需要串行化的标签集合。
func mcpLockIDsForTool(name string, args json.RawMessage, snap aiSessionSnapshot) []int {
	switch name {
	case "sessions_list", "tool_output_read":
		return nil
	case "session_read":
		if id, _, has := mcpTabTargetArgs(args); has {
			return []int{id}
		}
		return nil
	case "multi_host_exec":
		return mcpMultiTabIDs(args)
	default:
		if snap.hasTab && snap.tabID > 0 {
			return []int{snap.tabID}
		}
		if id, _, has := mcpTabTargetArgs(args); has {
			return []int{id}
		}
		return nil
	}
}

func (a *app) refreshExternalMCPTools() {
	servers := slices.Clone(a.settings.AIMCPServers)
	parentCtx := a.vaultCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	go func() {
		var collected []aiMCPExternalTool
		for _, srv := range servers {
			if !srv.Enabled {
				continue
			}
			ctx, cancel := context.WithTimeout(parentCtx, 10*time.Second)
			tools, err := aimcp.ListTools(ctx, srv)
			cancel()
			if err != nil {
				continue
			}
			for _, sp := range tools {
				full := "mcp__" + srv.ID + "__" + sp.Name
				collected = append(collected, aiMCPExternalTool{
					Server:   srv,
					Spec:     sp,
					FullName: full,
				})
			}
		}
		st := a.ensureAIMCPState()
		st.mu.Lock()
		st.extTools = collected
		st.mu.Unlock()
	}()
}

func (a *app) externalMCPToolDefinitions() []ai.ToolDefinition {
	if a.aiMCP == nil {
		return nil
	}
	a.aiMCP.mu.Lock()
	ext := slices.Clone(a.aiMCP.extTools)
	a.aiMCP.mu.Unlock()
	if len(ext) == 0 {
		return nil
	}
	defs := make([]ai.ToolDefinition, 0, len(ext))
	for _, t := range ext {
		schema := t.Spec.InputSchema
		if len(schema) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		defs = append(defs, ai.ToolDefinition{
			Type: "function",
			Function: ai.ToolFunction{
				Name:        t.FullName,
				Description: fmt.Sprintf("[外部 MCP:%s] %s", t.Server.Name, t.Spec.Description),
				Parameters:  schema,
			},
		})
	}
	return defs
}

func (a *app) findExternalMCPTool(fullName string) (aiMCPExternalTool, bool) {
	if a.aiMCP == nil {
		return aiMCPExternalTool{}, false
	}
	a.aiMCP.mu.Lock()
	defer a.aiMCP.mu.Unlock()
	for _, t := range a.aiMCP.extTools {
		if t.FullName == fullName {
			return t, true
		}
	}
	return aiMCPExternalTool{}, false
}
