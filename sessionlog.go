package main

import (
	"os"
	"strings"
	"time"

	"serval/core/engine"

	"github.com/egoist/mygo/ui"
)

type sessionLog struct{ engine.SessionLog }

type sessionStripper struct{ engine.SessionStripper }

func (s *sessionLog) write(p []byte) error        { return s.SessionLog.Write(p) }
func (s *sessionLog) open(dir, name string) error { return s.SessionLog.Open(dir, name) }
func (s *sessionLog) activeDir() string           { return s.SessionLog.ActiveDir() }
func (s *sessionLog) close() {
	if s == nil {
		return
	}
	s.SessionLog.Close()
}

func (s *sessionStripper) apply(p []byte) string { return s.SessionStripper.Apply(p) }
func (s *sessionStripper) flush() string         { return s.SessionStripper.Flush() }

func sessionLogFileName(host string, paneID int, now time.Time) string {
	return engine.SessionLogFileName(host, paneID, now)
}

func sanitizeLogName(name string) string { return engine.SanitizeLogName(name) }

func (a *app) ensureSessionLog(t *tab, p *pane) {
	if p == nil || p.log == nil || p.zconn == nil {
		return
	}
	if !a.local.SessionLog || strings.TrimSpace(a.local.SessionLogDir) == "" {
		p.log.close()
		return
	}
	dir := a.local.SessionLogDir
	if p.log.activeDir() == dir {
		return
	}
	name := sessionLogFileName(t.host.Name, p.id, time.Now())
	if err := p.log.open(dir, name); err != nil {
		a.noteSessionLogError()
	}
}

func (a *app) refreshSessionLogs() {
	for _, t := range a.tabs {
		if t.root == nil {
			continue
		}
		t.root.each(func(p *pane) { a.ensureSessionLog(t, p) })
	}
}

func (a *app) noteSessionLogError() {
	if a.sessionLogNoted {
		return
	}
	a.sessionLogNoted = true
	a.toast(ui.Toast{Title: "没法写入会话日志", Description: "请检查日志文件夹是否还在，然后在设置里重新选择。"})
}

func (a *app) setSessionLog(on bool) {
	if on && strings.TrimSpace(a.local.SessionLogDir) == "" {
		a.settingsPanel.sessionLog.Set(false)
		a.pickSessionLogDir(true)
		return
	}
	next := a.local
	next.SessionLog = on
	if err := a.saveLocal(next); err != nil {
		a.settingsPanel.err.Set("没能保存会话日志设置。")
		a.settingsPanel.sessionLog.Set(a.local.SessionLog)
		return
	}
	a.sessionLogNoted = false
	a.refreshSessionLogs()
}

// pickSessionLogDir 在后台打开文件夹选择框。enable 为真时，选中后顺便打开记录。
func (a *app) pickSessionLogDir(enable bool) {
	if a.chooseLogDir == nil || a.sessionLogPicking {
		return
	}
	a.sessionLogPicking = true
	go func() {
		dir, err := a.chooseLogDir()
		a.post(func() {
			a.sessionLogPicking = false
			if err != nil || strings.TrimSpace(dir) == "" {
				a.settingsPanel.sessionLog.Set(a.local.SessionLog)
				if err != nil {
					a.toast(ui.Toast{Title: "没能选择日志文件夹", Description: "可以稍后再试一次。"})
				}
				return
			}
			info, statErr := os.Stat(dir)
			if statErr != nil || !info.IsDir() {
				a.settingsPanel.sessionLog.Set(a.local.SessionLog)
				a.toast(ui.Toast{Title: "选中的不是文件夹", Description: "请重新选择一个用来存放日志的文件夹。"})
				return
			}
			next := a.local
			next.SessionLogDir = dir
			if enable {
				next.SessionLog = true
			}
			if err := a.saveLocal(next); err != nil {
				a.settingsPanel.err.Set("没能保存会话日志设置。")
				a.settingsPanel.sessionLog.Set(a.local.SessionLog)
				return
			}
			a.settingsPanel.sessionLog.Set(next.SessionLog)
			a.sessionLogNoted = false
			a.refreshSessionLogs()
			a.toast(ui.Toast{Title: "已选择日志文件夹"})
		})
	}()
}
