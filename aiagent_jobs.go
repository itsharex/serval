package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"serval/core/ai"
	"serval/core/sshconn"
)

type aiBackgroundJob struct {
	id        string
	tabID     int
	command   string
	startedAt time.Time
	cancel    context.CancelFunc

	mu        sync.Mutex
	done      bool
	exitCode  int
	errText   string
	lines     []string
	pending   strings.Builder
	truncated bool
}

func (j *aiBackgroundJob) appendChunk(chunk string) {
	if chunk == "" {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	const maxJobLines = 4000
	j.pending.WriteString(strings.ReplaceAll(chunk, "\r\n", "\n"))
	raw := j.pending.String()
	for {
		idx := strings.IndexByte(raw, '\n')
		if idx < 0 {
			break
		}
		line := raw[:idx]
		raw = raw[idx+1:]
		if len(j.lines) >= maxJobLines {
			j.lines = j.lines[1:]
			j.truncated = true
		}
		j.lines = append(j.lines, line)
	}
	j.pending.Reset()
	j.pending.WriteString(raw)
}

func (j *aiBackgroundJob) finish(exitCode int, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if rem := j.pending.String(); rem != "" {
		j.lines = append(j.lines, rem)
		j.pending.Reset()
	}
	j.done = true
	j.exitCode = exitCode
	if err != nil {
		j.errText = err.Error()
	}
}

func (j *aiBackgroundJob) snapshot(offset, limit int, redact bool) (done bool, exitCode int, errText string, totalLines int, out string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	done = j.done
	exitCode = j.exitCode
	errText = j.errText
	totalLines = len(j.lines)
	if offset <= 0 {
		offset = 1
	}
	if limit <= 0 {
		limit = 80
	}
	if limit > 200 {
		limit = 200
	}
	start := offset - 1
	if start >= totalLines {
		return done, exitCode, errText, totalLines, ""
	}
	end := min(start+limit, totalLines)
	joined := strings.Join(j.lines[start:end], "\n")
	clean, _ := ai.StripANSIAndBidi(joined)
	if redact {
		clean, _ = ai.RedactSecrets(clean)
	}
	return done, exitCode, errText, totalLines, clean
}

type aiJobRegistry struct {
	mu   sync.Mutex
	seq  int
	jobs map[string]*aiBackgroundJob
}

func (a *app) ensureAIJobs() *aiJobRegistry {
	if a.aiJobs == nil {
		a.aiJobs = &aiJobRegistry{jobs: map[string]*aiBackgroundJob{}}
	}
	return a.aiJobs
}

func (a *app) startBackgroundJob(snap aiSessionSnapshot, cmd string, timeout time.Duration) (string, error) {
	reg := a.ensureAIJobs()
	reg.mu.Lock()
	activeForTab := 0
	for _, jb := range reg.jobs {
		jb.mu.Lock()
		isRunning := !jb.done && jb.tabID == snap.tabID
		jb.mu.Unlock()
		if isRunning {
			activeForTab++
		}
	}
	if activeForTab >= 4 {
		reg.mu.Unlock()
		return "", fmt.Errorf("当前会话后台任务数已达上限（最多 4 个并发），请先等待或停止已有任务")
	}
	reg.seq++
	id := fmt.Sprintf("job_%d", reg.seq)
	parentCtx := a.vaultCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if timeout <= 0 || timeout > 30*time.Minute {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	jb := &aiBackgroundJob{
		id:        id,
		tabID:     snap.tabID,
		command:   cmd,
		startedAt: time.Now(),
		cancel:    cancel,
	}
	reg.jobs[id] = jb
	if len(reg.jobs) > 32 {
		for k, v := range reg.jobs {
			v.mu.Lock()
			finished := v.done
			v.mu.Unlock()
			if finished && k != id {
				delete(reg.jobs, k)
				if len(reg.jobs) <= 32 {
					break
				}
			}
		}
	}
	reg.mu.Unlock()

	go func() {
		defer cancel()
		emitChunk := func(stream, chunk string) {
			if stream == "stderr" && chunk != "" {
				jb.appendChunk("[stderr] " + chunk)
				return
			}
			jb.appendChunk(chunk)
		}
		var res sshconn.ExecResult
		var err error
		if snap.isLocal {
			res, err = execLocalCommandStream(ctx, cmd, snap.liveDir, 1<<20, emitChunk)
		} else {
			remoteCmd := wrapRemoteCommandWithDir(cmd, snap.liveDir)
			res, err = snap.client.ExecContextStream(ctx, remoteCmd, 1<<20, emitChunk)
		}
		jb.finish(res.ExitCode, err)
	}()
	return id, nil
}

func (a *app) pollBackgroundJob(jobID string, offset, limit int, redact bool) (string, bool) {
	reg := a.ensureAIJobs()
	reg.mu.Lock()
	jb := reg.jobs[strings.TrimSpace(jobID)]
	reg.mu.Unlock()
	if jb == nil {
		return fmt.Sprintf("未找到后台任务 %q", jobID), true
	}
	done, code, errText, total, out := jb.snapshot(offset, limit, redact)
	status := "running"
	if done {
		status = fmt.Sprintf("exited(%d)", code)
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("job_id=%s status=%s total_lines=%d elapsed=%ds\n", jb.id, status, total, int(time.Since(jb.startedAt).Seconds())))
	if errText != "" {
		b.WriteString("error: " + errText + "\n")
	}
	if out != "" {
		b.WriteString(ai.WrapUntrustedOutput("exec_poll", out))
	} else {
		b.WriteString("(暂无新输出)")
	}
	return strings.TrimSpace(b.String()), false
}

func (a *app) stopBackgroundJob(jobID string) (string, bool) {
	reg := a.ensureAIJobs()
	reg.mu.Lock()
	jb := reg.jobs[strings.TrimSpace(jobID)]
	reg.mu.Unlock()
	if jb == nil {
		return fmt.Sprintf("未找到后台任务 %q", jobID), true
	}
	if jb.cancel != nil {
		jb.cancel()
	}
	return fmt.Sprintf("已发送中止信号给后台任务 %s", jb.id), false
}

func (a *app) stopBackgroundJobsForTab(tabID int) {
	if a.aiJobs == nil || tabID <= 0 {
		return
	}
	a.aiJobs.mu.Lock()
	defer a.aiJobs.mu.Unlock()
	for _, jb := range a.aiJobs.jobs {
		if jb != nil && jb.tabID == tabID && jb.cancel != nil {
			jb.cancel()
		}
	}
}

func (a *app) stopAllBackgroundJobs() {
	if a.aiJobs == nil {
		return
	}
	a.aiJobs.mu.Lock()
	defer a.aiJobs.mu.Unlock()
	for _, jb := range a.aiJobs.jobs {
		if jb != nil && jb.cancel != nil {
			jb.cancel()
		}
	}
	a.aiJobs.jobs = map[string]*aiBackgroundJob{}
}
