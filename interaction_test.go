package main

import (
	"strings"
	"testing"
	"time"

	"serval/core/hosts"

	"github.com/egoist/mygo/ui"
)

func TestHostSearchScopesAndLongNames(t *testing.T) {
	a := newApp()
	h := hosts.Host{ID: "edge", Name: "edge-east", User: "ops", Address: "127.0.0.1", Group: "云平台", Tags: []string{"Staging", "web"}}
	a.hosts = []hosts.Host{h}
	visible := func(query string) bool { return len(computeFilteredHosts(a.hosts, query, "")[h.Group]) > 0 }
	for _, q := range []string{"云平台", "OPS #staging", "web 云平台 edge", " #WEB "} {
		if !visible(q) {
			t.Errorf("侧栏应匹配 %q", q)
		}
		hits := a.paletteItems(q)
		if len(hits) == 0 || hits[0].key != "host:edge" {
			t.Errorf("命令面板应匹配 %q", q)
		}
	}
	if visible("#we") || visible("edge #prod") {
		t.Error("标签必须完整匹配")
	}
	if fuzzyScore("z", strings.Repeat("a", 200)+"z") < 0 {
		t.Error("长文本不能让已有匹配变成未命中")
	}
}

func TestSidebarKeyboardAndFilterIsolation(t *testing.T) {
	h := newHarness(t)
	port := h.server.Addr().Port
	if err := h.a.apply(
		hostChange(hosts.Host{ID: "a", Name: "node-a", Address: "127.0.0.1", Port: port, User: "one", Group: "测试"}),
		hostChange(hosts.Host{ID: "b", Name: "node-b", Address: "127.0.0.1", Port: port, User: "two", Group: "测试"}),
	); err != nil {
		t.Fatal(err)
	}
	h.tt.Frame()
	h.click("折叠 测试")
	h.tt.Frame()
	h.click("过滤主机")
	h.tt.Type("node")
	h.tt.Frame()
	if !h.tt.HasText("node-a") {
		t.Fatal("过滤时应临时展开")
	}
	if box, ok := h.tt.Find("测试"); ok {
		h.tt.ClickAt(box.Center())
		h.tt.Frame()
	}
	h.click("过滤主机")
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	if h.a.hostFilter.Peek() != "" || !h.a.groupCollapsed("测试") {
		t.Fatal("Esc 应清空筛选并恢复此前折叠状态")
	}
	h.click("过滤主机")
	h.tt.Type("node")
	h.tt.Frame()
	h.tt.Key(0, ui.KeyDown)
	h.tt.Frame()
	h.tt.Key(0, ui.KeyEnter)
	h.pump("键盘选中主机后询问密码", func() bool { return h.a.auth.open.Peek() })
	if h.a.auth.target.ID != "b" {
		t.Fatal("下移一次后回车应选择第二台主机")
	}
}

func TestPaletteSessionSwitchAndEscape(t *testing.T) {
	h := newHarness(t)
	h.a.openLocalTerminal()
	h.a.openLocalTerminal()
	h.tt.Frame()
	target := h.a.current()
	h.a.setActiveTab(0)
	h.tt.Frame()
	h.tt.Key(chromeShortcut(), ui.KeyK)
	h.tt.Frame()
	h.click("会话")
	h.tt.Frame()
	if !h.tt.Focused("搜索") {
		t.Fatal("切换范围后应继续在输入框中搜索")
	}
	h.tt.Type("本机")
	h.tt.Frame()
	h.tt.Key(0, ui.KeyDown)
	h.tt.Frame()
	h.tt.Key(0, ui.KeyEnter)
	h.tt.Frame()
	if h.a.current() != target || h.a.pal.open.Peek() || len(h.a.tabs) != 2 {
		t.Fatal("应切到指定同名会话且不新建标签")
	}
	h.a.openPalette()
	h.tt.Frame()
	h.tt.Type("不存在的目标")
	h.tt.Frame()
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	if !h.a.pal.open.Peek() || h.a.pal.query.Peek() != "" {
		t.Fatal("有查询时 Esc 应先清空")
	}
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	if h.a.pal.open.Peek() {
		t.Fatal("空查询时 Esc 应关闭面板")
	}
}

func TestHostMoveUndoPreservesEdits(t *testing.T) {
	h := newHarness(t, hosts.Host{ID: "m", Name: "move", Address: "127.0.0.1", Group: "A", SortOrder: 1000})
	h.tt.Frame()
	if err := h.a.moveHostOrder("m", "", "B"); err != nil {
		t.Fatal(err)
	}
	item, _ := h.a.hostByID("m")
	if item.Group != "B" {
		t.Fatal("排序权重相同也要保存跨组移动")
	}
	item.Name = "renamed"
	if err := h.a.apply(hostChange(item)); err != nil {
		t.Fatal(err)
	}
	h.tt.Frame()
	h.tt.Advance(300 * time.Millisecond)
	h.tt.Frame()
	h.click("撤销")
	h.tt.Frame()
	got, _ := h.a.hostByID("m")
	if got.Group != "A" || got.SortOrder != 1000 || got.Name != "renamed" {
		t.Fatal("撤销只应恢复分组和排序")
	}
}

