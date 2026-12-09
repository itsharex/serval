package main

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"serval/core/aimcp"
	"serval/core/hosts"
)

// runMCPHandlerAsync 在 goroutine 中调用 handler 并泵主循环，直到结果返回（runMainSync 依赖 post 队列）。
func runMCPHandlerAsync(t *testing.T, h *harness, fn func() (string, bool)) (string, bool) {
	t.Helper()
	type res struct {
		out   string
		isErr bool
	}
	ch := make(chan res, 1)
	go func() {
		o, e := fn()
		ch <- res{o, e}
	}()
	var got res
	var ready bool
	h.pump("MCP handler 返回", func() bool {
		// 自动应答审批：代替人工点击确认卡片，让 handler 在测试内完成闭环。
		sessions := []*aiPanel{&h.a.ai}
		for _, sess := range h.a.aiSessions {
			if sess != nil {
				sessions = append(sessions, sess)
			}
		}
		for _, sess := range sessions {
			if sess.pendingApproval != nil {
				select {
				case sess.pendingApproval.answer <- aiApprovalDecision{approved: true}:
				default:
				}
			}
		}
		if !ready {
			select {
			case r := <-ch:
				got = r
				ready = true
			default:
			}
		}
		return ready
	})
	return got.out, got.isErr
}

func TestMCPHostsListHandler(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, isErr := runMCPHandlerAsync(t, h, func() (string, bool) {
		return h.a.handleMCPCustomTool(ctx, "hosts_list", json.RawMessage(`{}`))
	})
	if isErr {
		t.Fatalf("hosts_list 不应报错: %s", out)
	}
	var items []map[string]any
	if err := json.Unmarshal([]byte(out), &items); err != nil {
		t.Fatalf("hosts_list 结果不是 JSON 数组: %v (%s)", err, out)
	}
	found := false
	for _, it := range items {
		if it["name"] == "dev" {
			found = true
			if it["host_id"] == nil || it["host_id"] == "" {
				t.Fatalf("dev 条目缺少 host_id: %v", it)
			}
			if _, leaked := it["password"]; leaked {
				t.Fatalf("hosts_list 不应包含 password 字段: %v", it)
			}
		}
	}
	if !found {
		t.Fatalf("hosts_list 应包含 dev 主机，got %s", out)
	}
}

func TestMCPHandlerTabNotFound(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, isErr := runMCPHandlerAsync(t, h, func() (string, bool) {
		return h.a.handleBuiltinMCPToolCall(ctx, "ssh_exec", json.RawMessage(`{"command":"echo hi","tab_id":99999}`))
	})
	if !isErr || !strings.HasPrefix(out, mcpErrTabNotFound+":") {
		t.Fatalf("不存在的 tab_id 应得到 tab_not_found 错误，got isErr=%v out=%q", isErr, out)
	}
}

func TestMCPHandlerCapabilityDenied(t *testing.T) {
	h := newHarness(t)
	h.a.local.AIMCPCapability = mcpTierReadOnly
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, isErr := runMCPHandlerAsync(t, h, func() (string, bool) {
		return h.a.handleBuiltinMCPToolCall(ctx, "sessions_open", json.RawMessage(`{"host_id":"dev"}`))
	})
	if !isErr || !strings.HasPrefix(out, mcpErrCapabilityDenied+":") {
		t.Fatalf("readonly 档位调用 sessions_open 应被拒绝，got isErr=%v out=%q", isErr, out)
	}
}

