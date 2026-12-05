package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"serval/core/ai"
	"serval/design"

	"github.com/egoist/mygo/ui"
)

type aiAuditEntry struct {
	Time       time.Time `json:"time"`
	Source     string    `json:"source"` // "builtin" | "mcp"
	Host       string    `json:"host"`
	Mode       string    `json:"mode"`
	Tool       string    `json:"tool"`
	ApprovedBy string    `json:"approvedBy"` // "auto" | "user" | "denied" | "blocked"
	Summary    string    `json:"summary"`
	Outcome    string    `json:"outcome"` // "ok" | "error"
}

type aiAuditLog struct {
	mu      sync.Mutex
	entries []aiAuditEntry
	logPath string
}

func (a *app) ensureAIAudit() *aiAuditLog {
	if a.aiAudit == nil {
		p := ""
		if a.vault != nil && a.vault.Path() != "" {
			p = filepath.Join(filepath.Dir(a.vault.Path()), "ai-audit.jsonl")
		}
		a.aiAudit = &aiAuditLog{logPath: p}
	}
	return a.aiAudit
}

func (a *app) recordAIAudit(entry aiAuditEntry) {
	if entry.Time.IsZero() {
		entry.Time = time.Now()
	}
	if !a.disableAIRedact.Load() {
		entry.Summary, _ = ai.RedactSecrets(entry.Summary)
	}
	entry.Summary, _ = ai.StripANSIAndBidi(entry.Summary)
	if len([]rune(entry.Summary)) > 240 {
		r := []rune(entry.Summary)
		entry.Summary = string(r[:240]) + "…"
	}
	al := a.ensureAIAudit()
	al.mu.Lock()
	al.entries = append(al.entries, entry)
	if len(al.entries) > 200 {
		al.entries = al.entries[len(al.entries)-200:]
	}
	logPath := al.logPath
	persist := a.aiAuditFile.Load()
	al.mu.Unlock()

	if persist && logPath != "" {
		if b, err := json.Marshal(entry); err == nil {
			if f, oErr := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600); oErr == nil {
				_, _ = f.Write(append(b, '\n'))
				_ = f.Close()
			}
		}
	}
}

func (a *app) snapshotAIAudit() []aiAuditEntry {
	al := a.ensureAIAudit()
	al.mu.Lock()
	defer al.mu.Unlock()
	out := make([]aiAuditEntry, len(al.entries))
	copy(out, al.entries)
	return out
}

func (a *app) clearAIAudit() {
	if a.aiAudit == nil {
		return
	}
	a.aiAudit.mu.Lock()
	a.aiAudit.entries = nil
	a.aiAudit.mu.Unlock()
}

func (a *app) aiAuditModal(c *ui.Context, colors design.Colors) {
	if !a.ai.auditOpen {
		return
	}
	t := c.Theme()
	entries := a.snapshotAIAudit()
	sheet(c, colors, &a.ai.auditOpen, nil, 720, 16, func() {
		ui.Column(c).Gap(10).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Text(c, fmt.Sprintf("AI 操作审计记录（%d）", len(entries))).FontSize(design.TextHeading).FontWeight(600).Grow(1)
				ui.Button(c.Key("aiAuditCopyBtn"), "复制 JSONL").Height(26).Padding(0, 10).OnClick(func() {
					var sb strings.Builder
					for _, e := range entries {
						if b, err := json.Marshal(e); err == nil {
							sb.Write(b)
							sb.WriteByte('\n')
						}
					}
					c.WriteClipboard(sb.String())
					a.toast(ui.Toast{Title: "审计记录已复制到剪贴板"})
				})
				iconButton(c.Key("aiAuditCloseBtn"), colors, "x", "关闭", func() {
					a.ai.auditOpen = false
				})
			})
			ui.Box(c).Height(380).Radius(8).Background(colors.Card).Border(1, colors.CardBorder).Clip().Children(func() {
				ui.Scroll(c.Key("aiAuditScroll")).Fill().TrackScroll(&a.ai.auditScroll).Children(func() {
					ui.Column(c).Padding(10).Gap(6).Children(func() {
						if len(entries) == 0 {
							ui.Text(c, "当前会话暂无 AI 工具执行或文件变更审计记录。").FontSize(design.TextSmall).TextColor(t.TextMuted)
							return
						}
						for i := len(entries) - 1; i >= 0; i-- {
							e := entries[i]
							ui.Column(c).Padding(7, 9).Gap(3).Radius(6).Background(colors.Hover).Border(1, colors.Hairline).Children(func() {
								ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
									ui.Text(c, e.Time.Format("15:04:05")).FontSize(design.TextSmall - 1).Font(design.FontTerminal).TextColor(colors.TextFaint)
									chip(c, e.Source, t.Accent, t.Accent.Alpha(0.12))
									ui.Text(c, e.Tool).FontSize(design.TextSmall).FontWeight(600)
									ui.Text(c, "· "+e.Host).FontSize(design.TextSmall - 0.5).TextColor(t.TextMuted).SingleLine().Ellipsis("…").Grow(1).MinWidth(0)
									outCol := colors.Live
									if e.Outcome != "ok" {
										outCol = colors.Danger
									}
									ui.Text(c, e.ApprovedBy+"/"+e.Outcome).FontSize(design.TextSmall - 1).TextColor(outCol)
								})
								if e.Summary != "" {
									ui.Text(c, e.Summary).FontSize(design.TextSmall - 0.5).Font(design.FontTerminal).TextColor(t.TextMuted).Selectable()
								}
							})
						}
					})
				})
			})
		})
	})
}
