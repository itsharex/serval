package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"serval/core/hosts"
	"serval/core/keys"
	"serval/core/vault"
	"serval/internal/devsshd"

	"golang.org/x/crypto/ssh"
)

// keyServer 生成一把私钥写到磁盘，并启动只认这把钥匙的开发服务器。
func keyServer(t *testing.T, passphrase string) (keyPath string, server *devsshd.Server, k keys.Key) {
	t.Helper()
	k, err := keys.Generate(keys.Ed25519, "", "", passphrase)
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	keyPath = filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(keyPath, []byte(k.PrivateKey), 0o600); err != nil {
		t.Fatal(err)
	}
	server, err = devsshd.Start(devsshd.Options{AuthorizedKey: pub})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	return keyPath, server, k
}

// addHostWithKey 用表单添加一台用私钥登录的主机。
func (h *harness) addHostWithKey(name string, server *devsshd.Server, keyName string) {
	h.t.Helper()
	h.a.openAdd()
	f := &h.a.form
	f.address.Set("127.0.0.1")
	f.port.Set(fmt.Sprint(server.Addr().Port))
	f.user.Set("tester")
	f.name.Set(name)
	f.auth.Set(2)
	f.keyName.Set(keyName)
	h.tt.Frame()
	h.click("添加")
	if h.a.form.open.Peek() {
		h.t.Fatalf("添加主机失败: %q", h.a.form.err.Peek())
	}
}

// 选择私钥文件导入（带口令），再在主机里选它：连接时不问任何东西。
func TestImportKeyFileAndConnect(t *testing.T) {
	keyPath, server, generated := keyServer(t, "kp")
	h := newHarness(t)
	h.a.chooseKeyFile = func() (string, error) { return keyPath, nil }

	h.click("密钥")
	h.tt.Frame()
	if !h.tt.HasText("还没有私钥") {
		t.Fatalf("空密钥库应有说明: %q", h.tt.Texts())
	}
	h.click("添加私钥")
	h.click("选择文件…")
	h.pump("读入私钥文件", func() bool { return h.a.keyPanel.pem.Peek() != "" })
	if h.a.keyPanel.name.Peek() != "id_ed25519" {
		t.Errorf("名称应默认用文件名，实际 %q", h.a.keyPanel.name.Peek())
	}
	h.tt.Frame()
	if !h.tt.HasText("保存口令（不保存时，每次连接都询问）") {
		t.Fatalf("加了口令的私钥应出现口令输入框: %q", h.tt.Texts())
	}
	h.click("添加")
	if !strings.Contains(h.a.keyPanel.err.Peek(), "口令") {
		t.Fatalf("没填口令应提示: %q", h.a.keyPanel.err.Peek())
	}
	h.a.keyPanel.passphrase.Set("wrong")
	h.tt.Frame()
	h.click("添加")
	if !strings.Contains(h.a.keyPanel.err.Peek(), "口令不正确") {
		t.Fatalf("口令错误应提示: %q", h.a.keyPanel.err.Peek())
	}
	h.a.keyPanel.passphrase.Set("kp")
	h.tt.Frame()
	h.click("添加")
	if len(h.a.keys) != 1 || h.a.keys[0].Fingerprint != generated.Fingerprint || h.a.keys[0].Passphrase != "kp" {
		t.Fatalf("keys=%+v err=%q", h.a.keys, h.a.keyPanel.err.Peek())
	}
	if h.vaultFileContains("PRIVATE KEY") || h.vaultFileContains("kp\"") {
		t.Fatal("私钥和口令不应以明文出现在保险库文件里")
	}
	// 原文件删掉也不影响使用：私钥已经在保险库里。
	os.Remove(keyPath)
	h.click("完成")

	h.addHostWithKey("keyed", server, "id_ed25519")
	if got := h.host("keyed"); got.KeyID != h.a.keys[0].ID || got.Auth != hosts.AuthKey {
		t.Fatalf("host=%+v", got)
	}
	h.click("keyed")
	h.trustAndWait(0)
}

