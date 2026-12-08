package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"serval/core/hosts"
	"serval/core/keys"
	"serval/core/vault"
	"serval/design"
	"serval/locales"

	"github.com/egoist/mygo/plugins/loading"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 密钥面板的页面。
const (
	keyList = iota
	keyAdd
	keyDetail
	keyDeploy
)

// 查看、复制或导出敏感密钥材料前待执行的操作类型。
const (
	keyActionNone = iota
	keyActionRevealPrivate
	keyActionCopyPrivate
	keyActionExportPrivate
	keyActionRevealPass
	keyActionCopyPass
)

type keyDeployState int

const (
	deployQueued keyDeployState = iota
	deployRunning
	deployAdded
	deployExists
	deployFailed
	deployCanceled
)

type keyDeployItem struct {
	HostID   string
	HostName string
	State    keyDeployState
	Err      string
}

type keyGenOption struct {
	index int
	kind  string
	key   string
	title string
	badge string
	desc  string
}

var keyGenOptions = []keyGenOption{
	{
		index: 0,
		kind:  keys.Ed25519,
		key:   "keyType:ed25519",
		title: "Ed25519",
		badge: "通用推荐",
		desc:  "快速安全，几乎所有 SSH 服务器均支持",
	},
	{
		index: 1,
		kind:  keys.MLDSA44Ed25519,
		key:   "keyType:mldsa44-ed25519",
		title: "ML-DSA-44 + Ed25519",
		badge: "抗量子推荐",
		desc:  "复合抗量子签名，兼容 OpenSSH 10.6+，支持口令",
	},
	{
		index: 2,
		kind:  keys.MLDSA87,
		key:   "keyType:mldsa-87",
		title: "ML-DSA-87",
		badge: "NIST L5",
		desc:  "纯后量子最高安全级（PKCS#8），由保险库加密保护",
	},
	{
		index: 3,
		kind:  keys.RSA4096,
		key:   "keyType:rsa4096",
		title: "RSA 4096",
		badge: "传统兼容",
		desc:  "兼容老旧设备与早期版本 SSH 服务器",
	},
}

func keyGenKind(idx int) string {
	for _, opt := range keyGenOptions {
		if opt.index == idx {
			return opt.kind
		}
	}
	return keys.Ed25519
}

const (
	deployGroupAll       = "__all__"
	deployGroupUngrouped = "__none__"
)

// maxKeyFile 是私钥文件的大小上限。正常的私钥只有几 KB，选错了大文件时直接拒绝。
const maxKeyFile = 64 << 10

// keyPanel 是“密钥”面板：管理保险库里的私钥、查看导出与批量部署公钥。
type keyPanel struct {
	open *ui.Signal[bool]
	page *ui.Signal[int]

	// 添加页
	genIndex       *ui.Signal[int] // 生成类型：0 Ed25519，1 ML-DSA-44+Ed25519，2 ML-DSA-87，3 RSA 4096
	name           *ui.Signal[string]
	pem            *ui.Signal[string]
	passphrase     *ui.Signal[string]
	showPassphrase *ui.Signal[bool]
	savePassphrase *ui.Signal[bool]
	busy           *ui.Signal[bool] // 正在后台生成密钥
	err            *ui.Signal[string]

	// 详情页与敏感材料核验
	detail          *ui.Signal[string] // 正在查看的私钥 ID
	rename          *ui.Signal[string]
	deleting        *ui.Signal[*keys.Key]
	addingMode      *ui.Signal[int] // Segmented 的选中项：0 导入已有私钥，1 生成新密钥
	privateUnlocked *ui.Signal[bool]
	showSavedPass   *ui.Signal[bool]
	verifyOpen      *ui.Signal[bool]
	verifyPassword  *ui.Signal[string]
	verifyShowPass  *ui.Signal[bool]
	verifyBusy      *ui.Signal[bool]
	verifyErr       *ui.Signal[string]
	exportBusy      *ui.Signal[bool]
	// fromHostForm 表示从主机表单行内发起导入，保存后自动选中并返回主机表单。
	fromHostForm        bool
	pendingSecretAction int
	revealTimer         *time.Timer

	// 批量部署页
	deployKeyID      *ui.Signal[string]
	deploySearch     *ui.Signal[string]
	deployGroup      *ui.Signal[string]
	deploySelected   *ui.Set[string]
	deployBindHost   *ui.Signal[bool]
	deployRunning    *ui.Signal[bool]
	deployStates     *ui.Signal[[]keyDeployItem]
	deployReturnPage int
	deployGen        uint64
	deployCancel     context.CancelFunc
}

func (p *keyPanel) init() {
	if p.open != nil {
		return
	}
	p.open = ui.NewSignal(false)
	p.page = ui.NewSignal(keyList)
	p.genIndex = ui.NewSignal(0)
	p.name = ui.NewSignal("")
	p.pem = ui.NewSignal("")
	p.passphrase = ui.NewSignal("")
	p.showPassphrase = ui.NewSignal(false)
	p.savePassphrase = ui.NewSignal(true)
	p.busy = ui.NewSignal(false)
	p.err = ui.NewSignal("")
	p.detail = ui.NewSignal("")
	p.rename = ui.NewSignal("")
	p.deleting = ui.NewSignalFunc[*keys.Key](nil, func(x, y *keys.Key) bool { return x == y })
	p.addingMode = ui.NewSignal(0)
	p.privateUnlocked = ui.NewSignal(false)
	p.showSavedPass = ui.NewSignal(false)
	p.verifyOpen = ui.NewSignal(false)
	p.verifyPassword = ui.NewSignal("")
	p.verifyShowPass = ui.NewSignal(false)
	p.verifyBusy = ui.NewSignal(false)
	p.verifyErr = ui.NewSignal("")
	p.exportBusy = ui.NewSignal(false)
	p.deployKeyID = ui.NewSignal("")
	p.deploySearch = ui.NewSignal("")
	p.deployGroup = ui.NewSignal(deployGroupAll)
	p.deploySelected = ui.NewSet[string]()
	p.deployBindHost = ui.NewSignal(false)
	p.deployRunning = ui.NewSignal(false)
	p.deployStates = ui.NewSignalFunc([]keyDeployItem(nil), slices.Equal)
}

// stopTimers 停止私钥展示倒计时并取消进行中的批量部署；对零值结构体保持空指针安全。
func (p *keyPanel) stopTimers() {
	if p.revealTimer != nil {
		p.revealTimer.Stop()
		p.revealTimer = nil
	}
	if p.deployCancel != nil {
		p.deployCancel()
		p.deployCancel = nil
	}
	p.deployGen++
}

func (p *keyPanel) clearSecretView() {
	if p.revealTimer != nil {
		p.revealTimer.Stop()
		p.revealTimer = nil
	}
	p.pendingSecretAction = keyActionNone
	if p.open == nil {
		return
	}
	p.privateUnlocked.Set(false)
	p.showSavedPass.Set(false)
	p.verifyOpen.Set(false)
	p.verifyPassword.Set("")
	p.verifyShowPass.Set(false)
	p.verifyBusy.Set(false)
	p.verifyErr.Set("")
}

func (p *keyPanel) resetDeploy() {
	if p.deployCancel != nil {
		p.deployCancel()
		p.deployCancel = nil
	}
	p.deployGen++
	if p.open == nil {
		return
	}
	p.deployKeyID.Set("")
	p.deployReturnPage = keyList
	p.deploySearch.Set("")
	p.deployGroup.Set(deployGroupAll)
	p.deploySelected.Clear()
	p.deployBindHost.Set(false)
	p.deployRunning.Set(false)
	p.deployStates.Set(nil)
}

