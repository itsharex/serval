package main

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"time"

	"serval/core/hosts"
	"serval/core/sshconn"
	"serval/core/vault"
	"serval/design"
	"serval/locales"

	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/plugins/loading"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// chromeShortcut 返回应用快捷键的修饰键。
//
// macOS 用 Command，不和终端冲突。其他平台不能直接用 Ctrl：Ctrl+D、Ctrl+W、Ctrl+K
// 都是终端里的常用键，所以用 Ctrl+Shift，和主流终端的习惯一致。
func chromeShortcut() ui.Modifiers {
	if runtime.GOOS == "darwin" {
		return ui.Cmd
	}
	return ui.Ctrl | ui.Shift
}

// shortcutText 返回显示给用户的快捷键文字。
func shortcutText(key string) string {
	if runtime.GOOS == "darwin" {
		return "⌘" + key
	}
	return "Ctrl+Shift+" + strings.ReplaceAll(key, "⌥", "Alt+")
}

// 非 macOS 的工作区快捷键已含 Shift，行内 AI 必须使用独立组合。
func inlineAIShortcut(platform string) (ui.Modifiers, string) {
	if platform == "darwin" {
		return ui.Cmd | ui.Shift, "⌘⇧I"
	}
	return ui.Ctrl | ui.Alt, "Ctrl+Alt+I"
}

var (
	lightSelectionCardBorder = style.LightDark(design.Of(false).CardBorder, style.Transparent)
	prodBroadcastHover       = style.Hover(style.Background(design.ColorDanger.Alpha(0.22)))
	accentBroadcastHover     = style.Hover(style.Background(style.Palette.Accent.Alpha(0.22)))
	hoverBgAttr              = style.Hover(style.Background(design.ColorHover))
	noStyleAttr              = style.Of()
)

func (a *app) view() {
	c := ui.Current()
	a.uiCtx = c
	if len(a.pendingToasts) > 0 {
		pending := a.pendingToasts
		a.pendingToasts = nil
		c.Post(func() {
			for _, t := range pending {
				c.AddToast(t)
			}
		})
	}
	ui.Effect(func() {
		switch a.appearanceSig.Get() {
		case appearanceLight:
			c.SetTheme(design.Theme(false))
		case appearanceDark:
			c.SetTheme(design.Theme(true))
		default:
			c.SetThemes(design.Theme(false), design.Theme(true))
		}
	})
	backdrop()
	// 保险库锁定时只显示解锁页面：解锁前连主机名都不该看到。
	ui.Show(a.vaultLocked, a.lockScreen, a.unlockedView)
}

func (a *app) unlockedView() {
	a.shortcuts()
	ui.Row().Style(style.Size(style.Fill), style.Align(style.Stretch), ui.GradientFill(design.Glow)).Children(func() {
		ui.Show(a.sidebarOpen, func() {
			a.sidebar()
			a.sidebarResizeHandle()
		})
		ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
			a.tabBar()
			ui.Show(a.broadcastOn, a.broadcastBar)
			a.workspace()
		})
	})
	a.hostKeyDialog()
	a.authDialog()
	a.challengeDialog()
	a.hostDialog()
	a.groupDialog()
	a.proxiesDialog()
	a.forwardsDialog()
	a.keysDialog()
	a.snippetsDialog()
	a.settingsDialog()
	a.restoreDialog()
	a.syncMergeDialog()
	a.syncOverwriteDialog()
	a.syncConflictDialog()
	a.setupDialog()
	a.deleteDialog()
	a.uploadConfirmDialog()
	a.downloadConfirmDialog()
	a.folderConflictDialog()
	a.lockConfirmDialog()
	a.fileOpDialog()
	a.fileDeleteDialog()
	a.editorDialog()
	a.paletteDialog()
	a.broadcastDialog()
	a.updateDialog()
	a.aiDialogs()
}

// backdrop 给窗口铺上底色渐变。开启毛玻璃时渐变略透明，让桌面的颜色微微透出来，
// 文字仍然有足够的对比度。
func backdrop() {
	c := ui.Current()
	c.Root().Style(style.Dynamic(func() style.Attr {
		// 开启“减少透明度”时窗口已经不用毛玻璃（见 vibrancyFor），这里再保证底色完全不透明，
		// 防止设置刚切换、窗口还没来得及更新时透出桌面。
		if c.Vibrancy().Get() && !c.Preferences().ReduceTransparency {
			return ui.GradientFill(design.WashTranslucent)
		}
		return ui.GradientFill(design.Wash)
	}))
}

func (a *app) hasModalOpen() bool {
	return a.hasModalOpenState(true)
}

func (a *app) hasModalOpenPeek() bool {
	return a.hasModalOpenState(false)
}

func (a *app) hasModalOpenState(track bool) bool {
	readBool := func(sig *ui.Signal[bool]) bool {
		if sig == nil {
			return false
		}
		if track {
			return sig.Get()
		}
		return sig.Peek()
	}

	if readBool(a.setup.open) ||
		readBool(a.restore.open) ||
		readBool(a.auth.open) ||
		readBool(a.pal.open) ||
		readBool(a.form.open) ||
		readBool(a.groupSheet.open) ||
		readBool(a.keyPanel.open) ||
		readBool(a.proxyPanel.open) ||
		readBool(a.forwardPanel.open) ||
		readBool(a.snippetPanel.open) ||
		readBool(a.snippetPanel.confirming) ||
		readBool(a.settingsPanel.open) ||
		readBool(a.settingsPanel.askSyncMerge) ||
		readBool(a.editor.open) ||
		readBool(a.fileOp.open) ||
		readBool(a.update.sheetOpen) ||
		readBool(a.askingLock) ||
		readBool(a.syncOverwriteAskSig) ||
		readBool(a.askConflictsSig) ||
		readBool(a.ai.confirmDanger) ||
		readBool(a.ai.rollbackOpen) ||
		readBool(a.ai.fullOutputOpen) ||
		readBool(a.ai.diffModalOpen) ||
		readBool(a.ai.auditOpen) {
		return true
	}
	if track {
		return (a.keyPanel.deleting != nil && a.keyPanel.deleting.Get() != nil) ||
			(a.proxyPanel.deleting != nil && a.proxyPanel.deleting.Get() != nil) ||
			(a.forwardPanel.deleting != nil && a.forwardPanel.deleting.Get() != nil) ||
			(a.snippetPanel.deleting != nil && a.snippetPanel.deleting.Get() != nil) ||
			(a.deleting != nil && a.deleting.Get() != nil) ||
			(a.fileDelete != nil && a.fileDelete.Get() != nil) ||
			(a.promptsHead != nil && a.promptsHead.Get() != nil) ||
			(a.challengesHead != nil && a.challengesHead.Get() != nil) ||
			(a.broadcastAsk != nil && a.broadcastAsk.Get() != nil) ||
			(a.pendingUploadsHead != nil && a.pendingUploadsHead.Get() != nil) ||
			(a.pendingDownloadsHead != nil && a.pendingDownloadsHead.Get() != nil) ||
			(a.pendingFoldersHead != nil && a.pendingFoldersHead.Get() != nil)
	}
	return (a.keyPanel.deleting != nil && a.keyPanel.deleting.Peek() != nil) ||
		(a.proxyPanel.deleting != nil && a.proxyPanel.deleting.Peek() != nil) ||
		(a.forwardPanel.deleting != nil && a.forwardPanel.deleting.Peek() != nil) ||
		(a.snippetPanel.deleting != nil && a.snippetPanel.deleting.Peek() != nil) ||
		(a.deleting != nil && a.deleting.Peek() != nil) ||
		(a.fileDelete != nil && a.fileDelete.Peek() != nil) ||
		(a.promptsHead != nil && a.promptsHead.Peek() != nil) ||
		(a.challengesHead != nil && a.challengesHead.Peek() != nil) ||
		(a.broadcastAsk != nil && a.broadcastAsk.Peek() != nil) ||
		(a.pendingUploadsHead != nil && a.pendingUploadsHead.Peek() != nil) ||
		(a.pendingDownloadsHead != nil && a.pendingDownloadsHead.Peek() != nil) ||
		(a.pendingFoldersHead != nil && a.pendingFoldersHead.Peek() != nil)
}

func (a *app) shortcuts() {
	mods := chromeShortcut()
	inlineMods, _ := inlineAIShortcut(runtime.GOOS)
	ui.Show(func() bool { return !a.hasModalOpen() }, func() {
		ui.Shortcut(mods, ui.KeyK, a.openPalette)
		ui.Shortcut(mods, ui.KeyI, a.toggleAI)
		ui.Shortcut(inlineMods, ui.KeyI, a.openInlineAI)
		ui.Shortcut(mods, ui.KeyBackslash, a.toggleSidebar)
		ui.Shortcut(mods, ui.KeyJ, a.toggleFiles)
		ui.Shortcut(mods, ui.KeyComma, func() {
			if !a.settingsPanel.open.Peek() {
				a.openSettings()
			}
		})
		ui.Shortcut(mods, ui.KeyE, a.openAIExplainFromActivePane)
		ui.Shortcut(mods, ui.KeyBracketLeft, func() { a.switchTabStep(-1) })
		ui.Shortcut(mods, ui.KeyBracketRight, func() { a.switchTabStep(1) })
		ui.Shortcut(mods|ui.Alt, ui.KeyBracketLeft, func() { a.moveTabStep(-1) })
		ui.Shortcut(mods|ui.Alt, ui.KeyBracketRight, func() { a.moveTabStep(1) })
		ui.Shortcut(mods, ui.KeyT, a.openLocalTerminal)
		ui.Shortcut(mods, ui.KeyN, a.openAdd)
		for i, k := range []ui.Key{ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5, ui.Key6, ui.Key7, ui.Key8, ui.Key9} {
			n := i + 1
			ui.Shortcut(mods, k, func() { a.switchToTabNumber(n) })
		}
		// KeyW 始终拦截在应用层：没有任何标签页时也不交给系统默认关闭整个窗口。
		ui.Shortcut(mods, ui.KeyW, func() {
			if t := a.current(); t != nil {
				a.closeFocused(t)
			}
		})
		ui.Show(func() bool { return a.activeTabMemo.Get() != nil }, func() {
			ui.Shortcut(mods, ui.KeyF, func() {
				if t := a.current(); t != nil {
					a.openSearch(t)
				}
			})
			ui.Show(func() bool {
				t := a.activeTabMemo.Get()
				return t != nil && t.rootSig.Get().leaves() > 1
			}, func() {
				ui.Shortcut(mods|ui.Alt, ui.KeyLeft, func() {
					if t := a.current(); t != nil {
						a.focusPaneStep(t, -1)
					}
				})
				ui.Shortcut(mods|ui.Alt, ui.KeyRight, func() {
					if t := a.current(); t != nil {
						a.focusPaneStep(t, 1)
					}
				})
			})
			ui.Show(func() bool {
				t := a.activeTabMemo.Get()
				return t != nil && (t.local || t.client != nil)
			}, func() {
				ui.Shortcut(mods, ui.KeyD, func() {
					if t := a.current(); t != nil {
						a.split(t, false)
					}
				})
				ui.Shortcut(mods|ui.Alt, ui.KeyD, func() {
					if t := a.current(); t != nil {
						a.split(t, true)
					}
				})
			})
		})
	}, func() {
		// 弹窗打开时只拦截关闭快捷键防止透传关闭整个窗口，其余工作区快捷键不触发。
		ui.Shortcut(mods, ui.KeyW, func() {})
	})
}

// handleChromeShortcut 先于终端默认按键处理截获应用级工作区快捷键。
func (a *app) handleChromeShortcut(mods ui.Modifiers, key ui.Key) bool {
	baseMods := chromeShortcut()
	inlineMods, _ := inlineAIShortcut(runtime.GOOS)
	if mods != baseMods && mods != baseMods|ui.Alt && mods != inlineMods {
		return false
	}
	if a.vault == nil || a.vault.State() == vault.Locked {
		return false
	}
	if a.hasModalOpenPeek() {
		return mods == baseMods && key == ui.KeyW
	}
	switch {
	case mods == baseMods && key == ui.KeyK:
		a.openPalette()
		return true
	case mods == baseMods && key == ui.KeyI:
		a.toggleAI()
		return true
	case mods == inlineMods && key == ui.KeyI:
		a.openInlineAI()
		return true
	case mods == baseMods && key == ui.KeyBackslash:
		a.toggleSidebar()
		return true
	case mods == baseMods && key == ui.KeyJ:
		a.toggleFiles()
		return true
	case mods == baseMods && key == ui.KeyComma:
		if !a.settingsPanel.open.Peek() {
			a.openSettings()
		}
		return true
	case mods == baseMods && key == ui.KeyE:
		a.openAIExplainFromActivePane()
		return true
	case mods == baseMods && key == ui.KeyBracketLeft:
		a.switchTabStep(-1)
		return true
	case mods == baseMods && key == ui.KeyBracketRight:
		a.switchTabStep(1)
		return true
	case mods == (baseMods|ui.Alt) && key == ui.KeyBracketLeft:
		a.moveTabStep(-1)
		return true
	case mods == (baseMods|ui.Alt) && key == ui.KeyBracketRight:
		a.moveTabStep(1)
		return true
	case mods == baseMods && key == ui.KeyT:
		a.openLocalTerminal()
		return true
	case mods == baseMods && key == ui.KeyN:
		a.openAdd()
		return true
	case mods == baseMods && key == ui.KeyW:
		if t := a.current(); t != nil {
			a.closeFocused(t)
		}
		return true
	case mods == baseMods && key >= ui.Key1 && key <= ui.Key9:
		a.switchToTabNumber(int(key-ui.Key1) + 1)
		return true
	}
	t := a.current()
	if t == nil {
		return false
	}
	switch {
	case mods == baseMods && key == ui.KeyF:
		a.openSearch(t)
		return true
	case mods == (baseMods|ui.Alt) && key == ui.KeyLeft && t.root.leaves() > 1:
		a.focusPaneStep(t, -1)
		return true
	case mods == (baseMods|ui.Alt) && key == ui.KeyRight && t.root.leaves() > 1:
		a.focusPaneStep(t, 1)
		return true
	case mods == baseMods && key == ui.KeyD && (t.local || t.client != nil):
		a.split(t, false)
		return true
	case mods == (baseMods|ui.Alt) && key == ui.KeyD && (t.local || t.client != nil):
		a.split(t, true)
		return true
	}
	return false
}

// iconButton 是工具栏上的图标按钮。图标没有文字，所以必须带标签和提示。
func iconButton[L ui.StringValue](icon string, label L, fn func()) ui.Element {
	return ui.ButtonBase().Label(label).Tooltip(label).
		Style(design.IconButtonStyle, design.Hover).
		OnClick(fn).
		Children(func() {
			ui.Icon(design.Icon(icon)).Style(style.FontSize(15), style.TextColor(style.Palette.TextMuted))
		})
}

// raised 让一个元素像卡片一样浮起：细边加两层阴影，一层贴近、一层散开。
func raised(e ui.Element, radius float32) ui.Element {
	return e.Style(design.Raised(radius))
}

// pillMatch 是选中高亮的共享身份：同一个列表里只有一枚高亮，选中项变化时，
// 新的高亮从旧的位置滑过去，而不是在新位置突然出现。
type pillMatch struct{ list string }

// selectionPill 在选中的行里画一枚高亮，铺在行的内容下面。
// raised 为 true 时是浅色下的白色浮起胶囊（深色下是一层提亮）；否则是一层淡淡的底色。
func selectionPill(list string, bg style.Color, raised bool) {
	// 绝对定位的元素默认画在同级元素上面，必须用负的 ZIndex 压到文字下面，否则会盖住内容。
	attrs := []style.Attr{
		style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
		style.ZIndex(-1), style.Radius(design.RadiusRow), style.Background(bg),
		ui.Animate(&ui.Transition{Position: true, Size: true, Colors: true, Shadow: true, Animation: design.Glide, Match: pillMatch{list}}),
	}
	if raised {
		attrs = append(attrs,
			style.Shadow(style.BoxShadow{X: 0, Y: 1, Blur: 2, Color: design.ColorSelectedShadow}),
			style.BorderWidth(1),
			style.BorderColor(lightSelectionCardBorder),
		)
	}
	ui.Box().Key("pill").Style(attrs...).AccessHidden(true).PassThrough(true)
}

// sidebarIconButton 是侧栏底部工具栏的紧凑图标按钮，带 Tooltip、Label 和可选数量角标。
func sidebarIconButton(key, icon, label string, count func() int, fn func()) ui.Element {
	btn := ui.ButtonBase().Key(key).Label(label).
		Style(style.Height(30), style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Gap(3), style.Radius(design.RadiusRow), design.Hover, style.Hover(style.Background(design.ColorHover))).
		OnClick(fn)
	if count == nil {
		return btn.Tooltip(label).Children(func() {
			ui.Icon(design.Icon(icon)).Style(style.FontSize(15), style.TextColor(style.Palette.TextMuted))
		})
	}
	return btn.Tooltip(func() string {
		if n := count(); n > 0 {
			return fmt.Sprintf("%s（%d）", label, n)
		}
		return label
	}).Children(func() {
		ui.Icon(design.Icon(icon)).Style(style.FontSize(15), style.TextColor(style.Palette.TextMuted))
		ui.Show(func() bool { return count() > 0 }, func() {
			ui.Text(func() string { return fmt.Sprint(count()) }).Style(style.FontSize(design.TextSmall-1), style.TextColor(design.ColorTextFaint), style.FontFeatures("tnum"))
		})
	})
}

