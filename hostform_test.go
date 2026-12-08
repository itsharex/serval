package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"serval/core/hosts"
	"serval/core/keys"
	"serval/core/vault"

	"github.com/egoist/mygo/ui"
)

// devHost 返回保险库里的 dev 主机。
func (h *harness) devHost() hosts.Host { return h.host("dev") }

// trustAndWait 信任指纹（如果问了），等待会话建立，期间不应再询问密码。
func (h *harness) trustAndWait(before int) {
	h.t.Helper()
	h.pump("指纹或会话", func() bool { return len(h.a.prompts) > 0 || len(h.a.tabs) == before+1 || h.a.auth.open.Peek() })
	if len(h.a.prompts) > 0 {
		h.click("信任并连接")
	}
	h.pump("会话建立", func() bool { return len(h.a.tabs) == before+1 || h.a.auth.open.Peek() })
	if h.a.auth.open.Peek() {
		h.t.Fatalf("不应再询问密码或口令: %q", h.a.auth.message)
	}
}

// vaultFileContains 报告保险库文件里是否出现了 s 的明文。
func (h *harness) vaultFileContains(s string) bool {
	raw, err := os.ReadFile(filepath.Join(h.dir, "vault.json"))
	if err != nil {
		h.t.Fatal(err)
	}
	return strings.Contains(string(raw), s)
}

// 添加主机时选择密码登录并填写密码：密码加密存进保险库，连接时不再询问。
func TestPasswordHostUsesSavedPassword(t *testing.T) {
	h := newHarness(t)
	h.click("新建")
	h.tt.Frame()
	h.click("添加主机")
	f := &h.a.form
	f.address.Set("127.0.0.1")
	f.user.Set("tester")
	f.name.Set("pw-host")
	f.port.Set(strings.TrimPrefix(h.devHost().Target(), "tester@127.0.0.1:"))
	f.auth.Set(1)
	f.password.Set(testPassword)
	h.tt.Frame()
	h.click("添加")
	if h.a.form.open.Peek() {
		t.Fatalf("保存失败: %q", h.a.form.err.Peek())
	}
	if saved := h.host("pw-host"); saved.Auth != hosts.AuthPassword || saved.Password != testPassword {
		t.Fatalf("saved=%+v", saved)
	}
	if h.vaultFileContains(testPassword) || h.vaultFileContains("pw-host") {
		t.Fatal("保险库文件里不应出现密码或主机名的明文")
	}

	h.click("pw-host")
	h.trustAndWait(0)

	// 编辑时提示已保存；清除后保险库里就没有了。
	h.a.openEdit(h.host("pw-host"))
	h.tt.Frame()
	if !h.a.form.passwordSaved.Peek() || !h.tt.HasText("清除") {
		t.Fatalf("编辑表单应提示密码已保存: %q", h.tt.Texts())
	}
	if box, ok := h.tt.Find("编辑主机"); ok {
		h.tt.Scroll(ui.Point{X: box.X + 100, Y: box.Y + 120}, 0, 260)
		h.tt.Frame()
	}
	h.click("清除")
	h.click("保存")
	if h.host("pw-host").Password != "" {
		t.Fatal("清除后保险库里仍有密码")
	}
}