func (p *keyPanel) resetFields() {
	p.init()
	p.clearSecretView()
	p.resetDeploy()
	p.page.Set(keyList)
	p.genIndex.Set(0)
	p.name.Set("")
	p.pem.Set("")
	p.passphrase.Set("")
	p.showPassphrase.Set(false)
	p.savePassphrase.Set(true)
	p.busy.Set(false)
	p.err.Set("")
	p.detail.Set("")
	p.rename.Set("")
	p.addingMode.Set(0)
	p.exportBusy.Set(false)
	p.fromHostForm = false
}

func (p *keyPanel) reset() {
	p.resetFields()
	p.open.Set(false)
	p.deleting.Set(nil)
}

func (p *keyPanel) isGenerate() bool {
	return p.addingMode != nil && p.addingMode.Peek() == 1
}

// openKeys 打开密钥面板。
func (a *app) openKeys() {
	a.keyPanel.reset()
	a.keyPanel.open.Set(true)
}

func (a *app) startAddKey() {
	p := &a.keyPanel
	p.clearSecretView()
	p.resetDeploy()
	p.page.Set(keyAdd)
	p.err.Set("")
	p.name.Set("")
	p.pem.Set("")
	p.passphrase.Set("")
	p.showPassphrase.Set(false)
	p.savePassphrase.Set(true)
	p.addingMode.Set(0)
	p.genIndex.Set(0)
}

func (a *app) showKey(id string) {
	p := &a.keyPanel
	p.clearSecretView()
	k, _ := a.keyByID(id)
	p.page.Set(keyDetail)
	p.detail.Set(id)
	p.rename.Set(k.Name)
	p.err.Set("")
}

func (a *app) showKeyForPrivate(id string) {
	a.showKey(id)
	if k, ok := a.keyByID(id); ok {
		a.requestKeySecretAction(k, keyActionRevealPrivate)
	}
}

func (a *app) resetKeyRevealTimer() {
	p := &a.keyPanel
	if p.revealTimer != nil {
		p.revealTimer.Stop()
		p.revealTimer = nil
	}
	if a.post == nil {
		return
	}
	p.revealTimer = time.AfterFunc(a.effectiveSecretRevealTTL(), func() {
		a.post(func() {
			a.keyPanel.clearSecretView()
		})
	})
}

func (a *app) requestKeySecretAction(k keys.Key, action int) {
	p := &a.keyPanel
	if a.vault == nil || a.vault.State() == vault.Unprotected || p.privateUnlocked.Peek() {
		p.privateUnlocked.Set(true)
		a.resetKeyRevealTimer()
		a.executeKeySecretAction(k, action)
		return
	}
	p.pendingSecretAction = action
	p.verifyPassword.Set("")
	p.verifyShowPass.Set(false)
	p.verifyErr.Set("")
	p.verifyBusy.Set(false)
	p.verifyOpen.Set(true)
}

func (a *app) submitVerifyMasterForKey() {
	p := &a.keyPanel
	if p.verifyBusy.Peek() {
		return
	}
	pw := p.verifyPassword.Peek()
	if pw == "" {
		p.verifyErr.Set("请输入主密码")
		return
	}
	if a.vault == nil {
		return
	}
	keyID := p.detail.Peek()
	action := p.pendingSecretAction
	v := a.vault
	vctx := a.vaultContext()
	p.verifyBusy.Set(true)
	p.verifyErr.Set("")
	go func() {
		err := v.VerifyPassword(pw)
		if a.post == nil {
			return
		}
		a.post(func() {
			kp := &a.keyPanel
			if kp.verifyBusy == nil {
				return
			}
			kp.verifyBusy.Set(false)
			if !a.vaultOpen() || vctx.Err() != nil || !kp.open.Peek() || kp.page.Peek() != keyDetail || kp.detail.Peek() != keyID {
				kp.verifyPassword.Set("")
				return
			}
			if err != nil {
				kp.verifyPassword.Set("")
				kp.verifyErr.Set("主密码不正确，请重试")
				return
			}
			kp.verifyPassword.Set("")
			kp.verifyErr.Set("")
			kp.verifyOpen.Set(false)
			kp.pendingSecretAction = keyActionNone
			kp.privateUnlocked.Set(true)
			a.resetKeyRevealTimer()
			if cur, ok := a.keyByID(keyID); ok {
				a.executeKeySecretAction(cur, action)
			}
		})
	}()
}

func (a *app) executeKeySecretAction(k keys.Key, action int) {
	switch action {
	case keyActionRevealPrivate:
		// 私钥已解锁并启动自动隐藏计时器。
	case keyActionCopyPrivate:
		a.copySecretToClipboard(k.PrivateKey, "已复制私钥")
	case keyActionExportPrivate:
		a.exportKeyFile(k, false)
	case keyActionRevealPass:
		a.keyPanel.showSavedPass.Set(true)
	case keyActionCopyPass:
		a.copySecretToClipboard(k.Passphrase, "已复制私钥口令")
	}
}

func safeExportKeyFilename(k keys.Key, public bool) string {
	var b strings.Builder
	prevUnderscore := false
	for _, r := range strings.TrimSpace(k.Name) {
		isASCIIAlphaNum := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if isASCIIAlphaNum || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
			prevUnderscore = false
			continue
		}
		if !prevUnderscore {
			b.WriteByte('_')
			prevUnderscore = true
		}
	}
	base := strings.Trim(b.String(), "._")
	if base == "" {
		base = "serval_key"
	}
	if public {
		if strings.HasSuffix(base, ".pub") {
			return base
		}
		return base + ".pub"
	}
	return base
}

func writePublicKeyFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".serval-pub-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// exportKeyFile 通过系统保存对话框导出公钥（0644）或私钥（0600），不泄露密钥内容到日志或提示。
func (a *app) exportKeyFile(k keys.Key, public bool) {
	p := &a.keyPanel
	if p.exportBusy.Peek() {
		return
	}
	pick := a.chooseKeySavePath
	if pick == nil {
		a.toast(ui.Toast{Title: "导出失败", Description: "当前平台未配置保存文件对话框。", Type: "error"})
		return
	}
	var content string
	if public {
		content = strings.TrimSpace(k.PublicKey)
		if content == "" {
			a.toast(ui.Toast{Title: "无法导出公钥", Description: "这把密钥没有可用的公钥内容。", Type: "error"})
			return
		}
		content += "\n"
	} else {
		content = strings.TrimRight(k.PrivateKey, "\r\n")
		if content == "" {
			a.toast(ui.Toast{Title: "无法导出私钥", Description: "这把密钥没有可用的私钥内容。", Type: "error"})
			return
		}
		content += "\n"
	}

	defaultName := safeExportKeyFilename(k, public)
	vctx := a.vaultContext()
	p.exportBusy.Set(true)
	go func() {
		path, err := pick(defaultName)
		if err == nil && path != "" {
			if mkErr := os.MkdirAll(filepath.Dir(path), 0o700); mkErr != nil {
				err = mkErr
			} else if public {
				err = writePublicKeyFile(path, []byte(content))
			} else {
				err = writePrivateFile(path, []byte(content))
			}
		}
		if a.post == nil {
			return
		}
		a.post(func() {
			if a.keyPanel.exportBusy != nil {
				a.keyPanel.exportBusy.Set(false)
			}
			if !a.vaultOpen() || vctx.Err() != nil {
				return
			}
			if err != nil {
				a.toast(ui.Toast{Title: "导出失败", Description: err.Error(), Type: "error"})
				return
			}
			if path == "" {
				return
			}
			if public {
				a.toast(ui.Toast{Title: "已导出公钥", Description: filepath.Base(path)})
				return
			}
			a.toast(ui.Toast{Title: "已导出私钥（权限 0600）", Description: filepath.Base(path)})
		})
	}()
}

