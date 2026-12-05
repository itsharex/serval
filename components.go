package main

import (
	"serval/design"
	"serval/locales"

	"github.com/egoist/mygo/ui"
)

// confirmDeleteDialog 渲染统一的危险删除确认框；默认选中取消。
func confirmDeleteDialog[T any](c *ui.Context, target **T, title, body func(T) string, deleteLabel, cancelLabel string, onConfirm func(T)) {
	if *target == nil {
		return
	}
	item := **target
	open := true
	choice := ui.AlertDialogWith(c, &open, title(item), body(item),
		ui.AlertButton{Label: deleteLabel, Destructive: true},
		ui.AlertButton{Label: cancelLabel},
	)
	if choice == -1 && open {
		return
	}
	*target = nil
	if choice == 0 {
		onConfirm(item)
	}
}

// secretClearField 渲染带“已保存/清除/撤销清除”切换的密码/密钥输入行。
func secretClearField(c *ui.Context, colors design.Colors, key, clearKey, inputLabel, fieldLabel, placeholder, pendingClearPlaceholder, unchangedPlaceholder, clearLabel, undoLabel, desc string, value *string, reveal, clearFlag *bool, saved bool, onSubmit func()) {
	effectivePlaceholder := placeholder
	switch {
	case saved && *clearFlag:
		effectivePlaceholder = pendingClearPlaceholder
	case saved:
		effectivePlaceholder = unchangedPlaceholder
	}
	ui.Row(c).Gap(8).AlignItems(ui.End).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Children(func() {
			field := ui.Field(c, fieldLabel, func() {
				in := passwordInput(c, colors, key, inputLabel, value, reveal, func(el ui.Element) {
					el.Placeholder(effectivePlaceholder).OnSubmit(onSubmit)
				})
				if in.Changed() && *value != "" {
					*clearFlag = false
				}
			})
			if desc != "" {
				field.Description(desc)
			}
		})
		if saved {
			text := clearLabel
			if *clearFlag {
				text = undoLabel
			}
			ui.Button(c.Key(clearKey), text).OnClick(func() {
				*clearFlag = !*clearFlag
				if *clearFlag {
					*value = ""
				}
			})
		}
	})
}

func (a *app) updateSettings(withToast bool, fn func(*settings) bool) {
	next := a.settings
	if !fn(&next) {
		return
	}
	if err := a.saveSettings(next); err != nil {
		a.settingsPanel.err = err.Error()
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
	empty      bool
	emptyTitle string
	emptyBody  string
	emptyPadV  float32
	topContent func()
	scrollKey  string
	maxHCap    float32
	renderRows func()
	errText    string
	closeKey   string
	closeLabel string
	onClose    func()
}

// listSheet 渲染通用管理列表页：标题 + 主新建按钮 + 空态/滚动列表 + 错误提示 + 完成按钮。
func listSheet(c *ui.Context, cfg listSheetConfig) {
	t := c.Theme()
	_, windowHeight := c.Size()
	capH := cfg.maxHCap
	if capH <= 0 {
		capH = 340
	}
	emptyPad := cfg.emptyPadV
	if emptyPad <= 0 {
		emptyPad = 20
	}
	maxListH := max(min(windowHeight-240, capH), 120)
	ui.Column(c).Gap(14).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Children(func() {
			ui.Text(c, cfg.title).FontSize(design.TextHeading).FontWeight(600).Grow(1)
			ui.PrimaryButton(c.Key(cfg.addKey), cfg.addLabel).OnClick(cfg.onAdd)
		})
		if cfg.empty {
			ui.Column(c).Gap(6).Padding(emptyPad, 0).Children(func() {
				ui.Text(c, cfg.emptyTitle).FontWeight(600)
				ui.Text(c, cfg.emptyBody).FontSize(design.TextSmall).TextColor(t.TextMuted)
			})
		} else {
			if cfg.topContent != nil {
				cfg.topContent()
			}
			if cfg.renderRows != nil {
				ui.Scroll(c.Key(cfg.scrollKey)).MaxHeight(maxListH).Children(func() {
					ui.Column(c).Gap(2).Padding(0, 4, 0, 0).Children(cfg.renderRows)
				})
			}
		}
		if cfg.errText != "" {
			ui.Text(c, cfg.errText).TextColor(t.Danger)
		}
		ui.Row(c).Justify(ui.End).Children(func() {
			ui.Button(c.Key(cfg.closeKey), cfg.closeLabel).OnClick(cfg.onClose)
		})
	})
}