// 第一次保存秘密时设置主密码：取消则表单还在；设置后数据加密，重启后本机记住的密钥自动解锁。
func TestFirstSecretAsksForMasterPassword(t *testing.T) {
	h := newBareHarness(t)
	if !h.vaultFileContains("tester") {
		t.Fatal("还没设置主密码时，主机信息以明文保存（不含任何秘密）")
	}
	h.click("新建")
	h.tt.Frame()
	h.click("添加主机")
	f := &h.a.form
	f.address.Set("10.0.0.5")
	f.user.Set("ops")
	f.name.Set("db")
	f.auth.Set(1)
	f.password.Set("db-secret")
	h.tt.Frame()
	h.click("添加")
	h.tt.Frame()
	if !h.a.setup.open.Peek() || !h.tt.HasText("设置主密码") {
		t.Fatalf("保存密码前应先设置主密码: %q", h.tt.Texts())
	}
	if h.host("db").ID != "" {
		t.Fatal("设置主密码之前不应保存带密码的主机")
	}
	h.click("取消")
	h.tt.Frame()
	if !h.a.form.open.Peek() || h.a.form.password.Peek() != "db-secret" {
		t.Fatal("取消设置主密码后应回到表单，内容保留")
	}

	h.click("添加")
	h.tt.Frame()
	s := &h.a.setup
	s.password.Set("first master pw")
	s.confirm.Set("different")
	h.tt.Frame()
	h.click("设置并继续")
	if !strings.Contains(h.a.setup.err.Peek(), "不一致") {
		t.Fatalf("err=%q", h.a.setup.err.Peek())
	}
	s.confirm.Set("first master pw")
	h.tt.Frame()
	h.click("设置并继续")
	h.tt.Frame()
	if !h.a.setup.busy.Peek() || !h.tt.HasText("正在设置…") {
		t.Fatalf("派生期间按钮应显示正在设置并处于处理中: busy=%v texts=%q", h.a.setup.busy.Peek(), h.tt.Texts())
	}
	// 重复调用不会触发第二次。
	h.a.submitSetup()
	h.pump("设置主密码完成", func() bool { return !h.a.setup.open.Peek() })
	if h.a.setup.open.Peek() || h.a.form.open.Peek() || h.host("db").Password != "db-secret" {
		t.Fatalf("设置主密码后应继续保存主机: setup=%v form=%v", h.a.setup.open.Peek(), h.a.form.open.Peek())
	}
	if h.a.vault.State() != vault.Unlocked || h.vaultFileContains("db-secret") || h.vaultFileContains("tester") {
		t.Fatal("设置主密码后全部记录都应加密")
	}

	// 默认勾选了“在这台设备上记住”：重启后自动解锁。
	h.reopen()
	if h.a.vault.State() != vault.Unlocked || h.host("db").Password != "db-secret" {
		t.Fatalf("记住后重启应自动解锁: state=%v", h.a.vault.State())
	}

	// 不记住：重启后是锁定页面，主机列表不可见。
	h.device.Delete(rememberedKeyName(h.a.vault.ID()))
	h.reopen()
	if h.a.vault.State() != vault.Locked || !h.tt.HasText("Serval 已锁定") || h.tt.HasText("ops@10.0.0.5") {
		t.Fatalf("没有记住时应显示锁定页面，且看不到主机: %q", h.tt.Texts())
	}
	h.a.unlock.password.Set("wrong master")
	h.a.unlock.remember.Set(false)
	h.tt.Frame()
	h.click("解锁")
	h.tt.Frame()
	if !h.a.unlock.busy.Peek() || !h.tt.HasText("正在解锁…") || h.a.unlock.password.Peek() != "" {
		t.Fatalf("解锁派生期间应显示正在解锁并清空密码输入: busy=%v texts=%q", h.a.unlock.busy.Peek(), h.tt.Texts())
	}
	// 重复点击或调用不触发第二次。
	h.a.submitUnlock()
	h.pump("解锁错误结果", func() bool { return !h.a.unlock.busy.Peek() })
	if !strings.Contains(h.a.unlock.err.Peek(), "不正确") || h.a.unlock.password.Peek() != "" {
		t.Fatalf("err=%q", h.a.unlock.err.Peek())
	}
	h.a.unlock.password.Set("first master pw")
	h.tt.Frame()
	h.click("解锁")
	h.pump("解锁成功", func() bool { return !h.a.unlock.busy.Peek() && h.a.vault.State() == vault.Unlocked })
	if h.a.vault.State() != vault.Unlocked || !h.tt.HasText("ops@10.0.0.5") {
		t.Fatalf("解锁后应显示主机: %q", h.tt.Texts())
	}
	if _, err := h.device.Get(rememberedKeyName(h.a.vault.ID())); err == nil {
		t.Error("解锁时没勾选记住，不应保存密钥")
	}
}

// 连接时勾选“记住密码”而保险库还没有主密码：先设置主密码，再继续连接并保存。
func TestRememberFromPromptSetsUpMasterPassword(t *testing.T) {
	h := newBareHarness(t)
	h.enterPassword(testPassword)
	h.tt.Frame()
	if !h.a.setup.open.Peek() {
		t.Fatal("勾选记住密码时应先设置主密码")
	}
	h.a.setup.password.Set("a master pw")
	h.a.setup.confirm.Set("a master pw")
	h.tt.Frame()
	h.click("设置并继续")
	h.pump("主机密钥询问", func() bool { return len(h.a.prompts) > 0 })
	h.click("信任并连接")
	h.pump("会话建立", func() bool { return len(h.a.tabs) == 1 })
	if h.devHost().Password != testPassword {
		t.Fatal("连接成功后应保存密码")
	}
}