func (a *app) groupMenu(group string) func(m *ui.Menu) {
	return func(m *ui.Menu) {
		styleGlassMenu(m)
		m.Item(locales.GroupNew()).OnClick(a.openNewGroup)
		m.Item(locales.GroupRename()).OnClick(func() { a.openRenameGroup(group) })
		empty := len(a.allHostsInGroup(group)) == 0
		m.Item(locales.GroupDeleteEmpty()).Disabled(!empty).Danger().OnClick(func() { a.deleteEmptyGroup(group) })
	}
}

func (a *app) groupDialog() {
	a.groupSheet.init()
	title := func() string {
		if a.groupSheet.rename.Get() {
			return locales.GroupRename()
		}
		return locales.GroupNew()
	}
	submit := func() string {
		if a.groupSheet.rename.Get() {
			return locales.Save()
		}
		return "创建分组"
	}
	a.sheet(a.groupSheet.open, 340, 20, a.groupSheet.reset, func() {
		ui.Column().Style(style.Gap(12)).Children(func() {
			ui.Text(title).Style(style.FontSize(design.TextHeading), style.FontWeight(600))
			ui.Field("分组名称", func() {
				in := ui.TextInput(a.groupSheet.name).Placeholder("例如：生产环境").
					OnSubmit(a.submitGroupDialog)
				in.Key("groupNameInput").AutoFocus()
			})
			ui.Show(func() bool { return a.groupSheet.err.Get() != "" }, func() {
				ui.Text(a.groupSheet.err).Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.Danger))
			})
			ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
				design.Button(locales.Cancel()).Key("groupCancel").OnClick(a.groupSheet.reset)
				design.PrimaryButton(submit).Key("groupSubmit").OnClick(a.submitGroupDialog)
			})
		})
	})
}

// sidebar 在筛选时临时展开分组，退出筛选后恢复用户的折叠选择。
func (a *app) sidebar() {
	c := ui.Current()
	filtering := func() bool {
		return strings.TrimSpace(a.hostFilter.Get()) != "" || a.activeTag.Get() != ""
	}
	// 键盘顺序始终使用屏幕上的分组和排序，过滤时才允许回车连接。
	var input *ui.TextInputElement
	findMore := func() {
		query := a.hostFilter.Peek()
		if tag := a.activeTag.Peek(); tag != "" {
			query = strings.TrimSpace(query + " #" + tag)
		}
		a.openPaletteWith(query, paletteAll)
	}
	position := ui.NewSignal(0)
	results := ui.NewMemoFunc(func() []string {
		if !filtering() {
			return nil
		}
		var ids []string
		rows := a.filteredHostsMemo.Get()
		for _, g := range a.groupsMemo.Get() {
			for _, h := range rows[g] {
				ids = append(ids, h.ID)
			}
		}
		return ids
	}, slices.Equal)
	highlight := func() string {
		ids := results.Get()
		if len(ids) == 0 || !input.Focused() {
			return ""
		}
		return ids[clampPaletteIndex(position.Get(), len(ids))]
	}
	move := func(delta int) {
		if n := len(results.Peek()); n > 0 {
			position.Set((clampPaletteIndex(position.Peek(), n) + delta + n) % n)
		}
	}
	clearFilters := func() {
		a.hostFilter.Set("")
		a.activeTag.Set("")
	}
	ui.Watch(func() [2]string { return [2]string{a.hostFilter.Get(), a.activeTag.Get()} }, func(_, _ [2]string) {
		position.Set(0)
		a.sidebarScroll.ScrollTo(0, 0)
	})
	ui.WatchFunc(a.allTagsMemo.Get, func(tags, _ []string) {
		if cur := a.activeTag.Peek(); cur != "" && !slices.Contains(tags, cur) {
			a.activeTag.Set("")
		}
	}, slices.Equal)

	// 侧栏的宽度一步到位（不让终端逐帧改尺寸），内容从左侧滑入、淡入。
	ui.Column().Key("sidebar").Style(style.Width(a.effectiveSidebarWidth), style.NoShrink(true), design.SlideIn(-14)).DragWindow().Children(func() {
		// 背板单独绘制，圆角与边距不改变侧栏宽度和终端列数。
		ui.Box().Style(style.Position(style.Absolute), style.Insets(6, 3, 7, 6), style.ZIndex(-1),
			style.Radius(design.RadiusCard), ui.GradientFill(design.SidebarWash),
			style.BorderWidth(1), style.BorderColor(design.ColorRailEdge),
			style.Shadow(style.BoxShadow{Y: 3, Blur: 12, Spread: -4, Color: design.ColorCardShadow}),
		).PassThrough(true).AccessHidden(true)
		ui.Box().Style(style.Height(func() float32 {
			return max(c.TitleBar().Get().Height, 12)
		}), style.NoShrink(true))

		ui.Column().Style(style.Padding(2, 12, 10, 12)).Children(func() {
			// 搜索框 + 清除按钮 + 快捷键提示 + 顶部“+”新建菜单（添加主机 / 本地终端 / 新建分组）。
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Row().Key("hostFilterRow").Style(style.Height(32), style.Grow(1), style.MinWidth(0), style.Padding(0, 4, 0, 10), style.Gap(4), style.Align(style.Center), style.Radius(design.RadiusRow), style.Background(design.ColorRailControl)).Children(func() {
					ui.Icon(design.Icon("search")).Style(style.FontSize(14), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
					input = ui.TextInput(a.hostFilter).Search().Placeholder("过滤主机").OnTextKey(func(k ui.TextKey) bool {
						if k.Mods != 0 {
							return false
						}
						switch k.Key {
						case ui.KeyDown:
							move(1)
						case ui.KeyUp:
							move(-1)
						case ui.KeyEscape:
							if k.Text() != "" || a.activeTag.Peek() != "" {
								clearFilters()
							} else {
								a.focusWorkspace()
							}
						default:
							return false
						}
						return true
					}).OnSubmit(func() {
						if h, ok := a.hostByID(ui.Untrack(highlight)); ok {
							a.open(h)
						}
					})
					input.OnShortcut(chromeShortcut(), ui.KeyK, findMore).
						Label("过滤主机").
						Key("hostFilter").
						Style(style.PaddingX(0), style.Grow(1), style.MinWidth(0), style.FontSize(design.TextSmall), style.BorderWidth(0), style.BorderColor(style.Transparent), style.Background(style.Transparent))
					ui.Show(func() bool { return a.hostFilter.Get() != "" }, func() {
						ui.ButtonBase().Key("clearHostFilterInput").Label("清除过滤").Tooltip("清除过滤文字").
							Style(style.Width(20), style.Height(20), style.Align(style.Center), style.Justify(style.Center), style.Radius(4), style.NoShrink(true), design.Hover, style.Hover(style.Background(design.ColorHover))).
							KeepFocus().OnClick(func() { a.hostFilter.Set(""); input.Focus() }).
							Children(func() {
								ui.Icon(design.Icon("x")).Style(style.FontSize(12), style.TextColor(design.ColorTextFaint))
							})
					})
					ui.ButtonBase().Key("openPalette").Label(locales.ViewSearchHostsAndActions()).
						Style(style.Height(22), style.MinWidth(22), style.Padding(0, 5), style.Align(style.Center), style.Justify(style.Center), style.Radius(6), style.NoShrink(true), design.Hover, style.Hover(style.Background(design.ColorHover))).
						Tooltip("命令面板（" + shortcutText("K") + "）").
						OnClick(findMore).
						Children(func() {
							if runtime.GOOS == "darwin" {
								ui.Text(shortcutText("K")).Style(style.FontSize(design.TextSmall), style.TextColor(design.ColorTextFaint), style.NoWrap(true))
							} else {
								ui.Icon(design.Icon("command")).Style(style.FontSize(13), style.TextColor(design.ColorTextFaint))
							}
						})
				})
				ui.ButtonBase().Key("sidebarAddMenu").Label("新建").Tooltip("新建主机、本地终端或分组").
					Style(style.Width(30), style.Height(30), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true), design.PrimaryFace).
					PopoverMenuButton(func(m *ui.Menu) {
						styleGlassMenu(m)
						m.Item(locales.AddHost()).OnClick(a.openAdd)
						m.Item(locales.LocalTerminal()).OnClick(a.openLocalTerminal)
						m.Separator()
						m.Item(locales.GroupNew()).OnClick(a.openNewGroup)
					}, menuButtonOptions()).
					Children(func() {
						ui.Icon(design.Icon("plus")).Style(style.FontSize(15), style.TextColor(design.ColorActionText))
					})
				ui.Show(func() bool { return len(a.hostsSig.Get()) > 0 }, func() {
					ui.ButtonBase().Key("probeHosts").Label("检测连通性").Tooltip("检测全部主机连通性").
						Style(style.Width(30), style.Height(30), style.Align(style.Center), style.Justify(style.Center), style.Radius(design.RadiusRow), style.NoShrink(true), design.Hover, style.Hover(style.Background(design.ColorHover))).
						OnClick(func() { a.probeAllHosts(true) }).
						Children(func() {
							ui.Show(a.isProbingHosts, func() {
								loading.Radar(loading.Options{FrameRate: 30, Size: 15, Color: style.Palette.Accent}).Label("正在检测连通性")
							}, func() {
								ui.Icon(design.Icon("radar")).Style(style.FontSize(14), style.TextColor(style.Palette.TextMuted))
							})
						})
				})
			})
			ui.Show(func() bool { return len(a.allTagsMemo.Get()) > 0 }, func() {
				ui.ScrollView().Style(style.MaxHeight(58)).Children(func() {
					ui.Row().Key("tagFilterRow").Style(style.Padding(6, design.ScrollGutter, 0, 0), style.Gap(5), style.Wrap(true)).Children(func() {
						ui.For(a.allTagsMemo, func(tg string) string { return tg }, func(tagName string) {
							selected := func() bool { return a.activeTag.Get() == tagName }
							ui.ButtonBase().Key("tagFilter:"+tagName).Label("筛选标签 "+tagName).AccessSelected(selected).
								Style(
									style.Height(22), style.Padding(0, 8), style.Radius(design.RadiusChip),
									style.Align(style.Center), design.Hover,
									style.Background(func() style.Color {
										if selected() {
											return style.Palette.Accent.Alpha(0.16)
										}
										return design.ColorChip
									}),
									style.Dynamic(func() style.Attr {
										if selected() {
											return noStyleAttr
										}
										return hoverBgAttr
									}),
								).
								OnClick(func() {
									if a.activeTag.Peek() == tagName {
										a.activeTag.Set("")
									} else {
										a.activeTag.Set(tagName)
									}
								}).
								Children(func() {
									ui.Text("#"+tagName).Style(
										style.FontSize(design.TextSmall-1),
										style.TextColor(func() style.Color {
											if selected() {
												return style.Palette.Accent
											}
											return style.Palette.TextMuted
										}),
										style.FontWeight(500), style.NoWrap(true),
									)
								})
						})
					})
				})
			})
		})

		ui.Show(filtering, func() {
			ui.Row().Style(style.Margin(0, 14, 6, 14), style.Align(style.Center), style.Gap(4)).Children(func() {
				ui.Text(func() string { return fmt.Sprintf("%d 台主机", len(results.Get())) }).Style(design.TextSmallStyle, design.TextMutedStyle, style.Grow(1)).Tooltip(locales.HostFilterSortHint())
				ui.Show(func() bool { return input.Focused() && len(results.Get()) > 0 }, func() {
					ui.Text("↑↓ 选择  ↵ 打开").Style(design.TextSmallStyle, design.TextMutedStyle, style.SingleLine(true), style.MinWidth(0), style.Ellipsis("…"))
				})
				ui.ButtonBase().Key("clearHostFilter").Label("清空").Tooltip("清空搜索和标签筛选").KeepFocus().
					Style(style.Height(24), style.PaddingX(4), style.Align(style.Center), style.NoShrink(true)).
					OnClick(clearFilters).Children(func() {
					ui.Text("清空").Style(design.TextSmallStyle, style.TextColor(style.Palette.Accent), style.FontWeight(600))
				})
			})
		})
		ui.Box().Style(style.Grow(1), style.MinHeight(0), style.Overflow(style.Clip)).Children(func() {
			ui.ScrollView().Key("sidebarHostScroll").Style(style.Width(style.Fill), style.Height(style.Fill)).TrackScroll(a.sidebarScroll).Children(func() {
				ui.Column().Style(style.Padding(0, design.ScrollGutter, 10, 10), style.Gap(12)).Children(func() {
					emptyVault := func() bool {
						return len(a.hostsSig.Get()) == 0 && len(a.customGroupsSig.Get()) == 0
					}
					visibleGroupNames := func() []string {
						isFilt := filtering()
						allGroups := a.groupsMemo.Get()
						filtered := a.filteredHostsMemo.Get()
						custom := a.customGroupsSig.Get()
						out := make([]string, 0, len(allGroups))
						for _, g := range allGroups {
							rows := filtered[g]
							if len(rows) > 0 || (!isFilt && slices.Contains(custom, g)) {
								out = append(out, g)
							}
						}
						return out
					}
					ui.Show(emptyVault, a.sidebarEmpty, func() {
						ui.Show(func() bool { return len(visibleGroupNames()) == 0 }, func() {
							ui.Column().Style(style.Gap(6), style.Padding(6), style.Align(style.Center)).Children(func() {
								ui.Text("没有匹配的主机").Style(design.TextSmallStyle, design.TextMutedStyle)
								design.Button("在命令面板中搜索").Key("filterSearchAll").Style(style.Height(26), style.PaddingX(8)).OnClick(findMore)
							})
						}, func() {
							ui.For(visibleGroupNames, func(g string) string { return g }, func(group string) {
								rowsFn := func() []hosts.Host { return a.filteredHostsMemo.Get()[group] }
								collapsed := func() bool { return !filtering() && a.collapsedGroups.Has(group) }
								ui.Column().Key("group:" + group).Style(style.Gap(2)).Children(func() {
									groupInsert := ui.NewSignal(false)
									header := ui.ButtonBase().Key("groupToggle:"+group).
										Label(func() string {
											if collapsed() {
												return "展开 " + group
											}
											return "折叠 " + group
										}).
										Style(style.Height(24), style.Padding(0, 6), style.Gap(4), style.Justify(style.Start), style.Align(style.Center), style.Radius(design.RadiusRow), design.Hover, style.Hover(style.Background(design.ColorHover))).
										PopoverMenu(a.groupMenu(group)).
										Disabled(filtering).OnClick(func() { a.toggleGroup(group) }).
										OnDragOver(func(_ hostDrag, over bool) {
											if !over || filtering() {
												groupInsert.Set(false)
												return
											}
											groupInsert.Set(true)
										}).
										OnDrop(func(dropped hostDrag, _ ui.Point) {
											groupInsert.Set(false)
											if filtering() {
												return
											}
											if err := a.moveHostOrder(dropped.ID, "", group); err != nil {
												a.notice.Set("调整主机分组失败：" + err.Error())
											}
										})
									header.Children(func() {
										ui.Show(collapsed, func() {
											ui.Icon(design.Icon("chevron-right")).Style(style.FontSize(12), style.TextColor(design.ColorTextFaint), style.NoShrink(true))
										}, func() {
											ui.Icon(design.Icon("chevron-down")).Style(style.FontSize(12), style.TextColor(design.ColorTextFaint), style.NoShrink(true))
										})
										ui.Text(group).Style(style.FontSize(design.TextSmall), style.FontWeight(500), style.TextColor(design.ColorTextFaint), style.Grow(1), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…")).TooltipTruncated()
										ui.Show(func() bool {
											if !collapsed() {
												return false
											}
											_ = a.tabsSig.Get()
											return slices.ContainsFunc(rowsFn(), func(h hosts.Host) bool {
												return a.hasTabForHost(h.ID)
											})
										}, func() {
											ui.Box().Style(style.Width(5), style.Height(5), style.Radius(3), style.Background(design.ColorLive), style.NoShrink(true))
										})
										ui.Show(func() bool { return collapsed() && len(rowsFn()) > 0 }, func() {
											ui.Text(func() string { return fmt.Sprint(len(rowsFn())) }).Style(style.FontSize(design.TextSmall-1), style.TextColor(design.ColorTextFaint), style.FontFeatures("tnum"), style.NoShrink(true))
										})
										ui.Show(groupInsert, func() {
											ui.Box().Style(style.Position(style.Absolute), style.Bottom(0), style.Left(4), style.Right(4), style.Height(2), style.Radius(1), style.Background(style.Palette.Accent)).PassThrough(true).AccessHidden(true)
										})
									})
									ui.Show(func() bool { return !collapsed() }, func() {
										ui.For(rowsFn, func(h hosts.Host) string { return h.ID }, func(h hosts.Host) { a.hostRow(h, highlight) })
										ui.Show(func() bool { return !filtering() && len(rowsFn()) > 0 }, func() {
											endInsert := ui.NewSignal(false)
											ui.Box().Key("groupEnd:"+group).Style(style.Height(8), style.NoShrink(true)).
												OnDragOver(func(dragged hostDrag, over bool) {
													rows := rowsFn()
													if !over || filtering() || len(rows) == 0 || dragged.ID == rows[len(rows)-1].ID {
														endInsert.Set(false)
														return
													}
													endInsert.Set(true)
												}).
												OnDrop(func(dropped hostDrag, _ ui.Point) {
													endInsert.Set(false)
													rows := rowsFn()
													if filtering() || len(rows) == 0 || dropped.ID == rows[len(rows)-1].ID {
														return
													}
													if err := a.moveHostOrder(dropped.ID, "", group); err != nil {
														a.notice.Set("调整主机排序失败：" + err.Error())
													}
												}).
												Children(func() {
													ui.Show(endInsert, func() {
														ui.Box().Style(style.Position(style.Absolute), style.Top(2), style.Left(8), style.Right(8), style.Height(2), style.Radius(1), style.Background(style.Palette.Accent)).PassThrough(true).AccessHidden(true)
													})
												})
										})
									})
								})
							})
						})
					})
				})
			})
			ui.Show(func() bool { return a.sidebarScroll.Y() > 2 }, func() {
				ui.Box().Style(style.Position(style.Absolute), style.Top(0), style.Left(6), style.Right(3), style.Height(16)).PassThrough(true).AccessHidden(true).
					Material(glass.ScrollEdge{Background: design.SidebarWash.Stops[0].Color})
			})
			ui.Show(func() bool { return a.sidebarScroll.MaxY() > 0 && a.sidebarScroll.Y() < a.sidebarScroll.MaxY()-2 }, func() {
				ui.Box().Style(style.Position(style.Absolute), style.Bottom(0), style.Left(6), style.Right(3), style.Height(16)).PassThrough(true).AccessHidden(true).
					Material(glass.ScrollEdge{Bottom: true, Background: design.SidebarWash.Stops[2].Color})
			})
		})

		ui.Column().Style(style.Padding(6, 12, 14, 13), style.Gap(4)).Children(func() {
			noticeBanner("hostsError", "dismissHostsError", "关闭系统错误", a.hostsError, func() { a.hostsError.Set("") })
			noticeBanner("notice", "dismissNotice", "关闭通知", a.notice, func() { a.notice.Set("") })
			a.syncStatus()
			ui.Row().Key("sidebarToolbar").Style(style.Gap(2), style.Padding(3), style.Radius(design.RadiusCard), style.Background(design.ColorRailControl), style.Align(style.Center)).Children(func() {
				sidebarIconButton("openKeys", "key-round", locales.ViewKeys(), func() int { return len(a.keysSig.Get()) }, a.openKeys)
				sidebarIconButton("openProxies", "globe", locales.Proxy(), func() int { return len(a.proxiesSig.Get()) }, a.openProxies)
				sidebarIconButton("openForwards", "arrow-left-right", locales.PortForward(), func() int { return len(a.forwardsSig.Get()) }, a.openForwards).
					Tooltip(func() string {
						_ = a.forwardRev.Get()
						if len(a.tunnels) > 0 {
							return locales.ViewForwardsRunningTooltip(locales.PortForward(), len(a.tunnels))
						}
						if n := len(a.forwardsSig.Get()); n > 0 {
							return fmt.Sprintf("%s（%d）", locales.PortForward(), n)
						}
						return locales.PortForward()
					}).
					Children(func() {
						ui.Show(func() bool {
							_ = a.forwardRev.Get()
							return len(a.tunnels) > 0
						}, func() {
							ui.Box().Style(style.Width(5), style.Height(5), style.Radius(3), style.Background(design.ColorLive), style.NoShrink(true))
						})
					})
				sidebarIconButton("openSnippets", "code", "片段", func() int { return len(a.snippetsSig.Get()) }, a.openSnippets).
					Tooltip(func() string {
						if n := len(a.snippetsSig.Get()); n > 0 {
							return fmt.Sprintf("代码片段（%d）", n)
						}
						return "代码片段"
					})
				sidebarIconButton("openSettings", "settings", locales.Settings(), nil, a.openSettings).
					Tooltip(locales.Settings() + "（" + shortcutText(",") + "）")
			})
		})
	})
}

