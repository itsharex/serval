package main

import (
	"cmp"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"serval/core/hosts"
	"serval/core/vault"
	"serval/design"
	"serval/locales"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// palette 是命令面板的状态。它是连接主机和执行操作的主要入口：两三个按键就能到达任何地方。
type palette struct {
	open           *ui.Signal[bool]
	query          *ui.Signal[string]
	selected       *ui.Signal[int]
	scroll         *ui.ScrollState
	scrollSelected bool
	recentActions  []string
	recentRev      *ui.Signal[int]
}

func (p *palette) init() {
	if p.open != nil {
		return
	}
	p.open = ui.NewSignal(false)
	p.query = ui.NewSignal("")
	p.selected = ui.NewSignal(0)
	p.scroll = ui.NewScrollState()
	p.recentRev = ui.NewSignal(0)
}

func (p *palette) resetFields() {
	p.init()
	p.query.Set("")
	p.selected.Set(0)
	p.scroll.ScrollTo(0, 0)
	p.scrollSelected = false
}

func (p *palette) reset() {
	p.resetFields()
	p.open.Set(false)
}

// paletteItem 是命令面板里的一行。host 为空时是操作。
type paletteItem struct {
	key      string
	section  string
	title    string
	subtitle string
	icon     string
	host     *hosts.Host
	run      func()
}

func (a *app) openPalette() {
	a.pal.resetFields()
	a.pal.open.Set(true)
}

func (a *app) recordPaletteAction(key string) {
	if key == "" {
		return
	}
	next := []string{key}
	for _, k := range a.pal.recentActions {
		if k != key && len(next) < 20 {
			next = append(next, k)
		}
	}
	a.pal.recentActions = next
	a.pal.recentRev.Update(func(n int) int { return n + 1 })
}

// fuzzyScore 判断 query 的字符是否按顺序出现在 text 里，并给出分数；不匹配时返回 -1。
//
// 从开头、单词边界开始的连续匹配分数最高：“web” 把 web-01 排在 my-new-box 前面，
// “db” 把 prod-db 排在 dashboard 前面。只从第一个出现的字符开始贪心匹配会错过更好的起点，
// 所以对首字符的每个出现位置都试一次，取最高分。
func fuzzyScore(query, text string) int {
	query, text = strings.ToLower(query), strings.ToLower(text)
	if query == "" {
		return 0
	}
	first, size := utf8.DecodeRuneInString(query)
	best := -1
	for start := 0; start < len(text); {
		found := strings.IndexRune(text[start:], first)
		if found < 0 {
			break
		}
		if s := scoreFrom(query[size:], text, start+found, first); s > best {
			best = s
		}
		start += found + size
	}
	if best < 0 {
		return -1
	}
	return best - len(text)/16
}

// scoreFrom 从 text 的 position 处开始，贪心匹配剩余的 query。
func scoreFrom(rest, text string, position int, first rune) int {
	bonus := func(position, last int) int {
		switch {
		case position == 0:
			return 8
		case position == last+1:
			return 6
		case strings.ContainsRune("-_. /@:", rune(text[position-1])):
			return 5
		}
		return 1
	}
	score := bonus(position, -2)
	last := position + utf8.RuneLen(first) - 1
	at := last + 1
	for _, want := range rest {
		found := strings.IndexRune(text[at:], want)
		if found < 0 {
			return -1
		}
		position := at + found
		score += bonus(position, last)
		last = position + utf8.RuneLen(want) - 1
		at = last + 1
	}
	return score
}

// parseQuickConnect 解析 user@host[:port] 格式的快速连接目标。
func parseQuickConnect(s string) (user, address string, port int, ok bool) {
	s = strings.TrimSpace(s)
	at := strings.LastIndex(s, "@") // 用户名里也可能有 @，和 hosts.ParseJumpSpec 一致
	if at <= 0 || at == len(s)-1 {
		return "", "", 0, false
	}
	user = s[:at]
	target := s[at+1:]
	if user == "" || target == "" {
		return "", "", 0, false
	}
	if strings.ContainsAny(user, " \t\r\n") || strings.ContainsAny(target, " \t\r\n") {
		return "", "", 0, false
	}
	port = 22
	if host, portStr, err := net.SplitHostPort(target); err == nil {
		if p, err := strconv.Atoi(portStr); err == nil && p > 0 && p <= 65535 {
			return user, host, p, true
		}
		return "", "", 0, false
	}
	if strings.Contains(target, ":") {
		return "", "", 0, false
	}
	return user, target, port, true
}

// paletteItems 返回匹配 query 的条目，主机在前，代码片段其次，操作在后。
func (a *app) paletteItems(query string) []paletteItem {
	type scored struct {
		paletteItem
		score int
	}
	var matched []scored
	if user, addr, port, ok := parseQuickConnect(query); ok {
		target := fmt.Sprintf("%s@%s", user, addr)
		if port != 22 {
			target = fmt.Sprintf("%s:%d", target, port)
		}
		tempHost := hosts.Host{
			ID:      "temp:" + target,
			Name:    target,
			Address: addr,
			Port:    port,
			User:    user,
		}
		matched = append(matched, scored{
			paletteItem: paletteItem{
				key:      "quick:" + target,
				title:    locales.PaletteConnectTo(target),
				subtitle: locales.PaletteQuickConnect(),
				icon:     "terminal",
				host:     &tempHost,
				run:      func() { a.open(tempHost) },
			},
			score: 10000,
		})
	}
	add := func(item paletteItem, haystack string) {
		if s := fuzzyScore(query, haystack); s >= 0 {
			matched = append(matched, scored{item, s})
		}
	}
	for i := range a.hosts {
		h := a.hosts[i]
		add(paletteItem{key: "host:" + h.ID, section: "主机", title: h.Name, subtitle: h.Target(), host: &h, run: func() { a.open(h) }},
			h.Name+" "+h.Target()+" "+strings.Join(h.Tags, " "))
	}
	// 同类内按分数稳定排序。查询为空时最近连接过的主机排在前面（本机记录，不同步），其余保持原有顺序。
	recent := func(it paletteItem) int {
		if it.host == nil {
			return len(a.local.RecentHosts)
		}
		if i := slices.Index(a.local.RecentHosts, it.host.ID); i >= 0 {
			return i
		}
		return len(a.local.RecentHosts)
	}
	slices.SortStableFunc(matched, func(x, y scored) int {
		if c := cmp.Compare(y.score, x.score); c != 0 || query != "" {
			return c
		}
		return cmp.Compare(recent(x.paletteItem), recent(y.paletteItem))
	})

	var actions []scored
	actionWithShortcut := func(icon, title, shortcut string, run func()) {
		if s := fuzzyScore(query, title); s >= 0 {
			actions = append(actions, scored{paletteItem{key: "action:" + title, section: "操作", title: title, subtitle: shortcut, icon: icon, run: run}, s})
		}
	}
	action := func(icon, title string, run func()) {
		actionWithShortcut(icon, title, "", run)
	}
	if t := a.current(); t != nil {
		action("terminal", locales.PaletteDuplicateTab(), func() { a.duplicateTab(t) })
		action("search", locales.PaletteFindInTerminal(), func() { a.openSearch(t) })
		if t.local || t.client != nil {
			action("columns-2", locales.PaletteSplitRight(), func() { a.split(t, false) })
			action("rows-2", locales.ViewSplitDown(), func() { a.split(t, true) })
		}
		if t.root.leaves() > 1 {
			actionWithShortcut("arrow-left", locales.PaletteFocusPrevPane(), shortcutText("⌥←"), func() { a.focusPaneStep(t, -1) })
			actionWithShortcut("arrow-right", locales.PaletteFocusNextPane(), shortcutText("⌥→"), func() { a.focusPaneStep(t, 1) })
		}
		if len(a.tabs) > 1 {
			actionWithShortcut("arrow-left", "左移标签页", shortcutText("⌥["), func() { a.moveTabStep(-1) })
			actionWithShortcut("arrow-right", "右移标签页", shortcutText("⌥]"), func() { a.moveTabStep(1) })
		}
		action("x", locales.PaletteClosePane(), func() { a.closeFocused(t) })
		if len(a.tabs) > 1 {
			action("x", locales.PaletteCloseOtherTabs(), func() { a.closeOtherTabs(t) })
		}
		actionWithShortcut("sparkles", locales.AiAnalyzeOutput(), shortcutText("E"), a.openAIExplainFromActivePane)
	}
	if a.broadcastOn.Peek() {
		action("radio", "关闭广播", a.toggleBroadcast)
	} else {
		action("radio", "广播输入", a.toggleBroadcast)
	}
	if t := a.current(); t != nil && !t.local && t.client != nil {
		action("folder", locales.PaletteToggleFiles(), a.toggleFiles)
	}
	if len(a.hosts) > 0 {
		action("radar", "探测主机连通性", func() { a.probeAllHosts(true) })
	}
	actionWithShortcut("terminal", locales.PaletteNewLocalTerminal(), shortcutText("T"), a.openLocalTerminal)
	action("panel-left", locales.PaletteToggleSidebar(), func() {
		a.sidebarOpen.Update(func(v bool) bool { return !v })
	})
	actionWithShortcut("plus", locales.AddHost(), shortcutText("N"), func() { a.openAdd() })
	action("key-round", locales.ViewKeys(), a.openKeys)
	action("globe", locales.Proxy(), a.openProxies)
	action("code", "代码片段", a.openSnippets)
	action("arrow-left-right", locales.PortForward(), a.openForwards)
	actionWithShortcut("sparkles", "AI Agent：切换右侧面板", shortcutText("I"), a.toggleAI)
	action("sparkles", "AI 行内命令生成", a.openInlineAI)
	action("refresh-cw", "立即同步", func() { a.syncNow(true) })
	action("refresh-cw", "检查更新", func() { a.checkForUpdates(true) })
	actionWithShortcut("settings", locales.PaletteOpenSettings(), shortcutText(","), a.openSettings)
	action("info", "关于 Serval", func() {
		a.openSettings()
		a.switchSettingsTab(settingsTabAbout)
	})
	action("server", locales.KnownHosts(), func() {
		a.openSettings()
		a.settingsPanel.tab.Set(settingsTabSecurity)
	})
	if a.vault != nil && a.vault.State() == vault.Unlocked {
		action("lock", locales.PaletteLockVault(), a.askLockVault)
	}
	action("sun-moon", locales.PaletteAppearanceSystem(), func() { a.setAppearance(appearanceSystem) })
	action("sun-moon", locales.PaletteAppearanceLight(), func() { a.setAppearance(appearanceLight) })
	action("sun-moon", locales.PaletteAppearanceDark(), func() { a.setAppearance(appearanceDark) })
	recentActionRank := func(key string) int {
		if i := slices.Index(a.pal.recentActions, key); i >= 0 {
			return i
		}
		return len(a.pal.recentActions)
	}
	slices.SortStableFunc(actions, func(x, y scored) int {
		if c := cmp.Compare(y.score, x.score); c != 0 || query != "" {
			return c
		}
		return cmp.Compare(recentActionRank(x.key), recentActionRank(y.key))
	})

	// 片段按名称排好再按分数稳定排序：查询为空时按名称，有查询时匹配高的在前，同分仍按名称。
	ordered := a.sortedSnippets()
	snippetHits := make([]scored, 0, len(ordered))
	for i := range ordered {
		s := ordered[i]
		if sc := fuzzyScore(query, s.Name+" "+s.Body); sc >= 0 {
			snippetHits = append(snippetHits, scored{paletteItem{
				key:      "snippet:" + s.ID,
				section:  "片段",
				title:    s.Name,
				subtitle: snippetSubtitle(s.Body),
				icon:     "code",
				run:      func() { a.sendSnippet(s) },
			}, sc})
		}
	}
	slices.SortStableFunc(snippetHits, func(x, y scored) int { return cmp.Compare(y.score, x.score) })

	items := make([]paletteItem, 0, len(matched)+len(snippetHits)+len(actions))
	for _, m := range matched {
		items = append(items, m.paletteItem)
	}
	for _, m := range snippetHits {
		items = append(items, m.paletteItem)
	}
	for _, m := range actions {
		items = append(items, m.paletteItem)
	}
	return items
}

type paletteDisplayEntry struct {
	entryKey   string
	isHeader   bool
	title      string
	subtitle   string
	icon       string
	hasHost    bool
	hostID     string
	distro     string
	production bool
}

func clampPaletteIndex(idx, n int) int {
	if n <= 0 {
		return 0
	}
	return min(max(idx, 0), n-1)
}

func (a *app) paletteDialog() {
	size := ui.Current().Size()
	a.sheet(a.pal.open, 560, 12, a.pal.resetFields, func() {
		itemsMemo := ui.NewMemoFunc(func() []paletteItem {
			q := a.pal.query.Get()
			_ = a.hostsSig.Get()
			_ = a.snippetsSig.Get()
			_ = a.tabsSig.Get()
			_ = a.activeSig.Get()
			_ = a.broadcastOn.Get()
			_ = a.localSig.Get()
			_ = a.vaultLocked.Get()
			_ = a.pal.recentRev.Get()
			return a.paletteItems(q)
		}, nil)

		entriesMemo := ui.NewMemoFunc(func() []paletteDisplayEntry {
			items := itemsMemo.Get()
			entries := make([]paletteDisplayEntry, 0, len(items)+3)
			lastSection := ""
			for _, item := range items {
				if item.section != "" && item.section != lastSection {
					lastSection = item.section
					entries = append(entries, paletteDisplayEntry{
						entryKey: "sec:" + item.section,
						isHeader: true,
						title:    item.section,
					})
				}
				entry := paletteDisplayEntry{
					entryKey: item.key,
					title:    item.title,
					subtitle: item.subtitle,
					icon:     item.icon,
				}
				if item.host != nil {
					entry.hasHost = true
					entry.hostID = item.host.ID
					entry.distro = item.host.Distro
					entry.production = item.host.Production
				}
				entries = append(entries, entry)
			}
			return entries
		}, slices.Equal)

		ui.Watch(a.pal.query.Get, func(_, _ string) {
			a.pal.selected.Set(0)
			a.pal.scroll.ScrollTo(0, 0)
			a.pal.scrollSelected = true
		})
		ui.Watch(func() int { return len(itemsMemo.Get()) }, func(n, _ int) {
			if cur := a.pal.selected.Peek(); cur >= n {
				a.pal.selected.Set(max(0, n-1))
			}
		})

		run := func(item paletteItem) {
			a.pal.open.Set(false)
			a.recordPaletteAction(item.key)
			if item.run != nil {
				item.run()
			}
		}
		runByKey := func(key string) {
			for _, it := range itemsMemo.Peek() {
				if it.key == key {
					run(it)
					return
				}
			}
		}

		ui.Column().Key("paletteBody").Style(style.Gap(8)).Children(func() {
			ui.Row().Style(style.Gap(9), style.Align(style.Center), style.Padding(0, 2)).Children(func() {
				ui.Icon(design.Icon("search")).Style(style.FontSize(16), style.TextColor(style.Palette.TextMuted))
				input := ui.TextInput(a.pal.query).
					Placeholder(locales.PalettePlaceholder()).
					OnSubmit(func() {
						items := itemsMemo.Peek()
						if len(items) == 0 {
							return
						}
						idx := clampPaletteIndex(a.pal.selected.Peek(), len(items))
						run(items[idx])
					})
				move := func(delta int) func() {
					return func() {
						items := itemsMemo.Peek()
						if len(items) > 0 {
							a.pal.scrollSelected = true
							cur := clampPaletteIndex(a.pal.selected.Peek(), len(items))
							a.pal.selected.Set((cur + delta + len(items)) % len(items))
						}
					}
				}
				input.Key("paletteInput").Label(locales.Search()).AutoFocus().
					Style(style.Grow(1), style.FontSize(design.TextHeading), style.BorderWidth(0), style.BorderColor(style.Transparent), style.Background(style.Transparent)).
					OnShortcut(0, ui.KeyDown, move(1)).
					OnShortcut(0, ui.KeyUp, move(-1))
			})
			ui.Divider()
			ui.ScrollView().Key("paletteScroll").TrackScroll(a.pal.scroll).Style(style.MaxHeight(func() float32 {
				if h := size.Get().Height; h > 0 {
					return max(min(h-180, 340), 120)
				}
				return 340
			})).Children(func() {
				ui.Column().Style(style.Gap(1)).Children(func() {
					ui.Show(func() bool { return len(itemsMemo.Get()) == 0 }, func() {
						ui.Text(func() string {
							return locales.PaletteNotFound(a.pal.query.Get())
						}).Style(style.TextColor(style.Palette.TextMuted), style.Padding(10, 8))
					})
					ui.For(entriesMemo, func(e paletteDisplayEntry) string { return e.entryKey }, func(e paletteDisplayEntry) {
						if e.isHeader {
							ui.Text(e.title).Style(
								style.FontSize(design.TextSmall-1), style.FontWeight(600),
								style.TextColor(design.ColorTextFaint), style.Padding(6, 10, 2, 10),
							)
							return
						}
						selectedFn := func() bool {
							items := itemsMemo.Get()
							if len(items) == 0 {
								return false
							}
							idx := clampPaletteIndex(a.pal.selected.Get(), len(items))
							return items[idx].key == e.entryKey
						}
						a.paletteRow(e, selectedFn, func() { runByKey(e.entryKey) })
					})
				})
			})
		})
	})
}

func (a *app) paletteRow(e paletteDisplayEntry, selectedFn func() bool, run func()) {
	row := ui.ButtonBase().Key(e.entryKey).Label(e.title).
		Style(
			style.Height(40), style.Padding(0, 10), style.Gap(10),
			style.Justify(style.Start), style.Align(style.Center), style.Radius(design.RadiusRow),
			design.Hover, style.Hover(style.Background(design.ColorHover)),
		).
		Children(func() {
			ui.Show(selectedFn, func() {
				// 键盘选中的一行用淡淡的强调色，按上下键时高亮跟着滑过去。
				selectionPill("palette", style.Palette.Accent.Alpha(0.12), false)
			})
			if e.hasHost {
				design.DistroCoatView(e.hostID, e.distro, e.production, 22)
			} else {
				ui.Box().Style(style.Width(22), style.Height(22), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
					ui.Icon(design.Icon(e.icon)).Style(style.FontSize(15), style.TextColor(style.Palette.TextMuted))
				})
			}
			ui.Text(e.title).Style(style.FontWeight(500), style.SingleLine(true), style.Ellipsis("…"), style.MinWidth(0), style.Shrink(1))
			if e.subtitle != "" {
				ui.Spacer()
				ui.Text(e.subtitle).Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.MinWidth(0), style.Shrink(1))
			}
		}).
		OnClick(run)

	ui.Watch(selectedFn, func(cur, _ bool) {
		if cur && a.pal.scrollSelected {
			row.ScrollIntoView(ui.ScrollIntoViewOptions{})
			a.pal.scrollSelected = false
		}
	})
}
