package main

import (
	"encoding/json"

	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"serval/core/ai"
	"serval/design"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type aiAuditEntry struct {
	Time       time.Time `json:"time"`
	Source     string    `json:"source"` // "builtin" | "mcp"
	Host       string    `json:"host"`
	TabID      int       `json:"tabId,omitempty"`
	HostID     string    `json:"hostId,omitempty"`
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

func (a *app) emitAIAudit() {
	if a.ai.auditRev != nil {
		a.ai.auditRev.Update(func(n int) int { return n + 1 })
	}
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
	if a.post != nil {
		a.post(func() { a.emitAIAudit() })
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
	a.emitAIAudit()
}

func (a *app) aiAuditModal() {
	c := ui.Current()
	size := c.Size()
	a.sheet(a.ai.auditOpen, 720, 16, nil, func() {
		ui.DynamicOn(a.ai.auditRev.Get, func(_ int) {
			entries := a.snapshotAIAudit()
			ui.Column().Style(s.Gap(10)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
					ui.Textf("AI 操作审计记录（%d）", len(entries)).Style(s.FontSize(design.TextHeading), s.FontWeight(600), s.Grow(1))
					ui.Button("复制 JSONL").Key("aiAuditCopyBtn").Style(s.Height(26), s.Padding(0, 10)).OnClick(func() {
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
					iconButton("x", "关闭审计记录", func() {
						a.ai.auditOpen.Set(false)
					})
				})
				ui.Box().Style(s.Height(func() float32 {
					if h := size.Get().Height; h > 0 {
						return min(max(h-160, 160), 380)
					}
					return 380
				}), s.Radius(8), s.Background(design.ColorCard), s.BorderWidth(1), s.BorderColor(design.ColorCardBorder), s.Overflow(s.Clip)).Children(func() {
					ui.ScrollView().Key("aiAuditScroll").Style(s.Width(s.Fill), s.Height(s.Fill)).TrackScroll(a.ai.auditScroll).Children(func() {
						ui.Column().Style(s.Padding(10), s.Gap(6)).Children(func() {
							if len(entries) == 0 {
								ui.Text("当前会话暂无 AI 工具执行或文件变更审计记录。").Style(s.FontSize(design.TextSmall), s.TextColor(s.Palette.TextMuted))
								return
							}
							for i := len(entries) - 1; i >= 0; i-- {
								e := entries[i]
								ui.Column().Style(s.Padding(7, 9), s.Gap(3), s.Radius(6), s.Background(design.ColorHover), s.BorderWidth(1), s.BorderColor(design.ColorHairline)).Children(func() {
									ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
										ui.Text(e.Time.Format("15:04:05")).Style(s.FontSize(design.TextSmall-1), s.Font(design.FontTerminal), s.TextColor(design.ColorTextFaint))
										chip(e.Source, s.Palette.Accent, s.Palette.Accent.Alpha(0.12))
										ui.Text(e.Tool).Style(s.FontSize(design.TextSmall), s.FontWeight(600))
										ui.Text("· "+e.Host).Style(s.FontSize(design.TextSmall-0.5), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.MinWidth(0))
										outCol := design.ColorLive
										if e.Outcome != "ok" {
											outCol = design.ColorDanger
										}
										ui.Text(e.ApprovedBy+"/"+e.Outcome).Style(s.FontSize(design.TextSmall-1), s.TextColor(outCol))
									})
									if e.Summary != "" {
										ui.Text(e.Summary).Style(s.FontSize(design.TextSmall-0.5), s.Font(design.FontTerminal), s.TextColor(s.Palette.TextMuted), s.BreakAll(true)).Selectable()
									}
								})
							}
						})
					})
				})
			})
		})
	})
}
