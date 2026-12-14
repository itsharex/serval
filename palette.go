package main

import (
	"cmp"
	"fmt"
	"net"
	"runtime"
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
	scope          *ui.Signal[int]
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
	p.scope = ui.NewSignal(0)
	p.scroll = ui.NewScrollState()
	p.recentRev = ui.NewSignal(0)
}

func (p *palette) resetFields() {
	p.init()
	p.query.Set("")
	p.scope.Set(0)
	p.selected.Set(0)
	p.scroll.ScrollTo(0, 0)
	p.scrollSelected = false
}

func (p *palette) reset() {
	p.resetFields()
	p.open.Set(false)
}

// paletteItem 使用稳定键定位目标，同一主机的多个标签也能分别选中。
type paletteItem struct {
	key      string
	section  string
	title    string
	subtitle string
	icon     string
	host     *hosts.Host
	run      func()
	edit     func()
}

func (a *app) openPalette() { a.openPaletteWith("", paletteAll) }

func (a *app) openPaletteWith(query string, scope int) {
	a.pal.resetFields()
	a.pal.query.Set(query)
	a.pal.scope.Set(scope)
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
	// 长度只参与排序，不能把实际命中的结果扣成未匹配。
	return max(0, best-len(text)/16)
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

const (
	paletteAll = iota
	paletteHosts
	paletteSessions
	paletteSnippets
	paletteActions
)

var paletteScopes = [...]string{"全部", "主机", "会话", "片段", "操作"}

// 主机与侧栏共用分组、标签和多词过滤。单个普通关键词仍支持模糊查找。
func paletteHostScore(h hosts.Host, query string, terms []string) int {
	if len(terms) == 0 {
		return 0
	}
	if len(terms) > 1 || strings.HasPrefix(terms[0], "#") {
		if matchesHostTerms(h, terms) {
			return 1
		}
		return -1
	}
	return fuzzyScore(query, h.Name+" "+h.Target()+" "+h.Group+" "+strings.Join(h.Tags, " "))
}

// 空查询优先展示最近主机，随后按会话、片段和操作分组。
func (a *app) paletteItems(query string) []paletteItem {
	type scored struct {
		paletteItem
		score int
	}
	query = strings.TrimSpace(query)
	terms := strings.Fields(strings.ToLower(query))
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
				section:  "主机",
				title:    locales.PaletteConnectTo(target),
				subtitle: locales.PaletteQuickConnect(),
				icon:     "terminal",
				host:     &tempHost,
				run:      func() { a.open(tempHost) },
			},
			score: 10000,
		})
	}
	for i := range a.hosts {
		h := a.hosts[i]
		if score := paletteHostScore(h, query, terms); score >= 0 {
			item := paletteItem{
				key: "host:" + h.ID, section: "主机", title: h.Name, subtitle: h.Target(), host: &h,
				run: func() { a.open(h) }, edit: func() { a.openEdit(h) },
			}
			matched = append(matched, scored{item, score})
		}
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
		actionWithShortcut("search", locales.PaletteFindInTerminal(), shortcutText("F"), func() { a.openSearch(t) })
		if t.local || t.client != nil {
			actionWithShortcut("columns-2", locales.PaletteSplitRight(), shortcutText("D"), func() { a.split(t, false) })
			actionWithShortcut("rows-2", locales.ViewSplitDown(), shortcutText("⌥D"), func() { a.split(t, true) })
		}
		if t.root.leaves() > 1 {
			actionWithShortcut("arrow-left", locales.PaletteFocusPrevPane(), shortcutText("⌥←"), func() { a.focusPaneStep(t, -1) })
			actionWithShortcut("arrow-right", locales.PaletteFocusNextPane(), shortcutText("⌥→"), func() { a.focusPaneStep(t, 1) })
		}
		if len(a.tabs) > 1 {
			actionWithShortcut("arrow-left", "左移标签页", shortcutText("⌥["), func() { a.moveTabStep(-1) })
			actionWithShortcut("arrow-right", "右移标签页", shortcutText("⌥]"), func() { a.moveTabStep(1) })
		}
		actionWithShortcut("x", locales.PaletteClosePane(), shortcutText("W"), func() { a.closeFocused(t) })
		if len(a.tabs) > 1 {
			action("x", locales.PaletteCloseOtherTabs(), func() { a.closeOtherTabs(t) })
		}
		actionWithShortcut("sparkles", locales.AiAnalyzeOutput(), shortcutText("E"), a.openAIExplainFromActivePane)
	}
	if a.broadcastOn.Peek() {
		action("radio", "关闭广播", a.toggleBroadcast)
	} else if t := a.current(); t != nil && t.focus != nil && !t.focus.ended {
		action("radio", "广播输入", a.toggleBroadcast)
	}
	if t := a.current(); t != nil && !t.local && t.client != nil {
		actionWithShortcut("folder", locales.PaletteToggleFiles(), shortcutText("J"), a.toggleFiles)
	}
	if len(a.hosts) > 0 {
		action("radar", "探测主机连通性", func() { a.probeAllHosts(true) })
	}
	actionWithShortcut("terminal", locales.PaletteNewLocalTerminal(), shortcutText("T"), a.openLocalTerminal)
	actionWithShortcut("panel-left", locales.PaletteToggleSidebar(), shortcutText("\\"), a.toggleSidebar)
	actionWithShortcut("plus", locales.AddHost(), shortcutText("N"), func() { a.openAdd() })
	action("key-round", locales.ViewKeys(), a.openKeys)
	action("globe", locales.Proxy(), a.openProxies)
	action("code", "代码片段", a.openSnippets)
	action("arrow-left-right", locales.PortForward(), a.openForwards)
	actionWithShortcut("sparkles", "AI Agent：切换右侧面板", shortcutText("I"), a.toggleAI)
	if a.current() != nil {
		_, shortcut := inlineAIShortcut(runtime.GOOS)
		actionWithShortcut("sparkles", "AI 行内命令生成", shortcut, a.openInlineAI)
	}
	action("refresh-cw", "立即同步", func() { a.syncNow(true) })
	action("refresh-cw", "检查更新", func() { a.checkForUpdates(true) })
	actionWithShortcut("settings", locales.PaletteOpenSettings(), shortcutText(","), a.openSettings)
	for _, dest := range []struct {
		title string
		tab   settingsTab
	}{
		{"安全设置", settingsTabSecurity}, {"终端设置", settingsTabTerminal}, {"同步设置", settingsTabSync}, {"AI 设置", settingsTabAI},
	} {
		action("settings", dest.title, func() {
			a.openSettingsAt(dest.tab, false)
		})
	}
	action("info", "关于 Serval", func() {
		a.openSettingsAt(settingsTabAbout, false)
	})
	action("server", locales.KnownHosts(), func() {
		a.openSettingsAt(settingsTabSecurity, true)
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
				edit:     func() { a.openSnippets(); a.editSnippet(s) },
			}, sc})
		}
	}
	slices.SortStableFunc(snippetHits, func(x, y scored) int { return cmp.Compare(y.score, x.score) })

	items := make([]paletteItem, 0, len(matched)+len(a.tabs)+len(snippetHits)+len(actions))
	for _, m := range matched {
		items = append(items, m.paletteItem)
	}
	// 标签编号与顶部标签栏一致，切换按标签身份执行，不会重新拨号。
	ordinals := make(map[string]int)
	for i, t := range a.tabs {
		title := tabLabel(t)
		ordinals[title]++
		title = numberedTabTitle(title, ordinals[title])
		sessionHost := t.host
		sessionHost.Name = title
		if paletteHostScore(sessionHost, query, terms) < 0 {
			continue
		}
		subtitle := fmt.Sprintf("第 %d 个标签", i+1)
		if t == a.current() {
			subtitle = "当前标签"
		}
		if !t.local {
			subtitle += " · " + t.host.Target()
		}
		items = append(items, paletteItem{key: fmt.Sprintf("paletteSession:%d", t.id), section: "会话", title: title, subtitle: subtitle, icon: "terminal", run: func() {
			a.activateTab(t)
		}})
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
	group      string
}

