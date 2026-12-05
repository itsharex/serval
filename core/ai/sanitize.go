package ai

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	reANSICSI = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	reANSIOSC = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	reANSIEsc = regexp.MustCompile(`\x1b[@-Z\\-_]`)
)

func isBidiOrZeroWidthRune(r rune) bool {
	switch r {
	case '\u200B', '\u200C', '\u200D', '\u200E', '\u200F',
		'\u202A', '\u202B', '\u202C', '\u202D', '\u202E',
		'\u2066', '\u2067', '\u2068', '\u2069',
		'\uFEFF':
		return true
	}
	return false
}

// StripANSIAndBidi 剥离 ANSI 转义序列（CSI/OSC）、危险 C0 控制字符与 Unicode BiDi/零宽欺骗字符。
// 返回清洗后的文本以及是否发生过剥离。
func StripANSIAndBidi(s string) (string, bool) {
	if s == "" {
		return "", false
	}
	clean := reANSIOSC.ReplaceAllString(s, "")
	clean = reANSICSI.ReplaceAllString(clean, "")
	clean = reANSIEsc.ReplaceAllString(clean, "")
	stripped := clean != s

	var b strings.Builder
	b.Grow(len(clean))
	for _, r := range clean {
		if r == utf8.RuneError {
			stripped = true
			continue
		}
		if isBidiOrZeroWidthRune(r) {
			stripped = true
			continue
		}
		if r < 0x20 && r != '\n' && r != '\t' && r != '\r' {
			stripped = true
			continue
		}
		if r == 0x7f || (r >= 0x80 && r <= 0x9F) {
			stripped = true
			continue
		}
		b.WriteRune(r)
	}
	if !stripped {
		return s, false
	}
	return b.String(), true
}

// EscapeSuspiciousForDisplay 用于审批卡片渲染命令前检测并可视化隐藏控制符或 BiDi 欺骗字符。
func EscapeSuspiciousForDisplay(s string) (string, bool) {
	if s == "" {
		return "", false
	}
	var b strings.Builder
	b.Grow(len(s))
	suspicious := false
	for _, r := range s {
		switch {
		case isBidiOrZeroWidthRune(r):
			suspicious = true
			b.WriteString("[BiDi:")
			b.WriteString(formatRuneHex(r))
			b.WriteByte(']')
		case r == '\x1b':
			suspicious = true
			b.WriteString(`\x1b`)
		case (r < 0x20 && r != '\n' && r != '\t' && r != '\r') || r == 0x7f || (r >= 0x80 && r <= 0x9F):
			suspicious = true
			b.WriteString(`\x`)
			b.WriteString(formatByteHex(byte(r)))
		case unicode.Is(unicode.Cf, r):
			suspicious = true
			b.WriteString("[Cf:")
			b.WriteString(formatRuneHex(r))
			b.WriteByte(']')
		default:
			b.WriteRune(r)
		}
	}
	if !suspicious {
		return s, false
	}
	return b.String(), true
}

func formatByteHex(v byte) string {
	const hex = "0123456789ABCDEF"
	return string([]byte{hex[v>>4], hex[v&0x0F]})
}

func formatRuneHex(r rune) string {
	const hex = "0123456789ABCDEF"
	var buf [8]byte
	i := len(buf)
	u := uint32(r)
	for u > 0 || i > len(buf)-4 {
		i--
		buf[i] = hex[u&0x0F]
		u >>= 4
	}
	return "U+" + string(buf[i:])
}

// WrapUntrustedOutput 使用明确的数据边界包裹来自远端终端/文件/命令的不可信输出，
// 防止内容中的文本被模型误判为系统或用户指令（间接提示词注入防护）。
func WrapUntrustedOutput(source, content string) string {
	cleanSrc := strings.ReplaceAll(strings.TrimSpace(source), `"`, "'")
	if cleanSrc == "" {
		cleanSrc = "tool"
	}
	safe := strings.ReplaceAll(content, "</untrusted_tool_output>", "<\\/untrusted_tool_output>")
	safe = strings.ReplaceAll(safe, "<untrusted_tool_output", "<\\untrusted_tool_output")
	return "<untrusted_tool_output source=\"" + cleanSrc + "\">\n" + safe + "\n</untrusted_tool_output>"
}