// 连接时输入密码并勾选记住：连接成功后才保存，下次直接连。
func TestRememberPasswordFromPrompt(t *testing.T) {
	h := newHarness(t)
	h.enterPassword("wrong")
	h.pump("主机密钥询问", func() bool { return len(h.a.prompts) > 0 })
	h.click("信任并连接")
	h.pump("再次询问", func() bool { return h.a.auth.open.Peek() && h.a.auth.message != "" })
	if h.devHost().Password != "" {
		t.Fatal("输错的密码不应保存")
	}
	if !h.a.auth.remember.Peek() {
		t.Error("记住密码应默认勾选")
	}
	h.a.auth.secret.Set(testPassword)
	h.tt.Frame()
	h.click("连接")
	h.pump("会话建立", func() bool { return len(h.a.tabs) == 1 })
	if h.devHost().Password != testPassword {
		t.Fatal("连接成功后应保存密码")
	}

	h.a.closeAll()
	h.tt.Frame()
	h.click("dev")
	h.trustAndWait(0)
}

func TestUncheckedRememberDoesNotSave(t *testing.T) {
	h := newHarness(t)
	h.click("dev")
	h.pump("密码询问", func() bool { return h.a.auth.open.Peek() })
	h.a.auth.secret.Set(testPassword)
	h.a.auth.remember.Set(false)
	h.tt.Frame()
	h.click("连接")
	h.pump("主机密钥询问", func() bool { return len(h.a.prompts) > 0 })
	h.click("信任并连接")
	h.pump("会话建立", func() bool { return len(h.a.tabs) == 1 })
	if h.devHost().Password != "" {
		t.Fatal("没勾选记住却保存了密码")
	}
}

// 保存的密码失效（服务器改了密码）时说清楚，重新输入后覆盖旧的。
func TestWrongSavedPasswordAsksAgain(t *testing.T) {
	h := newHarness(t)
	dev := h.devHost()
	dev.Password = "old"
	h.a.apply(hostChange(dev))
	h.tt.Frame()
	h.click("dev")
	h.pump("主机密钥询问", func() bool { return len(h.a.prompts) > 0 })
	h.click("信任并连接")
	h.pump("再次询问", func() bool { return h.a.auth.open.Peek() })
	if !strings.Contains(h.a.auth.message, "保存的密码不正确") {
		t.Fatalf("提示 = %q", h.a.auth.message)
	}
	h.a.auth.secret.Set(testPassword)
	h.tt.Frame()
	h.click("连接")
	h.pump("会话建立", func() bool { return len(h.a.tabs) == 1 })
	if h.devHost().Password != testPassword {
		t.Fatal("应覆盖旧密码")
	}
}

// 右键菜单：编辑、复制（连同密码）、删除（先确认，连同密码）。
func TestHostMenuEditDuplicateDelete(t *testing.T) {
	h := newHarness(t)
	h.a.openAdd()
	f := &h.a.form
	f.address.Set("10.9.9.9")
	f.user.Set("ops")
	f.name.Set("billing")
	f.group.Set("支付")
	f.auth.Set(1)
	f.password.Set("s3cret")
	h.tt.Frame()
	h.click("添加")
	h.tt.Frame()
	if !h.tt.HasText("支付") {
		t.Errorf("侧栏应出现新分组: %q", h.tt.Texts())
	}
	original := h.host("billing")

	if err := h.tt.RightClick("billing"); err != nil {
		t.Fatal(err)
	}
	if err := h.chooseMenu("编辑"); err != nil {
		t.Fatalf("%v，菜单: %q", err, h.menuItems())
	}
	h.tt.Frame()
	if h.a.form.editing.Peek() != original.ID || h.a.form.address.Peek() != "10.9.9.9" || h.a.form.auth.Peek() != 1 {
		t.Fatalf("编辑表单没有带出原值: editing=%q addr=%q auth=%d", h.a.form.editing.Peek(), h.a.form.address.Peek(), h.a.form.auth.Peek())
	}
	h.a.form.name.Set("billing-api")
	h.tt.Frame()
	h.click("保存")
	if got := h.host("billing-api"); got.ID != original.ID || got.Password != "s3cret" {
		t.Fatalf("编辑应保留 ID 和密码: %+v", got)
	}

	h.tt.Frame()
	h.tt.RightClick("billing-api")
	if err := h.chooseMenu("复制"); err != nil {
		t.Fatal(err)
	}
	h.tt.Frame()
	if h.a.form.name.Peek() != "billing-api 副本" || h.a.form.editing.Peek() != "" {
		t.Fatalf("复制表单 = name=%q editing=%q", h.a.form.name.Peek(), h.a.form.editing.Peek())
	}
	h.click("添加")
	duplicate := h.host("billing-api 副本")
	if duplicate.ID == "" || duplicate.ID == original.ID || duplicate.Password != "s3cret" {
		t.Fatalf("复制应新增主机并沿用密码: %+v", duplicate)
	}

	h.tt.Frame()
	h.tt.RightClick("billing-api")
	if err := h.chooseMenu("删除"); err != nil {
		t.Fatal(err)
	}
	h.tt.Frame()
	if !h.tt.HasText("删除 billing-api？") {
		t.Fatalf("删除前应确认: %q", h.tt.Texts())
	}
	h.click("删除")
	h.tt.Frame()
	if h.host("billing-api").ID != "" || h.host("billing-api 副本").ID == "" {
		t.Fatalf("hosts=%+v", h.a.hosts)
	}
	for _, x := range h.onDisk() {
		if x.ID == original.ID {
			t.Fatal("删除应写进保险库文件")
		}
	}
}

