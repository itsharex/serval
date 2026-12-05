package ai

import (
	"path"
	"slices"
	"strings"
)

// IsDangerousCommand 通过词法切分识别可能造成系统破坏、数据丢失、意外关机或含隐蔽换行的危险命令。
// 相比简单子串匹配，能区分 `grep reboot log` 等安全查询与真正的高危调用。
func IsDangerousCommand(cmd string) bool {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return false
	}

	// 含有换行符的多行指令，粘贴到终端存在首行自动触发执行的风险
	if strings.ContainsAny(trimmed, "\r\n") {
		return true
	}

	// Fork 炸弹
	if strings.Contains(trimmed, ":(){") && strings.Contains(trimmed, ":|:&") {
		return true
	}

	// 递归检查 $(...)、反引号及进程替换 <(...) / >(...) 中的内嵌子命令
	for _, sub := range extractCommandSubstitutions(trimmed) {
		if IsDangerousCommand(sub) {
			return true
		}
	}

	// 按 shell 分隔符切分子命令（含单个后台 &）
	segments := splitShellSegments(trimmed)
	for i, seg := range segments {
		tokens := shellFields(seg)
		if len(tokens) == 0 {
			continue
		}

		// 检查管道到 shell 或常见脚本解释器（如 curl ... | sh, curl ... | python3）
		if i > 0 {
			idx := skipCommandWrappers(tokens)
			if idx < len(tokens) {
				first := normalizeProgName(tokens[idx])
				if isShellProg(first) || isInterpreterProg(first) {
					return true
				}
			}
		}

		// 检查重定向到设备节点或关键系统文件（包含 1>、&>、>| 等所有写法）
		if hasDangerousRedirect(tokens) {
			return true
		}

		// 剥离前置 sudo / doas / env / timeout / nice 等包装命令（含带参数选项）
		idx := skipCommandWrappers(tokens)
		if idx >= len(tokens) {
			continue
		}
		prog := normalizeProgName(tokens[idx])
		args := tokens[idx+1:]

		// 递归检查 sh -c "..." / bash -ec "..." / eval "..."
		if isShellProg(prog) {
			if body, ok := extractShellInlineCmd(args); ok && IsDangerousCommand(body) {
				return true
			}
		}
		if prog == "eval" && len(args) > 0 {
			if IsDangerousCommand(strings.Join(args, " ")) {
				return true
			}
		}
		if prog == "xargs" && len(args) > 0 {
			xIdx := skipFlagsWithArgs(args, map[string]bool{"-I": true, "-n": true, "-P": true, "-d": true, "-L": true, "-s": true})
			if xIdx < len(args) && isDangerousInvocation(normalizeProgName(args[xIdx]), args[xIdx+1:]) {
				return true
			}
		}

		if isDangerousInvocation(prog, args) {
			return true
		}
	}

	return false
}

// IsDangerousExecCommand 判断 ssh_exec 传入的命令是否高危。
// 与 IsDangerousCommand 不同，ssh_exec 是非交互执行，不会因粘贴换行自动回车，
// 因此按 POSIX 语义折叠续行（\\\n -> ""）后逐行做高危词法检查，避免安全的多行只读脚本被误拦。
func IsDangerousExecCommand(cmd string) bool {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return false
	}
	if strings.Contains(trimmed, ":(){") && strings.Contains(trimmed, ":|:&") {
		return true
	}
	normalized := strings.ReplaceAll(trimmed, "\\\r\n", "")
	normalized = strings.ReplaceAll(normalized, "\\\n", "")
	for _, line := range strings.FieldsFunc(normalized, func(r rune) bool { return r == '\r' || r == '\n' }) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if IsDangerousCommand(line) {
			return true
		}
	}
	return false
}