// pickKeyFile 弹出系统的文件选择框（默认在 ~/.ssh），把选中的私钥读进输入框。
// 选择框会阻塞，放在后台，结果回到主线程。
func (a *app) pickKeyFile() {
	pick := a.chooseKeyFile
	go func() {
		path, err := pick()
		var data []byte
		if err == nil && path != "" {
			var info os.FileInfo
			info, err = os.Stat(path)
			if err == nil && info.Size() > maxKeyFile {
				err = errors.New(locales.KeyFileTooLarge(filepath.Base(path)))
			}
			if err == nil {
				data, err = os.ReadFile(path)
			}
		}
		if a.post == nil {
			return
		}
		a.post(func() {
			p := &a.keyPanel
			if !a.vaultOpen() || !p.open.Peek() || p.page.Peek() != keyAdd || p.isGenerate() {
				return
			}
			if err != nil {
				p.err.Set(err.Error())
				return
			}
			if path == "" {
				return // 用户取消
			}
			p.pem.Set(string(data))
			p.err.Set("")
			if strings.TrimSpace(p.name.Peek()) == "" {
				p.name.Set(strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)))
			}
		})
	}()
}

// defaultPickFile 用系统文件选择框选私钥，默认打开 ~/.ssh 并显示隐藏文件。
func defaultPickFile(open func(dir string) ([]string, error)) func() (string, error) {
	return func() (string, error) {
		dir, _ := expandHome("~/.ssh")
		paths, err := open(dir)
		if err != nil || len(paths) == 0 {
			return "", err
		}
		return paths[0], nil
	}
}

func (a *app) keyNameTaken(name, exceptID string) bool {
	return slices.ContainsFunc(a.keys, func(k keys.Key) bool { return k.Name == name && k.ID != exceptID })
}

// defaultKeyName 是没填名称时的名称。
func (a *app) defaultKeyName(base string) string {
	if base == "" {
		base = locales.PrivateKey()
	}
	name := base
	for i := 2; a.keyNameTaken(name, ""); i++ {
		name = fmt.Sprintf("%s %d", base, i)
	}
	return name
}

// submitAddKey 导入或生成私钥。私钥是秘密，保险库还没有主密码时先设置。
func (a *app) submitAddKey() {
	p := &a.keyPanel
	name := strings.TrimSpace(p.name.Peek())
	if name != "" && a.keyNameTaken(name, "") {
		p.err.Set(locales.KeyNameTaken(name))
		return
	}
	if !p.isGenerate() {
		k, err := keys.Parse(name, []byte(p.pem.Peek()), p.passphrase.Peek())
		switch {
		case errors.Is(err, keys.ErrPassphraseNeeded):
			p.err.Set(locales.KeyPassphraseNeeded())
			return
		case err != nil:
			p.err.Set(err.Error())
			return
		}
		if k.Name == "" {
			k.Name = a.defaultKeyName(strings.ToLower(k.Label()))
		}
		if !p.savePassphrase.Peek() {
			k.Passphrase = "" // 不保存口令：连接时再询问
		}
		k.ID = vault.NewID()
		a.requireProtection(func() { a.storeNewKey(k, false) })
		return
	}

	kind := keyGenKind(p.genIndex.Peek())
	if name == "" {
		name = a.defaultKeyName(map[string]string{
			keys.Ed25519:        "ed25519",
			keys.MLDSA44Ed25519: "mldsa44-ed25519",
			keys.MLDSA87:        "mldsa87",
			keys.RSA4096:        "rsa",
		}[kind])
	}
	passphrase := p.passphrase.Peek()
	if !keys.SupportsPassphrase(kind) {
		passphrase = ""
	}
	comment := a.keyComment()
	// 先确保有主密码再生成，免得生成完了用户取消设置，白等一场。
	a.requireProtection(func() {
		a.keyPanel.busy.Set(true)
		a.keyPanel.err.Set("")
		go func() {
			k, err := keys.Generate(kind, name, comment, passphrase)
			a.post(func() {
				a.keyPanel.busy.Set(false)
				if !a.keyPanel.open.Peek() || a.keyPanel.page.Peek() != keyAdd {
					return
				}
				if err != nil {
					a.keyPanel.err.Set(err.Error())
					return
				}
				k.ID = vault.NewID()
				a.storeNewKey(k, true)
			})
		}()
	})
}

// keyComment 是写在新公钥末尾的说明，和 ssh-keygen 一样是“用户@主机名”，
// 方便在服务器的 authorized_keys 里认出这把钥匙。
func (a *app) keyComment() string {
	name := a.localUser
	if u, err := user.Current(); name == "" && err == nil {
		name = u.Username
	}
	if host, err := os.Hostname(); err == nil {
		return name + "@" + strings.TrimSuffix(host, ".local")
	}
	return name
}

func (a *app) storeNewKey(k keys.Key, generated bool) {
	if err := a.apply(keyChange(k)); err != nil {
		a.keyPanel.err.Set(err.Error())
		return
	}
	a.toast(ui.Toast{Title: locales.KeyAdded(k.Name)})
	if a.form.open.Peek() {
		a.form.keyName.Set(k.Name)
		if a.form.auth.Peek() == 1 {
			a.form.auth.Set(0)
		}
		if a.keyPanel.fromHostForm {
			a.keyPanel.reset()
			return
		}
	}
	if generated {
		a.showKey(k.ID) // 新生成的钥匙要先把公钥放到服务器上，直接打开详情方便复制或部署
		return
	}
	a.keyPanel.page.Set(keyList)
}

// usedBy 返回选用了这把私钥的主机。
func (a *app) usedBy(id string) []hosts.Host {
	var out []hosts.Host
	for _, h := range a.hosts {
		if h.KeyID == id {
			out = append(out, h)
		}
	}
	return out
}

func (a *app) saveKeyDetail() {
	p := &a.keyPanel
	k, ok := a.keyByID(p.detail.Peek())
	if !ok {
		p.clearSecretView()
		p.page.Set(keyList)
		return
	}
	name := strings.TrimSpace(p.rename.Peek())
	if name == "" {
		p.err.Set(locales.KeyNameRequired())
		return
	}
	if a.keyNameTaken(name, k.ID) {
		p.err.Set(locales.KeyNameTakenShort(name))
		return
	}
	if name != k.Name {
		k.Name = name
		if err := a.apply(keyChange(k)); err != nil {
			p.err.Set(err.Error())
			return
		}
	}
	p.clearSecretView()
	p.page.Set(keyList)
	p.err.Set("")
}

func (a *app) clearPassphrase(id string) {
	if k, ok := a.keyByID(id); ok {
		k.Passphrase = ""
		if err := a.apply(keyChange(k)); err != nil {
			a.keyPanel.err.Set(err.Error())
			return
		}
		a.keyPanel.showSavedPass.Set(false)
	}
}

// deleteKey 删除私钥。选用它的主机一并改回“自动”认证，同一次写入，不会出现主机指向不存在的私钥。
func (a *app) deleteKey(k keys.Key) {
	changes := []vault.Change{{ID: k.ID, Delete: true}}
	for _, h := range a.usedBy(k.ID) {
		h.KeyID = ""
		if h.Auth == hosts.AuthKey {
			h.Auth = hosts.AuthAuto
		}
		changes = append(changes, hostChange(h))
	}
	if err := a.apply(changes...); err != nil {
		a.keyPanel.err.Set(err.Error())
		return
	}
	a.keyPanel.clearSecretView()
	if a.keyPanel.deployKeyID.Peek() == k.ID {
		a.keyPanel.resetDeploy()
	}
	a.keyPanel.page.Set(keyList)
	a.toast(ui.Toast{Title: locales.KeyDeleted(k.Name)})
}

