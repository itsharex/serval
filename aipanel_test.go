package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"serval/core/ai"
	"serval/core/aimcp"
	"serval/core/hosts"
	"serval/core/sshconn"
	"serval/core/syncer"
	"serval/core/vault"
	"serval/locales"

	"github.com/egoist/mygo/ui"
)

// mockAIServer 创建模拟 OpenAI API 的 HTTP 服务
func mockAIServer(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if auth != "Bearer test-sk" {
			http.Error(w, `{"error":{"message":"Incorrect API key"}}`, http.StatusUnauthorized)
			return
		}

		switch r.URL.Path {
		case "/models":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]string{{"id": "gpt-4o"}},
			})
		case "/chat/completions":
			var req map[string]any
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			res := map[string]any{
				"choices": []map[string]any{
					{
						"message": map[string]string{
							"content": `{"explanation":"使用 find 命令排查大文件","command":"find / -type f -size +100M"}`,
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(res)
		default:
			http.NotFound(w, r)
		}
	}))
}

// TestAISettingsAndProbe 测试在设置中配置 AI 助手并测试连通性
func TestAISettingsAndProbe(t *testing.T) {
	ts := mockAIServer(t)
	defer ts.Close()

	h := newHarness(t)
	h.tt.Frame()

	// 打开设置
	h.click("设置")
	h.tt.Frame()
	if !h.a.settingsPanel.open.Peek() {
		t.Fatal("设置面板未打开")
	}

	// 切换到 AI Tab
	h.click("AI")
	h.tt.Frame()

	// 填写配置
	h.a.settingsPanel.aiBaseURL.Set(ts.URL)
	h.a.settingsPanel.aiModel.Set("gpt-4o")
	h.a.settingsPanel.aiKey.Set("test-sk")
	h.tt.Frame()

	// 测试连接
	h.click("测试连接")
	h.pump("AI 测试连接", func() bool {
		return strings.Contains(h.a.settingsPanel.aiTestMsg.Peek(), "测试成功")
	})

	// 关闭设置自动保存配置
	h.click("完成")
	h.tt.Frame()

	if h.a.settings.AIBaseURL != ts.URL || h.a.settings.AIModel != "gpt-4o" {
		t.Fatalf("设置未正确保存: baseURL=%s, model=%s", h.a.settings.AIBaseURL, h.a.settings.AIModel)
	}
	if h.a.getAIKey() != "test-sk" {
		t.Fatalf("API Key 未正确保存到加密保险库")
	}
}

// TestAIPanelGenerateAndInsertCommand 测试 AI 助手生成命令、复制及安全填入终端
func TestAIPanelGenerateAndInsertCommand(t *testing.T) {
	ts := mockAIServer(t)
	defer ts.Close()

	h := newHarness(t)
	h.tt.Frame()

	// 预先写入 AI 配置
	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "gpt-4o"
	h.a.setAIKey("test-sk")

	// 开启一个本地终端作为活动标签
	h.click("新建")
	h.tt.Frame()
	h.click("本地终端")
	h.tt.Frame()
	if len(h.a.tabs) == 0 {
		t.Fatal("没有打开终端标签")
	}

	// 打开 AI Agent 面板（统一顶部标签栏入口）
	h.click("AI Agent（" + shortcutText("I") + "）")
	h.tt.Frame()
	if !h.a.ai.open.Peek() {
		t.Fatal("AI 助手面板未打开")
	}

	// 输入查询并点击发送
	h.tt.Type("查找大于100M的文件")
	h.tt.Frame()
	if h.a.ai.query.Peek() == "" {
		t.Fatalf("AutoFocus 未聚焦到 AI 输入框，query 为空")
	}
	h.click("发送")

	// 等待异步完成
	h.pump("AI 生成命令", func() bool {
		return h.a.ai.command != ""
	})

	if h.a.ai.command != "find / -type f -size +100M" {
		t.Fatalf("AI 返回命令不符合预期: %q, err=%s", h.a.ai.command, h.a.ai.err)
	}
	if !strings.Contains(h.a.ai.explanation, "find") {
		t.Fatalf("AI 返回解释不符合预期: %q", h.a.ai.explanation)
	}

	// 测试复制命令
	h.click("复制命令")
	h.tt.Frame()
	if h.tt.Clipboard() != "find / -type f -size +100M" {
		t.Fatalf("剪贴板未包含命令: got %q", h.tt.Clipboard())
	}

	// 测试安全填入终端（停靠式侧栏填入后保持打开，且不自动回车）
	h.click("填入终端（需确认）")
	h.tt.Frame()
	if !h.a.ai.open.Peek() {
		t.Fatal("停靠式 AI 侧栏填入终端后应保持打开")
	}

	// 验证终端存在
	active := h.a.current()
	if active == nil || active.focus == nil || active.focus.term == nil {
		t.Fatal("没有活动的终端")
	}

	// 验证高危命令拦截
	h.a.openAI()
	h.a.ai.turns = []aiTurn{{query: "danger", explanation: "危险测试", commands: []string{"rm -rf /var/log/*"}}}
	h.a.ai.touchStream()
	h.tt.Frame()
	h.click("填入终端（需确认）")
	h.tt.Frame()

	// 应该触发确认弹窗
	if !h.a.ai.confirmDanger.Peek() {
		t.Fatal("高危命令未触发危险拦截确认弹窗")
	}
	if !h.tt.HasText("执行高危命令确认") {
		t.Fatal("界面未显示高危命令确认弹窗")
	}

	// 点击确认填入
	h.click("确认填入")
	h.tt.Frame()
	if h.a.ai.confirmDanger.Peek() {
		t.Fatal("确认填入后 confirmDanger 状态应复位")
	}
}

// TestAIKeyEncryptedAndMigrated 验证 AI Key 加密写进保险库，并自动迁移旧明文配置。
func TestAIKeyEncryptedAndMigrated(t *testing.T) {
	h := newHarness(t)
	h.a.setAIKey("sk-super-secret-999")
	if h.a.getAIKey() != "sk-super-secret-999" {
		t.Fatalf("getAIKey mismatch: %q", h.a.getAIKey())
	}
	if h.vaultFileContains("sk-super-secret-999") {
		t.Fatal("AI Key 不应以明文形式出现在 vault.json 中")
	}
	if h.a.local.LegacyAIKey != "" {
		t.Fatal("deviceSettings 不应保留明文 AI Key")
	}

	// 模拟从旧版 device.json 迁移明文 Key
	h.a.setAIKey("")
	legacy := h.a.local
	legacy.LegacyAIKey = "sk-legacy-plain-123"
	if err := h.a.saveLocal(legacy); err != nil {
		t.Fatal(err)
	}
	h.a.loadLocal()
	if h.a.getAIKey() != "sk-legacy-plain-123" {
		t.Fatalf("旧版 AI Key 迁移失败: got %q", h.a.getAIKey())
	}
	if h.a.local.LegacyAIKey != "" {
		t.Fatal("迁移后旧明文字段应当被清空")
	}
}

// TestAIMultilineCommandCannotInsert 验证多行脚本不提供“填入终端”且底层拒绝填入。
func TestAIMultilineCommandCannotInsert(t *testing.T) {
	h := newHarness(t)
	h.click("新建")
	h.tt.Frame()
	h.click("本地终端")
	h.tt.Frame()

	h.a.openAI()
	h.a.ai.turns = []aiTurn{{
		query:       "multi",
		explanation: "多行脚本",
		commands:    []string{"echo one\necho two"},
	}}
	h.a.ai.touchStream()
	h.tt.Frame()
	if h.tt.HasText("填入终端（需确认）") {
		t.Fatal("多行命令不应显示“填入终端（需确认）”按钮")
	}
	if !h.tt.HasText("多行脚本请复制后核对执行") {
		t.Fatal("多行命令应提示用户复制后核对执行")
	}
	h.a.insertCommandToTerminal("echo one\necho two")
	if !h.a.ai.open.Peek() {
		t.Fatal("多行命令应被 insertCommandToTerminal 拒绝，面板保持打开")
	}
}

// TestAIDangerousCommandPatterns 测试高危命令匹配逻辑
func TestAIDangerousCommandPatterns(t *testing.T) {
	dangers := []string{
		"rm -rf /",
		"rm -r /home",
		"dd if=/dev/zero of=/dev/sda",
		"mkfs.ext4 /dev/sda1",
		":(){ :|:& };:",
		"echo dangerous\nreboot",
		"reboot",
		"shutdown -h now",
		"chmod -R 777 /",
	}

	for _, cmd := range dangers {
		if !ai.IsDangerousCommand(cmd) {
			t.Errorf("应该识别为危险命令: %q", cmd)
		}
	}

	safe := []string{
		"ls -la",
		"cat /etc/os-release",
		"grep -r 'test' .",
		"docker ps",
		"git status",
	}

	for _, cmd := range safe {
		if ai.IsDangerousCommand(cmd) {
			t.Errorf("不应误判为危险命令: %q", cmd)
		}
	}
}

// TestAISettingsAutoSaveOnCloseAndTabSwitch 验证在设置里修改 AI 项后直接切换标签页或点“完成”可自动保存，且未修改默认项时不误写保险库。
func TestAISettingsAutoSaveOnCloseAndTabSwitch(t *testing.T) {
	ts := mockAIServer(t)
	defer ts.Close()

	h := newHarness(t)
	h.tt.Frame()

	// 打开设置并直接点“完成”：未修改默认值时不应写入保险库
	h.click("设置")
	h.tt.Frame()
	h.click(locales.Done())
	h.tt.Frame()
	if h.a.settings.AIBaseURL != "" || h.a.settings.AIModel != "" {
		t.Fatalf("未修改 AI 默认设置时不应写入保险库: baseURL=%q, model=%q", h.a.settings.AIBaseURL, h.a.settings.AIModel)
	}

	// 在 AI 页填写配置后直接切换到“通用”页，应自动提交保存
	h.click("设置")
	h.tt.Frame()
	h.click("AI")
	h.tt.Frame()
	h.a.settingsPanel.aiBaseURL.Set(ts.URL)
	h.a.settingsPanel.aiModel.Set("gpt-4o")
	h.a.settingsPanel.aiKey.Set("test-sk")
	h.tt.Frame()

	h.click(locales.SetGeneral())
	h.tt.Frame()
	if h.a.settings.AIBaseURL != ts.URL || h.a.settings.AIModel != "gpt-4o" {
		t.Fatalf("切换设置页签后 AI 配置未自动保存: baseURL=%q, model=%q", h.a.settings.AIBaseURL, h.a.settings.AIModel)
	}
	if h.a.getAIKey() != "test-sk" {
		t.Fatal("切换设置页签后 AI Key 未自动保存到保险库")
	}

	// 再次在 AI 页修改后直接点“完成”（不点测试连接、不按回车）也应自动保存并关闭设置
	h.click("AI")
	h.tt.Frame()
	h.a.settingsPanel.aiModel.Set("gpt-4.1-mini")
	h.a.settingsPanel.aiKey.Set("test-sk-2")
	h.tt.Frame()
	h.click(locales.Done())
	h.tt.Frame()

	if h.a.settingsPanel.open.Peek() {
		t.Fatal("点击完成后设置面板应当关闭")
	}
	if h.a.settings.AIModel != "gpt-4.1-mini" {
		t.Fatalf("点击完成后 AI 模型未保存: %q", h.a.settings.AIModel)
	}
	if h.a.getAIKey() != "test-sk-2" {
		t.Fatal("点击完成后 AI Key 未保存到保险库")
	}
}

// TestAISettingsCloseRequireProtection 验证未设置主密码时填写 AI Key 点“完成”会先弹出设置主密码，取消保留输入，完成后加密保存并关闭设置。
func TestAISettingsCloseRequireProtection(t *testing.T) {
	h := newBareHarness(t)
	h.tt.Frame()

	h.click("设置")
	h.tt.Frame()
	h.click("AI")
	h.tt.Frame()
	h.a.settingsPanel.aiKey.Set("sk-needs-protection")
	h.tt.Frame()

	h.click(locales.Done())
	h.tt.Frame()
	if !h.a.setup.open.Peek() {
		t.Fatal("未加密保险库保存 AI Key 时应当先弹出设置主密码")
	}
	if !h.a.settingsPanel.open.Peek() {
		t.Fatal("设置主密码让位期间应当保留设置面板状态")
	}
	if h.a.vault.State() != vault.Unprotected {
		t.Fatalf("设置主密码前保险库不应已加密: state=%v", h.a.vault.State())
	}

	// 取消设置主密码：回到设置面板且输入的 Key 还在，保险库里无秘密
	h.click(locales.Cancel())
	h.tt.Frame()
	if h.a.setup.open.Peek() || !h.a.settingsPanel.open.Peek() {
		t.Fatalf("取消设置主密码后应恢复设置面板: setup=%v, settings=%v", h.a.setup.open.Peek(), h.a.settingsPanel.open.Peek())
	}
	if h.a.settingsPanel.aiKey.Peek() != "sk-needs-protection" {
		t.Fatal("取消设置主密码后用户输入不应丢失")
	}
	if h.a.getAIKey() != "" {
		t.Fatal("未设主密码前不应保存 AI Key")
	}

	// 再次点“完成”并完成主密码设置
	h.click(locales.Done())
	h.tt.Frame()
	h.a.setup.password.Set(masterPassword)
	h.a.setup.confirm.Set(masterPassword)
	h.tt.Frame()
	h.click(locales.SheetSetAndContinue())
	h.pump("完成主密码设置并保存 AI Key", func() bool {
		return !h.a.setup.open.Peek() && h.a.vault.State() == vault.Unlocked && !h.a.settingsPanel.open.Peek()
	})

	if h.a.getAIKey() != "sk-needs-protection" {
		t.Fatal("设置主密码完成后 AI Key 未保存到保险库")
	}
	if h.vaultFileContains("sk-needs-protection") {
		t.Fatal("vault.json 中不应出现明文 AI Key")
	}
}

// TestAIKeyMigratedAfterUnlock 验证锁定启动并在输入主密码解锁后，旧 device.json 里的明文 AI Key 会被自动迁移并清除。
func TestAIKeyMigratedAfterUnlock(t *testing.T) {
	h := newHarness(t)
	h.tt.Frame()

	// 写入旧版明文 AI Key，并删除记住的主密码，模拟锁定状态下冷启动
	legacy := h.a.local
	legacy.LegacyAIKey = "sk-locked-legacy-123"
	if err := h.a.saveLocal(legacy); err != nil {
		t.Fatal(err)
	}
	_ = h.device.Delete(rememberedKeyName(h.a.vault.ID()))
	h.reopen()

	if h.a.vault.State() != vault.Locked {
		t.Fatalf("reopen 后保险库应处于锁定状态: %v", h.a.vault.State())
	}
	if h.a.local.LegacyAIKey == "" {
		t.Fatal("锁定状态下不应提前清空待迁移的 LegacyAIKey")
	}

	h.a.unlock.password.Set(masterPassword)
	h.a.submitUnlock()
	h.pump("解锁保险库并迁移旧 AI Key", func() bool {
		return !h.a.unlock.busy.Peek() && h.a.vault.State() == vault.Unlocked
	})

	if h.a.getAIKey() != "sk-locked-legacy-123" {
		t.Fatal("解锁后未自动迁移旧版明文 AI Key")
	}
	if h.a.local.LegacyAIKey != "" {
		t.Fatal("迁移后旧明文字段应当被清空")
	}
	if h.vaultFileContains("sk-locked-legacy-123") {
		t.Fatal("迁移进保险库的 AI Key 不应以明文存于 vault.json")
	}
}

// TestLockVaultClearsAIAndTransientState 验证锁定保险库会取消进行中的 AI 请求并清空敏感会话与临时界面状态。
func TestLockVaultClearsAIAndTransientState(t *testing.T) {
	h := newHarness(t)
	h.tt.Frame()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.a.ai.init()
	h.a.ai.open.Set(true)
	h.a.ai.setLoading(true)
	h.a.ai.cancel = cancel
	h.a.ai.query.Set("inspect secret")
	h.a.ai.contextError = "sensitive terminal stderr"
	h.a.ai.explanation = "some explanation"
	h.a.ai.command = "rm -rf /tmp/test"
	h.a.ai.turns = []aiTurn{{query: "q", explanation: "e", commands: []string{"ls"}}}
	h.a.ai.chatHistory = []ai.Message{{Role: "user", Content: "q"}}
	h.a.ai.confirmDanger.Set(true)
	h.a.ai.pendingCmd = "rm -rf /tmp/test"
	h.a.ai.touch()
	h.a.lastCopiedText = "copied secret output"
	h.a.customGroups = []string{"TempGroup"}
	h.a.groupSheet.reset()
	h.a.groupSheet.name.Set("Draft")
	h.a.groupSheet.open.Set(true)
	h.a.connectingPhase = map[string]string{"h1": "正在连接…"}

	h.a.lockVault()

	if ctx.Err() != context.Canceled {
		t.Fatal("锁定保险库时应当取消正在进行的 AI 请求")
	}
	if h.a.ai.open.Peek() || h.a.ai.loading || h.a.ai.contextError != "" || len(h.a.ai.turns) != 0 || len(h.a.ai.chatHistory) != 0 || h.a.ai.pendingCmd != "" {
		t.Fatalf("锁定保险库后 AI 面板状态未清空: open=%v loading=%v err=%q turns=%d", h.a.ai.open.Peek(), h.a.ai.loading, h.a.ai.contextError, len(h.a.ai.turns))
	}
	if h.a.lastCopiedText != "" {
		t.Fatal("锁定保险库后 lastCopiedText 未清空")
	}
	if len(h.a.customGroups) != 0 || h.a.groupSheet.open.Peek() || len(h.a.connectingPhase) != 0 {
		t.Fatalf("锁定保险库后临时界面状态未清空: customGroups=%+v groupOpen=%v phase=%+v", h.a.customGroups, h.a.groupSheet.open.Peek(), h.a.connectingPhase)
	}
}