func TestFormValidation(t *testing.T) {
	h := newHarness(t)
	h.a.openAdd()
	h.a.form.address.Set("1.1.1.1")
	h.a.form.user.Set("u")
	h.a.form.name.Set("dev")
	h.tt.Frame()
	h.click("添加")
	if !strings.Contains(h.a.form.err.Peek(), "已经有一台叫 dev") {
		t.Fatalf("err=%q", h.a.form.err.Peek())
	}
	h.a.form.name.Set("k")
	h.a.form.auth.Set(2)
	h.tt.Frame()
	if !h.tt.HasText("还没有私钥。在侧栏的“密钥”里添加私钥文件或生成新密钥，就能在这里选择。") {
		t.Errorf("没有私钥时应指引去添加: %q", h.tt.Texts())
	}
	h.click("添加")
	if !strings.Contains(h.a.form.err.Peek(), "选一把私钥") {
		t.Fatalf("私钥登录没选私钥应报错: %q", h.a.form.err.Peek())
	}
}

// 改名时同步更新其他主机 ProxyJump 中的名称引用，并在表单里提示影响的主机数。
func TestRenameHostUpdatesJumpReferences(t *testing.T) {
	h := newHarness(t,
		hosts.Host{ID: "b", Name: "bastion", Address: "10.0.0.1", Port: 22, User: "ops"},
		hosts.Host{ID: "w1", Name: "web-1", Address: "10.0.0.2", Port: 22, User: "ops", ProxyJump: "bastion"},
		hosts.Host{ID: "w2", Name: "web-2", Address: "10.0.0.3", Port: 22, User: "ops", ProxyJump: "bastion,gw:2222"},
	)
	h.a.openEdit(h.host("bastion"))
	h.tt.Frame()
	if h.tt.HasText("将同时更新") {
		t.Fatal("还没改名时不应显示更新跳板机提示")
	}

	h.a.form.name.Set("bastion-prod")
	h.tt.Frame()
	if !h.tt.HasText("将同时更新 2 台主机的跳板机设置。") {
		t.Fatalf("表单应提示将更新 2 台主机: %q", h.tt.Texts())
	}
	h.click("保存")
	h.tt.Frame()

	if got := h.host("web-1").ProxyJump; got != "bastion-prod" {
		t.Fatalf("web-1 ProxyJump = %q，期望 bastion-prod", got)
	}
	if got := h.host("web-2").ProxyJump; got != "bastion-prod,gw:2222" {
		t.Fatalf("web-2 ProxyJump = %q，期望 bastion-prod,gw:2222", got)
	}
	route, err := hosts.ResolveRoute(h.host("web-1"), h.a.hosts, h.a.localUser)
	if err != nil || len(route) != 1 || route[0].ID != "b" || route[0].Name != "bastion-prod" {
		t.Fatalf("改名后应能正常解析跳板机链路: route=%+v err=%v", route, err)
	}
}

