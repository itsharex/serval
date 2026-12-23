package main

import (
	"fmt"
	"slices"

	"serval/core/vault"
	"serval/design"
	"serval/locales"

	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/plugins/loading"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var (
	sheetRadiusAttr = s.Radius(18)
	sheetShadowAttr = s.Shadow(s.BoxShadow{X: 0, Y: 24, Blur: 60, Spread: -16, Color: design.ColorCardShadow})
	glassMenuAttr   = s.Of(
		s.Radius(design.RadiusCard),
		s.Background(design.ColorCard),
		s.BorderWidth(1),
		s.BorderColor(design.ColorCardBorder),
		s.Shadow(s.BoxShadow{X: 0, Y: 10, Blur: 30, Spread: -8, Color: design.ColorCardShadow}),
	)
	glassMenuItemAttr = s.Radius(design.RadiusRow - 2)
	glassMenuSepAttr  = s.Of(s.Background(design.ColorHairline), s.Margin(4, 6))
)

// sheet 是 Serval 的浮层面板：一块玻璃浮在压暗的窗口上，打开和关闭时平滑缩放淡入淡出。
// 当设置主密码弹窗（a.setup.open）激活时让位给它，但关闭监听 Watch 放在 Show 外部以免让位误清草稿。
func (a *app) sheet(open *ui.Signal[bool], width, padding float32, onClose func(), fn func()) {
	a.sheetStyled(open, []s.Attr{s.Width(width), s.Padding(padding)}, onClose, fn)
}

func (a *app) sheetStyled(open *ui.Signal[bool], panelAttrs []s.Attr, onClose func(), fn func()) {
	if onClose != nil {
		ui.Watch(open.Get, func(cur, prev bool) {
			if prev && !cur {
				onClose()
			}
		})
	}
	ui.Show(func() bool { return !a.setup.open.Get() }, func() {
		showSheetBase(open, panelAttrs, fn)
	})
}

func setupSheetBase(open *ui.Signal[bool], width, padding float32, onClose func(), fn func()) {
	if onClose != nil {
		ui.Watch(open.Get, func(cur, prev bool) {
			if prev && !cur {
				onClose()
			}
		})
	}
	showSheetBase(open, []s.Attr{s.Width(width), s.Padding(padding)}, fn)
}

func showSheetBase(open *ui.Signal[bool], panelAttrs []s.Attr, fn func()) {
	winSize := ui.Current().Size()
	ui.DialogBase(open, func(backdrop, panel ui.Element) {
		backdrop.Style(s.Background(design.ColorScrim))
		attrs := make([]s.Attr, 0, 5+len(panelAttrs))
		attrs = append(attrs,
			sheetRadiusAttr,
			sheetShadowAttr,
			design.SheetEnter,
			s.MaxWidth(func() float32 {
				if w := winSize.Get().Width; w > 0 {
					return max(w-32, 280)
				}
				return 9999
			}),
			s.MaxHeight(func() float32 {
				if h := winSize.Get().Height; h > 0 {
					return max(h-32, 240)
				}
				return 9999
			}),
		)
		attrs = append(attrs, panelAttrs...)
		panel.Style(attrs...).Material(glass.Glass{})
		sheetBackdrop()
		fn()
	})
}

func sheetBackdrop() {
	// 玻璃保留外沿的折射，内层遮住后方终端的高对比文字。
	ui.Box().Style(s.Position(s.Absolute), s.Insets(1), s.ZIndex(-1), s.Radius(17),
		ui.GradientFill(design.SheetWash), s.Opacity(0.94)).PassThrough(true).AccessHidden(true)
}

// styleGlassMenu 为窗口内绘制的右键菜单和下拉菜单统一视觉外观，与 sheet 浮层保持一致。
func styleGlassMenu(m *ui.Menu) {
	m.Style(glassMenuAttr).ItemStyle(glassMenuItemAttr).SeparatorStyle(glassMenuSepAttr)
}

func menuButtonOptions() ui.PopoverMenuButtonOptions {
	return ui.PopoverMenuButtonOptions{
		Panel:     glassMenuAttr,
		Item:      glassMenuItemAttr,
		Separator: glassMenuSepAttr,
	}
}

