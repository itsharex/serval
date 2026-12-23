package main

import (
	"slices"
	"strconv"
	"strings"

	"serval/core/hosts"
	"serval/core/vault"
	"serval/design"
	"serval/locales"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// proxyPanel 是“代理”面板：独立管理代理配置，主机表单里只做选择。
// 一个代理通常给很多台主机用，改地址、改密码只需改一处。
type proxyPanel struct {
	open *ui.Signal[bool]
	// editing 为真时显示编辑页；id 为空表示新建。
	editing *ui.Signal[bool]
	id      *ui.Signal[string]
	// fromForm 表示从主机表单里打开的“新建代理”：保存后回到表单并选中它。
	fromForm bool

	name          *ui.Signal[string]
	address       *ui.Signal[string]
	port          *ui.Signal[string]
	user          *ui.Signal[string]
	password      *ui.Signal[string]
	showPassword  *ui.Signal[bool]
	kind          *ui.Signal[int] // 0 SOCKS5，1 HTTP
	passwordSaved *ui.Signal[bool]
	clearPassword *ui.Signal[bool]
	err           *ui.Signal[string]

	deleting *ui.Signal[*hosts.Proxy]
}

func (p *proxyPanel) init() {
	if p.open != nil {
		return
	}
	p.open = ui.NewSignal(false)
	p.editing = ui.NewSignal(false)
	p.id = ui.NewSignal("")
	p.name = ui.NewSignal("")
	p.address = ui.NewSignal("")
	p.port = ui.NewSignal("")
	p.user = ui.NewSignal("")
	p.password = ui.NewSignal("")
	p.showPassword = ui.NewSignal(false)
	p.kind = ui.NewSignal(0)
	p.passwordSaved = ui.NewSignal(false)
	p.clearPassword = ui.NewSignal(false)
	p.err = ui.NewSignal("")
	p.deleting = ui.NewSignalFunc[*hosts.Proxy](nil, func(x, y *hosts.Proxy) bool { return x == y })
}

func (p *proxyPanel) resetFields() {
	p.init()
	p.editing.Set(false)
	p.id.Set("")
	p.fromForm = false
	p.name.Set("")
	p.address.Set("")
	p.port.Set("")
	p.user.Set("")
	p.password.Set("")
	p.showPassword.Set(false)
	p.kind.Set(0)
	p.passwordSaved.Set(false)
	p.clearPassword.Set(false)
	p.err.Set("")
}

func (p *proxyPanel) reset() {
	p.resetFields()
	p.open.Set(false)
	p.deleting.Set(nil)
}

var proxyKinds = []string{hosts.ProxySOCKS5, hosts.ProxyHTTP}

func (a *app) openProxies() {
	a.proxyPanel.reset()
	a.proxyPanel.open.Set(true)
}

// openProxyAdd 打开新建代理页。fromForm 为真时保存或返回后回到主机表单。
func (a *app) openProxyAdd(fromForm bool) {
	a.proxyPanel.reset()
	a.proxyPanel.editing.Set(true)
	a.proxyPanel.fromForm = fromForm
	a.proxyPanel.open.Set(true)
}

func (a *app) editProxy(p hosts.Proxy) {
	pp := &a.proxyPanel
	pp.editing.Set(true)
	pp.id.Set(p.ID)
	pp.err.Set("")
	pp.name.Set(p.Name)
	pp.address.Set(p.Address)
	pp.user.Set(p.User)
	pp.password.Set("")
	pp.showPassword.Set(false)
	pp.port.Set(strconv.Itoa(p.Port))
	pp.kind.Set(max(slices.Index(proxyKinds, p.Kind), 0))
	pp.passwordSaved.Set(p.Password != "")
	pp.clearPassword.Set(false)
}

// proxyUsers 返回选用了这个代理的主机。
func (a *app) proxyUsers(id string) []hosts.Host {
	var out []hosts.Host
	for _, h := range a.hosts {
		if h.ProxyID == id {
			out = append(out, h)
		}
	}
	return out
}

func hostNames(list []hosts.Host) string {
	names := make([]string, len(list))
	for i, h := range list {
		names[i] = h.Name
	}
	return strings.Join(names, locales.NameSeparator())
}

// closeProxyEdit 离开编辑页：从表单打开的回到表单，否则回到列表。
func (a *app) closeProxyEdit() {
	if a.proxyPanel.fromForm {
		a.proxyPanel.reset()
		return
	}
	p := &a.proxyPanel
	p.editing.Set(false)
	p.id.Set("")
	p.err.Set("")
	p.password.Set("")
	p.showPassword.Set(false)
}

// saveProxy 校验并保存代理。填了密码而保险库还没有主密码时，先设置主密码。
func (a *app) saveProxy() {
	p := &a.proxyPanel
	name := strings.TrimSpace(p.name.Peek())
	address := strings.TrimSpace(p.address.Peek())
	if address == "" {
		p.err.Set(locales.ProxyAddressRequired())
		return
	}
	if strings.Contains(address, "://") || strings.Contains(address, "/") {
		p.err.Set(locales.ProxyAddressPlain())
		return
	}
	port, err := strconv.Atoi(strings.TrimSpace(p.port.Peek()))
	if err != nil || port < 1 || port > 65535 {
		p.err.Set(locales.ProxyPortInvalid())
		return
	}
	if name == "" {
		name = address + ":" + strconv.Itoa(port)
	}
	id := p.id.Peek()
	if slices.ContainsFunc(a.proxies, func(x hosts.Proxy) bool { return x.Name == name && x.ID != id }) {
		p.err.Set(locales.ProxyNameTaken(name))
		return
	}
	proxy := hosts.Proxy{
		ID: id, Name: name, Kind: proxyKinds[p.kind.Peek()], Address: address, Port: port,
		User: strings.TrimSpace(p.user.Peek()),
	}
	previous, _ := a.proxyByID(id)
	pw := p.password.Peek()
	switch {
	case proxy.User == "" || p.clearPassword.Peek():
		proxy.Password = ""
	case pw != "":
		proxy.Password = pw
	default:
		proxy.Password = previous.Password
	}
	if proxy.ID == "" {
		proxy.ID = vault.NewID()
		p.id.Set(proxy.ID) // 设置主密码后重试时沿用同一个 ID
	}
	if proxy.Password != "" && a.vault.State() == vault.Unprotected {
		a.requireProtection(a.saveProxy)
		return
	}
	if err := a.apply(proxyChange(proxy)); err != nil {
		p.err.Set(err.Error())
		return
	}
	a.toast(ui.Toast{Title: locales.ProxySaved(name)})
	if p.fromForm {
		a.form.showProxy.Set(true)
		a.form.proxyName.Set(name)
	}
	a.closeProxyEdit()
}

// deleteProxy 删除代理，选用它的主机同一次写入改为不使用代理，不会留下指向不存在代理的主机。
func (a *app) deleteProxy(p hosts.Proxy) {
	changes := []vault.Change{{ID: p.ID, Delete: true}}
	for _, h := range a.proxyUsers(p.ID) {
		h.ProxyID = ""
		changes = append(changes, hostChange(h))
	}
	if err := a.apply(changes...); err != nil {
		a.proxyPanel.err.Set(err.Error())
		return
	}
	a.toast(ui.Toast{Title: locales.ProxyDeleted(p.Name)})
}

// proxiesDialog 是代理面板。设置主密码的面板打开时让位，内容保留。
func (a *app) proxiesDialog() {
	p := &a.proxyPanel
	a.sheet(p.open, 480, 22, p.resetFields, func() {
		ui.Show(p.editing, a.proxyEditPage, a.proxyListPage)
	})
	a.proxyDeleteDialog()
}

func (a *app) proxyListPage() {
	p := &a.proxyPanel
	listSheet(listSheetConfig{
		icon:       "globe",
		title:      locales.Proxy(),
		addKey:     "proxiesAdd",
		addLabel:   locales.AddProxy(),
		onAdd:      func() { a.openProxyAdd(false) },
		empty:      func() bool { return len(a.proxiesSig.Get()) == 0 },
		emptyTitle: locales.ProxyEmptyTitle(),
		emptyBody:  locales.ProxyEmptyBody(),
		scrollKey:  "proxiesListScroll",
		maxHCap:    340,
		renderRows: func() {
			ui.For(a.proxiesSig, func(px hosts.Proxy) string { return px.ID }, func(px hosts.Proxy) {
				a.proxyRow(px)
			})
		},
		errText:    p.err,
		closeKey:   "proxiesClose",
		closeLabel: locales.Done(),
		onClose:    p.reset,
	})
}

func (a *app) proxyRow(px hosts.Proxy) {
	menu := func(m *ui.Menu) {
		styleGlassMenu(m)
		m.Item(locales.Edit()).OnClick(func() { a.editProxy(px) })
		m.Separator()
		m.Item(locales.Delete()).Danger().OnClick(func() {
			del := px
			a.proxyPanel.deleting.Set(&del)
		})
	}
	ui.Row().Key("proxyline:"+px.ID).Style(
		s.Align(s.Center), s.Gap(6), s.Radius(design.RadiusRow),
		design.Hover, s.Hover(s.Background(design.ColorHover)),
	).Children(func() {
		ui.ButtonBase().Key("proxy:"+px.ID).Label(px.Name).Tooltip(px.Name+" · "+px.Target()).
			Style(s.Grow(1), s.MinWidth(0), s.Padding(8, 10), s.Gap(10), s.Justify(s.Start), s.Align(s.Center)).
			Children(func() {
				ui.Icon(design.Icon("globe")).Style(s.FontSize(18), s.TextColor(s.Palette.TextMuted))
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(1)).Children(func() {
					ui.Text(px.Name).Style(s.FontWeight(500), s.SingleLine(true), s.Ellipsis("…"))
					ui.Text(func() string {
						_ = a.hostsSig.Get()
						sub := px.Target()
						if n := len(a.proxyUsers(px.ID)); n > 0 {
							sub = locales.ProxyHostsUsing(sub, n)
						}
						return sub
					}).Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Ellipsis("…"))
				})
			}).OnClick(func() { a.editProxy(px) }).PopoverMenu(menu)
		ui.ButtonBase().Key("proxyMore:"+px.ID).Label(locales.MoreActions()).
			Style(s.Width(26), s.Height(26), s.Radius(6), s.NoShrink(true), design.Hover, s.Hover(s.Background(design.ColorHover))).
			Children(func() {
				ui.Icon(design.Icon("ellipsis")).Style(s.FontSize(14), s.TextColor(s.Palette.TextMuted))
			}).PopoverMenuButton(menu, menuButtonOptions())
	})
}