// 只有一把私钥时，添加主机的表单直接选上它。
func TestSingleKeyIsPreselected(t *testing.T) {
	h := newHarness(t)
	k, _ := keys.Generate(keys.Ed25519, "only", "", "")
	k.ID = "k1"
	h.a.apply(keyChange(k))
	h.a.openAdd()
	if h.a.form.keyName.Peek() != "only" {
		t.Fatalf("keyName=%q", h.a.form.keyName.Peek())
	}
}

// 口令不保存：连接时询问，勾选记住后存到私钥上，下次不再问。
func TestUnsavedPassphraseIsAskedAndRemembered(t *testing.T) {
	_, server, generated := keyServer(t, "kp")
	h := newHarness(t)
	generated.ID, generated.Name, generated.Passphrase = "k1", "work", ""
	h.a.apply(keyChange(generated))
	h.addHostWithKey("keyed", server, "work")

	h.click("keyed")
	h.pump("口令询问", func() bool { return h.a.auth.open.Peek() })
	if !h.a.auth.passphrase || !h.tt.HasText("记住口令（加密保存在保险库里）") {
		t.Fatalf("应询问私钥口令: %q", h.tt.Texts())
	}
	h.a.auth.secret.Set("kp")
	h.tt.Frame()
	h.click("连接")
	h.trustAndWait(0)
	if k, _ := h.a.keyByID("k1"); k.Passphrase != "kp" {
		t.Fatal("勾选记住后应把口令保存到私钥上")
	}
	if h.host("keyed").Password != "" {
		t.Error("私钥登录不应保存密码")
	}
}

// 生成新密钥后直接显示公钥，复制到剪贴板。
func TestGenerateKeyAndCopyPublicKey(t *testing.T) {
	h := newHarness(t)
	h.a.openKeys()
	h.tt.Frame()
	h.click("添加私钥")
	h.click("生成新密钥")
	h.a.keyPanel.name.Set("laptop")
	h.tt.Frame()
	h.click("生成")
	h.pump("生成完成", func() bool { return h.a.keyPanel.page.Peek() == keyDetail })
	if len(h.a.keys) != 1 || h.a.keys[0].Name != "laptop" || h.a.keys[0].Type != ssh.KeyAlgoED25519 {
		t.Fatalf("keys=%+v", h.a.keys)
	}
	k := h.a.keys[0]
	if !h.tt.HasText(k.PublicKey) {
		t.Fatalf("生成后应显示公钥: %q", h.tt.Texts())
	}
	h.click("复制公钥")
	if h.tt.Clipboard() != k.PublicKey {
		t.Fatalf("剪贴板 = %q", h.tt.Clipboard())
	}
	if !strings.HasSuffix(k.PublicKey, " tester@"+strings.TrimSuffix(hostname(t), ".local")) {
		t.Errorf("公钥末尾应带“用户@主机名”: %q", k.PublicKey)
	}

	// 重命名
	h.a.keyPanel.rename.Set("laptop-2026")
	h.tt.Frame()
	h.click("保存")
	if h.a.keys[0].Name != "laptop-2026" || h.a.keyPanel.page.Peek() != keyList {
		t.Fatalf("重命名失败: %+v", h.a.keys)
	}
}

func hostname(t *testing.T) string {
	name, err := os.Hostname()
	if err != nil {
		t.Skip(err)
	}
	return name
}