// loadingButton 渲染普通或主操作按钮，并在 busy 为真时展示动态 loading.Arc 指示器且禁用重复点击。
func loadingButton[L ui.StringValue, B ui.BoolValue](key string, label L, primary bool, busy B, onClick func()) ui.Element {
	spinnerColor := s.Palette.TextMuted
	var b ui.Element
	if primary {
		b = design.PrimaryButton("").Key(key)
		spinnerColor = design.ColorActionText
	} else {
		b = design.Button("").Key(key)
	}
	b.Label(label).Disabled(busy).Children(func() {
		ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
			ui.Show(busy, func() {
				loading.Arc(loading.Options{Size: 12, Color: spinnerColor}).Style(s.NoShrink(true))
			})
			ui.Text(label).Style(s.NoWrap(true))
		})
	})
	if onClick != nil {
		b.OnClick(onClick)
	}
	return b
}

func (a *app) hostKeyDialog() {
	ui.DynamicOn(a.promptsHead.Get, func(prompt *hostKeyPrompt) {
		if prompt == nil {
			return
		}
		open := ui.NewSignal(true)
		answered := false
		reply := func(trust bool) {
			if answered {
				return
			}
			answered = true
			a.prompts = slices.DeleteFunc(a.prompts, func(p *hostKeyPrompt) bool { return p == prompt })
			a.emitPrompts()
			prompt.answer <- trust
		}
		ui.Watch(open.Get, func(cur, prev bool) {
			if prev && !cur {
				reply(false)
			}
		})
		message := locales.SheetTrustMessage(prompt.info.Host, prompt.info.KeyType, prompt.info.Fingerprint)
		// 安全确认保留系统风格的警告框，最后一个非危险按钮是默认按钮，放“取消”，避免按回车就信任未知主机。
		ui.AlertDialog(open, locales.SheetTrustHost(), message,
			ui.AlertButton{Label: locales.SheetTrustConnect(), OnClick: func() { reply(true) }},
			ui.AlertButton{Label: locales.Cancel(), OnClick: func() { reply(false) }},
		)
	})
}

// passwordInput 构建带“显示/隐藏”眼睛切换按钮的密码输入框。
// reveal 为 nil 时始终密文显示。关闭对应弹窗或锁定保险库时由状态结构体清零。
func passwordInput(key, fieldLabel string, value *ui.Signal[string], reveal *ui.Signal[bool], configure func(*ui.TextInputElement)) ui.Element {
	if reveal == nil {
		ti := ui.TextInput(value).Password(true).InputMethod(false)
		if configure != nil {
			configure(ti)
		}
		return ti.Key(key)
	}

	var el ui.Element
	ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
			ti := ui.TextInput(value).Password(func() bool { return !reveal.Get() }).InputMethod(false)
			if configure != nil {
				configure(ti)
			}
			el = ti.Key(key)
		})
		btnLabel := func() string {
			if reveal.Get() {
				return "隐藏" + fieldLabel
			}
			return "显示" + fieldLabel
		}
		ui.ButtonBase().Key(key+"Reveal").
			Label(btnLabel).
			Tooltip(btnLabel).
			Style(
				s.Size(28),
				s.Align(s.Center), s.Justify(s.Center),
				s.Radius(6), s.NoShrink(true),
				s.Hover(s.Background(design.ColorHover)),
			).
			Children(func() {
				ui.Show(reveal,
					func() {
						ui.Icon(design.Icon("eye-off")).Style(s.FontSize(14), s.TextColor(s.Palette.TextMuted))
					},
					func() {
						ui.Icon(design.Icon("eye")).Style(s.FontSize(14), s.TextColor(s.Palette.TextMuted))
					},
				)
			}).
			OnClick(func() {
				reveal.Update(func(v bool) bool { return !v })
			})
	})
	return el
}