// 转发 ssh-agent 默认折叠在高级设置里且关闭；展开并勾选后能看到风险提示，保存后写进主机记录，再次编辑自动展开并仍然勾选。
func TestForwardAgentOptionWarnsAndPersists(t *testing.T) {
	h := newHarness(t)
	h.a.openEdit(h.devHost())
	h.tt.Frame()
	if h.a.form.forwardAgent.Peek() || h.a.form.showSSHAdv.Peek() {
		t.Fatalf("转发 ssh-agent 和高级设置应默认关闭: forward=%v adv=%v", h.a.form.forwardAgent.Peek(), h.a.form.showSSHAdv.Peek())
	}
	if h.tt.HasText("只在信任这台机器时保持开启。") || h.tt.HasText("转发 ssh-agent") {
		t.Fatal("未展开高级设置且未开启时不应展示高级项和风险提示")
	}
	if box, ok := h.tt.Find("协议"); ok {
		h.tt.Scroll(ui.Point{X: box.X + 50, Y: box.Y + 50}, 0, 400)
		h.tt.Frame()
	}
	h.click("▸ 高级设置")
	h.tt.Frame()
	if box, ok := h.tt.Find("▾ 高级设置"); ok {
		h.tt.Scroll(ui.Point{X: box.X + 20, Y: box.Y + 10}, 0, 400)
		h.tt.Frame()
	}
	h.click("转发 ssh-agent")
	h.tt.Frame()
	if !h.a.form.forwardAgent.Peek() || !h.tt.HasText("只在信任这台机器时保持开启。") {
		t.Fatalf("勾选后应打开选项并提示风险: on=%v texts=%q", h.a.form.forwardAgent.Peek(), h.tt.Texts())
	}
	h.click("保存")
	h.tt.Frame()
	if h.a.form.open.Peek() {
		t.Fatalf("保存失败: %s", h.a.form.err.Peek())
	}
	if !h.devHost().ForwardAgent {
		t.Fatal("转发选项应写入主机记录")
	}
	h.a.openEdit(h.devHost())
	h.tt.Frame()
	if !h.a.form.showSSHAdv.Peek() || !h.a.form.forwardAgent.Peek() || !h.tt.HasText("只在信任这台机器时保持开启。") {
		t.Fatal("再次编辑应自动展开高级设置并继续提示风险")
	}
}

func TestParseHostAddressPaste(t *testing.T) {
	tests := []struct {
		raw      string
		wantOK   bool
		wantUser string
		wantAddr string
		wantPort string
	}{
		{raw: "deploy@10.0.0.8:2222", wantOK: true, wantUser: "deploy", wantAddr: "10.0.0.8", wantPort: "2222"},
		{raw: "ssh ops@bastion.example.com", wantOK: true, wantUser: "ops", wantAddr: "bastion.example.com", wantPort: ""},
		{raw: "ssh://root@db.internal:2200", wantOK: true, wantUser: "root", wantAddr: "db.internal", wantPort: "2200"},
		{raw: "example.com", wantOK: false},
	}
	for _, tc := range tests {
		u, addr, port, ok := parseHostAddressPaste(tc.raw)
		if ok != tc.wantOK || u != tc.wantUser || addr != tc.wantAddr || port != tc.wantPort {
			t.Fatalf("parseHostAddressPaste(%q) = (%q, %q, %q, %v), want (%q, %q, %q, %v)",
				tc.raw, u, addr, port, ok, tc.wantUser, tc.wantAddr, tc.wantPort, tc.wantOK)
		}
	}

	// 验证在主机地址输入框内输入 user@host:port 后自动拆分为用户名、地址与端口。
	h := newHarness(t)
	h.a.openAdd()
	h.tt.Frame()
	h.tt.Type("ops@192.168.10.20:2222")
	h.tt.Frame()
	if h.a.form.user.Peek() != "ops" || h.a.form.address.Peek() != "192.168.10.20" || h.a.form.port.Peek() != "2222" {
		t.Fatalf("地址栏自动拆分失败: user=%q address=%q port=%q", h.a.form.user.Peek(), h.a.form.address.Peek(), h.a.form.port.Peek())
	}
}

func TestHostFormDistroPersistsAndDisplays(t *testing.T) {
	h := newHarness(t)
	h.a.openEdit(h.devHost())
	h.tt.Frame()
	h.a.form.distro.Set(hosts.DistroUbuntu)
	h.click("保存")
	h.tt.Frame()
	if h.a.form.open.Peek() {
		t.Fatalf("保存失败: %s", h.a.form.err.Peek())
	}
	saved := h.devHost()
	if saved.Distro != hosts.DistroUbuntu {
		t.Fatalf("Distro 未正确写入主机: %+v", saved)
	}
	h.a.openEdit(saved)
	h.tt.Frame()
	if h.a.form.distro.Peek() != hosts.DistroUbuntu {
		t.Fatalf("再次编辑时 Distro 未保留: %q", h.a.form.distro.Peek())
	}
}