func (a *app) sidebarResizeHandle() {
	// 放在侧栏最右侧 6px 范围内，紧邻内容区左缘而不伸进内容区，避免后续列遮挡命中区域。
	verticalResizeHandle(resizeHandleConfig{
		key:          "sidebarResize",
		label:        "调整侧栏宽度",
		width:        6,
		margin:       style.Margin(0, 0, 0, -6),
		justify:      style.End,
		lineWidth:    1.5,
		lineMarginV:  12,
		defaultWidth: 240,
		minWidth:     200,
		maxWidth:     func() float32 { return 360 },
		step:         16,
		getWidth:     a.effectiveSidebarWidth,
		setWidth:     func(w float32) { a.sidebarWidth.Set(w) },
		onCommit: func() {
			if a.devicePath != "" {
				next := a.local
				next.SidebarWidth = a.sidebarWidth.Peek()
				_ = a.saveLocal(next)
			}
		},
	})
}

func noticeBanner(key, dismissKey, dismissLabel string, message *ui.Signal[string], dismiss func()) {
	ui.Show(func() bool { return message.Get() != "" }, func() {
		ui.Row().Key(key).Style(style.Padding(6, 6, 6, 10), style.Margin(0, 0, 4, 0), style.Gap(6), style.Align(style.Start), style.Radius(design.RadiusRow), style.Background(design.ColorDangerSoft)).Children(func() {
			ui.Text(message).Style(style.FontSize(design.TextSmall), style.TextColor(design.ColorDanger), style.Grow(1), style.MinWidth(0)).Selectable()
			ui.ButtonBase().Key(dismissKey).
				Style(style.Width(20), style.Height(20), style.Align(style.Center), style.Justify(style.Center), style.Radius(4), style.NoShrink(true), design.Hover, style.Hover(style.Background(design.ColorDanger.Alpha(0.14)))).
				Label(dismissLabel).Tooltip(dismissLabel).
				OnClick(dismiss).
				Children(func() {
					ui.Icon(design.Icon("x")).Style(style.FontSize(12), style.TextColor(design.ColorDanger))
				})
		})
	})
}

// syncStatus 在侧栏底部放一个不占终端宽度的状态。没开同步时不显示。
func (a *app) syncStatus() {
	show := func() bool {
		_ = a.syncRev.Get()
		return a.syncConfigured() || a.syncErr != "" || a.syncing
	}
	statusState := func() (mode int, caption, tip, icon string) {
		_ = a.syncRev.Get()
		switch {
		case a.syncing:
			return 1, "正在同步", "正在与同步服务对齐", "refresh-cw"
		case a.syncErr != "":
			return 2, "同步失败", a.syncErr, "cloud-off"
		case !a.lastSync.IsZero():
			return 3, "同步正常", "上次同步 " + formatSyncTime(a.lastSync), "cloud"
		default:
			return 0, "等待同步", "已开启同步，还没有成功对齐过", "cloud"
		}
	}
	ui.Show(show, func() {
		ui.ButtonBase().Key("syncStatus").Label("同步状态").
			Tooltip(func() string {
				_, _, tip, _ := statusState()
				return tip
			}).
			Style(
				style.Height(28), style.Padding(0, 8), style.Gap(8),
				style.Justify(style.Start), style.Align(style.Center),
				style.Radius(design.RadiusRow), design.Hover,
				style.Hover(style.Background(design.ColorHover)),
			).
			OnClick(func() {
				if !a.settingsPanel.open.Peek() {
					a.openSettingsAt(settingsTabSync, false)
				} else {
					a.switchSettingsTab(settingsTabSync)
				}
			}).
			Children(func() {
				color := func() style.Color {
					mode, _, _, _ := statusState()
					if mode == 2 {
						return design.ColorDanger
					}
					return style.Palette.TextMuted
				}
				ui.Show(func() bool {
					mode, _, _, _ := statusState()
					return mode == 1
				}, func() {
					loading.Arc(loading.Options{FrameRate: 30, Size: 13, Color: style.Palette.Accent}).Label("正在同步").Style(style.NoShrink(true))
				}, func() {
					ui.DynamicOn(func() string {
						_, _, _, ic := statusState()
						return ic
					}, func(ic string) {
						ui.Icon(design.Icon(ic)).Style(style.FontSize(13), style.TextColor(color))
					})
				})
				ui.Text(func() string {
					_, caption, _, _ := statusState()
					return caption
				}).Style(style.FontSize(design.TextSmall), style.TextColor(color), style.SingleLine(true))
			})
	})
}

func (a *app) sidebarEmpty() {
	ui.Column().Style(style.Padding(10, 10), style.Gap(6)).Children(func() {
		ui.Text(locales.ViewNoHosts()).Style(style.FontWeight(600))
		ui.Text(locales.ViewNoHostsHint()).
			Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted))
		ui.Show(func() bool {
			return !a.vaultLocked.Get() && a.vault != nil && a.vault.Empty()
		}, func() {
			design.Button("从同步恢复").Key("restoreOpen").OnClick(a.openRestore)
		})
	})
}

func hostTooltip(h hosts.Host, health hostHealth) string {
	proto := "SSH"
	switch h.EffectiveProtocol() {
	case hosts.ProtocolTelnet:
		proto = "Telnet"
	case hosts.ProtocolSerial:
		proto = "串口"
	}
	parts := []string{fmt.Sprintf("%s · %s", proto, h.Target())}
	if h.Distro != "" {
		parts = append(parts, "系统: "+h.Distro)
	}
	if jumps := hosts.SplitJumps(h.ProxyJump); len(jumps) > 0 {
		parts = append(parts, "跳板: "+strings.Join(jumps, " → "))
	}
	if len(h.Tags) > 0 {
		parts = append(parts, "标签: "+strings.Join(h.Tags, ", "))
	}
	switch health.state {
	case probeChecking:
		parts = append(parts, "连通性: 正在检测…")
	case probeOK:
		if health.latency > 0 {
			parts = append(parts, "连通性: 可达 · "+formatLatency(health.latency))
		} else {
			parts = append(parts, "连通性: 可用")
		}
	case probeFail:
		if health.err != "" {
			parts = append(parts, "连通性: 不可达（"+health.err+"）")
		} else {
			parts = append(parts, "连通性: 不可达")
		}
	}
	if h.Production {
		parts = append(parts, "生产环境")
	}
	return strings.Join(parts, "\n")
}

func (a *app) hostRow(h hosts.Host, highlight func() string) {
	selected := func() bool {
		cur := a.activeTabMemo.Get()
		return cur != nil && cur.hostSig.Get().ID == h.ID
	}
	connected := func() bool {
		_ = a.tabsSig.Get()
		return a.hasTabForHost(h.ID)
	}
	busy := func() bool {
		_ = a.connectingKeys.Get()
		return a.isHostConnecting(h.ID)
	}
	healthSig := a.healthSig(h.ID)
	menu := a.hostMenu(h)
	filtering := func() bool {
		return strings.TrimSpace(a.hostFilter.Get()) != "" || a.activeTag.Get() != ""
	}

	insertPos := ui.NewSignal(0) // -1: 上方插入，1: 下方插入，0: 不显示
	// 外层负责背景、悬停和选中高亮，里面并排放主机按钮和“更多”按钮。
	// 两个按钮不能嵌套：嵌在按钮里的按钮，读屏软件和键盘都找不到。
	line := ui.Row().Key("line:"+h.ID).Group().
		Style(
			style.Align(style.Center), style.Padding(0, 6, 0, 0),
			style.Radius(design.RadiusRow), design.Hover,
			style.Hover(style.Background(design.ColorHover)),
		).
		OnDragOver(func(dragged hostDrag, over bool) {
			if !over || filtering() || dragged.ID == h.ID {
				insertPos.Set(0)
				return
			}
			if dHost, ok := a.hostByID(dragged.ID); ok && dHost.Group == h.Group {
				groupList := a.allHostsInGroup(h.Group)
				fromIdx := slices.IndexFunc(groupList, func(x hosts.Host) bool { return x.ID == dragged.ID })
				toIdx := slices.IndexFunc(groupList, func(x hosts.Host) bool { return x.ID == h.ID })
				if fromIdx >= 0 && toIdx >= 0 && fromIdx < toIdx {
					insertPos.Set(1)
					return
				}
			}
			insertPos.Set(-1)
		}).
		OnDrop(func(dropped hostDrag, _ ui.Point) {
			insertPos.Set(0)
			if filtering() || dropped.ID == h.ID {
				return
			}
			if err := a.moveHostOrder(dropped.ID, h.ID, h.Group); err != nil {
				a.notice.Set("调整主机排序失败：" + err.Error())
			}
		})

	keyboardSelected := func() bool { return highlight() == h.ID }
	line.Style(style.When(keyboardSelected, style.Background(design.ColorRailControl)))
	ui.Watch(keyboardSelected, func(on, _ bool) {
		if on {
			line.ScrollIntoView(ui.ScrollIntoViewOptions{NearestContainer: true})
		}
	})
	line.Children(func() {
		ui.Show(func() bool { return insertPos.Get() < 0 }, func() {
			ui.Box().Style(style.Position(style.Absolute), style.Top(0), style.Left(8), style.Right(8), style.Height(2), style.Radius(1), style.Background(style.Palette.Accent)).PassThrough(true).AccessHidden(true)
		})
		ui.Show(func() bool { return insertPos.Get() > 0 }, func() {
			ui.Box().Style(style.Position(style.Absolute), style.Bottom(0), style.Left(8), style.Right(8), style.Height(2), style.Radius(1), style.Background(style.Palette.Accent)).PassThrough(true).AccessHidden(true)
		})
		ui.Show(selected, func() {
			selectionPill("hosts", design.ColorSelected, true)
		})

		ui.DynamicOn(filtering, func(isFiltering bool) {
			row := ui.ButtonBase().Key("host:"+h.ID).Label(h.Name).AccessSelected(keyboardSelected).
				Tooltip(func() string { return hostTooltip(h, healthSig.Get()) }).
				Description(func() string {
					if busy() {
						return locales.ViewConnecting()
					}
					return ""
				}).
				Style(style.Grow(1), style.MinWidth(0), style.Padding(6, 4, 6, 10), style.Gap(10), style.Justify(style.Start), style.Align(style.Center)).
				OnClick(func() { a.clickHost(h) }).
				OnPointer(func(ev ui.PointerEvent) {
					if ev.Kind == ui.PointerPress && ev.Button == 0 && ev.Clicks >= 2 {
						a.doubleClickHost(h)
					}
				}).
				PopoverMenu(menu)
			if !isFiltering {
				row.Drag(hostDrag{ID: h.ID}).DragStartDistance(6)
			}
			row.Children(func() {
				ui.Show(busy, func() {
					// 连接中斑纹明显呼吸，代替转圈图标：状态就落在这台主机自己的标识上。
					breathe := ui.Keyframes(design.Breathe, design.BreatheOptions)
					design.DistroCoatView(h.ID, h.Distro, h.Production, 26).Style(ui.LiveOpacity(breathe))
				}, func() {
					ui.Show(func() bool {
						return !connected() && healthSig.Get().state == probeFail
					}, func() {
						// 离线斑纹本身已置灰，保持不透明，避免混入侧栏的蓝色。
						design.DistroCoatViewMuted(h.ID, h.Distro, h.Production, 26)
					}, func() {
						design.DistroCoatView(h.ID, h.Distro, h.Production, 26)
					})
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
					ui.Text(h.Name).Style(style.FontWeight(500), style.SingleLine(true), style.Ellipsis("…"))
					sub := h.Target()
					if jumps := hosts.SplitJumps(h.ProxyJump); len(jumps) > 0 {
						// 经跳板机的主机显示途经路线：连不上时，用户第一眼就知道该先查哪一台。
						sub = locales.ViewVia(strings.Join(jumps, " → "))
					}
					ui.Text(sub).Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"))
					if len(h.Tags) > 0 {
						ui.Row().Style(style.Gap(4), style.Padding(2, 0, 0, 0), style.Wrap(true)).Children(func() {
							shown := min(len(h.Tags), 3)
							for _, tg := range h.Tags[:shown] {
								ui.Row().Style(style.Height(16), style.Padding(0, 5), style.Radius(design.RadiusChip), style.Background(design.ColorChip), style.Align(style.Center)).Children(func() {
									ui.Text("#"+tg).Style(style.FontSize(design.TextSmall-2), style.TextColor(design.ColorTextFaint), style.NoWrap(true))
								})
							}
							if len(h.Tags) > 3 {
								ui.Textf("+%d", len(h.Tags)-3).Style(style.FontSize(design.TextSmall-2), style.TextColor(design.ColorTextFaint), style.NoWrap(true))
							}
						})
					}
				})
				// 右侧绿点仅表示当前主机已打开会话，不与连通性探测结果复用，避免误判“已连接”。
				ui.Show(connected, func() {
					tip := func() string {
						_ = a.tabsSig.Get()
						res := locales.ViewConnected()
						if cur := a.activeTabMemo.Get(); cur != nil && cur.hostSig.Get().ID == h.ID {
							if lat := cur.latencySig.Get(); lat > 0 {
								return res + " · " + formatLatency(lat)
							}
						}
						for _, tb := range a.tabsSig.Get() {
							if tb.hostSig.Get().ID == h.ID {
								if lat := tb.latencySig.Get(); lat > 0 {
									return res + " · " + formatLatency(lat)
								}
							}
						}
						return res
					}
					ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(design.ColorLive), style.NoShrink(true)).Label(locales.ViewConnected()).Tooltip(tip)
				})
			})
		})

		// “更多”按钮只在悬停、聚焦或选中时显示，打开和右键相同的菜单：
		// 不知道可以右键的人也能找到编辑和删除。键盘用户在行上按菜单键或 Shift+F10。
		ui.ButtonBase().Key("more:"+h.ID).Label(locales.MoreActions()).
			Style(
				style.Width(24), style.Height(24),
				style.Align(style.Center), style.Justify(style.Center),
				style.Radius(6), style.NoShrink(true), design.Hover,
				style.Opacity(func() float32 {
					if selected() {
						return 1
					}
					return 0
				}),
				style.GroupHover(style.Opacity(1)),
				style.FocusVisible(style.Opacity(1)),
				style.Hover(style.Background(design.ColorHover)),
			).
			PopoverMenuButton(menu, menuButtonOptions()).
			Children(func() {
				ui.Icon(design.Icon("ellipsis")).Style(style.FontSize(14), style.TextColor(style.Palette.TextMuted))
			})
	})
}