// authDialog 询问密码或私钥口令。勾选“记住”时，连接成功后才存进保险库。
func (a *app) authDialog() {
	a.sheet(a.auth.open, 380, 22, func() {
		// 点击外部或按 Esc 关闭时，同样不能把已输入的内容和可见开关留在内存里。
		a.auth.reset()
	}, func() {
		host := a.auth.host
		target := a.auth.target
		via := a.auth.via
		passphrase := a.auth.passphrase
		msg := a.auth.message
		ui.Column().Style(s.Gap(16)).Children(func() {
			ui.Row().Style(s.Gap(12), s.Align(s.Center)).Children(func() {
				design.DistroCoatView(host.ID, host.Distro, host.Production, 36)
				ui.Column().Style(s.Gap(2), s.MinWidth(0)).Children(func() {
					ui.Text(host.Name).Style(design.TextHeadingStyle, s.FontWeight(600))
					ui.Text(host.Target()).Style(design.TextMutedStyle, design.TextSmallStyle)
				})
			})
			label := locales.Password()
			if passphrase {
				label = locales.SheetKeyPassphrase()
			}
			field := ui.Field(label, func() {
				passwordInput("secret", label, a.auth.secret, a.auth.showSecret, func(ti *ui.TextInputElement) {
					ti.OnSubmit(a.submitSecret).AutoFocus()
				})
			}).Error(msg)
			// 为跳板机询问时要说清楚：用户点的是另一台主机，别把目标主机的密码填到这里。
			if via {
				field.Description(locales.SheetJumpHost(target.Name))
			}
			remember := locales.SheetRememberPassword()
			if passphrase {
				remember = locales.SheetRememberPassphrase()
			}
			// 临时连接的主机（快速连接、直接写在跳板机列表里的地址）不在保险库里，没有地方保存密码，
			// 不显示“记住”，免得用户以为记住了。
			if _, saved := a.hostByID(host.ID); saved {
				ui.Checkbox(a.auth.remember, remember).Key("authRemember")
			}
			ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
				design.Button(locales.Cancel()).Key("authCancel").OnClick(func() {
					a.auth.reset()
				})
				design.PrimaryButton(locales.Connect()).Key("authSubmit").OnClick(a.submitSecret)
			})
		})
	})
}

// setupDialog 是“设置主密码”面板。它在第一次保存密码或私钥时出现，打开期间其他面板让位。
func (a *app) setupDialog() {
	st := &a.setup
	setupSheetBase(st.open, 400, 22, func() {
		// 派生进行中不允许中途关闭；否则放弃这次要保存的秘密，让原面板重新出现。
		if st.busy.Peek() {
			st.open.Set(true)
			return
		}
		st.reset()
	}, func() {
		submit := func() {
			if !st.busy.Peek() {
				a.submitSetup()
			}
		}
		ui.Column().Style(s.Gap(14)).Children(func() {
			ui.Text(locales.SheetSetMasterPassword()).Style(design.TextHeadingStyle, s.FontWeight(600))
			ui.Text(locales.SheetMasterPasswordIntro()).Style(design.TextMutedStyle)
			ui.Field(locales.MasterPassword(), func() {
				passwordInput("setupPassword", locales.MasterPassword(), st.password, st.showPassword, func(ti *ui.TextInputElement) {
					ti.AutoFocus()
				})
			}).Description(locales.SheetMinLength(vault.MinPasswordLength))
			ui.Field(locales.SheetEnterAgain(), func() {
				passwordInput("setupConfirm", locales.SheetEnterAgain(), st.confirm, st.showConfirm, func(ti *ui.TextInputElement) {
					ti.OnSubmit(submit)
				})
			})
			if a.deviceAvailable() {
				ui.Checkbox(st.remember, locales.SheetRememberDeviceUnlock()).Key("setupRemember")
			}
			ui.Text(locales.SheetMasterPasswordWarning()).Style(design.TextSmallStyle, s.TextColor(s.Palette.Danger))
			ui.Show(func() bool { return st.err.Get() != "" }, func() {
				ui.Text(st.err).Key("setupError").Style(s.TextColor(s.Palette.Danger))
			})
			ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
				design.Button(locales.Cancel()).Key("setupCancel").Disabled(st.busy).OnClick(func() { st.reset() })
				btnLabel := func() string {
					if st.busy.Get() {
						return locales.SheetSetting()
					}
					return locales.SheetSetAndContinue()
				}
				loadingButton("setupSubmit", btnLabel, true, st.busy, submit)
			})
		})
	})
}

