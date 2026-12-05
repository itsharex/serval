package ai

import (
	"errors"
	"strconv"
	"strings"
)

// ShellNode 表示 POSIX Shell 抽象语法树中的一条命令节点。
type ShellNode interface {
	nodeTag()
}

// ShellWord 表示 Shell 中的一个词法单元，同时保留解码后的文本与内部命令/进程替换。
type ShellWord struct {
	Value         string
	Raw           string
	Substitutions []string
}

// ShellRedirect 表示一次输入/输出重定向。
type ShellRedirect struct {
	FD     string
	Op     string
	Target ShellWord
	DupFD  bool
}

// ShellListItem 表示命令列表中的一个管道及其后续连接符（;、&&、||、&、\n）。
type ShellListItem struct {
	Pipeline *ShellPipeline
	Op       string
}

// ShellList 表示由列表分隔符连接的多条管道。
type ShellList struct {
	Items []ShellListItem
}

// ShellPipeline 表示由 | 或 |& 连接的一组命令。
type ShellPipeline struct {
	Commands   []ShellNode
	PipeStderr bool
}

// SimpleCommand 表示一条简单命令（含前置环境变量赋值、参数词与重定向）。
type SimpleCommand struct {
	Assignments []ShellWord
	Words       []ShellWord
	Redirects   []ShellRedirect
}

func (SimpleCommand) nodeTag() {}

// SubshellNode 表示 (...) 子 shell 块。
type SubshellNode struct {
	Body      *ShellList
	Redirects []ShellRedirect
}

func (SubshellNode) nodeTag() {}

// BraceGroupNode 表示 { ...; } 命令组。
type BraceGroupNode struct {
	Body      *ShellList
	Redirects []ShellRedirect
}

func (BraceGroupNode) nodeTag() {}

// CompoundNode 表示 if / for / while / until / case 复合结构。
type CompoundNode struct {
	Kind        string
	HeaderWords []ShellWord
	Bodies      []*ShellList
	Redirects   []ShellRedirect
}

func (CompoundNode) nodeTag() {}

type shellTokKind uint8

const (
	tokWord    shellTokKind = iota
	tokSemi                 // ;
	tokDblSemi              // ;;
	tokAnd                  // &
	tokAndIf                // &&
	tokOrIf                 // ||
	tokPipe                 // |
	tokPipeErr              // |&
	tokNewline              // \n
	tokLParen               // (
	tokRParen               // )
	tokRedir                // >, >>, >|, &>, &>>, <, <<, <<<, <>
)

type shellToken struct {
	kind  shellTokKind
	word  ShellWord
	fd    string
	op    string
	dupFD bool
}

var errUnclosedShellConstruct = errors.New("unclosed shell construct")

// ParseShellAST 将 POSIX Shell 命令文本解析为抽象语法树。
// 遇到未闭合括号或引号时仍会尽力返回已解析节点并返回错误，以便安全检查 fail-closed。
func ParseShellAST(cmd string) (*ShellList, error) {
	tokens, lexErr := lexShell(cmd)
	p := &shellParser{tokens: tokens}
	list := p.parseList()
	if lexErr != nil {
		return list, lexErr
	}
	if p.err != nil {
		return list, p.err
	}
	return list, nil
}

// WalkShellAST 遍历 AST 中的全部命令节点。inPipelineAfterFirst 为 true 表示该节点位于管道下游（| 之后）。
func WalkShellAST(list *ShellList, fn func(node ShellNode, inPipelineAfterFirst bool) bool) bool {
	if list == nil {
		return true
	}
	for _, item := range list.Items {
		if item.Pipeline == nil {
			continue
		}
		for i, cmd := range item.Pipeline.Commands {
			if !fn(cmd, i > 0) {
				return false
			}
			switch n := cmd.(type) {
			case SubshellNode:
				if !WalkShellAST(n.Body, fn) {
					return false
				}
			case BraceGroupNode:
				if !WalkShellAST(n.Body, fn) {
					return false
				}
			case CompoundNode:
				for _, b := range n.Bodies {
					if !WalkShellAST(b, fn) {
						return false
					}
				}
			}
		}
	}
	return true
}