func TestHostFormProtocolTelnetAndSerial(t *testing.T) {
	h := newHarness(t)

	// 1. 添加 Telnet 主机
	h.click("新建")
	h.tt.Frame()
	h.click("添加主机")
	h.tt.Frame()
	f := &h.a.form
	f.protoIdx.Set(1)
	f.name.Set("my-telnet")
	f.address.Set("127.0.0.1")
	f.port.Set("") // 留空应默认为 23
	h.tt.Frame()
	h.click("添加")
	h.tt.Frame()
	if h.a.form.open.Peek() {
		t.Fatalf("Telnet 保存失败: %s", h.a.form.err.Peek())
	}
	telnetHost := h.host("my-telnet")
	if telnetHost.Protocol != hosts.ProtocolTelnet || telnetHost.Port != 23 {
		t.Fatalf("Telnet 属性异常: %+v", telnetHost)
	}

	// 编辑 Telnet 主机，确认表单回显与安全提示
	h.a.openEdit(telnetHost)
	h.tt.Frame()
	if h.a.form.protoIdx.Peek() != 1 {
		t.Fatalf("编辑时 protoIdx 应为 1, 得到 %d", h.a.form.protoIdx.Peek())
	}
	if !h.tt.HasText("Telnet 不加密") {
		t.Fatal("选择 Telnet 时应显示明文安全提示")
	}
	h.click("取消")
	h.tt.Frame()

	// 2. 添加串口主机并设置高级参数 7E2
	h.click("新建")
	h.tt.Frame()
	h.click("添加主机")
	h.tt.Frame()
	f = &h.a.form
	f.protoIdx.Set(2)
	f.name.Set("my-serial")
	f.address.Set("/dev/ttyUSB0")
	f.baudRateText.Set("57600")
	h.tt.Frame()
	h.click("▸ 高级串口参数")
	h.tt.Frame()
	f.dataBitsText.Set("7")
	f.parityText.Set(parityOption("E"))
	f.stopBitsText.Set("2")
	h.tt.Frame()
	h.click("添加")
	h.tt.Frame()
	if h.a.form.open.Peek() {
		t.Fatalf("Serial 保存失败: %s", h.a.form.err.Peek())
	}
	serialHost := h.host("my-serial")
	if serialHost.Protocol != hosts.ProtocolSerial || serialHost.BaudRate != 57600 ||
		serialHost.DataBits != 7 || serialHost.Parity != "E" || serialHost.StopBits != 2 {
		t.Fatalf("Serial 属性异常: %+v", serialHost)
	}

	// 编辑 Serial 主机，确认表单回显
	h.a.openEdit(serialHost)
	h.tt.Frame()
	if h.a.form.protoIdx.Peek() != 2 || h.a.form.baudRateText.Peek() != "57600" ||
		h.a.form.dataBitsText.Peek() != "7" || h.a.form.stopBitsText.Peek() != "2" {
		t.Fatalf("编辑时 Serial 回显异常: proto=%d baud=%q data=%q stop=%q",
			h.a.form.protoIdx.Peek(), h.a.form.baudRateText.Peek(), h.a.form.dataBitsText.Peek(), h.a.form.stopBitsText.Peek())
	}
}

// TestNonSSHTabCapabilitiesSafety 验证非 SSH（Telnet/串口）标签不会因拆分崩溃，且隐藏文件/监控/拆分按钮。
func TestNonSSHTabCapabilitiesSafety(t *testing.T) {
	h := newHarness(t)
	h.click("新建")
	h.tt.Frame()
	h.click("本地终端")
	h.tt.Frame()
	if len(h.a.tabs) != 1 {
		t.Fatalf("预期 1 个标签，实际 %d", len(h.a.tabs))
	}
	tb := h.a.tabs[0]
	// 模拟 Telnet/串口会话（非本地、无 SSH client）
	tb.local = false
	tb.client = nil
	tb.setHost(hosts.Host{ID: "telnet-1", Name: "switch-telnet", Address: "10.0.0.1", Port: 23, Protocol: hosts.ProtocolTelnet})
	h.tt.Frame()

	for _, txt := range h.tt.Texts() {
		if strings.Contains(txt, "向右拆分") || strings.Contains(txt, "向下拆分") ||
			strings.Contains(txt, "文件（") || strings.Contains(txt, "服务器监控") {
			t.Fatalf("非 SSH 标签不应显示拆分、文件或监控按钮，界面出现: %q", txt)
		}
	}

	// 直接调用 split、toggleFiles、toggleMonitor 不得崩溃或打开无效抽屉
	h.a.split(tb, false)
	if tb.root.leaves() != 1 {
		t.Fatalf("非 SSH 标签不应拆分窗格: leaves=%d", tb.root.leaves())
	}
	h.a.toggleFiles()
	if h.a.filesOpen.Peek() {
		t.Fatal("非 SSH 标签不应打开文件抽屉")
	}
	h.a.toggleMonitor(tb)
	if tb.monitorOpen.Peek() {
		t.Fatal("非 SSH 标签不应开启服务器监控")
	}
}