func (a *app) proxyEditPage() {
	p := &a.proxyPanel
	editingSaved := func() bool {
		id := p.id.Get()
		_ = a.proxiesSig.Get()
		if id == "" {
			return false
		}
		_, ok := a.proxyByID(id)
		return ok
	}
	titleFn := func() string {
		if editingSaved() {
			return locales.ProxyEdit()
		}
		return locales.AddProxy()
	}
	submitFn := func() string {
		if editingSaved() {
			return locales.Save()
		}
		return locales.Add()
	}
	ui.Column().Style(s.Gap(12)).Children(func() {
		panelTitle("globe", titleFn)
		size := ui.Current().Size()
		panelScroll().Key("proxyEditScroll").Style(s.MaxHeight(func() float32 { return max(size.Get().Height-180, 120) })).Children(func() {
			ui.Column().Style(design.ConfigGroup).Children(func() {
				ui.Field(locales.ProxyProtocol(), func() {
					configChoice(p.kind, "SOCKS5", "HTTP").Key("proxyKind")
				})
				ui.Row().Style(s.Gap(10)).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Field(locales.Address(), func() {
							ui.TextInput(p.address).Keyboard(ui.KeyboardASCII).InputMethod(false).Placeholder("127.0.0.1").OnSubmit(a.saveProxy).Key("proxyAddress").AutoFocus()
						})
					})
					ui.Column().Style(s.Width(90)).Children(func() {
						ui.Field(locales.Port(), func() {
							ui.TextInput(p.port).Keyboard(ui.KeyboardNumber).InputMethod(false).Placeholder("1080").OnSubmit(a.saveProxy).Key("proxyPort")
						})
					})
				})
				ui.Field(locales.Name(), func() {
					ui.TextInput(p.name).Placeholder(locales.ProxyNamePlaceholder()).OnSubmit(a.saveProxy).Key("proxyName")
				})
				ui.Field(locales.ProxyUserOptional(), func() {
					ui.TextInput(p.user).Keyboard(ui.KeyboardASCII).InputMethod(false).OnSubmit(a.saveProxy).Key("proxyUser")
				})
				ui.Show(func() bool { return strings.TrimSpace(p.user.Get()) != "" }, func() {
					secretClearField("proxyPassword", "proxyPasswordClear", "代理密码", locales.Password(),
						"", locales.ProxyClearPasswordPending(), locales.ProxyPasswordUnchanged(),
						locales.ProxyClearPassword(), locales.ProxyUndoClear(), "",
						p.password, p.showPassword, p.clearPassword, p.passwordSaved.Get, a.saveProxy)
				})
			})
		})
		ui.Show(func() bool { return p.err.Get() != "" }, func() {
			ui.Text(p.err).Key("proxyError").Style(s.TextColor(s.Palette.Danger))
		})
		ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
			design.Button(locales.Back()).Key("proxyBack").OnClick(a.closeProxyEdit)
			design.PrimaryButton(submitFn).Key("proxySubmit").OnClick(a.saveProxy)
		})
	})
}

func (a *app) proxyDeleteDialog() {
	confirmDeleteDialog(a.proxyPanel.deleting,
		func(px hosts.Proxy) string { return locales.ProxyDeleteTitle(px.Name) },
		func(px hosts.Proxy) string {
			msg := locales.ProxyDeleteBody()
			if used := a.proxyUsers(px.ID); len(used) > 0 {
				msg += locales.ProxyDeleteInUse(hostNames(used))
			}
			return msg
		},
		locales.Delete(), locales.Cancel(),
		a.deleteProxy,
	)
}
