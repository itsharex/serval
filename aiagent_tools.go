package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"serval/core/ai"
	"serval/core/hosts"
	"serval/core/sshconn"
	"serval/core/vault"
)

func isLoopbackAIBaseURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (a *app) activeAIIsLocalModel() bool {
	prof := a.activeAIConfig()
	return isLoopbackAIBaseURL(prof.BaseURL)
}

func detectInteractivePrompt(s string) bool {
	if s == "" {
		return false
	}
	lines := strings.Split(strings.TrimRight(s, "\r\n"), "\n")
	start := len(lines) - 4
	if start < 0 {
		start = 0
	}
	tail := strings.ToLower(strings.Join(lines[start:], "\n"))
	for _, marker := range []string{
		"password:",
		"passcode:",
		"enter passphrase",
		"[y/n]",
		"(y/n)",
		"yes/no",
		"are you sure you want to continue connecting",
		"[sudo] password",
	} {
		if strings.Contains(tail, marker) {
			return true
		}
	}
	return false
}

func (a *app) execAgentSFTPGrep(ctx context.Context, convID string, seq uint64, snap aiSessionSnapshot, turnState *aiTurnExecState, toolRec *aiToolRecord, rawPath, pattern string, maxRes int) (string, bool) {
	afs, err := openAgentFS(snap, turnState)
	if err != nil {
		return err.Error(), true
	}
	root := afs.ResolvePath(rawPath, snap.liveDir)
	if isBlockedLocalServalPath(snap, root) {
		return "出于安全策略，禁止 AI 访问 Serval 配置与加密保险库目录。", true
	}
	if ai.IsSensitiveReadPath(root) {
		dec, aErr := a.requestAgentApproval(ctx, snap.tabID, convID, seq, toolRec, approvalExec, "sftp_grep "+root, "检索敏感路径文件内容", snap.hostName, "", root, "", true, snap.production, "命中敏感路径读保护")
		if aErr != nil || !dec.approved {
			return "用户拒绝检索该敏感路径。", true
		}
	}
	rx, rxErr := regexp.Compile("(?i)" + pattern)
	if rxErr != nil {
		rx = regexp.MustCompile(regexp.QuoteMeta(pattern))
	}

	var matches []string
	var filesScanned int
	const maxFiles = 200
	const maxFileBytes = 512 << 10

	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if len(matches) >= maxRes || filesScanned >= maxFiles || depth > 5 || ctx.Err() != nil {
			return
		}
		if isBlockedLocalServalPath(snap, dir) || ai.IsSensitiveReadPath(dir) {
			return
		}
		entries, rErr := afs.List(dir)
		if rErr != nil {
			// 可能是单个文件
			if depth == 0 {
				data, _, _, fErr := afs.ReadHead(ctx, dir, maxFileBytes)
				if fErr == nil && !strings.ContainsRune(string(data), '\x00') {
					filesScanned++
					for i, line := range strings.Split(string(data), "\n") {
						if rx.MatchString(line) {
							matches = append(matches, fmt.Sprintf("%s:%d:%s", dir, i+1, strings.TrimRight(line, "\r")))
							if len(matches) >= maxRes {
								return
							}
						}
					}
				}
			}
			return
		}
		for _, ent := range entries {
			if len(matches) >= maxRes || filesScanned >= maxFiles || ctx.Err() != nil {
				return
			}
			name := ent.Name
			if name == "." || name == ".." || name == ".git" || name == "node_modules" {
				continue
			}
			var child string
			if snap.isLocal {
				child = filepath.Join(dir, name)
			} else {
				child = path.Join(dir, name)
			}
			if isBlockedLocalServalPath(snap, child) || ai.IsSensitiveReadPath(child) {
				continue
			}
			if ent.IsDir {
				walk(child, depth+1)
				continue
			}
			if ent.Size > maxFileBytes {
				continue
			}
			data, _, _, fErr := afs.ReadHead(ctx, child, maxFileBytes)
			if fErr != nil || strings.ContainsRune(string(data), '\x00') {
				continue
			}
			filesScanned++
			for i, line := range strings.Split(string(data), "\n") {
				if rx.MatchString(line) {
					matches = append(matches, fmt.Sprintf("%s:%d:%s", child, i+1, strings.TrimRight(line, "\r")))
					if len(matches) >= maxRes {
						return
					}
				}
			}
		}
	}
	walk(root, 0)
	if len(matches) == 0 {
		return fmt.Sprintf("在 %s 中未找到匹配 %q 的内容（已扫描 %d 个文件）。", root, pattern, filesScanned), false
	}
	out, _ := ai.StripANSIAndBidi(strings.Join(matches, "\n"))
	redacted, _ := turnState.maybeRedactCount(out)
	return ai.WrapUntrustedOutput("sftp_grep", redacted), false
}

