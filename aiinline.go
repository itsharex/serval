package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"serval/core/ai"
	"serval/design"
	"serval/locales"

	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/plugins/loading"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type aiInlineState struct {
	open        *ui.Signal[bool]
	query       *ui.Signal[string]
	command     *ui.Signal[string]
	explanation *ui.Signal[string]
	dangerous   *ui.Signal[bool]
	loading     *ui.Signal[bool]
	err         *ui.Signal[string]

	lastQuery  string
	cancel     context.CancelFunc
	reqSeq     uint64
	showDetail bool
}

func (s *aiInlineState) init() {
	if s.open != nil {
		return
	}
	s.open = ui.NewSignal(false)
	s.query = ui.NewSignal("")
	s.command = ui.NewSignal("")
	s.explanation = ui.NewSignal("")
	s.dangerous = ui.NewSignal(false)
	s.loading = ui.NewSignal(false)
	s.err = ui.NewSignal("")
}

func (s *aiInlineState) reset() {
	s.init()
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.reqSeq++
	s.open.Set(false)
	s.query.Set("")
	s.command.Set("")
	s.explanation.Set("")
	s.dangerous.Set(false)
	s.loading.Set(false)
	s.err.Set("")
	s.lastQuery = ""
	s.showDetail = false
}

func (a *app) openInlineAI() {
	if a.current() == nil {
		a.openAI()
		return
	}
	a.aiInline.init()
	if a.aiInline.open.Peek() {
		a.closeInlineAI()
		return
	}
	a.aiInline.reset()
	a.aiInline.open.Set(true)
}

func (a *app) closeInlineAI() {
	a.aiInline.init()
	if a.aiInline.cancel != nil {
		a.aiInline.cancel()
		a.aiInline.cancel = nil
	}
	a.aiInline.reqSeq++
	a.aiInline.open.Set(false)
	a.aiInline.loading.Set(false)
	if t := a.current(); t != nil && t.focus != nil {
		t.focus.termEl.Focus()
	}
}

func (a *app) promoteInlineAIToDrawer() {
	q := strings.TrimSpace(a.aiInline.query.Peek())
	cmd := strings.TrimSpace(a.aiInline.command.Peek())
	a.closeInlineAI()
	a.openAI()
	if q != "" {
		if cmd != "" {
			a.ai.query.Set(q + "\n\n（行内已生成参考命令：`" + cmd + "`）")
		} else {
			a.ai.query.Set(q)
		}
	}
}

func (a *app) runInlineAI() {
	a.aiInline.init()
	q := strings.TrimSpace(a.aiInline.query.Peek())
	if q == "" || a.aiInline.loading.Peek() {
		return
	}
	if a.aiInline.cancel != nil {
		a.aiInline.cancel()
	}
	parentCtx := a.vaultCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(parentCtx, 30*time.Second)

	a.aiInline.reqSeq++
	seq := a.aiInline.reqSeq
	a.aiInline.cancel = cancel
	a.aiInline.loading.Set(true)
	a.aiInline.err.Set("")
	a.aiInline.lastQuery = q
	a.aiInline.command.Set("")
	a.aiInline.explanation.Set("")
	a.aiInline.dangerous.Set(false)

	snap := a.captureAISessionSnapshot()
	tail := a.captureActiveTerminalTail(25)
	if !a.local.DisableAIRedact && tail != "" {
		tail, _ = ai.RedactSecrets(tail)
	}
	tail, _ = ai.StripANSIAndBidi(tail)

	sysPrompt := fmt.Sprintf(
		"你是终端行内命令生成器。目标系统：%s（协议：%s，用户：%s，目录：%s）。\n"+
			"请严格只输出一个 JSON 对象，格式为 {\"command\":\"单行可执行命令\",\"explanation\":\"不超过30字的中文说明\"}。\n"+
			"严禁输出多行命令、Markdown 代码块或额外解释。",
		snap.distro, snap.protocol, snap.liveUser, snap.liveDir,
	)
	userMsg := q
	if tail != "" {
		userMsg = ai.WrapUntrustedOutput("terminal_tail", tail) + "\n\n需求：" + q
	}

	client := a.aiClient()
	go func() {
		defer cancel()
		raw, err := client.Chat(ctx, []ai.Message{
			{Role: "system", Content: sysPrompt},
			{Role: "user", Content: userMsg},
		})
		a.post(func() {
			if seq != a.aiInline.reqSeq {
				return
			}
			a.aiInline.loading.Set(false)
			a.aiInline.cancel = nil
			if err != nil {
				a.aiInline.err.Set(friendlyAIError(err))
				return
			}
			cmd, exp := parseInlineAIResponse(raw)
			if cmd == "" {
				a.aiInline.err.Set(fmt.Sprintf("未能生成有效的单行命令，可按 %s 转入右侧 AI 面板详细排查", shortcutText("I")))
				return
			}
			a.aiInline.command.Set(cmd)
			a.aiInline.explanation.Set(exp)
			a.aiInline.dangerous.Set(ai.IsDangerousCommand(cmd))
		})
	}()
}

