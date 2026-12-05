package ai

import (
	"bytes"
	"path"
	"slices"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

func parseBashScript(script string) (*syntax.File, error) {
	p := syntax.NewParser(syntax.Variant(syntax.LangBash))
	return p.Parse(strings.NewReader(script), "")
}

func decodeANSICWord(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			esc := s[i+1]
			switch esc {
			case 'n':
				b.WriteByte('\n')
				i++
			case 'r':
				b.WriteByte('\r')
				i++
			case 't':
				b.WriteByte('\t')
				i++
			case '\\', '\'', '"':
				b.WriteByte(esc)
				i++
			case 'x':
				if i+3 < len(s) {
					if v, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
						b.WriteByte(byte(v))
						i += 3
						continue
					}
				}
				b.WriteByte(esc)
				i++
			default:
				b.WriteByte(esc)
				i++
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func unescapeShellLit(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			b.WriteByte(s[i+1])
			i++
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func wordPartToString(part syntax.WordPart) string {
	switch p := part.(type) {
	case *syntax.Lit:
		return unescapeShellLit(p.Value)
	case *syntax.SglQuoted:
		if p.Dollar {
			return decodeANSICWord(p.Value)
		}
		return p.Value
	case *syntax.DblQuoted:
		var b strings.Builder
		for _, sub := range p.Parts {
			b.WriteString(wordPartToString(sub))
		}
		return b.String()
	default:
		var buf bytes.Buffer
		_ = syntax.NewPrinter().Print(&buf, part)
		return buf.String()
	}
}

func wordToString(w *syntax.Word) string {
	if w == nil {
		return ""
	}
	var b strings.Builder
	for _, part := range w.Parts {
		b.WriteString(wordPartToString(part))
	}
	return b.String()
}

func wordHasSubst(w *syntax.Word) bool {
	if w == nil {
		return false
	}
	found := false
	syntax.Walk(w, func(n syntax.Node) bool {
		if found {
			return false
		}
		switch n.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst, *syntax.ArithmExp:
			found = true
			return false
		}
		return true
	})
	return found
}

func isDigitsOrDash(s string) bool {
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

func isWriteSyntaxRedir(r *syntax.Redirect) bool {
	if r == nil {
		return false
	}
	switch r.Op {
	case syntax.RdrOut, syntax.AppOut, syntax.RdrClob, syntax.RdrAll, syntax.AppAll, syntax.RdrInOut:
		return true
	case syntax.DplOut:
		return !isDigitsOrDash(wordToString(r.Word))
	}
	return false
}

// IsDangerousCommand 通过 mvdan.cc/sh/v3/syntax 完整 Bash AST 识别高危命令，
// 能穿透函数、heredoc、if/for/while/子shell/命令组与引号转义。
func IsDangerousCommand(cmd string) bool {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return false
	}
	if strings.ContainsAny(trimmed, "\r\n") {
		return true
	}
	return isDangerousScriptAST(trimmed, 0)
}

// IsDangerousExecCommand 判断 ssh_exec 传入的命令是否高危。
// 折叠 POSIX 续行（\\\n -> ""）后使用完整 Bash AST 对整段脚本做安全检查。
func IsDangerousExecCommand(cmd string) bool {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return false
	}
	normalized := strings.ReplaceAll(trimmed, "\\\r\n", "")
	normalized = strings.ReplaceAll(normalized, "\\\n", "")
	return isDangerousScriptAST(normalized, 0)
}

func isDangerousScriptAST(script string, depth int) bool {
	if depth > 16 {
		return true
	}
	if strings.Contains(script, ":(){") && strings.Contains(script, ":|:&") {
		return true
	}

	file, _ := parseBashScript(script)
	if file == nil {
		return false
	}

	dangerous := false
	pipeDownstream := map[*syntax.Stmt]bool{}

	syntax.Walk(file, func(node syntax.Node) bool {
		if dangerous || node == nil {
			return false
		}
		switch n := node.(type) {
		case *syntax.BinaryCmd:
			if n.Op == syntax.Pipe || n.Op == syntax.PipeAll {
				if n.Y != nil {
					pipeDownstream[n.Y] = true
				}
			}
		case *syntax.Stmt:
			for _, r := range n.Redirs {
				if isWriteSyntaxRedir(r) && isDangerousTargetPath(wordToString(r.Word)) {
					dangerous = true
					return false
				}
			}
			if call, ok := n.Cmd.(*syntax.CallExpr); ok && pipeDownstream[n] {
				tokens := callExprTokens(call)
				idx := skipCommandWrappers(tokens)
				if idx < len(tokens) {
					prog := normalizeProgName(tokens[idx])
					if isShellProg(prog) || isInterpreterProg(prog) {
						dangerous = true
						return false
					}
				}
			}
		case *syntax.CallExpr:
			tokens := callExprTokens(n)
			idx := skipCommandWrappers(tokens)
			if idx >= len(tokens) {
				return true
			}
			prog := normalizeProgName(tokens[idx])
			args := tokens[idx+1:]
			if isShellProg(prog) {
				if body, ok := extractShellInlineCmd(args); ok && isDangerousScriptAST(body, depth+1) {
					dangerous = true
					return false
				}
			}
			if prog == "eval" && len(args) > 0 && isDangerousScriptAST(strings.Join(args, " "), depth+1) {
				dangerous = true
				return false
			}
			if prog == "xargs" && len(args) > 0 {
				xIdx := skipFlagsWithArgs(args, map[string]bool{"-I": true, "-n": true, "-P": true, "-d": true, "-L": true, "-s": true})
				if xIdx < len(args) && isDangerousInvocation(normalizeProgName(args[xIdx]), args[xIdx+1:]) {
					dangerous = true
					return false
				}
			}
			if isDangerousInvocation(prog, args) {
				dangerous = true
				return false
			}
		}
		return !dangerous
	})
	return dangerous
}

func callExprTokens(call *syntax.CallExpr) []string {
	tokens := make([]string, 0, len(call.Assigns)+len(call.Args))
	for _, a := range call.Assigns {
		var buf bytes.Buffer
		_ = syntax.NewPrinter().Print(&buf, a)
		tokens = append(tokens, buf.String())
	}
	for _, w := range call.Args {
		tokens = append(tokens, wordToString(w))
	}
	return tokens
}

// IsReadOnlyProbeCommand 判断命令是否属于纯只读系统探测命令（无文件重定向、无命令/进程替换、无复合控制流且每段均为只读白名单）。
func IsReadOnlyProbeCommand(cmd string) bool {
	segments, ok := parseSimpleSegmentsAST(cmd)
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
	segments, ok := parseSimpleSegmentsAST(cmd)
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

func parseSimpleSegmentsAST(cmd string) ([][]string, bool) {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n") {
		return nil, false
	}
	file, err := parseBashScript(trimmed)
	if err != nil || file == nil || len(file.Stmts) == 0 {
		return nil, false
	}

	var out [][]string
	var walkStmt func(st *syntax.Stmt) bool
	walkStmt = func(st *syntax.Stmt) bool {
		if st == nil || st.Background || st.Negated || st.Coprocess {
			return false
		}
		for _, r := range st.Redirs {
			if r.Hdoc != nil || wordHasSubst(r.Word) {
				return false
			}
			if isWriteSyntaxRedir(r) {
				if !(r.N != nil && r.N.Value == "2" && wordToString(r.Word) == "/dev/null") {
					return false
				}
			}
		}
		switch c := st.Cmd.(type) {
		case *syntax.CallExpr:
			if len(c.Args) == 0 {
				return false
			}
			tokens := make([]string, 0, len(c.Assigns)+len(c.Args))
			for _, a := range c.Assigns {
				if wordHasSubst(a.Value) {
					return false
				}
				var buf bytes.Buffer
				_ = syntax.NewPrinter().Print(&buf, a)
				tokens = append(tokens, buf.String())
			}
			for _, w := range c.Args {
				if wordHasSubst(w) {
					return false
				}
				tokens = append(tokens, wordToString(w))
			}
			out = append(out, tokens)
			return true
		case *syntax.BinaryCmd:
			if c.Op != syntax.Pipe && c.Op != syntax.AndStmt && c.Op != syntax.OrStmt {
				return false
			}
			return walkStmt(c.X) && walkStmt(c.Y)
		default:
			return false
		}
	}

	for _, st := range file.Stmts {
		if !walkStmt(st) {
			return nil, false
		}
	}
	if len(out) == 0 {
		return nil, false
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