// TestAIPanelEnterSubmitsExplainWhenContextErrorOnly 验证仅有报错上下文且输入为空时，回车与主按钮同样触发报错分析。
func TestAIPanelEnterSubmitsExplainWhenContextErrorOnly(t *testing.T) {
	ts := mockAIServer(t)
	defer ts.Close()

	h := newHarness(t)
	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "gpt-4o"
	h.a.setAIKey("test-sk")
	h.tt.Frame()

	// 模拟打开 AI 报错面板（例如首次报错或手动填入 contextError 后尚未生成首轮结果）
	h.a.ai.init()
	h.a.ai.open.Set(true)
	h.a.ai.contextError = "permission denied (publickey)"
	h.a.ai.touch()
	h.tt.Frame()
	if !h.tt.HasText("分析报错") {
		t.Fatal("仅有报错上下文且无输入时主按钮应显示“分析报错”")
	}

	// 触发输入框 OnSubmit 同款路径
	h.a.submitAIInput()
	h.pump("AI 回车分析报错", func() bool {
		return len(h.a.ai.turns) == 1
	})
	if h.a.ai.turns[0].query != "分析终端报错" {
		t.Fatalf("首轮空输入回车应触发报错分析，实际 query=%q", h.a.ai.turns[0].query)
	}
}

// TestAIStaleCanceledRequestAndEscCloseCancels 验证：
// 1. 旧请求被新请求取消后，其延迟到达的回调不会清空新请求的 loading / cancel 状态；
// 2. 通过 Esc 或点击遮罩将 aiDialog 关闭（open=false）时，即使在设置让位判断之前也会取消进行中的请求。
func TestAIStaleCanceledRequestAndEscCloseCancels(t *testing.T) {
	var seq atomic.Int32
	req1Entered := make(chan struct{})
	req1Done := make(chan struct{})
	req2Entered := make(chan struct{})
	req2Release := make(chan struct{})
	req3Entered := make(chan struct{})
	req3Canceled := make(chan struct{})

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		n := seq.Add(1)
		switch n {
		case 1:
			close(req1Entered)
			<-r.Context().Done()
			close(req1Done)
			http.Error(w, "canceled", http.StatusRequestTimeout)
		case 2:
			close(req2Entered)
			select {
			case <-req2Release:
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]string{"content": `{"explanation":"ok","commands":["pwd"]}`}},
				},
			})
		case 3:
			close(req3Entered)
			<-r.Context().Done()
			close(req3Canceled)
			http.Error(w, "canceled", http.StatusRequestTimeout)
		}
	}))
	defer ts.Close()
	defer ts.CloseClientConnections()

	h := newHarness(t)
	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "gpt-4o"
	h.a.setAIKey("test-sk")
	h.tt.Frame()

	h.a.ai.init()
	h.a.ai.open.Set(true)
	h.a.ai.query.Set("first")
	h.a.ai.touch()
	h.tt.Frame()
	h.a.runAIGenerate()
	select {
	case <-req1Entered:
	case <-time.After(5 * time.Second):
		t.Fatal("第一个 AI 请求未发出")
	}

	// 在第一个请求完成前直接发起第二个请求，取消第一个请求
	h.a.ai.query.Set("second")
	h.a.runAIGenerate()
	select {
	case <-req2Entered:
	case <-time.After(5 * time.Second):
		t.Fatal("第二个 AI 请求未发出")
	}
	select {
	case <-req1Done:
	case <-time.After(5 * time.Second):
		t.Fatal("第一个 AI 请求未被取消")
	}
	// 泵几帧让第一个请求延迟返回的 a.post 回调执行
	for range 5 {
		h.tt.Frame()
	}
	if !h.a.ai.loading || h.a.ai.cancel == nil {
		t.Fatalf("旧请求取消回调不应覆盖新请求的 loading/cancel 状态: loading=%v cancelNil=%v", h.a.ai.loading, h.a.ai.cancel == nil)
	}

	close(req2Release)
	h.pump("第二个 AI 请求完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 2 && !h.a.ai.turns[1].running
	})

	// 发起第三个请求后点击“停止”按钮，应立即取消进行中的请求
	h.a.ai.query.Set("third")
	h.a.runAIGenerate()
	select {
	case <-req3Entered:
	case <-time.After(5 * time.Second):
		t.Fatal("第三个 AI 请求未发出")
	}
	h.tt.Frame()
	h.click(locales.AiStop())
	h.tt.Frame()

	select {
	case <-req3Canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("点击停止后进行中的 AI 请求未被立即取消")
	}
	if h.a.ai.loading || h.a.ai.cancel != nil {
		t.Fatalf("点击停止后应停止加载状态: loading=%v cancelNil=%v", h.a.ai.loading, h.a.ai.cancel == nil)
	}
}

// TestAIAgentMultiStepSSHInspection 端到端测试：连接真实 devsshd，AI Agent 流式思考、多步调用 host_info 与 ssh_exec、渲染 Markdown 表格和 Token 统计。
func TestAIAgentMultiStepSSHInspection(t *testing.T) {
	var round atomic.Int32
	var sawSSHOutput atomic.Bool

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		n := round.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		switch n {
		case 1:
			chunks := []string{
				`{"choices":[{"delta":{"reasoning_content":"先检查主机信息并执行远端硬件探测"}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"tc_1","type":"function","function":{"name":"host_info","arguments":"{}"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"tc_2","type":"function","function":{"name":"ssh_exec","arguments":"{\"command\":\"printf SERVAL_AGENT_PROBE_OK\",\"reason\":\"探测远端连通与环境\"}"}}]}}]}`,
				`{"choices":[],"usage":{"prompt_tokens":120,"completion_tokens":30,"total_tokens":150,"prompt_cache_hit_tokens":20,"completion_tokens_details":{"reasoning_tokens":15}}}`,
			}
			for _, c := range chunks {
				fmt.Fprintf(w, "data: %s\n\n", c)
			}
			fmt.Fprint(w, "data: [DONE]\n\n")
		case 2:
			msgs, _ := req["messages"].([]any)
			for _, m := range msgs {
				mm, _ := m.(map[string]any)
				if mm["role"] == "tool" {
					if content, _ := mm["content"].(string); strings.Contains(content, "SERVAL_AGENT_PROBE_OK") {
						sawSSHOutput.Store(true)
					}
				}
			}
			chunks := []string{
				`{"choices":[{"delta":{"content":"### 这台主机配置概览\n\n| 项目 | 配置 |\n| --- | --- |\n| 探针 | SERVAL_AGENT_PROBE_OK |\n\n` + "```bash\\nfree -h\\n```" + `"}}]}`,
				`{"choices":[],"usage":{"prompt_tokens":280,"completion_tokens":40,"total_tokens":320}}`,
			}
			for _, c := range chunks {
				fmt.Fprintf(w, "data: %s\n\n", c)
			}
			fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			http.Error(w, "unexpected round", 500)
		}
	}))
	defer ts.Close()

	h := newHarness(t)
	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "deepseek-chat"
	h.a.setAIKey("test-sk")

	// 连接测试 SSH 服务器
	h.connectDev()

	// 点击顶部标签栏“AI Agent”打开停靠侧栏并点击“这台服务配置如何”快捷提问
	h.click("AI Agent（" + shortcutText("I") + "）")
	h.tt.Frame()
	h.click("这台服务配置如何")

	h.pump("Agent 多轮 SSH 探测完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 1 && !h.a.ai.turns[0].running
	})

	if !sawSSHOutput.Load() {
		t.Fatal("第二轮模型请求未收到 ssh_exec 的真实远端输出结果")
	}
	if !h.tt.HasText("这台主机配置概览") || !h.tt.HasText("SERVAL_AGENT_PROBE_OK") {
		t.Fatalf("未渲染 Markdown 表格报告内容: %q", h.tt.Texts())
	}
	if !h.tt.HasText("Token 470") {
		t.Fatalf("未显示累计 Token 消耗统计: %q", h.tt.Texts())
	}

	// 展开工具卡片应能看到真实输出
	h.click("$ printf SERVAL_AGENT_PROBE_OK")
	h.tt.Frame()
	if !h.tt.HasText("exit_code: 0") {
		t.Fatalf("展开工具卡片未显示真实输出: %q", h.tt.Texts())
	}

	// 验证 toggleAI 收起再打开保留会话内容
	h.a.toggleAI()
	h.tt.Frame()
	if h.a.ai.open.Peek() {
		t.Fatal("toggleAI 应关闭侧栏")
	}
	h.a.toggleAI()
	h.tt.Frame()
	if !h.a.ai.open.Peek() || len(h.a.ai.turns) != 1 {
		t.Fatal("重新打开侧栏应保留会话记录")
	}
}

// TestAIAgentPermissionModes 测试三档权限模式：只读观察（允许 SFTP/终端读取但拦截 ssh_exec）、确认执行（弹窗卡片审批）、自动执行（普通放行、高危拦截）。
func TestAIAgentPermissionModes(t *testing.T) {
	var phase atomic.Int32
	var toolOutputs []string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)

		// 从末尾收集最新 tool 消息文本
		msgs, _ := req["messages"].([]any)
		var lastToolText string
		for _, m := range msgs {
			mm, _ := m.(map[string]any)
			if mm["role"] == "tool" {
				lastToolText, _ = mm["content"].(string)
			}
		}

		p := phase.Add(1)
		w.Header().Set("Content-Type", "application/json")
		var msg map[string]any
		switch p {
		case 1:
			// 只读观察模式下尝试执行 ssh_exec -> 应被阻止，且 sftp_read 应成功
			msg = map[string]any{
				"tool_calls": []map[string]any{
					{"id": "c_obs_read", "type": "function", "function": map[string]string{"name": "sftp_read", "arguments": `{"path":"go.mod"}`}},
					{"id": "c_obs_exec", "type": "function", "function": map[string]string{"name": "ssh_exec", "arguments": `{"command":"echo should_block"}`}},
				},
			}
		case 2:
			toolOutputs = append(toolOutputs, lastToolText)
			msg = map[string]any{"content": "只读探测结束"}
		case 3:
			// 确认执行模式：发起 ssh_exec，等待用户点击“允许执行”
			msg = map[string]any{
				"tool_calls": []map[string]any{
					{"id": "c_confirm_exec", "type": "function", "function": map[string]string{"name": "ssh_exec", "arguments": `{"command":"touch /tmp/serval_confirm_pass && echo CONFIRM_PASS","reason":"验证确认模式"}`}},
				},
			}
		case 4:
			toolOutputs = append(toolOutputs, lastToolText)
			msg = map[string]any{"content": "确认模式执行结束"}
		case 5:
			// 自动执行模式：普通命令自动放行，高危 rm -rf 仍应拦截等待拒绝
			msg = map[string]any{
				"tool_calls": []map[string]any{
					{"id": "c_auto_danger", "type": "function", "function": map[string]string{"name": "ssh_exec", "arguments": `{"command":"rm -rf /tmp/serval-danger-test","reason":"高危拦截测试"}`}},
				},
			}
		case 6:
			toolOutputs = append(toolOutputs, lastToolText)
			msg = map[string]any{"content": "高危命令已拦截"}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": msg}},
		})
	}))
	defer ts.Close()

	h := newHarness(t)
	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "gpt-4o"
	h.a.setAIKey("test-sk")
	h.connectDev()

	// 1. 只读观察模式
	h.a.openAI()
	h.a.ai.mode.Set(aiModeObserver)
	h.a.ai.query.Set("observer check")
	h.a.runAIGenerate()
	h.pump("只读观察完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 1 && !h.a.ai.turns[0].running
	})
	if len(toolOutputs) == 0 || !strings.Contains(toolOutputs[0], "只读观察") {
		t.Fatalf("只读观察模式应阻止 ssh_exec，实际=%v", toolOutputs)
	}
	if len(h.a.ai.turns[0].steps) == 0 || len(h.a.ai.turns[0].steps[0].Tools) != 2 || !strings.Contains(h.a.ai.turns[0].steps[0].Tools[0].Output, "module serval") {
		t.Fatalf("只读观察模式下 sftp_read 应成功读取文件内容")
	}

	// 2. 确认执行模式 -> 出现审批卡片 -> 点击允许执行
	h.a.ai.mode.Set(aiModeConfirm)
	h.a.ai.query.Set("confirm check")
	h.a.runAIGenerate()
	h.pump("出现命令执行确认卡片", func() bool {
		return h.a.ai.pendingApproval != nil && h.tt.HasText("允许执行")
	})
	h.click("允许执行")
	h.pump("确认执行完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 2 && !h.a.ai.turns[1].running
	})
	if !strings.Contains(toolOutputs[len(toolOutputs)-1], "CONFIRM_PASS") {
		t.Fatalf("确认执行放行后应收到真实 stdout，实际=%q", toolOutputs[len(toolOutputs)-1])
	}

	// 3. 自动执行模式下的高危命令仍拦截 -> 点击拒绝
	h.a.ai.mode.Set(aiModeAuto)
	h.a.ai.query.Set("danger check")
	h.a.runAIGenerate()
	h.pump("自动模式下高危命令触发拦截卡片", func() bool {
		return h.a.ai.pendingApproval != nil && h.tt.HasText("高危命令拦截确认")
	})
	h.click("拒绝")
	h.pump("高危命令拒绝后完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 3 && !h.a.ai.turns[2].running
	})
	if !strings.Contains(toolOutputs[len(toolOutputs)-1], "拒绝") {
		t.Fatalf("拒绝后应告知模型用户已拒绝，实际=%q", toolOutputs[len(toolOutputs)-1])
	}
}

