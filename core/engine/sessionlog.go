package engine

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// SessionLog 把远程终端收到的输出剥离 ANSI 控制序列后按缓冲+节流 fsync 写入纯文本文件。
type SessionLog struct {
	mu       sync.Mutex
	f        *os.File
	bw       *bufio.Writer
	dir      string
	strip    SessionStripper
	failed   bool
	lastSync time.Time
	OnError  func(error)
}

// SessionStripper 跨多次写入保持当前行，因为回车与 UTF-8 多字节序列可能落在两个数据包之间。
type SessionStripper struct {
	pending []byte
	line    []rune
	col     int
	done    strings.Builder
}

func (s *SessionLog) Write(p []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil || s.failed || len(p) == 0 {
		return nil
	}
	text := s.strip.Apply(p)
	if text == "" {
		return nil
	}
	if _, err := s.bw.WriteString(text); err != nil {
		s.failed = true
		if s.OnError != nil {
			s.OnError(err)
		}
		return err
	}
	if strings.Contains(text, "\n") {
		if err := s.bw.Flush(); err != nil {
			s.failed = true
			if s.OnError != nil {
				s.OnError(err)
			}
			return err
		}
		if time.Since(s.lastSync) >= time.Second {
			_ = s.f.Sync()
			s.lastSync = time.Now()
		}
	}
	return nil
}

func (s *SessionLog) Open(dir, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f != nil && s.dir == dir && !s.failed {
		return nil
	}
	s.closeLocked()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	s.f = f
	s.bw = bufio.NewWriterSize(f, 16<<10)
	s.dir = dir
	s.failed = false
	s.lastSync = time.Now()
	return nil
}

func (s *SessionLog) ActiveDir() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil || s.failed {
		return ""
	}
	return s.dir
}

func (s *SessionLog) CloseFile() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil {
		return nil
	}
	return s.f.Close()
}

func (s *SessionLog) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeLocked()
}

func (s *SessionLog) closeLocked() {
	if s.f == nil {
		return
	}
	if tail := s.strip.Flush(); tail != "" && s.bw != nil {
		_, _ = s.bw.WriteString(tail)
	}
	if s.bw != nil {
		_ = s.bw.Flush()
	}
	_ = s.f.Sync()
	_ = s.f.Close()
	s.f = nil
	s.bw = nil
	s.strip = SessionStripper{}
}

func (s *SessionStripper) Apply(p []byte) string {
	if len(s.pending) > 0 {
		p = append(append([]byte(nil), s.pending...), p...)
		s.pending = nil
	}
	s.done.Reset()
	for i := 0; i < len(p); {
		if p[i] == 0x1b {
			next, ok := skipEscape(p, i)
			if !ok {
				s.hold(p[i:])
				break
			}
			i = next
			continue
		}
		b := p[i]
		switch b {
		case '\r':
			s.col = 0
			i++
			continue
		case '\n':
			s.commit()
			i++
			continue
		case '\b':
			if s.col > 0 {
				s.col--
			}
			i++
			continue
		case '\t':
			n := 8 - (s.col % 8)
			for range n {
				s.put(' ')
			}
			i++
			continue
		}
		if b < 0x20 || b == 0x7f {
			i++
			continue
		}
		if !utf8.FullRune(p[i:]) {
			s.hold(p[i:])
			break
		}
		r, size := utf8.DecodeRune(p[i:])
		if r == utf8.RuneError && size == 1 {
			i++
			continue
		}
		s.put(r)
		i += size
	}
	return s.done.String()
}

func (s *SessionStripper) hold(rest []byte) {
	if len(rest) > 4096 {
		return
	}
	s.pending = append([]byte(nil), rest...)
}

func (s *SessionStripper) put(r rune) {
	if s.col < len(s.line) {
		s.line[s.col] = r
	} else {
		s.line = append(s.line, r)
	}
	s.col++
}

func (s *SessionStripper) commit() {
	s.done.WriteString(string(s.line))
	s.done.WriteByte('\n')
	s.line = s.line[:0]
	s.col = 0
}

func (s *SessionStripper) Flush() string {
	if s.col == 0 && len(s.line) == 0 && len(s.pending) == 0 {
		return ""
	}
	text := string(s.line)
	s.line = s.line[:0]
	s.col = 0
	s.pending = nil
	return text
}

func skipEscape(p []byte, i int) (next int, ok bool) {
	if i+1 >= len(p) {
		return i, false
	}
	switch p[i+1] {
	case '[':
		for j := i + 2; j < len(p); j++ {
			if p[j] >= 0x40 && p[j] <= 0x7e {
				return j + 1, true
			}
		}
		return i, false
	case ']', 'P', 'X', '^', '_':
		for j := i + 2; j < len(p); j++ {
			if p[j] == 0x07 {
				return j + 1, true
			}
			if p[j] == 0x1b {
				if j+1 >= len(p) {
					return i, false
				}
				if p[j+1] == '\\' {
					return j + 2, true
				}
			}
		}
		return i, false
	case '(', ')', '*', '+':
		if i+2 >= len(p) {
			return i, false
		}
		return i + 3, true
	default:
		return i + 2, true
	}
}

// SessionLogFileName 生成安全、可排序的会话日志文件名。
func SessionLogFileName(host string, paneID int, now time.Time) string {
	return fmt.Sprintf("%s_%s_p%d.log", SanitizeLogName(host), now.Format("20060102-150405"), paneID)
}

// SanitizeLogName 清洗主机名以安全用于文件名。
func SanitizeLogName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "session"
	}
	var b strings.Builder
	n := 0
	for _, r := range name {
		if n >= 40 {
			break
		}
		if r < 0x20 || strings.ContainsRune(`\/:*?"<>|`, r) {
			b.WriteByte('_')
		} else {
			b.WriteRune(r)
		}
		n++
	}
	if b.Len() == 0 {
		return "session"
	}
	return b.String()
}