// tabBar 把标签放进标题栏，省下一整行高度给终端。它和侧栏一样透明，选中的标签浮起来。
func (a *app) tabBar() {
	c := ui.Current()
	left := func() float32 {
		if a.sidebarOpen.Get() {
			return 4
		}
		return max(c.TitleBar().Get().Left, design.Gap)
	}
	right := func() float32 {
		return max(c.TitleBar().Get().Right+design.Gap, design.Gap+2)
	}
	height := func() float32 {
		return max(c.TitleBar().Get().Height, 40)
	}
	ui.Row().
		Style(
			style.Height(height), style.NoShrink(true),
			style.PaddingTop(0), style.PaddingBottom(0),
			style.PaddingLeft(left), style.PaddingRight(right),
			style.Gap(4), style.Align(style.Center),
		).
		DragWindow().
		Children(func() {
			ui.ButtonBase().Key("toggleSidebar").
				Label(func() string {
					if a.sidebarOpen.Get() {
						return locales.ViewHideSidebar()
					}
					return locales.ViewShowSidebar()
				}).
				Tooltip(func() string {
					if a.sidebarOpen.Get() {
						return locales.ViewHideSidebarShortcut(shortcutText("\\"))
					}
					return locales.ViewShowSidebarShortcut(shortcutText("\\"))
				}).
				Style(design.IconButtonStyle, design.Hover).
				OnClick(a.toggleSidebar).
				Children(func() {
					ui.Icon(design.Icon("panel-left")).Style(style.FontSize(15), style.TextColor(style.Palette.TextMuted))
				})
			hasConnectingTabs := func() bool {
				return len(a.tabsSig.Get()) > 0 && len(a.connectingKeys.Get()) > 0
			}
			hasAnyTabOrConn := func() bool {
				return len(a.tabsSig.Get()) > 0 || hasConnectingTabs()
			}
			ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Gap(4), style.Align(style.Center)).Children(func() {
				ui.Show(hasAnyTabOrConn, func() {
					ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Shrink(1), style.MinWidth(0), style.Height(32), style.Gap(4), style.Align(style.Center)).Key("tabScroll").
						Scrollbars(false).Children(func() {
						ui.For(a.tabsSig, func(t *tab) int { return t.id }, func(t *tab) {
							a.tabItem(t)
						})
						ui.Show(hasConnectingTabs, func() {
							ui.For(a.connectingKeys, func(hostID string) string { return hostID }, func(hostID string) {
								a.connectingTabPill(hostID)
							})
						})
					})
				})
				iconButton("plus", "新建标签页", a.openLocalTerminal).Tooltip("新建本地终端（" + shortcutText("T") + "）")
				ui.Show(func() bool { return len(a.tabsSig.Get()) > 1 }, func() {
					iconButton("chevron-down", "切换会话", func() { a.openPaletteWith("", paletteSessions) }).
						Key("pickSession").Tooltip("搜索已打开的标签页")
				})
			})
			ui.Show(func() bool { return a.activeTabMemo.Get() != nil }, func() {
				ui.Show(func() bool {
					t := a.activeTabMemo.Get()
					if t == nil || t.local {
						return false
					}
					_ = a.hostsSig.Get()
					return !a.isSavedHost(t.hostSig.Get().ID) // 本地终端不是主机，不能保存
				}, func() {
					design.Button(locales.ViewSaveAsHost()).Key("saveAsHost").
						Style(style.Height(28), style.Padding(0, 8), style.Background(design.ColorSelected), style.Radius(design.RadiusRow)).
						OnClick(func() {
							if t := a.activeTabMemo.Peek(); t != nil {
								a.openSaveHost(t.host)
							}
						})
				})
				iconButton("search", locales.ViewFindShortcut(shortcutText("F")), func() {
					if t := a.activeTabMemo.Peek(); t != nil {
						a.openSearch(t)
					}
				}).Style(style.Background(func() style.Color {
					if t := a.activeTabMemo.Get(); t != nil {
						if foc := t.focusSig.Get(); foc != nil && foc.searchOpen.Get() {
							return style.Palette.Accent.Alpha(0.14)
						}
					}
					return style.Transparent
				}))
				ui.Show(func() bool {
					t := a.activeTabMemo.Get()
					return t != nil && !t.local && t.client != nil
				}, func() {
					iconButton("folder", locales.ViewFilesShortcut(shortcutText("J")), a.toggleFiles).
						Style(style.Background(func() style.Color {
							if a.filesOpen.Get() {
								return style.Palette.Accent.Alpha(0.14)
							}
							return style.Transparent
						}))
				})
			})
			aiBtn := iconButton("sparkles", "AI Agent（"+shortcutText("I")+"）", a.toggleAI).
				Style(style.Background(func() style.Color {
					if a.ai.open.Get() {
						return style.Palette.Accent.Alpha(0.14)
					}
					return style.Transparent
				}))
			aiBadgeMode := func() int {
				_ = a.aiActivityRev.Get()
				_, globalWaiting, _ := a.aiGlobalPendingCount()
				if globalWaiting > 0 {
					return 2
				}
				if a.hasRunningAI() {
					return 1
				}
				return 0
			}
			aiBtn.Children(func() {
				ui.Show(func() bool { return aiBadgeMode() == 2 }, func() {
					ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(design.ColorDanger), style.Position(style.Absolute), style.Top(2), style.Right(2)).PassThrough(true).AccessHidden(true)
				}, func() {
					ui.Show(func() bool { return aiBadgeMode() == 1 }, func() {
						loading.Pulse(loading.Options{FrameRate: 30, Size: 8, Color: style.Palette.Accent}).
							Style(style.Position(style.Absolute), style.Top(2), style.Right(2)).PassThrough(true).AccessHidden(true)
					})
				})
			})
		})
}

func (a *app) connectingTabPill(hostID string) {
	h, ok := a.connectingHost[hostID]
	if !ok {
		h, ok = a.hostByID(hostID)
	}
	name := h.Name
	if !ok || name == "" {
		name = h.Address
	}
	if name == "" {
		name = hostID
	}
	cancel := a.connecting[hostID]
	phaseFn := func() string {
		_ = a.connectingPhaseRev.Get()
		if phase := a.connectingPhase[hostID]; phase != "" {
			return phase
		}
		return locales.ViewConnecting()
	}
	ui.Row().Key("connectingTab:"+hostID).
		Style(
			style.Height(28), style.MinWidth(110), style.MaxWidth(240), style.NoShrink(true),
			style.Padding(0, 8, 0, 10), style.Gap(6), style.Align(style.Center),
			style.Radius(design.RadiusRow), style.Background(design.ColorCard),
			style.BorderWidth(1), style.BorderColor(style.Palette.Accent.Alpha(0.35)),
		).
		Tooltip(phaseFn).
		Children(func() {
			design.DistroCoatView(h.ID, h.Distro, h.Production, 14)
			ui.Text(name).Style(style.TextColor(style.Palette.Text), style.FontWeight(500), style.SingleLine(true), style.Ellipsis("…"), style.MinWidth(0), style.Shrink(1))
			loading.Arc(loading.Options{FrameRate: 30, Size: 11, Color: style.Palette.Accent}).Label("正在连接").Style(style.NoShrink(true))
			ui.Text(phaseFn).Style(style.TextColor(style.Palette.TextMuted), style.FontSize(design.TextSmall-0.5), style.SingleLine(true), style.Ellipsis("…"), style.MinWidth(0), style.Shrink(1))
			ui.ButtonBase().Key("cancelConnectTab:"+hostID).Label("取消连接 "+name).Tooltip("取消连接").
				Style(style.Width(16), style.Height(16), style.Align(style.Center), style.Justify(style.Center), style.Radius(4), style.NoShrink(true), design.Hover, style.Hover(style.Background(design.ColorHover))).
				OnClick(func() {
					if cancel != nil {
						a.cancelConnect(hostID)
					}
				}).
				Children(func() {
					ui.Icon(design.Icon("x")).Style(style.FontSize(12), style.TextColor(design.ColorTextFaint))
				})
		})
}

// tabLabel 是标签和窗格标题上显示的名称。
// 本地终端不显示存进去的 host.Name：侧栏按钮是「本地终端」，标题必须仍是「本机」，
// 英文里也要和 Local terminal 区分开。
func tabLabel(t *tab) string {
	if t.local || t.host.ID == "local" {
		return locales.ThisMachine()
	}
	return t.host.Name
}

// displayTabTitle 在同主机打开多个标签时自动附上序号，如 "prod (2)"。
func displayTabTitle(tabs []*tab, idx int) string {
	base := tabLabel(tabs[idx])
	ordinal := 0
	for _, tb := range tabs[:idx+1] {
		if tabLabel(tb) == base {
			ordinal++
		}
	}
	return numberedTabTitle(base, ordinal)
}

func numberedTabTitle(base string, ordinal int) string {
	if ordinal > 1 {
		return fmt.Sprintf("%s (%d)", base, ordinal)
	}
	return base
}

// tabMenu 是标签页右键菜单，提供复制标签页、移动顺序和关闭等快捷操作。
func (a *app) tabMenu(t *tab) func(m *ui.Menu) {
	return func(m *ui.Menu) {
		styleGlassMenu(m)
		m.Item(locales.ViewTabDuplicate()).OnClick(func() { a.duplicateTab(t) })
		if len(a.tabs) > 1 {
			idx := slices.Index(a.tabs, t)
			m.Item("左移标签页").Disabled(idx <= 0).OnClick(func() { a.moveTabItem(t, -1) })
			m.Item("右移标签页").Disabled(idx < 0 || idx >= len(a.tabs)-1).OnClick(func() { a.moveTabItem(t, 1) })
		}
		m.Separator()
		m.Item(locales.ViewCloseTab(tabLabel(t))).OnClick(func() { a.closeTab(t) })
		if len(a.tabs) > 1 {
			m.Item(locales.ViewTabCloseOther()).OnClick(func() { a.closeOtherTabs(t) })
			idx := slices.Index(a.tabs, t)
			if idx >= 0 && idx < len(a.tabs)-1 {
				m.Item(locales.ViewTabCloseRight()).OnClick(func() { a.closeTabsToRight(t) })
			}
			m.Separator()
			m.Item(locales.ViewTabCloseAll()).Danger().OnClick(func() { a.closeAllTabs() })
		}
	}
}

func (a *app) tabItem(t *tab) {
	selected := func() bool {
		return a.activeTabMemo.Get() == t
	}
	title := func() string {
		tabs := a.tabsSig.Get()
		_ = t.hostSig.Get()
		idx := slices.Index(tabs, t)
		if idx < 0 {
			return tabLabel(t)
		}
		return displayTabTitle(tabs, idx)
	}
	insertSide := ui.NewSignal(0) // -1: 左侧插入线，1: 右侧插入线，0: 无
	hovered := ui.NewSignal(false)

	// 外层容器承担选中高亮、右键菜单和拖拽；激活与关闭两个按钮并排，避免按钮嵌套（读屏和键盘不可达）。
	line := ui.Row().Key(fmt.Sprintf("tabLine:%d", t.id)).
		Style(
			style.Height(28), style.MinWidth(88), style.MaxWidth(200),
			style.NoShrink(true), style.Align(style.Center), style.Radius(design.RadiusRow),
			design.Hover,
			style.Background(func() style.Color {
				if !selected() && hovered.Get() {
					return design.ColorHover
				}
				return style.Transparent
			}),
		).
		PopoverMenu(a.tabMenu(t)).
		Drag(tabDrag{ID: t.id}).
		DragStartDistance(6).
		OnHover(hovered.Set).
		OnDragOver(func(dragged tabDrag, over bool) {
			if !over || dragged.ID == t.id {
				insertSide.Set(0)
				return
			}
			from := slices.IndexFunc(a.tabs, func(tb *tab) bool { return tb.id == dragged.ID })
			to := slices.Index(a.tabs, t)
			if from >= 0 && to >= 0 && from < to {
				insertSide.Set(1)
				return
			}
			insertSide.Set(-1)
		}).
		OnDrop(func(dropped tabDrag, _ ui.Point) {
			insertSide.Set(0)
			if dropped.ID != t.id {
				a.moveTab(dropped.ID, t.id)
			}
		})

	ui.Watch(selected, func(isSel, _ bool) {
		if isSel {
			line.ScrollIntoView(ui.ScrollIntoViewOptions{NearestContainer: true})
		}
	})

	line.Children(func() {
		ui.Show(func() bool { return insertSide.Get() < 0 }, func() {
			ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Top(4), style.Bottom(4), style.Width(2), style.Radius(1), style.Background(style.Palette.Accent)).PassThrough(true).AccessHidden(true)
		})
		ui.Show(func() bool { return insertSide.Get() > 0 }, func() {
			ui.Box().Style(style.Position(style.Absolute), style.Right(0), style.Top(4), style.Bottom(4), style.Width(2), style.Radius(1), style.Background(style.Palette.Accent)).PassThrough(true).AccessHidden(true)
		})
		ui.Show(selected, func() {
			selectionPill("tabs", design.ColorSelected, true)
		})
		showClose := func() bool {
			return hovered.Get() || selected()
		}
		rightPad := func() float32 {
			if showClose() {
				return 4
			}
			return 10
		}
		// 只告诉辅助技术“已选中”。不用 Selected()：它会给按钮画一层强调色背景，
		// 平时被高亮盖住，高亮滑走的那一瞬间会露出一闪的靛蓝色。
		ui.ButtonBase().Key(fmt.Sprintf("tab:%d", t.id)).Label(title).Tooltip(title).AccessSelected(selected).
			Style(
				style.Height(28), style.Grow(1), style.MinWidth(0),
				style.PaddingTop(0), style.PaddingBottom(0), style.PaddingLeft(10), style.PaddingRight(rightPad),
				style.Gap(8), style.Justify(style.Start), style.Align(style.Center),
			).
			OnClick(func() {
				a.activateTab(t)
			}).
			Children(func() {
				ui.DynamicOn(func() struct {
					id, distro string
					prod       bool
				} {
					h := t.hostSig.Get()
					return struct {
						id, distro string
						prod       bool
					}{id: h.ID, distro: h.Distro, prod: h.Production}
				}, func(hd struct {
					id, distro string
					prod       bool
				}) {
					design.DistroCoatView(hd.id, hd.distro, hd.prod, 14)
				})
				ui.Text(title).Style(
					style.TextColor(func() style.Color {
						if selected() {
							return style.Palette.Text
						}
						return style.Palette.TextMuted
					}),
					style.FontWeight(500), style.SingleLine(true), style.Ellipsis("…"), style.MinWidth(0), style.Shrink(1),
				)
				tabAIMode := func() int {
					_ = a.aiActivityRev.Get()
					tabRun, tabWait := a.aiTabActivity(t.id)
					if tabWait {
						return 2
					}
					if tabRun {
						return 1
					}
					return 0
				}
				ui.Show(func() bool { return tabAIMode() == 2 }, func() {
					ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(design.ColorDanger), style.NoShrink(true))
				}, func() {
					ui.Show(func() bool { return tabAIMode() == 1 }, func() {
						ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(style.Palette.Accent), style.NoShrink(true))
					})
				})
			})
		ui.Show(showClose, func() {
			ui.ButtonBase().Key(fmt.Sprintf("tabClose:%d", t.id)).
				Label(func() string { return locales.ViewCloseTab(title()) }).
				Tooltip(func() string { return locales.ViewCloseTab(title()) }).
				Style(
					style.Width(16), style.Height(16),
					style.Margin(0, 6, 0, 0), style.Align(style.Center), style.Justify(style.Center),
					style.Radius(4), style.NoShrink(true), design.Hover,
					style.Hover(style.Background(design.ColorHover)),
				).
				OnClick(func() { a.closeTab(t) }).
				Children(func() {
					ui.Icon(design.Icon("x")).Style(style.FontSize(12), style.TextColor(design.ColorTextFaint))
				})
		})
	})
}

func (a *app) drawerSizes(windowW float32, hasFiles, hasAI bool) (filesW, filesMaxW, aiW, aiMaxW float32, conflict string) {
	desiredFilesW := a.filesWidth.Get()
	if desiredFilesW <= 0 {
		desiredFilesW = 560
	}
	desiredAIW := a.aiWidth.Get()
	if desiredAIW <= 0 {
		desiredAIW = 460
	}
	var sideW float32
	if a.sidebarOpen.Get() {
		sideW = a.effectiveSidebarWidth()
	}
	const minPaneW float32 = 260
	const gapOverhead float32 = 24
	totalBudget := max(float32(320), windowW-sideW-minPaneW-gapOverhead)

	if hasFiles && hasAI {
		const minFiles float32 = 300
		const minAI float32 = 320
		if totalBudget < minFiles+minAI {
			if a.lastDrawer.Get() == "ai" {
				conflict = "files"
				hasFiles = false
			} else {
				conflict = "ai"
				hasAI = false
			}
		} else {
			wantFiles := max(minFiles, desiredFilesW)
			wantAI := max(minAI, desiredAIW)
			if wantFiles+wantAI <= totalBudget {
				filesW, aiW = wantFiles, wantAI
			} else {
				extra := totalBudget - (minFiles + minAI)
				wantExtra := (wantFiles - minFiles) + (wantAI - minAI)
				if wantExtra <= 0 {
					filesW, aiW = minFiles+extra/2, minAI+extra/2
				} else {
					filesW = minFiles + extra*((wantFiles-minFiles)/wantExtra)
					aiW = minAI + extra*((wantAI-minAI)/wantExtra)
				}
			}
			filesMaxW = max(minFiles, totalBudget-aiW)
			aiMaxW = max(minAI, totalBudget-filesW)
			return filesW, filesMaxW, aiW, aiMaxW, conflict
		}
	}
	if hasFiles {
		filesMaxW = max(float32(320), totalBudget)
		filesW = min(max(desiredFilesW, 320), filesMaxW)
	}
	if hasAI {
		aiMaxW = max(float32(340), totalBudget)
		aiW = min(max(desiredAIW, 340), aiMaxW)
	}
	return filesW, filesMaxW, aiW, aiMaxW, conflict
}

