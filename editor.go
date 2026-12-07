package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"serval/core/ai"
	"serval/core/sshconn"
	"serval/design"
	"serval/locales"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// maxEditorBytes 是内置编辑器愿意读进内存的上限。
// 文本框要留着全文才能编辑，再大的文件就请用户下载后用别的程序打开。
const maxEditorBytes = 1 << 20

var errLocalFileChanged = errors.New("本地文件已变化")

// editorState 是正在编辑的远程或本地文本文件。字段只在主线程读写。
type editorState struct {
	open        *ui.Signal[bool]
	loading     bool
	loadingName string
	local       bool
	tab         *tab
	path, name  *ui.Signal[string]
	buf         *ui.TextBuffer
	// size 和 modUnix/modNano 是打开时（或上次成功保存时）文件的大小和修改时间。
	size    int64
	modUnix int64
	modNano int64
	// version 是上次和磁盘/远端一致时的文本版本。和 buf.Version() 不同就表示还没保存。
	version    uint64
	statusText *ui.Signal[string]
	dirty      *ui.Signal[bool]
	busy       *ui.Signal[bool]
	err        *ui.Signal[string]

	askDiscard        *ui.Signal[bool]
	askOverwrite      *ui.Signal[bool]
	closeAfterSave    bool
	closeTabAfterSave *tab
	// closeAfterDiscard 是“放弃修改”确认后要一并关闭的标签页。
	// 从标签页触发确认时记录；取消或从编辑器自己的关闭按钮触发时保持为空。
	closeAfterDiscard *tab
	skipDiscardAsk    bool
}

func (e *editorState) init() {
	if e.open != nil {
		return
	}
	e.open = ui.NewSignal(false)
	e.path = ui.NewSignal("")
	e.name = ui.NewSignal("")
	e.buf = ui.NewTextBuffer("")
	e.statusText = ui.NewSignal("")
	e.dirty = ui.NewSignal(false)
	e.busy = ui.NewSignal(false)
	e.err = ui.NewSignal("")
	e.askDiscard = ui.NewSignal(false)
	e.askOverwrite = ui.NewSignal(false)
}

func (e *editorState) syncFromBuffer() {
	if e.buf == nil {
		return
	}
	e.dirty.Set(e.buf.Version() != e.version)
	e.statusText.Set(editorStatusSummary(e.buf.String()))
}

func (e *editorState) reset() {
	e.init()
	e.loading = false
	e.loadingName = ""
	e.local = false
	e.tab = nil
	e.path.Set("")
	e.name.Set("")
	e.size = 0
	e.modUnix = 0
	e.modNano = 0
	if e.buf != nil {
		e.buf.Set("")
		e.version = e.buf.Version()
	} else {
		e.version = 0
	}
	e.statusText.Set("")
	e.dirty.Set(false)
	e.busy.Set(false)
	e.err.Set("")
	e.askDiscard.Set(false)
	e.askOverwrite.Set(false)
	e.closeAfterSave = false
	e.closeTabAfterSave = nil
	e.closeAfterDiscard = nil
	e.skipDiscardAsk = false
	e.open.Set(false)
}

func (a *app) openEditor(t *tab, remotePath, name string) {
	if t == nil || t.local || t.files == nil {
		return
	}
	ed := &a.editor
	ed.init()
	if ed.loading {
		if ed.loadingName != "" {
			a.toast(ui.Toast{Title: "正在打开 " + ed.loadingName + "，请稍候"})
		}
		return
	}
	if ed.open.Peek() && ed.dirty.Peek() {
		a.toast(ui.Toast{Title: "请先处理正在编辑的 " + ed.name.Peek()})
		return
	}
	if err := validateFileName(name); err != nil {
		a.toast(ui.Toast{Title: "不能编辑这个文件", Description: err.Error(), Type: "error"})
		return
	}
	ed.loading = true
	ed.loadingName = name
	files := t.files
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		data, mod, err := files.ReadLimited(ctx, remotePath, maxEditorBytes)
		a.post(func() {
			ed.loading = false
			ed.loadingName = ""
			if !slices.Contains(a.tabs, t) {
				return
			}
			if err != nil {
				a.toast(ui.Toast{Title: "不能编辑 " + name, Description: editorReason(err, false), Type: "error"})
				return
			}
			ed.reset()
			ed.tab = t
			ed.path.Set(remotePath)
			ed.name.Set(name)
			ed.buf.Set(string(data))
			ed.size = int64(len(data))
			ed.modUnix = mod.Unix()
			ed.version = ed.buf.Version()
			ed.syncFromBuffer()
			ed.open.Set(true)
		})
	}()
}