func parseInlineAIResponse(raw string) (cmd, exp string) {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimPrefix(trimmed, "```json")
	trimmed = strings.TrimPrefix(trimmed, "```")
	trimmed = strings.TrimSuffix(trimmed, "```")
	trimmed = strings.TrimSpace(trimmed)
	var obj struct {
		Command     string `json:"command"`
		Explanation string `json:"explanation"`
	}
	if json.Unmarshal([]byte(trimmed), &obj) == nil && strings.TrimSpace(obj.Command) != "" {
		cmd = strings.TrimSpace(strings.Split(obj.Command, "\n")[0])
		exp = strings.TrimSpace(obj.Explanation)
		return
	}
	if parsed := ai.ParseCommandText(raw); parsed != nil && parsed.Command != "" {
		cmd = strings.TrimSpace(strings.Split(parsed.Command, "\n")[0])
		exp = strings.TrimSpace(parsed.Explanation)
		return
	}
	return "", ""
}

func (a *app) aiInlineOverlay() {
	c := ui.Current()
	st := &a.aiInline

	ui.Box().Style(s.Position(s.Absolute), s.Top(12), s.Left(16), s.Right(16), s.Align(s.Center)).PassThrough(true).Children(func() {
		card := ui.Column().Key("aiInlineBar").Style(
			s.MaxWidth(580), s.Padding(10, 12), s.Gap(8), s.Radius(14),
			s.BorderWidth(1), s.BorderColor(s.Palette.Accent.Alpha(0.35)),
			s.Shadow(s.BoxShadow{X: 0, Y: 14, Blur: 36, Spread: -8, Color: design.ColorCardShadow}),
		).Material(glass.Glass{})

		card.OnShortcut(0, ui.KeyEscape, a.closeInlineAI)
		card.OnShortcut(chromeShortcut(), ui.KeyI, a.promoteInlineAIToDrawer)
		card.Children(func() {
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Icon(design.Icon("sparkles")).Style(s.FontSize(14), s.TextColor(s.Palette.Accent), s.NoShrink(true))
				ui.TextInput(st.query).
					Placeholder("描述你想执行的命令（Enter 生成 / 再次 Enter 填入终端，Esc 关闭）").
					OnSubmit(func() {
						if cmd := st.command.Peek(); cmd != "" && strings.TrimSpace(st.query.Peek()) == st.lastQuery {
							a.closeInlineAI()
							a.insertCommandToTerminal(cmd)
							return
						}
						a.runInlineAI()
					}).
					Key("aiInlineInput").
					AutoFocus().
					Style(s.Grow(1), s.MinWidth(0))

				ui.Show(st.loading, func() {
					loading.Arc(loading.Options{Size: 13, Color: s.Palette.Accent}).Label("生成中").Style(s.NoShrink(true))
				}, func() {
					ui.PrimaryButton(locales.AiInlineGenerate).Key("aiInlineGenBtn").
						Style(s.Height(26), s.Padding(0, 10), s.NoShrink(true)).
						OnClick(a.runInlineAI)
				})
				iconButton("external-link", "转入 AI 侧栏", a.promoteInlineAIToDrawer).
					Tooltip("转入右侧完整 AI Agent 面板")
				iconButton("x", "关闭快捷 AI", a.closeInlineAI)
			})

			ui.Show(func() bool { return st.err.Get() != "" }, func() {
				ui.Text(st.err).Key("aiInlineErr").Style(s.FontSize(design.TextSmall), s.TextColor(design.ColorDanger)).Selectable()
			})

			ui.Show(func() bool { return st.command.Get() != "" }, func() {
				ui.Column().Style(
					s.Padding(8, 10), s.Gap(6), s.Radius(8),
					s.Background(func() s.Color {
						if st.dangerous.Get() {
							return design.ColorDangerSoft
						}
						return design.ColorHover
					}),
					s.BorderWidth(1),
					s.BorderColor(func() s.Color {
						if st.dangerous.Get() {
							return design.ColorDanger.Alpha(0.5)
						}
						return design.ColorCardBorder
					}),
				).Children(func() {
					ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
						ui.Show(st.dangerous, func() {
							chip("高危", design.ColorDanger, design.ColorDangerSoft)
						})
						ui.Text(func() string { return "$ " + st.command.Get() }).
							Style(s.FontSize(design.TextSmall), s.Font(design.FontTerminal), s.BreakAll(true), s.Grow(1), s.MinWidth(0)).Selectable()
						ui.Button("复制").Key("aiInlineCopyBtn").Style(s.Height(22), s.Padding(0, 8), s.NoShrink(true)).OnClick(func() {
							c.WriteClipboard(st.command.Peek())
							a.toast(ui.Toast{Title: "命令已复制到剪贴板"})
						})
						ui.PrimaryButton(locales.AiInlineInsert).Key("aiInlineInsertBtn").Style(s.Height(22), s.Padding(0, 10), s.NoShrink(true)).OnClick(func() {
							cmd := st.command.Peek()
							a.closeInlineAI()
							a.insertCommandToTerminal(cmd)
						})
					})
					ui.Show(func() bool { return st.explanation.Get() != "" }, func() {
						ui.Text(st.explanation).Style(s.FontSize(design.TextSmall-0.5), s.TextColor(s.Palette.TextMuted))
					})
				})
			})
		})
	})
}
