package main

import (
	"fmt"
	"slices"

	"serval/design"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 广播把当前窗格的键盘输入同时送到选中的其他窗格，用来对多台机器做同样的操作。
//
// 远程窗格没有“按键”回调能覆盖测试里的 Type 和真实键盘：终端把按键编码后写进 Conn。
// zmodemConn.Write 成功写进 shell 之后，只有“当前焦点且已加入广播”的那个窗格会把字节投递回主线程。
// 其他窗格是用 Terminal.Send 收的，它们的 Write 不会再转发，否则 A 和 B 会互相复制直到栈满。
//
// 终端自己的应答（光标位置、设备属性、焦点、配色）也写进同一条 Conn，必须滤掉，不能当成用户输入。
// 本地终端没有 Conn，只能在 OnKey 里转发认得出的按键，并且返回 false，让本机 shell 照常收到。
// 输入法直接提交的文字不经过 OnKey，本地窗格做输入源时不会广播；远程窗格会转发实际写入的字节。

// broadcastAsk 是等待用户确认的生产环境窗格。
type broadcastAsk struct {
	tab      *tab
	pane     *pane
	allInTab bool
}

// isTerminalReply 判断这段字节是不是终端自己写回程序的应答，而不是用户按的键。
//
// 方向键以 A/B/C/D/H/F 结尾，Kitty 键盘协议以 u 或 ~ 结尾，都不能当成应答丢掉。
// 单独的 ESC 是用户按的 Esc。光标报告、设备属性、状态报告的参数里才有数字。
func isTerminalReply(p []byte) bool {
	if len(p) == 0 || p[0] != 0x1b {
		return false
	}
	// OSC / DCS / PM / APC：颜色、剪贴板一类的回答。用户按键不会以这些开头。
	if len(p) >= 2 && (p[1] == ']' || p[1] == 'P' || p[1] == '^' || p[1] == '_') {
		return true
	}
	if len(p) < 3 || p[1] != '[' {
		return false
	}
	body := p[2:]
	if len(body) == 1 && (body[0] == 'I' || body[0] == 'O') {
		return true // 焦点进入、离开（mode 1004）
	}
	i := 0
	if body[0] == '?' || body[0] == '>' || body[0] == '<' || body[0] == '=' {
		i++
	}
	hasDigit := false
	for ; i < len(body)-1; i++ {
		c := body[i]
		if c >= '0' && c <= '9' {
			hasDigit = true
			continue
		}
		if c == ';' {
			continue
		}
		return false
	}
	if !hasDigit {
		return false
	}
	switch body[len(body)-1] {
	case 'R', 'c', 'n':
		return true
	default:
		return false
	}
}

// localBroadcastBytes 把本机终端认得出的按键编成 shell 能读的字节。
// 带 Command、Super、Alt 的组合留给应用或输入法，这里不猜编码。
func localBroadcastBytes(mods ui.Modifiers, key ui.Key) []byte {
	if mods&(ui.Super|ui.Alt) != 0 || (ui.Cmd != ui.Ctrl && mods&ui.Cmd != 0) {
		return nil
	}
	if mods&ui.Ctrl != 0 {
		if extra := mods &^ ui.Ctrl; extra != 0 && extra != ui.Shift {
			return nil
		}
		if key >= ui.KeyA && key <= ui.KeyZ {
			return []byte{byte(key-ui.KeyA) + 1}
		}
		return nil
	}
	switch key {
	case ui.KeyEnter:
		return []byte{'\r'}
	case ui.KeyTab:
		return []byte{'\t'}
	case ui.KeyBackspace:
		return []byte{0x7f}
	case ui.KeyEscape:
		return []byte{0x1b}
	case ui.KeyUp:
		return []byte{0x1b, '[', 'A'}
	case ui.KeyDown:
		return []byte{0x1b, '[', 'B'}
	case ui.KeyRight:
		return []byte{0x1b, '[', 'C'}
	case ui.KeyLeft:
		return []byte{0x1b, '[', 'D'}
	case ui.KeyHome:
		return []byte{0x1b, '[', 'H'}
	case ui.KeyEnd:
		return []byte{0x1b, '[', 'F'}
	case ui.KeyDelete:
		return []byte{0x1b, '[', '3', '~'}
	case ui.KeyPageUp:
		return []byte{0x1b, '[', '5', '~'}
	case ui.KeyPageDown:
		return []byte{0x1b, '[', '6', '~'}
	}
	if mods&ui.Shift != 0 {
		if key >= ui.KeyA && key <= ui.KeyZ {
			return []byte{'A' + byte(key-ui.KeyA)}
		}
		return nil
	}
	switch {
	case key >= ui.KeyA && key <= ui.KeyZ:
		return []byte{'a' + byte(key-ui.KeyA)}
	case key >= ui.Key0 && key <= ui.Key9:
		return []byte{'0' + byte(key-ui.Key0)}
	case key == ui.KeySpace:
		return []byte{' '}
	default:
		return nil
	}
}

// syncBroadcastSource 记下当前该镜像哪一个窗格。输入 goroutine 只读这个原子值，不碰 app 的其他字段。
func (a *app) syncBroadcastSource() {
	var id int64
	if a.broadcastOn.Peek() {
		if t := a.current(); t != nil && t.focus != nil && a.broadcast.PeekHas(t.focus.id) && !t.focus.ended {
			id = int64(t.focus.id)
		}
	}
	a.broadcastSource.Store(id)
}

func (a *app) clearBroadcast() {
	a.broadcastOn.Set(false)
	a.broadcast.Clear()
	a.broadcastAsk.Set(nil)
	a.syncBroadcastSource()
}

// toggleBroadcast 从命令面板开关广播。打开时把当前窗格加进去；生产环境要先确认。
// 这次确认被取消、而且还没有任何窗格加入时，广播保持关闭。
func (a *app) toggleBroadcast() {
	if a.broadcastOn.Peek() {
		a.clearBroadcast()
		a.toast(ui.Toast{Title: "已关闭广播"})
		return
	}
	t := a.current()
	if t == nil || t.focus == nil || t.focus.ended || t.focus.term == nil {
		a.toast(ui.Toast{Title: "先打开一个终端，再开启广播。"})
		return
	}
	a.broadcastOn.Set(true)
	a.requestJoin(t, t.focus)
	if a.broadcast.PeekHas(t.focus.id) {
		a.toast(ui.Toast{Title: "已开启广播"})
	}
}

// requestJoin 把窗格加入广播。生产环境先弹出确认，确认前不加入。
func (a *app) requestJoin(t *tab, p *pane) {
	if t == nil || p == nil || p.term == nil || p.ended || a.broadcast.PeekHas(p.id) {
		return
	}
	if t.host.Production {
		a.broadcastAsk.Set(&broadcastAsk{tab: t, pane: p})
		a.broadcastOn.Set(true)
		return
	}
	a.addBroadcast(p)
}

func (a *app) addBroadcast(p *pane) {
	if p == nil {
		return
	}
	a.broadcast.Add(p.id)
	a.broadcastOn.Set(true)
	a.syncBroadcastSource()
}

// removeBroadcast 移出一个窗格。最后一个窗格离开且没有待确认的生产环境时，关闭广播。
func (a *app) removeBroadcast(id int) {
	member := a.broadcast.PeekHas(id)
	ask := a.broadcastAsk.Peek()
	asking := ask != nil && ask.pane != nil && ask.pane.id == id
	if !member && !asking {
		return
	}
	a.broadcast.Delete(id)
	if asking {
		a.broadcastAsk.Set(nil)
	}
	if a.broadcast.PeekLen() == 0 && a.broadcastAsk.Peek() == nil {
		a.broadcastOn.Set(false)
	}
	a.syncBroadcastSource()
}

func (a *app) dropTabBroadcast(t *tab) {
	if t != nil && t.root != nil {
		t.root.each(func(p *pane) { a.broadcast.Delete(p.id) })
	}
	if ask := a.broadcastAsk.Peek(); ask != nil && ask.tab == t {
		a.broadcastAsk.Set(nil)
	}
	if a.broadcast.PeekLen() == 0 && a.broadcastAsk.Peek() == nil {
		a.broadcastOn.Set(false)
	}
	a.syncBroadcastSource()
}

func (a *app) togglePaneBroadcast(t *tab, p *pane) {
	if a.broadcast.PeekHas(p.id) {
		a.removeBroadcast(p.id)
		if !a.broadcastOn.Peek() {
			a.toast(ui.Toast{Title: "已关闭广播"})
		}
		return
	}
	a.requestJoin(t, p)
}

// mirrorBroadcast 把 data 送到除来源以外的广播窗格。只在主线程调用。
func (a *app) mirrorBroadcast(from int, data []byte) {
	if !a.broadcastOn.Peek() || !a.broadcast.PeekHas(from) || len(data) == 0 || isTerminalReply(data) {
		return
	}
	for _, t := range a.tabs {
		if t.root == nil {
			continue
		}
		t.root.each(func(p *pane) {
			if p.id == from || !a.broadcast.PeekHas(p.id) || p.ended || p.term == nil {
				return
			}
			p.term.Send(data)
		})
	}
}

// paneOrdinal 是窗格在这棵树里从左到右、从上到下的序号，从 1 开始。
// 同一个主机拆出的窗格标题相同，按钮文字靠序号区分，测试才点得到正确的那一个。
func paneOrdinal(root, target *pane) int {
	if root == nil || target == nil {
		return 0
	}
	n, found := 0, 0
	root.each(func(p *pane) {
		n++
		if p == target {
			found = n
		}
	})
	return found
}

func broadcastButtonLabel(member bool, host string, ordinal int) string {
	verb := "加入广播"
	if member {
		verb = "移出广播"
	}
	return fmt.Sprintf("%s：%s %d", verb, host, ordinal)
}

// joinAllBroadcastInTab 将当前标签页内所有未结束的窗格加入广播；生产环境会先弹窗确认。
func (a *app) joinAllBroadcastInTab(t *tab) {
	if t == nil || t.root == nil {
		return
	}
	var pending []*pane
	t.root.each(func(p *pane) {
		if p.term != nil && !p.ended && !a.broadcast.PeekHas(p.id) {
			pending = append(pending, p)
		}
	})
	if len(pending) == 0 {
		a.toast(ui.Toast{Title: "当前标签页的可用窗格都已在广播中"})
		return
	}
	if t.host.Production {
		a.broadcastAsk.Set(&broadcastAsk{tab: t, allInTab: true})
		a.broadcastOn.Set(true)
		return
	}
	for _, p := range pending {
		a.addBroadcast(p)
	}
}

// leaveAllBroadcastInTab 将当前标签页的所有窗格移出广播；若已无其他广播窗格则关闭广播。
func (a *app) leaveAllBroadcastInTab(t *tab) {
	if t == nil || t.root == nil {
		return
	}
	t.root.each(func(p *pane) {
		a.broadcast.Delete(p.id)
	})
	if ask := a.broadcastAsk.Peek(); ask != nil && ask.tab == t {
		a.broadcastAsk.Set(nil)
	}
	if a.broadcast.PeekLen() == 0 && a.broadcastAsk.Peek() == nil {
		a.broadcastOn.Set(false)
		a.toast(ui.Toast{Title: "已关闭广播"})
	}
	a.syncBroadcastSource()
}

type broadcastPaneItem struct {
	t   *tab
	p   *pane
	ord int
}

// broadcastBar 在广播开启时置于工作区上方，可一眼看到并逐个开关当前标签页的窗格。
func (a *app) broadcastBar() {
	statsFn := func() (total, other int, hasProd bool) {
		cur := a.activeTabMemo.Get()
		_ = a.broadcast.Len()
		inCur := 0
		for _, tb := range a.tabsSig.Get() {
			root := tb.rootSig.Get()
			if root == nil {
				continue
			}
			prod := tb.hostSig.Get().Production
			root.each(func(p *pane) {
				if a.broadcast.Has(p.id) {
					total++
					if tb == cur {
						inCur++
					}
					if prod {
						hasProd = true
					}
				}
			})
		}
		if total == 0 {
			total = a.broadcast.Len()
		}
		other = max(0, total-inCur)
		return total, other, hasProd
	}
	barAccentFn := func() s.Color {
		_, _, hasProd := statsFn()
		if hasProd {
			return design.ColorDanger
		}
		return s.Palette.Accent
	}
	barBgFn := func() s.Color {
		_, _, hasProd := statsFn()
		if hasProd {
			return design.ColorDangerSoft
		}
		return s.Palette.Accent.Alpha(0.08)
	}
	exitBgFn := func() s.Color {
		return barAccentFn().Alpha(0.14)
	}
	exitHoverBg := s.Palette.Accent.Alpha(0.22)

	currentPanes := func() []broadcastPaneItem {
		cur := a.activeTabMemo.Get()
		if cur == nil {
			return nil
		}
		root := cur.rootSig.Get()
		if root == nil {
			return nil
		}
		var out []broadcastPaneItem
		i := 0
		root.each(func(p *pane) {
			i++
			out = append(out, broadcastPaneItem{t: cur, p: p, ord: i})
		})
		return out
	}
	liveStats := func() (liveCount int, allJoined bool) {
		cur := a.activeTabMemo.Get()
		if cur == nil {
			return 0, false
		}
		root := cur.rootSig.Get()
		if root == nil {
			return 0, false
		}
		allJoined = true
		root.each(func(p *pane) {
			ended := p.endedSig.Get()
			member := a.broadcast.Has(p.id)
			if p.term != nil && !ended {
				liveCount++
				if !member {
					allJoined = false
				}
			}
		})
		return liveCount, allJoined && liveCount > 0
	}

	ui.Row().Key("broadcastBar").Style(
		s.Height(34), s.NoShrink(true), s.Padding(0, design.Gap+4), s.Gap(8), s.Align(s.Center),
		s.Background(barBgFn), s.BorderColor(design.ColorHairline), s.BorderWidth(0, 0, 1, 0),
	).Children(func() {
		ui.Icon(design.Icon("radio")).Style(s.FontSize(13), s.TextColor(barAccentFn))
		ui.Text(func() string {
			total, _, _ := statsFn()
			return fmt.Sprintf("广播中 · %d 个窗格", total)
		}).Style(s.FontWeight(600), s.FontSize(design.TextSmall), s.TextColor(s.Palette.Text), s.NoWrap(true), s.NoShrink(true))
		ui.Show(func() bool {
			_, other, _ := statsFn()
			return other > 0
		}, func() {
			ui.Text(func() string {
				_, other, _ := statsFn()
				return fmt.Sprintf("（含其他标签 %d 个）", other)
			}).Style(s.FontSize(design.TextSmall-0.5), s.TextColor(s.Palette.TextMuted), s.NoWrap(true), s.NoShrink(true))
		})

		ui.Show(func() bool {
			cur := a.activeTabMemo.Get()
			return cur != nil && cur.rootSig.Get() != nil
		}, func() {
			ui.ScrollView().Style(s.Direction(s.Horizontal), s.Overflow(s.ScrollX), s.Grow(1), s.MinWidth(0), s.Height(26), s.Align(s.Center), s.Gap(6)).Key("broadcastChipsScroll").
				Scrollbars(false).Children(func() {
				ui.For(currentPanes, func(it broadcastPaneItem) int { return it.p.id }, func(it broadcastPaneItem) {
					memberFn := func() bool { return a.broadcast.Has(it.p.id) }
					disabledFn := func() bool { return it.p.endedSig.Get() && !memberFn() }
					prodFn := func() bool { return it.t.hostSig.Get().Production }
					fgFn := func() s.Color {
						if !memberFn() {
							return s.Palette.TextMuted
						}
						if prodFn() {
							return design.ColorDanger
						}
						return s.Palette.Accent
					}
					bgFn := func() s.Color {
						if !memberFn() {
							return design.ColorCard
						}
						if prodFn() {
							return design.ColorDangerSoft
						}
						return s.Palette.Accent.Alpha(0.16)
					}
					borderFn := func() s.Color {
						if memberFn() {
							return fgFn().Alpha(0.45)
						}
						return design.ColorCardBorder
					}
					chipLabel := fmt.Sprintf("切换广播窗格 %d", it.ord)
					titleFn := func() string {
						h := it.t.hostSig.Get()
						name := it.t.label
						if it.t.local {
							if name == "" {
								name = "本地终端"
							}
						} else if h.Name != "" {
							name = h.Name
						}
						return fmt.Sprintf("#%d %s", it.ord, name)
					}
					tipFn := func() string {
						return fmt.Sprintf("%s（点击加入或移出广播）", titleFn())
					}
					ui.ButtonBase().Key(fmt.Sprintf("bcastChip:%d", it.p.id)).
						Label(chipLabel).
						Tooltip(tipFn).
						Style(
							s.Height(22), s.Padding(0, 8), s.Gap(5), s.Radius(design.RadiusChip), s.Align(s.Center), s.NoShrink(true),
							s.Background(bgFn), s.BorderWidth(1), s.BorderColor(borderFn),
							design.Hover, s.Hover(s.Background(design.ColorHover)),
						).
						Disabled(disabledFn).
						Children(func() {
							ui.Show(memberFn, func() {
								ui.Box().Size(6, 6).Style(s.Radius(3), s.Background(fgFn))
							})
							ui.Text(titleFn).Style(s.FontSize(design.TextSmall-0.5), s.FontWeight(600), s.TextColor(fgFn), s.NoWrap(true))
						}).
						OnClick(func() {
							a.togglePaneBroadcast(it.t, it.p)
						})
				})
			})
			selectLabelFn := func() string {
				if _, all := liveStats(); all {
					return "取消全选本标签"
				}
				return "全选当前窗格"
			}
			ui.ButtonBase().Key("broadcastSelectAll").Label(selectLabelFn).
				Style(
					s.Height(24), s.Padding(0, 8), s.Radius(design.RadiusChip), s.Align(s.Center), s.NoShrink(true),
					s.Background(design.ColorCard), s.BorderWidth(1), s.BorderColor(design.ColorCardBorder),
					design.Hover, s.Hover(s.Background(design.ColorHover)),
				).
				Disabled(func() bool {
					liveCount, _ := liveStats()
					return liveCount == 0
				}).
				Children(func() {
					ui.Text(selectLabelFn).Style(s.FontSize(design.TextSmall), s.FontWeight(500), s.TextColor(s.Palette.Text), s.NoWrap(true))
				}).
				OnClick(func() {
					cur := a.activeTabMemo.Peek()
					liveCount := 0
					allJoined := true
					if cur != nil && cur.root != nil {
						cur.root.each(func(p *pane) {
							if p.term != nil && !p.ended {
								liveCount++
								if !a.broadcast.PeekHas(p.id) {
									allJoined = false
								}
							}
						})
					}
					if allJoined && liveCount > 0 {
						a.leaveAllBroadcastInTab(cur)
					} else {
						a.joinAllBroadcastInTab(cur)
					}
				})
		}, func() {
			ui.Spacer()
		})

		ui.ButtonBase().Key("exitAllBroadcast").Label("退出广播").Tooltip("退出全部广播").
			Style(
				s.Height(24), s.Padding(0, 8), s.Gap(4), s.Radius(design.RadiusChip), s.Align(s.Center), s.NoShrink(true),
				s.Background(exitBgFn), design.Hover, s.Hover(s.Background(exitHoverBg)),
			).
			Children(func() {
				ui.Icon(design.Icon("radio")).Style(s.FontSize(12), s.TextColor(barAccentFn))
				ui.Text("退出广播").Style(s.TextColor(barAccentFn), s.FontWeight(600), s.FontSize(design.TextSmall), s.NoWrap(true))
				ui.Icon(design.Icon("x")).Style(s.FontSize(11), s.TextColor(barAccentFn))
			}).
			OnClick(func() {
				a.clearBroadcast()
				a.toast(ui.Toast{Title: "已关闭广播"})
			})
	})
}

// broadcastDialog 确认把生产环境加入广播。默认按钮是“取消”。
func (a *app) broadcastDialog() {
	ui.DynamicOn(a.broadcastAsk.Get, func(ask *broadcastAsk) {
		if ask == nil || ask.tab == nil || ask.tab.root == nil || (!ask.allInTab && ask.pane == nil) {
			return
		}
		open := ui.NewSignal(true)
		handled := false
		dismiss := func() {
			if handled {
				return
			}
			handled = true
			if a.broadcastAsk.Peek() == ask {
				a.broadcastAsk.Set(nil)
			}
			if a.broadcast.PeekLen() == 0 {
				a.broadcastOn.Set(false)
			}
			a.syncBroadcastSource()
		}
		ui.Watch(open.Get, func(cur, prev bool) {
			if prev && !cur {
				dismiss()
			}
		})
		title := "把生产环境加入广播？"
		message := fmt.Sprintf("%s 是生产环境。加入以后，广播里的输入会同时发到这个窗格。", ask.tab.host.Name)
		confirmText := "加入广播"
		if ask.allInTab {
			title = "把生产环境全部窗格加入广播？"
			message = fmt.Sprintf("%s 是生产环境。确认后，当前标签页里所有可用窗格都会同时收到广播输入。", ask.tab.host.Name)
			confirmText = "全部加入"
		}
		ui.AlertDialog(open, title, message,
			ui.AlertButton{
				Label:       confirmText,
				Destructive: true,
				OnClick: func() {
					handled = true
					if a.broadcastAsk.Peek() == ask {
						a.broadcastAsk.Set(nil)
					}
					if !slices.Contains(a.tabs, ask.tab) || ask.tab.root == nil {
						if a.broadcast.PeekLen() == 0 {
							a.broadcastOn.Set(false)
						}
						a.syncBroadcastSource()
						return
					}
					if ask.allInTab {
						ask.tab.root.each(func(p *pane) {
							if p.term != nil && !p.ended {
								a.addBroadcast(p)
							}
						})
						a.toast(ui.Toast{Title: "已把当前标签页的窗格加入广播"})
						return
					}
					if ask.tab.root.contains(ask.pane) && ask.pane.term != nil && !ask.pane.ended {
						a.addBroadcast(ask.pane)
						a.toast(ui.Toast{Title: "已加入广播"})
						return
					}
					if a.broadcast.PeekLen() == 0 {
						a.broadcastOn.Set(false)
					}
					a.syncBroadcastSource()
				},
			},
			ui.AlertButton{
				Label:   "取消",
				OnClick: dismiss,
			},
		)
	})
}