func lexShell(s string) ([]shellToken, error) {
	var tokens []shellToken
	var firstErr error
	n := len(s)
	i := 0

	skipWS := func() {
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
	}

	for i < n {
		skipWS()
		if i >= n {
			break
		}
		ch := s[i]
		switch ch {
		case '#':
			for i < n && s[i] != '\n' {
				i++
			}
			continue
		case '\r':
			i++
			continue
		case '\n':
			tokens = append(tokens, shellToken{kind: tokNewline, op: "\n"})
			i++
			continue
		case ';':
			if i+1 < n && s[i+1] == ';' {
				tokens = append(tokens, shellToken{kind: tokDblSemi, op: ";;"})
				i += 2
			} else {
				tokens = append(tokens, shellToken{kind: tokSemi, op: ";"})
				i++
			}
			continue
		case '(':
			tokens = append(tokens, shellToken{kind: tokLParen, op: "("})
			i++
			continue
		case ')':
			tokens = append(tokens, shellToken{kind: tokRParen, op: ")"})
			i++
			continue
		case '|':
			if i+1 < n && s[i+1] == '|' {
				tokens = append(tokens, shellToken{kind: tokOrIf, op: "||"})
				i += 2
			} else if i+1 < n && s[i+1] == '&' {
				tokens = append(tokens, shellToken{kind: tokPipeErr, op: "|&"})
				i += 2
			} else {
				tokens = append(tokens, shellToken{kind: tokPipe, op: "|"})
				i++
			}
			continue
		case '&':
			if i+1 < n && s[i+1] == '&' {
				tokens = append(tokens, shellToken{kind: tokAndIf, op: "&&"})
				i += 2
				continue
			}
			if i+1 < n && s[i+1] == '>' {
				op := "&>"
				i += 2
				if i < n && s[i] == '>' {
					op = "&>>"
					i++
				}
				tokens = append(tokens, shellToken{kind: tokRedir, op: op})
				continue
			}
			tokens = append(tokens, shellToken{kind: tokAnd, op: "&"})
			i++
			continue
		}

		// 检查数字 FD 前缀的重定向，如 1>, 2>&1, 2>>, 3<>
		if ch >= '0' && ch <= '9' {
			j := i
			for j < n && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			if j < n && (s[j] == '>' || s[j] == '<') && !(j+1 < n && s[j+1] == '(') {
				fd := s[i:j]
				op, dup := readRedirOp(s, &j)
				if op != "" {
					tokens = append(tokens, shellToken{kind: tokRedir, fd: fd, op: op, dupFD: dup})
					i = j
					continue
				}
			}
		}

		// 检查不带 FD 前缀的重定向，注意区分 <(cmd) 与 >(cmd) 进程替换
		if (ch == '>' || ch == '<') && !(i+1 < n && s[i+1] == '(') {
			j := i
			op, dup := readRedirOp(s, &j)
			if op != "" {
				tokens = append(tokens, shellToken{kind: tokRedir, op: op, dupFD: dup})
				i = j
				continue
			}
		}

		word, nextIdx, wErr := readShellWord(s, i)
		if wErr != nil && firstErr == nil {
			firstErr = wErr
		}
		i = nextIdx
		tokens = append(tokens, shellToken{kind: tokWord, word: word})
	}
	return tokens, firstErr
}

func readRedirOp(s string, idx *int) (op string, dupFD bool) {
	i := *idx
	n := len(s)
	if i >= n {
		return "", false
	}
	switch s[i] {
	case '>':
		if i+1 < n && s[i+1] == '>' {
			*idx = i + 2
			return ">>", false
		}
		if i+1 < n && s[i+1] == '|' {
			*idx = i + 2
			return ">|", false
		}
		if i+1 < n && s[i+1] == '&' {
			*idx = i + 2
			return ">&", true
		}
		*idx = i + 1
		return ">", false
	case '<':
		if i+2 < n && s[i+1] == '<' && s[i+2] == '<' {
			*idx = i + 3
			return "<<<", false
		}
		if i+1 < n && s[i+1] == '<' {
			*idx = i + 2
			return "<<", false
		}
		if i+1 < n && s[i+1] == '>' {
			*idx = i + 2
			return "<>", false
		}
		if i+1 < n && s[i+1] == '&' {
			*idx = i + 2
			return "<&", true
		}
		*idx = i + 1
		return "<", false
	}
	return "", false
}