func (a *app) effectiveSidebarWidth() float32 {
	w := a.sidebarWidth.Get()
	if w <= 0 {
		return 240
	}
	return min(max(w, 200), 360)
}

func (a *app) workspace() {
	c := ui.Current()
	hasFiles := func() bool {
		t := a.activeTabMemo.Get()
		return t != nil && a.filesOpen.Get()
	}
	hasAI := func() bool {
		return a.ai.open.Get()
	}
	budget := func() (filesW, filesMaxW, aiW, aiMaxW float32) {
		filesW, filesMaxW, aiW, aiMaxW, _ = a.drawerSizes(c.Size().Get().Width, hasFiles(), hasAI())
		return filesW, filesMaxW, aiW, aiMaxW
	}
	filesWFn := func() float32 {
		fW, _, _, _ := budget()
		return fW
	}
	filesMaxWFn := func() float32 {
		_, fMax, _, _ := budget()
		return fMax
	}
	aiWFn := func() float32 {
		_, _, aW, _ := budget()
		return aW
	}
	aiMaxWFn := func() float32 {
		_, _, _, aMax := budget()
		return aMax
	}

	// 窗口变窄到两个抽屉放不下时，收起较早打开的那个；通过 Watch 在追踪外写信号。
	ui.Watch(func() string {
		_, _, _, _, conflict := a.drawerSizes(c.Size().Get().Width, hasFiles(), hasAI())
		return conflict
	}, func(conflict, _ string) {
		switch conflict {
		case "files":
			a.setFilesOpen(a.current(), false)
		case "ai":
			a.ai.open.Set(false)
		}
	})

	bannerRow := func() {
		ui.Show(func() bool {
			return !a.sidebarOpen.Get() && (a.hostsError.Get() != "" || a.notice.Get() != "")
		}, func() {
			ui.Column().Style(style.Padding(design.Gap/2, design.Gap/2, 0, design.Gap/2)).Children(func() {
				noticeBanner("hostsError", "dismissHostsError", "关闭系统错误", a.hostsError, func() { a.hostsError.Set("") })
				noticeBanner("notice", "dismissNotice", "关闭通知", a.notice, func() { a.notice.Set("") })
			})
		})
	}

	// 每张卡片自带一半的间距（Margin），这里再补一半，卡片之间和到窗口边缘都是一样的空隙。
	ui.Row().Style(
		style.Grow(1), style.MinHeight(0), style.Align(style.Stretch),
		style.PaddingTop(0), style.PaddingRight(design.Gap/2), style.PaddingBottom(design.Gap/2),
		style.PaddingLeft(func() float32 {
			if !a.sidebarOpen.Get() {
				return design.Gap / 2
			}
			return 0
		}),
	).Children(func() {
		activeTabID := func() int {
			t := a.activeTabMemo.Get()
			if t == nil {
				return 0
			}
			return t.id
		}
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.MinHeight(0)).Children(func() {
			bannerRow()
			ui.Show(func() bool { return a.activeTabMemo.Get() == nil }, a.emptyState)
			ui.For(a.tabsSig, func(t *tab) int { return t.id }, func(t *tab) {
				t.initSignals()
				isActive := func() bool { return a.activeTabMemo.Get() == t }
				tabCol := ui.Column().Key(t.id).
					Style(style.Grow(1), style.MinWidth(0), style.MinHeight(0)).
					Hidden(func() bool { return !isActive() })
				tabCol.Children(func() {
					a.paneView(t)
				})
				ui.Watch(isActive, func(active, prev bool) {
					if active && !prev && !a.hasModalOpenPeek() && t.focus != nil {
						t.focus.termEl.Focus()
					}
				})
			})
			ui.Show(func() bool { return a.activeTabMemo.Get() != nil && a.aiInline.open.Get() }, a.aiInlineOverlay)
			ui.DynamicOn(activeTabID, func(tabID int) {
				t := a.activeTabMemo.Peek()
				if tabID == 0 || t == nil {
					return
				}
				ui.Show(func() bool {
					return !hasFiles() && t.floatingQueue.Get() && len(t.transfersSig.Get()) > 0
				}, func() {
					a.floatingTransferQueue(t, aiWFn, hasAI)
				})
			})
		})
		ui.DynamicOn(activeTabID, func(tabID int) {
			t := a.activeTabMemo.Peek()
			if tabID == 0 || t == nil {
				return
			}
			ui.Show(hasFiles, func() {
				a.filesDrawer(t, filesWFn, filesMaxWFn)
			})
		})
		ui.Show(hasAI, func() {
			a.aiDrawer(aiWFn, aiMaxWFn)
		})
	})
}

// emptyState 只随工作区可用空间布局。窗口较矮或同时连接多台主机时，允许滚动到最后一行。
func (a *app) emptyState() {
	scroll := ui.ScrollView().Key("homeScroll").Style(style.Grow(1), style.MinHeight(0),
		style.Margin(design.Gap/2), design.CardStyle, style.BorderWidth(0), ui.GradientFill(design.HomeWash))
	size := scroll.Size()
	compact := func() bool { return size.Get().Width < 320 }
	scroll.Children(func() {
		ui.Column().Style(
			// 视口不绘制内边框，内容可直接使用完整高度，短页面不产生额外滚动距离。
			style.MinHeight(func() float32 { return size.Get().Height }),
			style.Padding(16), style.Align(style.Center), style.Justify(style.Center),
		).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.MaxWidth(396), style.Gap(20)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(14)).Children(func() {
					design.BrandView(52).Hidden(compact)
					ui.Column().Style(style.Gap(4), style.MinWidth(0)).Children(func() {
						ui.Text(locales.ViewConnectHost()).Style(style.FontSize(design.TextDisplay), style.FontWeight(600), style.LetterSpacing(-0.4))
						ui.Text("SSH  ·  Telnet  ·  "+locales.ProtoSerial()).Style(design.TextMutedStyle, design.TextSmallStyle)
					})
				})
				a.homeConnecting()
				ui.Column().Style(style.Gap(6)).Children(func() {
					homeAction("addFirst", "plus", locales.AddHost(), "N", compact, a.openAdd)
					homeAction("homeTerminal", "terminal", locales.LocalTerminal(), "T", compact, a.openLocalTerminal)
					homeAction("homePalette", "search", locales.ViewSearchHostsAndActions(), "K", compact, a.openPalette)
				})
				a.homeRecents()
			})
		})
	})
}

func homeAction(key, icon, label, shortcut string, compact func() bool, run func()) {
	iconColor, shortcutColor, chipColor := style.Palette.Text, style.Palette.TextMuted, design.ColorChip
	btn := ui.ButtonBase().Key(key).Label(label).Tooltip(label+"（"+shortcutText(shortcut)+"）").
		Style(style.Height(44), style.Padding(0, 14), style.Gap(12), style.Align(style.Center), style.Radius(design.RadiusCard)).
		OnClick(run)
	if key == "addFirst" {
		btn.Style(design.PrimaryFace, style.Radius(design.RadiusCard), style.Shadow(style.BoxShadow{Y: 3, Blur: 8, Spread: -2, Color: design.ColorCardShadow}))
		iconColor, shortcutColor, chipColor = design.ColorActionText, design.ColorActionText, design.ColorActionText.Alpha(0.12)
	} else {
		btn.Style(style.Background(style.Palette.Surface), design.Hover, style.Hover(style.Background(style.Palette.SurfaceHover)), style.Pressed(style.Background(style.Palette.SurfacePressed)))
	}
	btn.Children(func() {
		ui.Icon(design.Icon(icon)).Style(style.FontSize(17), style.TextColor(iconColor), style.NoShrink(true))
		ui.Text(label).Style(style.Grow(1), style.MinWidth(0), style.FontWeight(500), style.SingleLine(true), style.Ellipsis("…"))
		chip(shortcutText(shortcut), shortcutColor, chipColor).Hidden(compact)
	})
}

func (a *app) homeConnecting() {
	ui.Show(func() bool { return len(a.connectingKeys.Get()) > 0 }, func() {
		ui.Column().Style(style.Gap(8)).Children(func() {
			ui.For(a.connectingKeys, func(hostID string) string { return hostID }, func(hostID string) {
				cancel := a.connecting[hostID]
				h, ok := a.connectingHost[hostID]
				if !ok {
					h, ok = a.hostByID(hostID)
				}
				if !ok {
					return
				}
				name := h.Name
				if name == "" {
					name = h.Address
				}
				ui.Row().Style(style.Padding(8, 12), style.Gap(10), style.Align(style.Center), style.Radius(design.RadiusRow), style.Background(design.ColorCard), style.BorderWidth(1), style.BorderColor(design.ColorCardBorder)).Children(func() {
					design.DistroCoatView(h.ID, h.Distro, h.Production, 18)
					ui.Text(name).Tooltip(name).Style(style.FontWeight(500), style.Grow(1), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…"))
					loading.Arc(loading.Options{FrameRate: 30, Size: 12, Color: style.Palette.Accent}).Label("正在连接").Style(style.NoShrink(true))
					ui.Text(func() string {
						_ = a.connectingPhaseRev.Get()
						if phase := a.connectingPhase[hostID]; phase != "" {
							return phase
						}
						return locales.ViewConnecting()
					}).Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…"))
					design.Button("取消连接").Key("cancelConnect:"+hostID).Style(style.Height(24), style.Padding(0, 8), style.NoShrink(true)).OnClick(cancel)
				})
			})
		})
	})
}

func (a *app) homeRecents() {
	recents := func() []hosts.Host {
		_ = a.hostsSig.Get()
		local := a.localSig.Get()
		var out []hosts.Host
		for _, id := range local.RecentHosts {
			if h, ok := a.hostByID(id); ok {
				out = append(out, h)
				if len(out) >= 5 {
					break
				}
			}
		}
		return out
	}
	ui.Show(func() bool { return len(recents()) > 0 }, func() {
		ui.Column().Style(style.Gap(8)).Children(func() {
			ui.Text(locales.EmptyRecentHosts()).Style(design.TextSmallStyle, style.FontWeight(600), design.TextMutedStyle)
			ui.Column().Style(design.CardStyle, style.Padding(6)).Children(func() {
				ui.For(recents, func(h hosts.Host) string { return h.ID }, func(host hosts.Host) {
					ui.ButtonBase().Key("recent:"+host.ID).Label("连接 "+host.Name).Tooltip(host.Name+"\n"+host.Target()).
						Style(style.Height(50), style.Padding(0, 10), style.Gap(10), style.Align(style.Center),
							style.Radius(design.RadiusRow), design.Hover, style.Hover(style.Background(design.ColorHover)),
							style.FocusVisible(style.Background(design.ColorAccentSoft))).
						OnClick(func() { a.open(host) }).Children(func() {
						design.DistroCoatView(host.ID, host.Distro, host.Production, 26)
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
							ui.Text(host.Name).Style(style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"))
							ui.Text(host.Target()).Style(design.TextSmallStyle, design.TextMutedStyle, style.SingleLine(true), style.Ellipsis("…"))
						})
						ui.Icon(design.Icon("chevron-right")).Style(style.FontSize(14), design.TextFaintStyle, style.NoShrink(true))
					})
				})
			})
		})
	})
}

type panePctRect struct {
	x, y, w, h float32
}

type splitPctRect struct {
	x, y, w, h float32
	parentSpan float32
}

func clampSplitPct(v float32) float32 {
	if v <= 0 {
		return 50
	}
	return min(max(v, 10), 90)
}

func findLeafPctRect(root *pane, id int) panePctRect {
	var walk func(n *pane, r panePctRect) (panePctRect, bool)
	walk = func(n *pane, r panePctRect) (panePctRect, bool) {
		if n == nil {
			return panePctRect{}, false
		}
		if n.term != nil {
			if n.id == id {
				return r, true
			}
			return panePctRect{}, false
		}
		pct := float32(50)
		if n.percent != nil {
			pct = clampSplitPct(n.percent.Get())
		}
		var r1, r2 panePctRect
		if n.vertical {
			h1 := r.h * pct / 100
			r1 = panePctRect{r.x, r.y, r.w, h1}
			r2 = panePctRect{r.x, r.y + h1, r.w, r.h - h1}
		} else {
			w1 := r.w * pct / 100
			r1 = panePctRect{r.x, r.y, w1, r.h}
			r2 = panePctRect{r.x + w1, r.y, r.w - w1, r.h}
		}
		if got, ok := walk(n.first, r1); ok {
			return got, true
		}
		return walk(n.second, r2)
	}
	if got, ok := walk(root, panePctRect{0, 0, 100, 100}); ok {
		return got
	}
	return panePctRect{0, 0, 100, 100}
}

func findSplitPctRect(root *pane, id int) splitPctRect {
	var walk func(n *pane, r panePctRect) (splitPctRect, bool)
	walk = func(n *pane, r panePctRect) (splitPctRect, bool) {
		if n == nil || n.term != nil {
			return splitPctRect{}, false
		}
		pct := float32(50)
		if n.percent != nil {
			pct = clampSplitPct(n.percent.Get())
		}
		if n.id == id {
			if n.vertical {
				y := r.y + r.h*pct/100
				return splitPctRect{x: r.x, y: y, w: r.w, h: 0, parentSpan: r.h}, true
			}
			x := r.x + r.w*pct/100
			return splitPctRect{x: x, y: r.y, w: 0, h: r.h, parentSpan: r.w}, true
		}
		var r1, r2 panePctRect
		if n.vertical {
			h1 := r.h * pct / 100
			r1 = panePctRect{r.x, r.y, r.w, h1}
			r2 = panePctRect{r.x, r.y + h1, r.w, r.h - h1}
		} else {
			w1 := r.w * pct / 100
			r1 = panePctRect{r.x, r.y, w1, r.h}
			r2 = panePctRect{r.x + w1, r.y, r.w - w1, r.h}
		}
		if got, ok := walk(n.first, r1); ok {
			return got, true
		}
		return walk(n.second, r2)
	}
	got, _ := walk(root, panePctRect{0, 0, 100, 100})
	return got
}