func (a *app) execAgentSFTPFind(ctx context.Context, snap aiSessionSnapshot, turnState *aiTurnExecState, rawPath, pattern string, maxRes int) (string, bool) {
	afs, err := openAgentFS(snap, turnState)
	if err != nil {
		return err.Error(), true
	}
	root := afs.ResolvePath(rawPath, snap.liveDir)
	if isBlockedLocalServalPath(snap, root) {
		return "出于安全策略，禁止 AI 访问 Serval 配置与加密保险库目录。", true
	}
	var found []string
	var visited int
	const maxVisited = 600

	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if len(found) >= maxRes || visited >= maxVisited || depth > 6 || ctx.Err() != nil {
			return
		}
		if isBlockedLocalServalPath(snap, dir) {
			return
		}
		entries, rErr := afs.List(dir)
		if rErr != nil {
			return
		}
		for _, ent := range entries {
			if len(found) >= maxRes || visited >= maxVisited || ctx.Err() != nil {
				return
			}
			visited++
			name := ent.Name
			if name == "." || name == ".." || name == ".git" || name == "node_modules" {
				continue
			}
			var child string
			if snap.isLocal {
				child = filepath.Join(dir, name)
			} else {
				child = path.Join(dir, name)
			}
			if isBlockedLocalServalPath(snap, child) {
				continue
			}
			matched, _ := path.Match(pattern, name)
			if !matched && strings.Contains(strings.ToLower(name), strings.ToLower(strings.Trim(pattern, "*"))) {
				matched = !strings.ContainsAny(pattern, "*?[")
			}
			if matched {
				suffix := ""
				if ent.IsDir {
					suffix = "/"
				}
				found = append(found, child+suffix)
			}
			if ent.IsDir {
				walk(child, depth+1)
			}
		}
	}
	walk(root, 0)
	if len(found) == 0 {
		return fmt.Sprintf("在 %s 中未找到匹配 %q 的文件。", root, pattern), false
	}
	return ai.WrapUntrustedOutput("sftp_find", strings.Join(found, "\n")), false
}

func (a *app) execAgentForwardList(ctx context.Context, snap aiSessionSnapshot) (string, bool) {
	type fwdItem struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Kind       string `json:"kind"`
		ListenHost string `json:"listen_host"`
		ListenPort int    `json:"listen_port"`
		TargetHost string `json:"target_host,omitempty"`
		TargetPort int    `json:"target_port,omitempty"`
		Status     string `json:"status"`
	}
	var items []fwdItem
	if err := a.runMainSync(ctx, func() {
		for _, f := range a.forwards {
			items = append(items, fwdItem{
				ID:         f.ID,
				Name:       f.Name,
				Kind:       f.Kind,
				ListenHost: f.BindHost,
				ListenPort: f.BindPort,
				TargetHost: f.TargetHost,
				TargetPort: f.TargetPort,
				Status:     a.forwardStatus(f),
			})
		}
	}); err != nil {
		return "读取端口转发列表失败：" + err.Error(), true
	}
	if len(items) == 0 {
		return "当前没有配置任何端口转发规则。", false
	}
	b, _ := json.MarshalIndent(items, "", "  ")
	return string(b), false
}