func isWordStop(s string, i int) bool {
	ch := s[i]
	switch ch {
	case ' ', '\t', '\r', '\n', ';', '|', '&', '(', ')':
		return true
	case '>', '<':
		if i+1 < len(s) && s[i+1] == '(' {
			return false
		}
		return true
	}
	return false
}

func readShellWord(s string, start int) (ShellWord, int, error) {
	n := len(s)
	i := start
	var val strings.Builder
	var subs []string
	var firstErr error

	recordErr := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	for i < n {
		ch := s[i]
		if isWordStop(s, i) {
			break
		}
		switch {
		case ch == '\'':
			i++
			for i < n && s[i] != '\'' {
				val.WriteByte(s[i])
				i++
			}
			if i < n && s[i] == '\'' {
				i++
			} else {
				recordErr(errUnclosedShellConstruct)
			}
		case ch == '$' && i+1 < n && s[i+1] == '\'':
			i += 2
			decoded, nextIdx, closed := decodeANSICString(s, i)
			val.WriteString(decoded)
			i = nextIdx
			if !closed {
				recordErr(errUnclosedShellConstruct)
			}
		case ch == '"':
			i++
			for i < n && s[i] != '"' {
				if s[i] == '\\' && i+1 < n {
					next := s[i+1]
					if next == '"' || next == '\\' || next == '$' || next == '`' {
						val.WriteByte(next)
						i += 2
						continue
					}
					if next == '\n' {
						i += 2
						continue
					}
				}
				if s[i] == '$' && i+1 < n && s[i+1] == '(' {
					sub, nextIdx, ok := scanBalancedParenSub(s, i+2)
					subs = append(subs, sub)
					val.WriteString(s[i:nextIdx])
					i = nextIdx
					if !ok {
						recordErr(errUnclosedShellConstruct)
					}
					continue
				}
				if s[i] == '`' {
					sub, nextIdx, ok := scanBacktickSub(s, i+1)
					subs = append(subs, sub)
					val.WriteString(s[i:nextIdx])
					i = nextIdx
					if !ok {
						recordErr(errUnclosedShellConstruct)
					}
					continue
				}
				val.WriteByte(s[i])
				i++
			}
			if i < n && s[i] == '"' {
				i++
			} else {
				recordErr(errUnclosedShellConstruct)
			}
		case ch == '\\' && i+1 < n:
			if s[i+1] == '\n' {
				i += 2
				continue
			}
			val.WriteByte(s[i+1])
			i += 2
		case (ch == '<' || ch == '>') && i+1 < n && s[i+1] == '(':
			sub, nextIdx, ok := scanBalancedParenSub(s, i+2)
			subs = append(subs, sub)
			val.WriteString(s[i:nextIdx])
			i = nextIdx
			if !ok {
				recordErr(errUnclosedShellConstruct)
			}
		case ch == '$' && i+1 < n && s[i+1] == '(':
			if i+2 < n && s[i+2] == '(' {
				sub, nextIdx, ok := scanBalancedParenSub(s, i+2)
				subs = append(subs, sub)
				val.WriteString(s[i:nextIdx])
				i = nextIdx
				if !ok {
					recordErr(errUnclosedShellConstruct)
				}
			} else {
				sub, nextIdx, ok := scanBalancedParenSub(s, i+2)
				subs = append(subs, sub)
				val.WriteString(s[i:nextIdx])
				i = nextIdx
				if !ok {
					recordErr(errUnclosedShellConstruct)
				}
			}
		case ch == '`':
			sub, nextIdx, ok := scanBacktickSub(s, i+1)
			subs = append(subs, sub)
			val.WriteString(s[i:nextIdx])
			i = nextIdx
			if !ok {
				recordErr(errUnclosedShellConstruct)
			}
		default:
			val.WriteByte(ch)
			i++
		}
	}

	return ShellWord{
		Value:         val.String(),
		Raw:           s[start:i],
		Substitutions: subs,
	}, i, firstErr
}