// TestAIAgentComposerSlashMentionsAndProfiles 测试设置页多服务商独立保存、自动拉取模型、底部厂商模型切换、@ 引用上下文与 / 快捷命令。
func TestAIAgentComposerSlashMentionsAndProfiles(t *testing.T) {
	var seenModel string
	var seenUserPrompt string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if auth != "Bearer sk-ds-1" && auth != "Bearer sk-oai-1" && auth != "Bearer test-sk" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/models" {
			w.Header().Set("Content-Type", "application/json")
			if auth == "Bearer sk-oai-1" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": []map[string]string{
						{"id": "gpt-6.1-terra"},
						{"id": "gpt-5.4"},
						{"id": "gpt-5.4-mini"},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]string{
					{"id": "deepseek-chat"},
					{"id": "deepseek-reasoner"},
					{"id": "text-embedding-3-small"},
				},
			})
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		seenModel, _ = req["model"].(string)
		msgs, _ := req["messages"].([]any)
		for _, m := range msgs {
			mm, _ := m.(map[string]any)
			if mm["role"] == "user" {
				seenUserPrompt, _ = mm["content"].(string)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"content": "ok"}}},
		})
	}))
	defer ts.Close()

	h := newHarness(t)
	h.click("设置")
	h.tt.Frame()
	h.click("AI")
	h.tt.Frame()
	if !h.tt.HasText("尚未添加 AI 提供商") {
		t.Fatalf("未添加提供商时应展示引导提示，界面=%q", h.tt.Texts())
	}

	// 1. 添加 Ollama 后删除并关闭设置再打开：验证删除后绝不会复活
	h.click("+ 添加提供商")
	h.tt.Frame()
	h.click("Ollama")
	h.tt.Frame()
	if len(h.a.settings.AIProfiles) != 1 || h.a.settings.AIProfiles[0].ID != "ollama" {
		t.Fatalf("添加 Ollama 失败: %+v", h.a.settings.AIProfiles)
	}
	h.click("删除 Ollama")
	h.tt.Frame()
	h.click(locales.Done())
	h.tt.Frame()
	if len(h.a.settings.AIProfiles) != 0 {
		t.Fatalf("删除 Ollama 后关闭设置不应复活: %+v", h.a.settings.AIProfiles)
	}

	// 2. 重新打开设置，添加 DeepSeek 并从接口获取模型（不填任何硬编码旧模型）
	h.click("设置")
	h.tt.Frame()
	h.click("AI")
	h.tt.Frame()
	h.click("+ 添加提供商")
	h.tt.Frame()
	h.click("DeepSeek")
	h.tt.Frame()
	if h.a.settingsPanel.aiModel.Peek() != "" {
		t.Fatalf("新建提供商不应预填硬编码默认模型，实际=%q", h.a.settingsPanel.aiModel.Peek())
	}
	h.a.settingsPanel.aiBaseURL.Set(ts.URL)
	h.a.settingsPanel.aiKey.Set("sk-ds-1")
	h.tt.Frame()
	h.click("获取模型")
	h.pump("获取 DeepSeek 模型列表", func() bool {
		return !h.a.settingsPanel.aiFetchBusy.Peek() && len(h.a.settingsPanel.aiModels.Peek()) == 2
	})
	if mods := h.a.settingsPanel.aiModels.Peek(); mods[0] != "deepseek-chat" || mods[1] != "deepseek-reasoner" {
		t.Fatalf("获取并过滤模型列表失败: %+v", mods)
	}

	// 3. 添加 OpenAI：DeepSeek 保持活跃，且 OpenAI 不应残留 DeepSeek 的 Key
	h.click("+ 添加提供商")
	h.tt.Frame()
	h.click("OpenAI")
	h.tt.Frame()
	if h.a.settingsPanel.aiKey.Peek() != "" {
		t.Fatalf("新增 OpenAI 时不应残留上一个服务商的 Key: %q", h.a.settingsPanel.aiKey.Peek())
	}
	if h.a.settings.ActiveAIProfile != "deepseek" {
		t.Fatalf("添加第二个服务商时原活跃服务商应保持活跃，实际=%q", h.a.settings.ActiveAIProfile)
	}
	h.a.settingsPanel.aiBaseURL.Set(ts.URL)
	h.a.settingsPanel.aiKey.Set("sk-oai-1")
	h.tt.Frame()
	h.click("获取模型")
	h.pump("获取 OpenAI 模型列表", func() bool {
		return !h.a.settingsPanel.aiFetchBusy.Peek() && len(h.a.settingsPanel.aiModels.Peek()) == 3
	})
	if h.a.settingsPanel.aiModel.Peek() != "gpt-5.4" {
		t.Fatalf("应优先选用主流模型 gpt-5.4 而非 gpt-6.1-terra，实际=%q", h.a.settingsPanel.aiModel.Peek())
	}
	if h.tt.HasText("默认模型") {
		t.Fatal("已从接口自动获取模型后不应再展示混淆的「默认模型」下拉项")
	}

	// 验证支持多个提供商同时处于活跃状态，并测试关闭/重新启用 OpenAI 开关
	if len(h.a.configuredAIProfiles()) != 2 {
		t.Fatalf("DeepSeek 与 OpenAI 均配置后应同时活跃: %+v", h.a.configuredAIProfiles())
	}
	h.click("启用 OpenAI")
	h.tt.Frame()
	if act := h.a.configuredAIProfiles(); len(act) != 1 || act[0].ID != "deepseek" {
		t.Fatalf("关闭 OpenAI 开关后应仅剩 DeepSeek 活跃: %+v", act)
	}

	h.click(locales.Done())
	h.tt.Frame()
	if len(h.a.settings.AIProfiles) != 2 {
		t.Fatalf("期望保存 2 个提供商卡片，实际=%+v", h.a.settings.AIProfiles)
	}

	// 打开本地终端与 AI 侧栏：此时 OpenAI 已关闭，底部菜单不应出现 OpenAI
	h.click("新建")
	h.tt.Frame()
	h.click("本地终端")
	h.tt.Frame()
	h.a.openAI()
	h.tt.Frame()

	h.click("DeepSeek · deepseek-chat")
	h.tt.Frame()
	if h.tt.HasText("OpenAI") {
		t.Fatalf("未活跃的 OpenAI 不应出现在 AI 面板模型菜单中，界面=%q", h.tt.Texts())
	}
	h.tt.CloseMenu()
	h.tt.Frame()

	// 回到设置重新打开 OpenAI 开关，确认多活跃提供商同时可见
	h.click("设置")
	h.tt.Frame()
	h.click("AI")
	h.tt.Frame()
	h.click("启用 OpenAI")
	h.tt.Frame()
	if act := h.a.configuredAIProfiles(); len(act) != 2 {
		t.Fatalf("重新开启 OpenAI 后应两个提供商同时活跃: %+v", act)
	}
	h.click(locales.Done())
	h.tt.Frame()

	if !h.tt.HasText("DeepSeek · deepseek-chat") {
		t.Fatalf("底部模型切换栏应完整显示当前激活配置，界面=%q", h.tt.Texts())
	}
	btnBox, ok := h.tt.Find("DeepSeek · deepseek-chat")
	if !ok || btnBox.W < 130 {
		t.Fatalf("底部模型切换文字应完整展开不被截断: ok=%v box=%+v", ok, btnBox)
	}

	// 4. 在底部栏打开固定结构的厂商/模型菜单，通过子菜单切换同一厂商的不同模型
	h.click("DeepSeek · deepseek-chat")
	h.tt.Frame()
	if !h.tt.HasText("DeepSeek") || !h.tt.HasText("OpenAI") {
		t.Fatalf("多厂商时顶层菜单应保持固定一致的提供商列表，界面=%q", h.tt.Texts())
	}
	dsMenuBox, ok := h.tt.Find("DeepSeek")
	if !ok {
		t.Fatalf("未找到 DeepSeek 菜单项")
	}
	h.tt.MoveTo(ui.Point{X: dsMenuBox.X + dsMenuBox.W/2, Y: dsMenuBox.Y + dsMenuBox.H/2})
	h.tt.Frame()
	h.click("deepseek-reasoner")
	h.tt.Frame()
	if h.a.activeAIConfig().Model != "deepseek-reasoner" {
		t.Fatalf("切换模型失败: %+v", h.a.activeAIConfig())
	}
	reasonerBox, ok := h.tt.Find("DeepSeek · deepseek-reasoner")
	if !ok || reasonerBox.W <= 150 {
		t.Fatalf("切换后底部模型文字应完整显示 deepseek-reasoner: ok=%v box=%+v", ok, reasonerBox)
	}

	// 5. 在底部栏通过子菜单切换到另一提供商及模型，再切回 DeepSeek
	h.click("DeepSeek · deepseek-reasoner")
	h.tt.Frame()
	oaiMenuBox, ok := h.tt.Find("OpenAI")
	if !ok {
		t.Fatalf("未找到 OpenAI 菜单项")
	}
	h.tt.MoveTo(ui.Point{X: oaiMenuBox.X + oaiMenuBox.W/2, Y: oaiMenuBox.Y + oaiMenuBox.H/2})
	h.tt.Frame()
	if _, ok := h.tt.Find("gpt-5.4"); !ok {
		t.Fatalf("悬停 OpenAI 后未展开子菜单中的 gpt-5.4")
	}
	h.click("gpt-5.4")
	h.tt.Frame()
	if h.a.activeAIConfig().ID != "openai" || h.a.activeAIConfig().Model != "gpt-5.4" {
		t.Fatalf("底部栏切换提供商与模型失败: %+v", h.a.activeAIConfig())
	}
	h.click("OpenAI · gpt-5.4")
	h.tt.Frame()
	dsMenuBox, _ = h.tt.Find("DeepSeek")
	h.tt.MoveTo(ui.Point{X: dsMenuBox.X + dsMenuBox.W/2, Y: dsMenuBox.Y + dsMenuBox.H/2})
	h.tt.Frame()
	h.click("deepseek-reasoner")
	h.tt.Frame()

	// 测试 @ 引用上下文
	h.click("@")
	h.tt.Frame()
	h.click("@主机信息")
	h.tt.Frame()
	if len(h.a.ai.attachedContexts) != 1 || h.a.ai.attachedContexts[0] != "host" {
		t.Fatalf("点击 @主机信息 后应附加 host 上下文: %+v", h.a.ai.attachedContexts)
	}

	// 测试 / 快捷命令执行
	h.click("/")
	h.tt.Frame()
	h.click("/inspect")
	h.pump("斜杠命令执行完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 1 && !h.a.ai.turns[0].running
	})
	if seenModel != "deepseek-reasoner" || !strings.Contains(seenUserPrompt, "[附加主机信息]") {
		t.Fatalf("期望使用切换后的 deepseek-reasoner 且附带主机信息，实际 model=%q prompt=%q", seenModel, seenUserPrompt)
	}

	// /clear 清空对话
	h.a.ai.query.Set("/clear")
	h.a.submitAIInput()
	h.tt.Frame()
	if len(h.a.ai.turns) != 0 {
		t.Fatalf("/clear 后应清空对话轮次: %d", len(h.a.ai.turns))
	}
}

// TestDedupAIProfiles 验证历史版本重复保存的同服务商配置会自动去重合并，保留激活项和密钥。
func TestDedupAIProfiles(t *testing.T) {
	raw := []aiProfile{
		{ID: "ai-1", Name: "OpenAI", BaseURL: "https://api.openai.com/v1", Model: "gpt-4o-mini", APIKey: "sk-oai"},
		{ID: "ai-2", Name: "DeepSeek", BaseURL: "https://api.deepseek.com/v1", Model: "deepseek-chat", APIKey: "sk-ds-old"},
		{ID: "ai-3", Name: "DeepSeek", BaseURL: "https://api.deepseek.com/v1", Model: "deepseek-chat", APIKey: ""},
		{ID: "ai-4", Name: "DeepSeek", BaseURL: "https://api.deepseek.com/v1", Model: "deepseek-reasoner", APIKey: "sk-ds-new", Models: []string{"deepseek-chat", "deepseek-reasoner"}},
	}
	deduped, active := dedupAIProfiles(raw, "ai-4")
	if active != "deepseek" {
		t.Fatalf("active=%q, want deepseek", active)
	}
	if len(deduped) != 2 {
		t.Fatalf("去重后应剩 2 个服务商，实际=%+v", deduped)
	}
	if deduped[0].ID != "openai" || deduped[0].APIKey != "sk-oai" {
		t.Fatalf("OpenAI 记录异常: %+v", deduped[0])
	}
	if deduped[1].ID != "deepseek" || deduped[1].Model != "deepseek-reasoner" || deduped[1].APIKey != "sk-ds-new" || len(deduped[1].Models) != 2 {
		t.Fatalf("DeepSeek 合并记录异常: %+v", deduped[1])
	}
}

func TestGoogleAndMiniMaxProviderPresets(t *testing.T) {
	if got := providerIDFor("Google", ""); got != "google" {
		t.Fatalf("providerIDFor(Google) = %q, want google", got)
	}
	if got := providerIDFor("", "https://generativelanguage.googleapis.com/v1beta/openai"); got != "google" {
		t.Fatalf("providerIDFor(google url) = %q, want google", got)
	}
	if got := providerIDFor("MiniMax", ""); got != "minimax" {
		t.Fatalf("providerIDFor(MiniMax) = %q, want minimax", got)
	}
	for _, u := range []string{"https://api.minimaxi.com/v1", "https://api.minimax.io/v1"} {
		if got := providerIDFor("", u); got != "minimax" {
			t.Fatalf("providerIDFor(%q) = %q, want minimax", u, got)
		}
	}

	h := newHarness(t)
	h.a.openSettings()
	h.pump("打开设置", func() bool { return h.a.settingsPanel.open.Peek() })
	h.click("AI")
	h.tt.Frame()

	for _, want := range []struct {
		name string
		id   string
		url  string
	}{
		{"Google", "google", "https://generativelanguage.googleapis.com/v1beta/openai"},
		{"MiniMax", "minimax", "https://api.minimaxi.com/v1"},
	} {
		h.click("+ 添加提供商")
		h.tt.Frame()
		h.click(want.name)
		h.tt.Frame()
		if h.a.settingsPanel.editingProfileID.Peek() != want.id || h.a.settingsPanel.aiBaseURL.Peek() != want.url {
			t.Fatalf("选择 %s 预设失败: id=%q url=%q", want.name, h.a.settingsPanel.editingProfileID.Peek(), h.a.settingsPanel.aiBaseURL.Peek())
		}
	}
}

func TestAISessionIsolatedPerTab(t *testing.T) {
	req1Started := make(chan struct{})
	req1Release := make(chan struct{})
	var reqCount atomic.Int32

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		n := reqCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			close(req1Started)
			select {
			case <-req1Release:
			case <-r.Context().Done():
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]string{"content": `{"explanation":"tab1 result","command":"uptime"}`}},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": `{"explanation":"tab2 result","command":"whoami"}`}},
			},
		})
	}))
	defer ts.Close()

	h := newHarness(t)
	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "gpt-4o"
	h.a.setAIKey("test-sk")

	tab1 := h.connectDev()
	h.a.openLocalTerminal()
	if len(h.a.tabs) != 2 {
		t.Fatalf("期望打开 2 个标签页，实际=%d", len(h.a.tabs))
	}
	tab2 := h.a.tabs[1]

	// 切回标签 1 打开 AI 与 SFTP 抽屉，并发起异步 AI 请求
	h.a.setActiveTab(0)
	h.a.openAI()
	h.a.toggleFiles()
	h.tt.Frame()
	if !h.a.ai.open.Peek() || !h.a.filesOpen.Peek() {
		t.Fatalf("标签 1 应同时展开 AI 与 SFTP: ai=%v files=%v", h.a.ai.open.Peek(), h.a.filesOpen.Peek())
	}
	h.a.ai.query.Set("question from tab1")
	h.a.runAIGenerate()
	select {
	case <-req1Started:
	case <-time.After(5 * time.Second):
		t.Fatal("标签 1 AI 请求未启动")
	}

	// 新建或切换到标签 2：抽屉开关与会话均独立，默认关闭且不受标签 1 影响
	h.a.setActiveTab(1)
	h.tt.Frame()
	if h.a.ai.open.Peek() || h.a.filesOpen.Peek() || len(h.a.ai.turns) != 0 || h.a.ai.loading {
		t.Fatalf("切换到标签 2 后抽屉开关和会话都应独立: aiOpen=%v filesOpen=%v loading=%v turns=%+v", h.a.ai.open.Peek(), h.a.filesOpen.Peek(), h.a.ai.loading, h.a.ai.turns)
	}

	// 标签 1 后台请求在切走期间完成，结果必须只落入标签 1 的会话而不污染标签 2
	close(req1Release)
	h.pump("标签 1 后台会话完成", func() bool {
		s := h.a.aiSessionForTab(tab1.id)
		return !s.loading && len(s.turns) == 1 && !s.turns[0].running
	})
	if h.a.ai.open.Peek() || len(h.a.ai.turns) != 0 || h.a.ai.command != "" {
		t.Fatalf("标签 1 后台完成不应污染标签 2 当前界面: open=%v turns=%+v cmd=%q", h.a.ai.open.Peek(), h.a.ai.turns, h.a.ai.command)
	}

	// 在标签 2 自己打开 AI 并发起一轮对话
	h.a.openAI()
	h.a.ai.query.Set("question from tab2")
	h.a.runAIGenerate()
	h.pump("标签 2 会话完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 1 && !h.a.ai.turns[0].running
	})
	if h.a.ai.turns[0].query != "question from tab2" || h.a.ai.command != "whoami" {
		t.Fatalf("标签 2 对话内容异常: query=%q cmd=%q", h.a.ai.turns[0].query, h.a.ai.command)
	}

	// 关闭标签 2 的 AI 抽屉，切回标签 1 后标签 1 的 AI、SFTP 与对话依然保持打开
	h.a.toggleAI()
	h.tt.Frame()
	if h.a.ai.open.Peek() {
		t.Fatal("关闭标签 2 的 AI 抽屉后应为关闭状态")
	}

	h.a.setActiveTab(0)
	h.tt.Frame()
	if !h.a.ai.open.Peek() || !h.a.filesOpen.Peek() || len(h.a.ai.turns) != 1 || h.a.ai.turns[0].query != "question from tab1" || h.a.ai.command != "uptime" {
		t.Fatalf("切回标签 1 未恢复标签 1 的抽屉和独立会话: aiOpen=%v filesOpen=%v turns=%+v cmd=%q", h.a.ai.open.Peek(), h.a.filesOpen.Peek(), h.a.ai.turns, h.a.ai.command)
	}

	// 验证再新开一个 SSH 标签页时，不会继承标签 1 已打开的 SFTP / AI 抽屉
	h.a.connect(hosts.Host{ID: "dev2", Name: "dev2", Address: "127.0.0.1", Port: h.server.Addr().Port, User: "tester", Password: testPassword}, nil)
	h.pump("连接第三个 SSH 标签页", func() bool { return len(h.a.tabs) == 3 })
	tab3 := h.a.tabs[2]
	h.tt.Frame()
	if h.a.current() != tab3 || h.a.ai.open.Peek() || h.a.filesOpen.Peek() {
		t.Fatalf("新开的 SSH 标签页不应继承旧标签的 AI/SFTP 展开状态: aiOpen=%v filesOpen=%v", h.a.ai.open.Peek(), h.a.filesOpen.Peek())
	}
	h.a.closeTab(tab3)
	h.a.setActiveTab(0)
	h.tt.Frame()

	h.a.closeTab(tab1)
	h.tt.Frame()
	if h.a.current() != tab2 {
		t.Fatalf("关闭标签 1 后应切到标签 2")
	}
	if h.a.ai.open.Peek() || len(h.a.ai.turns) != 1 || h.a.ai.turns[0].query != "question from tab2" || h.a.ai.command != "whoami" {
		t.Fatalf("关闭标签 1 不应破坏标签 2 的 AI 状态: aiOpen=%v turns=%+v cmd=%q", h.a.ai.open.Peek(), h.a.ai.turns, h.a.ai.command)
	}
}