// fileOpDialog 是文件操作（新建目录、重命名、修改权限）的输入面板。
func (a *app) fileOpDialog() {
	op := &a.fileOp
	a.sheet(op.open, 360, 22, func() {
		if op.busy.Peek() {
			op.open.Set(true)
			return
		}
		op.reset()
	}, func() {
		var title, label, actionText string
		switch op.kind {
		case fileOpNewFolder:
			title = locales.NewFolder()
			label = locales.SheetFolderName()
			actionText = locales.SheetCreate()
		case fileOpNewFile:
			title = locales.NewFile()
			label = locales.SheetFileName()
			actionText = locales.SheetCreate()
		case fileOpRename:
			// 标题带上文件名，按钮只写动作：同一界面里可点击的文字不能和标题重复。
			title = locales.SheetRenameTitle(op.name)
			label = locales.SheetNewName()
			actionText = locales.Rename()
		case fileOpPermissions:
			title = locales.SheetChangeModeTitle(op.name)
			label = locales.SheetOctalMode()
			actionText = locales.ChangeMode()
		}
		submit := func() {
			if !op.busy.Peek() {
				a.submitFileOp()
			}
		}
		ui.Column().Style(s.Gap(14)).Children(func() {
			ui.Text(title).Style(design.TextHeadingStyle, s.FontWeight(600), s.SingleLine(true), s.Ellipsis("…")).TooltipTruncated()
			ui.Field(label, func() {
				ui.TextInput(op.input).OnSubmit(submit).Key("fileOpInput").AutoFocus()
			}).Error(op.err)
			ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
				design.Button(locales.Cancel()).Key("fileOpCancel").Disabled(op.busy).OnClick(func() {
					op.reset()
				})
				btnLabel := func() string {
					if op.busy.Get() {
						return locales.SheetWorking()
					}
					return actionText
				}
				loadingButton("fileOpSubmit", btnLabel, true, op.busy, submit)
			})
		})
	})
}

// fileDeleteDialog 确认删除远程文件或目录。
func (a *app) fileDeleteDialog() {
	ui.DynamicOn(a.fileDelete.Get, func(ptr *fileDeleteState) {
		if ptr == nil {
			return
		}
		del := *ptr
		message := locales.SheetDeleteFile()
		if del.isDir {
			message = locales.SheetDeleteDirectory()
		}
		open := ui.NewSignal(true)
		handled := false
		ui.Watch(open.Get, func(cur, prev bool) {
			if prev && !cur && !handled && a.fileDelete.Peek() == ptr {
				a.fileDelete.Set(nil)
			}
		})
		ui.AlertDialog(open, locales.SheetDeleteNamed(del.name), message,
			ui.AlertButton{
				Label:       locales.Delete(),
				Destructive: true,
				OnClick: func() {
					handled = true
					a.confirmDeleteFile()
				},
			},
			ui.AlertButton{
				Label: locales.Cancel(),
				OnClick: func() {
					handled = true
					a.fileDelete.Set(nil)
				},
			},
		)
	})
}

// lockScreen 是保险库锁定时的全窗口页面。解锁前不显示任何主机信息。
func (a *app) lockScreen() {
	u := &a.unlock
	submit := func() {
		if !u.busy.Peek() {
			a.submitUnlock()
		}
	}
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center)).DragWindow().Children(func() {
		ui.Column().Style(s.Width(360), s.Padding(28), s.Gap(16), sheetRadiusAttr, sheetShadowAttr).Material(glass.Glass{}).Children(func() {
			sheetBackdrop()
			design.BrandView(56)
			ui.Column().Style(s.Gap(4)).Children(func() {
				ui.Text(locales.SheetLocked()).Style(design.TextHeadingStyle, s.FontWeight(600))
				ui.Text(locales.SheetUnlockPrompt()).Style(design.TextMutedStyle)
			})
			ui.Field(locales.MasterPassword(), func() {
				passwordInput("unlockPassword", locales.MasterPassword(), u.password, u.showPassword, func(ti *ui.TextInputElement) {
					ti.OnSubmit(submit).AutoFocus()
				})
			}).Error(u.err)
			if a.deviceAvailable() {
				ui.Checkbox(u.remember, locales.SheetRememberDevice()).Key("unlockRemember")
			}
			btnLabel := func() string {
				if u.busy.Get() {
					return locales.SheetUnlocking()
				}
				return locales.SheetUnlock()
			}
			loadingButton("unlockSubmit", btnLabel, true, u.busy, submit)
		})
	})
}