func (a *app) paneView(t *tab) {
	t.initSignals()
	paneArea := ui.Box().Key(fmt.Sprintf("paneArea:%d", t.id)).
		Style(style.Grow(1), style.MinWidth(0), style.MinHeight(0))

	paneArea.Children(func() {
		// 扁平挂载所有叶子窗格：拆分或关闭窗格时兄弟叶子保持同一 Key 与节点不变，
		// 避免重挂 terminal.View 导致 GPU 缓存失效与后台读取竞态。
		ui.For(func() []*pane { return t.rootSig.Get().leafList() }, func(p *pane) int { return p.id }, func(p *pane) {
			p.initSignals()
			rectMemo := ui.NewMemo(func() panePctRect {
				return findLeafPctRect(t.rootSig.Get(), p.id)
			})
			// 焦点切换时，薄纱淡入淡出，而不是瞬间出现；新窗格通过 design.PaneArrival 做纯姿态弹出。
			veil := ui.AnimateTo(func() float32 {
				root := t.rootSig.Get()
				if t.focusSig.Get() != p && root.leaves() > 1 {
					return 1
				}
				return 0
			}, design.Fade)

			slot := ui.Column().Key(fmt.Sprintf("paneSlot:%d", p.id)).Style(
				style.Position(style.Absolute),
				style.Left(func() style.Length { return style.Percent(rectMemo.Get().x) }),
				style.Top(func() style.Length { return style.Percent(rectMemo.Get().y) }),
				style.Width(func() style.Length { return style.Percent(rectMemo.Get().w) }),
				style.Height(func() style.Length { return style.Percent(rectMemo.Get().h) }),
				style.Padding(design.Gap/2),
			)
			slot.Children(func() {
				// 边框宽度一步到位，不做成动画：宽度变化会让终端改一次尺寸，动画则会连发几十次。
				card := ui.Column().Key(p.id).Style(
					style.Grow(1), style.MinWidth(0), style.MinHeight(0),
					style.Overflow(style.Clip),
					design.Raised(design.RadiusCard),
					design.PaneArrival,
					style.BorderWidth(func() float32 {
						if a.broadcast.Has(p.id) {
							return 2
						}
						return 1
					}),
					style.BorderColor(func() style.Color {
						member := a.broadcast.Has(p.id)
						prod := t.hostSig.Get().Production
						switch {
						case member && prod:
							return design.ColorDanger
						case member:
							return style.Palette.Accent
						case prod:
							return design.ColorDanger.Alpha(0.45)
						default:
							return design.ColorCardBorder
						}
					}),
				)
				card.Children(func() {
					a.paneHeader(t, p, card)
					ui.Show(func() bool {
						return p.endedSig.Get() && !t.reconnectingSig.Get()
					}, func() {
						ui.Row().Key(fmt.Sprintf("endedBanner:%d", p.id)).Style(style.Height(32), style.NoShrink(true), style.Padding(0, 12), style.Gap(8), style.Align(style.Center), style.Background(design.ColorDangerSoft), style.BorderColor(design.ColorHairline), style.BorderWidth(0, 0, 1, 0)).Children(func() {
							ui.Icon(design.Icon("cloud-off")).Style(style.FontSize(14), style.TextColor(design.ColorDanger))
							ui.Text(locales.PaneDisconnected()).Style(style.FontSize(design.TextSmall), style.FontWeight(500), style.TextColor(style.Palette.Text), style.Grow(1))
							design.Button(locales.Reconnect()).Key(fmt.Sprintf("bannerReconnect:%d", p.id)).Style(style.Height(24), style.Padding(0, 8)).OnClick(func() { a.reconnect(t) })
							design.Button(func() string {
								if t.rootSig.Get().leaves() > 1 {
									return "关闭窗格"
								}
								return locales.PaneCloseTab()
							}).Key(fmt.Sprintf("bannerClose:%d", p.id)).Style(style.Height(24), style.Padding(0, 8)).OnClick(func() { a.closePane(t, p) })
						})
					})
					ui.Show(p.searchOpen, func() {
						a.searchBar(t, p)
					})
					ui.Show(func() bool { return p.zmodemSig.Get() != nil }, func() {
						a.zmodemBar(p)
					})
					// 固定的 Key 加上 termSig：查找栏显示/拆分移动均不重建终端控件，仅断线重连更换实例时平滑切换。
					ui.DynamicOn(p.termSig.Get, func(term *terminal.Terminal) {
						if term == nil {
							return
						}
						termEl := terminal.View(term).Ref(&p.termEl).
							Key(fmt.Sprintf("terminal:%d", p.id)).
							Style(style.Grow(1), style.MinHeight(0))
						if t.focusSig.Peek() == p && a.activeTabMemo.Peek() == t {
							termEl.AutoFocus()
						}
						ui.Watch(termEl.FocusWithin, func(hasFocus, _ bool) {
							if hasFocus && t.focusSig.Peek() != p {
								t.setFocus(p)
								a.syncBroadcastSource()
							}
						})
						if !t.local && t.client != nil {
							termEl.OnFileDragOver(func(over bool) {
								p.fileDrag.Set(over && !p.endedSig.Peek())
							})
						}
					})

					// 拖文件到远程终端上方时铺一层只读视觉提示，PassThrough 让松手继续落在终端上由 Options.OnDrop 上传。
					ui.Show(p.fileDrag, func() {
						ui.Box().Key(fmt.Sprintf("dropLayer:%d", p.id)).
							Style(
								style.Position(style.Absolute), style.Insets(0),
								style.Radius(design.RadiusCard),
								style.Background(style.Palette.Accent.Alpha(0.10)),
								style.BorderWidth(1.5), style.BorderColor(style.Palette.Accent.Alpha(0.6)),
								style.Justify(style.Center), style.Align(style.Center),
							).
							PassThrough(true).
							Label(locales.ViewDropUpload()).
							Children(func() {
								ui.Column().Style(
									style.Gap(4), style.Align(style.Center), style.Padding(12, 18),
									style.Radius(design.RadiusRow), style.BorderWidth(1), style.BorderColor(design.ColorCardBorder),
									style.Shadow(style.BoxShadow{X: 0, Y: 8, Blur: 24, Spread: -8, Color: design.ColorCardShadow}),
								).Material(glass.Glass{}).Children(func() {
									ui.Text(locales.ViewReleaseToUpload()).Style(style.FontWeight(600))
									ui.Text(func() string {
										user, dir := panePromptDisplay(t, p)
										if resolved := a.previewRemoteDir(t, user, dir); resolved != "" {
											return locales.ViewUploadTo(shortPath(resolved))
										}
										return locales.ViewUploadTo(locales.ViewTerminalDirectory())
									}).Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.MaxWidth(360)).TruncateStart()
								})
							})
					})

					// 未激活的窗格蒙一层薄纱，一眼看出键盘输入会去哪里。
					ui.Box().Style(
						style.Position(style.Absolute), style.Insets(0),
						style.Radius(design.RadiusCard),
						style.Background(design.ColorVeil),
						ui.LiveOpacity(veil),
					).PassThrough(true).AccessHidden(true)
				})
			})
		})

		// 独立挂载拆分线手柄：按名称区分于双栏文件拆分的 "Divider"，支持拖拽、双击复位与方向键微调。
		ui.For(func() []*pane { return t.rootSig.Get().splitList() }, func(s *pane) int { return s.id }, func(s *pane) {
			s.initSignals()
			sRect := ui.NewMemo(func() splitPctRect {
				return findSplitPctRect(t.rootSig.Get(), s.id)
			})
			held := ui.NewSignal(false)
			focused := ui.NewSignal(false)
			var dragStartPtr, dragStartPct float32

			gripKey := fmt.Sprintf("paneSplit:%d", s.id)
			var grip ui.Element
			if s.vertical {
				grip = ui.Column().Key(gripKey)
				grip.Style(
					style.Position(style.Absolute),
					style.Left(func() style.Length { return style.Percent(sRect.Get().x) }),
					style.Top(func() style.Length { return style.Percent(sRect.Get().y) }),
					style.Width(func() style.Length { return style.Percent(sRect.Get().w) }),
					style.Height(6),
					style.Margin(-3, 0, 0, 0),
					style.Justify(style.Center),
					style.Align(style.Stretch),
					style.Cursor(style.CursorResizeNS),
				)
			} else {
				grip = ui.Row().Key(gripKey)
				grip.Style(
					style.Position(style.Absolute),
					style.Left(func() style.Length { return style.Percent(sRect.Get().x) }),
					style.Top(func() style.Length { return style.Percent(sRect.Get().y) }),
					style.Width(6),
					style.Height(func() style.Length { return style.Percent(sRect.Get().h) }),
					style.Margin(0, 0, 0, -3),
					style.Justify(style.Center),
					style.Align(style.Stretch),
					style.Cursor(style.CursorResizeEW),
				)
			}
			grip.Group().
				Role(ui.RoleSplitter).
				Label("调整窗格比例").
				Focusable().
				OnFocus(func(in bool) { focused.Set(in) }).
				OnPointer(func(ev ui.PointerEvent) {
					switch ev.Kind {
					case ui.PointerPress:
						if ev.Button != 0 {
							return
						}
						if ev.Clicks >= 2 {
							s.percent.Set(50)
							a.saveSessionLayout()
							return
						}
						held.Set(true)
						if s.vertical {
							dragStartPtr = ev.Window.Y
						} else {
							dragStartPtr = ev.Window.X
						}
						dragStartPct = clampSplitPct(s.percent.Peek())
					case ui.PointerMove:
						if !held.Peek() {
							return
						}
						area := paneArea.LayoutBounds()
						sr := sRect.Peek()
						spanPct := sr.parentSpan
						if spanPct <= 0 {
							spanPct = 100
						}
						var totalPx, delta float32
						if s.vertical {
							totalPx = area.H * spanPct / 100
							delta = ev.Window.Y - dragStartPtr
						} else {
							totalPx = area.W * spanPct / 100
							delta = ev.Window.X - dragStartPtr
						}
						if totalPx <= 0 {
							return
						}
						s.percent.Set(clampSplitPct(dragStartPct + delta/totalPx*100))
					case ui.PointerRelease, ui.PointerCancel:
						if held.Peek() {
							held.Set(false)
							a.saveSessionLayout()
						}
					}
				})
			stepSplit := func(d float32) {
				s.percent.Set(clampSplitPct(clampSplitPct(s.percent.Peek()) + d))
				a.saveSessionLayout()
			}
			if s.vertical {
				grip.OnShortcut(0, ui.KeyUp, func() { stepSplit(-2) }).
					OnShortcut(0, ui.KeyDown, func() { stepSplit(2) })
			} else {
				grip.OnShortcut(0, ui.KeyLeft, func() { stepSplit(-2) }).
					OnShortcut(0, ui.KeyRight, func() { stepSplit(2) })
			}
			grip.OnShortcut(0, ui.KeyEnter, func() {
				s.percent.Set(50)
				a.saveSessionLayout()
			}).OnShortcut(0, ui.KeySpace, func() {
				s.percent.Set(50)
				a.saveSessionLayout()
			})
			grip.Children(func() {
				line := ui.Box().Style(
					style.Background(style.Palette.Accent),
					style.Opacity(func() float32 {
						if held.Get() || focused.Get() {
							return 1
						}
						return 0
					}),
					style.GroupHover(style.Opacity(1)),
				)
				if s.vertical {
					line.Style(style.Height(1), style.Margin(0, 8))
				} else {
					line.Style(style.Width(1), style.Margin(8, 0))
				}
			})
		})
	})
}

// paneHeader 是卡片顶部的一行：哪台主机、在哪个目录、连接是否健康。
func (a *app) paneHeader(t *tab, p *pane, card ui.Element) {
	c := ui.Current()
	cardSize := card.Size()
	compact := func() bool {
		w := cardSize.Get().Width
		return w > 0 && w < 540
	}
	tiny := func() bool {
		w := cardSize.Get().Width
		return w > 0 && w < 380
	}
	multiPane := func() bool {
		return t.rootSig.Get().leaves() > 1
	}

	showSize := ui.NewSignal(false)
	sizeText := ui.NewSignal("")
	var cancelSize func()
	ui.OnCleanup(func() {
		if cancelSize != nil {
			cancelSize()
			cancelSize = nil
		}
	})
	ui.Watch(cardSize.Get, func(sz, prev ui.Size) {
		if prev.Width <= 0 && prev.Height <= 0 {
			return
		}
		cols, rows := p.term.Size()
		if cols <= 0 || rows <= 0 {
			return
		}
		sizeText.Set(fmt.Sprintf("%d × %d", cols, rows))
		showSize.Set(true)
		if cancelSize != nil {
			cancelSize()
		}
		cancelSize = c.After(1500*time.Millisecond, func() {
			cancelSize = nil
			showSize.Set(false)
		})
	})

	ui.Row().Style(
		design.PanelHeader, style.Height(32), style.NoShrink(true), style.PaddingX(12),
		style.Gap(func() float32 {
			if compact() {
				return 6
			}
			return 8
		}),
		style.Align(style.Center), style.BorderColor(design.ColorHairline),
		style.FontSize(design.TextSmall), style.BorderWidth(0, 0, 1, 0),
	).Children(func() {
		type headerIdentity struct {
			id, distro, label string
			prod, multi       bool
		}
		ui.DynamicOn(func() headerIdentity {
			h := t.hostSig.Get()
			return headerIdentity{
				id:     h.ID,
				distro: h.Distro,
				label:  tabLabel(t),
				prod:   h.Production,
				multi:  multiPane(),
			}
		}, func(id headerIdentity) {
			design.DistroCoatView(id.id, id.distro, id.prod, 14)
			if id.multi {
				// 单窗格时主机名已在上方标签页清晰显示，此处仅展示主机专属斑纹，避免信息冗余
				ui.Text(id.label).Style(style.FontWeight(600), style.FontSize(design.TextBody), style.SingleLine(true), style.Ellipsis("…"), style.MinWidth(0), style.Shrink(1))
			}
		})

		ui.Show(func() bool { return multiPane() || a.broadcastOn.Get() }, func() {
			chip(func() string {
				return fmt.Sprintf("#%d", paneOrdinal(t.rootSig.Get(), p))
			}, style.Palette.TextMuted, design.ColorChip)
		})

		type userBadge struct {
			user string
			hide bool
		}
		ui.DynamicOn(func() userBadge {
			user, _ := panePromptDisplay(t, p)
			if user == "" {
				return userBadge{}
			}
			if user != "root" && multiPane() && compact() {
				return userBadge{}
			}
			return userBadge{user: user}
		}, func(ub userBadge) {
			if ub.user == "" {
				return
			}
			if ub.user == "root" {
				ui.Row().Key(fmt.Sprintf("paneUser:%d", p.id)).Style(style.Height(20), style.Padding(0, 7), style.Gap(4), style.Radius(design.RadiusChip), style.Align(style.Center), style.NoShrink(true), style.Background(design.ColorDangerSoft)).Children(func() {
					ui.Box().Style(style.Width(5), style.Height(5), style.Radius(3), style.Background(design.ColorDanger))
					ui.Text(ub.user).Style(style.TextColor(design.ColorDanger), style.FontWeight(700), style.FontSize(design.TextSmall-0.5), style.NoWrap(true))
				})
				return
			}
			chip(ub.user, style.Palette.TextMuted, design.ColorChip)
		})

		// 路径放在一个会裁剪的容器里：容器宽度只取剩余空间，文字超出时用省略号截断。
		ui.Row().Style(style.Basis(0), style.Grow(1), style.MinWidth(0), style.Overflow(style.Clip)).Children(func() {
			ui.Show(func() bool {
				_, dir := panePromptDisplay(t, p)
				return dir != ""
			}, func() {
				ui.Text(func() string {
					_, dir := panePromptDisplay(t, p)
					return shortPath(dir)
				}).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.MinWidth(0), style.Shrink(1)).TruncateStart()
			})
		})

		type statusKey struct {
			mode    int
			attempt int
			prod    bool
			compact bool
			tiny    bool
			pqKex   string
		}
		ui.DynamicOn(func() statusKey {
			switch {
			case t.reconnectingSig.Get():
				return statusKey{mode: 1, attempt: t.reconnectAttemptSig.Get()}
			case p.endedSig.Get():
				return statusKey{mode: 2}
			case t.local:
				return statusKey{mode: 3, tiny: tiny()}
			case t.stalledSig.Get():
				return statusKey{mode: 4}
			default:
				pqKex := ""
				if t.client != nil && t.client.IsPostQuantumKEX() {
					pqKex = t.client.Algorithms().KeyExchange
				}
				return statusKey{mode: 5, prod: t.hostSig.Get().Production, compact: compact(), pqKex: pqKex}
			}
		}, func(sk statusKey) {
			switch sk.mode {
			case 1:
				chip(locales.ViewReconnecting(sk.attempt), style.Palette.Warning, style.Palette.Warning.Alpha(0.14))
				ui.ButtonBase().Key(fmt.Sprintf("cancelReconnect:%d", p.id)).Label(locales.Cancel()).Style(style.NoShrink(true)).Children(func() {
					ui.Text(locales.Cancel()).Style(style.TextColor(style.Palette.Accent), style.FontWeight(600), style.NoWrap(true))
				}).OnClick(func() { a.cancelReconnect(t) })
			case 2:
				ui.Text(locales.ViewSessionEnded()).Key(fmt.Sprintf("status:%d", p.id)).Style(style.TextColor(style.Palette.TextMuted), style.NoWrap(true), style.NoShrink(true))
				ui.ButtonBase().Key(fmt.Sprintf("reconnect:%d", p.id)).Label(locales.Reconnect()).Style(style.NoShrink(true)).Children(func() {
					ui.Text(locales.Reconnect()).Style(style.TextColor(style.Palette.Accent), style.FontWeight(600), style.NoWrap(true))
				}).OnClick(func() { a.reconnect(t) })
			case 3:
				ui.Row().Key(fmt.Sprintf("status:%d", p.id)).Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Label(locales.ViewLocal()).Children(func() {
					ui.Box().Style(
						style.Width(6), style.Height(6),
						style.Radius(3), style.Background(design.ColorLive),
						ui.Animate(&ui.Transition{Pose: true, Animation: design.Pop}),
						style.Enter(style.Scale(0.6)),
					)
					if !sk.tiny {
						ui.Text(locales.ViewLocal()).Style(style.TextColor(design.ColorTextFaint), style.NoWrap(true))
					}
				})
			case 4:
				chip(locales.ViewServerUnresponsive(), style.Palette.Warning, style.Palette.Warning.Alpha(0.14))
			case 5:
				if sk.prod {
					label := locales.ViewProduction()
					if sk.compact {
						label = locales.ViewProductionShort()
					}
					chip(label, design.ColorDanger, design.ColorDangerSoft)
				}
				ui.Row().Key(fmt.Sprintf("status:%d", p.id)).
					Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).
					Label(locales.ViewConnected()).
					Tooltip(func() string {
						lat := t.latencySig.Get()
						if lat <= 0 && sk.pqKex == "" {
							return ""
						}
						parts := []string{locales.ViewConnected()}
						if lat > 0 {
							parts = append(parts, formatLatency(lat))
						}
						if sk.pqKex != "" {
							parts = append(parts, "抗量子密钥交换 ("+sk.pqKex+")")
						}
						return strings.Join(parts, " · ")
					}).
					Children(func() {
						// 圆点第一次出现时（连上、或从“无响应”恢复）放大回弹一次，提示状态变好了。
						ui.Box().Style(
							style.Width(6), style.Height(6),
							style.Radius(3), style.Background(design.ColorLive),
							ui.Animate(&ui.Transition{Pose: true, Animation: design.Pop}),
							style.Enter(style.Scale(0.6)),
						)
						if !sk.compact {
							if sk.pqKex != "" {
								chip("PQ", style.Palette.Accent, design.ColorAccentSoft)
							}
							ui.Show(func() bool {
								return t.latencySig.Get() > 0
							}, func() {
								ui.Text(func() string {
									return formatLatency(t.latencySig.Get())
								}).Style(style.TextColor(design.ColorTextFaint), style.FontFeatures("tnum"), style.NoWrap(true))
							})
						}
					})
			}
		})

		ui.Show(func() bool {
			return showSize.Get() && !compact() && !p.endedSig.Get() && !t.reconnectingSig.Get()
		}, func() {
			ui.Text(sizeText).Style(style.TextColor(design.ColorTextFaint), style.FontFeatures("tnum"), style.NoWrap(true), style.NoShrink(true))
		})

		if !t.local && t.client != nil {
			tunnelLabel := func() string {
				_ = a.forwardRev.Get()
				n := a.countTunnelsForTab(t.id)
				if n <= 0 {
					return ""
				}
				return locales.ViewPaneTunnelsBadge(n)
			}
			ui.Show(func() bool {
				return !tiny() && tunnelLabel() != ""
			}, func() {
				ui.ButtonBase().Key(fmt.Sprintf("paneTunnels:%d", p.id)).
					Label(func() string {
						lbl := tunnelLabel()
						if multiPane() {
							return locales.ViewPaneTunnelsLabel(paneOrdinal(t.rootSig.Get(), p), lbl)
						}
						return lbl
					}).
					Tooltip(locales.ViewPaneTunnelsTooltip()).
					Style(
						style.Height(20), style.Padding(0, 7), style.Gap(4),
						style.Radius(design.RadiusChip), style.Align(style.Center), style.NoShrink(true),
						style.Background(design.ColorChip), design.Hover,
						style.Hover(style.Background(design.ColorHover)),
					).
					OnClick(a.openForwards).
					Children(func() {
						ui.Box().Style(style.Width(5), style.Height(5), style.Radius(3), style.Background(design.ColorLive))
						ui.Text(tunnelLabel).Style(style.FontSize(design.TextSmall-0.5), style.TextColor(style.Palette.TextMuted), style.FontFeatures("tnum"), style.NoWrap(true))
					})
			})

			ui.Show(func() bool {
				return t.monitorOpen.Get() && !p.endedSig.Get() && !tiny()
			}, func() {
				a.paneMonitorMetrics(t, p)
			})

			monitorLabel := func() string {
				if t.monitorOpen.Get() {
					return locales.MonitorToggleClose()
				}
				return locales.MonitorToggleOpen()
			}
			iconButton("activity", monitorLabel, func() { a.toggleMonitor(t) }).
				Disabled(p.endedSig).
				Style(style.Background(func() style.Color {
					if t.monitorOpen.Get() {
						return style.Palette.Accent.Alpha(0.12)
					}
					return style.Transparent
				}))
		}

		ui.Show(func() bool { return a.broadcast.Has(p.id) }, func() {
			fg := func() style.Color {
				if t.hostSig.Get().Production {
					return design.ColorDanger
				}
				return style.Palette.Accent
			}
			ui.ButtonBase().Key(fmt.Sprintf("paneBroadcast:%d", p.id)).
				Label(func() string {
					return fmt.Sprintf("移出窗格广播：%s %d", t.hostSig.Get().Name, paneOrdinal(t.rootSig.Get(), p))
				}).
				Tooltip("点击移出广播").
				Style(
					style.Height(20), style.Padding(0, 8), style.Gap(4),
					style.Radius(design.RadiusChip), style.Align(style.Center), style.NoShrink(true),
					style.Background(func() style.Color {
						if t.hostSig.Get().Production {
							return design.ColorDangerSoft
						}
						return style.Palette.Accent.Alpha(0.14)
					}),
					design.Hover,
					style.Dynamic(func() style.Attr {
						if t.hostSig.Get().Production {
							return prodBroadcastHover
						}
						return accentBroadcastHover
					}),
				).
				OnClick(func() { a.togglePaneBroadcast(t, p) }).
				Children(func() {
					ui.Text("广播").Style(style.TextColor(fg), style.FontWeight(600), style.FontSize(design.TextSmall-0.5), style.NoWrap(true))
					ui.Icon(design.Icon("x")).Style(style.FontSize(11), style.TextColor(fg))
				})
		}, func() {
			ui.Show(func() bool {
				return a.broadcastOn.Get() && t.focusSig.Get() == p && !p.endedSig.Get()
			}, func() {
				chip(func() string {
					if compact() {
						return "未广播"
					}
					return "未加入广播"
				}, design.ColorTextFaint, design.ColorChip).
					Tooltip("当前焦点窗格未加入广播")
			})
		})

		moreLabel := func() string {
			if root := t.rootSig.Get(); root.leaves() > 1 {
				return fmt.Sprintf("%s %d", locales.PaneMoreActions(), paneOrdinal(root, p))
			}
			return locales.PaneMoreActions()
		}
		ui.ButtonBase().Key(fmt.Sprintf("paneMore:%d", p.id)).Label(moreLabel).Tooltip(locales.PaneMoreActions()).
			Style(
				style.Width(26), style.Height(26),
				style.Align(style.Center), style.Justify(style.Center),
				style.Radius(design.RadiusRow), style.NoShrink(true),
				design.Hover, style.Hover(style.Background(design.ColorHover)),
			).
			PopoverMenuButton(func(m *ui.Menu) {
				styleGlassMenu(m)
				member := a.broadcast.PeekHas(p.id)
				broadcastLabel := broadcastButtonLabel(member, t.host.Name, paneOrdinal(t.root, p))
				m.Item(broadcastLabel).Disabled(p.endedSig.Peek() && !member).OnClick(func() {
					a.togglePaneBroadcast(t, p)
				})
				m.Separator()
				canSplit := t.local || t.client != nil
				m.Item("向右拆分").Disabled(!canSplit).OnClick(func() {
					t.setFocus(p)
					a.split(t, false)
				})
				m.Item("向下拆分").Disabled(!canSplit).OnClick(func() {
					t.setFocus(p)
					a.split(t, true)
				})
				if !t.local {
					m.Item("重新连接会话").OnClick(func() { a.reconnect(t) })
				}
				m.Separator()
				m.Item("关闭窗格").Danger().OnClick(func() {
					t.setFocus(p)
					a.closeFocused(t)
				})
			}, menuButtonOptions()).
			Children(func() {
				ui.Icon(design.Icon("ellipsis")).Style(style.FontSize(14), style.TextColor(style.Palette.TextMuted))
			})
	})
}