func TestAIPerTabConversationHistoryAndNewChat(t *testing.T) {
	ts := mockAIServer(t)
	defer ts.Close()

	h := newHarness(t)
	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "gpt-4o"
	h.a.setAIKey("test-sk")

	h.connectDev()
	h.a.openLocalTerminal()
	h.a.setActiveTab(0)
	h.a.openAI()
	h.tt.Frame()

	// 第一条会话
	h.a.ai.query.Set("第一条历史提问")
	h.a.runAIGenerate()
	h.pump("第一条会话完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 1 && !h.a.ai.turns[0].running
	})

	// 点击“新开会话”按钮后当前进入空白会话，且第一条已存入本终端历史
	h.click("新开会话")
	h.tt.Frame()
	if len(h.a.ai.turns) != 0 || len(h.a.ai.convs) != 1 {
		t.Fatalf("新开会话后当前应空白且保留 1 条历史: turns=%d convs=%d", len(h.a.ai.turns), len(h.a.ai.convs))
	}

	// 第二条会话
	h.a.ai.query.Set("第二条历史提问")
	h.a.runAIGenerate()
	h.pump("第二条会话完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 1 && !h.a.ai.turns[0].running
	})

	// 打开历史会话列表应看到 2 条属于当前终端的历史
	h.click("历史会话")
	h.tt.Frame()
	if !h.tt.HasText("本终端历史会话（2）") || !h.tt.HasText("第一条历史提问") || !h.tt.HasText("第二条历史提问") {
		t.Fatalf("历史会话列表未正确显示两条会话: texts=%q", h.tt.Texts())
	}

	// 切换到标签 2：其历史会话应为空，完全隔离
	h.a.setActiveTab(1)
	h.a.openAI()
	h.tt.Frame()
	h.click("历史会话")
	h.tt.Frame()
	if !h.tt.HasText("本终端历史会话（0）") {
		t.Fatalf("标签 2 不应看到标签 1 的历史会话: texts=%q", h.tt.Texts())
	}

	// 切回标签 1，点击第一条历史会话恢复查看，再删除第二条会话
	h.a.setActiveTab(0)
	h.tt.Frame()
	h.click("打开会话 第一条历史提问")
	h.tt.Frame()
	if h.a.ai.showHistory.Peek() || len(h.a.ai.turns) != 1 || h.a.ai.turns[0].query != "第一条历史提问" {
		t.Fatalf("未能切回第一条历史会话: showHistory=%v turns=%+v", h.a.ai.showHistory.Peek(), h.a.ai.turns)
	}

	h.click("历史会话")
	h.tt.Frame()
	secondID := ""
	for _, c := range h.a.ai.convs {
		if c.Title == "第二条历史提问" {
			secondID = c.ID
		}
	}
	if secondID == "" {
		t.Fatal("找不到第二条历史会话 ID")
	}
	h.click("删除会话 " + secondID)
	h.tt.Frame()
	if len(h.a.ai.convs) != 1 || !h.tt.HasText("本终端历史会话（1）") {
		t.Fatalf("删除历史会话后应剩 1 条: convs=%d texts=%q", len(h.a.ai.convs), h.tt.Texts())
	}
}

func TestAIMultilineComposerAndMentionToken(t *testing.T) {
	if _, _, ok := aiMentionToken("user@example.com"); ok {
		t.Fatal("邮箱中间的 @ 不应触发上下文引用浮层")
	}
	if start, needle, ok := aiMentionToken("第一行\n请帮我看下 @sf"); !ok || start != len("第一行\n请帮我看下 ") || needle != "sf" {
		t.Fatalf("多行文本中的 @ 匹配异常: start=%d needle=%q ok=%v", start, needle, ok)
	}

	ts := mockAIServer(t)
	defer ts.Close()

	h := newHarness(t)
	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "gpt-4o"
	h.a.setAIKey("test-sk")
	h.connectDev()

	h.a.openAI()
	h.tt.Frame()

	// Shift+Enter 插入换行而不提交，plain Enter 提交
	h.tt.Type("第一行")
	h.tt.Key(ui.Shift, ui.KeyEnter)
	h.tt.Type("第二行")
	h.tt.Frame()
	if !strings.Contains(h.a.ai.query.Peek(), "\n") || len(h.a.ai.turns) != 0 {
		t.Fatalf("Shift+Enter 应插入换行且不触发发送: query=%q turns=%d", h.a.ai.query.Peek(), len(h.a.ai.turns))
	}
	h.tt.Key(0, ui.KeyEnter)
	h.pump("多行输入 Enter 发送完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 1 && !h.a.ai.turns[0].running
	})
	if h.a.ai.turns[0].query != "第一行\n第二行" {
		t.Fatalf("发送内容应保留换行: %q", h.a.ai.turns[0].query)
	}
}

func TestAIInPlaceRetryCopyAnswerAndNonShellCodeBlock(t *testing.T) {
	var failFirst atomic.Bool
	failFirst.Store(true)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if failFirst.Swap(false) {
			http.Error(w, `{"error":{"message":"temporary upstream error"}}`, http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": "配置示例：\n```json\n{\"port\": 8080}\n```"}},
			},
		})
	}))
	defer ts.Close()

	h := newHarness(t)
	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "gpt-4o"
	h.a.setAIKey("test-sk")
	h.connectDev()

	h.a.openAI()
	h.tt.Frame()
	h.a.ai.query.Set("看看配置")
	h.a.runAIGenerate()
	h.pump("首次失败完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 1 && h.a.ai.turns[0].err != ""
	})

	// 点击重试应原地复用第 1 轮，而不是追加重复气泡
	h.click("重试")
	h.pump("原地重试成功", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 1 && !h.a.ai.turns[0].running && h.a.ai.turns[0].err == ""
	})
	if len(h.a.ai.turns) != 1 {
		t.Fatalf("原地重试不应产生重复气泡: turns=%d", len(h.a.ai.turns))
	}
	// 非 shell 代码块应显示“复制代码”而不显示“填入终端（需确认）”
	if !h.tt.HasText("复制代码") || h.tt.HasText("填入终端（需确认）") {
		t.Fatalf("json 代码块不应出现填入终端按钮: texts=%q", h.tt.Texts())
	}
	if !h.tt.HasText("复制回答") {
		t.Fatalf("完成后应显示复制回答按钮: texts=%q", h.tt.Texts())
	}
}

func TestAIEmptyStateMigrationAndPersistence(t *testing.T) {
	h := newHarness(t)
	// 空状态打开 AI 并输入内容
	h.a.openAI()
	h.tt.Frame()
	h.a.ai.query.Set("待迁移的问题")
	h.a.ai.mode.Set(aiModeConfirm)
	_ = h.a.saveLocal(deviceSettings{AIWidth: 510, AIMode: uint8(aiModeConfirm)})

	// 打开首个本地终端标签页，空状态会话应自动迁移到该标签页
	h.a.openLocalTerminal()
	h.tt.Frame()
	if !h.a.ai.open.Peek() || h.a.ai.query.Peek() != "待迁移的问题" {
		t.Fatalf("空状态 AI 会话未迁移到新打开的标签页: open=%v query=%q", h.a.ai.open.Peek(), h.a.ai.query.Peek())
	}

	// 验证 loadLocal 能恢复 AIWidth 和 AIMode
	h.a.aiWidth.Set(0)
	h.a.ai.mode.Set(aiModeAuto)
	h.a.loadLocal()
	if h.a.aiWidth.Peek() != 510 || h.a.ai.mode.Peek() != aiModeConfirm {
		t.Fatalf("loadLocal 应恢复 aiWidth 和 ai.mode: width=%v mode=%v", h.a.aiWidth.Peek(), h.a.ai.mode.Peek())
	}
}

func TestAIProductionApprovalAndHistoryCompression(t *testing.T) {
	// 验证历史工具输出压缩
	longOut := strings.Repeat("log-line-", 120)
	msgs := []ai.Message{
		{Role: "user", Content: "q1"},
		{Role: "tool", Content: longOut},
		{Role: "assistant", Content: "a1"},
		{Role: "user", Content: "q2"},
		{Role: "assistant", Content: "a2"},
		{Role: "user", Content: "q3"},
		{Role: "assistant", Content: "a3"},
		{Role: "tool", Content: longOut},
		{Role: "assistant", Content: "a4"},
	}
	comp := compressChatHistory(msgs)
	if !strings.Contains(comp[1].Content, "早期工具输出已摘要折叠") {
		t.Fatalf("早期 tool 消息应被摘要折叠: %q", comp[1].Content)
	}
	if comp[7].Content != longOut {
		t.Fatalf("最近 6 条内的 tool 消息应保持完整")
	}

	// 验证生产环境自动执行模式下：只读命令放行、变更命令拦截确认
	h := newHarness(t)
	h.connectDev()
	tab := h.a.current()
	prodHost := tab.host
	prodHost.Production = true
	_ = h.a.apply(hostChange(prodHost))
	tab.host.Production = true
	h.a.openAI()
	h.tt.Frame()
	snap := snapshotFromTab(tab)
	if !snap.production || ai.IsReadOnlyProbeCommand("touch /tmp/serval_prod_test") {
		t.Fatalf("前置条件异常: snap.production=%v IsReadOnly=%v", snap.production, ai.IsReadOnlyProbeCommand("touch /tmp/serval_prod_test"))
	}

	// 只读探测命令（uname -s）在生产环境自动模式下无需人工弹窗确认即可执行
	roDone := make(chan struct {
		out   string
		isErr bool
	}, 1)
	go func() {
		o, e := h.a.executeAgentTool(context.Background(), h.a.ai.convID, h.a.ai.reqSeq, snap, aiModeAuto, nil, ai.ToolCall{
			ID:       "t1",
			Function: ai.ToolCallFunction{Name: "ssh_exec", Arguments: `{"command":"uname -s"}`},
		})
		roDone <- struct {
			out   string
			isErr bool
		}{o, e}
	}()
	var roRes struct {
		out   string
		isErr bool
	}
	h.pump("等待只读命令执行完成", func() bool {
		select {
		case roRes = <-roDone:
			return true
		default:
			return false
		}
	})
	if roRes.isErr || !strings.Contains(roRes.out, "exit_code: 0") {
		t.Fatalf("生产环境只读探测命令应自动放行: isErr=%v out=%q", roRes.isErr, roRes.out)
	}
	if h.a.ai.pendingApproval != nil {
		t.Fatalf("只读探测命令不应触发确认卡片")
	}

	// 非只读变更命令在生产环境自动模式下必须触发确认卡片，拒绝后返回用户拒绝
	done := make(chan string, 1)
	go func() {
		o, _ := h.a.executeAgentTool(context.Background(), h.a.ai.convID, h.a.ai.reqSeq, snap, aiModeAuto, nil, ai.ToolCall{
			ID:       "t2",
			Function: ai.ToolCallFunction{Name: "ssh_exec", Arguments: `{"command":"touch /tmp/serval_prod_test","reason":"测试变更"}`},
		})
		done <- o
	}()
	earlyOut := ""
	h.pump("等待生产环境确认卡片出现", func() bool {
		select {
		case earlyOut = <-done:
			return true
		default:
			return h.a.ai.pendingApproval != nil
		}
	})
	if earlyOut != "" {
		t.Fatalf("生产环境变更命令未触发确认卡片而是直接返回: %q", earlyOut)
	}
	if !h.a.ai.pendingApproval.production || !h.tt.HasText("生产环境命令确认") {
		t.Fatalf("确认卡片应标记并渲染为生产环境确认，texts=%q", h.tt.Texts())
	}
	h.a.resolveAgentApproval(h.a.ai.pendingApproval, aiApprovalDecision{})
	if got := <-done; !strings.Contains(got, "用户拒绝") {
		t.Fatalf("拒绝后应返回拒绝提示: %q", got)
	}
}

// TestAISlashAndMentionRowsLeftAligned 验证 / 快捷指令与 @ 上下文引用弹窗中的每一行均为左对齐，不随描述长度居中偏移。
func TestAISlashAndMentionRowsLeftAligned(t *testing.T) {
	h := newHarness(t)
	h.tt.Frame()

	h.a.openAI()
	h.a.ai.showSlash.Set(true)
	h.tt.Frame()

	inspectCmd, ok := h.tt.Find("/inspect")
	if !ok {
		t.Fatalf("未找到 /inspect 快捷指令: %q", h.tt.Texts())
	}
	newCmd, ok := h.tt.Find("/new")
	if !ok {
		t.Fatalf("未找到 /new 快捷指令: %q", h.tt.Texts())
	}
	if abs := inspectCmd.X - newCmd.X; abs < -1 || abs > 1 {
		t.Fatalf("快捷指令行未左对齐: /inspect.X=%.1f, /new.X=%.1f", inspectCmd.X, newCmd.X)
	}

	h.a.ai.showSlash.Set(false)
	h.a.ai.showMentions.Set(true)
	h.tt.Frame()

	if len(aiMentionOptions) >= 2 {
		m0, ok0 := h.tt.Find("@" + aiMentionOptions[0].Label)
		m1, ok1 := h.tt.Find("@" + aiMentionOptions[1].Label)
		if !ok0 || !ok1 {
			t.Fatalf("未找到 @ 引用选项: %q", h.tt.Texts())
		}
		if abs := m0.X - m1.X; abs < -1 || abs > 1 {
			t.Fatalf("@ 引用行未左对齐: %s.X=%.1f, %s.X=%.1f", aiMentionOptions[0].Label, m0.X, aiMentionOptions[1].Label, m1.X)
		}
	}
}

func TestFriendlyAIErrorMapping(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"deadline", context.DeadlineExceeded, "超时"},
		{"ai_timeout", ai.ErrTimeout, "超时"},
		{"stream_interrupted", ai.ErrStreamInterrupted, "连接中途断开"},
		{"invalid_response", ai.ErrInvalidResponse, "无法解析的数据格式"},
		{"api_400_detail", &ai.APIError{StatusCode: 400, Message: "Function call is missing a thought_signature"}, "Function call is missing a thought_signature"},
		{"dns", &net.DNSError{Err: "no such host", Name: "api.example.com"}, "域名"},
		{"refused", syscall.ECONNREFUSED, "拒绝连接"},
	}
	for _, tc := range cases {
		got := friendlyAIError(tc.err)
		if !strings.Contains(got, tc.want) {
			t.Errorf("%s: friendlyAIError(%v) = %q, want substring %q", tc.name, tc.err, got, tc.want)
		}
	}
}

func TestAIAgentApprovalCanceledResetsToolStatus(t *testing.T) {
	h := newHarness(t)
	h.connectDev()
	h.a.openAI()
	h.tt.Frame()

	snap := snapshotFromTab(h.a.current())
	toolRec := &aiToolRecord{
		ID:      "t-cancel",
		Name:    "ssh_exec",
		Summary: "$ touch /tmp/x",
		Status:  toolRunning,
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() {
		dec, _ := h.a.requestAgentApproval(ctx, snap.tabID, h.a.ai.convID, h.a.ai.reqSeq, toolRec, approvalExec, "touch /tmp/x", "测试取消", "dev", "", "", "touch", false, true)
		done <- dec.approved
	}()

	h.pump("等待审批卡片出现", func() bool {
		return h.a.ai.pendingApproval != nil && toolRec.Status == toolWaitingApproval
	})

	cancel()
	<-done
	h.pump("等待取消后状态重置", func() bool {
		return h.a.ai.pendingApproval == nil && toolRec.Status != toolWaitingApproval
	})
	if toolRec.Status == toolWaitingApproval {
		t.Fatalf("取消后 toolRec.Status 不应停留在待确认")
	}
}

func TestFormatExecResultUTF8AndNullSanitization(t *testing.T) {
	longChinese := strings.Repeat("中文日志测试输出", 1000) + "\x00\xff\xfe"
	out := formatExecResult(sshconn.ExecResult{
		ExitCode: 0,
		Stdout:   longChinese,
	})
	if strings.ContainsRune(out, '\x00') {
		t.Fatal("formatExecResult 不应保留 NUL 字节")
	}
	if !utf8.ValidString(out) {
		t.Fatal("formatExecResult 截断后必须保持合法 UTF-8")
	}
}

func TestAIConversationHistoryPersistsAcrossRestart(t *testing.T) {
	var sawPriorInFollowUp atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		msgs, _ := req["messages"].([]any)
		var lastUser string
		var sawDiskQuestion bool
		for _, m := range msgs {
			mm, _ := m.(map[string]any)
			if mm["role"] == "user" {
				ct, _ := mm["content"].(string)
				lastUser = ct
				if strings.Contains(ct, "检查磁盘空间") {
					sawDiskQuestion = true
				}
			}
		}
		if strings.Contains(lastUser, "继续") && sawDiskQuestion {
			sawPriorInFollowUp.Store(true)
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": "排查结果正常。\n```bash\ndf -h\n```"}},
			},
		})
	}))
	defer ts.Close()

	h := newHarness(t)
	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "gpt-4o"
	h.a.setAIKey("test-sk")
	h.connectDev()

	h.a.openAI()
	h.tt.Frame()

	// 1. 第一条会话 + 重命名
	h.a.ai.query.Set("检查磁盘空间")
	h.a.runAIGenerate()
	h.pump("第一条会话完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 1 && !h.a.ai.turns[0].running
	})
	firstID := h.a.ai.convID
	if firstID == "" {
		t.Fatal("第一条会话应生成持久化 convID")
	}
	h.click("历史会话")
	h.tt.Frame()
	h.click("重命名会话 " + firstID)
	h.tt.Frame()
	h.a.ai.renameConvDraft.Set("磁盘排查记录")
	h.click("保存")
	h.tt.Frame()

	// 2. 新开会话并发送第二条会话
	h.click("新建会话")
	h.tt.Frame()
	h.a.ai.query.Set("查看监听端口")
	h.a.runAIGenerate()
	h.pump("第二条会话完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 1 && !h.a.ai.turns[0].running
	})

	// 3. 验证写入磁盘 vault.json 且密文不包含明文历史
	if h.vaultFileContains("检查磁盘空间") || h.vaultFileContains("磁盘排查记录") {
		t.Fatal("AI 对话历史不应以明文出现在 vault.json 中")
	}

	// 4. 模拟关闭程序并重启（reopen 会重新打开 vault.json 并清零内存状态）
	h.reopen()
	if err := h.a.vault.Unlock(masterPassword); err != nil {
		t.Fatal(err)
	}
	h.a.reload()
	h.tt.Frame()
	if len(h.a.tabs) == 0 {
		h.a.connect(h.host("dev"), nil)
	}
	h.pump("等待恢复 dev 会话", func() bool {
		return h.a.current() != nil && h.a.current().client != nil
	})

	h.a.openAI()
	h.tt.Frame()
	if !h.tt.HasText("最近会话") || !h.tt.HasText("磁盘排查记录") {
		t.Fatalf("重启后欢迎页应显示最近会话与重命名标题，texts=%q", h.tt.Texts())
	}

	h.click("历史会话")
	h.tt.Frame()
	if !h.tt.HasText("本终端历史会话（2）") || !h.tt.HasText("磁盘排查记录") || !h.tt.HasText("查看监听端口") {
		t.Fatalf("重启后历史列表应恢复 2 条会话，texts=%q", h.tt.Texts())
	}

	// 5. 打开重命名的历史会话并继续追问，验证上下文消息已恢复
	h.click("打开会话 磁盘排查记录")
	h.tt.Frame()
	if len(h.a.ai.turns) != 1 || h.a.ai.turns[0].query != "检查磁盘空间" || h.a.ai.command != "df -h" {
		t.Fatalf("未能完整恢复历史会话内容: turns=%+v cmd=%q", h.a.ai.turns, h.a.ai.command)
	}

	h.a.ai.query.Set("继续")
	h.a.runAIGenerate()
	h.pump("恢复历史后追问完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 2 && !h.a.ai.turns[1].running
	})
	if !sawPriorInFollowUp.Load() {
		t.Fatal("重启恢复的历史会话在追问时未带上先前的对话上下文")
	}

	// 6. 新开本地终端，其历史与 dev 主机隔离
	h.a.openLocalTerminal()
	h.a.openAI()
	h.tt.Frame()
	h.click("历史会话")
	h.tt.Frame()
	if !h.tt.HasText("本终端历史会话（0）") {
		t.Fatalf("本地终端不应混入 dev 主机的历史会话: texts=%q", h.tt.Texts())
	}

	// 7. 切回 dev 删除第一条历史后再次重启，验证墓碑删除持久化
	h.a.setActiveTab(0)
	h.tt.Frame()
	h.click("历史会话")
	h.tt.Frame()
	h.click("删除会话 " + firstID)
	h.tt.Frame()

	h.reopen()
	if err := h.a.vault.Unlock(masterPassword); err != nil {
		t.Fatal(err)
	}
	h.a.reload()
	h.tt.Frame()
	if len(h.a.tabs) == 0 {
		h.a.connect(h.host("dev"), nil)
	}
	h.pump("等待恢复 dev 会话", func() bool {
		return h.a.current() != nil && h.a.current().client != nil
	})
	h.a.openAI()
	h.tt.Frame()
	h.click("历史会话")
	h.tt.Frame()
	if !h.tt.HasText("本终端历史会话（1）") || h.tt.HasText("磁盘排查记录") || !h.tt.HasText("查看监听端口") {
		t.Fatalf("删除历史并重启后应仅剩 1 条会话，texts=%q", h.tt.Texts())
	}

	// 8. 锁定保险库应清空内存中的历史记录
	h.a.lockVault()
	if len(h.a.aiChats) != 0 || len(h.a.ai.convs) != 0 {
		t.Fatalf("lockVault 后应清空内存中的 AI 历史: aiChats=%d convs=%d", len(h.a.aiChats), len(h.a.ai.convs))
	}
}

