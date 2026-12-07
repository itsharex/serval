package main

import (
	"cmp"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"serval/core/hosts"
	"serval/core/sshconn"
	"serval/design"
	"serval/locales"

	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/plugins/loading"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	fileSortName = iota
	fileSortSize
	fileSortTime
)

var (
	accentSoftAttr    = style.Background(style.Palette.Accent.Alpha(0.14))
	paneDropHighlight = style.Background(style.Palette.Accent.Alpha(0.08))
)

// localEntry 是本机目录里的一项。路径是绝对路径，只在主线程读写。
type localEntry struct {
	Name    string
	Path    string
	IsDir   bool
	Size    int64
	Mode    fs.FileMode
	ModTime time.Time
}

// paneDrag 是从文件抽屉某一栏拖出来的一项。local 为真表示来自本机栏。
type paneDrag struct {
	local bool
	path  string
	name  string
	dir   bool
}

// ensureLocalList 在抽屉第一次打开时列出本机目录。测试会事先放好 localDir，避免去读用户的主目录。
func (a *app) ensureLocalList() {
	if a.localGen > 0 {
		return
	}
	dir := a.localDir
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			a.localErr = "读不到本机的主目录。"
			a.localGen = 1
			a.emitLocalFiles()
			return
		}
		dir = home
	}
	a.openLocal(dir)
}

// openLocal 在后台读取本机目录，主线程只应用最后一次请求的结果。
func (a *app) openLocal(dir string) {
	if dir == "" {
		return
	}
	a.localGen++
	gen := a.localGen
	a.localLoadingDir = dir
	prevDir := a.localDir
	if prevDir == "" {
		a.localDir = dir
		a.emitLocalFiles()
	}
	go func() {
		entries, err := listLocal(dir)
		a.post(func() {
			if gen != a.localGen {
				return
			}
			a.localLoadingDir = ""
			if err != nil {
				a.localFailedDir = dir
				if prevDir == "" {
					a.localEntries = nil
				}
				a.localErr = "读不到本地目录 " + filepath.Base(dir) + "。"
				a.emitLocalFiles()
				return
			}
			a.localDir = dir
			a.localFailedDir = ""
			if prevDir != "" && dir != prevDir {
				a.localFilter.Set("")
			}
			a.localEntries = entries
			a.localErr = ""
			a.emitLocalFiles()
		})
	}()
}

// refreshLocalDir 在本地文件变更完成后刷新当前目标目录：
// 若此时已有切换到另一目录的请求在途（localLoadingDir），改刷新 localLoadingDir 而非旧的 localDir。
func (a *app) refreshLocalDir() {
	target := a.localLoadingDir
	if target == "" {
		target = a.localDir
	}
	if target == "" {
		return
	}
	a.openLocal(target)
}