func (a *app) copyPublicKey(k keys.Key) {
	c := ui.Current()
	c.WriteClipboard(k.PublicKey)
	a.toast(ui.Toast{ID: "copy", Title: locales.KeyCopied(k.Name)})
}

// keysDialog 是密钥面板。设置主密码或批量部署时弹出的主机指纹/二次认证浮层激活时让位，内容保留。
func (a *app) keysDialog() {
	p := &a.keyPanel
	ui.Watch(p.open.Get, func(cur, prev bool) {
		if prev && !cur {
			p.resetFields()
		}
	})
	ui.Show(func() bool {
		return !a.setup.open.Get() &&
			(a.promptsHead == nil || a.promptsHead.Get() == nil) &&
			(a.challengesHead == nil || a.challengesHead.Get() == nil)
	}, func() {
		showSheetBase(p.open, []s.Attr{s.Width(560), s.Padding(22)}, func() {
			ui.DynamicOn(p.page.Get, func(page int) {
				switch page {
				case keyAdd:
					a.keyAddPage()
				case keyDetail:
					a.keyDetailPage()
				case keyDeploy:
					a.keyDeployPage()
				default:
					a.keyListPage()
				}
			})
		})
	})
	a.keyDeleteDialog()
}

func (a *app) keyListPage() {
	p := &a.keyPanel
	listSheet(listSheetConfig{
		title:      locales.KeyTitle(),
		addKey:     "keysAdd",
		addLabel:   locales.AddPrivateKey(),
		onAdd:      a.startAddKey,
		empty:      func() bool { return len(a.keysSig.Get()) == 0 },
		emptyTitle: locales.KeyEmptyTitle(),
		emptyBody:  locales.KeyEmptyBody(),
		scrollKey:  "keysListScroll",
		maxHCap:    340,
		renderRows: func() {
			ui.For(a.keysSig, func(k keys.Key) string { return k.ID }, func(k keys.Key) {
				a.keyRow(k)
			})
		},
		errText:    p.err,
		closeKey:   "keysClose",
		closeLabel: locales.Done(),
		onClose:    p.reset,
	})
}

func (a *app) sshHosts() []hosts.Host {
	var out []hosts.Host
	for _, h := range a.hosts {
		if h.EffectiveProtocol() == hosts.ProtocolSSH {
			out = append(out, h)
		}
	}
	return out
}

func (a *app) keyRow(k keys.Key) {
	menu := func(m *ui.Menu) {
		styleGlassMenu(m)
		m.Item(locales.KeyDetails()).OnClick(func() { a.showKey(k.ID) })
		m.Item(locales.CopyPublicKey()).OnClick(func() { a.copyPublicKey(k) })
		m.Item("查看 / 导出私钥").OnClick(func() { a.showKeyForPrivate(k.ID) })
		if k.PublicKey != "" && len(a.sshHosts()) > 0 {
			m.Item("部署到主机…").OnClick(func() { a.openDeployKey(k.ID, keyList) })
		}
		m.Separator()
		m.Item(locales.Delete()).Danger().OnClick(func() {
			del := k
			a.keyPanel.deleting.Set(&del)
		})
	}
	ui.Row().Key("keyline:"+k.ID).Style(
		s.Align(s.Center), s.Gap(6), s.Padding(0, 4, 0, 0), s.Radius(design.RadiusRow),
		design.Hover, s.Hover(s.Background(design.ColorHover)),
	).Children(func() {
		ui.ButtonBase().Key("key:"+k.ID).Label(k.Name).Tooltip(k.Name).
			Style(s.Grow(1), s.MinWidth(0), s.Padding(8, 10), s.Gap(10), s.Justify(s.Start), s.Align(s.Center)).
			Children(func() {
				ui.Icon(design.Icon("key-round")).Style(s.FontSize(18), s.TextColor(s.Palette.TextMuted))
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(6), s.MinWidth(0)).Children(func() {
						ui.Text(k.Name).Style(s.FontWeight(500), s.SingleLine(true), s.Ellipsis("…"), s.MinWidth(0), s.Shrink(1))
						if k.IsPostQuantum() {
							chip("抗量子", s.Palette.Accent, design.ColorAccentSoft)
						}
					})
					ui.Text(func() string {
						_ = a.hostsSig.Get()
						if n := len(a.usedBy(k.ID)); n > 0 {
							return locales.KeyHostsUsing(k.Label(), n)
						}
						return k.Label() + "  " + k.Fingerprint
					}).Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Ellipsis("…"))
				})
			}).OnClick(func() { a.showKey(k.ID) }).PopoverMenu(menu)
		ui.Button(locales.CopyPublicKey()).Key("keyCopy:" + k.ID).OnClick(func() { a.copyPublicKey(k) })
		ui.ButtonBase().Key("keyMore:"+k.ID).Label(locales.MoreActions()).
			Style(s.Width(26), s.Height(26), s.Radius(6), s.NoShrink(true), design.Hover, s.Hover(s.Background(design.ColorHover))).
			Children(func() {
				ui.Icon(design.Icon("ellipsis")).Style(s.FontSize(14), s.TextColor(s.Palette.TextMuted))
			}).PopoverMenuButton(menu, menuButtonOptions())
	})
}

