package main

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"serval/core/vault"
	"serval/design"
	"serval/locales"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// snippet 是一条代码片段。正文里的 {{name}} 在发送时填写，值不入库。
// name 只认英文字母、数字和下划线，避免把普通文字里的花括号当成变量。
type snippet struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Body string `json:"body"`
}

// snippetVarPattern 匹配 {{name}} 或 {{name=默认值}}，变量名侧允许空白。
var snippetVarPattern = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]*)(?:\s*=([^}]*))?\s*\}\}`)

// snippetVars 按出现顺序返回变量名以及每个变量的默认值（同名变量保留第一次出现的非空默认值）。
func snippetVars(body string) ([]string, map[string]string) {
	seen := map[string]bool{}
	defaults := map[string]string{}
	var names []string
	for _, m := range snippetVarPattern.FindAllStringSubmatch(body, -1) {
		name := m[1]
		if def := strings.TrimSpace(m[2]); def != "" {
			if _, has := defaults[name]; !has {
				defaults[name] = def
			}
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	return names, defaults
}

// snippetVarNames 按出现顺序返回变量名，同名只留第一次。
func snippetVarNames(body string) []string {
	names, _ := snippetVars(body)
	return names
}

// expandSnippet 把 {{name}} 换成 values 里的值。缺任何一个变量就失败，不发送半截内容。
// 替换只做一轮：填进去的文字里再出现 {{…}} 也原样保留。对不上的花括号原样保留。
func expandSnippet(body string, values map[string]string) (string, error) {
	missing := ""
	out := snippetVarPattern.ReplaceAllStringFunc(body, func(match string) string {
		name := snippetVarPattern.FindStringSubmatch(match)[1]
		value, ok := values[name]
		if !ok {
			if missing == "" {
				missing = name
			}
			return match
		}
		return value
	})
	if missing != "" {
		return "", fmt.Errorf("请先填写变量 %s。", missing)
	}
	return out, nil
}

func normalizeNewlines(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

// snippetLineCount 是正文的行数。末尾的换行不算额外的空行。
func snippetLineCount(body string) int {
	if body == "" {
		return 0
	}
	n := strings.Count(body, "\n") + 1
	if strings.HasSuffix(body, "\n") {
		n--
	}
	if n < 1 {
		return 1
	}
	return n
}

func snippetIsMultiline(body string) bool { return snippetLineCount(body) > 1 }

// snippetSubtitle 取第一行，超过 42 个字时截断，给命令面板和列表做副标题。
func snippetSubtitle(body string) string {
	line, _, _ := strings.Cut(body, "\n")
	line = strings.TrimSpace(line)
	const max = 42
	if utf8.RuneCountInString(line) <= max {
		return line
	}
	r := []rune(line)
	return string(r[:max-1]) + "…"
}

func snippetPreview(body string, max int) string {
	r := []rune(body)
	if len(r) <= max {
		return body
	}
	return string(r[:max]) + "…"
}

// snippetPanel 是代码片段的管理面板，也暂存“填写变量”和“多行确认”这两步。
type snippetPanel struct {
	open     *ui.Signal[bool]
	filter   *ui.Signal[string]
	editing  *ui.Signal[bool]
	id       *ui.Signal[string]
	name     *ui.Signal[string]
	body     *ui.Signal[string]
	err      *ui.Signal[string]
	deleting *ui.Signal[*snippet]

	// filling 为真时面板改成填写变量。fillOnly 表示面板是为了填写才打开的，取消后关掉。
	filling  *ui.Signal[bool]
	fillOnly bool
	vars     *ui.Signal[[]string]
	values   []*ui.Signal[string]
	pending  string

	// confirming 为真时弹出多行确认。确认可以发生在面板已经关上之后，所以和 open 分开。
	confirming  *ui.Signal[bool]
	confirmBody string
}

func (p *snippetPanel) init() {
	if p.open != nil {
		return
	}
	p.open = ui.NewSignal(false)
	p.filter = ui.NewSignal("")
	p.editing = ui.NewSignal(false)
	p.id = ui.NewSignal("")
	p.name = ui.NewSignal("")
	p.body = ui.NewSignal("")
	p.err = ui.NewSignal("")
	p.deleting = ui.NewSignalFunc[*snippet](nil, func(x, y *snippet) bool { return x == y })
	p.filling = ui.NewSignal(false)
	p.vars = ui.NewSignalFunc[[]string](nil, slices.Equal)
	p.confirming = ui.NewSignal(false)
}

// resetDialogFields 清空弹窗自身的编辑和输入状态，但保留 confirming/confirmBody（可能刚点发送并关窗）。
func (p *snippetPanel) resetDialogFields() {
	p.init()
	p.filter.Set("")
	p.editing.Set(false)
	p.id.Set("")
	p.name.Set("")
	p.body.Set("")
	p.err.Set("")
	p.filling.Set(false)
	p.fillOnly = false
	p.vars.Set(nil)
	p.values = nil
	p.pending = ""
}

func (p *snippetPanel) reset() {
	p.resetDialogFields()
	p.open.Set(false)
	p.deleting.Set(nil)
	p.confirming.Set(false)
	p.confirmBody = ""
}

func (a *app) openSnippets() {
	a.snippetPanel.resetDialogFields()
	a.snippetPanel.open.Set(true)
}

func (a *app) startAddSnippet() {
	p := &a.snippetPanel
	p.editing.Set(true)
	p.filling.Set(false)
	p.id.Set("")
	p.name.Set("")
	p.body.Set("")
	p.err.Set("")
}

func (a *app) editSnippet(s snippet) {
	p := &a.snippetPanel
	p.editing.Set(true)
	p.filling.Set(false)
	p.id.Set(s.ID)
	p.name.Set(s.Name)
	p.body.Set(s.Body)
	p.err.Set("")
}

func (a *app) closeSnippetEdit() {
	p := &a.snippetPanel
	p.editing.Set(false)
	p.filling.Set(false)
	p.id.Set("")
	p.name.Set("")
	p.body.Set("")
	p.err.Set("")
	p.vars.Set(nil)
	p.values = nil
	p.pending = ""
	p.fillOnly = false
}

func (a *app) sortedSnippets() []snippet {
	out := slices.Clone(a.snippets)
	slices.SortFunc(out, func(x, y snippet) int {
		return cmp.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name))
	})
	return out
}

func (a *app) snippetByID(id string) (snippet, bool) {
	i := slices.IndexFunc(a.snippets, func(s snippet) bool { return s.ID == id })
	if i < 0 || id == "" {
		return snippet{}, false
	}
	return a.snippets[i], true
}

func (a *app) snippetNameTaken(name, exceptID string) bool {
	return slices.ContainsFunc(a.snippets, func(s snippet) bool {
		return s.Name == name && s.ID != exceptID
	})
}

// saveSnippet 校验并保存片段。正文里经常有口令或令牌，没法可靠区分，所以一律先要求保险库已加密。
func (a *app) saveSnippet() {
	p := &a.snippetPanel
	name := strings.TrimSpace(p.name.Peek())
	body := normalizeNewlines(p.body.Peek())
	if name == "" {
		p.err.Set("请填写名称。")
		return
	}
	if strings.TrimSpace(body) == "" {
		p.err.Set("请填写要发送的内容。")
		return
	}
	id := p.id.Peek()
	if a.snippetNameTaken(name, id) {
		p.err.Set(fmt.Sprintf("已经有一个叫 %s 的代码片段，请换一个名称。", name))
		return
	}
	s := snippet{ID: id, Name: name, Body: body}
	if s.ID == "" {
		s.ID = vault.NewID()
		p.id.Set(s.ID) // 设置主密码后重试时沿用同一个 ID
	}
	if a.vault.State() == vault.Unprotected {
		a.requireProtection(a.saveSnippet)
		return
	}
	if err := a.apply(snippetChange(s)); err != nil {
		p.err.Set(err.Error())
		return
	}
	a.toast(ui.Toast{Title: "已保存片段 " + name})
	a.closeSnippetEdit()
}

func (a *app) deleteSnippet(s snippet) {
	if err := a.apply(vault.Change{ID: s.ID, Delete: true}); err != nil {
		a.snippetPanel.err.Set(err.Error())
		return
	}
	if a.snippetPanel.id.Peek() == s.ID {
		a.closeSnippetEdit()
	}
	a.toast(ui.Toast{Title: "已删除片段 " + s.Name})
}

// beginSend 开始把正文发到当前终端：有变量先填写，多行再确认，单行直接发送。
func (a *app) beginSend(body string) {
	body = normalizeNewlines(body)
	if strings.TrimSpace(body) == "" {
		a.toast(ui.Toast{Title: "这段代码是空的。"})
		return
	}
	names, defaults := snippetVars(body)
	if len(names) == 0 {
		a.confirmOrSend(body)
		return
	}
	p := &a.snippetPanel
	p.init()
	fillOnly := !p.open.Peek()
	p.fillOnly = fillOnly
	p.pending = body
	p.err.Set("")
	p.values = make([]*ui.Signal[string], len(names))
	for i, name := range names {
		p.values[i] = ui.NewSignal(defaults[name])
	}
	p.vars.Set(names)
	p.filling.Set(true)
	p.open.Set(true)
}

func (a *app) sendSnippet(s snippet) { a.beginSend(s.Body) }

func (a *app) cancelSnippetFill() {
	p := &a.snippetPanel
	fillOnly := p.fillOnly
	p.filling.Set(false)
	p.fillOnly = false
	p.vars.Set(nil)
	p.values = nil
	p.pending = ""
	p.err.Set("")
	if fillOnly {
		p.open.Set(false)
	}
}

func (a *app) submitSnippetFill() {
	p := &a.snippetPanel
	vars := p.vars.Peek()
	values := make(map[string]string, len(vars))
	for i, name := range vars {
		if i < len(p.values) && p.values[i] != nil {
			values[name] = p.values[i].Peek()
		}
	}
	body, err := expandSnippet(p.pending, values)
	if err != nil {
		p.err.Set(err.Error())
		return
	}
	fillOnly := p.fillOnly
	p.filling.Set(false)
	p.fillOnly = false
	p.vars.Set(nil)
	p.values = nil
	p.pending = ""
	p.err.Set("")
	if fillOnly {
		p.open.Set(false)
	}
	a.confirmOrSend(body)
}

// confirmOrSend 在多行时先确认。默认按钮是取消，避免回车就把一整段打进终端。
func (a *app) confirmOrSend(body string) {
	if snippetIsMultiline(body) {
		a.snippetPanel.confirmBody = body
		a.snippetPanel.confirming.Set(true)
		return
	}
	a.sendToFocused(body)
}

// sendToFocused 把正文写进当前窗格，末尾没有换行就补一个，让最后一行被执行。
// 没有终端时只说明原因，不把正文放进提示。
func (a *app) sendToFocused(body string) {
	body = normalizeNewlines(body)
	t := a.current()
	if t == nil || t.focus == nil || t.focus.term == nil || t.focus.ended {
		a.toast(ui.Toast{Title: "先打开一个终端，再发送代码片段。"})
		return
	}
	if !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	t.focus.term.Send([]byte(body))
	a.toast(ui.Toast{Title: "已发送到当前终端"})
}

const (
	snippetPageList = iota
	snippetPageEdit
	snippetPageFill
)

// snippetsDialog 渲染片段面板、删除确认和多行确认。设置主密码时面板让位，正在编辑的内容保留。
func (a *app) snippetsDialog() {
	p := &a.snippetPanel
	pageFn := func() int {
		switch {
		case p.filling.Get():
			return snippetPageFill
		case p.editing.Get():
			return snippetPageEdit
		default:
			return snippetPageList
		}
	}
	a.sheet(p.open, 520, 22, p.resetDialogFields, func() {
		ui.DynamicOn(pageFn, func(page int) {
			switch page {
			case snippetPageFill:
				a.snippetFillPage()
			case snippetPageEdit:
				a.snippetEditPage()
			default:
				a.snippetListPage()
			}
		})
	})
	a.snippetDeleteDialog()
	a.snippetConfirmDialog()
}

func (a *app) snippetListPage() {
	p := &a.snippetPanel
	filteredMemo := ui.NewMemoFunc(func() []snippet {
		_ = a.snippetsSig.Get()
		q := strings.ToLower(strings.TrimSpace(p.filter.Get()))
		ordered := a.sortedSnippets()
		if q == "" {
			return ordered
		}
		filtered := make([]snippet, 0, len(ordered))
		for _, s := range ordered {
			if strings.Contains(strings.ToLower(s.Name), q) || strings.Contains(strings.ToLower(s.Body), q) {
				filtered = append(filtered, s)
			}
		}
		return filtered
	}, slices.Equal)

	listSheet(listSheetConfig{
		title:      "代码片段",
		addKey:     "snippetAdd",
		addLabel:   "新建片段",
		onAdd:      a.startAddSnippet,
		empty:      func() bool { return len(a.snippetsSig.Get()) == 0 },
		emptyTitle: "还没有代码片段",
		emptyBody:  "把常用命令存下来，之后在命令面板里搜索，发到当前终端。",
		topContent: func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.TextInput(p.filter).Placeholder(locales.SnippetSearchPlaceholder()).
					Key("snippetFilter").Label(locales.SnippetSearchLabel()).Style(style.Grow(1))
				ui.Show(func() bool { return p.filter.Get() != "" }, func() {
					ui.Button(locales.SnippetClearFilter()).Key("snippetFilterClear").Style(style.Height(28)).OnClick(func() {
						p.filter.Set("")
					})
				})
			})
			ui.Show(func() bool { return len(filteredMemo.Get()) == 0 }, func() {
				ui.Text(locales.SnippetNoMatches()).Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted), style.Padding(12, 4))
			})
		},
		scrollKey: "snippetsListScroll",
		maxHCap:   340,
		renderRows: func() {
			ui.For(filteredMemo, func(s snippet) string { return s.ID }, func(s snippet) {
				a.snippetRow(s)
			})
		},
		errText:    p.err,
		closeKey:   "snippetClose",
		closeLabel: "完成",
		onClose:    p.reset,
	})
}

func (a *app) snippetRow(s snippet) {
	canSendFn := func() bool {
		cur := a.activeTabMemo.Get()
		if cur == nil {
			return false
		}
		f := cur.focusSig.Get()
		return f != nil && f.term != nil && !f.endedSig.Get()
	}
	menu := func(m *ui.Menu) {
		styleGlassMenu(m)
		cur := a.current()
		canSend := cur != nil && cur.focus != nil && cur.focus.term != nil && !cur.focus.ended
		m.Item("编辑").OnClick(func() { a.editSnippet(s) })
		m.Item("发送到当前终端").Disabled(!canSend).OnClick(func() { a.sendSnippet(s) })
		m.Separator()
		m.Item("删除").Danger().OnClick(func() {
			del := s
			a.snippetPanel.deleting.Set(&del)
		})
	}
	ui.Row().Key("snippetline:"+s.ID).Style(
		style.Align(style.Center), style.Gap(6), style.Padding(0, 4, 0, 0), style.Radius(design.RadiusRow),
		design.Hover, style.Hover(style.Background(design.ColorHover)),
	).Children(func() {
		ui.ButtonBase().Key("snippet:"+s.ID).Label(s.Name).
			Style(style.Grow(1), style.MinWidth(0), style.Padding(8, 10), style.Gap(10), style.Justify(style.Start), style.Align(style.Center)).
			Children(func() {
				ui.Icon(design.Icon("code")).Style(style.FontSize(16), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
					ui.Text(s.Name).Style(style.FontWeight(500), style.SingleLine(true), style.Ellipsis("…"))
					if sub := snippetSubtitle(s.Body); sub != "" {
						ui.Text(sub).Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"))
					}
				})
			}).OnClick(func() { a.editSnippet(s) }).PopoverMenu(menu)
		ui.Button("执行").Key("snippetSendRow:" + s.ID).Label("发送片段 " + s.Name).
			Tooltip("发送到当前终端").
			Disabled(func() bool { return !canSendFn() }).
			OnClick(func() { a.sendSnippet(s) })
		ui.ButtonBase().Key("snippetMore:"+s.ID).Label("片段更多 "+s.Name).Tooltip("更多操作").
			Style(
				style.Width(26), style.Height(26), style.Align(style.Center), style.Justify(style.Center), style.Radius(6), style.NoShrink(true),
				design.Hover, style.Hover(style.Background(design.ColorHover)),
			).
			Children(func() {
				ui.Icon(design.Icon("ellipsis")).Style(style.FontSize(14), style.TextColor(style.Palette.TextMuted))
			}).PopoverMenuButton(menu, menuButtonOptions())
	})
}

func (a *app) snippetEditPage() {
	p := &a.snippetPanel
	savedFn := func() bool {
		id := p.id.Get()
		_ = a.snippetsSig.Get()
		_, saved := a.snippetByID(id)
		return saved
	}
	titleFn := func() string {
		if savedFn() {
			return "编辑片段"
		}
		return "新建片段"
	}
	ui.Column().Style(style.Gap(12)).Children(func() {
		ui.Text(titleFn).Style(style.FontSize(design.TextHeading), style.FontWeight(600))
		ui.Field("名称", func() {
			ui.TextInput(p.name).Placeholder("例如 查看磁盘").OnSubmit(a.saveSnippet).Key("snippetName").AutoFocus()
		})
		ui.Field("内容", func() {
			ui.TextArea(p.body).
				Placeholder("要发送的命令。变量可写成 {{name}} 或 {{name=默认值}}，发送时再确认。").
				Key("snippetBody").
				Style(style.Height(120), style.Font(design.FontTerminal), style.FontSize(design.TextSmall))
		}).Description("变量名用英文字母、数字和下划线，支持 {{name=默认值}}。多行内容发送前会再确认一次。")
		ui.Show(func() bool { return p.err.Get() != "" }, func() {
			ui.Text(p.err).Key("snippetError").Style(style.TextColor(style.Palette.Danger))
		})
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Show(savedFn, func() {
				ui.Button("删除片段").Key("snippetDelete").OnClick(func() {
					if s, ok := a.snippetByID(p.id.Peek()); ok {
						p.deleting.Set(&s)
					}
				})
			})
			ui.Spacer()
			ui.Button("返回").Key("snippetBack").OnClick(a.closeSnippetEdit)
			ui.Button("发送到当前窗格").Key("snippetSend").OnClick(func() { a.beginSend(p.body.Peek()) })
			ui.PrimaryButton("保存片段").Key("snippetSave").OnClick(a.saveSnippet)
		})
	})
}

type snippetVarItem struct {
	name  string
	index int
	value *ui.Signal[string]
}

func (a *app) snippetFillPage() {
	c := ui.Current()
	p := &a.snippetPanel
	size := c.Size()
	maxBodyH := func() float32 {
		return max(min(size.Get().Height-240, 380), 120)
	}
	varItemsFn := func() []snippetVarItem {
		vars := p.vars.Get()
		items := make([]snippetVarItem, 0, len(vars))
		for i, name := range vars {
			var val *ui.Signal[string]
			if i < len(p.values) {
				val = p.values[i]
			}
			if val == nil {
				val = ui.NewSignal("")
			}
			items = append(items, snippetVarItem{name: name, index: i, value: val})
		}
		return items
	}
	ui.Column().Style(style.Gap(12)).Children(func() {
		ui.Text("填写变量").Style(style.FontSize(design.TextHeading), style.FontWeight(600))
		ui.Text("填好后发到当前终端。这些值只用于这一次发送，不会保存。").
			Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted))
		ui.ScrollView().Key("snippetFillScroll").Style(style.MaxHeight(maxBodyH)).Children(func() {
			ui.Column().Style(style.Gap(10), style.Padding(0, 4, 0, 0)).Children(func() {
				ui.For(varItemsFn, func(it snippetVarItem) string { return it.name }, func(it snippetVarItem) {
					ui.Field(it.name, func() {
						el := ui.TextInput(it.value).OnSubmit(a.submitSnippetFill).Key("snippetVar:" + it.name)
						if it.index == 0 {
							el.AutoFocus()
						}
					})
				})
			})
		})
		ui.Show(func() bool { return p.err.Get() != "" }, func() {
			ui.Text(p.err).Key("snippetError").Style(style.TextColor(style.Palette.Danger))
		})
		ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
			ui.Button("返回").Key("snippetFillBack").OnClick(a.cancelSnippetFill)
			ui.PrimaryButton("填好并发送").Key("snippetFillSubmit").OnClick(a.submitSnippetFill)
		})
	})
}

func (a *app) snippetDeleteDialog() {
	confirmDeleteDialog(a.snippetPanel.deleting,
		func(s snippet) string { return "删除片段 " + s.Name + "？" },
		func(snippet) string { return "删除后无法恢复。其他设备同步后也会删掉。" },
		"删除", "取消",
		a.deleteSnippet,
	)
}

func (a *app) snippetConfirmDialog() {
	p := &a.snippetPanel
	ui.DynamicOn(p.confirming.Get, func(show bool) {
		if !show {
			return
		}
		body := p.confirmBody
		open := ui.NewSignal(true)
		handled := false
		dismiss := func() {
			if handled {
				return
			}
			handled = true
			p.confirming.Set(false)
			p.confirmBody = ""
		}
		ui.Watch(open.Get, func(cur, prev bool) {
			if prev && !cur {
				dismiss()
			}
		})
		message := fmt.Sprintf("将把 %d 行输入到当前终端，就像亲手键入。\n\n%s",
			snippetLineCount(body), snippetPreview(body, 400))
		// 最后一个按钮是默认按钮，放“取消”，避免按回车就把多行命令打进终端。
		ui.AlertDialog(open, "发送多行内容？", message,
			ui.AlertButton{
				Label: "发送",
				OnClick: func() {
					dismiss()
					a.sendToFocused(body)
				},
			},
			ui.AlertButton{
				Label:   "取消",
				OnClick: dismiss,
			},
		)
	})
}