func TestMCPHandlerExplicitTabTargetsNonActive(t *testing.T) {
	h := newHarness(t)
	devTab := h.connectDev()
	// 再开一个本地标签并设为活动标签，使 dev 标签处于非活动状态。
	h.a.openLocalTerminal()
	h.pump("本地标签建立", func() bool { return len(h.a.tabs) == 2 })
	if len(h.a.tabs) < 2 || h.a.tabs[h.a.active] == devTab {
		t.Fatalf("活动标签应已切换到本地标签（active=%d tabs=%d）", h.a.active, len(h.a.tabs))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	args := json.RawMessage(`{"command":"echo mcp-target-ok","tab_id":` + strconv.Itoa(devTab.id) + `}`)
	out, isErr := runMCPHandlerAsync(t, h, func() (string, bool) {
		return h.a.handleBuiltinMCPToolCall(ctx, "ssh_exec", args)
	})
	if isErr {
		t.Fatalf("显式 tab_id 执行不应失败: %s", out)
	}
	wantPrefix := "[tab_id=" + strconv.Itoa(devTab.id) + " host_name=dev]"
	if !strings.HasPrefix(out, wantPrefix) {
		t.Fatalf("结果应带目标标签前缀 %q，got %q", wantPrefix, out)
	}
	if !strings.Contains(out, "mcp-target-ok") {
		t.Fatalf("结果应包含远端命令输出，got %q", out)
	}
}

func TestMCPCapabilityTierMatrix(t *testing.T) {
	if normalizeMCPCapabilityTier("") != mcpTierStandard {
		t.Fatalf("空档位应回退 standard（兼容旧配置）")
	}
	if normalizeMCPCapabilityTier("bogus") != mcpTierStandard {
		t.Fatalf("未知档位应回退 standard")
	}
	if normalizeMCPCapabilityTier("FULL") != mcpTierFull {
		t.Fatalf("档位大小写应不敏感")
	}

	readonlyDenied := []string{"ssh_exec", "sftp_write", "sftp_edit", "exec_start", "hosts_list", "sessions_open", "sessions_close", "multi_host_exec", "forward_create", "terminal_insert", "update_plan"}
	for _, tool := range readonlyDenied {
		if mcpToolAllowed(mcpTierReadOnly, tool) {
			t.Errorf("readonly 不应放行 %s", tool)
		}
	}
	readonlyAllowed := []string{"sessions_list", "session_read", "host_info", "terminal_read", "sftp_list", "sftp_read", "sftp_grep", "sftp_find", "tool_output_read", "forward_list"}
	for _, tool := range readonlyAllowed {
		if !mcpToolAllowed(mcpTierReadOnly, tool) {
			t.Errorf("readonly 应放行只读工具 %s", tool)
		}
	}

	if !mcpToolAllowed(mcpTierStandard, "ssh_exec") || !mcpToolAllowed(mcpTierStandard, "sftp_write") || !mcpToolAllowed(mcpTierStandard, "hosts_list") {
		t.Fatal("standard 应放行执行/写入与 hosts_list")
	}
	for _, tool := range []string{"sessions_open", "sessions_close", "multi_host_exec", "forward_create"} {
		if mcpToolAllowed(mcpTierStandard, tool) {
			t.Errorf("standard 不应放行建连/批量工具 %s", tool)
		}
	}
	for _, tool := range []string{"sessions_open", "sessions_close", "multi_host_exec", "forward_create"} {
		if !mcpToolAllowed(mcpTierFull, tool) {
			t.Errorf("full 应放行 %s", tool)
		}
	}
	// terminal_insert / update_plan 是内置 AI 专属，任何档位都不对外开放。
	for _, tier := range []string{mcpTierReadOnly, mcpTierStandard, mcpTierFull} {
		if mcpToolAllowed(tier, "terminal_insert") || mcpToolAllowed(tier, "update_plan") {
			t.Errorf("档位 %s 不应放行 terminal_insert/update_plan", tier)
		}
	}
}

func TestMCPToolSpecsTierFiltering(t *testing.T) {
	names := func(specs []aimcp.ToolSpec) map[string]bool {
		m := map[string]bool{}
		for _, s := range specs {
			m[s.Name] = true
		}
		return m
	}
	ro := names(mcpCustomToolSpecs(mcpTierReadOnly))
	if len(ro) != 0 {
		t.Fatalf("readonly 不应包含任何自定义 MCP 工具，got %v", ro)
	}
	std := names(mcpCustomToolSpecs(mcpTierStandard))
	if !std["hosts_list"] || std["sessions_open"] || std["sessions_close"] {
		t.Fatalf("standard 应只包含 hosts_list，got %v", std)
	}
	full := names(mcpCustomToolSpecs(mcpTierFull))
	if !full["hosts_list"] || !full["sessions_open"] || !full["sessions_close"] {
		t.Fatalf("full 应包含 hosts_list/sessions_open/sessions_close，got %v", full)
	}
}

func TestWithMCPTabParams(t *testing.T) {
	defs := agentToolDefinitions()
	byName := map[string]bool{}
	var sshProps map[string]any
	for _, d := range defs {
		byName[d.Function.Name] = true
		if d.Function.Name == "ssh_exec" {
			var schema struct {
				Properties map[string]any `json:"properties"`
			}
			if err := json.Unmarshal(d.Function.Parameters, &schema); err != nil {
				t.Fatalf("ssh_exec schema 解析失败: %v", err)
			}
			sshProps = schema.Properties
		}
	}
	if sshProps == nil || sshProps["tab_id"] == nil || sshProps["pane_id"] == nil {
		t.Fatalf("ssh_exec 应注入 tab_id/pane_id，got %v", sshProps)
	}
	// 会话无关工具不应被注入污染。
	for _, d := range defs {
		if d.Function.Name == "sessions_list" && strings.Contains(string(d.Function.Parameters), `"tab_id"`) {
			t.Fatal("sessions_list 不应被注入 tab_id")
		}
	}
	if !byName["session_read"] || !byName["multi_host_exec"] {
		t.Fatal("内部工具定义应包含 session_read/multi_host_exec")
	}
}

func TestMCPHostProjectionNoSecrets(t *testing.T) {
	h := hosts.Host{
		ID: "h1", Name: "prod-1", Address: "10.0.0.9", User: "ops",
		Password: "pw-must-not-leak", TOTPSecret: "totp-must-not-leak",
		KeyID: "key-uuid-must-not-leak", Auth: hosts.AuthPassword,
		Production: true, AIPolicy: hosts.AIPolicyReadOnly, Tags: []string{"db"},
	}
	item := projectMCPHost(h)
	b, _ := json.Marshal(item)
	s := string(b)
	for _, secret := range []string{"pw-must-not-leak", "totp-must-not-leak", "key-uuid-must-not-leak"} {
		if strings.Contains(s, secret) {
			t.Fatalf("hosts_list 投影泄漏了秘密值: %s", s)
		}
	}
	if item.Port != 22 {
		t.Fatalf("端口缺省应补 22，got %d", item.Port)
	}
	if !item.HasKey {
		t.Fatal("设置了 KeyID 时 HasKey 应为 true（仅布尔，不回 KeyID 本身）")
	}
	if item.HostID != "h1" || item.Protocol != "ssh" || !item.Production || item.AIPolicy != hosts.AIPolicyReadOnly {
		t.Fatalf("投影字段不正确: %+v", item)
	}
}

func TestMCPTabArgsParsing(t *testing.T) {
	id, pid, has := mcpTabTargetArgs(json.RawMessage(`{"command":"ls"}`))
	if has || id != 0 || pid != 0 {
		t.Fatalf("无 tab_id 应为未指定，got id=%d pid=%d has=%v", id, pid, has)
	}
	id, pid, has = mcpTabTargetArgs(json.RawMessage(`{"tab_id":7,"pane_id":3}`))
	if !has || id != 7 || pid != 3 {
		t.Fatalf("应解析 tab_id/pane_id，got id=%d pid=%d has=%v", id, pid, has)
	}
	if _, _, has = mcpTabTargetArgs(json.RawMessage(`{"tab_id":0}`)); has {
		t.Fatal("tab_id=0 应视为未指定")
	}
	if _, _, has = mcpTabTargetArgs(json.RawMessage(`not-json`)); has {
		t.Fatal("非法 JSON 应视为未指定")
	}
	ids := mcpMultiTabIDs(json.RawMessage(`{"tab_ids":[1,2,2,3]}`))
	if len(ids) != 4 || ids[0] != 1 {
		t.Fatalf("multi tab_ids 解析错误: %v", ids)
	}
}

func TestMCPOpenedTabsPrune(t *testing.T) {
	a := &app{}
	st := a.ensureAIMCPState()
	now := time.Now()
	st.mu.Lock()
	st.openedTabs = map[int]mcpOpenedTab{
		1: {hostID: "h1", openedAt: now.Add(-time.Hour), lastUsed: now.Add(-time.Hour)},
		2: {hostID: "h2", openedAt: now, lastUsed: now},
	}
	st.mu.Unlock()
	expired := a.mcpPruneOpenedTabsLocked(now)
	if len(expired) != 1 || expired[0] != 1 {
		t.Fatalf("只应回收空闲过期的标签，got %v", expired)
	}
	st.mu.Lock()
	_, stillThere := st.openedTabs[2]
	st.mu.Unlock()
	if !stillThere {
		t.Fatal("未过期的 MCP 标签不应被回收")
	}
}

func TestMCPTabLockSerializes(t *testing.T) {
	a := &app{}
	unlock := a.lockMCPTabs([]int{42})
	acquired := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		u2 := a.lockMCPTabs([]int{42})
		close(acquired)
		u2()
	}()
	select {
	case <-acquired:
		t.Fatal("同 tab 第二次加锁不应在未释放时成功")
	case <-time.After(150 * time.Millisecond):
	}
	unlock()
	select {
	case <-acquired:
	case <-time.After(2 * time.Second):
		t.Fatal("释放后第二次加锁应成功")
	}
	<-done
}
