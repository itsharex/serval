package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"serval/core/hosts"
	"serval/design"
	"serval/locales"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// pickHost 是新加的一跳还没选主机时下拉框显示的文字。
// 和 noKey 一样，文字本身就是尚未选择的哨兵值。
func pickHost() string { return locales.RoutePickHost() }

// pickProxy 是引用的代理已删除、等待用户重新选择时下拉框显示的占位文字。
const pickProxy = "选择代理…"

// legacyProxyLabel 是旧记录里直接填写的代理地址在下拉框里的显示文字。
// 旧版本允许手填代理，这里原样保留，用户改选独立管理的代理后才替换。
func legacyProxyLabel(spec string) string { return locales.RouteLegacyProxy(spec) }

// jumpChoices 返回第 i 跳的规范值切片与展示标签切片：仅列 SSH 主机（排除正在编辑的主机自己），
// 展示为“名称 (user@host:port)”，表单字段仍保留规范名称。
func jumpChoicesFrom(hostList []hosts.Host, editing string, jumps []string, i int) (values, labels []string) {
	values = []string{pickHost()}
	labels = []string{pickHost()}
	for _, h := range hostList {
		if editing != "" && h.ID == editing {
			continue
		}
		if h.EffectiveProtocol() != hosts.ProtocolSSH {
			continue
		}
		values = append(values, h.Name)
		labels = append(labels, fmt.Sprintf("%s (%s)", h.Name, h.Target()))
	}
	if i >= 0 && i < len(jumps) {
		if cur := jumps[i]; cur != "" && !slices.Contains(values, cur) {
			values = append(values, cur)
			labels = append(labels, cur)
		}
	}
	return values, labels
}

// jumpChoices 返回第 i 跳的规范值切片与展示标签切片：仅列 SSH 主机（排除正在编辑的主机自己），
// 展示为“名称 (user@host:port)”，表单字段仍保留规范名称。
func (a *app) jumpChoices(f *hostForm, i int) (values, labels []string) {
	return jumpChoicesFrom(a.hosts, f.editing.Peek(), f.jumps.Peek(), i)
}

// jumpOptions 返回第 i 跳的规范值列表。
func (a *app) jumpOptions(f *hostForm, i int) []string {
	values, _ := a.jumpChoices(f, i)
	return values
}

// formProxy 把表单里的代理选择转成主机记录的字段：引用的代理 ID，或旧版直接填写的地址。
func (a *app) formProxy(f *hostForm) (proxyID, legacy string, err error) {
	if !f.showProxy.Peek() {
		return "", "", nil
	}
	proxyName := f.proxyName.Peek()
	if f.legacyProxy != "" && proxyName == legacyProxyLabel(f.legacyProxy) {
		return "", f.legacyProxy, nil
	}
	i := slices.IndexFunc(a.proxies, func(p hosts.Proxy) bool { return p.Name == proxyName })
	if i < 0 {
		return "", "", errors.New(locales.RouteProxyRequired())
	}
	return a.proxies[i].ID, "", nil
}

func proxyChoicesFrom(proxies []hosts.Proxy, proxyName, legacyProxy string) (values, labels []string) {
	if proxyName == pickProxy {
		values = append(values, pickProxy)
		labels = append(labels, pickProxy)
	}
	for _, p := range proxies {
		values = append(values, p.Name)
		kind := strings.ToUpper(p.Kind)
		if kind == "" {
			kind = "SOCKS5"
		}
		labels = append(labels, fmt.Sprintf("%s (%s %s:%d)", p.Name, kind, p.Address, p.Port))
	}
	if legacyProxy != "" {
		legacy := legacyProxyLabel(legacyProxy)
		values = append(values, legacy)
		labels = append(labels, legacy)
	}
	return values, labels
}

// proxyChoices 返回代理下拉框的规范名称与丰富展示标签（名称 + 协议与地址端口）。
func (a *app) proxyChoices(f *hostForm) (values, labels []string) {
	return proxyChoicesFrom(a.proxies, f.proxyName.Peek(), f.legacyProxy)
}