// openLocalEditor 在后台检查并读取本地文本文件，打开内置编辑器。
func (a *app) openLocalEditor(localPath, name string) {
	if localPath == "" {
		return
	}
	ed := &a.editor
	ed.init()
	if ed.loading {
		if ed.loadingName != "" {
			a.toast(ui.Toast{Title: "正在打开 " + ed.loadingName + "，请稍候"})
		}
		return
	}
	if ed.open.Peek() && ed.dirty.Peek() {
		a.toast(ui.Toast{Title: "请先处理正在编辑的 " + ed.name.Peek()})
		return
	}
	if err := validateFileName(name); err != nil {
		a.toast(ui.Toast{Title: "不能编辑这个文件", Description: err.Error(), Type: "error"})
		return
	}
	ed.loading = true
	ed.loadingName = name
	go func() {
		data, mod, err := readLocalLimited(localPath, maxEditorBytes)
		a.post(func() {
			ed.loading = false
			ed.loadingName = ""
			if !a.vaultOpen() {
				return
			}
			if err != nil {
				a.toast(ui.Toast{Title: "不能编辑 " + name, Description: editorReason(err, true), Type: "error"})
				return
			}
			ed.reset()
			ed.local = true
			ed.path.Set(localPath)
			ed.name.Set(name)
			ed.buf.Set(string(data))
			ed.size = int64(len(data))
			ed.modUnix = mod.unix
			ed.modNano = mod.nano
			ed.version = ed.buf.Version()
			ed.syncFromBuffer()
			ed.open.Set(true)
		})
	}()
}