func TestScopedPaletteHandoffAndEdit(t *testing.T) {
	h := newHarness(t, hosts.Host{ID: "a", Name: "web-api", Address: "127.0.0.1", User: "one", Group: "站点", Tags: []string{"test"}})
	h.tt.Resize(760, 420)
	h.click("筛选标签 test")
	h.click("过滤主机")
	h.tt.Type("web")
	h.tt.Key(chromeShortcut(), ui.KeyK)
	h.tt.Frame()
	if !h.a.pal.open.Peek() || h.a.pal.query.Peek() != "web #test" {
		t.Fatalf("命令面板未接续筛选条件 %q", h.a.pal.query.Peek())
	}
	h.tt.Key(chromeShortcut(), ui.Key5)
	h.tt.Frame()
	if !h.tt.HasText("0 项") {
		t.Fatal("限制到操作后不能出现主机")
	}
	h.tt.Key(chromeShortcut(), ui.Key2)
	h.tt.Frame()
	h.tt.Key(chromeShortcut(), ui.KeyE)
	h.tt.Frame()
	if !h.a.form.open.Peek() || h.a.form.editing.Peek() != "a" || h.a.auth.open.Peek() || len(h.a.connecting) != 0 {
		t.Fatal("编辑主机不能触发连接")
	}
	if h.a.hostFilter.Peek() != "web" || h.a.activeTag.Peek() != "test" {
		t.Fatal("命令面板不能改动侧栏原有条件")
	}
}

func TestInteractionUndoRefusesChangedOrder(t *testing.T) {
	h := newHarness(t, hosts.Host{ID: "a", Name: "one", Group: "A", Address: "127.0.0.1"}, hosts.Host{ID: "b", Name: "two", Group: "A", Address: "127.0.0.1"})
	h.tt.Frame()
	if err := h.a.moveHostOrder("a", "b", "A"); err != nil {
		t.Fatal(err)
	}
	item, _ := h.a.hostByID("b")
	item.Group = "B"
	if err := h.a.apply(hostChange(item)); err != nil {
		t.Fatal(err)
	}
	h.tt.Frame()
	h.click("撤销")
	h.tt.Frame()
	a, _ := h.a.hostByID("a")
	b, _ := h.a.hostByID("b")
	if a.SortOrder != 2000 || b.Group != "B" || !h.tt.HasText("分组或顺序已变化，无法撤销上次移动") {
		t.Fatal("分组变化必须拒绝整次撤销")
	}
}

func TestInteractionDrawerFocusAndFilters(t *testing.T) {
	h := newHarness(t)
	tb := h.connectDev()
	h.a.openAI()
	h.tt.Frame()
	h.click("关闭 AI 面板")
	h.tt.Frame()
	if !tb.focus.termEl.Focused() {
		t.Error("关闭 AI 面板后应回到当前终端")
	}
	h.a.toggleFiles()
	h.pump("打开文件抽屉", func() bool { return tb.dir != "" })
	h.click("筛选本地文件")
	h.tt.Type("test")
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	if h.a.localFilter.Peek() != "" || !h.a.filesOpen.Peek() {
		t.Error("Esc 应在文件面板内清空筛选")
	}
	h.click("关闭文件抽屉")
	h.tt.Frame()
	if !tb.focus.termEl.Focused() {
		t.Error("关闭文件面板后应回到当前终端")
	}
}

func TestInteractionShortcutPlatforms(t *testing.T) {
	for _, os := range []string{"linux", "windows"} {
		mods, label := inlineAIShortcut(os)
		if mods != ui.Ctrl|ui.Alt || label != "Ctrl+Alt+I" {
			t.Errorf("%s 的行内 AI 与侧栏快捷键冲突", os)
		}
	}
	if m, label := inlineAIShortcut("darwin"); m != ui.Cmd|ui.Shift || label != "⌘⇧I" {
		t.Fatal("macOS 行内 AI 快捷键错误")
	}
}

func TestSessionPickerKeepsSearchInPlace(t *testing.T) {
	h := newHarness(t)
	h.tt.Resize(760, 420)
	h.a.openLocalTerminal()
	h.a.openLocalTerminal()
	h.tt.Frame()
	h.click("切换会话")
	h.tt.Advance(300 * time.Millisecond)
	h.tt.Frame()
	if !h.tt.HasText("当前标签") || !h.tt.Focused("搜索") {
		t.Fatal("标签栏应直接打开会话搜索")
	}
	top, _ := h.tt.Find("搜索")
	h.tt.Key(chromeShortcut(), ui.Key1)
	h.tt.Frame()
	all, ok := h.tt.Find("搜索")
	if !ok || all.Y-top.Y > 1 || top.Y-all.Y > 1 {
		t.Fatalf("结果数量变化后输入框移动 %v -> %v", top, all)
	}
	h.tt.Key(chromeShortcut(), ui.Key3)
	h.tt.Frame()
	h.tt.Key(0, ui.KeyEnter)
	h.tt.Frame()
	if h.a.active != 0 || len(h.a.tabs) != 2 {
		t.Fatal("切换已有会话不应新建标签")
	}
	h.a.openPalette()
	h.tt.Frame()
	if !h.tt.HasText("dev") {
		t.Fatal("再次通过通用入口打开时应恢复全部范围")
	}
}

func TestPaletteSettingsDestinationFocus(t *testing.T) {
	h := newHarness(t)
	h.a.openPalette()
	h.tt.Frame()
	h.tt.Type("终端设置")
	h.tt.Frame()
	h.tt.Key(0, ui.KeyEnter)
	h.tt.Advance(300 * time.Millisecond)
	h.tt.Frame()
	tab, ok := h.tt.AccessByRole(ui.RoleRadio, "终端")
	if !ok || !tab.Checked || !tab.Focused {
		t.Fatalf("直达的标签应选中并获得焦点，checked=%v focused=%v", tab.Checked, tab.Focused)
	}
	h.tt.Key(0, ui.KeyRight)
	h.tt.Frame()
	if h.a.settingsPanel.tab.Peek() != settingsTabSync {
		t.Fatal("右方向键应从终端切到同步")
	}
}