func listLocal(dir string) ([]localEntry, error) {
	dents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	entries := make([]localEntry, 0, len(dents))
	for _, d := range dents {
		info, err := d.Info()
		if err != nil {
			continue
		}
		// 不跟随符号链接，避免点进去绕回上级目录。
		entries = append(entries, localEntry{
			Name:    d.Name(),
			Path:    filepath.Join(dir, d.Name()),
			IsDir:   d.IsDir(),
			Size:    info.Size(),
			Mode:    info.Mode(),
			ModTime: info.ModTime(),
		})
	}
	slices.SortFunc(entries, func(a, b localEntry) int {
		if a.IsDir != b.IsDir {
			if a.IsDir {
				return -1
			}
			return 1
		}
		return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return entries, nil
}

func compareFileMeta(aDir, bDir bool, aName, bName string, aSize, bSize int64, aMod, bMod time.Time, sortBy int, desc bool) int {
	if aDir != bDir {
		if aDir {
			return -1
		}
		return 1
	}
	var c int
	switch sortBy {
	case fileSortSize:
		c = cmp.Compare(aSize, bSize)
	case fileSortTime:
		c = aMod.Compare(bMod)
	}
	if c == 0 {
		c = cmp.Compare(strings.ToLower(aName), strings.ToLower(bName))
	}
	if desc {
		return -c
	}
	return c
}

func filterLocalEntries(entries []localEntry, query string, sortBy int, desc, hideHidden bool) []localEntry {
	q := strings.ToLower(strings.TrimSpace(query))
	out := make([]localEntry, 0, len(entries))
	for _, e := range entries {
		if hideHidden && strings.HasPrefix(e.Name, ".") {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(e.Name), q) {
			continue
		}
		out = append(out, e)
	}
	if sortBy != fileSortName || desc {
		slices.SortFunc(out, func(a, b localEntry) int {
			return compareFileMeta(a.IsDir, b.IsDir, a.Name, b.Name, a.Size, b.Size, a.ModTime, b.ModTime, sortBy, desc)
		})
	}
	return out
}

func filterRemoteEntries(entries []sshconn.Entry, query string, sortBy int, desc, hideHidden bool) []sshconn.Entry {
	q := strings.ToLower(strings.TrimSpace(query))
	out := make([]sshconn.Entry, 0, len(entries))
	for _, e := range entries {
		if hideHidden && strings.HasPrefix(e.Name, ".") {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(e.Name), q) {
			continue
		}
		out = append(out, e)
	}
	if sortBy != fileSortName || desc {
		slices.SortFunc(out, func(a, b sshconn.Entry) int {
			return compareFileMeta(a.IsDir, b.IsDir, a.Name, b.Name, a.Size, b.Size, a.ModTime, b.ModTime, sortBy, desc)
		})
	}
	return out
}

func formatShortTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	if t.Year() == time.Now().Year() {
		return t.Format("01-02 15:04")
	}
	return t.Format("2006-01-02")
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func (a *app) cdTerminalToRemoteDir(t *tab) {
	if t == nil || t.local || t.dir == "" {
		return
	}
	if t.focus == nil || t.focus.term == nil || t.focus.ended {
		a.toast(ui.Toast{Title: locales.RemoteCdDisconnected(), Type: "error"})
		return
	}
	t.followed = t.dir
	t.focus.term.Send([]byte("cd " + shellSingleQuote(t.dir) + "\n"))
	t.focus.termEl.Focus()
	a.toast(ui.Toast{Title: locales.RemoteCdDone(path.Base(t.dir))})
}

type localQuickDir struct {
	label string
	path  string
}

var cachedUserHome = sync.OnceValues(os.UserHomeDir)

func (a *app) localQuickDirs(t *tab) []localQuickDir {
	home, homeErr := cachedUserHome()
	var cwd string
	if t != nil && t.local && t.focus != nil && t.focus.term != nil {
		cwd = t.focus.term.Dir()
	}
	cacheKey := home + "\x00" + cwd
	if a.localQuickCacheKey == cacheKey && a.localQuickCached != nil {
		return a.localQuickCached
	}
	out := make([]localQuickDir, 0, 5)
	seen := map[string]bool{}
	add := func(label, p string) {
		if p == "" {
			return
		}
		cleaned := filepath.Clean(p)
		if seen[cleaned] {
			return
		}
		info, err := os.Stat(cleaned)
		if err != nil || !info.IsDir() {
			return
		}
		seen[cleaned] = true
		out = append(out, localQuickDir{label: label, path: cleaned})
	}
	if homeErr == nil {
		add(locales.LocalQuickHome(), home)
		add(locales.LocalQuickDownloads(), filepath.Join(home, "Downloads"))
		add(locales.LocalQuickDesktop(), filepath.Join(home, "Desktop"))
		add(locales.LocalQuickDocuments(), filepath.Join(home, "Documents"))
	}
	if cwd != "" {
		add(locales.LocalQuickTermDir(), cwd)
	}
	a.localQuickCacheKey = cacheKey
	a.localQuickCached = out
	return out
}

// acceptPaneDrop 把拖到另一栏的文件传过去。同一栏里松开什么都不做。
// 传到远端时沿用上传的替换确认；下到本机时若同名普通文件已存在则询问替换，目录冲突继续拒绝。
func (a *app) acceptPaneDrop(t *tab, destLocal bool, destDir string, item paneDrag) {
	if t == nil || item.local == destLocal || destDir == "" || item.name == "" || item.path == "" {
		return
	}
	if item.local {
		if t.local || t.files == nil {
			return
		}
		if item.dir {
			a.planFolderUpload(t, item.path, destDir)
			return
		}
		a.uploadTo(t, item.path, path.Join(destDir, item.name))
		return
	}
	if t.local || t.files == nil {
		return
	}
	if err := validateFileName(item.name); err != nil {
		a.toast(ui.Toast{Title: "无法下载这个文件", Description: err.Error(), Type: "error"})
		return
	}
	local := filepath.Join(destDir, item.name)
	if info, err := os.Lstat(local); err == nil {
		if item.dir || info.IsDir() {
			a.toast(ui.Toast{Title: "没有下载 " + item.name, Description: "本地已经有同名的文件或文件夹，请先把原来的移走。", Type: "error"})
			return
		}
		a.pendingDownloads = append(a.pendingDownloads, &pendingDownload{
			tab: t, remotePath: item.path, localPath: local, fileName: item.name,
		})
		a.emitPendingDownloads()
		return
	}
	if item.dir {
		a.runFolderDownload(t, item.path, local, item.name)
		return
	}
	// 拖放时先查一次是为了即时反馈；下载完成、改名落盘前 DownloadIfAbsent
	// 会再查一次，兜住“检查之后、落盘之前”本地出现同名文件的窗口。
	a.runTransfer(t, transferDownload, item.path, local, item.name, true)
}

// drawerPath 返回文件抽屉标题栏显示的路径；路径过长时保留末尾层级，避免右端截断遮住当前目录名。
func drawerPath(p string) string {
	if len(p) <= 38 {
		return p
	}
	return shortPath(p)
}

// toggleRemoteBookmark 收藏或取消收藏当前远程目录到主机记录。
func (a *app) toggleRemoteBookmark(t *tab) {
	if t == nil || t.local || t.dir == "" {
		return
	}
	h, ok := a.hostByID(t.host.ID)
	if !ok {
		return
	}
	dir := path.Clean(t.dir)
	next := slices.Clone(h.Bookmarks)
	if idx := slices.Index(next, dir); idx >= 0 {
		next = slices.Delete(next, idx, idx+1)
	} else {
		next = append(next, dir)
	}
	h.Bookmarks = next
	if err := a.apply(hostChange(h)); err != nil {
		a.toast(ui.Toast{Title: "保存目录书签失败", Description: err.Error(), Type: "error"})
		return
	}
	updated := t.host
	updated.Bookmarks = slices.Clone(next)
	t.setHost(updated)
}

func (a *app) removeRemoteBookmark(t *tab, dir string) {
	if t == nil {
		return
	}
	h, ok := a.hostByID(t.host.ID)
	if !ok {
		return
	}
	next := slices.DeleteFunc(slices.Clone(h.Bookmarks), func(b string) bool { return b == dir })
	h.Bookmarks = next
	if err := a.apply(hostChange(h)); err != nil {
		a.toast(ui.Toast{Title: "删除目录书签失败", Description: err.Error(), Type: "error"})
		return
	}
	updated := t.host
	updated.Bookmarks = slices.Clone(next)
	t.setHost(updated)
}

func fileToolIconButton[L ui.StringValue](icon string, label L, fn func()) ui.Element {
	return ui.ButtonBase().
		Style(style.Width(24), style.Height(24), style.Align(style.Center), style.Justify(style.Center), style.Radius(design.RadiusRow-2), style.NoShrink(true), design.Hover, hoverBgAttr).
		Label(label).Tooltip(label).
		Children(func() {
			ui.Icon(design.Icon(icon)).Style(style.FontSize(13), style.TextColor(style.Palette.TextMuted))
		}).
		OnClick(fn)
}

func fileFilterSubbar(keyPrefix string, filter *ui.Signal[string], filterLabel, clearLabel, hiddenLabel, sortLabel string, sortBy *ui.Signal[int], sortDesc, hideHidden *ui.Signal[bool], disabled func() bool) {
	ui.Row().Key(keyPrefix+"Subbar").Style(style.Height(28), style.NoShrink(true), style.Padding(0, 10, 4, 10), style.Gap(4), style.Align(style.Center), style.BorderColor(design.ColorHairline), style.BorderWidth(0, 0, 1, 0)).Children(func() {
		ui.Row().Style(style.Height(22), style.Grow(1), style.MinWidth(0), style.Padding(0, 4, 0, 6), style.Gap(4), style.Align(style.Center), style.Radius(4), style.Background(design.ColorChip)).Children(func() {
			ui.Icon(design.Icon("search")).Style(style.FontSize(12), style.TextColor(design.ColorTextFaint), style.NoShrink(true))
			ui.TextInput(filter).Placeholder(locales.FileFilterPlaceholder()).
				Key(keyPrefix+"FilterInput").Label(filterLabel).Disabled(disabled).
				Style(style.Grow(1), style.MinWidth(0), style.FontSize(design.TextSmall-1), style.BorderWidth(0), style.BorderColor(style.Transparent), style.Background(style.Transparent))
			ui.Show(func() bool { return filter.Get() != "" }, func() {
				ui.ButtonBase().Key(keyPrefix+"FilterClear").Label(clearLabel).Tooltip(clearLabel).
					Style(style.Width(18), style.Height(18), style.Align(style.Center), style.Justify(style.Center), style.Radius(4), style.NoShrink(true), design.Hover, hoverBgAttr).
					Children(func() {
						ui.Icon(design.Icon("x")).Style(style.FontSize(11), style.TextColor(design.ColorTextFaint))
					}).
					OnClick(func() { filter.Set("") })
			})
		})
		hiddenTip := func() string {
			if hideHidden.Get() {
				return locales.FileShowDotfiles()
			}
			return locales.FileHideDotfiles()
		}
		ui.ButtonBase().Key(keyPrefix+"ToggleHidden").
			Style(
				style.Width(22), style.Height(22),
				style.Align(style.Center), style.Justify(style.Center), style.Radius(4), style.NoShrink(true),
				design.Hover, hoverBgAttr,
				style.When(hideHidden, accentSoftAttr),
			).
			Label(hiddenLabel).Tooltip(hiddenTip).Disabled(disabled).
			Children(func() {
				ui.Show(hideHidden, func() {
					ui.Icon(design.Icon("eye-off")).Style(style.FontSize(12), style.TextColor(style.Palette.TextMuted))
				}, func() {
					ui.Icon(design.Icon("eye")).Style(style.FontSize(12), style.TextColor(style.Palette.TextMuted))
				})
			}).
			OnClick(func() { hideHidden.Set(!hideHidden.Peek()) })

		sortActive := func() bool { return sortBy.Get() != fileSortName || sortDesc.Get() }
		ui.ButtonBase().Key(keyPrefix+"SortBtn").
			Style(
				style.Width(22), style.Height(22),
				style.Align(style.Center), style.Justify(style.Center), style.Radius(4), style.NoShrink(true),
				design.Hover, hoverBgAttr,
				style.When(sortActive, accentSoftAttr),
			).
			Label(sortLabel).Tooltip(sortLabel).Disabled(disabled).
			Children(func() {
				ui.Icon(design.Icon("arrow-up-down")).Style(style.FontSize(12), style.TextColor(style.Palette.TextMuted))
			}).
			PopoverMenuButton(func(m *ui.Menu) {
				styleGlassMenu(m)
				curBy := sortBy.Peek()
				curDesc := sortDesc.Peek()
				nameLabel := locales.FileSortName()
				sizeLabel := locales.FileSortSize()
				timeLabel := locales.FileSortTime()
				if curBy == fileSortName {
					nameLabel = "✓ " + nameLabel
				}
				if curBy == fileSortSize {
					sizeLabel = "✓ " + sizeLabel
				}
				if curBy == fileSortTime {
					timeLabel = "✓ " + timeLabel
				}
				m.Item(nameLabel).OnClick(func() { sortBy.Set(fileSortName) })
				m.Item(sizeLabel).OnClick(func() { sortBy.Set(fileSortSize) })
				m.Item(timeLabel).OnClick(func() { sortBy.Set(fileSortTime) })
				m.Separator()
				descLabel := locales.FileSortDescending()
				if curDesc {
					descLabel = "✓ " + descLabel
				}
				m.Item(descLabel).OnClick(func() { sortDesc.Set(!curDesc) })
			}, menuButtonOptions())
	})
}

func (a *app) localColumn(t *tab) {
	dragOver := ui.NewSignal(false)
	col := ui.Column().Key("localPane").
		Style(
			style.Grow(1), style.MinWidth(0), style.MinHeight(0),
			style.When(dragOver, paneDropHighlight),
		).
		OnDrop(func(item paneDrag, _ ui.Point) {
			dragOver.Set(false)
			a.acceptPaneDrop(t, true, a.localDir, item)
		}).
		OnDragOver(func(over paneDrag, inside bool) {
			dragOver.Set(inside && !over.local)
		})

	noDir := func() bool { return a.localDirSig.Get() == "" }
	noParent := func() bool {
		dir := a.localDirSig.Get()
		return dir == "" || filepath.Dir(dir) == dir
	}

	col.Children(func() {
		ui.Row().Style(style.Height(32), style.NoShrink(true), style.Padding(4, 6, 0, 14), style.Gap(2), style.Align(style.Center)).Children(func() {
			ui.Text(locales.ViewLocal()).Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
			fileToolIconButton("file-plus", locales.LocalNewFile(), a.openLocalNewFile).
				Disabled(noDir)
			fileToolIconButton("folder-plus", locales.LocalNewFolder(), a.openLocalNewFolder).
				Disabled(noDir)
			fileToolIconButton("arrow-up", locales.LocalParentDirectory(), func() {
				if p := filepath.Dir(a.localDir); p != "" && p != a.localDir {
					a.openLocal(p)
				}
			}).Disabled(noParent)
			fileToolIconButton("refresh-cw", locales.LocalRefresh(), func() { a.refreshLocalDir() }).
				Disabled(noDir)
		})
		ui.Row().Style(style.Height(26), style.NoShrink(true), style.Padding(0, 6, 2, 14), style.Gap(2), style.Align(style.Center)).Children(func() {
			ui.Show(a.editingLocalPath, func() {
				in := ui.TextInput(a.localPathDraft).
					OnSubmit(func() {
						target := strings.TrimSpace(a.localPathDraft.Peek())
						a.editingLocalPath.Set(false)
						if target != "" {
							a.openLocal(target)
						}
					}).
					Key("localPathInput").
					Style(style.Height(22), style.Grow(1), style.MinWidth(0), style.FontSize(design.TextSmall)).
					AutoFocus()
				in.OnFocus(func(focused bool) {
					if !focused {
						a.editingLocalPath.Set(false)
					}
				})
				in.OnShortcut(0, ui.KeyEscape, func() {
					a.editingLocalPath.Set(false)
				})
			}, func() {
				titleFn := func() string {
					dir := a.localDirSig.Get()
					if dir == "" || dir == "." {
						return locales.ThisMachine()
					}
					return drawerPath(filepath.ToSlash(dir))
				}
				ui.ButtonBase().Key("editLocalPath").Label(locales.LocalEditPath()).Tooltip(a.localDirSig).
					Style(style.Height(22), style.Grow(1), style.MinWidth(0), style.Justify(style.Start), style.Align(style.Center), style.Radius(4), design.Hover, hoverBgAttr).
					Disabled(noDir).
					Children(func() {
						ui.Text(titleFn).Key("localTitle").Style(style.FontSize(design.TextSmall), style.FontWeight(600), style.Grow(1), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…")).TruncateStart()
					}).
					OnClick(func() {
						a.editingLocalPath.Set(true)
						a.localPathDraft.Set(a.localDir)
					})
				hasQuickDirs := func() bool {
					_ = a.localQuickRev.Get()
					if t != nil {
						_ = t.focusSig.Get()
					}
					return len(a.localQuickDirs(t)) > 0
				}
				ui.ButtonBase().Key("localBookmarks").
					Style(style.Width(22), style.Height(22), style.Align(style.Center), style.Justify(style.Center), style.Radius(4), style.NoShrink(true), design.Hover, hoverBgAttr).
					Label(locales.LocalQuickDirs()).Tooltip(locales.LocalQuickDirsTooltip()).
					Disabled(func() bool { return !hasQuickDirs() }).
					Children(func() {
						ui.Icon(design.Icon("bookmark")).Style(style.FontSize(13), style.TextColor(style.Palette.TextMuted))
					}).
					PopoverMenuButton(func(m *ui.Menu) {
						styleGlassMenu(m)
						for _, q := range a.localQuickDirs(t) {
							dir := q.path
							m.Item(q.label + "  " + drawerPath(filepath.ToSlash(dir))).OnClick(func() {
								a.openLocal(dir)
							})
						}
					}, menuButtonOptions())
			})
		})
		fileFilterSubbar("local", a.localFilter, "筛选本地文件", "清除本地筛选", "本地隐藏文件", "本地排序方式",
			a.localSortBy, a.localSortDesc, a.localHideHidden, noDir)
		ui.Show(func() bool { return a.localErrSig.Get() != "" }, func() {
			ui.Row().Style(style.Padding(8, 14), style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(a.localErrSig).Style(style.TextColor(design.ColorDanger), style.FontSize(design.TextSmall), style.Grow(1), style.MinWidth(0)).Selectable()
				ui.Button("重试").Key("localRetry").Style(style.Height(22), style.Padding(0, 8), style.NoShrink(true)).OnClick(func() {
					a.localErr = ""
					target := a.localFailedDir
					if target == "" {
						target = a.localDir
					}
					a.localFailedDir = ""
					a.emitLocalFiles()
					if target != "" {
						a.openLocal(target)
					} else {
						a.localGen = 0
						a.localLoadingDir = ""
						a.ensureLocalList()
					}
				})
			})
		})
		entriesMemo := ui.NewMemoFunc(func() []localEntry {
			return filterLocalEntries(a.localEntriesSig.Get(), a.localFilter.Get(), a.localSortBy.Get(), a.localSortDesc.Get(), a.localHideHidden.Get())
		}, nil)
		ui.Show(func() bool { return len(entriesMemo.Get()) > 0 }, func() {
			ui.List(entriesMemo, func(e localEntry) string { return e.Path }, func(entry localEntry, _ ui.ListRow) {
				a.localFileRow(t, entry)
			}).RowHeight(28).Style(style.Grow(1), style.MinHeight(0), style.Padding(6, 6, 8, 6))
		}, func() {
			ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Padding(6, 6, 8, 6)).Children(func() {
				ui.Show(func() bool {
					_ = a.localEntriesSig.Get()
					return a.localErrSig.Get() == "" && a.localGen > 0
				}, func() {
					ui.DynamicOn(func() int {
						raw := a.localEntriesSig.Get()
						if len(raw) == 0 {
							return 0
						}
						if a.localFilter.Get() == "" && a.localHideHidden.Get() {
							return 1
						}
						return 2
					}, func(kind int) {
						switch kind {
						case 0:
							ui.Text(locales.LocalEmptyDirectory()).Style(style.TextColor(style.Palette.TextMuted), style.Padding(8, 8))
						case 1:
							ui.Column().Style(style.Padding(8, 8), style.Gap(6), style.Align(style.Start)).Children(func() {
								ui.Text(func() string {
									return fmt.Sprintf("已隐藏 %d 个以 . 开头的项目", len(a.localEntriesSig.Get()))
								}).Style(style.TextColor(style.Palette.TextMuted), style.FontSize(design.TextSmall))
								ui.Button("显示隐藏文件").Key("localShowHidden").Style(style.Height(24), style.Padding(0, 10)).OnClick(func() {
									a.localHideHidden.Set(false)
								})
							})
						default:
							ui.Column().Style(style.Padding(8, 8), style.Gap(6), style.Align(style.Start)).Children(func() {
								ui.Text(locales.FileNoMatches()).Style(style.TextColor(style.Palette.TextMuted))
								ui.Button("清除筛选").Key("localResetFilter").Style(style.Height(24), style.Padding(0, 10)).OnClick(func() {
									a.localFilter.Set("")
									a.localHideHidden.Set(false)
								})
							})
						}
					})
				})
			})
		})
	})
}

func (a *app) localFileRow(t *tab, entry localEntry) {
	c := ui.Current()
	menu := func(m *ui.Menu) {
		styleGlassMenu(m)
		canUpload := t != nil && !t.local && t.files != nil && t.dir != ""
		if entry.IsDir {
			m.Item(locales.ViewOpen()).OnClick(func() { a.openLocal(entry.Path) })
			m.Item(locales.ViewUploadFolder()).Disabled(!canUpload).OnClick(func() {
				a.planFolderUpload(t, entry.Path, t.dir)
			})
		} else {
			m.Item(locales.Edit()).OnClick(func() { a.openLocalEditor(entry.Path, entry.Name) })
			m.Item(locales.ViewUploadFile()).Disabled(!canUpload).OnClick(func() {
				a.uploadTo(t, entry.Path, path.Join(t.dir, entry.Name))
			})
		}
		m.Separator()
		m.Item(locales.Rename()).OnClick(func() { a.openLocalRenameFile(entry.Path, entry.Name) })
		m.Item(locales.ViewCopyPath()).OnClick(func() {
			c.WriteClipboard(entry.Path)
			a.toast(ui.Toast{Title: locales.ViewPathCopied()})
		})
		m.Item(locales.Delete()).Danger().OnClick(func() { a.askDeleteLocalFile(entry.Path, entry.Name, entry.IsDir) })
	}

	ui.Row().Key("localLine:"+entry.Path).
		Group().
		Style(
			style.Align(style.Center),
			style.Radius(design.RadiusRow-2),
			style.Padding(0, 2, 0, 0),
			design.Hover, hoverBgAttr,
		).
		Children(func() {
			dropOver := ui.NewSignal(false)
			// 标签带上“本地”，和远端同名文件同时出现时，点击和读屏不会撞在一起。
			row := ui.ButtonBase().Key("local:"+entry.Path).Label("本地 "+entry.Name).Tooltip(entry.Name).
				Style(
					style.Height(28), style.Grow(1), style.MinWidth(0),
					style.Padding(0, 6, 0, 8), style.Gap(6),
					style.Justify(style.Start), style.Align(style.Center),
					style.Radius(design.RadiusRow-2),
					style.When(dropOver, accentSoftAttr),
				).
				PopoverMenu(menu)
			row.Drag(paneDrag{local: true, path: entry.Path, name: entry.Name, dir: entry.IsDir})
			if entry.IsDir {
				row.OnDrop(func(item paneDrag, _ ui.Point) {
					dropOver.Set(false)
					a.acceptPaneDrop(t, true, entry.Path, item)
				})
				row.OnDragOver(func(over paneDrag, inside bool) {
					dropOver.Set(inside && over.path != entry.Path)
				})
				row.OnClick(func() { a.openLocal(entry.Path) })
			} else {
				row.OnPointer(func(ev ui.PointerEvent) {
					if ev.Kind == ui.PointerPress && ev.Button == 0 && ev.Clicks >= 2 {
						a.openLocalEditor(entry.Path, entry.Name)
					}
				})
			}
			row.Children(func() {
				icon := "file"
				color := design.ColorTextFaint
				if entry.IsDir {
					icon, color = "folder", style.Palette.Accent
				}
				ui.Icon(design.Icon(icon)).Style(style.FontSize(14), style.TextColor(color), style.NoShrink(true))
				ui.Text(entry.Name).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…"))
				if !entry.IsDir {
					ui.Text(formatSize(entry.Size)).Style(style.FontSize(design.TextSmall-1), style.TextColor(design.ColorTextFaint), style.FontFeatures("tnum"), style.NoShrink(true))
				}
				if !entry.ModTime.IsZero() {
					ui.Show(func() bool { return a.paneWidth(true) >= 240 }, func() {
						ui.Text(formatShortTime(entry.ModTime)).Style(style.FontSize(design.TextSmall-1), style.TextColor(design.ColorTextFaint), style.FontFeatures("tnum"), style.NoShrink(true))
					})
				}
			})
			ui.ButtonBase().Key("localFileMore:"+entry.Path).Label("更多本地操作 "+entry.Name).
				Style(
					style.Width(22), style.Height(22),
					style.Align(style.Center), style.Justify(style.Center),
					style.Radius(4), style.NoShrink(true),
					style.Opacity(0),
					style.GroupHover(style.Opacity(1)),
					design.Hover, hoverBgAttr,
					style.FocusVisible(style.Opacity(1)),
				).
				PopoverMenuButton(menu, menuButtonOptions()).
				Children(func() {
					ui.Icon(design.Icon("ellipsis")).Style(style.FontSize(13), style.TextColor(style.Palette.TextMuted))
				})
		})
}

func (a *app) effectiveFilesWidth() float32 {
	w := a.filesWidth.Get()
	if w <= 0 {
		return 560
	}
	return w
}

func (a *app) paneWidth(isLocal bool) float32 {
	total := a.effectiveFilesWidth()
	pct := a.filesSplit.Get()
	if pct <= 0 {
		pct = 50
	}
	pct = min(max(pct, 20), 80)
	if isLocal {
		return total * pct / 100
	}
	return total * (100 - pct) / 100
}

func findHostInSlice(hostList []hosts.Host, id string) (hosts.Host, bool) {
	if id == "" {
		return hosts.Host{}, false
	}
	idx := slices.IndexFunc(hostList, func(h hosts.Host) bool { return h.ID == id })
	if idx < 0 {
		return hosts.Host{}, false
	}
	return hostList[idx], true
}

func (a *app) remoteColumn(t *tab) {
	dragOver := ui.NewSignal(false)
	fileDragOver := ui.NewSignal(false)

	bookmarksFor := func(track bool) ([]string, bool) {
		var h hosts.Host
		var hostList []hosts.Host
		if track {
			h = t.hostSig.Get()
			hostList = a.hostsSig.Get()
		} else {
			h = t.host
			hostList = a.hosts
		}
		if savedHost, ok := findHostInSlice(hostList, h.ID); ok {
			return savedHost.Bookmarks, true
		}
		return h.Bookmarks, false
	}

	col := ui.Column().Key("remotePane").
		Style(
			style.Grow(1), style.MinWidth(0), style.MinHeight(0),
			style.When(dragOver, paneDropHighlight),
		).
		OnDrop(func(item paneDrag, _ ui.Point) {
			dragOver.Set(false)
			a.acceptPaneDrop(t, false, t.dir, item)
		}).
		OnDragOver(func(over paneDrag, inside bool) {
			dragOver.Set(inside && over.local)
		}).
		OnFileDrop(func(files []string) {
			fileDragOver.Set(false)
			if !t.local && t.dir != "" && len(files) > 0 {
				a.uploadInto(t, t.dir, files)
			}
		}).
		OnFileDragOver(func(over bool) {
			fileDragOver.Set(over && !t.local && t.dir != "")
		})

	noRemoteDir := func() bool { return t.dirSig.Get() == "" || t.local }
	noRemoteParent := func() bool {
		d := t.dirSig.Get()
		return d == "" || d == "/"
	}

	col.Children(func() {
		ui.Row().Style(style.Height(32), style.NoShrink(true), style.Padding(4, 6, 0, 14), style.Gap(2), style.Align(style.Center)).Children(func() {
			ui.Text(locales.ViewRemote()).Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
			fileToolIconButton("plus", locales.ViewUploadFile(), func() { a.startUpload(t) }).Disabled(noRemoteDir)
			fileToolIconButton("folder-up", locales.ViewUploadFolder(), func() { a.startUploadFolder(t) }).Disabled(noRemoteDir)
			fileToolIconButton("file-plus", locales.NewFile(), func() { a.openNewFile(t) }).Disabled(noRemoteDir)
			fileToolIconButton("folder-plus", locales.NewFolder(), func() { a.openNewFolder(t) }).Disabled(noRemoteDir)
			fileToolIconButton("arrow-up", locales.ViewParentDirectory(), func() { a.openDir(t, path.Dir(t.dir)) }).Disabled(noRemoteParent)
			fileToolIconButton("refresh-cw", locales.ViewRefresh(), func() { a.refreshRemoteDir(t) }).Disabled(func() bool { return t.dirSig.Get() == "" })
		})
		ui.Row().Style(style.Height(26), style.NoShrink(true), style.Padding(0, 6, 2, 14), style.Gap(2), style.Align(style.Center)).Children(func() {
			ui.Show(func() bool {
				_ = t.dirSig.Get()
				return a.editingRemotePath.Get() && !t.local && t.files != nil
			}, func() {
				in := ui.TextInput(a.remotePathDraft).
					OnSubmit(func() {
						target := strings.TrimSpace(a.remotePathDraft.Peek())
						a.editingRemotePath.Set(false)
						if target != "" {
							a.openDir(t, target)
						}
					}).
					Key("remotePathInput").
					Style(style.Height(22), style.Grow(1), style.MinWidth(0), style.FontSize(design.TextSmall)).
					AutoFocus()
				in.OnFocus(func(focused bool) {
					if !focused {
						a.editingRemotePath.Set(false)
					}
				})
				in.OnShortcut(0, ui.KeyEscape, func() {
					a.editingRemotePath.Set(false)
				})
			}, func() {
				titleFn := func() string {
					d := t.dirSig.Get()
					if d == "" {
						return locales.ViewFiles()
					}
					return drawerPath(d)
				}
				ui.ButtonBase().Key("editRemotePath").Label(locales.RemoteEditPath()).Tooltip(t.dirSig).
					Style(style.Height(22), style.Grow(1), style.MinWidth(0), style.Justify(style.Start), style.Align(style.Center), style.Radius(4), design.Hover, hoverBgAttr).
					Disabled(func() bool { return t.dirSig.Get() == "" || t.local || t.files == nil }).
					Children(func() {
						ui.Text(titleFn).Key("filesTitle").Style(style.FontSize(design.TextSmall), style.FontWeight(600), style.Grow(1), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…")).TruncateStart()
					}).
					OnClick(func() {
						a.editingRemotePath.Set(true)
						a.remotePathDraft.Set(t.dir)
					})
				bmActive := func() bool {
					bookmarks, saved := bookmarksFor(true)
					d := t.dirSig.Get()
					return saved && d != "" && slices.Contains(bookmarks, path.Clean(d))
				}
				bmDisabled := func() bool {
					_, saved := bookmarksFor(true)
					return t.dirSig.Get() == "" || t.local || !saved
				}
				ui.ButtonBase().Key("remoteBookmarks").
					Style(
						style.Width(22), style.Height(22),
						style.Align(style.Center), style.Justify(style.Center), style.Radius(4), style.NoShrink(true),
						design.Hover, hoverBgAttr,
						style.When(bmActive, accentSoftAttr),
					).
					Label("远程目录书签").Tooltip("远程目录书签").Disabled(bmDisabled).
					Children(func() {
						ui.Icon(design.Icon("bookmark")).Style(style.FontSize(13), style.TextColor(style.Palette.TextMuted))
					}).
					PopoverMenuButton(func(m *ui.Menu) {
						styleGlassMenu(m)
						bookmarks, _ := bookmarksFor(false)
						curDir := path.Clean(t.dir)
						toggleLabel := "收藏当前目录"
						if slices.Contains(bookmarks, curDir) {
							toggleLabel = "取消收藏当前目录"
						}
						m.Item(toggleLabel).Disabled(t.dir == "").OnClick(func() {
							a.toggleRemoteBookmark(t)
						})
						if len(bookmarks) > 0 {
							m.Separator()
							for _, bm := range bookmarks {
								dir := bm
								m.Item(dir).OnClick(func() {
									a.openDir(t, dir)
								})
							}
							m.Separator()
							m.Submenu("删除书签", func(sub *ui.Menu) {
								for _, bm := range bookmarks {
									dir := bm
									sub.Item(dir).OnClick(func() {
										a.removeRemoteBookmark(t, dir)
									})
								}
							})
						}
					}, menuButtonOptions())

				pinTip := func() string {
					if t.filesPinned.Get() {
						return locales.RemoteUnpinDir()
					}
					return locales.RemotePinDir()
				}
				ui.ButtonBase().Key("remotePin").
					Style(
						style.Width(22), style.Height(22),
						style.Align(style.Center), style.Justify(style.Center), style.Radius(4), style.NoShrink(true),
						design.Hover, hoverBgAttr,
						style.When(t.filesPinned, accentSoftAttr),
					).
					Label(pinTip).Tooltip(pinTip).Disabled(func() bool {
					_ = t.dirSig.Get()
					return t.local || t.files == nil
				}).
					Children(func() {
						ui.Show(t.filesPinned, func() {
							ui.Icon(design.Icon("pin-off")).Style(style.FontSize(13), style.TextColor(style.Palette.TextMuted))
						}, func() {
							ui.Icon(design.Icon("pin")).Style(style.FontSize(13), style.TextColor(style.Palette.TextMuted))
						})
					}).
					OnClick(func() {
						pinned := !t.filesPinned.Peek()
						t.filesPinned.Set(pinned)
						if !pinned {
							a.followCwd(t)
						}
					})

				fileToolIconButton("terminal", locales.RemoteCdTerminal(), func() {
					a.cdTerminalToRemoteDir(t)
				}).Style(style.Width(22), style.Height(22)).Disabled(func() bool {
					f := t.focusSig.Get()
					return t.local || t.dirSig.Get() == "" || f == nil || f.ended
				})
			})
		})
		fileFilterSubbar("remote", t.filesFilter, "筛选远程文件", "清除远程筛选", "远程隐藏文件", "远程排序方式",
			t.filesSortBy, t.filesSortDesc, t.filesHideHidden, noRemoteDir)
		ui.Show(func() bool { return t.scanningFoldersSig.Get() > 0 }, func() {
			ui.Row().Key("scanningFoldersHint").Style(style.Padding(4, 14), style.Gap(6), style.Align(style.Center)).Children(func() {
				loading.Arc(loading.Options{Size: 12, Color: style.Palette.Accent}).Label("正在扫描文件夹").Style(style.NoShrink(true))
				ui.Text("正在扫描文件夹…").Style(style.FontSize(design.TextSmall), style.TextColor(style.Palette.TextMuted))
			})
		})
		ui.Show(func() bool { return t.filesErrorSig.Get() != "" }, func() {
			ui.Row().Style(style.Padding(8, 14), style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(t.filesErrorSig).Style(style.TextColor(design.ColorDanger), style.FontSize(design.TextSmall), style.Grow(1), style.MinWidth(0)).Selectable()
				ui.Button("重试").Key("remoteRetry").Style(style.Height(22), style.Padding(0, 8), style.NoShrink(true)).OnClick(func() {
					t.filesError = ""
					t.emitFilesState()
					if t.files == nil {
						a.ensureFiles(t)
						return
					}
					target := t.filesFailedDir
					if target == "" {
						target = t.dir
					}
					if target == "" {
						target = "."
					}
					t.filesFailedDir = ""
					a.openDir(t, target)
				})
			})
		})
		ui.Show(t.filesBusySig, func() {
			ui.Row().Style(style.Padding(10, 14), style.Gap(6), style.Align(style.Center)).Children(func() {
				loading.Arc(loading.Options{Size: 13, Color: style.Palette.Accent}).Label(locales.ViewOpeningFiles()).Style(style.NoShrink(true))
				ui.Text(locales.ViewOpeningFiles()).Style(style.TextColor(style.Palette.TextMuted))
			})
		})
		if t.local {
			ui.Text(locales.ViewLocalFilesHint()).
				Style(style.TextColor(style.Palette.TextMuted), style.FontSize(design.TextSmall), style.Padding(10, 14))
		}
		entriesMemo := ui.NewMemoFunc(func() []sshconn.Entry {
			return filterRemoteEntries(t.entriesSig.Get(), t.filesFilter.Get(), t.filesSortBy.Get(), t.filesSortDesc.Get(), t.filesHideHidden.Get())
		}, nil)
		ui.Show(func() bool { return len(entriesMemo.Get()) > 0 }, func() {
			ui.List(entriesMemo, func(e sshconn.Entry) string { return e.Path }, func(entry sshconn.Entry, _ ui.ListRow) {
				a.fileRow(t, entry)
			}).RowHeight(28).Style(style.Grow(1), style.MinHeight(0), style.Padding(6, 6, 8, 6))
		}, func() {
			ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Padding(6, 6, 8, 6)).Children(func() {
				ui.Show(func() bool {
					_ = t.dirSig.Get()
					_ = t.filesBusySig.Get()
					return t.files != nil && t.filesErrorSig.Get() == "" && !t.local
				}, func() {
					ui.DynamicOn(func() int {
						raw := t.entriesSig.Get()
						if len(raw) == 0 {
							return 0
						}
						if t.filesFilter.Get() == "" && t.filesHideHidden.Get() {
							return 1
						}
						return 2
					}, func(kind int) {
						switch kind {
						case 0:
							ui.Text(locales.ViewEmptyDirectory()).Style(style.TextColor(style.Palette.TextMuted), style.Padding(8, 8))
						case 1:
							ui.Column().Style(style.Padding(8, 8), style.Gap(6), style.Align(style.Start)).Children(func() {
								ui.Text(func() string {
									return fmt.Sprintf("已隐藏 %d 个以 . 开头的项目", len(t.entriesSig.Get()))
								}).Style(style.TextColor(style.Palette.TextMuted), style.FontSize(design.TextSmall))
								ui.Button("显示隐藏文件").Key("remoteShowHidden").Style(style.Height(24), style.Padding(0, 10)).OnClick(func() {
									t.filesHideHidden.Set(false)
								})
							})
						default:
							ui.Column().Style(style.Padding(8, 8), style.Gap(6), style.Align(style.Start)).Children(func() {
								ui.Text(locales.FileNoMatches()).Style(style.TextColor(style.Palette.TextMuted))
								ui.Button("清除筛选").Key("remoteResetFilter").Style(style.Height(24), style.Padding(0, 10)).OnClick(func() {
									t.filesFilter.Set("")
									t.filesHideHidden.Set(false)
								})
							})
						}
					})
				})
			})
		})
		ui.Show(func() bool { return !t.local && t.dirSig.Get() != "" && fileDragOver.Get() }, func() {
			ui.Box().Key("remoteDropOverlay").Style(
				style.Position(style.Absolute), style.Top(0), style.Right(0), style.Bottom(0), style.Left(0),
				style.Background(style.Palette.Accent.Alpha(0.08)),
				style.BorderWidth(1.5),
				style.BorderColor(style.Palette.Accent.Alpha(0.6)),
				style.Justify(style.Center), style.Align(style.Center),
			).Children(func() {
				ui.Column().Style(
					style.Padding(10, 14), style.Gap(3), style.Align(style.Center),
					style.Radius(design.RadiusRow), style.BorderWidth(1),
					style.BorderColor(design.ColorCardBorder),
					style.Shadow(style.BoxShadow{X: 0, Y: 8, Blur: 24, Spread: -8, Color: design.ColorCardShadow}),
				).Material(glass.Glass{}).Children(func() {
					ui.Text(locales.ViewReleaseToUpload()).Style(style.FontWeight(600), style.FontSize(design.TextSmall))
					ui.Text(func() string { return locales.ViewUploadTo(shortPath(t.dirSig.Get())) }).
						Style(style.FontSize(design.TextSmall-1), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.MaxWidth(280)).
						TruncateStart()
				})
			})
		})
	})
}