func TestHostFormGroupChipsTagsAndProductionHint(t *testing.T) {
	h := newHarness(t,
		hosts.Host{ID: "existing", Name: "existing", Address: "10.0.0.8", Port: 22, User: "ops", Group: "核心机房", Tags: []string{"prod", "db"}},
	)
	h.a.openAdd()
	h.tt.Frame()

	// 生产模式旁应有清晰说明
	if !h.tt.HasText("开启后显示红色警示标记；加入广播前需二次确认；AI 执行高危命令前强制拦截提示。") {
		t.Fatalf("表单缺少生产模式说明: %q", h.tt.Texts())
	}

	// 点击已有分组胶囊，自动填入分组输入
	h.click("选择分组 核心机房")
	h.tt.Frame()
	if h.a.form.group.Peek() != "核心机房" {
		t.Fatalf("点击已有分组胶囊后 group=%q", h.a.form.group.Peek())
	}

	// 点击已有标签胶囊并再追加新标签，保存后写入 Host.Tags
	h.click("标签 prod")
	h.tt.Frame()
	h.a.form.tagsText.Update(func(s string) string { return s + ", canary" })
	h.a.form.address.Set("10.0.0.9")
	h.a.form.user.Set("ops")
	h.a.form.name.Set("canary-api")
	h.tt.Frame()
	h.click("添加")
	h.tt.Frame()
	if h.a.form.open.Peek() {
		t.Fatalf("保存失败: %s", h.a.form.err.Peek())
	}
	saved := h.host("canary-api")
	if saved.Group != "核心机房" || !slices.Equal(saved.Tags, []string{"prod", "canary"}) {
		t.Fatalf("分组或标签未正确保存: %+v", saved)
	}
}

