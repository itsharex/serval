package main

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"

	"serval/core/hosts"
	"serval/core/keys"
	"serval/core/vault"
	"serval/design"
	"serval/locales"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 密钥面板的页面。
const (
	keyList = iota
	keyAdd
	keyDetail
)

// maxKeyFile 是私钥文件的大小上限。正常的私钥只有几 KB，选错了大文件时直接拒绝。
const maxKeyFile = 64 << 10

// keyPanel 是“密钥”面板：管理保险库里的私钥。
type keyPanel struct {
	open *ui.Signal[bool]
	page *ui.Signal[int]

	// 添加页
	genIndex       *ui.Signal[int] // 生成类型：0 Ed25519，1 RSA 4096
	name           *ui.Signal[string]
	pem            *ui.Signal[string]
	passphrase     *ui.Signal[string]
	showPassphrase *ui.Signal[bool]
	savePassphrase *ui.Signal[bool]
	busy           *ui.Signal[bool] // 正在生成 RSA 密钥（需要一两秒）
	err            *ui.Signal[string]

	// 详情页
	detail     *ui.Signal[string] // 正在查看的私钥 ID
	rename     *ui.Signal[string]
	deleting   *ui.Signal[*keys.Key]
	addingMode *ui.Signal[int] // Segmented 的选中项：0 导入已有私钥，1 生成新密钥
	// fromHostForm 表示从主机表单行内发起导入，保存后自动选中并返回主机表单。
	fromHostForm bool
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
}

func (p *keyPanel) resetFields() {
	p.init()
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
	k, _ := a.keyByID(id)
	p.page.Set(keyDetail)
	p.detail.Set(id)
	p.rename.Set(k.Name)
	p.err.Set("")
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

	kind := []string{keys.Ed25519, keys.RSA4096}[p.genIndex.Peek()]
	if name == "" {
		name = a.defaultKeyName(map[string]string{keys.Ed25519: "ed25519", keys.RSA4096: "rsa"}[kind])
	}
	passphrase := p.passphrase.Peek()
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
		a.showKey(k.ID) // 新生成的钥匙要先把公钥放到服务器上，直接打开详情方便复制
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
	p.page.Set(keyList)
	p.err.Set("")
}

func (a *app) clearPassphrase(id string) {
	if k, ok := a.keyByID(id); ok {
		k.Passphrase = ""
		if err := a.apply(keyChange(k)); err != nil {
			a.keyPanel.err.Set(err.Error())
		}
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
	a.keyPanel.page.Set(keyList)
	a.toast(ui.Toast{Title: locales.KeyDeleted(k.Name)})
}

func (a *app) copyPublicKey(k keys.Key) {
	c := ui.Current()
	c.WriteClipboard(k.PublicKey)
	a.toast(ui.Toast{ID: "copy", Title: locales.KeyCopied(k.Name)})
}

// keysDialog 是密钥面板。设置主密码的面板打开时让位，内容保留。
func (a *app) keysDialog() {
	p := &a.keyPanel
	a.sheet(p.open, 520, 22, p.resetFields, func() {
		ui.DynamicOn(p.page.Get, func(page int) {
			switch page {
			case keyAdd:
				a.keyAddPage()
			case keyDetail:
				a.keyDetailPage()
			default:
				a.keyListPage()
			}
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
		if k.PublicKey != "" {
			if sshHosts := a.sshHosts(); len(sshHosts) > 0 {
				m.Submenu("部署到主机", func(sub *ui.Menu) {
					styleGlassMenu(sub)
					for _, h := range sshHosts {
						host := h
						sub.Item(host.Name).OnClick(func() { a.deployKeyToHost(host, k) })
					}
				})
			}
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
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(1)).Children(func() {
					ui.Text(k.Name).Style(s.FontWeight(500), s.SingleLine(true), s.Ellipsis("…"))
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
							ui.Segmented(p.genIndex, "Ed25519", "RSA 4096").Key("keyType")
						}).Description(locales.KeyTypeHint())
						ui.Field(locales.KeyPassphraseOptional(), func() {
							passwordInput("keyPassphrase", "私钥口令", p.passphrase, p.showPassphrase, func(ti *ui.TextInputElement) {
								ti.OnSubmit(submitAdd)
							})
						}).Description(locales.KeyPassphraseHint())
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
		return max(min(size.Get().Height-220, 440), 120)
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
			ui.Row().Style(s.Gap(10), s.Align(s.Center)).Children(func() {
				ui.Icon(design.Icon("key-round")).Style(s.FontSize(20), s.TextColor(s.Palette.TextMuted))
				ui.Text(func() string {
					if cur, ok := currentKey(); ok {
						return cur.Name
					}
					return k.Name
				}).Style(s.FontSize(design.TextHeading), s.FontWeight(600), s.Grow(1), s.MinWidth(0), s.SingleLine(true), s.Ellipsis("…"))
				ui.Text(k.Label()).Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
			})
			ui.ScrollView().Key("keyDetailScroll").Style(s.MaxHeight(maxBodyH)).Children(func() {
				ui.Column().Style(s.Gap(12), s.Padding(0, 4, 0, 0)).Children(func() {
					ui.Field(locales.Name(), func() {
						ui.TextInput(p.rename).OnSubmit(a.saveKeyDetail).Key("keyRename")
					})
					ui.Field(locales.KeyPublicKey(), func() {
						ui.Column().Style(s.Gap(8)).Children(func() {
							ui.Text(k.PublicKey).Key("keyPublic").Style(s.Font(design.FontTerminal), s.FontSize(design.TextSmall), s.BreakAll(true), s.Padding(8, 10), s.Radius(design.RadiusRow), s.Background(design.ColorChip)).Selectable()
							ui.Row().Style(s.Gap(8)).Children(func() {
								ui.Button(locales.CopyPublicKey()).Key("keyCopyDetail").OnClick(func() { a.copyPublicKey(k) })
								if k.PublicKey != "" {
									ui.Show(func() bool {
										_ = a.hostsSig.Get()
										return len(a.sshHosts()) > 0
									}, func() {
										ui.Button("部署到主机").Key("keyDeployDetail").PopoverMenuButton(func(m *ui.Menu) {
											styleGlassMenu(m)
											for _, h := range a.sshHosts() {
												host := h
												m.Item(host.Name).OnClick(func() { a.deployKeyToHost(host, k) })
											}
										}, menuButtonOptions())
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
							ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
								ui.Show(func() bool {
									cur, ok := currentKey()
									return ok && cur.Passphrase != ""
								},
									func() {
										ui.Text(locales.KeyPassphraseSaved()).Style(s.Grow(1))
										ui.Button(locales.Clear()).Key("keyClearPassphrase").OnClick(func() { a.clearPassphrase(id) })
									},
									func() {
										ui.Text(locales.KeyPassphraseUnsaved()).Style(s.TextColor(s.Palette.TextMuted))
									},
								)
							})
						})
					}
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
					p.page.Set(keyList)
					p.err.Set("")
				})
				ui.PrimaryButton(locales.Save()).Key("keySave").OnClick(a.saveKeyDetail)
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