func (a *app) execAgentForwardCreate(ctx context.Context, convID string, seq uint64, snap aiSessionSnapshot, mode aiPermissionMode, toolRec *aiToolRecord, rawArgs string) (string, bool) {
	if snap.takeover {
		return "用户已人工接管终端，Agent 已暂停创建端口转发。", true
	}
	if mode == aiModeObserver {
		return "当前权限模式为「只读观察」，已阻止创建端口转发。", true
	}
	if !snap.hasTab || snap.isLocal || !snap.connected {
		return "创建端口转发需要先连接到一台远程 SSH 主机。", true
	}
	var params struct {
		Kind       string `json:"kind"`
		ListenHost string `json:"listen_host"`
		ListenPort int    `json:"listen_port"`
		TargetHost string `json:"target_host"`
		TargetPort int    `json:"target_port"`
		Name       string `json:"name"`
		Reason     string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(rawArgs), &params); err != nil {
		return "参数解析失败：" + err.Error(), true
	}
	kind := strings.ToLower(strings.TrimSpace(params.Kind))
	switch kind {
	case hosts.ForwardLocal, hosts.ForwardRemote, hosts.ForwardDynamic:
	default:
		return "kind 必须为 local、remote 或 dynamic", true
	}
	if params.ListenPort <= 0 || params.ListenPort > 65535 {
		return "listen_port 必须在 1~65535 之间", true
	}
	if kind != hosts.ForwardDynamic && (params.TargetPort <= 0 || params.TargetPort > 65535) {
		return "local/remote 转发必须指定有效的 target_port", true
	}
	bindHost := strings.TrimSpace(params.ListenHost)
	if bindHost == "" {
		bindHost = "127.0.0.1"
	}
	targetHost := strings.TrimSpace(params.TargetHost)
	if kind != hosts.ForwardDynamic && targetHost == "" {
		targetHost = "127.0.0.1"
	}
	summaryCmd := fmt.Sprintf("%s %s:%d", kind, bindHost, params.ListenPort)
	if kind != hosts.ForwardDynamic {
		summaryCmd += fmt.Sprintf(" -> %s:%d", targetHost, params.TargetPort)
	}
	dec, err := a.requestAgentApproval(ctx, snap.tabID, convID, seq, toolRec, approvalExec, summaryCmd, params.Reason, snap.hostName, "", "", "", false, snap.production, "创建端口转发隧道")
	if err != nil || !dec.approved {
		a.recordAIAudit(aiAuditEntry{Host: snap.hostName, Mode: mode.label(), Tool: "forward_create", ApprovedBy: "denied", Summary: summaryCmd, Outcome: "error"})
		return "用户拒绝创建端口转发。", true
	}

	var saveErr error
	var fwdID string
	if err := a.runMainSync(ctx, func() {
		t := a.targetTabForSnapshot(snap)
		hostID := ""
		if t != nil {
			hostID = t.host.ID
		}
		name := strings.TrimSpace(params.Name)
		if name == "" {
			name = "AI-" + summaryCmd
		}
		f := hosts.Forward{
			ID:         vault.NewID(),
			Name:       name,
			Kind:       kind,
			HostID:     hostID,
			BindHost:   bindHost,
			BindPort:   params.ListenPort,
			TargetHost: targetHost,
			TargetPort: params.TargetPort,
		}
		fwdID = f.ID
		if err := a.apply(forwardChange(f)); err != nil {
			saveErr = err
			return
		}
		a.ensureForward(f)
	}); err != nil {
		return "创建端口转发失败：" + err.Error(), true
	}
	if saveErr != nil {
		a.recordAIAudit(aiAuditEntry{Host: snap.hostName, Mode: mode.label(), Tool: "forward_create", ApprovedBy: "user", Summary: summaryCmd, Outcome: "error"})
		return "保存端口转发失败：" + saveErr.Error(), true
	}
	a.recordAIAudit(aiAuditEntry{Host: snap.hostName, Mode: mode.label(), Tool: "forward_create", ApprovedBy: "user", Summary: summaryCmd, Outcome: "ok"})
	return fmt.Sprintf("已创建并启动端口转发 %s (id=%s)", summaryCmd, fwdID), false
}

func (a *app) execAgentSessionsList(ctx context.Context) (string, bool) {
	type sessItem struct {
		TabID     int    `json:"tab_id"`
		HostName  string `json:"host_name"`
		Protocol  string `json:"protocol"`
		Connected bool   `json:"connected"`
		Prod      bool   `json:"production,omitempty"`
		AIPolicy  string `json:"ai_policy,omitempty"`
		CWD       string `json:"cwd,omitempty"`
		Active    bool   `json:"active"`
	}
	var items []sessItem
	if err := a.runMainSync(ctx, func() {
		for i, t := range a.tabs {
			if t == nil {
				continue
			}
			s := snapshotFromTab(t)
			items = append(items, sessItem{
				TabID:     s.tabID,
				HostName:  s.hostName,
				Protocol:  s.protocol,
				Connected: s.connected,
				Prod:      s.production,
				AIPolicy:  s.hostAIPolicy,
				CWD:       s.liveDir,
				Active:    i == a.active,
			})
		}
	}); err != nil {
		return "获取会话列表失败：" + err.Error(), true
	}
	if len(items) == 0 {
		return "当前没有打开的终端标签页。", false
	}
	b, _ := json.MarshalIndent(items, "", "  ")
	return string(b), false
}