// chip 是一枚小标签。
func chip[V ui.StringValue](text V, fg, bg style.Color) ui.Element {
	return ui.Row().Style(style.Height(20), style.Padding(0, 8), style.Radius(design.RadiusChip), style.Align(style.Center), style.NoShrink(true), style.Background(bg)).Children(func() {
		ui.Text(text).Style(style.TextColor(fg), style.FontWeight(600), style.FontSize(design.TextSmall-0.5), style.NoWrap(true))
	})
}

func (a *app) filesDrawer(t *tab, widthFn, maxWFn func() float32) {
	ui.Watch(func() string {
		p := t.focusSig.Get()
		if p == nil {
			return ""
		}
		_, dir := panePromptDisplay(t, p)
		return dir
	}, func(_, _ string) {
		a.ensureFiles(t)
		a.ensureLocalList()
		a.followCwd(t)
	})
	clampedMaxW := func() float32 {
		return max(300, maxWFn())
	}

	// 终端与文件抽屉之间的拖动分隔条：负外边距贴在两张卡片之间的空隙里，不改变卡片间距；
	// 拖动改变抽屉宽度，双击或 Enter/Space 恢复默认宽度。
	verticalResizeHandle(resizeHandleConfig{
		key:          "drawerResize",
		label:        "调整文件抽屉宽度",
		width:        8,
		margin:       style.Margin(design.Gap/2, -4),
		justify:      style.Center,
		lineWidth:    1,
		lineMarginV:  8,
		defaultWidth: 560,
		minWidth:     300,
		maxWidth:     clampedMaxW,
		step:         20,
		invertDrag:   true,
		getWidth:     widthFn,
		setWidth:     func(w float32) { a.filesWidth.Set(w) },
		onCommit: func() {
			if a.devicePath != "" {
				next := a.local
				next.FilesWidth = a.filesWidth.Peek()
				_ = a.saveLocal(next)
			}
		},
	})

	// 两栏并排，支持拖动调整抽屉总宽和内部左右栏比例；不做宽度动画，避免终端连续收到几十次 SIGWINCH。
	// 抽屉的宽度一步到位，终端只改一次尺寸；内容从右侧滑入。
	// 之前用 Collapse 让宽度从 0 长大，会让终端逐帧改尺寸，已改掉。
	raised(ui.Column().Key("drawer").Style(style.Width(widthFn), style.NoShrink(true), style.Margin(design.Gap/2), style.Overflow(style.Clip), design.SlideIn(18)), design.RadiusCard).Children(func() {
		ui.Row().Key("filesHeader").Style(design.PanelHeader, style.Height(28), style.NoShrink(true), style.Padding(0, 6, 0, 10), style.Gap(6), style.Align(style.Center), style.BorderColor(design.ColorHairline), style.BorderWidth(0, 0, 1, 0)).Children(func() {
			ui.Icon(design.Icon("folder")).Style(style.FontSize(13), style.TextColor(style.Palette.Accent))
			ui.Text("文件管理").Style(style.FontSize(design.TextSmall), style.FontWeight(600), style.SingleLine(true))
			ui.Show(func() bool { return t.hostSig.Get().Target() != "" }, func() {
				ui.Box().Style(style.Padding(1, 6), style.Radius(design.RadiusChip), style.Background(design.ColorChip), style.Shrink(1), style.MinWidth(0)).Children(func() {
					ui.Text(func() string { return t.hostSig.Get().Target() }).
						Style(style.FontSize(design.TextSmall-1), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…")).
						TooltipTruncated()
				})
			})
			ui.Spacer()
			iconButton("x", "关闭文件抽屉", a.toggleFiles).Tooltip("关闭文件抽屉（" + shortcutText("J") + "）")
		})
		ui.SplitPercent(a.filesSplit, func() {
			a.localColumn(t)
		}, func() {
			a.remoteColumn(t)
		}).Reset(50).Limits(ui.SplitLimits{FirstMin: 120, SecondMin: 120}).
			Key("filesSplit").
			Style(style.Grow(1), style.MinHeight(0))
		ui.Show(func() bool {
			return len(t.transfersSig.Get()) > 0
		}, func() {
			ui.Divider()
			a.transferQueueView(t)
		})
	})
}

// floatingTransferQueue 在文件抽屉未展开时，于终端右下角悬浮展示当前传输队列。
func (a *app) floatingTransferQueue(t *tab, aiW func() float32, hasAI func() bool) {
	c := ui.Current()
	queueW := func() float32 {
		windowW := c.Size().Get().Width
		var sideW float32
		if a.sidebarOpen.Get() {
			sideW = a.effectiveSidebarWidth()
		}
		var aiUsed float32
		if hasAI() {
			aiUsed = aiW()
		}
		availW := max(float32(240), windowW-sideW-aiUsed-24)
		return min(float32(340), max(float32(220), availW-24))
	}
	ui.Column().Key("floatingTransfers").
		Style(
			style.Position(style.Absolute),
			style.Right(14),
			style.Bottom(14),
			style.Width(queueW),
			style.Radius(design.RadiusCard),
			style.BorderWidth(1),
			style.BorderColor(design.ColorCardBorder),
			style.Shadow(style.BoxShadow{X: 0, Y: 14, Blur: 36, Spread: -10, Color: design.ColorCardShadow}),
			style.Overflow(style.Clip),
			design.SlideIn(18),
		).
		Material(glass.Glass{}).
		Children(func() {
			a.transferQueueView(t)
		})
}

// transferQueueView 展示传输队列面板。
func (a *app) transferQueueView(t *tab) {
	transferCounts := func() (activeCount, failedCount int, hasFinished bool) {
		_ = t.transferRev.Get()
		for _, tr := range t.transfers {
			if tr.done.Load() {
				hasFinished = true
				if tr.err != "" && tr.err != locales.FileCancelled() && tr.err != "已取消" {
					failedCount++
				}
			} else {
				activeCount++
			}
		}
		return activeCount, failedCount, hasFinished
	}
	reversedTransfers := func() []*fileTransfer {
		transfers := t.transfersSig.Get()
		out := make([]*fileTransfer, len(transfers))
		for i, tr := range transfers {
			out[len(transfers)-1-i] = tr
		}
		return out
	}

	ui.Column().Key("transfers").Style(style.Padding(6, 10, 8, 10), style.Gap(6)).Children(func() {
		ui.Row().Style(style.Height(22), style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Text(locales.ViewTransferQueue()).Style(style.FontSize(design.TextSmall), style.FontWeight(600), style.TextColor(style.Palette.TextMuted))
			ui.Show(func() bool {
				active, _, _ := transferCounts()
				return active > 0
			}, func() {
				chip(func() string {
					active, _, _ := transferCounts()
					return fmt.Sprintf("%d 进行中", active)
				}, style.Palette.Accent, style.Palette.Accent.Alpha(0.14))
			})
			ui.Show(func() bool {
				_, failed, _ := transferCounts()
				return failed > 0
			}, func() {
				chip(func() string {
					_, failed, _ := transferCounts()
					return fmt.Sprintf("%d 失败", failed)
				}, design.ColorDanger, design.ColorDangerSoft)
			})
			ui.Spacer()
			ui.Show(func() bool {
				active, _, _ := transferCounts()
				return active > 0
			}, func() {
				ui.ButtonBase().Key("cancelAllTransfers").Label("全部取消").
					Style(
						style.Height(20), style.Padding(0, 6), style.Radius(design.RadiusRow-2),
						style.Align(style.Center), design.Hover,
						style.Hover(style.Background(design.ColorHover)),
					).
					OnClick(func() { a.cancelAllTransfers(t) }).
					Children(func() {
						ui.Text("全部取消").Style(style.FontSize(design.TextSmall-1), style.TextColor(design.ColorDanger), style.NoWrap(true))
					})
			})
			ui.Show(func() bool {
				_, _, hasFinished := transferCounts()
				return hasFinished
			}, func() {
				ui.ButtonBase().Key("clearTransfers").Label("清除已完成").
					Style(
						style.Height(20), style.Padding(0, 6), style.Radius(design.RadiusRow-2),
						style.Align(style.Center), design.Hover,
						style.Hover(style.Background(design.ColorHover)),
					).
					OnClick(func() { a.clearFinishedTransfers(t) }).
					Children(func() {
						ui.Text("清除已完成").Style(style.FontSize(design.TextSmall-1), style.TextColor(style.Palette.TextMuted), style.NoWrap(true))
					})
			})
		})
		ui.ScrollView().Key("transfersScroll").Style(style.MaxHeight(140), style.PaddingRight(design.ScrollGutter)).Children(func() {
			ui.Column().Style(style.Gap(4)).Children(func() {
				ui.For(reversedTransfers, func(item *fileTransfer) int { return item.id }, func(item *fileTransfer) {
					ui.Column().Key(fmt.Sprintf("tr:%d", item.id)).Style(style.Gap(3), style.Padding(5, 6), style.Radius(design.RadiusRow-2), style.Background(design.ColorHover)).Children(func() {
						ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
							icon := "arrow-down"
							if item.kind == transferUpload {
								icon = "arrow-up"
							}
							if item.folder {
								icon = "folder"
							}
							ui.Icon(design.Icon(icon)).Style(style.FontSize(12), style.TextColor(style.Palette.Accent))
							ui.Text(item.fileName).Style(style.FontSize(design.TextSmall), style.FontWeight(500), style.Grow(1), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…")).Tooltip(item.fileName)
							ui.Show(func() bool {
								_ = t.transferRev.Get()
								return !item.done.Load()
							}, func() {
								iconButton("x", locales.ViewCancelTransfer(), func() { a.cancelTransfer(item) })
							}, func() {
								ui.Show(func() bool {
									_ = t.transferRev.Get()
									return item.err != ""
								}, func() {
									ui.ButtonBase().Key(fmt.Sprintf("trRetry:%d", item.id)).
										Label("重试 "+item.fileName).
										Style(
											style.Height(20), style.Padding(0, 6), style.Radius(design.RadiusChip),
											style.Align(style.Center), style.Background(design.ColorCard),
											style.BorderWidth(1), style.BorderColor(design.ColorCardBorder),
											design.Hover, style.Hover(style.Background(style.Palette.Accent.Alpha(0.14))),
										).
										Disabled(func() bool {
											_ = t.filesBusySig.Get()
											_ = t.dirSig.Get()
											return t.files == nil
										}).
										OnClick(func() { a.retryTransfer(t, item) }).
										Children(func() {
											ui.Text("重试").Style(style.FontSize(design.TextSmall-1), style.FontWeight(500), style.TextColor(style.Palette.Accent), style.NoWrap(true))
										})
								})
								iconButton("x", "移除传输记录 "+item.fileName, func() { a.dismissTransfer(t, item.id) }).
									Tooltip("移除记录")
							})
						})
						ui.Show(func() bool {
							_ = t.transferRev.Get()
							return !item.done.Load()
						}, func() {
							ui.ProgressBar(func() float64 {
								_ = t.transferRev.Get()
								total := item.total.Load()
								if total > 0 {
									return min(max(float64(item.transferred.Load())/float64(total), 0), 1)
								}
								if item.folder {
									if filesTotal := item.filesTotal.Load(); filesTotal > 0 {
										return min(max(float64(item.filesDone.Load())/float64(filesTotal), 0), 1)
									}
								}
								return -1
							}).Style(style.Height(3))
						})
						ui.Row().Children(func() {
							infoFn := func() string {
								_ = t.transferRev.Get()
								if item.done.Load() {
									if item.err != "" {
										return locales.ViewTransferFailed(item.err)
									}
									return locales.ViewTransferDone()
								}
								speed := item.speed.Load()
								speedStr := ""
								if speed > 0 {
									speedStr = " · " + formatSize(speed) + "/s"
								}
								info := fmt.Sprintf("%s / %s%s", formatSize(item.transferred.Load()), formatSize(item.total.Load()), speedStr)
								if item.folder {
									return locales.ViewFolderProgress(int(item.filesDone.Load()), int(item.filesTotal.Load()), info)
								}
								return info
							}
							ui.Text(infoFn).
								Style(
									style.FontSize(design.TextSmall-1),
									style.TextColor(func() style.Color {
										_ = t.transferRev.Get()
										if item.err != "" {
											return design.ColorDanger
										}
										return design.ColorTextFaint
									}),
									style.FontFeatures("tnum"),
									style.SingleLine(true),
									style.Ellipsis("…"),
								).
								Tooltip(infoFn)
						})
					})
				})
			})
		})
	})
}

