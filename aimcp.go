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
	mu       sync.Mutex
	server   *aimcp.Server
	token    string
	extTools []aiMCPExternalTool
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

func (a *app) syncAIMCPServer() {
	if !a.local.AIMCPServerOn || !a.vaultOpen() {
		a.stopAIMCPServer()
		return
	}
	st := a.ensureAIMCPState()
	st.mu.Lock()
	running := st.server != nil
	st.mu.Unlock()
	if running {
		return
	}

	tok := a.aiMCPToken()
	var specs []aimcp.ToolSpec
	allowed := map[string]bool{
		"sessions_list": true,
		"terminal_read": true,
		"ssh_exec":      true,
		"sftp_list":     true,
		"sftp_read":     true,
		"sftp_write":    true,
		"sftp_edit":     true,
	}
	for _, td := range agentToolDefinitions() {
		if allowed[td.Function.Name] {
			specs = append(specs, aimcp.ToolSpec{
				Name:        td.Function.Name,
				Description: td.Function.Description,
				InputSchema: td.Function.Parameters,
			})
		}
	}

	srv := aimcp.NewServer(tok, specs, a.handleBuiltinMCPToolCall)
	if _, err := srv.Start(a.local.AIMCPPort); err != nil {
		return
	}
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
		return "Serval 保险库已锁定，无法访问会话", true
	}
	var snap aiSessionSnapshot
	var mode aiPermissionMode
	var redact bool
	if err := a.runMainSync(ctx, func() {
		snap = a.captureAISessionSnapshot()
		mode = a.ai.mode.Peek()
		redact = !a.local.DisableAIRedact
	}); err != nil {
		return "获取活动会话失败：" + err.Error(), true
	}
	if snap.hostAIPolicy == hosts.AIPolicyDisabled && name != "sessions_list" {
		return "当前主机策略禁止 AI 访问（disabled）", true
	}

	// 外部 MCP 调用的非只读操作强制走 Confirm 审批门（绝不静默自动执行）
	mcpMode := mode
	if mcpMode == aiModeAuto {
		mcpMode = aiModeConfirm
	}
	if snap.hostAIPolicy == hosts.AIPolicyReadOnly {
		mcpMode = aiModeObserver
	}

	_, denyRe, customRedactRe := a.compiledAIRegexes()
	turnState := &aiTurnExecState{
		outputStore:  ai.NewToolOutputStore(),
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
	outcome := "ok"
	if isErr {
		outcome = "error"
	}
	a.recordAIAudit(aiAuditEntry{
		Source:     "mcp",
		Host:       snap.hostName,
		Mode:       mcpMode.label(),
		Tool:       name,
		ApprovedBy: "mcp-gate",
		Summary:    name + " " + call.Function.Arguments,
		Outcome:    outcome,
	})
	return out, isErr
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