// IsReadOnlyProbeCommand 判断命令是否属于纯只读系统探测命令（无文件重定向、无命令/进程替换且每段均为只读白名单）。
// 用于在生产环境主机的「自动执行」模式下放行常规只读诊断，同时对写操作/服务变更强制弹窗确认。
func IsReadOnlyProbeCommand(cmd string) bool {
	segments, ok := parseSimpleSegments(cmd)
	if !ok {
		return false
	}
	for _, tokens := range segments {
		idx := skipCommandWrappers(tokens)
		if idx >= len(tokens) {
			return false
		}
		prog := normalizeProgName(tokens[idx])
		args := tokens[idx+1:]
		if !isReadOnlyInvocation(prog, args) {
			return false
		}
	}
	return true
}

// BaseCommandProgram 当命令为单行、无命令/进程替换、无文件重定向且仅包含单一简单命令时返回规范化程序名；
// 否则返回空字符串，用于会话级「允许同类命令」白名单判断，避免复合命令扩大授权范围。
func BaseCommandProgram(cmd string) string {
	segments, ok := parseSimpleSegments(cmd)
	if !ok || len(segments) != 1 {
		return ""
	}
	tokens := segments[0]
	idx := skipCommandWrappers(tokens)
	if idx >= len(tokens) {
		return ""
	}
	return normalizeProgName(tokens[idx])
}

func parseSimpleSegments(cmd string) ([][]string, bool) {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n") {
		return nil, false
	}
	if len(extractCommandSubstitutions(trimmed)) > 0 || hasProcessSubstitution(trimmed) {
		return nil, false
	}
	rawSegments := splitShellSegments(trimmed)
	if len(rawSegments) == 0 {
		return nil, false
	}
	out := make([][]string, 0, len(rawSegments))
	for _, seg := range rawSegments {
		tokens := shellFields(seg)
		if len(tokens) == 0 {
			return nil, false
		}
		if hasFileRedirect(tokens) {
			return nil, false
		}
		out = append(out, tokens)
	}
	return out, true
}

func cleanUnixPath(p string) string {
	low := strings.ToLower(strings.TrimSpace(p))
	if low == "" {
		return ""
	}
	low = strings.ReplaceAll(low, "\\", "/")
	return path.Clean(low)
}

// IsSensitiveWritePath 判断写入目标路径是否属于高风险系统配置或认证文件。
func IsSensitiveWritePath(p string) bool {
	low := cleanUnixPath(p)
	if low == "" {
		return false
	}
	prefixes := []string{
		"/etc/", "/boot/", "/usr/", "/bin/", "/sbin/", "/lib/", "/lib64/",
		"/var/spool/cron", "/etc/systemd/system/",
	}
	for _, pref := range prefixes {
		if low == strings.TrimSuffix(pref, "/") || strings.HasPrefix(low, pref) {
			return true
		}
	}
	suffixes := []string{
		"/.ssh/authorized_keys", "/.ssh/config", "/.bashrc", "/.zshrc", "/.profile", "/.bash_profile",
	}
	for _, suf := range suffixes {
		if strings.HasSuffix(low, suf) {
			return true
		}
	}
	return strings.Contains(low, "/systemd/system/")
}

func isShellProg(prog string) bool {
	return prog == "sh" || prog == "bash" || prog == "zsh" || prog == "dash" || prog == "ash" || prog == "ksh"
}

func isInterpreterProg(prog string) bool {
	return prog == "python" || prog == "python2" || prog == "python3" || prog == "perl" || prog == "ruby" || prog == "node"
}

func extractShellInlineCmd(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			continue
		}
		hasC := false
		if strings.HasPrefix(a, "--") {
			hasC = a == "--command"
		} else {
			hasC = strings.ContainsRune(a[1:], 'c')
		}
		if hasC {
			for j := i + 1; j < len(args); j++ {
				if args[j] == "--" {
					continue
				}
				return args[j], true
			}
		}
	}
	return "", false
}