// proxyOptions 返回代理下拉框的规范名称列表。
func (a *app) proxyOptions(f *hostForm) []string {
	values, _ := a.proxyChoices(f)
	return values
}

// routeFields 是表单里的跳板机和代理。两者都默认收起，只显示两个“添加”按钮：
// 大多数主机直连，不该一打开表单就看到用不上的输入项。
func (a *app) routeFields(f *hostForm) {
	ui.Show(func() bool { return !f.showJumps.Get() || !f.showProxy.Get() }, func() {
		ui.Row().Style(s.Gap(8)).Children(func() {
			ui.Show(func() bool { return !f.showJumps.Get() }, func() {
				ui.Button(locales.RouteAddJump()).Key("addJumps").OnClick(func() {
					f.jumps.Set([]string{pickHost()})
					f.showJumps.Set(true)
				})
			})
			ui.Show(func() bool { return !f.showProxy.Get() }, func() {
				ui.Button(locales.RouteUseProxy()).Key("addProxy").OnClick(func() {
					f.showProxy.Set(true)
					if f.proxyName.Peek() == "" && len(a.proxies) > 0 {
						f.proxyName.Set(a.proxies[0].Name)
					}
				})
			})
		})
	})

	ui.Show(f.showJumps, func() {
		ui.Field(locales.RouteJump(), func() {
			ui.Column().Style(s.Gap(6)).Children(func() {
				jumpIndices := func() []int {
					n := len(f.jumps.Get())
					out := make([]int, n)
					for i := range out {
						out[i] = i
					}
					return out
				}
				ui.For(jumpIndices, func(i int) int { return i }, func(i int) {
					curJumps := f.jumps.Peek()
					vals, lbls := jumpChoicesFrom(a.hostsSig.Peek(), f.editing.Peek(), curJumps, i)
					curVal := ""
					if i >= 0 && i < len(curJumps) {
						curVal = curJumps[i]
					}
					selectedLabel := ui.NewSignal(lbls[indexOr(vals, curVal, 0)])
					ui.Watch(func() string {
						jumps := f.jumps.Get()
						if i < 0 || i >= len(jumps) {
							return ""
						}
						v, l := jumpChoicesFrom(a.hostsSig.Get(), f.editing.Get(), jumps, i)
						return l[indexOr(v, jumps[i], 0)]
					}, func(cur, _ string) {
						if cur != "" {
							selectedLabel.Set(cur)
						}
					})
					optionsFn := func() []string {
						_, l := jumpChoicesFrom(a.hostsSig.Get(), f.editing.Get(), f.jumps.Get(), i)
						return l
					}
					ui.Row().Key(fmt.Sprintf("jumpRow:%d", i)).Style(s.Gap(6), s.Align(s.Center)).Children(func() {
						ui.Textf("%d", i+1).Style(s.FontSize(design.TextSmall), s.TextColor(design.ColorTextFaint), s.Width(14))
						ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
							ui.Select(selectedLabel, optionsFn).Key(fmt.Sprintf("addJump:%d", i)).OnChange(func() {
								jumps := f.jumps.Peek()
								if i < 0 || i >= len(jumps) {
									return
								}
								v, l := jumpChoicesFrom(a.hostsSig.Peek(), f.editing.Peek(), jumps, i)
								if idx := slices.Index(l, selectedLabel.Peek()); idx >= 0 {
									next := slices.Clone(jumps)
									next[i] = v[idx]
									f.jumps.Set(next)
								}
							})
						})
						label := locales.RouteRemoveJump(i + 1)
						iconButton("x", label, func() {
							jumps := f.jumps.Peek()
							if i < 0 || i >= len(jumps) {
								return
							}
							next := slices.Delete(slices.Clone(jumps), i, i+1)
							f.jumps.Set(next)
							if len(next) == 0 {
								f.showJumps.Set(false)
							}
						}).Key(fmt.Sprintf("removeJump:%d", i))
					})
				})

				type previewNode struct {
					idx     int
					label   string
					pending bool
					last    bool
				}
				chainNodes := func() []previewNode {
					targetLabel := strings.TrimSpace(f.name.Get())
					if targetLabel == "" {
						targetLabel = strings.TrimSpace(f.address.Get())
					}
					if targetLabel == "" {
						targetLabel = "目标主机"
					}
					nodes := []previewNode{{idx: 0, label: "本机"}}
					for _, j := range f.jumps.Get() {
						trimmed := strings.TrimSpace(j)
						if trimmed == "" || trimmed == pickHost() {
							nodes = append(nodes, previewNode{idx: len(nodes), label: "待选择", pending: true})
						} else {
							nodes = append(nodes, previewNode{idx: len(nodes), label: trimmed})
						}
					}
					nodes = append(nodes, previewNode{idx: len(nodes), label: targetLabel, last: true})
					return nodes
				}
				ui.Row().Key("jumpChainPreview").Style(s.Gap(4), s.Wrap(true), s.Align(s.Center), s.Padding(4, 8), s.Radius(design.RadiusRow), s.Background(design.ColorChip)).Children(func() {
					ui.For(chainNodes, func(n previewNode) int { return n.idx }, func(node previewNode) {
						if node.idx > 0 {
							ui.Text("→").Style(s.FontSize(design.TextSmall-1), s.TextColor(design.ColorTextFaint))
						}
						color := s.Palette.TextMuted
						if node.pending {
							color = design.ColorTextFaint
						} else if node.last {
							color = s.Palette.Accent
						}
						ui.Text(node.label).Style(s.FontSize(design.TextSmall-1), s.FontWeight(500), s.TextColor(color))
					})
				})
				ui.Row().Children(func() {
					ui.Button(locales.RouteAddAnother()).Key("addJumpMore").OnClick(func() {
						f.jumps.Set(append(slices.Clone(f.jumps.Peek()), pickHost()))
					})
				})
			})
		}).Description(locales.RouteJumpHint())
	})

	ui.Show(f.showProxy, func() {
		ui.Field(locales.Proxy(), func() {
			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				ui.DynamicOn(func() bool {
					return len(a.proxiesSig.Get()) > 0 || f.legacyProxy != ""
				}, func(hasProxy bool) {
					if hasProxy {
						initVals, initLabels := proxyChoicesFrom(a.proxiesSig.Peek(), f.proxyName.Peek(), f.legacyProxy)
						initLabel := ""
						if len(initLabels) > 0 {
							initLabel = initLabels[indexOr(initVals, f.proxyName.Peek(), 0)]
						}
						selectedLabel := ui.NewSignal(initLabel)
						ui.Watch(func() string {
							vals, lbls := proxyChoicesFrom(a.proxiesSig.Get(), f.proxyName.Get(), f.legacyProxy)
							if len(lbls) == 0 {
								return ""
							}
							return lbls[indexOr(vals, f.proxyName.Get(), 0)]
						}, func(cur, _ string) {
							selectedLabel.Set(cur)
						})
						optionsFn := func() []string {
							_, lbls := proxyChoicesFrom(a.proxiesSig.Get(), f.proxyName.Get(), f.legacyProxy)
							return lbls
						}
						ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
							ui.Select(selectedLabel, optionsFn).Key("addProxySelect").OnChange(func() {
								vals, lbls := proxyChoicesFrom(a.proxiesSig.Peek(), f.proxyName.Peek(), f.legacyProxy)
								if idx := slices.Index(lbls, selectedLabel.Peek()); idx >= 0 {
									f.proxyName.Set(vals[idx])
								}
							})
						})
					} else {
						ui.Text(locales.RouteNoProxyYet()).Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.TextMuted), s.Grow(1))
					}
				})
				ui.Button(locales.RouteNewProxy()).Key("addProxyNew").OnClick(func() { a.openProxyAdd(true) })
				ui.Button(locales.RouteDontUseProxy()).Key("addProxyRemove").OnClick(func() {
					f.showProxy.Set(false)
					f.proxyName.Set("")
					f.legacyProxy = ""
				})
			})
		}).Description(locales.RouteProxyHint())
	})
}