// lockConfirmDialog 在有打开的会话时提示用户锁定将关闭所有会话。
func (a *app) lockConfirmDialog() {
	ui.AlertDialog(a.askingLock,
		locales.SheetLockVault(),
		func() string { return locales.SheetLockConfirm(len(a.tabsSig.Get())) },
		ui.AlertButton{
			Label:       locales.SheetLock(),
			Destructive: true,
			OnClick: func() {
				a.askingLock.Set(false)
				a.lockVault()
			},
		},
		ui.AlertButton{Label: locales.Cancel()},
	)
}

// challengeDialog 弹出多步验证（keyboard-interactive）对话框。
func (a *app) challengeDialog() {
	ui.DynamicOn(a.challengesHead.Get, func(ch *challengeSheet) {
		if ch == nil {
			return
		}
		ch.ensureSignals()
		open := ui.NewSignal(true)
		handled := false
		cancel := func() {
			if handled {
				return
			}
			handled = true
			if a.currentChallenge() == ch {
				a.cancelChallenge()
			}
		}
		submit := func() {
			if handled {
				return
			}
			handled = true
			if a.currentChallenge() == ch {
				a.submitChallenge()
			}
		}
		a.sheet(open, 400, 20, cancel, func() {
			title := locales.SheetChallenge()
			if ch.name != "" {
				title = ch.name
			}
			subtitle := fmt.Sprintf("%s · %s", ch.host.Name, ch.host.Target())
			if ch.instruction != "" {
				subtitle = ch.instruction
			}
			ui.Column().Key("challengeBody").Style(s.Gap(16)).Children(func() {
				ui.Row().Style(s.Gap(10), s.Align(s.Center)).Children(func() {
					design.DistroCoatView(ch.host.ID, ch.host.Distro, ch.host.Production, 28)
					ui.Column().Style(s.Gap(2), s.Grow(1)).Children(func() {
						ui.Text(title).Style(design.TextHeadingStyle, s.FontWeight(600))
						ui.Text(subtitle).Style(design.TextSmallStyle, design.TextMutedStyle)
					})
				})
				ui.Divider()
				ui.Column().Style(s.Gap(10)).Children(func() {
					for i, q := range ch.questions {
						idx := i
						label := q.Text
						if label == "" {
							label = locales.SheetQuestion(idx + 1)
						}
						ansSig := ch.answerSigs[idx]
						showSig := ch.showSigs[idx]
						isLast := idx == len(ch.questions)-1
						ui.Field(label, func() {
							key := fmt.Sprintf("challengeInput:%d", idx)
							if !q.Echo {
								passwordInput(key, label, ansSig, showSig, func(ti *ui.TextInputElement) {
									if idx == 0 {
										ti.AutoFocus()
									}
									if isLast {
										ti.OnSubmit(submit)
									}
								})
							} else {
								ti := ui.TextInput(ansSig)
								if isLast {
									ti.OnSubmit(submit)
								}
								el := ti.Key(key)
								if idx == 0 {
									el.AutoFocus()
								}
							}
						})
					}
				})
				ui.Row().Style(s.Justify(s.End), s.Gap(8)).Children(func() {
					design.Button(locales.Cancel()).OnClick(cancel)
					design.PrimaryButton(locales.SheetVerify()).Key("submitChallenge").OnClick(submit)
				})
			})
		})
	})
}