func (a *app) execAgentSessionRead(ctx context.Context, turnState *aiTurnExecState, tabID, lines int) (string, bool) {
	if lines <= 0 {
		lines = 40
	}
	if lines > 200 {
		lines = 200
	}
	var text, hostName, policy string
	var found bool
	if err := a.runMainSync(ctx, func() {
		t := a.tabByID(tabID)
		if t == nil || t.focus == nil || t.focus.term == nil {
			return
		}
		found = true
		hostName = tabLabel(t)
		policy = t.host.AIPolicy
		if policy != hosts.AIPolicyDisabled {
			text = captureTermTail(t.focus.term.Text(), lines)
		}
	}); err != nil {
		return "读取指定会话失败：" + err.Error(), true
	}
	if !found {
		return fmt.Sprintf("未找到 tab_id=%d 的活动终端。", tabID), true
	}
	if policy == hosts.AIPolicyDisabled {
		return fmt.Sprintf("主机 %s 已配置「禁止 AI 访问」策略，拒绝读取。", hostName), true
	}
	clean, _ := ai.StripANSIAndBidi(text)
	if turnState != nil {
		clean, _ = turnState.maybeRedactCount(clean)
	}
	return ai.WrapUntrustedOutput(fmt.Sprintf("session:%d:%s", tabID, hostName), clean), false
}