func (a *app) keyAddPage() {
	c := ui.Current()
	p := &a.keyPanel
	size := c.Size()
	maxBodyH := func() float32 {
		return max(min(size.Get().Height-200, 480), 120)
	}
	isGen := func() bool { return p.addingMode.Get() == 1 }
	submitAdd := func() {
		if !p.busy.Peek() {
			a.submitAddKey()
		}
	}
	ui.Column().Style(s.Gap(12)).Children(func() {
		ui.Text(locales.AddPrivateKey()).Style(s.FontSize(design.TextHeading), s.FontWeight(600))
		ui.ScrollView().Key("keyAddScroll").Style(s.MaxHeight(maxBodyH)).Children(func() {
			ui.Column().Style(s.Gap(12), s.Padding(0, 4, 0, 0)).Children(func() {
				ui.Segmented(p.addingMode, locales.KeyImport(), locales.KeyGenerateOption()).
					Key("keyMode").
					OnChange(func() {
						p.err.Set("")
						p.passphrase.Set("")
						p.showPassphrase.Set(false)
					})
				ui.Field(locales.Name(), func() {
					ui.TextInput(p.name).
						Placeholder(func() string {
							if isGen() {
								return locales.KeyNameExample()
							}
							return locales.KeyNameFromFile()
						}).
						OnSubmit(submitAdd).
						Key("keyName").
						AutoFocus()
				})
				ui.Show(isGen,
					func() {
						ui.Field(locales.KeyType(), func() {
							ui.Box().Key("keyType").Style(
								s.Columns(s.RepeatAutoFit(s.Fr(1).Min(200))),
								s.Gap(8),
							).Children(func() {
								for _, opt := range keyGenOptions {
									opt := opt
									selected := func() bool { return p.genIndex.Get() == opt.index }
									badgeFg := s.Palette.TextMuted
									badgeBg := design.ColorChip
									if opt.index == 1 || opt.index == 2 {
										badgeFg = s.Palette.Accent
										badgeBg = design.ColorAccentSoft
									}
									ui.ButtonBase().Key(opt.key).Label(opt.title).
										Style(
											s.Padding(10, 12), s.Radius(design.RadiusRow),
											s.BorderWidth(1),
											s.BorderColor(func() s.Color {
												if selected() {
													return s.Palette.Accent
												}
												return design.ColorHairline
											}),
											s.Background(func() s.Color {
												if selected() {
													return design.ColorAccentSoft
												}
												return design.ColorHover
											}),
											s.Hover(s.BorderColor(s.Palette.Accent)),
										).Children(func() {
										ui.Column().Style(s.Gap(4)).Children(func() {
											ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
												ui.Text(opt.title).Style(s.FontWeight(600), s.FontSize(design.TextBody), s.Grow(1), s.MinWidth(0), s.SingleLine(true), s.Ellipsis("…"))
												chip(opt.badge, badgeFg, badgeBg)
											})
											ui.Text(opt.desc).Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.TextMuted))
										})
									}).OnClick(func() {
										p.genIndex.Set(opt.index)
										p.err.Set("")
										if !keys.SupportsPassphrase(opt.kind) {
											p.passphrase.Set("")
											p.showPassphrase.Set(false)
										}
									})
								}
							})
						}).Description("复合抗量子 ML-DSA-44 + Ed25519 需 OpenSSH 10.6+；纯后量子 ML-DSA-87 采用 PKCS#8 标准格式。")
						ui.Show(func() bool {
							return keys.SupportsPassphrase(keyGenKind(p.genIndex.Get()))
						}, func() {
							ui.Field(locales.KeyPassphraseOptional(), func() {
								passwordInput("keyPassphrase", "私钥口令", p.passphrase, p.showPassphrase, func(ti *ui.TextInputElement) {
									ti.OnSubmit(submitAdd)
								})
							}).Description(locales.KeyPassphraseHint())
						}, func() {
							ui.Row().Key("keyPassphraseNA").Style(design.RowCardStyle, s.Padding(10, 12), s.Gap(8), s.Align(s.Center)).Children(func() {
								ui.Icon(design.Icon("shield-check")).Style(s.FontSize(14), s.TextColor(s.Palette.Accent), s.NoShrink(true))
								ui.Text("ML-DSA-87 使用标准 PKCS#8 格式存储，私钥由 Serval 保险库主密码全库加密保护，暂不支持附加独立口令。").
									Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.TextMuted), s.Grow(1), s.MinWidth(0))
							})
						})
					},
					func() {
						ui.Field(locales.PrivateKey(), func() {
							ui.Column().Style(s.Gap(8)).Children(func() {
								ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
									ui.Button(locales.KeyChooseFile()).Key("keyPick").OnClick(a.pickKeyFile)
									ui.Text(locales.KeyPasteHint()).Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.TextMuted))
								})
								ui.TextArea(p.pem).
									Placeholder("-----BEGIN OPENSSH PRIVATE KEY-----").
									Key("keyPem").
									Style(s.Height(120), s.Font(design.FontTerminal), s.FontSize(design.TextSmall))
							})
						}).Description(locales.KeyPemHint())
						ui.Show(func() bool {
							return keys.Encrypted([]byte(strings.TrimSpace(p.pem.Get()) + "\n"))
						}, func() {
							ui.Field(locales.Passphrase(), func() {
								passwordInput("keyPassphrase", "私钥口令", p.passphrase, p.showPassphrase, func(ti *ui.TextInputElement) {
									ti.OnSubmit(submitAdd)
								})
							})
							ui.Checkbox(p.savePassphrase, locales.KeySavePassphrase()).Key("keySavePassphrase")
						})
					},
				)
			})
		})
		ui.Show(func() bool { return p.err.Get() != "" }, func() {
			ui.Text(p.err).Key("keyError").Style(s.TextColor(s.Palette.Danger))
		})
		ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
			ui.Button(locales.Back()).Key("keyBack").Disabled(p.busy).OnClick(func() {
				if p.fromHostForm {
					p.reset()
					return
				}
				p.page.Set(keyList)
				p.err.Set("")
				p.showPassphrase.Set(false)
			})
			submitLabel := func() string {
				switch {
				case p.busy.Get():
					return locales.KeyGenerating()
				case isGen():
					return locales.KeyGenerate()
				default:
					return locales.Add()
				}
			}
			ui.PrimaryButton(submitLabel).Key("keySubmit").Disabled(p.busy).OnClick(submitAdd)
		})
	})
}

