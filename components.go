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
