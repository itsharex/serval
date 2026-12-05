package ai

import (
	"bufio"
	"io"
	"strings"
	"time"
)

// scanSSE 统一按行扫描 SSE 事件流（64 KiB 初始缓冲，4 MiB 上限），
// 自动跳过空行与注释、跟踪 event 类型并在遇到 [DONE] 或回调请求停止时结束。
func scanSSE(r io.Reader, onData func(eventType, data string) (stop bool, err error)) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)

	var currentEvent string
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			currentEvent = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		evType := currentEvent
		currentEvent = ""
		stop, err := onData(evType, data)
		if err != nil {
			return err
		}
		if stop {
			break
		}
	}
	return scanner.Err()
}

type emitThrottler struct {
	last     time.Time
	interval time.Duration
}

func (t *emitThrottler) shouldEmit(force bool) bool {
	now := time.Now()
	if !force && !t.last.IsZero() && now.Sub(t.last) < t.interval {
		return false
	}
	t.last = now
	return true
}
