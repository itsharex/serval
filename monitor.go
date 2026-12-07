package main

import (
	"context"
	"time"

	"serval/core/engine"
	"serval/core/hosts"
	"serval/core/sshconn"
)

// ServerStats 记录远程服务器的轻量监控指标。
type ServerStats = engine.ServerStats

type statSample = engine.MonitorSample

func formatBytes(b uint64) string { return engine.FormatBytes(b) }

func formatRate(bps uint64) string { return engine.FormatRate(bps) }

func parseProcMetrics(raw string, prev statSample, now time.Time) (ServerStats, statSample) {
	return engine.ParseMonitorOutput(raw, prev, now)
}

const monitorScript = engine.MonitorProbeCommand

// toggleMonitor 开启或关闭指定标签的实时服务器监控。
func (a *app) toggleMonitor(t *tab) {
	if t == nil || t.local || t.host.EffectiveProtocol() != hosts.ProtocolSSH {
		return
	}
	t.initSignals()
	open := !t.monitorOpen.Peek()
	t.monitorOpen.Set(open)
	if t.host.ID != "" {
		next := a.local
		m := make(map[string]bool, len(next.HostMonitor)+1)
		for k, v := range next.HostMonitor {
			m[k] = v
		}
		m[t.host.ID] = open
		next.HostMonitor = m
		_ = a.saveLocal(next)
	}
	if open {
		a.startTabMonitor(t)
	} else {
		a.stopTabMonitor(t)
	}
}

func probeMonitor(parent context.Context, client *sshconn.Client) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	res, err := client.ExecContext(ctx, monitorScript, 64<<10)
	if err != nil {
		return "", err
	}
	return res.Stdout, nil
}

func (a *app) startTabMonitor(t *tab) {
	if t.client == nil || t.monitorStop != nil {
		return
	}
	stop := make(chan struct{})
	t.monitorStop = stop
	baseCtx, baseCancel := context.WithCancel(context.Background())

	go func(client *sshconn.Client) {
		defer baseCancel()
		go func() {
			select {
			case <-stop:
				baseCancel()
			case <-baseCtx.Done():
			}
		}()
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()

		var sample statSample
		// 首次先采一次基准数据
		if out, err := probeMonitor(baseCtx, client); err == nil {
			select {
			case <-stop:
				return
			default:
			}
			now := time.Now()
			stats, next := parseProcMetrics(out, sample, now)
			sample = next
			if a.post != nil {
				a.post(func() {
					if t.monitorOpen.Peek() && t.monitorStop == stop {
						t.stats = stats
						t.emitStats()
					}
				})
			}
		} else {
			select {
			case <-stop:
				return
			default:
			}
			if a.post != nil {
				a.post(func() {
					if t.monitorOpen.Peek() && t.monitorStop == stop {
						t.stats.LastErr = "监控探测失败"
						t.emitStats()
					}
				})
			}
		}

		for {
			select {
			case <-stop:
				return
			case now := <-ticker.C:
				out, err := probeMonitor(baseCtx, client)
				if err != nil {
					if a.post != nil {
						a.post(func() {
							if t.monitorOpen.Peek() && t.monitorStop == stop {
								t.stats.LastErr = "监控探测失败"
								t.emitStats()
							}
						})
					}
					continue
				}
				stats, next := parseProcMetrics(out, sample, now)
				sample = next
				if a.post != nil {
					a.post(func() {
						if t.monitorOpen.Peek() && t.monitorStop == stop {
							t.stats = stats
							t.emitStats()
						}
					})
				}
			}
		}
	}(t.client)
}

func (a *app) stopTabMonitor(t *tab) {
	if t.monitorStop != nil {
		close(t.monitorStop)
		t.monitorStop = nil
	}
	t.stats = ServerStats{}
	t.emitStats()
}