func decodeANSICString(s string, start int) (string, int, bool) {
	var b strings.Builder
	i := start
	n := len(s)
	for i < n {
		if s[i] == '\'' {
			return b.String(), i + 1, true
		}
		if s[i] == '\\' && i+1 < n {
			esc := s[i+1]
			switch esc {
			case 'n':
				b.WriteByte('\n')
				i += 2
			case 'r':
				b.WriteByte('\r')
				i += 2
			case 't':
				b.WriteByte('\t')
				i += 2
			case '\\', '\'', '"':
				b.WriteByte(esc)
				i += 2
			case 'x':
				if i+3 < n {
					if v, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
						b.WriteByte(byte(v))
						i += 4
						continue
					}
				}
				b.WriteByte(esc)
				i += 2
			default:
				b.WriteByte(esc)
				i += 2
			}
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String(), i, false
}

func scanBalancedParenSub(s string, start int) (inner string, nextIdx int, closed bool) {
	n := len(s)
	depth := 1
	i := start
	var inSingle, inDouble bool
	for i < n && depth > 0 {
		ch := s[i]
		if !inSingle && ch == '\\' && i+1 < n {
			i += 2
			continue
		}
		if !inDouble && ch == '\'' {
			inSingle = !inSingle
			i++
			continue
		}
		if !inSingle && ch == '"' {
			inDouble = !inDouble
			i++
			continue
		}
		if !inSingle && !inDouble {
			if ch == '(' {
				depth++
			} else if ch == ')' {
				depth--
				if depth == 0 {
					return s[start:i], i + 1, true
				}
			}
		}
		i++
	}
	return s[start:i], i, false
}

func scanBacktickSub(s string, start int) (inner string, nextIdx int, closed bool) {
	n := len(s)
	i := start
	for i < n {
		if s[i] == '\\' && i+1 < n {
			i += 2
			continue
		}
		if s[i] == '`' {
			return s[start:i], i + 1, true
		}
		i++
	}
	return s[start:i], i, false
}

const maxASTDepth = 64

type shellParser struct {
	tokens []shellToken
	pos    int
	depth  int
	err    error
}

func (p *shellParser) peek() (shellToken, bool) {
	if p.pos >= len(p.tokens) {
		return shellToken{}, false
	}
	return p.tokens[p.pos], true
}

func (p *shellParser) next() (shellToken, bool) {
	tok, ok := p.peek()
	if ok {
		p.pos++
	}
	return tok, ok
}

func (p *shellParser) skipNewlines() {
	for {
		tok, ok := p.peek()
		if !ok || tok.kind != tokNewline {
			return
		}
		p.pos++
	}
}

func (p *shellParser) isStopKeyword(stops []string) bool {
	tok, ok := p.peek()
	if !ok {
		return true
	}
	if tok.kind == tokRParen || tok.kind == tokDblSemi {
		return true
	}
	if tok.kind == tokWord && len(tok.word.Substitutions) == 0 && tok.word.Raw == tok.word.Value {
		for _, s := range stops {
			if tok.word.Value == s {
				return true
			}
		}
	}
	return false
}

func (p *shellParser) parseList(stops ...string) *ShellList {
	list := &ShellList{}
	if p.depth >= maxASTDepth {
		if p.err == nil {
			p.err = errUnclosedShellConstruct
		}
		return list
	}
	p.depth++
	defer func() { p.depth-- }()
	for {
		p.skipNewlines()
		if p.isStopKeyword(stops) {
			break
		}
		pipe := p.parsePipeline()
		if pipe == nil || len(pipe.Commands) == 0 {
			// 避免异常 token 死循环
			if _, ok := p.peek(); ok && !p.isStopKeyword(stops) {
				p.next()
				continue
			}
			break
		}
		item := ShellListItem{Pipeline: pipe}
		if tok, ok := p.peek(); ok {
			switch tok.kind {
			case tokSemi, tokAnd, tokAndIf, tokOrIf, tokNewline:
				item.Op = tok.op
				p.next()
			}
		}
		list.Items = append(list.Items, item)
	}
	return list
}

func (p *shellParser) parsePipeline() *ShellPipeline {
	pipe := &ShellPipeline{}
	for {
		p.skipNewlines()
		cmd := p.parseCommand()
		if cmd == nil {
			break
		}
		pipe.Commands = append(pipe.Commands, cmd)
		tok, ok := p.peek()
		if !ok || (tok.kind != tokPipe && tok.kind != tokPipeErr) {
			break
		}
		if tok.kind == tokPipeErr {
			pipe.PipeStderr = true
		}
		p.next()
	}
	return pipe
}

func (p *shellParser) parseCommand() ShellNode {
	tok, ok := p.peek()
	if !ok {
		return nil
	}
	if tok.kind == tokLParen {
		p.next()
		body := p.parseList()
		if closeTok, ok := p.peek(); ok && closeTok.kind == tokRParen {
			p.next()
		} else if p.err == nil {
			p.err = errUnclosedShellConstruct
		}
		redirs := p.parseTrailingRedirects()
		return SubshellNode{Body: body, Redirects: redirs}
	}
	if tok.kind == tokWord && tok.word.Raw == "{" {
		p.next()
		body := p.parseList("}")
		if endTok, ok := p.peek(); ok && endTok.kind == tokWord && endTok.word.Raw == "}" {
			p.next()
		} else if p.err == nil {
			p.err = errUnclosedShellConstruct
		}
		redirs := p.parseTrailingRedirects()
		return BraceGroupNode{Body: body, Redirects: redirs}
	}
	if tok.kind == tokWord && tok.word.Raw == tok.word.Value && len(tok.word.Substitutions) == 0 {
		switch tok.word.Value {
		case "if":
			return p.parseIf()
		case "while", "until":
			return p.parseLoop(tok.word.Value)
		case "for":
			return p.parseFor()
		case "case":
			return p.parseCase()
		}
	}
	return p.parseSimpleCommand()
}

func (p *shellParser) parseIf() ShellNode {
	p.next() // if
	node := CompoundNode{Kind: "if"}
	for {
		cond := p.parseList("then", "elif", "else", "fi")
		node.Bodies = append(node.Bodies, cond)
		if tok, ok := p.peek(); ok && tok.kind == tokWord && tok.word.Value == "then" {
			p.next()
			body := p.parseList("elif", "else", "fi")
			node.Bodies = append(node.Bodies, body)
		}
		tok, ok := p.peek()
		if !ok {
			if p.err == nil {
				p.err = errUnclosedShellConstruct
			}
			break
		}
		if tok.kind == tokWord && tok.word.Value == "elif" {
			p.next()
			continue
		}
		if tok.kind == tokWord && tok.word.Value == "else" {
			p.next()
			elseBody := p.parseList("fi")
			node.Bodies = append(node.Bodies, elseBody)
			if endTok, ok := p.peek(); ok && endTok.kind == tokWord && endTok.word.Value == "fi" {
				p.next()
			} else if p.err == nil {
				p.err = errUnclosedShellConstruct
			}
			break
		}
		if tok.kind == tokWord && tok.word.Value == "fi" {
			p.next()
			break
		}
		if p.err == nil {
			p.err = errUnclosedShellConstruct
		}
		break
	}
	node.Redirects = p.parseTrailingRedirects()
	return node
}

func (p *shellParser) parseLoop(kind string) ShellNode {
	p.next() // while / until
	node := CompoundNode{Kind: kind}
	cond := p.parseList("do", "done")
	node.Bodies = append(node.Bodies, cond)
	if tok, ok := p.peek(); ok && tok.kind == tokWord && tok.word.Value == "do" {
		p.next()
		body := p.parseList("done")
		node.Bodies = append(node.Bodies, body)
	}
	if tok, ok := p.peek(); ok && tok.kind == tokWord && tok.word.Value == "done" {
		p.next()
	} else if p.err == nil {
		p.err = errUnclosedShellConstruct
	}
	node.Redirects = p.parseTrailingRedirects()
	return node
}

func (p *shellParser) parseFor() ShellNode {
	p.next() // for
	node := CompoundNode{Kind: "for"}
	for {
		tok, ok := p.peek()
		if !ok {
			break
		}
		if tok.kind == tokSemi || tok.kind == tokNewline {
			p.next()
			continue
		}
		if tok.kind == tokWord && tok.word.Value == "do" {
			break
		}
		if tok.kind == tokWord && tok.word.Value == "done" {
			break
		}
		node.HeaderWords = append(node.HeaderWords, tok.word)
		p.next()
	}
	if tok, ok := p.peek(); ok && tok.kind == tokWord && tok.word.Value == "do" {
		p.next()
		body := p.parseList("done")
		node.Bodies = append(node.Bodies, body)
	}
	if tok, ok := p.peek(); ok && tok.kind == tokWord && tok.word.Value == "done" {
		p.next()
	} else if p.err == nil {
		p.err = errUnclosedShellConstruct
	}
	node.Redirects = p.parseTrailingRedirects()
	return node
}

func (p *shellParser) parseCase() ShellNode {
	p.next() // case
	node := CompoundNode{Kind: "case"}
	for {
		tok, ok := p.peek()
		if !ok {
			break
		}
		if tok.kind == tokNewline {
			p.next()
			continue
		}
		if tok.kind == tokWord {
			node.HeaderWords = append(node.HeaderWords, tok.word)
			p.next()
			if tok.word.Value == "in" {
				break
			}
			continue
		}
		break
	}
	for {
		p.skipNewlines()
		tok, ok := p.peek()
		if !ok {
			if p.err == nil {
				p.err = errUnclosedShellConstruct
			}
			break
		}
		if tok.kind == tokWord && tok.word.Value == "esac" {
			p.next()
			break
		}
		// 跳过模式列表 until `)`
		for {
			pt, ok := p.peek()
			if !ok {
				break
			}
			if pt.kind == tokWord && pt.word.Value == "esac" {
				break
			}
			p.next()
			if pt.kind == tokWord {
				node.HeaderWords = append(node.HeaderWords, pt.word)
			}
			if pt.kind == tokRParen {
				break
			}
		}
		body := p.parseList("esac")
		node.Bodies = append(node.Bodies, body)
		if dt, ok := p.peek(); ok && dt.kind == tokDblSemi {
			p.next()
		}
	}
	node.Redirects = p.parseTrailingRedirects()
	return node
}

func (p *shellParser) parseSimpleCommand() ShellNode {
	var cmd SimpleCommand
	seenWord := false
	for {
		tok, ok := p.peek()
		if !ok {
			break
		}
		switch tok.kind {
		case tokRedir:
			r := p.readRedirect()
			cmd.Redirects = append(cmd.Redirects, r)
		case tokWord:
			p.next()
			if !seenWord && isEnvAssignmentWord(tok.word) {
				cmd.Assignments = append(cmd.Assignments, tok.word)
			} else {
				seenWord = true
				cmd.Words = append(cmd.Words, tok.word)
			}
		default:
			if len(cmd.Assignments) == 0 && len(cmd.Words) == 0 && len(cmd.Redirects) == 0 {
				return nil
			}
			return cmd
		}
	}
	if len(cmd.Assignments) == 0 && len(cmd.Words) == 0 && len(cmd.Redirects) == 0 {
		return nil
	}
	return cmd
}

func (p *shellParser) parseTrailingRedirects() []ShellRedirect {
	var out []ShellRedirect
	for {
		tok, ok := p.peek()
		if !ok || tok.kind != tokRedir {
			return out
		}
		out = append(out, p.readRedirect())
	}
}

func (p *shellParser) readRedirect() ShellRedirect {
	tok, _ := p.next()
	r := ShellRedirect{FD: tok.fd, Op: tok.op, DupFD: tok.dupFD}
	if next, ok := p.peek(); ok && next.kind == tokWord {
		p.next()
		r.Target = next.word
		if tok.dupFD && isDigitsOnly(next.word.Value) {
			r.DupFD = true
		} else {
			r.DupFD = false
		}
	} else {
		r.DupFD = false
	}
	return r
}

func isEnvAssignmentWord(w ShellWord) bool {
	if len(w.Substitutions) > 0 || w.Raw != w.Value {
		return false
	}
	eq := strings.IndexByte(w.Value, '=')
	if eq <= 0 {
		return false
	}
	name := w.Value[:eq]
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || (i > 0 && c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

func isDigitsOnly(s string) bool {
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
