package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestEditorSavesConflictAndDiscard(t *testing.T) {
	h := newHarness(t)
	tb := h.connectDev()
	path := openEditorOn(t, h, tb, "note.txt", "hello")
	h.tt.Frame()
	if h.a.editor.dirty.Peek() || h.a.editor.buf.String() != "hello" {
		t.Fatalf("刚打开不应标成未保存: dirty=%v text=%q", h.a.editor.dirty.Peek(), h.a.editor.buf.String())
	}

	h.a.editor.buf.Set("edited")
	h.tt.Frame()
	h.click("保存")
	h.pump("保存完成", func() bool {
		if h.a.editor.busy.Peek() {
			return false
		}
		got, err := os.ReadFile(path)
		return err == nil && string(got) == "edited" && !h.a.editor.dirty.Peek()
	})

	// 打开之后远端被改过：先取消，文件保持服务器上的新内容；确认后才覆盖。
	future := time.Now().Add(5 * time.Second)
	if err := os.WriteFile(path, []byte("remote"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
	h.a.editor.buf.Set("local")
	h.tt.Frame()
	h.click("保存")
	h.pump("覆盖确认", func() bool { return h.a.editor.askOverwrite.Peek() })
	h.tt.Frame()
	h.click("取消")
	h.tt.Frame()
	if h.a.editor.askOverwrite.Peek() || !h.a.editor.open.Peek() {
		t.Fatalf("取消后应回到编辑器: overwrite=%v open=%v", h.a.editor.askOverwrite.Peek(), h.a.editor.open.Peek())
	}
	if got, _ := os.ReadFile(path); string(got) != "remote" {
		t.Fatalf("取消后远端应保持新内容，= %q", got)
	}

	h.click("保存")
	h.pump("再次确认", func() bool { return h.a.editor.askOverwrite.Peek() })
	h.tt.Frame()
	h.click("仍然保存")
	h.pump("覆盖完成", func() bool {
		if h.a.editor.busy.Peek() || h.a.editor.askOverwrite.Peek() {
			return false
		}
		got, err := os.ReadFile(path)
		return err == nil && string(got) == "local"
	})

	h.a.editor.buf.Set("discard-me")
	h.tt.Frame()
	h.click("关闭")
	h.tt.Frame()
	if !h.a.editor.askDiscard.Peek() || !h.tt.HasText("放弃修改？") {
		t.Fatalf("有修改时应先确认: discard=%v texts=%q", h.a.editor.askDiscard.Peek(), h.tt.Texts())
	}
	h.click("取消")
	h.tt.Frame()
	if !h.a.editor.open.Peek() || h.a.editor.buf == nil || h.a.editor.buf.String() != "discard-me" {
		t.Fatal("取消放弃后应继续编辑")
	}
	h.click("关闭")
	h.tt.Frame()
	h.click("放弃修改")
	h.tt.Frame()
	if h.a.editor.open.Peek() {
		t.Fatal("放弃修改后编辑器应关闭")
	}
	if got, _ := os.ReadFile(path); string(got) != "local" {
		t.Fatalf("放弃不应写回远端，= %q", got)
	}

	// 快捷键和“保存”按钮同一条路径。
	openEditorOn(t, h, tb, "note.txt", "local")
	h.a.editor.buf.Set("via-key")
	h.tt.Frame()
	h.tt.Key(chromeShortcut(), ui.KeyS)
	h.pump("快捷键保存", func() bool {
		got, err := os.ReadFile(path)
		return err == nil && string(got) == "via-key" && !h.a.editor.busy.Peek() && !h.a.editor.dirty.Peek()
	})
}

func TestEditorRejectsBinaryAndHuge(t *testing.T) {
	h := newHarness(t)
	tb := h.connectDev()
	h.click("文件（" + shortcutText("J") + "）")
	h.pump("文件列表", func() bool { return tb.dir != "" })

	bin := filepath.Join(tb.dir, "bin.dat")
	if err := os.WriteFile(bin, []byte{'a', 0, 'b'}, 0o644); err != nil {
		t.Fatal(err)
	}
	refreshUntil(t, h, tb, "bin.dat")
	chooseEdit(t, h, "bin.dat")
	h.pump("拒绝二进制", func() bool {
		return !h.a.editor.loading && !h.a.editor.open.Peek() && h.tt.HasText("不是 UTF-8")
	})

	big := filepath.Join(tb.dir, "big.txt")
	if err := os.WriteFile(big, make([]byte, maxEditorBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	refreshUntil(t, h, tb, "big.txt")
	chooseEdit(t, h, "big.txt")
	h.pump("拒绝大文件", func() bool {
		return !h.a.editor.loading && !h.a.editor.open.Peek() && h.tt.HasText("超过 1 MB")
	})
}

// 回归：关闭标签时，标签下的编辑器里还有未保存的修改要先确认，
// 不能不问一声就把内容丢掉。
func TestEditorCloseTabConfirmsUnsaved(t *testing.T) {
	h := newHarness(t)
	tb := h.connectDev()
	path := openEditorOn(t, h, tb, "note.txt", "hello")
	h.a.editor.buf.Set("unsaved")
	h.tt.Frame()
	if !h.a.editor.dirty.Peek() {
		t.Fatal("应有未保存修改")
	}

	h.a.closeTab(tb)
	h.tt.Frame()
	if !h.tt.HasText("放弃修改？") {
		t.Fatal("关标签时应先确认放弃修改")
	}
	if len(h.a.tabs) != 1 {
		t.Fatal("确认前不应关闭标签")
	}
	h.click("取消")
	h.tt.Frame()
	if len(h.a.tabs) != 1 || !h.a.editor.open.Peek() {
		t.Fatal("取消后标签和编辑器都应保留")
	}
	if h.a.editor.buf == nil || h.a.editor.buf.String() != "unsaved" {
		t.Fatal("取消后内容不应丢失")
	}

	h.a.closeTab(tb)
	h.pump("再次确认", func() bool { return h.tt.HasText("放弃修改？") })
	h.click("放弃修改")
	h.pump("关闭标签", func() bool { return len(h.a.tabs) == 0 })
	if h.a.editor.open.Peek() {
		t.Fatal("放弃后编辑器应随标签一起关闭")
	}
	if got, _ := os.ReadFile(path); string(got) != "hello" {
		t.Fatalf("放弃不应写回远端，= %q", got)
	}
}

func openEditorOn(t *testing.T, h *harness, tb *tab, name, content string) string {
	t.Helper()
	if tb.dir == "" {
		h.click("文件（" + shortcutText("J") + "）")
		h.pump("文件列表", func() bool { return tb.dir != "" })
	}
	path := filepath.Join(tb.dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	refreshUntil(t, h, tb, name)
	chooseEdit(t, h, name)
	h.pump("打开编辑器", func() bool {
		return h.a.editor.open.Peek() && h.a.editor.buf != nil && !h.a.editor.loading && h.a.editor.name.Peek() == name
	})
	return path
}

func refreshUntil(t *testing.T, h *harness, tb *tab, name string) {
	t.Helper()
	h.click("刷新")
	h.pump("列表出现 "+name, func() bool {
		for _, e := range tb.entries {
			if e.Name == name && !e.IsDir {
				return true
			}
		}
		return false
	})
}

func chooseEdit(t *testing.T, h *harness, name string) {
	t.Helper()
	if err := h.tt.RightClick(name); err != nil {
		t.Fatal(err)
	}
	if err := h.chooseMenu("编辑"); err != nil {
		t.Fatalf("选择编辑失败: %v menu=%q", err, h.menuItems())
	}
}

func TestEditorAdaptiveSizeAndHeader(t *testing.T) {
	h := newHarness(t)
	h.tt.Resize(1100, 820)
	tb := h.connectDev()
	openEditorOn(t, h, tb, "tall.txt", "line1\nline2")
	h.tt.Frame()

	edBox, ok := h.tt.Find("编辑内容")
	if !ok {
		t.Fatalf("找不到编辑内容框: %q", h.tt.Texts())
	}
	if edBox.H <= 320 || edBox.W <= 680 {
		t.Fatalf("大窗口下编辑器未自适应放大: box=%+v", edBox)
	}
	if !h.tt.HasText(shortcutText("S") + " 保存") {
		t.Fatalf("编辑器副标题行应展示保存快捷键提示: %q", h.tt.Texts())
	}
	if !h.tt.HasText("2 行 · 11 B · UTF-8 · LF") {
		t.Fatalf("编辑器底部应显示行数、大小、编码与换行符状态: %q", h.tt.Texts())
	}
}

func TestEditorLocalFileAndConflict(t *testing.T) {
	h := newHarness(t)
	h.connectDev()
	localPath := filepath.Join(h.a.localDir, "local-note.txt")
	if err := os.WriteFile(localPath, []byte("init"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.click("文件（" + shortcutText("J") + "）")
	h.pump("本地文件出现", func() bool { return h.tt.HasText("本地 local-note.txt") })

	if err := h.tt.RightClick("本地 local-note.txt"); err != nil {
		t.Fatalf("右键本地文件失败: %v", err)
	}
	if err := h.chooseMenu("编辑"); err != nil {
		t.Fatalf("选择编辑失败: %v menu=%q", err, h.menuItems())
	}
	h.pump("打开本地编辑器", func() bool {
		return h.a.editor.open.Peek() && h.a.editor.local && h.a.editor.buf != nil
	})
	h.a.editor.buf.Set("local-updated")
	h.tt.Frame()
	h.click("保存")
	h.pump("本地保存完成", func() bool {
		got, err := os.ReadFile(localPath)
		return err == nil && string(got) == "local-updated" && !h.a.editor.busy.Peek() && !h.a.editor.dirty.Peek()
	})

	future := time.Now().Add(5 * time.Second)
	if err := os.WriteFile(localPath, []byte("disk-new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(localPath, future, future); err != nil {
		t.Fatal(err)
	}
	h.a.editor.buf.Set("local-force")
	h.tt.Frame()
	h.click("保存")
	h.pump("本地冲突弹窗", func() bool { return h.a.editor.askOverwrite.Peek() && h.tt.HasText("本地文件已变化") })
	h.click("仍然保存")
	h.pump("本地强制覆盖", func() bool {
		got, err := os.ReadFile(localPath)
		return err == nil && string(got) == "local-force" && !h.a.editor.busy.Peek()
	})
}

func TestEditorDoubleClickOpensFile(t *testing.T) {
	h := newHarness(t)
	tb := h.connectDev()
	h.click("文件（" + shortcutText("J") + "）")
	h.pump("打开文件抽屉", func() bool { return tb.dir != "" })

	remotePath := filepath.Join(tb.dir, "dbl.txt")
	if err := os.WriteFile(remotePath, []byte("from-dbl"), 0o644); err != nil {
		t.Fatal(err)
	}
	refreshUntil(t, h, tb, "dbl.txt")
	box, ok := h.tt.Find("dbl.txt")
	if !ok {
		t.Fatalf("找不到 dbl.txt")
	}
	cx, cy := box.X+box.W/2, box.Y+box.H/2
	pt := ui.Point{X: cx, Y: cy}
	h.tt.ClickAt(pt)
	h.tt.Advance(50 * time.Millisecond)
	h.tt.ClickCount(pt, 2)
	h.pump("双击打开远程编辑器", func() bool {
		return h.a.editor.open.Peek() && !h.a.editor.local && h.a.editor.name.Peek() == "dbl.txt"
	})
}

func TestEditorReasonTimeout(t *testing.T) {
	got := editorReason(context.DeadlineExceeded, false)
	if !strings.Contains(got, "读取文件超时") {
		t.Fatalf("editorReason timeout = %q", got)
	}
}

func TestEditorNoWrapToggleAndPersist(t *testing.T) {
	h := newHarness(t)
	tb := h.connectDev()
	longLine := strings.Repeat("0123456789abcdef", 20)
	openEditorOn(t, h, tb, "long.txt", longLine)
	h.tt.Frame()
	if h.a.local.EditorNoWrap {
		t.Fatal("默认应开启自动换行")
	}

	h.click("自动换行")
	h.tt.Frame()
	if !h.a.local.EditorNoWrap {
		t.Fatal("取消勾选自动换行后应记录 EditorNoWrap = true")
	}
	saved, err := loadDeviceSettings(h.a.devicePath)
	if err != nil {
		t.Fatal(err)
	}
	if !saved.EditorNoWrap {
		t.Fatal("EditorNoWrap 应持久化到 device.json")
	}

	h.click("自动换行")
	h.tt.Frame()
	if h.a.local.EditorNoWrap {
		t.Fatal("再次勾选自动换行后应恢复 EditorNoWrap = false")
	}
}