func readLocalLimited(localPath string, limit int64) ([]byte, editorMod, error) {
	f, err := os.Open(localPath)
	if err != nil {
		return nil, editorMod{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, editorMod{}, err
	}
	if !info.Mode().IsRegular() {
		return nil, editorMod{}, errors.New("只能编辑普通文件")
	}
	if info.Size() > limit {
		return nil, editorMod{}, sshconn.ErrFileTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, editorMod{}, err
	}
	if int64(len(data)) > limit {
		return nil, editorMod{}, sshconn.ErrFileTooLarge
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return nil, editorMod{}, sshconn.ErrNotText
	}
	return data, editorMod{size: int64(len(data)), unix: info.ModTime().Unix(), nano: info.ModTime().UnixNano()}, nil
}

func writeLocalFile(localPath string, data []byte, expectSize, expectNano int64, force bool) (editorMod, error) {
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return editorMod{}, sshconn.ErrNotText
	}
	info, err := os.Lstat(localPath)
	if err != nil {
		return editorMod{}, err
	}
	if !info.Mode().IsRegular() {
		return editorMod{}, errors.New("本地路径已经不是普通文件，没有保存")
	}
	if !force && (info.Size() != expectSize || info.ModTime().UnixNano() != expectNano) {
		return editorMod{}, errLocalFileChanged
	}
	dir := filepath.Dir(localPath)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(localPath)+".*.tmp")
	if err != nil {
		return editorMod{}, fmt.Errorf("创建临时文件失败: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			tmp.Close()
			os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return editorMod{}, fmt.Errorf("写入临时文件失败: %w", err)
	}
	_ = tmp.Chmod(info.Mode().Perm())
	if err := tmp.Sync(); err != nil {
		return editorMod{}, fmt.Errorf("写入临时文件失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return editorMod{}, fmt.Errorf("写入临时文件失败: %w", err)
	}
	if err := os.Rename(tmpName, localPath); err != nil {
		return editorMod{}, fmt.Errorf("保存本地文件失败: %w", err)
	}
	cleanup = false
	after, err := os.Lstat(localPath)
	if err != nil {
		return editorMod{}, err
	}
	return editorMod{size: after.Size(), unix: after.ModTime().Unix(), nano: after.ModTime().UnixNano()}, nil
}

func editorReason(err error, isLocal bool) string {
	switch {
	case errors.Is(err, sshconn.ErrFileTooLarge):
		if isLocal {
			return fmt.Sprintf("文件超过 %d MB，编辑器打不开。请用其他本地程序打开。", maxEditorBytes>>20)
		}
		return fmt.Sprintf("文件超过 %d MB，编辑器打不开。请下载后再用别的程序编辑。", maxEditorBytes>>20)
	case errors.Is(err, sshconn.ErrNotText):
		return "这不是 UTF-8 文本（或含有二进制数据），编辑器打不开。"
	case errors.Is(err, context.DeadlineExceeded):
		return "读取文件超时，请检查网络连接后重试。"
	default:
		return transferReason(err)
	}
}

func (a *app) requestCloseEditor() {
	ed := &a.editor
	ed.init()
	if ed.dirty.Peek() {
		ed.askDiscard.Set(true)
		ed.closeAfterDiscard = nil
		return
	}
	ed.reset()
}

func (a *app) reloadEditor() {
	ed := &a.editor
	ed.init()
	if !ed.open.Peek() || ed.busy.Peek() || ed.buf == nil {
		return
	}
	if !ed.local && (ed.tab == nil || ed.tab.files == nil || !slices.Contains(a.tabs, ed.tab)) {
		return
	}
	ed.busy.Set(true)
	ed.err.Set("")
	ed.closeAfterSave = false
	ed.closeTabAfterSave = nil
	isLocal, targetPath, name := ed.local, ed.path.Peek(), ed.name.Peek()
	var files *sshconn.Files
	if !isLocal {
		files = ed.tab.files
	}
	go func() {
		var data []byte
		var mod interface{ Unix() int64 }
		var err error
		if isLocal {
			data, mod, err = readLocalLimited(targetPath, maxEditorBytes)
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			data, mod, err = files.ReadLimited(ctx, targetPath, maxEditorBytes)
		}
		a.post(func() {
			if ed.path.Peek() != targetPath || ed.local != isLocal || ed.buf == nil {
				return
			}
			ed.busy.Set(false)
			if err != nil {
				msg := editorReason(err, isLocal)
				ed.err.Set(msg)
				a.toast(ui.Toast{Title: "重新加载失败", Description: msg, Type: "error"})
				return
			}
			ed.buf.Set(string(data))
			ed.size = int64(len(data))
			ed.modUnix = mod.Unix()
			ed.version = ed.buf.Version()
			ed.syncFromBuffer()
			a.toast(ui.Toast{Title: "已重新加载 " + name})
		})
	}()
}

func (a *app) saveEditor(force bool) {
	ed := &a.editor
	ed.init()
	if !ed.open.Peek() || ed.busy.Peek() || ed.buf == nil {
		return
	}
	if !ed.local {
		if ed.tab == nil || ed.tab.files == nil {
			return
		}
		if !slices.Contains(a.tabs, ed.tab) {
			ed.reset()
			return
		}
	}
	text := ed.buf.String()
	if strings.ContainsRune(text, 0) || !utf8.ValidString(text) {
		ed.err.Set("内容不是文本，没有保存。")
		ed.closeAfterSave = false
		ed.closeTabAfterSave = nil
		return
	}
	data := []byte(text)
	savedVersion := ed.buf.Version()
	ed.busy.Set(true)
	ed.err.Set("")
	isLocal, targetPath, name := ed.local, ed.path.Peek(), ed.name.Peek()
	expectSize, expectUnix, expectNano := ed.size, ed.modUnix, ed.modNano
	t := ed.tab
	var files *sshconn.Files
	if !isLocal {
		files = t.files
	}
	go func() {
		var err error
		var stamp editorMod
		if isLocal {
			stamp, err = writeLocalFile(targetPath, data, expectSize, expectNano, force)
		} else {
			writeCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			err = files.WriteFile(writeCtx, targetPath, data, expectSize, expectUnix, force)
			if err == nil {
				stamp = edMod(files, targetPath)
				err = stamp.err
			}
		}
		a.post(func() {
			if ed.path.Peek() != targetPath || ed.local != isLocal || ed.buf == nil {
				return
			}
			ed.busy.Set(false)
			if errors.Is(err, sshconn.ErrRemoteChanged) || errors.Is(err, errLocalFileChanged) {
				ed.askOverwrite.Set(true)
				return
			}
			if err != nil {
				ed.closeAfterSave = false
				ed.closeTabAfterSave = nil
				msg := editorReason(err, isLocal)
				ed.err.Set(msg)
				a.toast(ui.Toast{Title: "没有保存 " + name, Description: msg, Type: "error"})
				return
			}
			ed.size = stamp.size
			ed.modUnix = stamp.unix
			ed.modNano = stamp.nano
			if ed.buf.Version() == savedVersion {
				ed.version = savedVersion
				ed.dirty.Set(false)
			}
			closeEd := ed.closeAfterSave
			closeTab := ed.closeTabAfterSave
			ed.closeAfterSave = false
			ed.closeTabAfterSave = nil
			a.toast(ui.Toast{Title: locales.EditorSavedNamed(name)})
			if isLocal {
				if a.localDir != "" {
					a.openLocal(a.localDir)
				}
			} else if slices.Contains(a.tabs, t) {
				a.openDir(t, t.dir)
			}
			if closeEd && ed.buf != nil && ed.buf.Version() == savedVersion {
				ed.reset()
				if closeTab != nil && slices.Contains(a.tabs, closeTab) {
					a.closeTab(closeTab)
				}
			}
		})
	}()
}

type editorMod struct {
	size int64
	unix int64
	nano int64
	err  error
}

func (m editorMod) Unix() int64 { return m.unix }

func edMod(files *sshconn.Files, path string) editorMod {
	size, mod, _, err := files.Stat(path)
	if err != nil {
		return editorMod{err: err}
	}
	return editorMod{size: size, unix: mod.Unix()}
}

func editorStatusSummary(text string) string {
	lines := strings.Count(text, "\n") + 1
	eol := "LF"
	crlf := strings.Count(text, "\r\n")
	if crlf > 0 {
		if strings.Count(text, "\n") > crlf {
			eol = locales.EditorEolMixed()
		} else {
			eol = "CRLF"
		}
	}
	return locales.EditorStatusSummary(lines, formatSize(int64(len(text))), eol)
}

func (a *app) editorDialog() {
	c := ui.Current()
	ed := &a.editor
	ed.init()
	a.editorConfirm()

	noWrapSig := ui.NewSignal(a.local.EditorNoWrap)
	wrapSig := ui.NewSignal(!a.local.EditorNoWrap)
	ui.Watch(func() bool { return a.localSig.Get().EditorNoWrap }, func(nw, _ bool) {
		noWrapSig.Set(nw)
		wrapSig.Set(!nw)
	})

	ui.Watch(func() bool {
		return ed.open.Get() && !ed.local && ed.tab != nil && !slices.Contains(a.tabsSig.Get(), ed.tab)
	}, func(stale, _ bool) {
		if stale {
			ed.reset()
		}
	})

	ui.Watch(ed.open.Get, func(cur, prev bool) {
		if prev && !cur {
			if ed.skipDiscardAsk {
				ed.skipDiscardAsk = false
				return
			}
			if ed.busy.Peek() {
				ed.open.Set(true)
				return
			}
			if ed.dirty.Peek() && !ed.askDiscard.Peek() {
				ed.open.Set(true)
				ed.askDiscard.Set(true)
				ed.closeAfterDiscard = nil
				return
			}
			if !ed.askDiscard.Peek() && !ed.askOverwrite.Peek() {
				ed.reset()
			}
		}
	})

	winSize := c.Size()
	ui.Show(func() bool {
		return !a.setup.open.Get() && !ed.askDiscard.Get() && !ed.askOverwrite.Get()
	}, func() {
		showSheetBase(ed.open, []s.Attr{
			s.Width(func() float32 {
				windowW := winSize.Get().Width
				if windowW > 0 {
					panelW := min(max(windowW-120, 520), 840)
					if windowW < 560 {
						panelW = max(windowW-32, 320)
					}
					return panelW
				}
				return 680
			}),
			s.Padding(22),
		}, func() {
			ui.Watch(func() uint64 {
				if ed.buf == nil {
					return 0
				}
				return ed.buf.Edits()
			}, func(_, _ uint64) {
				ed.syncFromBuffer()
			})
			triggerManualSave := func() {
				if ed.busy.Peek() {
					return
				}
				ed.closeAfterSave = false
				ed.closeTabAfterSave = nil
				a.saveEditor(false)
			}
			saveText := func() string {
				if ed.busy.Get() {
					return "正在保存…"
				}
				return "保存"
			}
			ui.Column().Style(s.Gap(10)).OnShortcut(chromeShortcut(), ui.KeyS, triggerManualSave).Children(func() {
				ui.Column().Style(s.Gap(3)).Children(func() {
					ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
						ui.Text(func() string { return "编辑 " + ed.name.Get() }).
							Style(s.FontSize(design.TextHeading), s.FontWeight(600), s.SingleLine(true), s.Ellipsis("…"), s.MinWidth(0), s.Grow(1)).
							TooltipTruncated()
						ui.Show(ed.dirty, func() {
							chip("未保存", s.Palette.Accent, s.Palette.Accent.Alpha(0.14))
						})
						ui.Button("AI 审查").Key("editorAIReviewBtn").Style(s.Height(24), s.Padding(0, 8), s.NoShrink(true)).OnClick(func() {
							path := ed.path.Peek()
							content := ""
							if ed.buf != nil {
								content = ed.buf.String()
							}
							ed.skipDiscardAsk = true
							ed.open.Set(false)
							a.openAI()
							if !a.local.DisableAIRedact {
								content, _ = ai.RedactSecrets(content)
							}
							if len(content) > 6000 {
								content = content[:6000] + "\n...[已截断]"
							}
							a.ai.query.Set(fmt.Sprintf("请审查以下配置文件并指出潜在风险或改进建议（路径：%s）：\n\n```\n%s\n```", path, content))
						})
					})
					ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
						ui.Text(ed.path).
							Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Ellipsis("…"), s.MinWidth(0), s.Grow(1)).
							TruncateStart().TooltipTruncated()
						ui.Text(shortcutText("S")+" 保存").Style(s.FontSize(design.TextSmall), s.TextColor(design.ColorTextFaint), s.NoWrap(true), s.NoShrink(true))
					})
				})
				ui.Show(func() bool { return ed.err.Get() != "" }, func() {
					ui.Text(ed.err).Style(s.FontSize(design.TextSmall), s.TextColor(design.ColorDanger)).Selectable()
				})
				ui.TextAreaBuffer(ed.buf).
					ReadOnly(ed.busy).
					OnChange(ed.syncFromBuffer).
					Label("编辑内容").
					Key("editorText").
					Style(
						s.Height(func() float32 {
							h := winSize.Get().Height
							if h <= 0 {
								return 360
							}
							if h < 460 {
								return max(h-180, 160)
							}
							return min(max(h-240, 260), 620)
						}),
						s.Font(design.FontTerminal),
						s.FontSize(design.TextBody),
						s.NoWrap(noWrapSig),
					).
					AutoFocus()
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					ui.Text(ed.statusText).Key("editorStatus").
						Style(s.FontSize(design.TextSmall), s.TextColor(design.ColorTextFaint), s.FontFeatures("tnum"), s.SingleLine(true), s.Ellipsis("…"), s.MinWidth(0), s.Grow(1))
					ui.Checkbox(wrapSig, "自动换行").Key("editorWrap").OnChange(func() {
						noWrap := !wrapSig.Peek()
						noWrapSig.Set(noWrap)
						a.local.EditorNoWrap = noWrap
						if a.devicePath != "" {
							_ = a.saveLocal(a.local)
						}
					})
					ui.Button("关闭").Key("editorClose").Disabled(ed.busy).OnClick(a.requestCloseEditor)
					ui.PrimaryButton(saveText).Key("editorSave").Disabled(ed.busy).OnClick(triggerManualSave)
				})
			})
		})
	})
}