func TestAIApprovalCardLongCommandScrolls(t *testing.T) {
	h := newHarness(t)
	h.a.openLocalTerminal()
	h.a.openAI()
	h.tt.Resize(1200, 760)

	var b strings.Builder
	b.WriteString("cat > /root/script.sh <<'SCRIPT'\n#!/bin/bash\n")
	for i := 1; i <= 58; i++ {
		fmt.Fprintf(&b, "echo 'line %02d: checking traffic threshold and service health'\n", i)
	}
	b.WriteString("SCRIPT")
	longCmd := b.String()

	ap := &aiApproval{
		seq:       1,
		command:   longCmd,
		reason:    "写入长脚本并验证",
		target:    "root@10.0.0.1",
		dangerous: true,
		answer:    make(chan aiApprovalDecision, 1),
	}
	h.a.ai.setPendingApproval(ap)
	h.tt.Frame()
	h.tt.Frame()

	if !h.tt.HasText("高危命令拦截确认") {
		t.Fatalf("应渲染高危命令拦截确认卡片: %q", h.tt.Texts())
	}
	for _, label := range []string{"拒绝", "允许执行"} {
		box, ok := h.tt.Find(label)
		if !ok {
			t.Fatalf("缺少审批按钮 %q: %q", label, h.tt.Texts())
		}
		if box.Y < 0 || box.Y+box.H > 760 || box.H <= 0 {
			t.Fatalf("长命令审批按钮 %q 超出视口: %+v", label, box)
		}
	}
	if ap.scroll.MaxY() <= 0 {
		t.Fatalf("长命令预览应可垂直滚动，实际 MaxY=%v", ap.scroll.MaxY())
	}

	reasonBox, ok := h.tt.Find("写入长脚本并验证")
	if !ok {
		t.Fatalf("未找到审批原因文本")
	}
	denyBox, _ := h.tt.Find("拒绝")
	scrollX := reasonBox.X + 40
	scrollY := (reasonBox.Y + reasonBox.H + denyBox.Y) / 2
	h.tt.Scroll(ui.Point{X: scrollX, Y: scrollY}, 0, 400)
	h.tt.Frame()
	if ap.scroll.Y() <= 0 {
		t.Fatalf("滚动长命令预览后 Y 应大于 0，实际 Y=%v (MaxY=%v)", ap.scroll.Y(), ap.scroll.MaxY())
	}

	// 矮窗口下按钮依然保持在视口内且命令区域可滚动
	h.tt.Resize(960, 440)
	h.tt.Frame()
	for _, label := range []string{"拒绝", "允许执行"} {
		box, ok := h.tt.Find(label)
		if !ok {
			t.Fatalf("矮窗口下缺少审批按钮 %q", label)
		}
		if box.Y < 0 || box.Y+box.H > 440 || box.H <= 0 {
			t.Fatalf("矮窗口下长命令审批按钮 %q 超出视口: %+v", label, box)
		}
	}
	if ap.scroll.MaxY() <= 0 {
		t.Fatalf("矮窗口下长命令预览应可垂直滚动，实际 MaxY=%v", ap.scroll.MaxY())
	}

	h.click("拒绝")
	h.tt.Frame()
	if got := <-ap.answer; got.approved {
		t.Fatal("点击拒绝后应返回 approved=false")
	}
	if h.a.ai.pendingApproval != nil {
		t.Fatal("处理审批后应清空 pendingApproval")
	}

	// 短命令不应产生多余滚动条
	shortAp := &aiApproval{
		seq:       2,
		command:   "rm -rf /tmp/demo",
		reason:    "清理临时目录",
		target:    "root@10.0.0.1",
		dangerous: true,
		answer:    make(chan aiApprovalDecision, 1),
	}
	h.a.ai.setPendingApproval(shortAp)
	h.tt.Frame()
	if shortAp.scroll.MaxY() != 0 {
		t.Fatalf("短命令不应产生滚动条，实际 MaxY=%v", shortAp.scroll.MaxY())
	}
}

func TestAIAgentSFTPWriteEditDiffApproval(t *testing.T) {
	workDir := t.TempDir()
	confPath := filepath.Join(workDir, "app.conf")
	if err := os.WriteFile(confPath, []byte("port=8080\nmode=dev\n"), 0644); err != nil {
		t.Fatal(err)
	}

	step := 0
	var toolOutputs []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []ai.Message `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		for _, m := range req.Messages {
			if m.Role == "tool" {
				toolOutputs = append(toolOutputs, m.Content)
			}
		}
		step++
		w.Header().Set("Content-Type", "application/json")
		switch step {
		case 1:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"id":   "call_edit",
							"type": "function",
							"function": map[string]string{
								"name":      "sftp_edit",
								"arguments": fmt.Sprintf(`{"path":%q,"old_text":"mode=dev","new_text":"mode=prod","reason":"切换生产配置"}`, confPath),
							},
						}},
					},
				}},
			})
		case 2:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"id":   "call_write",
							"type": "function",
							"function": map[string]string{
								"name":      "sftp_write",
								"arguments": fmt.Sprintf(`{"path":%q,"content":"#!/bin/sh\necho ok\n","reason":"创建健康检查脚本","mode":"0755"}`, filepath.Join(workDir, "health.sh")),
							},
						}},
					},
				}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{"role": "assistant", "content": "已完成文件编辑与新建。"},
				}},
			})
		}
	}))
	defer ts.Close()

	h := newHarness(t)
	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "gpt-4o"
	h.a.setAIKey("test-sk")
	h.a.openLocalTerminal()
	h.a.openAI()
	h.a.ai.mode.Set(aiModeAuto)
	h.a.ai.query.Set("修改配置并新建健康检查脚本")
	h.a.runAIGenerate()

	// 覆写已有文件即使在自动模式下也会弹出 Diff 审批卡片
	h.pump("等待 Diff 审批卡片", func() bool {
		return h.a.ai.pendingApproval != nil && h.tt.HasText("修改文件确认") && h.tt.HasText("允许写入")
	})
	if !strings.Contains(h.a.ai.pendingApproval.diff, "-mode=dev") || !strings.Contains(h.a.ai.pendingApproval.diff, "+mode=prod") {
		t.Fatalf("期望审批卡片包含 Unified Diff，实际=%q", h.a.ai.pendingApproval.diff)
	}
	h.click("允许写入")
	h.pump("等待全部工具完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 1 && !h.a.ai.turns[0].running
	})

	gotConf, err := os.ReadFile(confPath)
	if err != nil || string(gotConf) != "port=8080\nmode=prod\n" {
		t.Fatalf("sftp_edit 未生效: err=%v content=%q", err, string(gotConf))
	}
	gotScript, err := os.ReadFile(filepath.Join(workDir, "health.sh"))
	if err != nil || !strings.Contains(string(gotScript), "echo ok") {
		t.Fatalf("sftp_write 新建文件未生效: err=%v content=%q", err, string(gotScript))
	}
	_ = toolOutputs
}

func TestAIAgentApprovalEditAndSessionAllow(t *testing.T) {
	dir := t.TempDir()
	var seenOutputs []string
	step := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []ai.Message `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		for _, m := range req.Messages {
			if m.Role == "tool" {
				seenOutputs = append(seenOutputs, m.Content)
			}
		}
		step++
		w.Header().Set("Content-Type", "application/json")
		switch step {
		case 1:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"id":   "c1",
							"type": "function",
							"function": map[string]string{
								"name":      "ssh_exec",
								"arguments": fmt.Sprintf(`{"command":"touch %s/orig","reason":"测试编辑与会话授权"}`, dir),
							},
						}},
					},
				}},
			})
		case 2:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"id":   "c2",
							"type": "function",
							"function": map[string]string{
								"name":      "ssh_exec",
								"arguments": fmt.Sprintf(`{"command":"touch %s/second","reason":"验证会话级授权免审批"}`, dir),
							},
						}},
					},
				}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{"role": "assistant", "content": "ok"},
				}},
			})
		}
	}))
	defer ts.Close()

	h := newHarness(t)
	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "gpt-4o"
	h.a.setAIKey("test-sk")
	h.a.openLocalTerminal()
	h.a.openAI()
	h.a.ai.mode.Set(aiModeConfirm)
	h.a.ai.query.Set("run confirm")
	h.a.runAIGenerate()

	h.pump("出现确认卡片", func() bool {
		return h.a.ai.pendingApproval != nil && h.tt.HasText("本会话允许 touch")
	})
	h.click("编辑")
	h.tt.Frame()
	h.a.ai.pendingApproval.commandSig.Set("touch " + dir + "/edited")
	h.click("本会话允许 touch")

	h.pump("第二次 touch 应免审批自动完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 1 && !h.a.ai.turns[0].running
	})
	if _, err := os.Stat(filepath.Join(dir, "edited")); err != nil {
		t.Fatalf("期望执行编辑后的命令，edited 文件不存在: %v（seenOutputs=%q）", err, seenOutputs)
	}
	if _, err := os.Stat(filepath.Join(dir, "second")); err != nil {
		t.Fatalf("期望会话授权后第二次同类命令自动执行，second 文件不存在: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "orig")); !os.IsNotExist(err) {
		t.Fatalf("原命令不应执行，orig 文件不应存在: err=%v", err)
	}
}

// TestSSHExecReadOnlyProbeAutoPassInConfirmMode 验证非生产主机上、确认模式下
// 纯只读探针命令（含多行简单命令组合）自动放行、不再逐条弹窗；
// 写操作仍走审批由 TestAIAgentApprovalEditAndSessionAllow 及模式矩阵测试覆盖。
func TestSSHExecReadOnlyProbeAutoPassInConfirmMode(t *testing.T) {
	h := newHarness(t)
	h.connectDev()
	tab := h.a.current()
	h.a.openAI()
	h.tt.Frame()
	snap := snapshotFromTab(tab)
	if snap.production {
		t.Fatal("前置条件异常：dev 主机不应为生产环境")
	}
	done := make(chan struct {
		out   string
		isErr bool
	}, 1)
	go func() {
		o, e := h.a.executeAgentTool(context.Background(), h.a.ai.convID, h.a.ai.reqSeq, snap, aiModeConfirm, nil, ai.ToolCall{
			ID:       "readonly_autopass",
			Function: ai.ToolCallFunction{Name: "ssh_exec", Arguments: `{"command":"uname -s; free -h | head -2","reason":"只读探针巡检"}`},
		})
		done <- struct {
			out   string
			isErr bool
		}{o, e}
	}()
	var res struct {
		out   string
		isErr bool
	}
	var sawApproval atomic.Bool
	h.pump("只读探针自动放行完成", func() bool {
		if h.a.ai.pendingApproval != nil {
			sawApproval.Store(true)
		}
		select {
		case res = <-done:
			return true
		default:
			return false
		}
	})
	if sawApproval.Load() {
		t.Fatalf("确认模式下纯只读探针命令不应触发审批卡片，out=%q", res.out)
	}
	if res.isErr || !strings.Contains(res.out, "exit_code: 0") {
		t.Fatalf("只读探针命令应自动执行成功: isErr=%v out=%q", res.isErr, res.out)
	}
}

func TestAIAgentStopPreservesContextAndVaultQuota(t *testing.T) {
	h := newHarness(t)
	h.a.openLocalTerminal()
	h.a.openAI()

	// 1. 验证单作用域最多保留 15 条、总计最多 60 条 AI 会话
	for i := 0; i < 20; i++ {
		c := &aiConversation{
			ID:        fmt.Sprintf("conv-%02d", i),
			Title:     fmt.Sprintf("会话 %02d", i),
			CreatedAt: time.Now().Add(time.Duration(i) * time.Minute),
			UpdatedAt: time.Now().Add(time.Duration(i) * time.Minute),
			Turns:     []aiTurn{{query: "q", explanation: "a"}},
		}
		h.a.persistAIConversation(h.a.currentAITabID(), c)
	}
	if len(h.a.aiChats) != 15 {
		t.Fatalf("单作用域超过 15 条后应自动裁剪为 15 条，实际=%d", len(h.a.aiChats))
	}

	// 2. 验证中途点击停止会保留已完成的工具历史到 ChatHistory
	step := 0
	var sawHistoryAfterStop bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []ai.Message `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		step++
		w.Header().Set("Content-Type", "application/json")
		if step == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"id":       "stop_t1",
							"type":     "function",
							"function": map[string]string{"name": "host_info", "arguments": "{}"},
						}},
					},
				}},
			})
			return
		}
		if step == 2 {
			// 阻塞等待用户点击停止
			<-r.Context().Done()
			return
		}
		for _, m := range req.Messages {
			if m.Role == "tool" && strings.Contains(m.Content, `"is_local": true`) {
				sawHistoryAfterStop = true
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{"role": "assistant", "content": "已衔接上下文。"},
			}},
		})
	}))
	defer ts.Close()

	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "gpt-4o"
	h.a.setAIKey("test-sk")
	h.a.newAIConversation()
	h.a.ai.query.Set("先查主机再继续")
	h.a.runAIGenerate()

	h.pump("等待第一步 host_info 完成", func() bool {
		return len(h.a.ai.turns) == 1 && len(h.a.ai.turns[0].steps) > 0 && len(h.a.ai.turns[0].steps[0].Tools) > 0 && h.a.ai.turns[0].steps[0].Tools[0].Status == toolDone
	})
	h.a.stopAIRequest()
	h.pump("停止后历史上下文应保留 host_info", func() bool {
		for _, m := range h.a.ai.chatHistory {
			if m.Role == "tool" {
				return true
			}
		}
		return false
	})

	h.a.ai.query.Set("继续")
	h.a.runAIGenerate()
	h.pump("追问完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 2 && !h.a.ai.turns[1].running
	})
	if !sawHistoryAfterStop {
		t.Fatal("停止后再次追问应携带之前已完成的工具调用结果")
	}
}

func TestAIAgentRemoteCWDAndSecretRedaction(t *testing.T) {
	if got := wrapRemoteCommandWithDir("ls -la", "/var/www/app's"); got != `cd '/var/www/app'\''s' && ls -la` {
		t.Fatalf("unexpected wrapped remote cmd: %q", got)
	}
	h := newHarness(t)
	h.a.openLocalTerminal()
	h.a.lastCopiedText = "TOKEN=sk-proj-1234567890abcdef1234567890"
	_, block := h.a.buildAttachedContextBlock(h.a.captureAISessionSnapshot(), []string{"clipboard"}, "")
	if strings.Contains(block, "sk-proj-1234567890abcdef1234567890") {
		t.Fatalf("默认开启脱敏时不应把原始 API Key 发给模型: %q", block)
	}
}