func isReadOnlyInvocation(prog string, args []string) bool {
	switch prog {
	case "ls", "ll", "la", "dir", "pwd", "whoami", "id", "uname", "uptime", "hostname",
		"date", "df", "du", "free", "ps", "pgrep", "lscpu", "lsmem",
		"lsblk", "lsmod", "lspci", "lsusb", "lsof", "cat", "head", "tail",
		"grep", "egrep", "fgrep", "rg", "uniq", "wc", "cut", "tr", "diff",
		"stat", "file", "readlink", "realpath", "which", "whereis", "type", "ss", "netstat",
		"dig", "nslookup", "host", "env", "printenv", "echo", "printf", "last", "who", "w",
		"vmstat", "iostat", "mpstat", "sar":
		return true
	case "sort":
		for _, a := range args {
			if a == "-o" || strings.HasPrefix(a, "-o") || a == "--output" || strings.HasPrefix(a, "--output=") {
				return false
			}
		}
		return true
	case "sysctl":
		for _, a := range args {
			if strings.Contains(a, "=") || a == "-w" || a == "--write" {
				return false
			}
		}
		return true
	case "ifconfig":
		// 仅允许无参或单个网卡名查询，拒绝 up/down/inet/add/del/mtu 等配置修改。
		if len(args) > 1 {
			return false
		}
		if len(args) == 1 {
			low := strings.ToLower(args[0])
			if low == "up" || low == "down" || low == "add" || low == "del" {
				return false
			}
		}
		return true
	case "route":
		for _, a := range args {
			low := strings.ToLower(a)
			if low == "add" || low == "del" || low == "delete" || low == "change" || low == "flush" || low == "gw" || low == "netmask" {
				return false
			}
		}
		return true
	case "dmesg":
		for _, a := range args {
			low := strings.ToLower(a)
			if low == "-c" || low == "--clear" || low == "--read-clear" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], "cC")) {
				return false
			}
		}
		return true
	case "journalctl":
		for _, a := range args {
			low := strings.ToLower(a)
			if strings.HasPrefix(low, "--vacuum") || low == "--rotate" || low == "--flush" || low == "--relinquish-var" {
				return false
			}
		}
		return true
	case "top":
		hasBatch, hasCount := false, false
		for _, a := range args {
			if a == "-b" {
				hasBatch = true
			} else if a == "-n" || strings.HasPrefix(a, "-n") {
				hasCount = true
			}
		}
		return hasBatch && hasCount
	case "sed":
		for _, a := range args {
			low := strings.ToLower(a)
			if a == "-i" || a == "--in-place" || strings.HasPrefix(a, "--in-place=") ||
				(strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], "if")) ||
				a == "-f" || a == "--file" || strings.HasPrefix(a, "--file=") {
				return false
			}
			// 拒绝 GNU sed 的 e（执行命令）与 w/W（写文件）指令，兼容任意分隔符 s|a|b|e 等。
			if hasDangerousSedScript(low) {
				return false
			}
		}
		return true
	case "find":
		for _, a := range args {
			low := strings.ToLower(a)
			switch low {
			case "-delete", "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprint0", "-fprintf", "-fls":
				return false
			}
		}
		return true
	case "ip":
		for _, a := range args {
			low := strings.ToLower(a)
			switch low {
			case "add", "del", "delete", "set", "change", "replace", "flush", "exec":
				return false
			}
		}
		return true
	case "ping", "ping6":
		return slices.Contains(args, "-c")
	case "systemctl":
		sub := firstSubcommand(args, map[string]bool{"-H": true, "--host": true, "-M": true, "--machine": true, "-p": true, "-n": true})
		return sub == "status" || sub == "list-units" || sub == "list-unit-files" ||
			sub == "is-active" || sub == "is-enabled" || sub == "show" || sub == "cat"
	case "service":
		return len(args) >= 2 && strings.ToLower(args[1]) == "status"
	case "docker", "podman":
		sub := firstSubcommand(args, map[string]bool{"-H": true, "--host": true, "--context": true, "-c": true})
		return sub == "ps" || sub == "images" || sub == "logs" || sub == "inspect" ||
			sub == "stats" || sub == "info" || sub == "version" || sub == "top"
	case "kubectl":
		sub := firstSubcommand(args, map[string]bool{"-n": true, "--namespace": true, "--context": true, "--kubeconfig": true})
		return sub == "get" || sub == "describe" || sub == "logs" || sub == "top" || sub == "version"
	case "nginx", "apachectl", "httpd":
		if slices.Contains(args, "-s") || slices.Contains(args, "-k") {
			return false
		}
		return slices.Contains(args, "-t") || slices.Contains(args, "-T") || slices.Contains(args, "-v") || slices.Contains(args, "-V")
	case "crontab":
		hasList := false
		for _, a := range args {
			if a == "-r" || a == "-e" || a == "-i" || !strings.HasPrefix(a, "-") {
				return false
			}
			if a == "-l" {
				hasList = true
			}
		}
		return hasList
	}
	return false
}