func (a *app) editorConfirm() {
	ed := &a.editor
	ui.DynamicOn(ed.askDiscard.Get, func(show bool) {
		if !show {
			return
		}
		open := ui.NewSignal(true)
		handled := false
		dismiss := func() {
			if handled {
				return
			}
			handled = true
			ed.askDiscard.Set(false)
			ed.closeAfterDiscard = nil
		}
		ui.Watch(open.Get, func(cur, prev bool) {
			if prev && !cur {
				dismiss()
			}
		})
		ui.AlertDialog(open, "放弃修改？", ed.name.Peek()+" 有未保存的修改。",
			ui.AlertButton{Label: "放弃修改", Destructive: true, OnClick: func() {
				if handled {
					return
				}
				handled = true
				t := ed.closeAfterDiscard
				ed.reset()
				if t != nil && slices.Contains(a.tabs, t) {
					a.closeTab(t)
				}
			}},
			ui.AlertButton{Label: "保存并关闭", OnClick: func() {
				if handled {
					return
				}
				handled = true
				ed.askDiscard.Set(false)
				ed.closeAfterSave = true
				ed.closeTabAfterSave = ed.closeAfterDiscard
				ed.closeAfterDiscard = nil
				a.saveEditor(false)
			}},
			ui.AlertButton{Label: "取消", OnClick: dismiss},
		)
	})

	ui.DynamicOn(ed.askOverwrite.Get, func(show bool) {
		if !show {
			return
		}
		title := "服务器上的文件已变化"
		body := "保存会覆盖服务器上的新内容。"
		if ed.local {
			title = locales.EditorLocalChanged()
			body = locales.EditorLocalChangedBody()
		}
		open := ui.NewSignal(true)
		handled := false
		dismiss := func() {
			if handled {
				return
			}
			handled = true
			ed.askOverwrite.Set(false)
			ed.closeAfterSave = false
			ed.closeTabAfterSave = nil
		}
		ui.Watch(open.Get, func(cur, prev bool) {
			if prev && !cur {
				dismiss()
			}
		})
		ui.AlertDialog(open, title, body,
			ui.AlertButton{Label: "仍然保存", Destructive: true, OnClick: func() {
				if handled {
					return
				}
				handled = true
				ed.askOverwrite.Set(false)
				if ed.local || slices.Contains(a.tabs, ed.tab) {
					a.saveEditor(true)
				}
			}},
			ui.AlertButton{Label: "重新加载", OnClick: func() {
				if handled {
					return
				}
				handled = true
				ed.askOverwrite.Set(false)
				a.reloadEditor()
			}},
			ui.AlertButton{Label: locales.Cancel(), OnClick: dismiss},
		)
	})
}