// 删除正在使用的私钥：先确认，删除后这些主机改回“自动”认证，不会指向不存在的私钥。
func TestDeleteKeyInUse(t *testing.T) {
	h := newHarness(t)
	k, _ := keys.Generate(keys.Ed25519, "old", "", "")
	k.ID = "k1"
	h.a.apply(keyChange(k), hostChange(hosts.Host{ID: "x", Name: "x", Address: "10.0.0.1", Port: 22, User: "u",
		Auth: hosts.AuthKey, KeyID: "k1", Group: defaultGroup}))
	h.a.openKeys()
	h.tt.Frame()
	if !h.tt.HasText("ED25519  1 台主机在用") {
		t.Errorf("列表应显示使用情况: %q", h.tt.Texts())
	}
	h.a.showKey("k1")
	h.tt.Frame()
	h.click("删除私钥")
	h.tt.Frame()
	if !h.tt.HasText("删除私钥 old？") {
		t.Fatalf("删除前应确认: %q", h.tt.Texts())
	}
	h.click("删除")
	h.tt.Frame()
	if len(h.a.keys) != 0 {
		t.Fatal("私钥应已删除")
	}
	if got := h.host("x"); got.KeyID != "" || got.Auth != hosts.AuthAuto {
		t.Fatalf("主机应改回自动认证: %+v", got)
	}
}

// 第一次添加私钥时设置主密码，私钥不会写进未加密的保险库。
func TestFirstKeyAsksForMasterPassword(t *testing.T) {
	h := newBareHarness(t)
	k, _ := keys.Generate(keys.Ed25519, "", "", "")
	h.a.openKeys()
	h.tt.Frame()
	h.click("添加私钥")
	h.a.keyPanel.pem.Set(k.PrivateKey)
	h.tt.Frame()
	h.click("添加")
	h.tt.Frame()
	if !h.a.setup.open.Peek() || len(h.a.keys) != 0 {
		t.Fatal("添加私钥前应先设置主密码")
	}
	h.a.setup.password.Set("some master")
	h.a.setup.confirm.Set("some master")
	h.tt.Frame()
	h.click("设置并继续")
	h.pump("设置主密码并添加私钥", func() bool { return !h.a.setup.open.Peek() })
	if len(h.a.keys) != 1 || h.a.keys[0].Name != "ed25519" {
		t.Fatalf("设置主密码后应继续添加私钥: %+v", h.a.keys)
	}
	if h.vaultFileContains("PRIVATE KEY") {
		t.Fatal("私钥不应以明文写入")
	}
}

func TestPastingPublicKeyIsExplained(t *testing.T) {
	h := newHarness(t)
	k, _ := keys.Generate(keys.Ed25519, "", "", "")
	h.a.openKeys()
	h.tt.Frame()
	h.click("添加私钥")
	h.a.keyPanel.pem.Set(k.PublicKey)
	h.tt.Frame()
	h.click("添加")
	if !strings.Contains(h.a.keyPanel.err.Peek(), ".pub") {
		t.Fatalf("err=%q", h.a.keyPanel.err.Peek())
	}
}

func TestPanelsOverflowScrollAndLayout(t *testing.T) {
	h := newHarness(t)
	h.tt.Resize(1100, 720)
	var changes []keys.Key
	_ = changes
	baseKey, _ := keys.Generate(keys.Ed25519, "base", "", "")
	for i := 0; i < 15; i++ {
		k := baseKey
		k.ID = fmt.Sprintf("k-%02d", i)
		k.Name = fmt.Sprintf("key-%02d", i)
		if err := h.a.apply(keyChange(k)); err != nil {
			t.Fatal(err)
		}
		if err := h.a.apply(proxyChange(hosts.Proxy{
			ID:      fmt.Sprintf("px-%02d", i),
			Name:    fmt.Sprintf("proxy-%02d", i),
			Kind:    hosts.ProxySOCKS5,
			Address: "127.0.0.1",
			Port:    1080 + i,
		})); err != nil {
			t.Fatal(err)
		}
		if err := h.a.apply(snippetChange(snippet{
			ID:   fmt.Sprintf("sn-%02d", i),
			Name: fmt.Sprintf("snippet-%02d", i),
			Body: fmt.Sprintf("echo %d", i),
		})); err != nil {
			t.Fatal(err)
		}
	}

	assertFits := func(name string) {
		t.Helper()
		h.tt.Frame()
		doneBox, ok := h.tt.Find("完成")
		if !ok {
			t.Fatalf("%s 找不到完成按钮", name)
		}
		if doneBox.Y+doneBox.H > 720 {
			t.Fatalf("%s 过多条目把完成按钮挤出窗口: doneBox=%+v", name, doneBox)
		}
	}

	h.a.openKeys()
	assertFits("密钥列表")
	h.a.keyPanel = keyPanel{}

	h.a.openProxies()
	assertFits("代理列表")
	h.a.proxyPanel = proxyPanel{}

	h.a.openSnippets()
	assertFits("片段列表")
	h.a.snippetPanel = snippetPanel{}
}