func TestAIChatShardStorageMigrationAndOptionalSync(t *testing.T) {
	h := newHarness(t)
	h.a.openLocalTerminal()
	h.a.openAI()

	// 1. 验证 AI 对话保存在独立加密分片 aichat.vault.json 中，主 vault.json 不含 aichat 记录
	c1 := &aiConversation{
		ID:        "shard-conv-1",
		Title:     "分片存储测试",
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
		Turns:     []aiTurn{{query: "ping", explanation: "pong"}},
	}
	h.a.persistAIConversation(h.a.currentAITabID(), c1)
	shardPath := filepath.Join(h.dir, "aichat.vault.json")
	rawShard, err := os.ReadFile(shardPath)
	if err != nil {
		t.Fatalf("期望生成独立加密分片 aichat.vault.json: %v", err)
	}
	if strings.Contains(string(rawShard), "分片存储测试") {
		t.Fatal("aichat.vault.json 不应包含明文会话标题")
	}
	if recs, _ := h.a.vault.List(kindAIChat); len(recs) != 0 {
		t.Fatalf("主 vault.json 不应再保存 aichat 记录，实际=%d", len(recs))
	}

	// 2. 模拟旧版 vault.json 中遗留的 aichat 记录，reload 时应自动迁移至分片并从主库清理
	legacyRec := aiChatRecord{
		ID:        "legacy-conv-1",
		Scope:     "local",
		Title:     "旧版遗留会话",
		CreatedAt: time.Now().Add(-time.Hour),
		UpdatedAt: time.Now().Add(-time.Hour),
		Turns:     []aiSavedTurn{{Query: "old q", Explanation: "old a"}},
	}
	if err := h.a.vault.Apply([]vault.Change{aiChatChange(legacyRec)}); err != nil {
		t.Fatal(err)
	}
	h.a.reload()
	if recs, _ := h.a.vault.List(kindAIChat); len(recs) != 0 {
		t.Fatalf("reload 后旧版 aichat 记录应已从主库清理，实际=%d", len(recs))
	}
	if !slices.ContainsFunc(h.a.aiChats, func(r aiChatRecord) bool { return r.ID == "legacy-conv-1" }) {
		t.Fatalf("reload 后旧版记录应已迁移至分片并加载到内存: %+v", h.a.aiChats)
	}

	// 3. 验证 SyncAIChats 默认关闭时不导出 aichat.vault.json 到同步文件夹；开启后自动导出并可合并
	syncDir := t.TempDir()
	if err := h.a.setSyncDir(syncDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(syncDir, "aichat.vault.json")); !os.IsNotExist(err) {
		t.Fatalf("默认关闭同步 AI 会话时不应导出 aichat.vault.json，stat err=%v", err)
	}

	nextLocal := h.a.local
	nextLocal.SyncAIChats = true
	if err := h.a.saveLocal(nextLocal); err != nil {
		t.Fatal(err)
	}
	h.a.exportSyncDir()
	if _, err := os.Stat(filepath.Join(syncDir, "aichat.vault.json")); err != nil {
		t.Fatalf("开启 SyncAIChats 后应导出 aichat.vault.json: %v", err)
	}

	// 4. 验证 aiChatSyncURL 推导与 syncAIChatShard 合并逻辑（WebDAV/S3 通用路径）
	if u, err := aiChatSyncURL("https://dav.example.com/remote.php/dav/files/u/serval/vault.json"); err != nil || !strings.HasSuffix(u, "/serval/aichat.vault.json") {
		t.Fatalf("unexpected WebDAV aiChatSyncURL: %q err=%v", u, err)
	}
	if u, err := aiChatSyncURL("s3://mybucket/serval/vault.json?region=us-east-1"); err != nil || !strings.Contains(u, "/serval/aichat.vault.json") {
		t.Fatalf("unexpected S3 aiChatSyncURL: %q err=%v", u, err)
	}

	// 模拟远端分片同步（memoryRemote）
	remoteMap := map[string][]byte{}
	aiRemote := &memSyncRemote{files: remoteMap, key: "aichat.vault.json"}
	if err := syncAIChatShard(context.Background(), h.a.aiVault, aiRemote); err != nil {
		t.Fatalf("syncAIChatShard upload failed: %v", err)
	}
	if len(remoteMap["aichat.vault.json"]) == 0 {
		t.Fatal("expected aichat.vault.json uploaded to remote")
	}

	// 5. 锁定与重新解锁后分片应正常跟随锁定/解锁并恢复历史
	h.a.lockVault()
	if h.a.aiVault != nil {
		t.Fatal("lockVault 后应清空并锁定 aiVault")
	}
	h.reopen()
	if err := h.a.vault.Unlock(masterPassword); err != nil {
		t.Fatal(err)
	}
	h.a.reload()
	if len(h.a.aiChats) != 2 {
		t.Fatalf("解锁后应从分片恢复 2 条 AI 会话，实际=%d", len(h.a.aiChats))
	}
}

type memSyncRemote struct {
	files map[string][]byte
	key   string
	etag  string
}

func (m *memSyncRemote) Download(context.Context) ([]byte, string, error) {
	b, ok := m.files[m.key]
	if !ok {
		return nil, "", syncer.ErrNotFound
	}
	return b, m.etag, nil
}

func (m *memSyncRemote) Upload(_ context.Context, body []byte, ifMatch string) (string, error) {
	if ifMatch == "" && m.etag != "" {
		return "", syncer.ErrConflict
	}
	if ifMatch != "" && ifMatch != m.etag {
		return "", syncer.ErrConflict
	}
	m.files[m.key] = append([]byte(nil), body...)
	m.etag = fmt.Sprintf("etag-%d", len(body))
	return m.etag, nil
}

func TestAIAgentPlanProgressBarAndPersistence(t *testing.T) {
	step := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		step++
		w.Header().Set("Content-Type", "application/json")
		switch step {
		case 1:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"id":   "plan_1",
							"type": "function",
							"function": map[string]string{
								"name":      "update_plan",
								"arguments": `{"steps":[{"title":"检查磁盘","status":"completed"},{"title":"检查内存","status":"in_progress","note":"采样中"},{"title":"汇总报告","status":"pending"}]}`,
							},
						}},
					},
				}},
			})
		case 2:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"id":   "plan_2",
							"type": "function",
							"function": map[string]string{
								"name":      "update_plan",
								"arguments": `{"steps":[{"title":"检查磁盘","status":"completed"},{"title":"检查内存","status":"completed"},{"title":"汇总报告","status":"completed"}]}`,
							},
						}},
					},
				}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{"role": "assistant", "content": "全部排查步骤已完成。"},
				}},
			})
		}
	}))
	defer ts.Close()

	h := newHarness(t)
	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "gpt-4o"
	h.a.setAIKey("test-sk")
	h.a.openLocalTerminal()
	h.a.openAI()
	h.a.ai.query.Set("按计划排查服务器")
	h.a.runAIGenerate()

	h.pump("等待计划全部完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.plan) == 3 && h.tt.HasText("执行计划") && h.tt.HasText("3/3")
	})
	if !h.tt.HasText("检查磁盘") || !h.tt.HasText("汇总报告") {
		t.Fatalf("展开态应显示计划步骤标题，texts=%q", h.tt.Texts())
	}

	// 折叠/展开切换
	h.click("展开或折叠执行计划")
	h.tt.Frame()
	if h.a.ai.planExpanded.Peek() {
		t.Fatal("点击切换后计划应折叠")
	}

	// 重启后从加密分片恢复会话并保留 Plan
	convID := h.a.ai.convID
	h.reopen()
	if err := h.a.vault.Unlock(masterPassword); err != nil {
		t.Fatal(err)
	}
	h.a.reload()
	h.a.openLocalTerminal()
	h.a.openAI()
	h.a.selectAIConversation(convID)
	h.tt.Frame()
	if len(h.a.ai.plan) != 3 || !h.tt.HasText("3/3") {
		t.Fatalf("重启恢复后应保留执行计划，plan=%+v texts=%q", h.a.ai.plan, h.tt.Texts())
	}

	// 清除执行计划
	h.click("清除执行计划")
	h.tt.Frame()
	if _, ok := h.tt.Find("清除执行计划"); len(h.a.ai.plan) != 0 || ok {
		t.Fatalf("点击清除后应移除执行计划，plan=%+v barVisible=%v", h.a.ai.plan, ok)
	}
}

func TestAITurnRunningWithEmptyStepShowsFeedback(t *testing.T) {
	h := newHarness(t)
	h.a.openLocalTerminal()
	h.a.openAI()
	h.a.ai.setLoading(true)
	h.a.ai.turns = []aiTurn{{
		query:     "这台服务配置如何",
		running:   true,
		startedAt: time.Now().Add(-3 * time.Second),
		modelName: "gemini-4-neon",
		steps: []*aiStepRecord{{
			Step: 1,
		}},
	}}
	h.a.ai.touchStream()
	h.tt.Frame()

	if !h.tt.HasText("正在连接模型并分析需求…") || !h.tt.HasText("AI 执行中") {
		t.Fatalf("运行中且收到 EventStepStart 空步时仍应展示实时状态栏与执行中标识，texts=%q", h.tt.Texts())
	}
	if !h.tt.HasText("AI Agent") || !h.tt.HasText("gemini-4-neon") {
		t.Fatalf("应展示助手消息头标与模型名称，texts=%q", h.tt.Texts())
	}
}

func TestAITurnActivityStatusPhases(t *testing.T) {
	cases := []struct {
		name     string
		turn     *aiTurn
		approval *aiApproval
		wantText string
		wantKind string
	}{
		{
			name:     "connect",
			turn:     &aiTurn{running: true, steps: []*aiStepRecord{{Step: 1}}},
			wantText: "正在连接模型并分析需求…",
			wantKind: "connect",
		},
		{
			name:     "thinking",
			turn:     &aiTurn{running: true, steps: []*aiStepRecord{{Step: 1, Thinking: "先检查系统版本"}}},
			wantText: "第 1 步 · 深度思考中…",
			wantKind: "think",
		},
		{
			name:     "singleTool",
			turn:     &aiTurn{running: true, steps: []*aiStepRecord{{Step: 1, Tools: []*aiToolRecord{{Name: "ssh_exec", Summary: "执行 uname -a", Status: toolRunning}}}}},
			wantText: "正在执行：执行 uname -a",
			wantKind: "tool",
		},
		{
			name: "parallelTools",
			turn: &aiTurn{running: true, steps: []*aiStepRecord{{Step: 1, Tools: []*aiToolRecord{
				{Name: "ssh_exec", Summary: "df -h", Status: toolRunning},
				{Name: "ssh_exec", Summary: "free -m", Status: toolRunning},
			}}}},
			wantText: "正在并行执行 2 项工具…",
			wantKind: "tool",
		},
		{
			name: "postToolNextStep",
			turn: &aiTurn{running: true, steps: []*aiStepRecord{
				{Step: 1, Tools: []*aiToolRecord{{Name: "ssh_exec", Summary: "df -h", Status: toolDone}}},
				{Step: 2},
			}},
			wantText: "第 2 步 · 正在分析工具结果…",
			wantKind: "think",
		},
		{
			name:     "streaming",
			turn:     &aiTurn{running: true, steps: []*aiStepRecord{{Step: 1, Content: "正在输出结论"}}},
			wantText: "正在生成回复…",
			wantKind: "stream",
		},
		{
			name:     "waitingApproval",
			turn:     &aiTurn{running: true},
			approval: &aiApproval{command: "systemctl restart nginx"},
			wantText: "等待确认下方操作…",
			wantKind: "approval",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotText, gotKind := aiTurnActivityStatus(tc.turn, tc.approval)
			if gotText != tc.wantText || gotKind != tc.wantKind {
				t.Fatalf("got (%q, %q), want (%q, %q)", gotText, gotKind, tc.wantText, tc.wantKind)
			}
		})
	}
}

func TestAIToolCardRunningOutputNotDuplicated(t *testing.T) {
	h := newHarness(t)
	h.a.openLocalTerminal()
	h.a.openAI()
	h.a.ai.setLoading(true)
	h.a.ai.turns = []aiTurn{{
		query:   "检查磁盘",
		running: true,
		steps: []*aiStepRecord{{
			Step: 1,
			Tools: []*aiToolRecord{{
				ID:        "tc-1",
				Name:      "ssh_exec",
				Summary:   "执行 df -h",
				Status:    toolRunning,
				Output:    "UNIQUE_LIVE_OUTPUT_LINE",
				StartedAt: time.Now().Add(-2 * time.Second),
			}},
		}},
	}}
	h.a.ai.touchStream()
	h.tt.Frame()

	count := 0
	for _, txt := range h.tt.Texts() {
		if strings.Contains(txt, "UNIQUE_LIVE_OUTPUT_LINE") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("运行中工具实时输出应仅渲染一次（不重复出现在标题行），实际出现 %d 次: %q", count, h.tt.Texts())
	}
}

func TestAISecurityVaultBlockSensitiveReadAndFreshCopyExplain(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{"role": "assistant", "content": "done"},
			}},
		})
	}))
	defer ts.Close()

	h := newHarness(t)
	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "gpt-4o"
	h.a.setAIKey("test-sk")
	h.a.openLocalTerminal()

	// 1. 验证过期剪贴板（>15s）不会在 ⌘E 时误替代终端当前输出，新鲜剪贴板才会触发分析
	h.a.lastCopiedText = "OLD_STALE_CLIPBOARD"
	h.a.lastCopiedAt = time.Now().Add(-2 * time.Minute)
	h.a.openAIExplainFromActivePane()
	if strings.Contains(h.a.ai.contextError, "OLD_STALE_CLIPBOARD") {
		t.Fatalf("expected stale clipboard not to be used")
	}
	h.a.lastCopiedText = "FRESH_ERROR_LINE"
	h.a.lastCopiedAt = time.Now()
	h.a.openAIExplainFromActivePane()

	h.pump("等待完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) > 0 && !h.a.ai.turns[0].running
	})

	// 2. 验证直接调用 sftp_read 读取保险库目录被硬拒绝（必须在后台 goroutine 中调用以配合 a.post 主线程调度）
	snap := h.a.captureAISessionSnapshot()
	type toolRes struct {
		out   string
		isErr bool
	}
	ch1 := make(chan toolRes, 1)
	go func() {
		out, isErr := h.a.executeAgentTool(context.Background(), h.a.ai.convID, h.a.ai.reqSeq, snap, aiModeAuto, nil, ai.ToolCall{
			ID:       "v1",
			Type:     "function",
			Function: ai.ToolCallFunction{Name: "sftp_read", Arguments: fmt.Sprintf(`{"path":%q}`, h.a.vault.Path())},
		})
		ch1 <- toolRes{out, isErr}
	}()
	var r1 toolRes
	h.pump("等待 vault 拦截结果", func() bool {
		select {
		case r1 = <-ch1:
			return true
		default:
			return false
		}
	})
	if !r1.isErr || !strings.Contains(r1.out, "禁止 AI") {
		t.Fatalf("expected Serval vault path to be blocked, got isErr=%v out=%q", r1.isErr, r1.out)
	}

	// 3. 验证只读观察模式下读取敏感文件（.env）被阻止
	envPath := filepath.Join(t.TempDir(), ".env")
	_ = os.WriteFile(envPath, []byte("SECRET=123456\n"), 0600)
	ch2 := make(chan toolRes, 1)
	go func() {
		out, isErr := h.a.executeAgentTool(context.Background(), h.a.ai.convID, h.a.ai.reqSeq, snap, aiModeObserver, nil, ai.ToolCall{
			ID:       "v2",
			Type:     "function",
			Function: ai.ToolCallFunction{Name: "sftp_read", Arguments: fmt.Sprintf(`{"path":%q}`, envPath)},
		})
		ch2 <- toolRes{out, isErr}
	}()
	var r2 toolRes
	h.pump("等待敏感文件拦截结果", func() bool {
		select {
		case r2 = <-ch2:
			return true
		default:
			return false
		}
	})
	if !r2.isErr || !strings.Contains(r2.out, "敏感") {
		t.Fatalf("expected sensitive .env read to be blocked in observer mode, got isErr=%v out=%q", r2.isErr, r2.out)
	}
}