func (a *app) execAgentMultiHostExec(ctx context.Context, convID string, seq uint64, snap aiSessionSnapshot, mode aiPermissionMode, turnState *aiTurnExecState, toolRec *aiToolRecord, rawArgs string) (string, bool) {
	if snap.takeover {
		return "用户已人工接管终端，Agent 已暂停批量执行。", true
	}
	if mode == aiModeObserver {
		return "当前权限模式为「只读观察」，已阻止批量执行命令。", true
	}
	var params struct {
		TabIDs     []int  `json:"tab_ids"`
		Command    string `json:"command"`
		Reason     string `json:"reason"`
		TimeoutSec int    `json:"timeout_sec"`
	}
	if err := json.Unmarshal([]byte(rawArgs), &params); err != nil {
		return "参数解析失败：" + err.Error(), true
	}
	cmd := strings.TrimSpace(params.Command)
	if cmd == "" || len(params.TabIDs) == 0 {
		return "tab_ids 与 command 不能为空", true
	}

	risk := ai.AnalyzeExecCommand(cmd, ai.SafetyOptions{
		IsWindows:  runtime.GOOS == "windows",
		Production: snap.production,
		AllowRegex: turnState.allowRegex,
		DenyRegex:  turnState.denyRegex,
	})
	if risk.Level == ai.RiskBlocked {
		a.recordAIAudit(aiAuditEntry{Host: "multi_host", Mode: mode.label(), Tool: "multi_host_exec", ApprovedBy: "blocked", Summary: cmd, Outcome: "error"})
		return "命令命中安全禁止规则，已拦截：" + strings.Join(risk.Reasons, "；"), true
	}

	type targetNode struct {
		snap aiSessionSnapshot
	}
	var targets []targetNode
	var skipped []string
	if err := a.runMainSync(ctx, func() {
		localModel := a.activeAIIsLocalModel()
		seen := map[int]bool{}
		for _, id := range params.TabIDs {
			if seen[id] {
				continue
			}
			seen[id] = true
			t := a.tabByID(id)
			if t == nil {
				skipped = append(skipped, fmt.Sprintf("tab %d: 不存在", id))
				continue
			}
			s := snapshotFromTab(t)
			s.servalConfigDir = snap.servalConfigDir
			if s.hostAIPolicy == hosts.AIPolicyDisabled {
				skipped = append(skipped, fmt.Sprintf("%s: 已配置禁止 AI 访问", s.hostName))
				continue
			}
			if s.hostAIPolicy == hosts.AIPolicyLocalOnly && !localModel {
				skipped = append(skipped, fmt.Sprintf("%s: 已配置仅本地模型策略（当前为云端模型）", s.hostName))
				continue
			}
			if s.hostAIPolicy == hosts.AIPolicyReadOnly && risk.Level != ai.RiskReadOnly {
				skipped = append(skipped, fmt.Sprintf("%s: 已配置强制只读策略", s.hostName))
				continue
			}
			if !s.connected || s.protocol == hosts.ProtocolTelnet || s.protocol == hosts.ProtocolSerial || (!s.isLocal && s.client == nil) {
				skipped = append(skipped, fmt.Sprintf("%s: 会话未就绪或不支持 exec", s.hostName))
				continue
			}
			if localCmdTargetsServalVault(s, cmd) {
				skipped = append(skipped, fmt.Sprintf("%s: 命中本地保险库保护", s.hostName))
				continue
			}
			targets = append(targets, targetNode{snap: s})
		}
	}); err != nil {
		return "读取目标会话失败：" + err.Error(), true
	}
	if len(targets) == 0 {
		return "没有可执行的有效目标会话。\n跳过原因：\n- " + strings.Join(skipped, "\n- "), true
	}

	timeout := time.Duration(params.TimeoutSec) * time.Second
	if timeout <= 0 || timeout > 120*time.Second {
		timeout = 20 * time.Second
	}

	// 1. 金丝雀首台验证（不写入 SessionAllowedProgs）
	canary := targets[0].snap
	dangerous := risk.Level == ai.RiskDangerous
	needConfirm := dangerous || mode == aiModeConfirm || risk.Level != ai.RiskReadOnly || canary.production
	if needConfirm {
		dec, err := a.requestAgentApproval(ctx, snap.tabID, convID, seq, toolRec, approvalExec, cmd, "[金丝雀首台: "+canary.hostName+"] "+params.Reason, canary.hostName, "", "", "", dangerous, canary.production, risk.Reasons...)
		if err != nil || !dec.approved {
			a.recordAIAudit(aiAuditEntry{Host: canary.hostName, Mode: mode.label(), Tool: "multi_host_exec", ApprovedBy: "denied", Summary: cmd, Outcome: "error"})
			return "用户拒绝在金丝雀主机上执行批量命令。", true
		}
		if edited := strings.TrimSpace(dec.editedCmd); edited != "" {
			cmd = edited
		}
	}

	runOne := func(s aiSessionSnapshot) (string, bool) {
		eCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		var res sshconn.ExecResult
		var eErr error
		if s.isLocal {
			res, eErr = execLocalCommandStream(eCtx, cmd, s.liveDir, 128<<10, nil)
		} else {
			res, eErr = s.client.ExecContextStream(eCtx, wrapRemoteCommandWithDir(cmd, s.liveDir), 128<<10, nil)
		}
		if eErr != nil {
			return fmt.Sprintf("### %s (失败)\nerror: %v\n%s", s.hostName, eErr, formatExecResultWithStore(res, turnState)), true
		}
		return fmt.Sprintf("### %s (exit=%d)\n%s", s.hostName, res.ExitCode, formatExecResultWithStore(res, turnState)), res.ExitCode != 0
	}

	canaryOut, canaryFailed := runOne(canary)
	if canaryFailed && len(targets) > 1 {
		a.recordAIAudit(aiAuditEntry{Host: canary.hostName, Mode: mode.label(), Tool: "multi_host_exec", ApprovedBy: "user", Summary: cmd, Outcome: "error"})
		return fmt.Sprintf("金丝雀主机 %s 执行失败，已自动中止其余 %d 台执行。\n\n%s", canary.hostName, len(targets)-1, canaryOut), true
	}

	results := []string{canaryOut}
	if len(targets) > 1 {
		anyProd := false
		names := make([]string, 0, len(targets)-1)
		for _, t := range targets[1:] {
			names = append(names, t.snap.hostName)
			if t.snap.production {
				anyProd = true
			}
		}
		if needConfirm || anyProd {
			dec, err := a.requestAgentApproval(ctx, snap.tabID, convID, seq, toolRec, approvalExec, cmd, fmt.Sprintf("[金丝雀已通过，确认推广到其余 %d 台] %s", len(targets)-1, params.Reason), strings.Join(names, ", "), "", "", "", dangerous, anyProd, risk.Reasons...)
			if err != nil || !dec.approved {
				a.recordAIAudit(aiAuditEntry{Host: strings.Join(names, ","), Mode: mode.label(), Tool: "multi_host_exec", ApprovedBy: "denied", Summary: cmd, Outcome: "error"})
				return canaryOut + "\n\n[已取消剩余主机批量执行]", false
			}
		}

		rest := targets[1:]
		restOut := make([]string, len(rest))
		sem := make(chan struct{}, 4)
		var wg sync.WaitGroup
		for i, node := range rest {
			wg.Add(1)
			go func(idx int, s aiSessionSnapshot) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				out, _ := runOne(s)
				restOut[idx] = out
			}(i, node.snap)
		}
		wg.Wait()
		results = append(results, restOut...)
	}

	a.recordAIAudit(aiAuditEntry{Host: fmt.Sprintf("%d 台主机", len(targets)), Mode: mode.label(), Tool: "multi_host_exec", ApprovedBy: "user", Summary: cmd, Outcome: "ok"})
	var b strings.Builder
	b.WriteString(strings.Join(results, "\n\n"))
	if len(skipped) > 0 {
		b.WriteString("\n\n[已跳过]\n- " + strings.Join(skipped, "\n- "))
	}
	return b.String(), false
}