func firstSubcommand(args []string, valueFlags map[string]bool) string {
	idx := skipFlagsWithArgs(args, valueFlags)
	if idx >= len(args) {
		return ""
	}
	return strings.ToLower(args[idx])
}

func skipFlagsWithArgs(args []string, valueFlags map[string]bool) int {
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--" {
			return i + 1
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		if valueFlags[a] && i+1 < len(args) {
			i += 2
			continue
		}
		i++
	}
	return i
}

func hasDangerousSedScript(low string) bool {
	if low == "e" || strings.HasSuffix(low, ";e") || strings.Contains(low, ";e ") {
		return true
	}
	// s<delim>pat<delim>repl<delim>flags：检查末尾 flags 是否含 e 或 w
	if strings.HasPrefix(low, "s") && len(low) >= 4 {
		delim := low[1]
		if last := strings.LastIndexByte(low, delim); last > 1 {
			flags := low[last+1:]
			if strings.ContainsAny(flags, "ew") {
				return true
			}
		}
	}
	// sed w<file> 写文件指令（如 1wfoo / w foo）
	trimmed := strings.TrimLeft(low, "0123456789,$ ")
	if strings.HasPrefix(trimmed, "w") && len(trimmed) > 1 && !strings.HasPrefix(low, "-") {
		return true
	}
	return false
}

func normalizeProgName(tok string) string {
	tok = strings.TrimLeft(tok, "({")
	tok = strings.TrimRight(tok, ")}")
	if idx := strings.LastIndexAny(tok, "/\\"); idx >= 0 {
		tok = tok[idx+1:]
	}
	return strings.ToLower(tok)
}

type wrapperSpec struct {
	valueFlags  map[string]bool
	hasPosArg   bool // 例如 timeout 的时长参数
	stopOnEqVar bool // 例如 env FOO=1
}

var commandWrappers = map[string]wrapperSpec{
	"sudo": {valueFlags: map[string]bool{
		"-u": true, "-g": true, "-C": true, "-p": true, "-r": true,
		"-t": true, "-h": true, "-T": true, "-D": true, "-R": true,
		"--user": true, "--group": true, "--chdir": true, "--chroot": true,
	}},
	"doas":    {valueFlags: map[string]bool{"-u": true, "-C": true}},
	"env":     {valueFlags: map[string]bool{"-u": true, "-C": true, "-S": true, "--unset": true, "--chdir": true, "--split-string": true}, stopOnEqVar: true},
	"timeout": {valueFlags: map[string]bool{"-k": true, "-s": true, "--kill-after": true, "--signal": true}, hasPosArg: true},
	"nice":    {valueFlags: map[string]bool{"-n": true, "--adjustment": true}},
	"exec":    {valueFlags: map[string]bool{"-a": true}},
	"nohup":   {},
	"command": {},
	"builtin": {},
	"time":    {},
}

func skipCommandWrappers(tokens []string) int {
	idx := 0
	for idx < len(tokens) {
		low := normalizeProgName(tokens[idx])
		if spec, ok := commandWrappers[low]; ok {
			idx++
			for idx < len(tokens) {
				opt := tokens[idx]
				if opt == "--" {
					idx++
					break
				}
				if spec.stopOnEqVar && strings.Contains(opt, "=") && !strings.HasPrefix(opt, "-") {
					idx++
					continue
				}
				if !strings.HasPrefix(opt, "-") {
					break
				}
				if spec.valueFlags[opt] && idx+1 < len(tokens) {
					idx += 2
					continue
				}
				idx++
			}
			if spec.hasPosArg && idx < len(tokens) {
				idx++
			}
			continue
		}
		if strings.Contains(tokens[idx], "=") {
			idx++
			continue
		}
		break
	}
	return idx
}