func TestAIPhase2ApprovalFeedbackDiffAndFileRollback(t *testing.T) {
	var seenFeedback bool
	step := 0
	tmpFile := filepath.Join(t.TempDir(), "app.conf")
	_ = os.WriteFile(tmpFile, []byte("port=8080\nmode=dev\n"), 0644)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []ai.Message `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		for _, m := range req.Messages {
			if m.Role == "tool" && strings.Contains(m.Content, "请只改端口") {
				seenFeedback = true
			}
		}
		step++
		w.Header().Set("Content-Type", "application/json")
		switch step {
		case 1:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"id":   "s1",
							"type": "function",
							"function": map[string]string{
								"name":      "ssh_exec",
								"arguments": `{"command":"touch /tmp/serval_deny_feedback_target","reason":"重启服务"}`,
							},
						}},
					},
				}},
			})
		case 2:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"id":   "s2",
							"type": "function",
							"function": map[string]string{
								"name":      "sftp_write",
								"arguments": fmt.Sprintf(`{"path":%q,"content":"port=9090\nmode=dev\n","reason":"更新端口"}`, tmpFile),
							},
						}},
					},
				}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{"role": "assistant", "content": "已按反馈完成修改"},
				}},
			})
		}
	}))
	defer ts.Close()

	h := newHarness(t)
	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "gpt-4o"
	h.a.setAIKey("test-sk")
	h.a.openLocalTerminal()
	h.a.openAI()
	h.a.ai.mode.Set(aiModeConfirm)
	h.a.ai.query.Set("调整配置")
	h.a.runAIGenerate()

	// 1. 拒绝并附带说明
	h.pump("等待执行审批卡片", func() bool {
		return h.a.ai.pendingApproval != nil && h.tt.HasText("拒绝并说明")
	})
	h.click("拒绝并说明")
	h.tt.Frame()
	h.a.ai.pendingApproval.denyFeedbackSig.Set("请只改端口")
	h.click("提交拒绝")

	// 2. 第二步弹出 sftp_write Diff 审批卡片并展示 +1 / -1
	h.pump("等待 Diff 审批卡片", func() bool {
		return h.a.ai.pendingApproval != nil && h.a.ai.pendingApproval.diff != "" && h.tt.HasText("允许写入")
	})
	if !h.tt.HasText("+1 / -1") {
		t.Fatalf("期望 Diff 审批卡片显示 +1 / -1 统计，实际=%q", h.tt.Texts())
	}
	h.click("允许写入")

	h.pump("等待整轮完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 1 && !h.a.ai.turns[0].running
	})
	if !seenFeedback {
		t.Fatalf("期望模型收到拒绝补充反馈")
	}
	gotAfterWrite, _ := os.ReadFile(tmpFile)
	if !strings.Contains(string(gotAfterWrite), "port=9090") {
		t.Fatalf("期望写入生效，实际=%q", string(gotAfterWrite))
	}

	// 3. 点击工具卡片「回滚修改」恢复原文件
	h.click("回滚修改")
	h.tt.Frame()
	h.click("确认回滚")
	h.pump("等待回滚完成", func() bool {
		return h.tt.HasText("已回滚修改")
	})
	gotAfterRollback, _ := os.ReadFile(tmpFile)
	if string(gotAfterRollback) != "port=8080\nmode=dev\n" {
		t.Fatalf("期望回滚恢复原文件内容，实际=%q", string(gotAfterRollback))
	}
}

func TestAIPhase2ToolGroupingQueuePinForkExportAndInline(t *testing.T) {
	var reqCount atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := reqCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/chat/completions") {
			var req struct {
				Messages []ai.Message `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			// 行内命令生成请求
			if len(req.Messages) > 0 && strings.Contains(req.Messages[0].Content, "终端行内命令生成器") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{{
						"message": map[string]string{"content": `{"command":"df -h","explanation":"查看磁盘空间"}`},
					}},
				})
				return
			}
			// 第一轮第 1 步并发 3 个只读工具触发归组折叠
			if n == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{{
						"message": map[string]any{
							"role": "assistant",
							"tool_calls": []map[string]any{
								{"id": "g1", "type": "function", "function": map[string]string{"name": "host_info", "arguments": "{}"}},
								{"id": "g2", "type": "function", "function": map[string]string{"name": "terminal_read", "arguments": "{}"}},
								{"id": "g3", "type": "function", "function": map[string]string{"name": "sftp_list", "arguments": "{}"}},
							},
						},
					}},
				})
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{"role": "assistant", "content": fmt.Sprintf("第 %d 次响应完成", n)},
			}},
		})
	}))
	defer ts.Close()

	h := newHarness(t)
	exportPath := filepath.Join(t.TempDir(), "report.md")
	h.a.chooseSavePath = func(string) (string, error) { return exportPath, nil }
	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "gpt-4o"
	h.a.setAIKey("test-sk")
	h.a.openLocalTerminal()
	h.a.openAI()

	// 1. 发起第 1 轮并在运行中排队第 2 轮
	h.a.ai.query.Set("检查当前状态")
	h.a.runAIGenerate()
	h.a.ai.query.Set("接着总结")
	h.a.submitAIInput()

	h.pump("等待队列两轮全部完成", func() bool {
		return !h.a.ai.loading && len(h.a.ai.turns) == 2 && !h.a.ai.turns[1].running && len(h.a.ai.queuedPrompts) == 0
	})
	if !h.tt.HasText("已完成 3 项只读探测") {
		t.Fatalf("期望连续 3 个只读工具自动归组折叠，texts=%q", h.tt.Texts())
	}

	// 2. 导出排查报告 Markdown
	h.a.exportAIConversationMarkdown()
	// 文件创建早于内容写完。等后台写入的完成回调，避免读到尚未写入的空文件。
	h.pump("等待报告导出写盘", func() bool {
		return h.tt.HasText("排查报告已导出") || h.tt.HasText("导出失败")
	})
	if !h.tt.HasText("排查报告已导出") {
		t.Fatal("排查报告导出失败")
	}
	mdBytes, err := os.ReadFile(exportPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mdBytes), "检查当前状态") || !strings.Contains(string(mdBytes), "接着总结") {
		t.Fatal("导出报告未包含两轮对话")
	}

	// 3. 置顶与分叉会话
	origID := h.a.ai.convID
	h.a.togglePinAIConversation(origID)
	if !h.a.ai.convPinned {
		t.Fatalf("期望会话置顶成功")
	}
	h.a.forkAIConversationAt(0)
	if h.a.ai.convID == origID || len(h.a.ai.turns) != 1 {
		t.Fatalf("期望分叉生成新会话且仅含第 1 轮，convID=%q turns=%d", h.a.ai.convID, len(h.a.ai.turns))
	}

	// 4. 终端行内快捷 AI 浮条
	h.a.openInlineAI()
	h.tt.Frame()
	h.a.aiInline.query.Set("看磁盘")
	h.a.runInlineAI()
	h.pump("等待行内命令生成", func() bool {
		return !h.a.aiInline.loading.Peek() && h.a.aiInline.command.Peek() == "df -h"
	})
	h.click("填入终端")
	h.tt.Frame()
	if h.a.aiInline.open.Peek() {
		t.Fatalf("填入终端后应关闭行内浮条")
	}
}

func TestAIPhase3JobsPoliciesMultiHostImagesAuditAndMCP(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}))
	defer ts.Close()

	h := newHarness(t)
	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "gpt-5.4"
	h.a.settings.AIKey = "sk-test"
	h.a.openLocalTerminal()
	h.a.openLocalTerminal()
	h.pump("等待两个本地终端就绪", func() bool {
		return len(h.a.tabs) >= 2 && h.a.tabs[0].focus != nil && h.a.tabs[1].focus != nil
	})
	h.a.openAI()
	h.tt.Frame()

	// 1. 主机 AI 策略：disabled / local_only / readonly
	h.a.tabs[0].host.AIPolicy = hosts.AIPolicyDisabled
	h.a.setActiveTab(0)
	h.a.syncAITab()
	h.a.openAI()
	h.tt.Frame()
	h.a.startAgentRun("test", "test", nil, "")
	if !strings.Contains(h.a.ai.err, "禁止 AI 访问") {
		t.Fatalf("期望 disabled 策略阻止发送，err=%q", h.a.ai.err)
	}

	h.a.tabs[0].host.AIPolicy = hosts.AIPolicyLocalOnly
	h.a.settings.AIBaseURL = "https://api.openai.com/v1"
	h.a.startAgentRun("test", "test", nil, "")
	if !strings.Contains(h.a.ai.err, "仅允许使用本地 AI 模型") {
		t.Fatalf("期望 local_only 阻止云端端点，err=%q", h.a.ai.err)
	}
	h.a.settings.AIBaseURL = ts.URL // httptest 监听 127.0.0.1，应放行

	h.a.tabs[0].host.AIPolicy = hosts.AIPolicyReadOnly
	h.a.ai.mode.Set(aiModeAuto)
	h.a.startAgentRun("check", "check", nil, "")
	h.pump("等待 readonly 策略下的运行完成", func() bool { return !h.a.ai.loading })
	h.a.tabs[0].host.AIPolicy = hosts.AIPolicyDefault

	// 2. 多模态图片在持久化记录中应剥离 base64
	conv := &aiConversation{
		ID: "conv-img",
		ChatHistory: []ai.Message{{
			Role:    "user",
			Content: "看图",
			Images:  []ai.ImageAttachment{{Name: "a.png", MediaType: "image/png", DataBase64: "AAA"}},
		}},
	}
	rec := conversationToRecord("local", conv)
	if len(rec.ChatHistory) != 1 || len(rec.ChatHistory[0].Images) != 0 {
		t.Fatalf("期望持久化记录剥离 Images base64，实际=%+v", rec.ChatHistory)
	}

	// 3. 后台长任务 exec_start / exec_poll / exec_stop + sftp_grep / sftp_find
	tmpDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(tmpDir, "app.conf"), []byte("listen 8080\nserver_name demo\n"), 0644)
	snap := h.a.captureAISessionSnapshot()

	runTool := func(name, args string) (string, bool) {
		var out string
		var isErr, done atomic.Bool
		go func() {
			o, e := h.a.executeAgentTool(context.Background(), h.a.ai.convID, h.a.ai.reqSeq, snap, aiModeAuto, nil, ai.ToolCall{
				ID:       "call_" + name,
				Type:     "function",
				Function: ai.ToolCallFunction{Name: name, Arguments: args},
			})
			out = o
			isErr.Store(e)
			done.Store(true)
		}()
		h.pump("等待工具 "+name, func() bool { return done.Load() })
		return out, isErr.Load()
	}

	grepOut, grepErr := runTool("sftp_grep", fmt.Sprintf(`{"path":%q,"pattern":"listen"}`, tmpDir))
	if grepErr || !strings.Contains(grepOut, "listen 8080") {
		t.Fatalf("sftp_grep 异常: err=%v out=%s", grepErr, grepOut)
	}
	findOut, findErr := runTool("sftp_find", fmt.Sprintf(`{"path":%q,"pattern":"*.conf"}`, tmpDir))
	if findErr || !strings.Contains(findOut, "app.conf") {
		t.Fatalf("sftp_find 异常: err=%v out=%s", findErr, findOut)
	}

	jobOut, jobErr := runTool("exec_start", `{"command":"echo bg-line-1; sleep 5; echo bg-line-2","reason":"后台任务测试"}`)
	if jobErr || !strings.Contains(jobOut, "job_id=") {
		t.Fatalf("exec_start 异常: err=%v out=%s", jobErr, jobOut)
	}
	jobID := strings.TrimPrefix(strings.Fields(strings.TrimPrefix(jobOut, "已启动后台任务 "))[0], "job_id=")
	jobID = strings.TrimSuffix(jobID, "，可使用")
	if idx := strings.Index(jobID, "，"); idx > 0 {
		jobID = jobID[:idx]
	}

	// 等待第一行输出到达
	var pollOut string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		pollOut, _ = runTool("exec_poll", fmt.Sprintf(`{"job_id":%q}`, jobID))
		if strings.Contains(pollOut, "bg-line-1") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(pollOut, "bg-line-1") {
		t.Fatalf("exec_poll 未读到 bg-line-1: %s", pollOut)
	}
	stopOut, stopErr := runTool("exec_stop", fmt.Sprintf(`{"job_id":%q}`, jobID))
	if stopErr || !strings.Contains(stopOut, "已发送中止信号") {
		t.Fatalf("exec_stop 异常: err=%v out=%s", stopErr, stopOut)
	}

	// 4. 多机协同 sessions_list & multi_host_exec 金丝雀失败自动中止
	sessOut, sessErr := runTool("sessions_list", `{}`)
	if sessErr || !strings.Contains(sessOut, fmt.Sprintf(`"tab_id": %d`, h.a.tabs[1].id)) {
		t.Fatalf("sessions_list 异常: err=%v out=%s", sessErr, sessOut)
	}
	canaryArgs := fmt.Sprintf(`{"tab_ids":[%d,%d],"command":"exit 1","reason":"测试金丝雀失败"}`, h.a.tabs[0].id, h.a.tabs[1].id)
	var mOut string
	var mDone atomic.Bool
	go func() {
		o, _ := h.a.executeAgentTool(context.Background(), h.a.ai.convID, h.a.ai.reqSeq, snap, aiModeAuto, nil, ai.ToolCall{
			ID:       "call_multi",
			Type:     "function",
			Function: ai.ToolCallFunction{Name: "multi_host_exec", Arguments: canaryArgs},
		})
		mOut = o
		mDone.Store(true)
	}()
	h.pump("等待金丝雀审批卡片出现", func() bool {
		return h.a.ai.pendingApproval != nil
	})
	h.click(locales.AiApproveExec())
	h.pump("等待金丝雀执行并中止剩余主机", func() bool { return mDone.Load() })
	if !strings.Contains(mOut, "金丝雀主机") || !strings.Contains(mOut, "已自动中止其余 1 台执行") {
		t.Fatalf("期望金丝雀失败自动中止剩余主机，实际=%s", mOut)
	}

	// 5. 内置 MCP Server 鉴权 + 审计日志
	h.a.local.AIMCPServerOn = true
	h.a.local.AIMCPPort = 0
	h.a.syncAIMCPServer()
	defer h.a.stopAIMCPServer()
	addr := h.a.aiMCPServerAddr()
	if addr == "" {
		t.Fatalf("内置 MCP Server 启动失败")
	}
	mcpURL := "http://" + addr

	// 无 Token 应 401
	unauthResp, err := http.Post(mcpURL, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatalf("MCP 请求失败: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("无 Token 期望 401，实际=%d", unauthResp.StatusCode)
	}

	// 带合法 Token 调用 host_info 应成功并写入审计日志
	tok := h.a.aiMCPToken()
	cfg := aimcp.ServerConfig{
		ID:      "self",
		Name:    "Serval",
		Kind:    "http",
		URL:     mcpURL,
		Headers: map[string]string{"Authorization": "Bearer " + tok},
		Enabled: true,
	}
	tools, err := aimcp.ListTools(context.Background(), cfg)
	if err != nil || len(tools) == 0 {
		t.Fatalf("MCP tools/list 失败: err=%v len=%d", err, len(tools))
	}
	var mcpOut string
	var mcpIsErr, mcpDone atomic.Bool
	go func() {
		o, e := aimcp.CallTool(context.Background(), cfg, "host_info", json.RawMessage(`{}`))
		mcpOut = o
		mcpIsErr.Store(e)
		mcpDone.Store(true)
	}()
	h.pump("等待 MCP host_info 完成", func() bool { return mcpDone.Load() })
	if mcpIsErr.Load() || !strings.Contains(mcpOut, `"is_local": true`) {
		t.Fatalf("MCP host_info 异常: err=%v out=%s", mcpIsErr.Load(), mcpOut)
	}

	entries := h.a.snapshotAIAudit()
	if len(entries) == 0 {
		t.Fatalf("期望操作审计日志已记录条目")
	}
	// 打开审计弹窗检查 UI 渲染无 panic
	h.click("操作审计日志")
	h.tt.Frame()
	if !h.a.ai.auditOpen.Peek() || !h.tt.HasText("AI 操作审计记录") {
		t.Fatalf("期望审计弹窗打开并显示标题，open=%v", h.a.ai.auditOpen.Peek())
	}
}