func (a *app) keyDetailPage() {
	c := ui.Current()
	p := &a.keyPanel
	size := c.Size()
	maxBodyH := func() float32 {
		reserve := float32(190)
		if p.verifyOpen.Get() {
			reserve = 370
		}
		return max(min(size.Get().Height-reserve, 660), 100)
	}
	ui.DynamicOn(p.detail.Get, func(id string) {
		k, ok := a.keyByID(id)
		if !ok {
			return
		}
		currentKey := func() (keys.Key, bool) {
			_ = a.keysSig.Get()
			return a.keyByID(id)
		}
		ui.Column().Style(s.Gap(12)).Children(func() {
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Icon(design.Icon("key-round")).Style(s.FontSize(20), s.TextColor(s.Palette.TextMuted))
				ui.Text(func() string {
					if cur, ok := currentKey(); ok {
						return cur.Name
					}
					return k.Name
				}).Style(s.FontSize(design.TextHeading), s.FontWeight(600), s.Grow(1), s.MinWidth(0), s.SingleLine(true), s.Ellipsis("…"))
				if k.IsPostQuantum() {
					chip("抗量子", s.Palette.Accent, design.ColorAccentSoft)
				}
				ui.Text(k.Label()).Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
			})
			ui.ScrollView().Key("keyDetailScroll").Style(s.MaxHeight(maxBodyH)).Children(func() {
				ui.Column().Style(s.Gap(10), s.Padding(0, 4, 0, 0)).Children(func() {
					ui.Field(locales.Name(), func() {
						ui.TextInput(p.rename).OnSubmit(a.saveKeyDetail).Key("keyRename")
					})
					ui.Field(locales.KeyPublicKey(), func() {
						ui.Column().Style(s.Gap(8)).Children(func() {
							if len(k.PublicKey) > 280 {
								ui.ScrollView().Key("keyPublicScroll").Style(
									s.MaxHeight(72), s.Radius(design.RadiusRow), s.Background(design.ColorChip),
									s.BorderWidth(1), s.BorderColor(design.ColorHairline),
								).Children(func() {
									ui.Text(k.PublicKey).Key("keyPublic").Style(
										s.Font(design.FontTerminal), s.FontSize(design.TextSmall),
										s.BreakAll(true), s.Padding(8, 10),
									).Selectable()
								})
							} else {
								ui.Text(k.PublicKey).Key("keyPublic").Style(
									s.Font(design.FontTerminal), s.FontSize(design.TextSmall),
									s.BreakAll(true), s.Padding(8, 10), s.Radius(design.RadiusRow), s.Background(design.ColorChip),
								).Selectable()
							}
							ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
								ui.Button(locales.CopyPublicKey()).Key("keyCopyDetail").OnClick(func() { a.copyPublicKey(k) })
								ui.Button("导出公钥…").Key("keyExportPub").Disabled(p.exportBusy).OnClick(func() {
									if cur, ok := a.keyByID(id); ok {
										a.exportKeyFile(cur, true)
									}
								})
								if k.PublicKey != "" {
									ui.Show(func() bool {
										_ = a.hostsSig.Get()
										return len(a.sshHosts()) > 0
									}, func() {
										ui.Button("部署到主机").Key("keyDeployDetail").OnClick(func() {
											a.openDeployKey(id, keyDetail)
										})
									})
								}
							})
						})
					}).Description(locales.KeyPublicKeyHint())
					ui.Field(locales.KeyFingerprint(), func() {
						ui.Text(k.Fingerprint).Style(s.Font(design.FontTerminal), s.FontSize(design.TextSmall), s.BreakAll(true)).Selectable()
					})
					if keys.Encrypted([]byte(k.PrivateKey)) {
						ui.Field(locales.Passphrase(), func() {
							ui.Column().Style(s.Gap(6)).Children(func() {
								ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
									ui.Show(func() bool {
										cur, ok := currentKey()
										return ok && cur.Passphrase != ""
									},
										func() {
											ui.Text(locales.KeyPassphraseSaved()).Style(s.Grow(1))
											ui.Button(func() string {
												if p.privateUnlocked.Get() && p.showSavedPass.Get() {
													return "隐藏口令"
												}
												return "查看口令"
											}).Key("keyToggleSavedPass").OnClick(func() {
												if p.privateUnlocked.Peek() && p.showSavedPass.Peek() {
													p.showSavedPass.Set(false)
													return
												}
												if cur, ok := a.keyByID(id); ok {
													a.requestKeySecretAction(cur, keyActionRevealPass)
												}
											})
											ui.Button("复制口令").Key("keyCopySavedPass").OnClick(func() {
												if cur, ok := a.keyByID(id); ok {
													a.requestKeySecretAction(cur, keyActionCopyPass)
												}
											})
											ui.Button(locales.Clear()).Key("keyClearPassphrase").OnClick(func() { a.clearPassphrase(id) })
										},
										func() {
											ui.Text(locales.KeyPassphraseUnsaved()).Style(s.TextColor(s.Palette.TextMuted))
										},
									)
								})
								ui.Show(func() bool { return p.privateUnlocked.Get() && p.showSavedPass.Get() }, func() {
									ui.Text(func() string {
										if !p.privateUnlocked.Get() || !p.showSavedPass.Get() {
											return ""
										}
										if cur, ok := currentKey(); ok {
											return cur.Passphrase
										}
										return ""
									}).Key("keySavedPassContent").Style(
										s.Font(design.FontTerminal), s.FontSize(design.TextSmall),
										s.BreakAll(true), s.Padding(6, 10), s.Radius(design.RadiusRow), s.Background(design.ColorChip),
									).Selectable()
								})
							})
						})
					}
					ui.Field("私钥", func() {
						ui.Column().Style(s.Gap(8)).Children(func() {
							ui.Show(p.privateUnlocked,
								func() {
									ui.Column().Style(s.Gap(8)).Children(func() {
										ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
											ui.Row().Style(s.Gap(5), s.Align(s.Center), s.Grow(1), s.MinWidth(0)).Children(func() {
												ui.Icon(design.Icon("shield-check")).Style(s.FontSize(13), s.TextColor(s.Palette.Accent), s.NoShrink(true))
												ui.Text("已解锁，60 秒后自动隐藏").Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Ellipsis("…"))
											})
											ui.Button("隐藏私钥").Key("keyHidePrivate").OnClick(func() { p.clearSecretView() })
											ui.Button("复制私钥").Key("keyCopyPrivate").OnClick(func() {
												if cur, ok := a.keyByID(id); ok {
													a.requestKeySecretAction(cur, keyActionCopyPrivate)
												}
											})
											ui.Button("导出私钥…").Key("keyExportPrivate").Disabled(p.exportBusy).OnClick(func() {
												if cur, ok := a.keyByID(id); ok {
													a.requestKeySecretAction(cur, keyActionExportPrivate)
												}
											})
										})
										ui.ScrollView().Key("keyPrivateScroll").Style(
											s.MaxHeight(96), s.Radius(design.RadiusRow), s.Background(design.ColorChip),
											s.BorderWidth(1), s.BorderColor(design.ColorHairline),
										).Children(func() {
											ui.Text(func() string {
												if !p.privateUnlocked.Get() {
													return ""
												}
												if cur, ok := currentKey(); ok {
													return cur.PrivateKey
												}
												return ""
											}).Key("keyPrivateContent").Style(
												s.Font(design.FontTerminal), s.FontSize(design.TextSmall),
												s.BreakAll(true), s.Padding(8, 10),
											).Selectable()
										})
									})
								},
								func() {
									ui.ZStack().Key("keyPrivateZStack").Style(
										s.Width(s.Fill), s.MinHeight(112), s.Radius(design.RadiusRow),
										s.BorderWidth(1), s.BorderColor(design.ColorHairline), s.Overflow(s.Clip),
									).Children(func() {
										ui.Box().Style(s.Width(s.Fill), s.Padding(10, 12), s.Background(design.ColorChip)).Children(func() {
											ui.Text("-----BEGIN PROTECTED PRIVATE KEY-----\n••••••••••••••••••••••••••••••••••••••••••••\n••••••••••••••••••••••••••••••••••••••••••••\n••••••••••••••••••••••••••••••••••••••••••••\n-----END PROTECTED PRIVATE KEY-----").
												Style(s.Font(design.FontTerminal), s.FontSize(design.TextSmall), s.TextColor(design.ColorTextFaint))
										})
										ui.Column().Style(
											s.Align(s.Center), s.Gap(8), s.Padding(12, 16), s.Margin(8),
											design.CardStyle,
										).Children(func() {
											ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
												ui.Icon(design.Icon("shield-check")).Style(s.FontSize(14), s.TextColor(s.Palette.Accent))
												ui.Text("私钥受主密码保护").Style(s.FontWeight(600), s.FontSize(design.TextBody))
											})
											ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
												ui.Button("查看私钥").Key("keyRevealPrivate").OnClick(func() {
													if cur, ok := a.keyByID(id); ok {
														a.requestKeySecretAction(cur, keyActionRevealPrivate)
													}
												})
												ui.Button("复制私钥").Key("keyCopyPrivate").OnClick(func() {
													if cur, ok := a.keyByID(id); ok {
														a.requestKeySecretAction(cur, keyActionCopyPrivate)
													}
												})
												ui.Button("导出私钥…").Key("keyExportPrivate").Disabled(p.exportBusy).OnClick(func() {
													if cur, ok := a.keyByID(id); ok {
														a.requestKeySecretAction(cur, keyActionExportPrivate)
													}
												})
											})
										})
									})
								},
							)
						})
					}).Description(k.FormatLabel() + " · 需验证主密码后查看或导出，60 秒后或离开页面自动隐藏。")
					ui.Show(func() bool {
						_ = a.hostsSig.Get()
						return len(a.usedBy(id)) > 0
					}, func() {
						ui.Field(locales.KeyUsedBy(), func() {
							ui.Text(func() string {
								_ = a.hostsSig.Get()
								used := a.usedBy(id)
								names := make([]string, len(used))
								for i, h := range used {
									names[i] = h.Name
								}
								return strings.Join(names, locales.NameSeparator())
							})
						})
					})
				})
			})
			ui.Show(p.verifyOpen, func() {
				ui.Column().Key("keyVerifyBox").Style(design.RowCardStyle, s.Padding(12), s.Gap(10)).Children(func() {
					ui.Text("验证主密码以继续").Style(s.FontWeight(600), s.FontSize(design.TextBody))
					ui.Field("主密码", func() {
						passwordInput("keyVerifyPw", "输入当前保险库主密码", p.verifyPassword, p.verifyShowPass, func(ti *ui.TextInputElement) {
							ti.OnSubmit(a.submitVerifyMasterForKey)
							ti.AutoFocus()
						})
					})
					ui.Show(func() bool { return p.verifyErr.Get() != "" }, func() {
						ui.Text(p.verifyErr).Key("keyVerifyErr").Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.Danger))
					})
					ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
						ui.Button("取消验证").Key("keyVerifyCancel").Disabled(p.verifyBusy).OnClick(func() {
							p.verifyOpen.Set(false)
							p.verifyPassword.Set("")
							p.verifyShowPass.Set(false)
							p.verifyErr.Set("")
							p.pendingSecretAction = keyActionNone
						})
						loadingButton("keyVerifySubmit", func() string {
							if p.verifyBusy.Get() {
								return "正在验证…"
							}
							return "验证并继续"
						}, true, p.verifyBusy, a.submitVerifyMasterForKey)
					})
				})
			})
			ui.Show(func() bool { return p.err.Get() != "" }, func() {
				ui.Text(p.err).Style(s.TextColor(s.Palette.Danger))
			})
			ui.Row().Style(s.Gap(8)).Children(func() {
				ui.Button(locales.KeyDelete()).Key("keyDelete").OnClick(func() {
					if cur, ok := a.keyByID(id); ok {
						p.deleting.Set(&cur)
					}
				})
				ui.Box().Style(s.Grow(1))
				ui.Button(locales.Back()).Key("keyBack").OnClick(func() {
					p.clearSecretView()
					p.page.Set(keyList)
					p.err.Set("")
				})
				ui.PrimaryButton(locales.Save()).Key("keySave").OnClick(a.saveKeyDetail)
			})
		})
	})
}

