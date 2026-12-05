package ai

import (
	"bytes"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

// BlockKind 表示解析后的 Markdown 块类型。
type BlockKind uint8

const (
	BlockParagraph BlockKind = iota
	BlockHeading
	BlockList
	BlockCode
	BlockTable
	BlockQuote
	BlockDivider
)

// MarkdownBlock 表示单个可渲染的 Markdown 结构块。
type MarkdownBlock struct {
	Kind    BlockKind
	Level   int        // BlockHeading: 1-4
	Text    string     // BlockParagraph, BlockHeading, BlockQuote
	Ordered bool       // BlockList
	Items   []string   // BlockList
	Lang    string     // BlockCode
	Code    string     // BlockCode
	Headers []string   // BlockTable
	Rows    [][]string // BlockTable
}

// InlineKind 表示行内富文本片段类型。
type InlineKind uint8

const (
	SpanPlain InlineKind = iota
	SpanBold
	SpanItalic
	SpanStrike
	SpanCode
	SpanLink
)

// InlineSpan 表示行内富文本片段（加粗、斜体、删除线、代码或链接）。
type InlineSpan struct {
	Kind InlineKind
	Text string
	URL  string
}

var mdParser = goldmark.New(goldmark.WithExtensions(extension.Table, extension.Strikethrough)).Parser()

// ParseMarkdown 基于 goldmark（CommonMark + GFM Table）将模型输出的 Markdown 文本解析为结构化块。
func ParseMarkdown(input string) []MarkdownBlock {
	normalized := strings.ReplaceAll(input, "\r\n", "\n")
	if strings.TrimSpace(normalized) == "" {
		return nil
	}
	src := []byte(normalized)
	doc := mdParser.Parse(text.NewReader(src))

	var blocks []MarkdownBlock
	for child := doc.FirstChild(); child != nil; child = child.NextSibling() {
		switch n := child.(type) {
		case *ast.Heading:
			level := min(max(n.Level, 1), 4)
			if txt := extractNodeLinesJoined(n, src, " "); txt != "" {
				blocks = append(blocks, MarkdownBlock{Kind: BlockHeading, Level: level, Text: txt})
			}
		case *ast.Paragraph:
			if txt := extractNodeLinesJoined(n, src, " "); txt != "" {
				blocks = append(blocks, MarkdownBlock{Kind: BlockParagraph, Text: txt})
			}
		case *ast.FencedCodeBlock:
			code := strings.TrimRight(extractRawLines(n.Lines(), src), "\n")
			blocks = append(blocks, MarkdownBlock{
				Kind: BlockCode,
				Lang: strings.TrimSpace(string(n.Language(src))),
				Code: code,
			})
		case *ast.CodeBlock:
			code := strings.TrimRight(extractRawLines(n.Lines(), src), "\n")
			blocks = append(blocks, MarkdownBlock{Kind: BlockCode, Code: code})
		case *ast.Blockquote:
			if txt := extractContainerText(n, src); txt != "" {
				blocks = append(blocks, MarkdownBlock{Kind: BlockQuote, Text: txt})
			}
		case *ast.ThematicBreak:
			blocks = append(blocks, MarkdownBlock{Kind: BlockDivider})
		case *ast.List:
			var items []string
			collectListItems(n, src, 0, &items)
			if len(items) > 0 {
				blocks = append(blocks, MarkdownBlock{
					Kind:    BlockList,
					Ordered: n.IsOrdered(),
					Items:   items,
				})
			}
		case *east.Table:
			var headers []string
			var rows [][]string
			for row := n.FirstChild(); row != nil; row = row.NextSibling() {
				switch r := row.(type) {
				case *east.TableHeader:
					headers = extractTableRow(r, src)
				case *east.TableRow:
					rows = append(rows, extractTableRow(r, src))
				}
			}
			if len(headers) > 0 || len(rows) > 0 {
				blocks = append(blocks, MarkdownBlock{
					Kind:    BlockTable,
					Headers: headers,
					Rows:    rows,
				})
			}
		}
	}
	return blocks
}

func extractRawLines(lines *text.Segments, src []byte) string {
	if lines == nil || lines.Len() == 0 {
		return ""
	}
	var b strings.Builder
	for i := 0; i < lines.Len(); i++ {
		seg := lines.At(i)
		b.Write(seg.Value(src))
	}
	return b.String()
}

func extractNodeLinesJoined(n ast.Node, src []byte, sep string) string {
	lines := n.Lines()
	if lines == nil || lines.Len() == 0 {
		return ""
	}
	var parts []string
	for i := 0; i < lines.Len(); i++ {
		seg := lines.At(i)
		part := strings.TrimSpace(string(seg.Value(src)))
		if part != "" {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, sep)
}

func extractContainerText(parent ast.Node, src []byte) string {
	var parts []string
	for c := parent.FirstChild(); c != nil; c = c.NextSibling() {
		if txt := extractNodeLinesJoined(c, src, " "); txt != "" {
			parts = append(parts, txt)
		} else if sub := extractContainerText(c, src); sub != "" {
			parts = append(parts, sub)
		}
	}
	return strings.Join(parts, "\n")
}

func collectListItems(list *ast.List, src []byte, depth int, out *[]string) {
	prefix := strings.Repeat("  ", depth)
	for li := list.FirstChild(); li != nil; li = li.NextSibling() {
		var itemParts []string
		for c := li.FirstChild(); c != nil; c = c.NextSibling() {
			if subList, ok := c.(*ast.List); ok {
				if len(itemParts) > 0 {
					*out = append(*out, prefix+strings.Join(itemParts, " "))
					itemParts = nil
				}
				collectListItems(subList, src, depth+1, out)
				continue
			}
			if txt := extractNodeLinesJoined(c, src, " "); txt != "" {
				itemParts = append(itemParts, txt)
			}
		}
		if len(itemParts) > 0 {
			*out = append(*out, prefix+strings.Join(itemParts, " "))
		}
	}
}

func extractTableRow(row ast.Node, src []byte) []string {
	var cells []string
	for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
		cells = append(cells, strings.TrimSpace(extractNodeLinesJoined(cell, src, " ")))
	}
	return cells
}

// ParseInlineMarkdown 基于 goldmark 解析行内 **加粗** 与 `代码` 标记。
func ParseInlineMarkdown(s string) []InlineSpan {
	if s == "" {
		return nil
	}
	src := []byte(s)
	doc := mdParser.Parse(text.NewReader(src))

	var spans []InlineSpan
	push := func(kind InlineKind, txt string, linkURL ...string) {
		if txt == "" {
			return
		}
		u := ""
		if len(linkURL) > 0 {
			u = linkURL[0]
		}
		if kind == SpanPlain && len(spans) > 0 && spans[len(spans)-1].Kind == SpanPlain {
			spans[len(spans)-1].Text += txt
			return
		}
		spans = append(spans, InlineSpan{Kind: kind, Text: txt, URL: u})
	}

	_ = ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := node.(type) {
		case *ast.CodeSpan:
			push(SpanCode, string(n.Text(src)))
			return ast.WalkSkipChildren, nil
		case *ast.Emphasis:
			if n.Level == 2 {
				push(SpanBold, collectPlainInlineText(n, src))
				return ast.WalkSkipChildren, nil
			}
			if n.Level == 1 {
				push(SpanItalic, collectPlainInlineText(n, src))
				return ast.WalkSkipChildren, nil
			}
		case *east.Strikethrough:
			push(SpanStrike, collectPlainInlineText(n, src))
			return ast.WalkSkipChildren, nil
		case *ast.Link:
			txt := collectPlainInlineText(n, src)
			dest := string(n.Destination)
			if txt == "" {
				txt = dest
			}
			push(SpanLink, txt, dest)
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			push(SpanPlain, string(n.Segment.Value(src)))
			if n.SoftLineBreak() {
				push(SpanPlain, " ")
			}
		case *ast.String:
			push(SpanPlain, string(n.Value))
		case *ast.AutoLink:
			u := string(n.URL(src))
			push(SpanLink, u, u)
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})

	if len(spans) == 0 {
		return []InlineSpan{{Kind: SpanPlain, Text: s}}
	}
	return spans
}

func collectPlainInlineText(node ast.Node, src []byte) string {
	var buf bytes.Buffer
	_ = ast.Walk(node, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch t := n.(type) {
		case *ast.CodeSpan:
			buf.Write(t.Text(src))
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			buf.Write(t.Segment.Value(src))
			if t.SoftLineBreak() {
				buf.WriteByte(' ')
			}
		case *ast.String:
			buf.Write(t.Value)
		}
		return ast.WalkContinue, nil
	})
	return buf.String()
}