func clampPaletteIndex(idx, n int) int {
	if n <= 0 {
		return 0
	}
	return min(max(idx, 0), n-1)
}

func (a *app) paletteDialog() {
	size := ui.Current().Size()
	// 结果少时向上收起底部，搜索框和分类栏固定在原位，连续输入不会使点击目标跳动。
	const width = 610
	a.sheetStyled(a.pal.open, []style.Attr{
		style.Position(style.Absolute), style.Width(width), style.Padding(18),
		style.Left(func() float32 { return max(16, (size.Get().Width-width)/2) }),
		style.Top(func() float32 { return max(16, (size.Get().Height-520)/2) }),
	}, a.pal.resetFields, func() {
		scope := a.pal.scope
		allItems := ui.NewMemoFunc(func() []paletteItem {
			q := a.pal.query.Get()
			_ = a.hostsSig.Get()
			_ = a.snippetsSig.Get()
			for _, t := range a.tabsSig.Get() {
				_ = t.hostSig.Get()
			}
			_ = a.activeSig.Get()
			_ = a.broadcastOn.Get()
			_ = a.localSig.Get()
			_ = a.vaultLocked.Get()
			_ = a.pal.recentRev.Get()
			return a.paletteItems(q)
		}, nil)

		itemsMemo := ui.NewMemoFunc(func() []paletteItem {
			items, idx := allItems.Get(), scope.Get()
			if idx == paletteAll {
				return items
			}
			var out []paletteItem
			for _, item := range items {
				if item.section == paletteScopes[idx] {
					out = append(out, item)
				}
			}
			return out
		}, nil)
		entriesMemo := ui.NewMemoFunc(func() []paletteDisplayEntry {
			items := itemsMemo.Get()
			entries := make([]paletteDisplayEntry, 0, len(items)+3)
			lastSection := ""
			for _, item := range items {
				if scope.Get() == paletteAll && item.section != "" && item.section != lastSection {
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
					entry.group = item.host.Group
				}
				entries = append(entries, entry)
			}
			return entries
		}, slices.Equal)

		resetSelection := func() {
			a.pal.scrollSelected = false
			a.pal.selected.Set(0)
			a.pal.scroll.ScrollTo(0, 0)
		}
		ui.Watch(a.pal.query.Get, func(_, _ string) { resetSelection() })
		ui.Watch(scope.Get, func(_, _ int) { resetSelection() })
		ui.Watch(func() int { return len(itemsMemo.Get()) }, func(n, _ int) {
			if cur := a.pal.selected.Peek(); cur >= n {
				a.pal.selected.Set(max(0, n-1))
			}
		})

		run := func(item paletteItem) {
			a.pal.open.Set(false)
			if item.section == "操作" {
				a.recordPaletteAction(item.key)
			}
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

		selected := func() paletteItem {
			items := itemsMemo.Get()
			if len(items) == 0 {
				return paletteItem{}
			}
			return items[clampPaletteIndex(a.pal.selected.Get(), len(items))]
		}
		editSelected := func() {
			if edit := ui.Untrack(selected).edit; edit != nil {
				a.pal.open.Set(false)
				edit()
			}
		}
		ui.Column().Key("paletteBody").Style(style.Gap(10)).Children(func() {
			input := ui.SearchField(a.pal.query).
				Placeholder(func() string {
					switch scope.Get() {
					case paletteHosts:
						return "搜索主机、分组、#标签，或输入 user@host:port"
					case paletteSessions:
						return "查找已打开的标签页"
					case paletteSnippets:
						return "搜索片段名称或内容"
					case paletteActions:
						return "查找命令和设置"
					default:
						return "搜索主机、会话、片段和操作，或输入 user@host:port"
					}
				}).
				OnSubmit(func() {
					if item := ui.Untrack(selected); item.run != nil {
						run(item)
					}
				})
			move := func(delta int) {
				items := itemsMemo.Peek()
				if len(items) > 0 {
					a.pal.scrollSelected = true
					cur := clampPaletteIndex(a.pal.selected.Peek(), len(items))
					a.pal.selected.Set((cur + delta + len(items)) % len(items))
				}
			}
			input.OnTextKey(func(k ui.TextKey) bool {
				if k.Mods != 0 {
					return false
				}
				switch k.Key {
				case ui.KeyDown:
					move(1)
				case ui.KeyUp:
					move(-1)
				default:
					return false
				}
				return true
			}).Key("paletteInput").Label(locales.Search()).AutoFocus().
				Style(style.Height(38), style.FontSize(design.TextHeading)).
				OnShortcut(chromeShortcut(), ui.KeyE, editSelected)
			scopes := configChoice(scope, paletteScopes[:]...)
			scopes.Key("paletteScope").Label("搜索范围").OnChange(func() { input.Focus() })
			for i, key := range []ui.Key{ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5} {
				scopes.Choice(i).Tooltip(paletteScopes[i] + "（" + shortcutText(strconv.Itoa(i+1)) + "）")
				input.OnShortcut(chromeShortcut(), key, func() { scope.Set(i) })
			}
			panelScroll().Key("paletteScroll").TrackScroll(a.pal.scroll).Style(style.MinHeight(68), style.MaxHeight(func() float32 {
				if h := size.Get().Height; h > 0 {
					return max(min(h-210, 340), 120)
				}
				return 340
			})).Children(func() {
				ui.Column().Style(style.Gap(1)).Children(func() {
					ui.Show(func() bool { return len(itemsMemo.Get()) == 0 }, func() {
						ui.Text(func() string {
							if scope.Get() == paletteSessions && len(a.tabsSig.Get()) == 0 {
								return "暂无打开的会话"
							}
							if scope.Get() == paletteSnippets && len(a.snippetsSig.Get()) == 0 {
								return "尚未保存代码片段"
							}
							if a.pal.query.Get() == "" {
								return "没有可用的" + paletteScopes[scope.Get()]
							}
							return locales.PaletteNotFound(a.pal.query.Get())
						}).Style(style.TextColor(style.Palette.TextMuted), style.Padding(10, 8), style.MaxLines(2), style.Ellipsis("…"))
					})
					ui.For(entriesMemo, func(e paletteDisplayEntry) string { return e.entryKey }, func(e paletteDisplayEntry) {
						if e.isHeader {
							ui.Text(e.title).Style(
								style.FontSize(design.TextSmall-1), style.FontWeight(600),
								style.TextColor(design.ColorTextFaint), style.Padding(6, 10, 2, 10),
							)
							return
						}
						selectedFn := func() bool { return selected().key == e.entryKey }
						a.paletteRow(e, selectedFn, func() { runByKey(e.entryKey) })
					})
				})
			})
			ui.Divider()
			ui.Row().Style(style.Height(26), style.Gap(10), style.Align(style.Center)).Children(func() {
				ui.Text(func() string { return fmt.Sprintf("%d 项", len(itemsMemo.Get())) }).Style(design.TextMutedStyle, design.TextSmallStyle)
				ui.Show(func() bool { return selected().edit != nil }, func() {
					design.Button("编辑  "+shortcutText("E")).Key("paletteEdit").Tooltip("编辑所选主机或片段（"+shortcutText("E")+"）").Style(style.Height(24), style.PaddingX(10)).OnClick(editSelected)
				})
				ui.Spacer()
				ui.Show(func() bool { return len(itemsMemo.Get()) > 1 }, func() {
					ui.Text("↑ ↓  选择").Style(design.TextSmallStyle, design.TextMutedStyle)
				})
				ui.Text(func() string {
					item := selected()
					if item.run == nil {
						return ""
					}
					switch item.section {
					case "会话":
						return "↵  切换标签"
					case "主机":
						if a.hasTabForHost(item.host.ID) {
							return "↵  切换会话"
						}
						return "↵  连接"
					case "片段":
						t := a.activeTabMemo.Get()
						if t == nil || t.focusSig.Get() == nil || t.focusSig.Get().endedSig.Get() {
							return "发送前请先打开终端"
						}
						return "↵  发送到 " + tabLabel(t)
					}
					return "↵  执行"
				}).Style(design.TextSmallStyle, style.FontWeight(600), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…"))
				ui.Text(func() string {
					if a.pal.query.Get() != "" {
						return "Esc  清空"
					}
					return "Esc  关闭"
				}).Style(design.TextSmallStyle, design.TextMutedStyle, style.NoShrink(true))
			})
		})
	})
}

func (a *app) paletteRow(e paletteDisplayEntry, selectedFn func() bool, run func()) {
	row := ui.ButtonBase().Key(e.entryKey).Label(e.title).AccessSelected(selectedFn).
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
			ui.Text(e.title).Style(style.FontWeight(500), style.SingleLine(true), style.Ellipsis("…"), style.MinWidth(0), style.Shrink(1)).TooltipTruncated()
			if e.group != "" {
				ui.Text(e.group).Style(design.TextSmallStyle, design.TextMutedStyle, style.MaxWidth(110), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…"), style.Padding(2, 6), style.Radius(6), style.Background(design.ColorChip)).TooltipTruncated()
			}
			if e.subtitle != "" {
				ui.Spacer()
				ui.Text(e.subtitle).Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.MinWidth(0), style.Shrink(1)).TooltipTruncated()
			}
		}).
		OnClick(run)

	ui.Watch(selectedFn, func(cur, _ bool) {
		if cur && a.pal.scrollSelected {
			row.ScrollIntoView(ui.ScrollIntoViewOptions{NearestContainer: true})
			a.pal.scrollSelected = false
		}
	})
}