func hasProcessSubstitution(s string) bool {
	var quote byte
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quote == '\'' {
			if ch == '\'' {
				quote = 0
			}
			continue
		}
		if ch == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if ch == '"' {
			if quote == '"' {
				quote = 0
			} else {
				quote = '"'
			}
			continue
		}
		if ch == '\'' && quote == 0 {
			quote = '\''
			continue
		}
		if (ch == '<' || ch == '>') && i+1 < len(s) && s[i+1] == '(' {
			return true
		}
	}
	return false
}

func extractCommandSubstitutions(s string) []string {
	var out []string
	var quote byte
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quote == '\'' {
			if ch == '\'' {
				quote = 0
			}
			continue
		}
		if ch == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if ch == '"' {
			if quote == '"' {
				quote = 0
			} else {
				quote = '"'
			}
			continue
		}
		if ch == '\'' && quote == 0 {
			quote = '\''
			continue
		}
		if (ch == '$' || ch == '<' || ch == '>') && i+1 < len(s) && s[i+1] == '(' {
			depth := 1
			j := i + 2
			var subQuote byte
			for j < len(s) && depth > 0 {
				c := s[j]
				if subQuote == '\'' {
					if c == '\'' {
						subQuote = 0
					}
					j++
					continue
				}
				if c == '\\' && j+1 < len(s) {
					j += 2
					continue
				}
				if c == '"' {
					if subQuote == '"' {
						subQuote = 0
					} else {
						subQuote = '"'
					}
					j++
					continue
				}
				if c == '\'' && subQuote == 0 {
					subQuote = '\''
					j++
					continue
				}
				if subQuote == 0 {
					if c == '(' {
						depth++
					} else if c == ')' {
						depth--
					}
				}
				j++
			}
			if depth == 0 {
				out = append(out, s[i+2:j-1])
				i = j - 1
			}
			continue
		}
		if ch == '`' {
			j := i + 1
			for j < len(s) && s[j] != '`' {
				if s[j] == '\\' && j+1 < len(s) {
					j += 2
					continue
				}
				j++
			}
			if j < len(s) {
				out = append(out, s[i+1:j])
				i = j
			}
		}
	}
	return out
}

