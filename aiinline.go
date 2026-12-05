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
	"github.com/egoist/mygo/ui"
)

type aiInlineState struct {
	open        bool
	fresh       bool
	query       string
	lastQuery   string
	command     string
	explanation string
	dangerous   bool
	loading     bool
	err         string
	cancel      context.CancelFunc
	reqSeq      uint64
	showDetail  bool
}

func (a *app) openInlineAI() {
	if a.current() == nil {
		a.openAI()
		return
	}
	if a.aiInline.open {
		a.closeInlineAI()
		return
	}
	a.aiInline = aiInlineState{
		open:  true,
		fresh: true,
	}
}

func (a *app) closeInlineAI() {
	if a.aiInline.cancel != nil {
		a.aiInline.cancel()
		a.aiInline.cancel = nil
	}
	a.aiInline.reqSeq++
	a.aiInline.open = false
	a.aiInline.loading = false
}

func (a *app) promoteInlineAIToDrawer() {
	q := strings.TrimSpace(a.aiInline.query)
	cmd := strings.TrimSpace(a.aiInline.command)
	a.closeInlineAI()
	a.openAI()
	if q != "" {
		if cmd != "" {
			a.ai.query = q + "\n\n（行内已生成参考命令：`" + cmd + "`）"
		} else {
			a.ai.query = q
		}
	}
}

func (a *app) runInlineAI() {
	q := strings.TrimSpace(a.aiInline.query)
	if q == "" || a.aiInline.loading {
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
	a.aiInline.loading = true
	a.aiInline.err = ""
	a.aiInline.lastQuery = q
	a.aiInline.command = ""
	a.aiInline.explanation = ""
	a.aiInline.dangerous = false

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
			a.aiInline.loading = false
			a.aiInline.cancel = nil
			if err != nil {
				a.aiInline.err = friendlyAIError(err)
				return
			}
			cmd, exp := parseInlineAIResponse(raw)
			if cmd == "" {
				a.aiInline.err = "未能生成有效的单行命令，可按 ⌘I 转入右侧 AI 面板详细排查"
				return
			}
			a.aiInline.command = cmd
			a.aiInline.explanation = exp
			a.aiInline.dangerous = ai.IsDangerousCommand(cmd)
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

func (a *app) aiInlineOverlay(c *ui.Context, colors design.Colors) {
	st := &a.aiInline
	if !st.open {
		return
	}
	t := c.Theme()
	ui.Box(c).Absolute().Top(12).Left(16).Right(16).AlignItems(ui.Center).PassThrough().Children(func() {
		card := ui.Column(c.Key("aiInlineBar")).MaxWidth(580).Padding(10, 12).Gap(8).
			Radius(14).Material(glass.Glass{}).Border(1, t.Accent.Alpha(0.35)).
			Shadow(0, 14, 36, -8, colors.CardShadow)
		card.OnShortcut(0, ui.KeyEscape, a.closeInlineAI)
		card.OnShortcut(chromeShortcut(), ui.KeyI, a.promoteInlineAIToDrawer)
		card.Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, design.Icon("sparkles")).FontSize(14).TextColor(t.Accent).Shrink(0)
				in := ui.TextInput(c.Key("aiInlineInput"), &st.query).
					Placeholder("描述你想执行的命令（Enter 生成 / 再次 Enter 填入终端，Esc 关闭）").
					Grow(1).MinWidth(0)
				if st.fresh {
					in.AutoFocus()
					st.fresh = false
				}
				in.OnSubmit(func() {
					if st.command != "" && strings.TrimSpace(st.query) == st.lastQuery {
						cmd := st.command
						a.closeInlineAI()
						a.insertCommandToTerminal(cmd)
						return
					}
					a.runInlineAI()
				})
				if st.loading {
					loading.Arc(c, loading.Options{Size: 13, Color: t.Accent}).Label("生成中").Shrink(0)
				} else {
					ui.PrimaryButton(c.Key("aiInlineGenBtn"), locales.AiInlineGenerate()).Height(26).Padding(0, 10).Shrink(0).OnClick(a.runInlineAI)
				}
				iconButton(c.Key("aiInlinePromoteBtn"), colors, "external-link", "转入 AI 侧栏", a.promoteInlineAIToDrawer).
					Tooltip("转入右侧完整 AI Agent 面板")
				iconButton(c.Key("aiInlineCloseBtn"), colors, "x", "关闭", a.closeInlineAI)
			})

			if st.err != "" {
				ui.Text(c.Key("aiInlineErr"), st.err).FontSize(design.TextSmall).TextColor(colors.Danger).Selectable()
			}

			if st.command != "" {
				bg := colors.Hover
				border := colors.CardBorder
				if st.dangerous {
					bg = colors.DangerSoft
					border = colors.Danger.Alpha(0.5)
				}
				ui.Column(c).Padding(8, 10).Gap(6).Radius(8).Background(bg).Border(1, border).Children(func() {
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						if st.dangerous {
							chip(c, "高危", colors.Danger, colors.DangerSoft)
						}
						ui.Text(c, "$ "+st.command).FontSize(design.TextSmall).Font(design.FontTerminal).Selectable().Grow(1).MinWidth(0)
						ui.Button(c.Key("aiInlineCopyBtn"), "复制").Height(22).Padding(0, 8).Shrink(0).OnClick(func() {
							c.WriteClipboard(st.command)
							a.toast(ui.Toast{Title: "命令已复制到剪贴板"})
						})
						ui.PrimaryButton(c.Key("aiInlineInsertBtn"), locales.AiInlineInsert()).Height(22).Padding(0, 10).Shrink(0).OnClick(func() {
							cmd := st.command
							a.closeInlineAI()
							a.insertCommandToTerminal(cmd)
						})
					})
					if st.explanation != "" {
						ui.Text(c, st.explanation).FontSize(design.TextSmall - 0.5).TextColor(t.TextMuted)
					}
				})
			}
		})
	})
}