// fileRow 显示一项文件。
func (a *app) fileRow(t *tab, entry sshconn.Entry) {
	c := ui.Current()
	menu := func(m *ui.Menu) {
		styleGlassMenu(m)
		if entry.IsDir {
			m.Item(locales.ViewOpen()).OnClick(func() { a.openDir(t, entry.Path) })
			m.Item("下载文件夹").OnClick(func() { a.startDownloadFolder(t, entry.Path, entry.Name) })
			m.Item("下载到当前本地目录").Disabled(a.localDir == "").OnClick(func() {
				a.acceptPaneDrop(t, true, a.localDir, paneDrag{local: false, path: entry.Path, name: entry.Name, dir: true})
			})
		} else {
			m.Item("编辑").OnClick(func() { a.openEditor(t, entry.Path, entry.Name) })
			m.Item(locales.Download()).OnClick(func() { a.startDownload(t, entry.Path, entry.Name) })
			m.Item("下载到当前本地目录").Disabled(a.localDir == "").OnClick(func() {
				a.acceptPaneDrop(t, true, a.localDir, paneDrag{local: false, path: entry.Path, name: entry.Name, dir: false})
			})
		}
		m.Separator()
		m.Item(locales.Rename()).OnClick(func() { a.openRenameFile(t, entry.Path, entry.Name) })
		m.Item(locales.ChangeMode()).OnClick(func() { a.openPermissions(t, entry.Path, entry.Name, entry.Mode) })
		m.Item(locales.ViewCopyPath()).OnClick(func() {
			c.WriteClipboard(entry.Path)
			a.toast(ui.Toast{Title: locales.ViewPathCopied()})
		})
		m.Separator()
		m.Item(locales.Delete()).Danger().OnClick(func() { a.askDeleteFile(t, entry.Path, entry.Name, entry.IsDir) })
	}

	ui.Row().Key("remoteLine:"+entry.Path).
		Group().
		Style(
			style.Align(style.Center),
			style.Radius(design.RadiusRow-2),
			style.Padding(0, 2, 0, 0),
			style.Hover(style.Background(design.ColorHover)),
		).
		Children(func() {
			dropOver := ui.NewSignal(false)
			dragReadyFn := func() bool {
				_ = a.dragReadyRev.Get()
				_, ok := a.dragReady(t, entry)
				return ok
			}
			ui.DynamicOn(dragReadyFn, func(dragPrepared bool) {
				row := ui.ButtonBase().Key(entry.Path).Label(entry.Name).Tooltip(entry.Name).
					Style(
						style.Height(28), style.Grow(1), style.MinWidth(0),
						style.Padding(0, 6, 0, 8), style.Gap(6),
						style.Justify(style.Start), style.Align(style.Center),
						style.Radius(design.RadiusRow-2),
						style.Background(func() style.Color {
							if dropOver.Get() {
								return style.Palette.Accent.Alpha(0.14)
							}
							return style.Transparent
						}),
					).
					PopoverMenu(menu)
				// 窗口内拖动交给另一栏。拖到桌面要等副本下好：准备好之后才声明系统拖放，
				// 否则这次手势会变成系统拖动，本机栏收不到。松手在窗口外才开始下那份副本。
				row.Drag(paneDrag{path: entry.Path, name: entry.Name, dir: entry.IsDir})
				if entry.IsDir {
					row.OnDrop(func(item paneDrag, _ ui.Point) {
						dropOver.Set(false)
						a.acceptPaneDrop(t, false, entry.Path, item)
					})
					row.OnDragOver(func(v paneDrag, over bool) {
						dropOver.Set(over && v.path != entry.Path)
					})
				}
				row.OnDragMissed(func(at ui.Point) {
					sz := c.Size().Peek()
					if at.X < 0 || at.Y < 0 || at.X > sz.Width || at.Y > sz.Height {
						a.prepareDragOut(t, entry)
					}
				})
				if dragPrepared {
					a.bindDragOut(row, t, entry)
				}
				if entry.IsDir {
					row.OnClick(func() { a.openDir(t, entry.Path) })
				} else {
					row.OnPointer(func(ev ui.PointerEvent) {
						if ev.Kind == ui.PointerPress && ev.Button == 0 && ev.Clicks >= 2 {
							a.openEditor(t, entry.Path, entry.Name)
						}
					})
				}
				row.Children(func() {
					icon := "file"
					color := design.ColorTextFaint
					if entry.IsDir {
						icon, color = "folder", style.Palette.Accent
					}
					ui.Icon(design.Icon(icon)).Style(style.FontSize(14), style.TextColor(color), style.NoShrink(true))
					ui.Text(entry.Name).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…"))
					if dragPrepared {
						chip("可拖出", style.Palette.Accent, style.Palette.Accent.Alpha(0.14))
					}
					if !entry.IsDir {
						ui.Text(formatSize(entry.Size)).Style(style.FontSize(design.TextSmall-1), style.TextColor(design.ColorTextFaint), style.FontFeatures("tnum"), style.NoShrink(true))
					}
					if !entry.ModTime.IsZero() {
						ui.Show(func() bool { return a.paneWidth(false) >= 240 }, func() {
							ui.Text(formatShortTime(entry.ModTime)).Style(style.FontSize(design.TextSmall-1), style.TextColor(design.ColorTextFaint), style.FontFeatures("tnum"), style.NoShrink(true))
						})
					}
				})
			})
			ui.ButtonBase().Key("remoteFileMore:"+entry.Path).Label("更多远程操作 "+entry.Name).
				Style(
					style.Width(22), style.Height(22),
					style.Align(style.Center), style.Justify(style.Center),
					style.Radius(4), style.NoShrink(true),
					style.Opacity(0),
					style.GroupHover(style.Opacity(1)),
					style.Hover(style.Background(design.ColorHover)),
					style.FocusVisible(style.Opacity(1)),
				).
				PopoverMenuButton(menu, menuButtonOptions()).
				Children(func() {
					ui.Icon(design.Icon("ellipsis")).Style(style.FontSize(13), style.TextColor(style.Palette.TextMuted))
				})
		})
}

// searchBar 是终端窗格顶部的查找工具条。
func (a *app) searchBar(t *tab, p *pane) {
	ui.Row().Style(
		style.Height(34), style.NoShrink(true), style.Padding(0, 10), style.Gap(6), style.Align(style.Center),
		style.BorderColor(design.ColorHairline), style.Background(design.ColorHover), style.BorderWidth(0, 0, 1, 0),
	).Children(func() {
		ui.Icon(design.Icon("search")).Style(style.FontSize(14), style.TextColor(style.Palette.TextMuted))
		input := ui.TextInput(p.searchQuery).
			Placeholder(locales.ViewFindPlaceholder()).
			OnSubmit(func() { p.term.SearchNext() })
		p.searchInput = input
		input.Label(locales.ViewFindField()).
			Style(style.Grow(1), style.FontSize(design.TextSmall), style.BorderWidth(0), style.BorderColor(style.Transparent), style.Background(style.Transparent)).
			Key(fmt.Sprintf("searchInput:%d", p.id)).
			AutoFocus().
			OnShortcut(0, ui.KeyEscape, func() { a.closeSearch(p) }).
			OnShortcut(0, ui.KeyEnter, func() { p.term.SearchNext() }).
			OnShortcut(ui.Shift, ui.KeyEnter, func() { p.term.SearchPrevious() })

		// 查询变化时重新搜索；清空查询时结束搜索，旧的高亮随之消失。
		ui.Watch(p.searchQuery.Get, func(q, _ string) {
			if q == "" {
				if p.searchStatus.Peek().Text != "" {
					p.term.EndSearch()
					p.searchStatus.Set(terminal.SearchStatus{})
				}
				return
			}
			if p.searchStatus.Peek().Text != q {
				p.term.Search(q)
			}
		})

		ui.Show(func() bool { return p.searchQuery.Get() != "" }, func() {
			ui.Text(func() string {
				st := p.searchStatus.Get()
				if st.Searching {
					return locales.ViewSearching()
				}
				if st.Total == 0 {
					return "0/0"
				}
				return fmt.Sprintf("%d/%d", st.Selected, st.Total)
			}).Key(fmt.Sprintf("searchStatus:%d", p.id)).
				Style(style.FontSize(design.TextSmall), style.TextColor(design.ColorTextFaint), style.FontFeatures("tnum"), style.NoShrink(true))
		})

		iconButton("arrow-up", locales.ViewPrevious(), func() { p.term.SearchPrevious() }).
			Disabled(func() bool { return p.searchStatus.Get().Total == 0 })
		iconButton("arrow-down", locales.ViewNext(), func() { p.term.SearchNext() }).
			Disabled(func() bool { return p.searchStatus.Get().Total == 0 })
		iconButton("x", locales.ViewCloseFind(), func() { a.closeSearch(p) })
	})
}

// paneMonitorMetrics 在窗格顶栏显示紧凑的中文监控摘要（CPU / 内存），点击弹出完整监控浮层。
func (a *app) paneMonitorMetrics(t *tab, p *pane) {
	stats := func() ServerStats {
		return t.statsSig.Get()
	}
	metricsMode := func() int {
		s := stats()
		if s.UpdatedAt.IsZero() {
			if s.LastErr != "" {
				return 1
			}
			return 0
		}
		return 2
	}
	clampRatio := func(pct float32) float64 {
		return min(max(float64(pct)/100.0, 0), 1)
	}
	cpuPercentColor := func(s ServerStats) style.Color {
		if s.HasCPU && s.CPUPercent >= 85 {
			return design.ColorDanger
		}
		return design.ColorTextFaint
	}
	memStats := func(s ServerStats) (float32, style.Color) {
		var pct float32
		if s.MemTotalBytes > 0 {
			pct = float32(s.MemUsedBytes) * 100.0 / float32(s.MemTotalBytes)
		}
		if pct >= 85 {
			return pct, design.ColorDanger
		}
		return pct, design.ColorTextFaint
	}

	ui.DynamicOn(metricsMode, func(mode int) {
		switch mode {
		case 0:
			ui.Row().Style(style.Gap(5), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				loading.BouncingDots(loading.Options{FrameRate: 30, Size: 10, Color: design.ColorTextFaint}).Label(locales.MonitorProbing()).Style(style.NoShrink(true))
				ui.Text(locales.MonitorProbing()).Style(style.TextColor(design.ColorTextFaint), style.FontSize(design.TextSmall), style.NoWrap(true))
			})
		case 1:
			ui.ButtonBase().Key(fmt.Sprintf("monitorRetry:%d", p.id)).Label("重试服务器监控").
				Tooltip(func() string { return stats().LastErr + "（点击重试）" }).
				Style(
					style.Height(22), style.Padding(0, 6), style.Gap(4), style.Radius(design.RadiusChip),
					style.Align(style.Center), style.Background(design.ColorDangerSoft), style.NoShrink(true),
					design.Hover, style.Hover(style.Background(design.ColorDanger.Alpha(0.2))),
				).
				OnClick(func() {
					a.stopTabMonitor(t)
					t.monitorOpen.Set(true)
					a.startTabMonitor(t)
				}).
				Children(func() {
					ui.Text(func() string { return stats().LastErr }).Style(style.TextColor(design.ColorDanger), style.FontSize(design.TextSmall-1), style.NoWrap(true))
					ui.Icon(design.Icon("refresh-cw")).Style(style.FontSize(11), style.TextColor(design.ColorDanger))
				})
		default:
			anchor := ui.ButtonBase().Key(fmt.Sprintf("monitorBtn:%d", p.id)).Label(locales.MonitorTitle()).Tooltip(locales.MonitorTitle()).
				Style(
					style.Height(24), style.Padding(0, 6), style.Gap(8), style.Align(style.Center),
					style.Radius(design.RadiusRow), style.NoShrink(true), design.Hover,
					style.Background(func() style.Color {
						if p.monitorPopoverOpen.Get() {
							return design.ColorHover
						}
						return style.Transparent
					}),
					style.Hover(style.Background(design.ColorHover)),
				).
				OnClick(func() { p.monitorPopoverOpen.Set(!p.monitorPopoverOpen.Peek()) }).
				Children(func() {
					ui.Row().Style(style.Gap(3), style.Align(style.Center)).Children(func() {
						ui.Text(locales.MonitorCPU()).Style(style.TextColor(design.ColorTextFaint), style.FontSize(design.TextSmall-1), style.FontWeight(600))
						ui.Text(func() string {
							s := stats()
							if s.HasCPU {
								return fmt.Sprintf("%3.0f%%", s.CPUPercent)
							}
							return "—"
						}).Style(
							style.TextColor(func() style.Color { return cpuPercentColor(stats()) }),
							style.FontFeatures("tnum"),
						)
					})
					ui.Show(func() bool { return stats().MemTotalBytes > 0 }, func() {
						ui.Row().Style(style.Gap(3), style.Align(style.Center)).Children(func() {
							ui.Text(locales.MonitorMemory()).Style(style.TextColor(design.ColorTextFaint), style.FontSize(design.TextSmall-1), style.FontWeight(600))
							ui.Text(func() string {
								pct, _ := memStats(stats())
								return fmt.Sprintf("%3.0f%%", pct)
							}).Style(
								style.TextColor(func() style.Color {
									_, col := memStats(stats())
									return col
								}),
								style.FontFeatures("tnum"),
							)
						})
					})
				})

			ui.Show(func() bool {
				s := stats()
				memPct, _ := memStats(s)
				var diskPct float32
				if s.DiskTotalBytes > 0 {
					diskPct = float32(s.DiskUsedBytes) * 100.0 / float32(s.DiskTotalBytes)
				}
				return (s.HasCPU && s.CPUPercent >= 85) || memPct >= 85 || diskPct >= 90
			}, func() {
				ui.ButtonBase().Key(fmt.Sprintf("monitorAIDiag:%d", p.id)).Label("AI 排查高负载").
					Tooltip("检测到资源高负载，点击用 AI 排查根因").
					Style(style.Height(20), style.Padding(0, 6), style.Radius(design.RadiusChip), style.Background(design.ColorDangerSoft), style.NoShrink(true)).
					OnClick(func() {
						a.openAI()
						a.attachAIContext("monitor")
						a.attachAIContext("host")
						a.startAgentRun("排查高负载根因", "当前服务器监控指标出现高负载告警，请结合监控指标与实时进程/磁盘占用排查根因并给出优化建议。", a.ai.attachedContexts, "")
						a.ai.attachedContexts = nil
					}).
					Children(func() {
						ui.Text("AI 排查").Style(style.FontSize(design.TextSmall-1), style.FontWeight(600), style.TextColor(design.ColorDanger), style.NoWrap(true))
					})
			})

			ui.Popover(anchor, p.monitorPopoverOpen, func(panel ui.Element) {
				ui.Column().Style(style.Width(240), style.Padding(12), style.Gap(8)).Children(func() {
					ui.Text(locales.MonitorTitle()).Style(style.FontWeight(600), style.FontSize(design.TextBody))
					ui.Show(func() bool { return stats().HasCPU }, func() {
						ui.Column().Style(style.Gap(4)).Children(func() {
							monitorMetricRow(locales.MonitorCPU(), func() string {
								return fmt.Sprintf("%.1f%%", stats().CPUPercent)
							}, func() style.Color {
								return cpuPercentColor(stats())
							})
							ui.ProgressBar(func() float64 { return clampRatio(stats().CPUPercent) }).Style(style.Height(3))
						})
					}, func() {
						monitorMetricRow(locales.MonitorCPU(), "—", design.ColorTextFaint)
					})
					monitorMetricRow(locales.MonitorLoad(), func() string {
						s := stats()
						return fmt.Sprintf("%.2f / %.2f", s.Load1, s.Load5)
					}, style.Palette.Text)
					ui.Show(func() bool { return stats().MemTotalBytes > 0 }, func() {
						ui.Column().Style(style.Gap(4)).Children(func() {
							monitorMetricRow(locales.MonitorMemory(), func() string {
								s := stats()
								pct, _ := memStats(s)
								return fmt.Sprintf("%s / %s (%.0f%%)", formatBytes(s.MemUsedBytes), formatBytes(s.MemTotalBytes), pct)
							}, func() style.Color {
								_, col := memStats(stats())
								return col
							})
							ui.ProgressBar(func() float64 {
								pct, _ := memStats(stats())
								return clampRatio(pct)
							}).Style(style.Height(3))
						})
					})
					ui.Show(func() bool { return stats().DiskTotalBytes > 0 }, func() {
						ui.Column().Style(style.Gap(4)).Children(func() {
							diskPct := func() float32 {
								s := stats()
								if s.DiskTotalBytes > 0 {
									return float32(s.DiskUsedBytes) * 100.0 / float32(s.DiskTotalBytes)
								}
								return 0
							}
							monitorMetricRow(locales.MonitorDisk(), func() string {
								s := stats()
								return fmt.Sprintf("%s / %s (%.0f%%)", formatBytes(s.DiskUsedBytes), formatBytes(s.DiskTotalBytes), diskPct())
							}, func() style.Color {
								if diskPct() >= 90 {
									return design.ColorDanger
								}
								return style.Palette.Text
							})
							ui.ProgressBar(func() float64 { return clampRatio(diskPct()) }).Style(style.Height(3))
						})
					})
					monitorMetricRow(locales.MonitorNetUp(), func() string {
						s := stats()
						if s.HasNet {
							return formatRate(s.NetTxBytesPerSec)
						}
						return "—"
					}, func() style.Color {
						if stats().HasNet {
							return style.Palette.Accent
						}
						return design.ColorTextFaint
					})
					monitorMetricRow(locales.MonitorNetDown(), func() string {
						s := stats()
						if s.HasNet {
							return formatRate(s.NetRxBytesPerSec)
						}
						return "—"
					}, func() style.Color {
						if stats().HasNet {
							return style.Palette.Accent
						}
						return design.ColorTextFaint
					})
					ui.Show(func() bool { return stats().LastErr != "" }, func() {
						ui.Text("最近探测失败，正在等待下次重试").Style(style.FontSize(design.TextSmall-1), style.TextColor(design.ColorDanger))
					})
				})
			})
		}
	})
}

func monitorMetricRow[V ui.StringValue, C style.ColorValue](label string, val V, valColor C) {
	ui.Row().Style(style.Align(style.Center)).Children(func() {
		ui.Text(label).Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted), style.Grow(1))
		ui.Text(val).Style(style.FontSize(design.TextSmall), style.TextColor(valColor), style.FontWeight(600), style.FontFeatures("tnum"))
	})
}