func findDeployItem(items []keyDeployItem, hostID string) (keyDeployItem, bool) {
	for _, it := range items {
		if it.HostID == hostID {
			return it, true
		}
	}
	return keyDeployItem{}, false
}

func (a *app) keyDeployPage() {
	size := ui.Current().Size()
	p := &a.keyPanel
	maxListH := func() float32 {
		return max(min(size.Get().Height-310, 320), 80)
	}
	deployKey := ui.NewMemo(func() keys.Key {
		_ = a.keysSig.Get()
		k, _ := a.keyByID(p.deployKeyID.Get())
		return k
	})
	allSSH := ui.NewMemoFunc(func() []hosts.Host {
		var out []hosts.Host
		for _, h := range a.hostsSig.Get() {
			if h.EffectiveProtocol() == hosts.ProtocolSSH {
				out = append(out, h)
			}
		}
		return out
	}, nil)
	groupTabs := ui.NewMemoFunc(func() []string {
		list := allSSH.Get()
		var named []string
		hasUngrouped := false
		seen := make(map[string]struct{})
		for _, h := range list {
			if h.Group == "" {
				hasUngrouped = true
				continue
			}
			if _, ok := seen[h.Group]; !ok {
				seen[h.Group] = struct{}{}
				named = append(named, h.Group)
			}
		}
		if len(named) == 0 {
			return nil
		}
		tabs := make([]string, 0, len(named)+2)
		tabs = append(tabs, deployGroupAll)
		tabs = append(tabs, named...)
		if hasUngrouped {
			tabs = append(tabs, deployGroupUngrouped)
		}
		return tabs
	}, slices.Equal)
	filteredHosts := ui.NewMemoFunc(func() []hosts.Host {
		list := allSSH.Get()
		q := strings.ToLower(strings.TrimSpace(p.deploySearch.Get()))
		grp := p.deployGroup.Get()
		var out []hosts.Host
		for _, h := range list {
			switch grp {
			case "", deployGroupAll:
			case deployGroupUngrouped:
				if h.Group != "" {
					continue
				}
			default:
				if h.Group != grp {
					continue
				}
			}
			if q != "" {
				hay := strings.ToLower(h.Name + " " + h.User + " " + h.Address + " " + h.Group)
				if !strings.Contains(hay, q) {
					continue
				}
			}
			out = append(out, h)
		}
		return out
	}, nil)
	selectedInAll := func() []string {
		list := allSSH.Get()
		var ids []string
		for _, h := range list {
			if p.deploySelected.Has(h.ID) {
				ids = append(ids, h.ID)
			}
		}
		return ids
	}
	allFilteredSelected := func() bool {
		list := filteredHosts.Get()
		if len(list) == 0 {
			return false
		}
		for _, h := range list {
			if !p.deploySelected.Has(h.ID) {
				return false
			}
		}
		return true
	}
	hasRetryable := func() bool {
		if p.deployRunning.Get() {
			return false
		}
		for _, it := range p.deployStates.Get() {
			if it.State == deployFailed || it.State == deployCanceled {
				return true
			}
		}
		return false
	}

	ui.Column().Style(s.Gap(10)).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Icon(design.Icon("send")).Style(s.FontSize(18), s.TextColor(s.Palette.Accent), s.NoShrink(true))
			ui.Text(func() string {
				if k := deployKey.Get(); k.Name != "" {
					return "部署公钥 · " + k.Name
				}
				return "部署公钥到主机"
			}).Style(s.FontSize(design.TextHeading), s.FontWeight(600), s.Grow(1), s.MinWidth(0), s.SingleLine(true), s.Ellipsis("…"))
			ui.Show(func() bool { return deployKey.Get().IsPostQuantum() }, func() {
				chip("抗量子", s.Palette.Accent, design.ColorAccentSoft)
			})
			ui.Text(func() string { return deployKey.Get().Label() }).Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
		})

		ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.TextInput(p.deploySearch).Placeholder("筛选 SSH 主机名称、地址或分组").Key("keyDeploySearch").Disabled(p.deployRunning).Style(s.Grow(1))
			ui.Button(func() string {
				if allFilteredSelected() {
					return "取消全选"
				}
				return "全选"
			}).Key("keyDeployToggleAll").Disabled(func() bool {
				return p.deployRunning.Get() || len(filteredHosts.Get()) == 0
			}).OnClick(func() {
				list := filteredHosts.Peek()
				allSel := len(list) > 0
				for _, h := range list {
					if !p.deploySelected.PeekHas(h.ID) {
						allSel = false
						break
					}
				}
				for _, h := range list {
					if allSel {
						p.deploySelected.Delete(h.ID)
					} else {
						p.deploySelected.Add(h.ID)
					}
				}
			})
		})

		ui.Show(func() bool { return len(groupTabs.Get()) > 0 }, func() {
			ui.ScrollView().Key("keyDeployGroupScroll").Style(s.Direction(s.Horizontal), s.Overflow(s.ScrollX), s.Height(28)).Children(func() {
				ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
					ui.For(groupTabs, func(g string) string { return g }, func(g string) {
						label := g
						switch g {
						case deployGroupAll:
							label = "全部分组"
						case deployGroupUngrouped:
							label = "未分组"
						}
						active := func() bool { return p.deployGroup.Get() == g }
						ui.ButtonBase().Key("keyDeployGroup:"+g).Label(label).Disabled(p.deployRunning).
							Style(
								s.Padding(4, 10), s.Radius(design.RadiusChip), s.NoShrink(true),
								s.BorderWidth(1),
								s.BorderColor(func() s.Color {
									if active() {
										return s.Palette.Accent
									}
									return design.ColorHairline
								}),
								s.Background(func() s.Color {
									if active() {
										return design.ColorAccentSoft
									}
									return design.ColorChip
								}),
							).Children(func() {
							ui.Text(label).Style(
								s.FontSize(design.TextSmall), s.NoWrap(true),
								s.TextColor(func() s.Color {
									if active() {
										return s.Palette.Accent
									}
									return s.Palette.TextMuted
								}),
							)
						}).OnClick(func() {
							p.deployGroup.Set(g)
						})
					})
				})
			})
		})

		ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Text(func() string {
				return fmt.Sprintf("已选 %d / %d 台 SSH 主机", len(selectedInAll()), len(allSSH.Get()))
			}).Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.TextMuted), s.Grow(1), s.MinWidth(0))
			ui.Show(func() bool { return len(p.deployStates.Get()) > 0 }, func() {
				ui.Text(func() string {
					items := p.deployStates.Get()
					var done, added, exists, failed int
					for _, it := range items {
						switch it.State {
						case deployAdded:
							done++
							added++
						case deployExists:
							done++
							exists++
						case deployFailed:
							done++
							failed++
						case deployCanceled:
							done++
						}
					}
					return fmt.Sprintf("进度 %d/%d · 新增 %d · 已存在 %d · 失败 %d", done, len(items), added, exists, failed)
				}).Key("keyDeploySummary").Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
			})
		})

		ui.Show(func() bool { return len(p.deployStates.Get()) > 0 }, func() {
			ui.Box().Style(s.Height(5), s.Radius(3), s.Background(design.ColorChip), s.Overflow(s.Clip)).Children(func() {
				ui.Box().Style(
					s.Height(s.Fill),
					s.Width(func() s.Length {
						items := p.deployStates.Get()
						if len(items) == 0 {
							return s.Percent(0)
						}
						done := 0
						for _, it := range items {
							if it.State != deployQueued && it.State != deployRunning {
								done++
							}
						}
						return s.Percent(float32(done) * 100 / float32(len(items)))
					}),
					s.Background(s.Palette.Accent),
				)
			})
		})

		ui.Show(func() bool { return len(filteredHosts.Get()) == 0 }, func() {
			ui.Row().Style(design.RowCardStyle, s.Padding(16), s.Justify(s.Center)).Children(func() {
				ui.Text(func() string {
					if len(allSSH.Get()) == 0 {
						return "暂无可部署的 SSH 主机"
					}
					return "没有匹配的 SSH 主机"
				}).Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.TextMuted))
			})
		}, func() {
			ui.ScrollView().Key("keyDeployScroll").Style(s.MaxHeight(maxListH)).Children(func() {
				ui.Column().Style(s.Gap(4), s.Padding(0, 4, 0, 0)).Children(func() {
					ui.For(filteredHosts, func(h hosts.Host) string { return h.ID }, func(h hosts.Host) {
						selected := func() bool { return p.deploySelected.Has(h.ID) }
						itemState := func() keyDeployState {
							if it, ok := findDeployItem(p.deployStates.Get(), h.ID); ok {
								return it.State
							}
							return -1
						}
						ui.ButtonBase().Key("keyDeployHost:"+h.ID).Label("选择 "+h.Name).Disabled(p.deployRunning).
							Style(
								s.Padding(8, 10), s.Radius(design.RadiusRow), s.BorderWidth(1),
								s.BorderColor(func() s.Color {
									if selected() {
										return s.Palette.Accent
									}
									return design.ColorHairline
								}),
								s.Background(func() s.Color {
									if selected() {
										return design.ColorAccentSoft
									}
									return design.ColorHover
								}),
							).Children(func() {
							ui.Row().Style(s.Gap(10), s.Align(s.Center), s.Width(s.Fill)).Children(func() {
								ui.Box().Style(
									s.Size(16), s.Radius(4), s.BorderWidth(1), s.NoShrink(true),
									s.Align(s.Center), s.Justify(s.Center),
									s.BorderColor(func() s.Color {
										if selected() {
											return s.Palette.Accent
										}
										return design.ColorCardBorder
									}),
									s.Background(func() s.Color {
										if selected() {
											return s.Palette.Accent
										}
										return design.ColorChip
									}),
								).Children(func() {
									ui.Show(selected, func() {
										ui.Icon(design.Icon("check")).Style(s.FontSize(11), s.TextColor(s.Palette.AccentText))
									})
								})
								ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
									ui.Text(h.Name).Style(s.FontWeight(500), s.SingleLine(true), s.Ellipsis("…"))
									subtitle := h.Target()
									if h.Group != "" {
										subtitle += " · " + h.Group
									}
									ui.Text(subtitle).Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Ellipsis("…"))
									ui.Show(func() bool {
										it, ok := findDeployItem(p.deployStates.Get(), h.ID)
										return ok && it.Err != ""
									}, func() {
										ui.Text(func() string {
											if it, ok := findDeployItem(p.deployStates.Get(), h.ID); ok {
												return it.Err
											}
											return ""
										}).Key("keyDeployErr:"+h.ID).Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.Danger))
									})
								})
								ui.DynamicOn(itemState, func(st keyDeployState) {
									switch st {
									case deployQueued:
										chip("排队中", s.Palette.TextMuted, design.ColorChip)
									case deployRunning:
										ui.Row().Style(s.Align(s.Center), s.Gap(5), s.Padding(2, 8), s.Radius(design.RadiusChip), s.Background(design.ColorAccentSoft), s.NoShrink(true)).Children(func() {
											loading.Arc(loading.Options{Size: 11, Color: s.Palette.Accent})
											ui.Text("部署中…").Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.Accent), s.NoWrap(true))
										})
									case deployAdded:
										chip("已部署", design.ColorLive, design.ColorChip)
									case deployExists:
										chip("已存在", s.Palette.Accent, design.ColorAccentSoft)
									case deployFailed:
										chip("失败", design.ColorDanger, design.ColorDangerSoft)
									case deployCanceled:
										chip("已取消", s.Palette.TextMuted, design.ColorChip)
									}
								})
							})
						}).OnClick(func() {
							p.deploySelected.Toggle(h.ID)
						})
					})
				})
			})
		})

		ui.Checkbox(p.deployBindHost, "部署成功后将所选主机切换为使用此私钥").Key("keyDeployBindHost").Disabled(p.deployRunning)

		ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.Button(locales.Back()).Key("keyDeployBack").Disabled(p.deployRunning).OnClick(func() {
				ret := p.deployReturnPage
				keyID := p.deployKeyID.Peek()
				p.resetDeploy()
				if ret == keyDetail && keyID != "" {
					a.showKey(keyID)
					return
				}
				p.page.Set(keyList)
			})
			ui.Box().Style(s.Grow(1))
			ui.Show(p.deployRunning, func() {
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					ui.Button("取消部署").Key("keyDeployCancel").OnClick(a.cancelBatchDeploy)
					loadingButton("keyDeployWorking", func() string { return "正在部署…" }, true, p.deployRunning, nil)
				})
			}, func() {
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					ui.Show(hasRetryable, func() {
						ui.Button("重试失败项").Key("keyDeployRetry").OnClick(a.retryFailedDeploy)
					})
					ui.Show(func() bool { return len(allSSH.Get()) > 1 }, func() {
						ui.Button("一键部署全部").Key("keyDeployAll").OnClick(func() {
							list := allSSH.Peek()
							ids := make([]string, 0, len(list))
							for _, h := range list {
								p.deploySelected.Add(h.ID)
								ids = append(ids, h.ID)
							}
							a.startBatchDeployKey(p.deployKeyID.Peek(), ids, false)
						})
					})
					ui.PrimaryButton(func() string {
						n := len(selectedInAll())
						if n == 0 {
							return "选择主机后部署"
						}
						return fmt.Sprintf("部署到 %d 台主机", n)
					}).Key("keyDeployStart").Disabled(func() bool {
						return len(selectedInAll()) == 0
					}).OnClick(func() {
						list := allSSH.Peek()
						ids := make([]string, 0, len(list))
						for _, h := range list {
							if p.deploySelected.PeekHas(h.ID) {
								ids = append(ids, h.ID)
							}
						}
						a.startBatchDeployKey(p.deployKeyID.Peek(), ids, false)
					})
				})
			})
		})
	})
}

func (a *app) keyDeleteDialog() {
	confirmDeleteDialog(a.keyPanel.deleting,
		func(k keys.Key) string { return locales.KeyDeleteTitle(k.Name) },
		func(k keys.Key) string {
			msg := locales.KeyDeleteBody()
			if used := a.usedBy(k.ID); len(used) > 0 {
				names := make([]string, len(used))
				for i, h := range used {
					names[i] = h.Name
				}
				msg += locales.KeyDeleteInUse(strings.Join(names, locales.NameSeparator()))
			}
			return msg
		},
		locales.Delete(), locales.Cancel(),
		a.deleteKey,
	)
}
