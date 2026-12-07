package main

import (
	"serval/design"
	"serval/locales"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// confirmDeleteDialog 渲染统一的危险删除确认框；默认选中取消。
func confirmDeleteDialog[T any](target *ui.Signal[*T], title, body func(T) string, deleteLabel, cancelLabel string, onConfirm func(T)) {
	ui.DynamicOn(target.Get, func(ptr *T) {
		if ptr == nil {
			return
		}
		item := *ptr
		open := ui.NewSignal(true)
		handled := false
		ui.Watch(open.Get, func(cur, prev bool) {
			if prev && !cur && !handled && target.Peek() == ptr {
				target.Set(nil)
			}
		})
		ui.AlertDialog(open, title(item), body(item),
			ui.AlertButton{
				Label:       deleteLabel,
				Destructive: true,
				OnClick: func() {
					handled = true
					target.Set(nil)
					onConfirm(item)
				},
			},
			ui.AlertButton{
				Label: cancelLabel,
				OnClick: func() {
					handled = true
					target.Set(nil)
				},
			},
		)
	})
}

// secretClearField 渲染带“已保存/清除/撤销清除”切换的密码/密钥输入行。
func secretClearField(key, clearKey, inputLabel, fieldLabel, placeholder, pendingClearPlaceholder, unchangedPlaceholder, clearLabel, undoLabel, desc string, value *ui.Signal[string], reveal, clearFlag *ui.Signal[bool], saved func() bool, onSubmit func()) {
	savedFn := func() bool { return saved != nil && saved() }
	effectivePlaceholder := func() string {
		if savedFn() && clearFlag != nil && clearFlag.Get() {
			return pendingClearPlaceholder
		}
		if savedFn() {
			return unchangedPlaceholder
		}
		return placeholder
	}
	ui.Row().Style(s.Gap(8), s.Align(s.End)).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
			field := ui.Field(fieldLabel, func() {
				passwordInput(key, inputLabel, value, reveal, func(ti *ui.TextInputElement) {
					ti.Placeholder(effectivePlaceholder).OnSubmit(onSubmit).OnChange(func() {
						if clearFlag != nil && value.Peek() != "" {
							clearFlag.Set(false)
						}
					})
				})
			})
			if desc != "" {
				field.Description(desc)
			}
		})
		ui.Show(savedFn, func() {
			ui.Button(func() string {
				if clearFlag != nil && clearFlag.Get() {
					return undoLabel
				}
				return clearLabel
			}).Key(clearKey).OnClick(func() {
				if clearFlag == nil {
					return
				}
				next := !clearFlag.Peek()
				clearFlag.Set(next)
				if next {
					value.Set("")
				}
			})
		})
	})
}

func (a *app) updateSettings(withToast bool, fn func(*settings) bool) {
	next := a.settings
	if !fn(&next) {
		return
	}
	if err := a.saveSettings(next); err != nil {
		a.settingsPanel.err.Set(err.Error())
		if withToast {
			a.toast(ui.Toast{Title: locales.SetSaveFailed(), Description: err.Error(), Type: "error"})
		}
	}
}

type listSheetConfig struct {
	title      string
	addKey     string
	addLabel   string
	onAdd      func()
	empty      func() bool
	emptyTitle string
	emptyBody  string
	emptyPadV  float32
	topContent func()
	scrollKey  string
	maxHCap    float32
	renderRows func()
	errText    *ui.Signal[string]
	closeKey   string
	closeLabel string
	onClose    func()
}

// listSheet 渲染通用管理列表页：标题 + 主新建按钮 + 空态/滚动列表 + 错误提示 + 完成按钮。
func listSheet(cfg listSheetConfig) {
	c := ui.Current()
	size := c.Size()
	capH := cfg.maxHCap
	if capH <= 0 {
		capH = 340
	}
	emptyPad := cfg.emptyPadV
	if emptyPad <= 0 {
		emptyPad = 20
	}
	maxListH := func() float32 {
		return max(min(size.Get().Height-240, capH), 120)
	}
	ui.Column().Style(s.Gap(14)).Children(func() {
		ui.Row().Style(s.Align(s.Center)).Children(func() {
			ui.Text(cfg.title).Style(s.FontSize(design.TextHeading), s.FontWeight(600), s.Grow(1))
			ui.PrimaryButton(cfg.addLabel).Key(cfg.addKey).OnClick(cfg.onAdd)
		})
		ui.Show(cfg.empty,
			func() {
				ui.Column().Style(s.Gap(6), s.Padding(emptyPad, 0)).Children(func() {
					ui.Text(cfg.emptyTitle).Style(s.FontWeight(600))
					ui.Text(cfg.emptyBody).Style(design.TextMutedStyle, design.TextSmallStyle)
				})
			},
			func() {
				if cfg.topContent != nil {
					cfg.topContent()
				}
				if cfg.renderRows != nil {
					ui.ScrollView().Key(cfg.scrollKey).Style(s.MaxHeight(maxListH)).Children(func() {
						ui.Column().Style(s.Gap(2), s.Padding(0, 4, 0, 0)).Children(cfg.renderRows)
					})
				}
			},
		)
		if cfg.errText != nil {
			ui.Show(func() bool { return cfg.errText.Get() != "" }, func() {
				ui.Text(cfg.errText).Style(s.TextColor(s.Palette.Danger))
			})
		}
		ui.Row().Style(s.Justify(s.End)).Children(func() {
			ui.Button(cfg.closeLabel).Key(cfg.closeKey).OnClick(cfg.onClose)
		})
	})
}
