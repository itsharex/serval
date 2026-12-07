package main

import (
	"fmt"
	"runtime/debug"
	"strings"

	"serval/design"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	appAuthor  = "jhzhang09"
	appRepoURL = "https://github.com/jhzhang09/serval"
	appLicense = "MIT License"
)

func mygoEngineVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "MyGo"
	}
	for _, dep := range info.Deps {
		if dep.Path == "github.com/egoist/mygo" && dep.Version != "" {
			return "MyGo " + dep.Version
		}
	}
	return "MyGo"
}

// settingsAboutSection 在设置面板的“关于”标签页渲染署名、项目信息与更新检查。
func (a *app) settingsAboutSection() {
	c := ui.Current()
	ui.Column().Style(s.Gap(14)).Children(func() {
		// 品牌图标、版本号与简介
		ui.Row().Style(s.Gap(14), s.Align(s.Center)).Children(func() {
			design.BrandView(48).Style(s.Shadow(s.BoxShadow{X: 0, Y: 8, Blur: 20, Spread: -6, Color: design.ColorCardShadow}))
			ui.Column().Style(s.Gap(4), s.Grow(1), s.MinWidth(0)).Children(func() {
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					ui.Text("Serval").Style(s.FontSize(design.TextDisplay-6), s.FontWeight(700))
					ui.Box().Style(s.Padding(2, 8), s.Radius(design.RadiusChip), s.Background(s.Palette.Accent.Alpha(0.14))).Children(func() {
						ui.Text("v"+appVersion).Style(s.FontSize(design.TextSmall), s.FontWeight(600), s.TextColor(s.Palette.Accent))
					})
				})
				ui.Text("原生 GPU 渲染的轻量级跨平台 SSH 客户端，所有用户凭据均经端到端加密保护。").
					Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.TextMuted))
			})
		})

		// 署名与项目信息卡片
		ui.Column().Style(s.Radius(design.RadiusCard), s.Background(design.ColorHover), s.BorderWidth(1), s.BorderColor(design.ColorCardBorder)).Children(func() {
			aboutInfoRow("作者", true, func() {
				ui.Text(appAuthor).Style(s.FontSize(design.TextBody), s.FontWeight(600), s.TextColor(s.Palette.Text))
			})
			aboutInfoRow("GitHub 仓库", true, func() {
				ui.Row().Style(s.Gap(8), s.Align(s.Center), s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Text(appRepoURL).Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.Accent), s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.MinWidth(0)).Tooltip(appRepoURL)
					ui.Button("访问 GitHub").Key("aboutOpenGitHub").Style(s.Height(26), s.Padding(0, 8)).OnClick(func() {
						if a.openURL == nil || a.openURL(appRepoURL) != nil {
							c.WriteClipboard(appRepoURL)
							a.toast(ui.Toast{Title: "无法打开浏览器，已复制仓库链接"})
						}
					})
				})
			})
			aboutInfoRow("开源协议", true, func() {
				ui.Text(appLicense).Style(s.FontSize(design.TextBody), s.TextColor(s.Palette.Text))
			})
			aboutInfoRow("界面引擎", false, func() {
				ui.Text(mygoEngineVersion()).Style(s.FontSize(design.TextBody), s.TextColor(s.Palette.Text))
			})
		})

		// 更新检查与自动检查设置
		ui.Row().Style(s.Gap(10), s.Align(s.Center)).Children(func() {
			ui.Button(func() string {
				if a.update.checking.Get() {
					return "正在检查…"
				}
				return "检查更新"
			}).Key("settingsCheckUpdate").Disabled(func() bool {
				return a.update.checking.Get() || a.update.installing.Get()
			}).OnClick(func() {
				a.checkForUpdates(true)
			})
			ui.Dynamic(func() {
				switch {
				case a.update.installed.Get():
					ui.PrimaryButton("重启以应用更新").Key("settingsRestartUpdate").OnClick(func() {
						a.update.sheetOpen.Set(true)
					})
				case a.update.installing.Get():
					ui.Button("正在下载更新…").Key("settingsInstallingUpdate").OnClick(func() {
						a.update.sheetOpen.Set(true)
					})
				case a.update.state.Get() == updateAvailable && a.update.latest.Get() != nil:
					ver := strings.TrimPrefix(a.update.latest.Peek().Version, "v")
					ui.Button(fmt.Sprintf("发现新版本 v%s", ver)).Key("settingsViewUpdate").OnClick(func() {
						a.update.sheetOpen.Set(true)
					})
				}
			})
		})

		autoCheck := ui.NewSignal(!a.localSig.Peek().DisableAutoCheckUpdate)
		ui.Watch(func() bool { return !a.localSig.Get().DisableAutoCheckUpdate }, func(cur, _ bool) {
			autoCheck.Set(cur)
		})
		ui.Checkbox(autoCheck, "启动时自动检查更新").Key("settingsAutoCheckUpdate").OnChange(func() {
			want := autoCheck.Peek()
			next := a.local
			next.DisableAutoCheckUpdate = !want
			if err := a.saveLocal(next); err != nil {
				a.settingsPanel.err.Set(err.Error())
				autoCheck.Set(!a.local.DisableAutoCheckUpdate)
			}
		})

		ui.Dynamic(func() {
			switch {
			case a.update.checking.Get():
				ui.Text("正在连接 GitHub Releases 检查新版本…").Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.TextMuted))
			case a.update.state.Get() == updateLatest:
				status := fmt.Sprintf("已是最新版本 (v%s)", appVersion)
				if lc := a.update.lastChecked.Get(); !lc.IsZero() {
					status += fmt.Sprintf(" · 上次检查于 %s", lc.Format("15:04:05"))
				}
				ui.Text(status).Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.Accent))
			case a.update.state.Get() == updateError && a.update.err.Get() != "":
				ui.Textf("检查更新失败：%s", a.update.err.Peek()).Style(s.FontSize(design.TextSmall), s.TextColor(design.ColorDanger))
			}
		})
	})
}

func aboutInfoRow(label string, divider bool, value func()) {
	attrs := []s.Attr{s.Padding(10, 12), s.Gap(12), s.Align(s.Center)}
	if divider {
		attrs = append(attrs, s.BorderWidth(0, 0, 1, 0), s.BorderColor(design.ColorHairline))
	}
	ui.Row().Style(attrs...).Children(func() {
		ui.Text(label).Style(s.Width(86), s.NoShrink(true), s.FontSize(design.TextSmall), s.TextColor(s.Palette.TextMuted))
		ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center)).Children(value)
	})
}
