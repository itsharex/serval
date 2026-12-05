// Package engine 提供不依赖界面（无 mygo 依赖）的后台核心能力：
// 远程服务器指标解析、终端纯文本会话日志缓冲落盘，以及基于加密保险库的主机公钥信任存储。
package engine

import (
	"bufio"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// MonitorProbeCommand 是向远端发送的单次综合监控探针命令。
const MonitorProbeCommand = `cat /proc/stat /proc/meminfo /proc/loadavg /proc/net/dev 2>/dev/null; df -k / 2>/dev/null`

// ServerStats 记录远程服务器的轻量监控指标。
type ServerStats struct {
	CPUPercent       float32   // CPU 总使用率 (0.0 ~ 100.0)
	HasCPU           bool      // 是否已完成至少两次采样以计算出 CPU 利用率
	Load1            float32   // 1 分钟平均负载
	Load5            float32   // 5 分钟平均负载
	MemUsedBytes     uint64    // 内存已用字节数
	MemTotalBytes    uint64    // 内存总量字节数
	DiskUsedBytes    uint64    // 根分区已用字节数
	DiskTotalBytes   uint64    // 根分区总量字节数
	NetRxBytesPerSec uint64    // 网络下行瞬时速率 (bytes/s)
	NetTxBytesPerSec uint64    // 网络上行瞬时速率 (bytes/s)
	HasNet           bool      // 是否已完成至少两次采样以计算出网络速率
	UpdatedAt        time.Time // 最后更新时间
	LastErr          string    // 最近一次探测失败提示
}

// MonitorSample 保存上一次采样的累计计数器，用于计算差分利用率与瞬时速率。
type MonitorSample struct {
	CPUTotal uint64
	CPUIdle  uint64
	NetRx    uint64
	NetTx    uint64
	At       time.Time
}

// FormatBytes 以易读方式格式化字节数（如 512 MB、2.4 GB）。
func FormatBytes(b uint64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
		tb = 1024 * gb
	)
	switch {
	case b >= tb:
		return fmt.Sprintf("%.1f TB", float64(b)/float64(tb))
	case b >= gb:
		return fmt.Sprintf("%.1f GB", float64(b)/float64(gb))
	case b >= mb:
		return fmt.Sprintf("%d MB", b/mb)
	case b >= kb:
		return fmt.Sprintf("%d KB", b/kb)
	default:
		return fmt.Sprintf("%d B", b)
	}
}

// FormatRate 以易读方式格式化瞬时速率（如 12 KB/s、1.5 MB/s）。
func FormatRate(bps uint64) string {
	return FormatBytes(bps) + "/s"
}

// ParseMonitorOutput 解析针对 Linux /proc 与 df 的综合探针输出，并结合上次采样计算 CPU 与网络速率。
func ParseMonitorOutput(raw string, prev MonitorSample, now time.Time) (ServerStats, MonitorSample) {
	var (
		cur         MonitorSample
		stats       ServerStats
		memAvail    uint64
		hasMemAvail bool
		memFree     uint64
		buffers     uint64
		cached      uint64
	)
	cur.At = now
	stats.UpdatedAt = now

	scanner := bufio.NewScanner(strings.NewReader(raw))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)

		switch {
		case len(fields) >= 5 && fields[0] == "cpu":
			var total, idle uint64
			for i := 1; i < len(fields); i++ {
				val, _ := strconv.ParseUint(fields[i], 10, 64)
				total += val
				if i == 4 || i == 5 {
					idle += val
				}
			}
			cur.CPUTotal, cur.CPUIdle = total, idle
			if prev.CPUTotal > 0 && total > prev.CPUTotal {
				stats.HasCPU = true
				dTotal := total - prev.CPUTotal
				dIdle := uint64(0)
				if idle >= prev.CPUIdle {
					dIdle = idle - prev.CPUIdle
				}
				if dTotal > 0 && dTotal >= dIdle {
					stats.CPUPercent = float32(dTotal-dIdle) * 100.0 / float32(dTotal)
				}
			}

		case strings.HasPrefix(line, "MemTotal:"):
			if len(fields) >= 2 {
				kbVal, _ := strconv.ParseUint(fields[1], 10, 64)
				stats.MemTotalBytes = kbVal * 1024
			}
		case strings.HasPrefix(line, "MemAvailable:"):
			if len(fields) >= 2 {
				kbVal, _ := strconv.ParseUint(fields[1], 10, 64)
				memAvail = kbVal * 1024
				hasMemAvail = true
			}
		case strings.HasPrefix(line, "MemFree:"):
			if len(fields) >= 2 {
				kbVal, _ := strconv.ParseUint(fields[1], 10, 64)
				memFree = kbVal * 1024
			}
		case strings.HasPrefix(line, "Buffers:"):
			if len(fields) >= 2 {
				kbVal, _ := strconv.ParseUint(fields[1], 10, 64)
				buffers = kbVal * 1024
			}
		case strings.HasPrefix(line, "Cached:"):
			if len(fields) >= 2 {
				kbVal, _ := strconv.ParseUint(fields[1], 10, 64)
				cached = kbVal * 1024
			}

		// df -k / 根目录磁盘信息（置于 /proc/net/dev 冒号匹配前，避免 NFS 根挂载被吞）
		case (strings.HasPrefix(line, "/") || strings.HasSuffix(line, " /") || strings.Contains(line, "root")) && len(fields) >= 6:
			totalBlocks, _ := strconv.ParseUint(fields[1], 10, 64)
			usedBlocks, _ := strconv.ParseUint(fields[2], 10, 64)
			if totalBlocks > 0 {
				stats.DiskTotalBytes = totalBlocks * 1024
				stats.DiskUsedBytes = usedBlocks * 1024
			}

		case strings.Contains(line, ":"):
			if !strings.HasPrefix(fields[0], "lo:") && !strings.HasPrefix(line, "lo:") {
				parts := strings.Split(line, ":")
				if len(parts) == 2 {
					netFields := strings.Fields(parts[1])
					if len(netFields) >= 9 {
						rx, _ := strconv.ParseUint(netFields[0], 10, 64)
						tx, _ := strconv.ParseUint(netFields[8], 10, 64)
						cur.NetRx += rx
						cur.NetTx += tx
					}
				}
			}

		case len(fields) >= 3 && !strings.Contains(line, ":"):
			l1, err1 := strconv.ParseFloat(fields[0], 32)
			l5, err2 := strconv.ParseFloat(fields[1], 32)
			if err1 == nil && err2 == nil && l1 >= 0 && l5 >= 0 && stats.Load1 == 0 {
				stats.Load1 = float32(l1)
				stats.Load5 = float32(l5)
			}
		}
	}

	if stats.MemTotalBytes > 0 {
		avail := memAvail
		if !hasMemAvail {
			avail = memFree + buffers + cached
		}
		if stats.MemTotalBytes >= avail {
			stats.MemUsedBytes = stats.MemTotalBytes - avail
		}
	}

	if !prev.At.IsZero() && now.After(prev.At) {
		durationSec := now.Sub(prev.At).Seconds()
		if durationSec > 0.1 {
			stats.HasNet = true
			if cur.NetRx >= prev.NetRx {
				stats.NetRxBytesPerSec = uint64(float64(cur.NetRx-prev.NetRx) / durationSec)
			}
			if cur.NetTx >= prev.NetTx {
				stats.NetTxBytesPerSec = uint64(float64(cur.NetTx-prev.NetTx) / durationSec)
			}
		}
	}

	return stats, cur
}