func TestHostFormImportKeyInlineAndJumpRoutePreview(t *testing.T) {
	plainKey, err := keys.Generate(keys.Ed25519, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	plainPath := filepath.Join(t.TempDir(), "plain_ed25519")
	if err := os.WriteFile(plainPath, []byte(plainKey.PrivateKey), 0o600); err != nil {
		t.Fatal(err)
	}

	encKey, err := keys.Generate(keys.Ed25519, "", "", "kp")
	if err != nil {
		t.Fatal(err)
	}
	encPath := filepath.Join(t.TempDir(), "enc_ed25519")
	if err := os.WriteFile(encPath, []byte(encKey.PrivateKey), 0o600); err != nil {
		t.Fatal(err)
	}

	h := newHarness(t, hosts.Host{ID: "gw", Name: "gw", Address: "10.1.1.1", Port: 2222, User: "jump"})
	h.a.chooseKeyFile = func() (string, error) { return plainPath, nil }

	// 1. 添加表单内无私钥时点击“从文件导入私钥”，导入无口令私钥直接选上且不退出主机表单
	h.a.openAdd()
	h.tt.Frame()
	if box, ok := h.tt.Find("添加主机"); ok {
		h.tt.Scroll(ui.Point{X: box.X + 100, Y: box.Y + 120}, 0, 260)
		h.tt.Frame()
	}
	h.click("从文件导入私钥")
	h.pump("内联导入无口令私钥", func() bool { return len(h.a.keys) == 1 })
	if !h.a.form.open.Peek() || h.a.keyPanel.open.Peek() {
		t.Fatalf("导入无口令私钥后应停留在主机表单: form.open=%v keyPanel.open=%v", h.a.form.open.Peek(), h.a.keyPanel.open.Peek())
	}
	if h.a.form.keyName.Peek() != "plain_ed25519" {
		t.Fatalf("导入后未自动选中新私钥: keyName=%q", h.a.form.keyName.Peek())
	}

	// 2. 表单内已有私钥时点击“导入”导入带口令私钥：转到密钥面板输口令后自动回到主机表单并选中它
	h.a.chooseKeyFile = func() (string, error) { return encPath, nil }
	h.click("导入")
	h.pump("打开密钥面板填写口令", func() bool { return h.a.keyPanel.open.Peek() && h.a.keyPanel.pem.Peek() != "" })
	if !h.a.keyPanel.fromHostForm {
		t.Fatal("从主机表单打开密钥面板应标记 fromHostForm")
	}
	h.a.keyPanel.passphrase.Set("kp")
	h.tt.Frame()
	h.click("添加")
	h.pump("带口令私钥保存并回到主机表单", func() bool { return !h.a.keyPanel.open.Peek() && h.a.form.open.Peek() })
	if h.a.form.keyName.Peek() != "enc_ed25519" {
		t.Fatalf("回到主机表单后应选中新导入私钥，实际 %q", h.a.form.keyName.Peek())
	}

	// 3. 跳板机展示标签包含地址信息，同时跳板链路预览可见，且保存回 Host.ProxyJump 的仍是规范主机名
	f := &h.a.form
	f.name.Set("app-inner")
	f.address.Set("10.2.2.2")
	f.user.Set("ops")
	if box, ok := h.tt.Find("添加主机"); ok {
		h.tt.Scroll(ui.Point{X: box.X + 100, Y: box.Y + 120}, 0, 300)
		h.tt.Frame()
	}
	h.click("添加跳板机")
	h.tt.Frame()
	vals, labels := h.a.jumpChoices(f, 0)
	gwIdx := slices.Index(vals, "gw")
	if gwIdx < 0 || !strings.Contains(labels[gwIdx], "jump@10.1.1.1:2222") {
		t.Fatalf("跳板机选项标签应带出地址信息: vals=%v labels=%v", vals, labels)
	}
	j := slices.Clone(f.jumps.Peek())
	j[0] = "gw"
	f.jumps.Set(j)
	h.tt.Frame()
	if !h.tt.HasText("本机") || !h.tt.HasText("app-inner") {
		t.Fatalf("应展示跳板机链路预览: %q", h.tt.Texts())
	}
	h.click("添加")
	h.tt.Frame()
	if h.a.form.open.Peek() {
		t.Fatalf("保存主机失败: %s", h.a.form.err.Peek())
	}
	if got := h.host("app-inner"); got.ProxyJump != "gw" || got.KeyID != h.a.keys[1].ID {
		t.Fatalf("规范名称或私钥 ID 未正确保存: %+v", got)
	}
}

func TestLogonScriptAutoRunsInSSH(t *testing.T) {
	h := newHarness(t)
	h.a.openEdit(h.devHost())
	h.tt.Frame()
	h.a.form.logonScript.Set("echo LOGON_OK-$((10+5))")
	h.tt.Frame()
	h.click("保存")
	h.tt.Frame()
	if h.host("dev").LogonScript != "echo LOGON_OK-$((10+5))" {
		t.Fatalf("登录后脚本未保存: %+v", h.host("dev"))
	}

	tb := h.connectDev()
	h.pump("登录后自动执行脚本输出", func() bool {
		return tb.focus != nil && tb.focus.term != nil && strings.Contains(tb.focus.term.Text(), "LOGON_OK-15")
	})
}

func TestHostFormAuthAutoPasswordAndTestConn(t *testing.T) {
	h := newHarness(t)
	dev := h.devHost()

	h.a.openAdd()
	h.tt.Frame()
	if h.a.form.auth.Peek() != 0 {
		t.Fatalf("默认认证应为自动模式 (0)，实际 %d", h.a.form.auth.Peek())
	}
	if _, ok := h.tt.Find("密码"); !ok {
		t.Fatalf("自动认证模式下也应显示密码输入框: %q", h.tt.Texts())
	}

	h.a.form.name.Set("dev-testconn")
	h.a.form.address.Set(dev.Address)
	h.a.form.port.Set(fmt.Sprint(dev.Port))
	h.a.form.user.Set(dev.User)
	h.a.form.password.Set(testPassword)
	h.tt.Frame()

	h.click("测试连接")
	h.pump("测试连接弹出主机指纹确认", func() bool { return len(h.a.prompts) > 0 })
	if h.tt.HasText("测试连接") || !h.tt.HasText("信任并连接") {
		t.Fatalf("确认指纹弹窗出现时主机表单应让位: %q", h.tt.Texts())
	}
	h.click("信任并连接")
	h.pump("测试连接成功", func() bool {
		return !h.a.form.testBusy.Peek() && h.a.form.testOK.Peek() && strings.Contains(h.a.form.testMsg.Peek(), "连接并认证成功")
	})
	if !h.tt.HasText(h.a.form.testMsg.Peek()) {
		t.Fatalf("表单内应展示成功反馈: msg=%q texts=%q", h.a.form.testMsg.Peek(), h.tt.Texts())
	}

	// 错误端口时“测试连接”应失败并展示错误，不关闭表单
	h.a.form.port.Set("1")
	h.tt.Frame()
	h.click("测试连接")
	h.pump("测试连接失败", func() bool {
		return !h.a.form.testBusy.Peek() && !h.a.form.testOK.Peek() && h.a.form.testMsg.Peek() != ""
	})
	if !h.a.form.open.Peek() {
		t.Fatal("测试失败后表单应保持打开")
	}

	// 恢复正确端口并保存，验证自动模式也保存了输入的密码
	h.a.form.port.Set(fmt.Sprint(dev.Port))
	h.tt.Frame()
	h.click("添加")
	h.tt.Frame()
	saved := h.host("dev-testconn")
	if saved.Auth != hosts.AuthAuto || saved.Password != testPassword {
		t.Fatalf("自动模式保存的认证/密码不正确: %+v", saved)
	}
}