// 生成 ML-DSA-44 + Ed25519（带口令）与 ML-DSA-87（PKCS#8 无独立口令）抗量子密钥并真实连接开发 SSH 服务器。
func TestGeneratePostQuantumKeys(t *testing.T) {
	h := newHarness(t)

	// 1. 生成 ML-DSA-44 + Ed25519 复合抗量子密钥（带口令）
	h.a.openKeys()
	h.tt.Frame()
	h.click("添加私钥")
	h.click("生成新密钥")
	h.click("ML-DSA-44 + Ed25519")
	h.a.keyPanel.name.Set("pq-hybrid")
	h.a.keyPanel.passphrase.Set("pq-pass")
	h.tt.Frame()
	h.click("生成")
	h.pump("复合抗量子密钥生成完成", func() bool { return h.a.keyPanel.page.Peek() == keyDetail })
	if len(h.a.keys) != 1 {
		t.Fatalf("期望 1 把密钥，实际=%+v", h.a.keys)
	}
	k1 := h.a.keys[0]
	if k1.Type != ssh.KeyAlgoMLDSA44Ed25519 || !k1.IsPostQuantum() {
		t.Fatalf("复合密钥类型异常: type=%q pq=%v", k1.Type, k1.IsPostQuantum())
	}
	if !strings.HasPrefix(k1.PublicKey, ssh.KeyAlgoMLDSA44Ed25519+" ") {
		t.Fatalf("复合公钥格式异常: %q", k1.PublicKey)
	}
	if !h.tt.HasText("抗量子") || !h.tt.HasText("ML-DSA-44 + Ed25519") {
		t.Fatalf("详情页应展示抗量子标签与算法名: %q", h.tt.Texts())
	}
	if h.vaultFileContains("PRIVATE KEY") || h.vaultFileContains("pq-pass") {
		t.Fatal("抗量子私钥和口令不应明文写入 vault.json")
	}

	pub1, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k1.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	srv1, err := devsshd.Start(devsshd.Options{AuthorizedKey: pub1})
	if err != nil {
		t.Fatal(err)
	}
	defer srv1.Close()

	h.click("返回")
	h.click("完成")
	h.addHostWithKey("host-pq-hybrid", srv1, "pq-hybrid")
	h.click("host-pq-hybrid")
	h.trustAndWait(0)
	if h.a.tabs[0].client == nil || !h.a.tabs[0].client.IsPostQuantumKEX() {
		t.Fatalf("复合抗量子连接应默认协商抗量子密钥交换: %+v", h.a.tabs[0].client)
	}
	h.tt.Frame()
	if !h.tt.HasText("PQ") {
		t.Fatalf("状态栏应显示 PQ 抗量子标识: %q", h.tt.Texts())
	}

	// 2. 生成 ML-DSA-87 纯后量子最高安全级密钥（隐藏独立口令框，PKCS#8 由保险库加密保护）
	h.a.openKeys()
	h.tt.Frame()
	h.click("添加私钥")
	h.click("生成新密钥")
	h.click("ML-DSA-87")
	h.tt.Frame()
	if h.tt.HasText("私钥口令") || !h.tt.HasText("暂不支持附加独立口令") {
		t.Fatalf("ML-DSA-87 应隐藏独立口令框并说明保险库加密: %q", h.tt.Texts())
	}
	h.a.keyPanel.name.Set("pq-l5")
	h.tt.Frame()
	h.click("生成")
	h.pump("ML-DSA-87 密钥生成完成", func() bool { return h.a.keyPanel.page.Peek() == keyDetail })
	if len(h.a.keys) != 2 {
		t.Fatalf("期望 2 把密钥，实际=%+v", h.a.keys)
	}
	var k2 keys.Key
	for _, x := range h.a.keys {
		if x.Name == "pq-l5" {
			k2 = x
		}
	}
	if k2.Type != ssh.KeyAlgoMLDSA87 || !k2.IsPostQuantum() || !strings.Contains(k2.PrivateKey, "BEGIN PRIVATE KEY") {
		t.Fatalf("ML-DSA-87 密钥格式异常: %+v", k2)
	}
	pub2, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k2.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	srv2, err := devsshd.Start(devsshd.Options{AuthorizedKey: pub2})
	if err != nil {
		t.Fatal(err)
	}
	defer srv2.Close()

	h.click("返回")
	h.click("完成")
	h.addHostWithKey("host-pq-l5", srv2, "pq-l5")
	h.click("host-pq-l5")
	h.trustAndWait(1)
}