func splitShellSegments(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			cur.WriteByte(ch)
			if ch == '\\' && quote == '"' && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				continue
			}
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '\\' && i+1 < len(s) {
			cur.WriteByte(ch)
			i++
			cur.WriteByte(s[i])
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			cur.WriteByte(ch)
			continue
		}
		if ch == ';' {
			out = append(out, cur.String())
			cur.Reset()
			continue
		}
		if ch == '|' {
			if i > 0 && s[i-1] == '>' {
				cur.WriteByte(ch)
				continue
			}
			out = append(out, cur.String())
			cur.Reset()
			if i+1 < len(s) && s[i+1] == '|' {
				i++
			}
			continue
		}
		if ch == '&' {
			// 保留 >&2 / <&0 / &>file / &>>file 等文件描述符重定向，仅在独立 & 或 && 处切分命令
			prev := byte(0)
			if i > 0 {
				prev = s[i-1]
			}
			next := byte(0)
			if i+1 < len(s) {
				next = s[i+1]
			}
			if prev == '>' || prev == '<' || (next == '>' && prev != '&') {
				cur.WriteByte(ch)
				continue
			}
			out = append(out, cur.String())
			cur.Reset()
			if next == '&' {
				i++
			}
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func shellFields(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quote == '\'' {
			if ch == '\'' {
				quote = 0
				continue
			}
			cur.WriteByte(ch)
			continue
		}
		if quote == '"' {
			if ch == '\\' && i+1 < len(s) {
				next := s[i+1]
				if next == '"' || next == '\\' || next == '$' || next == '`' {
					i++
					cur.WriteByte(next)
					continue
				}
			}
			if ch == '"' {
				quote = 0
				continue
			}
			cur.WriteByte(ch)
			continue
		}
		if ch == '\\' && i+1 < len(s) {
			i++
			cur.WriteByte(s[i])
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			continue
		}
		if ch == ' ' || ch == '\t' {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func isDangerousTargetPath(target string) bool {
	cleaned := cleanUnixPath(target)
	if cleaned == "" {
		return false
	}
	dangerousTargets := []string{
		"/dev/sd", "/dev/nvme", "/dev/vd", "/dev/hd", "/dev/disk",
		"/etc/passwd", "/etc/shadow", "/etc/sudoers", "/etc/cron",
	}
	for _, dt := range dangerousTargets {
		if strings.HasPrefix(cleaned, dt) {
			return true
		}
	}
	return IsSensitiveWritePath(cleaned)
}

// parseRedirectTarget 识别输出重定向（含 1>、&>、>|、>> 等）；fd-to-fd 重定向（如 2>&1）返回 isFDOnly=true。
func parseRedirectTarget(tokens []string, idx int) (target string, isFDOnly bool, ok bool) {
	tok := tokens[idx]
	// 剥离前置可选文件描述符（如 1>、2>>、&>）
	rest := tok
	if len(rest) >= 2 && rest[0] >= '0' && rest[0] <= '9' && rest[1] == '>' {
		rest = rest[1:]
	} else if strings.HasPrefix(rest, "&>") {
		rest = rest[1:]
	}
	switch {
	case strings.HasPrefix(rest, ">>&"):
		target = strings.TrimPrefix(rest, ">>&")
		isFDOnly = isFDRef(target)
		ok = true
	case strings.HasPrefix(rest, ">&"):
		target = strings.TrimPrefix(rest, ">&")
		isFDOnly = isFDRef(target)
		ok = true
	case strings.HasPrefix(rest, ">>|"):
		target = strings.TrimPrefix(rest, ">>|")
		ok = true
	case strings.HasPrefix(rest, ">>"):
		target = strings.TrimPrefix(rest, ">>")
		ok = true
	case strings.HasPrefix(rest, ">|"):
		target = strings.TrimPrefix(rest, ">|")
		ok = true
	case strings.HasPrefix(rest, "<>"):
		target = strings.TrimPrefix(rest, "<>")
		ok = true
	case strings.HasPrefix(rest, ">"):
		target = strings.TrimPrefix(rest, ">")
		ok = true
	}
	if !ok {
		return "", false, false
	}
	if target == "" && idx+1 < len(tokens) {
		target = tokens[idx+1]
		if isFDOnly {
			isFDOnly = isFDRef(target)
		}
	}
	return target, isFDOnly, true
}

func isFDRef(s string) bool {
	if s == "-" {
		return true
	}
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func hasFileRedirect(tokens []string) bool {
	for i := range tokens {
		_, isFDOnly, ok := parseRedirectTarget(tokens, i)
		if ok && !isFDOnly {
			return true
		}
	}
	return false
}

func hasDangerousRedirect(tokens []string) bool {
	for i := range tokens {
		target, isFDOnly, ok := parseRedirectTarget(tokens, i)
		if ok && !isFDOnly && target != "" && isDangerousTargetPath(target) {
			return true
		}
	}
	return false
}

func isDangerousInvocation(prog string, args []string) bool {
	switch {
	case prog == "rm":
		criticalPrefixes := []string{
			"/etc/", "/boot/", "/usr/", "/bin/", "/sbin/", "/lib/", "/lib64/", "/var/lib/", "/root/.ssh/",
		}
		for _, a := range args {
			low := strings.ToLower(a)
			if low == "--recursive" || (strings.HasPrefix(low, "-") && !strings.HasPrefix(low, "--") && strings.ContainsRune(low, 'r')) {
				return true
			}
			if !strings.HasPrefix(low, "-") {
				cleaned := cleanUnixPath(low)
				for _, pref := range criticalPrefixes {
					if cleaned == strings.TrimSuffix(pref, "/") || strings.HasPrefix(cleaned, pref) {
						return true
					}
				}
			}
		}
	case prog == "tee":
		for _, a := range args {
			if !strings.HasPrefix(a, "-") && isDangerousTargetPath(a) {
				return true
			}
		}
	case strings.HasPrefix(prog, "mkfs"):
		return true
	case prog == "dd":
		for _, a := range args {
			low := strings.ToLower(a)
			if strings.HasPrefix(low, "of=") {
				dest := strings.TrimPrefix(low, "of=")
				if dest == "/dev/null" {
					continue
				}
				if strings.HasPrefix(dest, "/dev/") || isDangerousTargetPath(dest) {
					return true
				}
			}
		}
	case prog == "shutdown" || prog == "reboot" || prog == "poweroff" || prog == "halt":
		return true
	case prog == "init" && len(args) > 0 && (args[0] == "0" || args[0] == "6"):
		return true
	case prog == "systemctl":
		idx := skipFlagsWithArgs(args, map[string]bool{"-H": true, "--host": true, "-M": true, "--machine": true})
		if idx < len(args) {
			sub := strings.ToLower(args[idx])
			if sub == "poweroff" || sub == "reboot" || sub == "halt" {
				return true
			}
			if sub == "stop" || sub == "disable" {
				rest := args[idx+1:]
				svcIdx := skipFlagsWithArgs(rest, nil)
				if svcIdx < len(rest) {
					svc := strings.ToLower(rest[svcIdx])
					if svc == "ssh" || svc == "sshd" || svc == "ssh.service" || svc == "sshd.service" ||
						svc == "networking" || svc == "networkmanager" || svc == "systemd-networkd" {
						return true
					}
				}
			}
		}
	case prog == "kill":
		for _, a := range args {
			if a == "-1" {
				return true
			}
		}
	case prog == "killall" || prog == "pkill":
		for _, a := range args {
			if strings.Contains(strings.ToLower(a), "sshd") {
				return true
			}
		}
	case prog == "iptables" || prog == "ip6tables":
		for _, a := range args {
			if a == "-F" || a == "--flush" || a == "-X" {
				return true
			}
		}
	case prog == "ufw":
		return len(args) > 0 && strings.ToLower(args[0]) == "disable"
	case prog == "nft":
		return len(args) >= 2 && strings.ToLower(args[0]) == "flush"
	case prog == "find":
		for i, a := range args {
			low := strings.ToLower(a)
			if low == "-delete" {
				return true
			}
			if (low == "-exec" || low == "-execdir" || low == "-ok" || low == "-okdir") && i+1 < len(args) {
				if isDangerousInvocation(normalizeProgName(args[i+1]), args[i+2:]) {
					return true
				}
			}
		}
	case prog == "chmod" || prog == "chown":
		hasRec, hasWide, hasRoot := false, false, false
		for _, a := range args {
			low := strings.ToLower(a)
			if low == "--recursive" || (strings.HasPrefix(low, "-") && !strings.HasPrefix(low, "--") && strings.ContainsRune(low, 'r')) {
				hasRec = true
			}
			if prog == "chmod" && (low == "777" || low == "0777" || low == "000" || low == "0000" || low == "a+rwx") {
				hasWide = true
			}
			if cleanUnixPath(low) == "/" {
				hasRoot = true
			}
		}
		if hasRec && (hasWide || hasRoot) {
			return true
		}
	case prog == "del" || prog == "erase":
		hasSub := false
		for _, a := range args {
			if strings.EqualFold(a, "/s") {
				hasSub = true
			}
		}
		return hasSub
	case prog == "rmdir" || prog == "rd":
		for _, a := range args {
			if strings.EqualFold(a, "/s") {
				return true
			}
		}
	case prog == "format" || prog == "diskpart":
		return true
	}
	return false
}