func TestAIP0SafetyAndP1OperatorWorkflow(t *testing.T) {
	rawSecret := "sk-proj-p0secret1234567890abcdef123456"
	var seenReqBodies []string
	var lastHadTools atomic.Bool

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		seenReqBodies = append(seenReqBodies, string(bodyBytes))
		var req map[string]any
		_ = json.Unmarshal(bodyBytes, &req)
		if tools, ok := req["tools"].([]any); ok && len(tools) > 0 {
			lastHadTools.Store(true)
		} else {
			lastHadTools.Store(false)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"分析完成\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}))
	defer ts.Close()

	h := newHarness(t)
	h.a.settings.AIProfiles = []aiProfile{
		{ID: "ollama", Name: "Ollama", BaseURL: ts.URL, Model: "qwen3:8b"},
		{ID: "openai", Name: "OpenAI", BaseURL: ts.URL, Model: "gpt-5.4", APIKey: "sk-key", ToolsUnsupported: true},
	}
	h.a.settings.ActiveAIProfile = "ollama"
	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "qwen3:8b"

	h.a.openLocalTerminal()
	h.a.openLocalTerminal()
	h.pump("等待两个本地标签就绪", func() bool {
		return len(h.a.tabs) >= 2 && h.a.tabs[0].focus != nil && h.a.tabs[1].focus != nil &&
			h.a.tabs[1].focus.term != nil && strings.TrimSpace(h.a.tabs[1].focus.term.Text()) != ""
	})

	// P0-1a: 在 tab 0 复制的内容，切到 tab 1 按 ⌘E 时不应串台到 tab 1
	h.a.setActiveTab(0)
	h.a.lastCopiedText = "TAB0_SECRET_COPY"
	h.a.lastCopiedAt = time.Now()
	h.a.lastCopiedTabID = h.a.tabs[0].id
	h.a.lastCopiedPaneID = h.a.tabs[0].focus.id

	h.a.setActiveTab(1)
	h.a.syncAITab()
	h.a.openAIExplainFromActivePane()
	h.pump("等待 tab 1 报错分析完成", func() bool { return !h.a.ai.loading })
	if len(seenReqBodies) == 0 || strings.Contains(seenReqBodies[len(seenReqBodies)-1], "TAB0_SECRET_COPY") {
		t.Fatalf("tab 0 的复制内容不应串台到 tab 1 的 ⌘E 请求中: %v", seenReqBodies)
	}
	if !strings.Contains(h.a.ai.contextSource, "末尾 80 行") {
		t.Fatalf("期望 contextSource 标明末尾 80 行，实际=%q", h.a.ai.contextSource)
	}

	// P0-1b: 分屏后在运行中切换焦点，pinned paneID 应保持不变 + P1-1 标题显示窗格编号与权限胶囊
	h.a.split(h.a.tabs[1], true)
	h.pump("等待分屏窗格就绪", func() bool {
		return h.a.tabs[1].root != nil && h.a.tabs[1].root.leaves() == 2 && h.a.tabs[1].focus != nil
	})
	h.tt.Frame()
	pinnedID := h.a.tabs[1].focus.id
	snap := h.a.captureAISessionSnapshot()
	if snap.paneID != pinnedID || snap.paneCount != 2 {
		t.Fatalf("期望固定窗格 ID=%d count=2，实际=%d count=%d", pinnedID, snap.paneID, snap.paneCount)
	}
	if !h.tt.HasText("窗格 #2") {
		t.Fatalf("期望抽屉标题显示窗格 #2，texts=%q", h.tt.Texts())
	}
	// 切回左窗格，refreshAISnapshot 仍应锁定原窗格
	h.a.tabs[1].setFocus(h.a.tabs[1].root.first)
	var refreshed aiSessionSnapshot
	var refDone atomic.Bool
	go func() {
		refreshed = h.a.refreshAISnapshot(context.Background(), snap)
		refDone.Store(true)
	}()
	h.pump("等待刷新固定窗格快照", func() bool { return refDone.Load() })
	if refreshed.paneID != pinnedID {
		t.Fatalf("切分屏焦点后快照 paneID 发生漂移: got=%d want=%d", refreshed.paneID, pinnedID)
	}

	// P0-2: 直接粘贴在输入框与历史中的凭据在出站请求中必须全部脱敏
	h.a.startAgentRun("处理 "+rawSecret, "处理 "+rawSecret, nil, "")
	h.pump("等待带凭据消息发送完成", func() bool { return !h.a.ai.loading })
	for i, body := range seenReqBodies {
		if strings.Contains(body, rawSecret) {
			t.Fatalf("出站请求[%d] 仍包含原始凭据: %s", i, body)
		}
	}

	// P0-3: 运行中收紧为只读模式 + 人工接管立即生效 + 审批编辑命令重检
	h.a.ai.mode.Set(aiModeObserver)
	var obsDone atomic.Bool
	var obsOut string
	var obsErr bool
	go func() {
		o, e := h.a.executeAgentTool(context.Background(), h.a.ai.convID, h.a.ai.reqSeq, snap, aiModeAuto, nil, ai.ToolCall{
			ID:       "call_live_obs",
			Type:     "function",
			Function: ai.ToolCallFunction{Name: "ssh_exec", Arguments: `{"command":"touch /tmp/should-not-run"}`},
		})
		obsOut, obsErr = o, e
		obsDone.Store(true)
	}()
	h.pump("等待只读模式实时拦截", func() bool { return obsDone.Load() })
	if !obsErr || !strings.Contains(obsOut, "只读观察") {
		t.Fatalf("期望运行中切换为只读立即拦截写入，err=%v out=%s", obsErr, obsOut)
	}

	h.a.ai.mode.Set(aiModeAuto)
	h.a.toggleAITakeover()
	var tkDone atomic.Bool
	var tkOut string
	var tkErr bool
	go func() {
		o, e := h.a.executeAgentTool(context.Background(), h.a.ai.convID, h.a.ai.reqSeq, snap, aiModeAuto, nil, ai.ToolCall{
			ID:       "call_takeover",
			Type:     "function",
			Function: ai.ToolCallFunction{Name: "ssh_exec", Arguments: `{"command":"echo hi"}`},
		})
		tkOut, tkErr = o, e
		tkDone.Store(true)
	}()
	h.pump("等待人工接管拦截", func() bool { return tkDone.Load() })
	if !tkErr || !strings.Contains(tkOut, "人工接管") {
		t.Fatalf("期望人工接管立即拦截命令，err=%v out=%s", tkErr, tkOut)
	}
	h.a.toggleAITakeover() // 恢复

	// P0-3b: 审批卡片将普通命令编辑为高危阻止命令时必须重新拦截
	var editDone atomic.Bool
	var editOut string
	var editErr bool
	go func() {
		o, e := h.a.executeAgentTool(context.Background(), h.a.ai.convID, h.a.ai.reqSeq, snap, aiModeConfirm, nil, ai.ToolCall{
			ID:       "call_edit_block",
			Type:     "function",
			Function: ai.ToolCallFunction{Name: "ssh_exec", Arguments: `{"command":"touch /tmp/serval-edit-block-target"}`},
		})
		editOut, editErr = o, e
		editDone.Store(true)
	}()
	h.pump("等待审批卡片出现", func() bool { return h.a.ai.pendingApproval != nil })
	h.a.resolveAgentApproval(h.a.ai.pendingApproval, aiApprovalDecision{
		approved:  true,
		editedCmd: "rm -rf /",
	})
	h.pump("等待编辑命令触发高危二次确认", func() bool {
		return h.a.ai.pendingApproval != nil && h.a.ai.pendingApproval.dangerous
	})
	h.tt.Frame()
	if !h.tt.HasText("编辑后的命令包含高危操作") || !h.tt.HasText("检测到高危命令：rm") {
		t.Fatalf("期望展示高危二次确认卡片，texts=%q", h.tt.Texts())
	}
	h.click("拒绝")
	h.pump("等待编辑命令安全重检结果", func() bool { return editDone.Load() })
	if !editErr || !strings.Contains(editOut, "取消执行编辑后的高危命令") {
		t.Fatalf("期望拒绝编辑后的高危命令，err=%v out=%s", editErr, editOut)
	}

	// P0-4a: 生产/最小上下文模式下系统提示词不包含 IP 和跳板链路
	prodSnap := aiSessionSnapshot{
		hasTab:          true,
		hostName:        "prod-web-01",
		hostAddr:        "10.88.99.77",
		hostPort:        2222,
		liveUser:        "ops",
		production:      true,
		minimalTopology: true,
		jumpChain:       []string{"bastion.internal"},
		activeForwards:  []string{"local 127.0.0.1:8080 -> 10.0.0.5:80"},
	}
	sysPrompt := agentSystemPrompt(prodSnap, aiModeConfirm)
	for _, secretTopo := range []string{"10.88.99.77", "bastion.internal", "10.0.0.5:80"} {
		if strings.Contains(sysPrompt, secretTopo) {
			t.Fatalf("最小上下文模式下不应暴露拓扑 %q: %s", secretTopo, sysPrompt)
		}
	}

	// P0-4b & P1-2: 跨服务商切换自动隔离旧会话历史，且 ToolsUnsupported=true 自动降级为纯聊天（不传 tools）
	if len(h.a.ai.turns) == 0 {
		t.Fatalf("切换服务商前应已有历史轮次")
	}
	if err := h.a.switchAIProviderModel("openai", "gpt-5.4"); err != nil {
		t.Fatalf("切换服务商失败: %v", err)
	}
	if len(h.a.ai.turns) != 0 || len(h.a.ai.chatHistory) != 0 || h.a.ai.prevConvSummary == "" {
		t.Fatalf("期望切换服务商后开启新会话并保留脱敏摘要，turns=%d hist=%d summary=%q",
			len(h.a.ai.turns), len(h.a.ai.chatHistory), h.a.ai.prevConvSummary)
	}
	h.a.startAgentRun("解释问题", "解释问题", nil, "")
	h.pump("等待降级为纯聊天请求完成", func() bool { return !h.a.ai.loading })
	if lastHadTools.Load() {
		t.Fatalf("ToolsUnsupported=true 的模型不应发送 tools 定义, cfg=%+v", h.a.activeAIConfig())
	}
}

func TestAIResourceGuardrailsSoftBounceSandboxAndHighLoadBrake(t *testing.T) {
	h := newHarness(t)
	h.a.openLocalTerminal()
	h.pump("等待本地终端就绪", func() bool {
		return len(h.a.tabs) >= 1 && h.a.tabs[0].focus != nil
	})
	h.a.openAI()
	h.tt.Frame()

	snap := h.a.captureAISessionSnapshot()
	turnState := &aiTurnExecState{
		outputStore: ai.NewToolOutputStore(),
		redact:      true,
	}
	defer turnState.close()

	runTool := func(cmd string) (string, bool) {
		var out string
		var isErr, done atomic.Bool
		go func() {
			o, e := h.a.executeAgentToolStream(context.Background(), h.a.ai.convID, h.a.ai.reqSeq, snap, aiModeAuto, turnState, nil, ai.ToolCall{
				ID:       "call_guard",
				Type:     "function",
				Function: ai.ToolCallFunction{Name: "ssh_exec", Arguments: fmt.Sprintf(`{"command":%q}`, cmd)},
			}, nil)
			out = o
			isErr.Store(e)
			done.Store(true)
		}()
		h.pump("等待护栏返回", func() bool { return done.Load() })
		return out, isErr.Load()
	}

	// 1. 首次无边界 grep -r 应触发 L2 软拦截，打回给 AI 且不弹窗打扰用户
	out1, err1 := runTool("grep -rn error /var/log")
	if !err1 || !strings.Contains(out1, "安全资源护栏已软拦截") || h.a.ai.pendingApproval != nil {
		t.Fatalf("期望首次无边界 grep 静默软拦截且不弹窗，err=%v approval=%v out=%s", err1, h.a.ai.pendingApproval, out1)
	}

	// 2. 同一条软拦截连续命中第二次应升级为人工确认逃生通道
	var out2 string
	var err2, done2 atomic.Bool
	go func() {
		o, e := h.a.executeAgentToolStream(context.Background(), h.a.ai.convID, h.a.ai.reqSeq, snap, aiModeAuto, turnState, nil, ai.ToolCall{
			ID:       "call_guard_2",
			Type:     "function",
			Function: ai.ToolCallFunction{Name: "ssh_exec", Arguments: `{"command":"grep -rn error /var/log"}`},
		}, nil)
		out2 = o
		err2.Store(e)
		done2.Store(true)
	}()
	h.pump("等待逃生通道审批卡片", func() bool { return h.a.ai.pendingApproval != nil })
	h.click("拒绝")
	h.pump("等待逃生通道拒绝返回", func() bool { return done2.Load() })
	if !err2.Load() || !strings.Contains(out2, "拒绝") {
		t.Fatalf("期望逃生通道审批拒绝生效，err=%v out=%s", err2.Load(), out2)
	}

	// 3. 验证远端沙箱包装：grep 注入 ulimit -v 524288，python3 不注入 ulimit -v
	wrappedGrep := wrapRemoteCommandWithSandbox("grep -I -m 10 err a.log", "/var/log", 20, 524288, true)
	if !strings.Contains(wrappedGrep, "ulimit -v 524288") || !strings.Contains(wrappedGrep, "timeout -k 3 20") {
		t.Fatalf("期望 grep 沙箱包含 ulimit -v 与 timeout，实际=%s", wrappedGrep)
	}
	wrappedPy := wrapRemoteCommandWithSandbox("python3 -V", "/tmp", 20, 0, true)
	if strings.Contains(wrappedPy, "ulimit -v") {
		t.Fatalf("python3 不应注入 ulimit -v，实际=%s", wrappedPy)
	}

	// 4. L3 高负载动态刹车：当监控显示内存使用率 >= 80% 时，有边界重扫描命令也应强制人工确认
	h.a.tabs[0].monitorOpen.Set(true)
	h.a.tabs[0].stats = ServerStats{
		MemTotalBytes: 64 << 30,
		MemUsedBytes:  56 << 30, // 87.5%
	}
	h.a.tabs[0].emitStats()
	var done3 atomic.Bool
	go func() {
		_, _ = h.a.executeAgentToolStream(context.Background(), h.a.ai.convID, h.a.ai.reqSeq, snap, aiModeAuto, turnState, nil, ai.ToolCall{
			ID:       "call_high_mem",
			Type:     "function",
			Function: ai.ToolCallFunction{Name: "ssh_exec", Arguments: `{"command":"grep -I -m 10 error /var/log/app.log"}`},
		}, nil)
		done3.Store(true)
	}()
	h.pump("等待高负载刹车审批卡片", func() bool { return h.a.ai.pendingApproval != nil })
	if !h.tt.HasText("内存使用率已超过 80%") {
		t.Fatalf("期望高负载刹车提示内存超 80%%，texts=%q", h.tt.Texts())
	}
	h.click("拒绝")
	h.pump("等待高负载拒绝完成", func() bool { return done3.Load() })
}

func TestAIStreamFollowsEndUntilScrolledAway(t *testing.T) {
	h := newHarness(t)
	h.a.openAI()
	p := &h.a.ai
	step := &aiStepRecord{Step: 1, Content: strings.Repeat("第一段内容\n\n", 40)}
	p.turns = []aiTurn{{query: "检查", running: true, steps: []*aiStepRecord{step}}}
	p.touchStream()
	h.tt.Frame()
	p.scrollToBottom()
	h.tt.Frame()
	prev := p.scroll.MaxY()
	h.tt.Resize(960, 440)
	h.tt.Frame()
	if p.scroll.MaxY() <= prev || p.scroll.Y() != p.scroll.MaxY() {
		t.Fatalf("缩小窗口时应跟随末尾，之前上限 %v，当前 %v/%v", prev, p.scroll.Y(), p.scroll.MaxY())
	}
	y := p.scroll.Y() - 12
	p.scroll.ScrollTo(0, y)
	h.tt.Frame()
	step.Content += strings.Repeat("新增内容\n\n", 10)
	step.syncContent(false)
	h.tt.Frame()
	if p.scroll.Y() != y {
		t.Fatalf("回看时阅读位置发生变化 %v -> %v", y, p.scroll.Y())
	}
	h.click("回到底部")
	h.tt.Frame()
	prev = p.scroll.MaxY()
	step.Content += strings.Repeat("继续输出\n\n", 10)
	step.syncContent(true)
	h.tt.Frame()
	if p.scroll.MaxY() <= prev || p.scroll.Y() != p.scroll.MaxY() {
		t.Fatalf("回到底部后应继续跟随输出，当前 %v/%v", p.scroll.Y(), p.scroll.MaxY())
	}
	// 位于第一行时，切到历史列表再返回也要保留阅读位置。
	p.scroll.ScrollTo(0, 0)
	h.tt.Frame()
	p.showHistory.Set(true)
	h.tt.Frame()
	p.showHistory.Set(false)
	h.tt.Frame()
	if p.scroll.Y() != 0 {
		t.Fatalf("从历史列表返回后跳离首行，当前位置 %v", p.scroll.Y())
	}
}

func TestAIMarkdownOptionsOnLinkAndExplainSelection(t *testing.T) {
	var seenBodies []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seenBodies = append(seenBodies, string(body))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{"role": "assistant", "content": "ok"},
			}},
		})
	}))
	defer ts.Close()

	h := newHarness(t)
	var opened []string
	h.a.openURL = func(u string) error {
		opened = append(opened, u)
		return nil
	}
	h.a.openAI()
	step := &aiStepRecord{Step: 1, Content: "# Section\n\n[jump](#section)"}
	h.a.ai.turns = []aiTurn{{query: "检查", steps: []*aiStepRecord{step}}}
	h.a.ai.touchStream()
	h.tt.Frame()
	opts := h.a.aiMdOpts
	if opts == nil {
		t.Fatal("渲染 AI Markdown 后 aiMdOpts 未初始化")
	}
	if handled := opts.OnLink("#section"); handled {
		t.Fatal("内部锚点 #section 应返回 false 交由内置滚动处理")
	}
	if len(opened) != 0 {
		t.Fatalf("内部锚点不应调用 openURL，实际=%v", opened)
	}
	target := "https://github.com/jhzhang09/serval"
	if handled := opts.OnLink(target); !handled {
		t.Fatal("外部链接应返回 true 表示已处理")
	}
	if len(opened) != 1 || opened[0] != target {
		t.Fatalf("外部链接应调用 openURL(%q)，实际=%v", target, opened)
	}

	h.a.settings.AIBaseURL = ts.URL
	h.a.settings.AIModel = "gpt-4o"
	h.a.setAIKey("test-sk")
	h.a.openLocalTerminal()
	h.pump("等待本地终端就绪", func() bool {
		return len(h.a.tabs) > 0 && h.a.tabs[0].focus != nil && h.a.tabs[0].focus.term != nil && h.a.tabs[0].focus.termEl.Valid()
	})
	p := h.a.tabs[0].focus
	p.term.Feed([]byte("\x1b[2J\x1b[HSELECTED_BOOM_LINE\r\n"))
	h.pump("等待终端文本渲染", func() bool {
		h.tt.Frame()
		return strings.Contains(p.term.Text(), "SELECTED_BOOM_LINE")
	})

	bounds := p.termEl.Bounds()
	from := ui.Point{X: bounds.X + 10, Y: bounds.Y + 14}
	to := ui.Point{X: bounds.X + 260, Y: bounds.Y + 14}
	h.tt.Drag(from, to)
	h.tt.Frame()
	if sel := p.term.Selection(); !sel.Selected || !strings.Contains(sel.Text, "SELECTED_BOOM_LINE") {
		t.Fatalf("终端拖拽未能选中目标文本: sel=%+v", sel)
	}

	// 新鲜剪贴板存在时，活动终端选区仍应优先。
	h.a.lastCopiedText = "FRESH_CLIP_IGNORED"
	h.a.lastCopiedAt = time.Now()
	h.a.lastCopiedTabID = h.a.tabs[0].id
	h.a.lastCopiedPaneID = p.id
	h.a.openAIExplainFromActivePane()
	h.pump("等待选区报错分析完成", func() bool { return !h.a.ai.loading && len(seenBodies) > 0 })
	if !strings.Contains(h.a.ai.contextSource, "当前选区") {
		t.Fatalf("期望 contextSource 标明当前选区，实际=%q", h.a.ai.contextSource)
	}
	if !strings.Contains(h.a.ai.contextError, "SELECTED_BOOM_LINE") || strings.Contains(h.a.ai.contextError, "FRESH_CLIP_IGNORED") {
		t.Fatalf("期望优先提取当前选区而非近期复制，实际=%q", h.a.ai.contextError)
	}
	if !strings.Contains(seenBodies[len(seenBodies)-1], "SELECTED_BOOM_LINE") {
		t.Fatalf("AI 请求体应包含当前选区内容，实际=%s", seenBodies[len(seenBodies)-1])
	}
}