// 验证私钥详情里的主密码重验、明文查看/自动隐藏、剪贴板防覆盖自动清空、以及 0600/0644 导出。
func TestPrivateKeyViewCopyAndExport(t *testing.T) {
	h := newHarness(t)
	h.tt.Resize(1100, 820)
	h.a.secretClipTTL = 80 * time.Millisecond
	h.a.secretRevealTTL = 160 * time.Millisecond

	exportDir := t.TempDir()
	h.a.chooseKeySavePath = func(defaultName string) (string, error) {
		return filepath.Join(exportDir, defaultName), nil
	}

	k, err := keys.Generate(keys.MLDSA44Ed25519, "sec-key", "tester@serval", "secret-pass")
	if err != nil {
		t.Fatal(err)
	}
	k.ID = vault.NewID()
	if err := h.a.apply(keyChange(k)); err != nil {
		t.Fatal(err)
	}

	h.a.openKeys()
	h.a.showKey(k.ID)
	h.tt.Frame()

	// 默认隐藏私钥与保存的口令
	if h.tt.HasText("BEGIN OPENSSH PRIVATE KEY") || h.tt.HasText("secret-pass") {
		t.Fatalf("解锁前不应明文渲染私钥或口令: %q", h.tt.Texts())
	}
	if !h.tt.HasText("私钥受主密码保护") {
		t.Fatalf("应展示私钥受保护遮罩层: %q", h.tt.Texts())
	}

	// 1. 点击查看私钥，先输错主密码
	h.click("查看私钥")
	h.tt.Frame()
	if !h.a.keyPanel.verifyOpen.Peek() || !h.tt.HasText("验证主密码以继续") {
		t.Fatalf("应弹出主密码核验区: %q", h.tt.Texts())
	}
	h.a.keyPanel.verifyPassword.Set("wrong-master")
	h.tt.Frame()
	h.click("验证并继续")
	h.pump("错误主密码提示", func() bool {
		return !h.a.keyPanel.verifyBusy.Peek() && strings.Contains(h.a.keyPanel.verifyErr.Peek(), "不正确")
	})
	if h.a.keyPanel.privateUnlocked.Peek() {
		t.Fatal("主密码错误不应解锁私钥展示")
	}

	// 2. 输入正确主密码解锁
	h.a.keyPanel.verifyPassword.Set(masterPassword)
	h.tt.Frame()
	h.click("验证并继续")
	h.pump("验证通过并展示私钥", func() bool { return h.a.keyPanel.privateUnlocked.Peek() })
	if !h.tt.HasText("BEGIN OPENSSH PRIVATE KEY") {
		t.Fatalf("验证后应展示完整私钥 PEM: %q", h.tt.Texts())
	}

	// 3. 查看并复制保存的口令，确认剪贴板到期自动清空
	h.click("查看口令")
	h.tt.Frame()
	if !h.tt.HasText("secret-pass") {
		t.Fatalf("应展示已保存的私钥口令: %q", h.tt.Texts())
	}
	h.click("复制口令")
	h.tt.Frame()
	if h.tt.Clipboard() != "secret-pass" {
		t.Fatalf("剪贴板应为私钥口令，实际=%q", h.tt.Clipboard())
	}
	h.pump("剪贴板口令自动清空", func() bool { return h.tt.Clipboard() == "" })

	// 4. 复制私钥后立刻覆盖剪贴板，定时器不应误删用户新内容
	h.click("复制私钥")
	h.tt.Frame()
	if h.tt.Clipboard() != k.PrivateKey {
		t.Fatalf("剪贴板应为完整私钥")
	}
	h.tt.SetClipboard("keep-user-clipboard")
	time.Sleep(110 * time.Millisecond)
	h.tt.Frame()
	if h.tt.Clipboard() != "keep-user-clipboard" {
		t.Fatalf("剪贴板已被用户覆盖，不应被定时器清空，实际=%q", h.tt.Clipboard())
	}

	// 5. 导出私钥（0600）与公钥（0644）
	h.click("导出私钥…")
	privPath := filepath.Join(exportDir, "sec-key")
	h.pump("写入导出私钥文件", func() bool { _, err := os.Stat(privPath); return err == nil })
	privRaw, err := os.ReadFile(privPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(privRaw) != strings.TrimRight(k.PrivateKey, "\r\n")+"\n" {
		t.Fatal("导出的私钥内容不一致")
	}
	if info, err := os.Stat(privPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("导出私钥文件权限应为 0600，实际=%v err=%v", info.Mode().Perm(), err)
	}

	h.click("导出公钥…")
	pubPath := filepath.Join(exportDir, "sec-key.pub")
	h.pump("写入导出公钥文件", func() bool { _, err := os.Stat(pubPath); return err == nil })
	pubRaw, err := os.ReadFile(pubPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(pubRaw) != strings.TrimSpace(k.PublicKey)+"\n" {
		t.Fatalf("导出的公钥内容不一致: %q", string(pubRaw))
	}
	if info, err := os.Stat(pubPath); err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("导出公钥文件权限应为 0644，实际=%v err=%v", info.Mode().Perm(), err)
	}

	// 6. 展示计时器到期后自动隐藏私钥与口令
	h.pump("私钥到期自动隐藏", func() bool { return !h.a.keyPanel.privateUnlocked.Peek() })
	if h.tt.HasText("BEGIN OPENSSH PRIVATE KEY") || h.tt.HasText("secret-pass") {
		t.Fatalf("到期后界面应隐藏私钥与口令: %q", h.tt.Texts())
	}

	// 7. 再次解锁后返回列表，也应立即收敛隐藏状态
	h.click("查看私钥")
	h.tt.Frame()
	h.a.keyPanel.verifyPassword.Set(masterPassword)
	h.tt.Frame()
	h.click("验证并继续")
	h.pump("再次解锁私钥", func() bool { return h.a.keyPanel.privateUnlocked.Peek() })
	h.click("返回")
	h.tt.Frame()
	if h.a.keyPanel.privateUnlocked.Peek() || h.a.keyPanel.showSavedPass.Peek() {
		t.Fatal("返回列表后应立即隐藏私钥和口令状态")
	}
	if h.vaultFileContains("PRIVATE KEY") || h.vaultFileContains("secret-pass") {
		t.Fatal("私钥和口令不应明文出现在 vault.json")
	}
}

// 批量部署公钥：筛选/分组、多主机并发部署、已存在幂等、部分失败与重试、自动绑定成功主机、窄窗口适配。
func TestBatchDeployKeyToHosts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	k, err := keys.Generate(keys.MLDSA44Ed25519, "batch-pq", "", "")
	if err != nil {
		t.Fatal(err)
	}
	k.ID = "k-batch"
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.PublicKey))
	if err != nil {
		t.Fatal(err)
	}

	srvB, err := devsshd.Start(devsshd.Options{Password: testPassword, AuthorizedKey: pub})
	if err != nil {
		t.Fatal(err)
	}
	defer srvB.Close()

	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := closedLn.Addr().(*net.TCPAddr).Port
	closedLn.Close()

	h := newHarness(t)
	devHost := h.devHost()
	devHost.Name = "prod-app"
	devHost.Group = "生产"
	devHost.Password = testPassword

	stagingHost := hosts.Host{
		ID:       "h-test",
		Name:     "staging-app",
		Address:  "127.0.0.1",
		Port:     srvB.Addr().Port,
		User:     "tester",
		Auth:     hosts.AuthPassword,
		Password: testPassword,
		Group:    "测试",
	}
	downHost := hosts.Host{
		ID:       "h-down",
		Name:     "down-box",
		Address:  "127.0.0.1",
		Port:     closedPort,
		User:     "tester",
		Auth:     hosts.AuthPassword,
		Password: testPassword,
		Group:    "测试",
	}
	if err := h.a.apply(hostChange(devHost), hostChange(stagingHost), hostChange(downHost), keyChange(k)); err != nil {
		t.Fatal(err)
	}

	// 1. 先连接两台可达服务器建立信任，同时保留 prod-app 标签页以覆盖会话复用路径，关闭 staging-app 测试直连路径
	h.click("prod-app")
	h.trustAndWait(0)
	h.click("staging-app")
	h.trustAndWait(1)
	h.a.closeTab(h.a.tabs[1])
	h.tt.Frame()

	// 2. 打开批量部署页，验证分组胶囊与搜索筛选
	h.a.openKeys()
	h.a.showKey("k-batch")
	h.tt.Frame()
	h.click("部署到主机")
	h.tt.Frame()
	if h.a.keyPanel.page.Peek() != keyDeploy {
		t.Fatalf("应进入批量部署页，实际=%d", h.a.keyPanel.page.Peek())
	}

	h.click("生产")
	h.tt.Frame()
	if !h.tt.HasText("选择 prod-app") || h.tt.HasText("选择 staging-app") || h.tt.HasText("选择 down-box") {
		t.Fatalf("按生产分组筛选异常: %q", h.tt.Texts())
	}
	h.click("测试")
	h.tt.Frame()
	if !h.tt.HasText("选择 staging-app") || !h.tt.HasText("选择 down-box") || h.tt.HasText("选择 prod-app") {
		t.Fatalf("按测试分组筛选异常: %q", h.tt.Texts())
	}
	h.click("全部分组")
	h.tt.Frame()

	h.a.keyPanel.deploySearch.Set("staging")
	h.tt.Frame()
	if !h.tt.HasText("选择 staging-app") || h.tt.HasText("选择 prod-app") {
		t.Fatalf("按关键字筛选异常: %q", h.tt.Texts())
	}
	h.a.keyPanel.deploySearch.Set("")
	h.tt.Frame()

	// 全选与取消全选
	h.click("全选")
	h.tt.Frame()
	if !h.tt.HasText("已选 3 / 3 台 SSH 主机") {
		t.Fatalf("全选计数异常: %q", h.tt.Texts())
	}
	h.click("取消全选")
	h.tt.Frame()
	if !h.tt.HasText("已选 0 / 3 台 SSH 主机") {
		t.Fatalf("取消全选计数异常: %q", h.tt.Texts())
	}

	// 3. 勾选成功绑定私钥，点击一键部署全部
	h.click("部署成功后将所选主机切换为使用此私钥")
	h.tt.Frame()
	h.click("一键部署全部")
	h.pump("完成首次批量部署", func() bool {
		return !h.a.keyPanel.deployRunning.Peek() && len(h.a.keyPanel.deployStates.Peek()) == 3
	})

	authFile := filepath.Join(home, ".ssh", "authorized_keys")
	raw, err := os.ReadFile(authFile)
	if err != nil || !strings.Contains(string(raw), k.PublicKey) {
		t.Fatalf("authorized_keys 应包含部署的抗量子公钥，err=%v raw=%q", err, string(raw))
	}

	gotStates := map[string]keyDeployItem{}
	for _, it := range h.a.keyPanel.deployStates.Peek() {
		gotStates[it.HostID] = it
	}
	if gotStates["dev"].State != deployAdded && gotStates["dev"].State != deployExists {
		t.Fatalf("prod-app 应部署成功: %+v", gotStates["dev"])
	}
	if gotStates["h-test"].State != deployAdded && gotStates["h-test"].State != deployExists {
		t.Fatalf("staging-app 应部署成功: %+v", gotStates["h-test"])
	}
	if gotStates["h-down"].State != deployFailed || gotStates["h-down"].Err == "" {
		t.Fatalf("down-box 应失败并带中文错误提示: %+v", gotStates["h-down"])
	}
	if pHost := h.host("prod-app"); pHost.KeyID != "k-batch" || pHost.Auth != hosts.AuthKey {
		t.Fatalf("prod-app 应绑定为使用此私钥: %+v", pHost)
	}
	if sHost := h.host("staging-app"); sHost.KeyID != "k-batch" || sHost.Auth != hosts.AuthKey {
		t.Fatalf("staging-app 应绑定为使用此私钥: %+v", sHost)
	}
	if dHost := h.host("down-box"); dHost.KeyID != "" || dHost.Auth != hosts.AuthPassword {
		t.Fatalf("失败主机 down-box 不应绑定此私钥: %+v", dHost)
	}

	// 4. 幂等二次部署：可达主机均报告已存在
	h.click("部署成功后将所选主机切换为使用此私钥")
	h.tt.Frame()
	h.click("一键部署全部")
	h.pump("完成幂等二次批量部署", func() bool {
		return !h.a.keyPanel.deployRunning.Peek() &&
			findDeployState(h.a.keyPanel.deployStates.Peek(), "dev") == deployExists &&
			findDeployState(h.a.keyPanel.deployStates.Peek(), "h-test") == deployExists
	})

	// 5. 重试失败项：保留成功项结果并重新尝试失败项
	h.click("重试失败项")
	h.pump("重试失败项完成", func() bool { return !h.a.keyPanel.deployRunning.Peek() })
	if findDeployState(h.a.keyPanel.deployStates.Peek(), "dev") != deployExists ||
		findDeployState(h.a.keyPanel.deployStates.Peek(), "h-test") != deployExists ||
		findDeployState(h.a.keyPanel.deployStates.Peek(), "h-down") != deployFailed {
		t.Fatalf("重试后各主机状态异常: %+v", h.a.keyPanel.deployStates.Peek())
	}

	// 6. 窄窗口高度适应校验（760x420 下底部按钮不应被挤出窗口）
	h.tt.Resize(760, 420)
	h.tt.Frame()
	if box, ok := h.tt.Find("返回"); !ok || box.Y+box.H > 420 {
		t.Fatalf("窄窗口下批量部署底部操作栏超出窗口: ok=%v box=%+v", ok, box)
	}
}

func findDeployState(items []keyDeployItem, id string) keyDeployState {
	it, _ := findDeployItem(items, id)
	return it.State
}
