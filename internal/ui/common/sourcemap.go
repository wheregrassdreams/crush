package common

import (
	"bytes"
	"html"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/glamour/v2"
	"github.com/charmbracelet/crush/internal/ui/sourcemap"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	astext "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

// BuildMarkdownSourceMap maps the rows of an already rendered markdown
// document back to the source text it was rendered from.
//
// The document is parsed with goldmark (the same parser glamour uses) into
// top-level blocks, and every block is rendered on its own with renderer at
// the same width. The standalone rows are located in the full document's rows
// in order, which gives each block an exact row range without relying on row
// widths. Supported blocks then expose their inline text segments and code
// lines as flows, and every standalone row is aligned against the flow it came
// from. The result is a row-to-source mapping that survives word wrap, list
// markers, code indentation, and renderer margins.
//
// preserveNewLines must match the renderer: user messages keep a source
// newline as a rendered newline, while assistant output collapses paragraph
// newlines to spaces.
//
// Blocks the renderer rewrites wholesale (tables, images, links, HTML) are
// left unmapped, so a selection touching them falls back to the rendered-row
// heuristic instead of guessing.
func BuildMarkdownSourceMap(renderer *glamour.TermRenderer, source, rendered string, preserveNewLines bool) *sourcemap.Map {
	if source == "" || rendered == "" {
		return nil
	}
	src := []byte(source)
	md := goldmark.New(
		goldmark.WithExtensions(extension.GFM, extension.DefinitionList),
		goldmark.WithParserOptions(parser.WithAutoHeadingID()),
	)
	doc := md.Parser().Parse(text.NewReader(src))

	blocks := markdownBlocks(doc, src, preserveNewLines)
	if len(blocks) == 0 {
		return nil
	}

	docRows := normalizeMapRows(rendered)
	lines := make([]sourcemap.Line, len(docRows))
	for i, row := range docRows {
		if strings.TrimSpace(row) == "" {
			lines[i] = sourcemap.Line{Kind: sourcemap.Margin, Flow: -1}
		}
	}

	cursor := 0
	for i := range blocks {
		block := &blocks[i]
		out, err := renderer.Render(block.raw)
		if err != nil {
			continue
		}
		block.rows = trimBlankRows(normalizeMapRows(out))
		if len(block.rows) == 0 {
			continue
		}
		start := findRowSequence(docRows, block.rows, cursor)
		if start < 0 {
			continue
		}
		cursor = start + len(block.rows)

		if !block.supported {
			continue
		}
		mapped, ok := alignFlows(block.rows, block.flows, true)
		if !ok {
			continue
		}
		copy(lines[start:start+len(mapped)], mapped)
	}

	return &sourcemap.Map{Source: source, Lines: lines}
}

// BuildPlainSourceMap maps wrapped plain text (a notice, for example) back to
// its source lines. Every source line is a flow, so renderer word wraps are
// joined while real newlines are kept.
func BuildPlainSourceMap(rendered, source string) *sourcemap.Map {
	if source == "" || rendered == "" {
		return nil
	}
	docRows := normalizeMapRows(rendered)
	lines := make([]sourcemap.Line, len(docRows))
	for i, row := range docRows {
		if strings.TrimSpace(row) == "" {
			lines[i] = sourcemap.Line{Kind: sourcemap.Margin, Flow: -1}
		}
	}

	flows := plainFlows(source)
	mapped, ok := alignFlows(docRows, flows, false)
	if !ok {
		return nil
	}
	copy(lines, mapped)
	return &sourcemap.Map{Source: source, Lines: lines}
}

// BuildWrappedSourceMap maps the rendered rows of pre-wrapped plain text,
// such as a Bash command in a tool card, back to its unwrapped source. Each
// source line is one flow, so layout wraps are joined while real newlines are
// preserved. prefixes, when non-nil, holds the renderer-added prefix expected
// at the start of each row; it is recorded as synthetic. Any rendered suffix
// left after the source is consumed (for example tool options) is recorded as
// synthetic too. It returns nil when a row cannot be aligned exactly.
func BuildWrappedSourceMap(rows []string, source string, prefixes []string) *sourcemap.Map {
	if source == "" || len(rows) == 0 {
		return nil
	}
	if prefixes != nil && len(prefixes) != len(rows) {
		return nil
	}
	flows := plainFlows(source)
	if len(flows) == 0 {
		return nil
	}

	lines := make([]sourcemap.Line, len(rows))
	fi, off := 0, 0
	exhausted := false
	for i, raw := range rows {
		row := strings.TrimRight(ansi.Strip(raw), " \t\r")
		prefix := ""
		if prefixes != nil {
			prefix = ansi.Strip(prefixes[i])
		}
		body := row
		prefixRun := ""
		if prefix != "" {
			switch {
			case strings.HasPrefix(row, prefix):
				body = row[len(prefix):]
				prefixRun = prefix
			case strings.TrimSpace(row) == "" && strings.HasPrefix(prefix, row):
				body = ""
			default:
				return nil
			}
		}
		body = strings.TrimRight(body, " \t")

		if body == "" {
			if fi < len(flows) && strings.TrimSpace(flows[fi].text) == "" {
				line := sourcemap.Line{Kind: sourcemap.Content, Flow: flows[fi].id}
				if prefixRun != "" {
					line.Runs = []sourcemap.Run{{Text: prefixRun, Synthetic: true}}
				}
				lines[i] = line
				fi++
				off = 0
				continue
			}
			// A blank row with no matching blank source line is renderer
			// spacing; JoinRows skips it.
			lines[i] = sourcemap.Line{Kind: sourcemap.Margin, Flow: -1}
			continue
		}

		if exhausted || fi >= len(flows) {
			// The source is consumed; remaining text is renderer decoration
			// such as options wrapped onto their own row. Leave it unmapped
			// so a selection including it falls back.
			lines[i] = sourcemap.Line{Kind: sourcemap.Unmapped}
			continue
		}
		for fi < len(flows) && strings.TrimSpace(flows[fi].text) == "" {
			fi++
			off = 0
		}
		if fi >= len(flows) {
			lines[i] = sourcemap.Line{Kind: sourcemap.Unmapped}
			continue
		}

		flow := flows[fi]
		start := matchFlowStart(flow.text, off, body)
		if start < 0 {
			return nil
		}
		matched := commonPrefixLen(body, flow.text[start:])
		leftover := ""
		if matched < len(body) {
			// The flow line is fully consumed and this row carries a synthetic
			// suffix (for example rendered tool options) after the command.
			if matched == 0 || start+matched < len(flow.text) || hasNonBlankFlowAfter(flows, fi+1) {
				return nil
			}
			leftover = body[matched:]
			body = body[:matched]
		}
		end := start + len(body)
		line := sourcemap.Line{
			Kind:            sourcemap.Content,
			Flow:            flow.id,
			TrimSynthetic:   true,
			PreserveWrapGap: true,
		}
		if prefixRun != "" {
			line.Runs = append(line.Runs, sourcemap.Run{Text: prefixRun, Synthetic: true})
		}
		line.Runs = append(line.Runs, flowRuns(flow, start, end)...)
		if leftover != "" {
			line.Runs = append(line.Runs, sourcemap.Run{Text: leftover, Synthetic: true})
		}
		if _, ok := line.First(); !ok {
			return nil
		}
		lines[i] = line
		if leftover != "" {
			fi = len(flows)
			off = 0
			exhausted = true
			continue
		}
		off = end
		if flowExhausted(flow.text, off) {
			fi++
			off = 0
		}
	}
	return &sourcemap.Map{Source: source, Lines: lines}
}

// matchFlowStart locates where body starts in flow at or after off. A wrap
// drops the whitespace between rows, so skip flow whitespace when the next row
// starts with a visible character.
func matchFlowStart(flow string, off int, body string) int {
	if off < 0 || off > len(flow) || body == "" {
		return -1
	}
	start := off
	if strings.HasPrefix(flow[start:], body) {
		return start
	}
	r, _ := utf8.DecodeRuneInString(body)
	if unicode.IsSpace(r) {
		// The row starts with whitespace of its own; it must align at off
		// exactly (or after no skipped characters).
		if commonPrefixLen(body, flow[start:]) > 0 {
			return start
		}
		return -1
	}
	for start < len(flow) {
		fr, size := utf8.DecodeRuneInString(flow[start:])
		if !unicode.IsSpace(fr) {
			break
		}
		start += size
	}
	if start < len(flow) && commonPrefixLen(body, flow[start:]) > 0 {
		return start
	}
	return -1
}

// commonPrefixLen returns the number of leading bytes a and b share, stopping
// at a rune boundary.
func commonPrefixLen(a, b string) int {
	i := 0
	for i < len(a) && i < len(b) {
		ra, sa := utf8.DecodeRuneInString(a[i:])
		rb, sb := utf8.DecodeRuneInString(b[i:])
		if ra != rb || sa != sb {
			break
		}
		i += sa
	}
	return i
}

// hasNonBlankFlowAfter reports whether any flow after index i has visible text.
func hasNonBlankFlowAfter(flows []mapFlow, i int) bool {
	for ; i < len(flows); i++ {
		if strings.TrimSpace(flows[i].text) != "" {
			return true
		}
	}
	return false
}

// sourceBlock is one top-level markdown block: its raw source slice, the rows
// its standalone render produced, and its flows when they can be trusted.
type sourceBlock struct {
	raw       string
	rows      []string
	flows     []mapFlow
	supported bool
}

// markdownBlocks splits the document into top-level blocks in source order.
func markdownBlocks(doc ast.Node, src []byte, preserve bool) []sourceBlock {
	var blocks []sourceBlock
	nextFlow := 0
	for n := doc.FirstChild(); n != nil; n = n.NextSibling() {
		start, end, ok := blockSourceRange(n, src)
		if !ok || start >= end {
			continue
		}
		raw := string(src[start:end])
		if strings.TrimSpace(raw) == "" {
			continue
		}
		block := sourceBlock{raw: raw, supported: blockSupported(n)}
		if block.supported {
			flows, ok := blockFlows(n, src, preserve)
			if ok {
				for i := range flows {
					flows[i].id += nextFlow
				}
				nextFlow += len(flows)
				block.flows = flows
			} else {
				block.supported = false
			}
		}
		blocks = append(blocks, block)
	}
	return blocks
}

// blockSourceRange returns the byte range of a top-level block including the
// markdown syntax that surrounds it (fences, list markers, heading hashes).
func blockSourceRange(n ast.Node, src []byte) (int, int, bool) {
	start, stop := segmentBounds(n)
	if n.Lines().Len() > 0 {
		first := n.Lines().At(0)
		last := n.Lines().At(n.Lines().Len() - 1)
		if start < 0 || first.Start < start {
			start = first.Start
		}
		if last.Stop > stop {
			stop = last.Stop
		}
	}
	if start < 0 || stop < start {
		return 0, 0, false
	}
	start = lineStart(src, start)
	end := lineEnd(src, stop)

	if f, ok := n.(*ast.FencedCodeBlock); ok {
		if f.Info != nil && f.Info.Segment.Stop > 0 {
			start = lineStart(src, f.Info.Segment.Start)
		} else if f.Lines().Len() > 0 {
			first := f.Lines().At(0).Start
			if first > 0 {
				start = lineStart(src, first-1)
			}
		}
		if f.Lines().Len() > 0 {
			lastStop := f.Lines().At(f.Lines().Len() - 1).Stop
			next := lineEnd(src, lastStop)
			if next < len(src) && src[next] == '\n' {
				next++
			}
			if next < len(src) {
				nextEnd := lineEnd(src, next)
				if nextEnd >= next && isFenceLine(src[next:nextEnd]) {
					end = nextEnd
				}
			}
		}
	}

	if start < 0 {
		start = 0
	}
	if end > len(src) {
		end = len(src)
	}
	if start >= end {
		return 0, 0, false
	}
	return start, end, true
}

// segmentBounds returns the smallest source range covered by the block's line
// segments and inline text segments, or -1 when it has none.
func segmentBounds(n ast.Node) (int, int) {
	start, stop := -1, -1
	add := func(s, e int) {
		if s < 0 || e < s {
			return
		}
		if start < 0 || s < start {
			start = s
		}
		if e > stop {
			stop = e
		}
	}
	for i := 0; i < n.Lines().Len(); i++ {
		seg := n.Lines().At(i)
		add(seg.Start, seg.Stop)
	}
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if t, ok := c.(*ast.Text); ok {
			add(t.Segment.Start, t.Segment.Stop)
		}
		return ast.WalkContinue, nil
	})
	return start, stop
}

// blockSupported reports whether the renderer output for the block can be
// aligned to source text. Rewritten inline content (links, images, raw HTML)
// and tables change the text too much to map safely.
func blockSupported(n ast.Node) bool {
	supported := true
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch c.Kind() {
		case ast.KindLink, ast.KindAutoLink, ast.KindImage, ast.KindRawHTML,
			ast.KindHTMLBlock,
			astext.KindTable, astext.KindTableHeader, astext.KindTableRow,
			astext.KindTableCell, astext.KindDefinitionList,
			astext.KindDefinitionTerm, astext.KindDefinitionDescription,
			astext.KindFootnote, astext.KindFootnoteList,
			astext.KindFootnoteLink, astext.KindFootnoteBacklink:
			supported = false
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return supported
}

// flowSegment is a piece of a flow's text and the source range it came from.
type flowSegment struct {
	start, end int
	source     sourcemap.Span
	synthetic  bool
}

// rowDecoration lists the decorations a renderer may put before a row's
// visible text. It is per flow because a code line that starts with "#" is
// text, while a heading's leading "#" is decoration.
type rowDecoration uint8

const (
	decoIndent rowDecoration = 1 << iota
	decoBar
	decoHash
	decoBullet
	decoOrdered
	decoTask
)

// mapFlow is one logical rendered line: the text the renderer lays out
// together, plus the source ranges of its pieces.
type mapFlow struct {
	id       int
	text     string
	segments []flowSegment
	deco     rowDecoration
}

// flowBuilder accumulates flows while walking a block's AST.
type flowBuilder struct {
	flows []mapFlow
	cur   mapFlow
	dirty bool
	deco  rowDecoration
}

func (b *flowBuilder) add(s string, src sourcemap.Span) {
	if s == "" {
		return
	}
	start := len(b.cur.text)
	b.cur.text += s
	b.cur.segments = append(b.cur.segments, flowSegment{
		start:     start,
		end:       len(b.cur.text),
		source:    src,
		synthetic: !src.Valid(),
	})
	b.dirty = true
}

func (b *flowBuilder) endFlow() {
	b.cur.id = len(b.flows)
	b.cur.deco = b.deco
	b.flows = append(b.flows, b.cur)
	b.cur = mapFlow{}
	b.dirty = false
}

func (b *flowBuilder) endFlowIfDirty() {
	if !b.dirty {
		return
	}
	b.endFlow()
}

// breakMode says how source newlines inside a block are rendered.
type breakMode uint8

const (
	// breakParagraph collapses a source newline to a space unless the
	// renderer preserves newlines.
	breakParagraph breakMode = iota
	// breakBlock always renders a source newline as a newline (list items).
	breakBlock
)

// blockFlows turns a supported block into logical flows. It reports false for
// block kinds it does not know how to map.
func blockFlows(n ast.Node, src []byte, preserve bool) ([]mapFlow, bool) {
	var b flowBuilder
	switch n.Kind() {
	case ast.KindHeading:
		b.deco = decoIndent | decoHash
		inlineFlows(n, src, &b, breakParagraph, preserve)
		b.endFlowIfDirty()
	case ast.KindParagraph:
		b.deco = decoIndent
		inlineFlows(n, src, &b, breakParagraph, preserve)
		b.endFlowIfDirty()
	case ast.KindTextBlock:
		b.deco = decoIndent | decoBullet | decoOrdered | decoTask
		inlineFlows(n, src, &b, breakBlock, preserve)
		b.endFlowIfDirty()
	case ast.KindCodeBlock, ast.KindFencedCodeBlock:
		b.deco = decoIndent
		codeFlows(n, src, &b)
	case ast.KindList:
		listFlows(n, src, preserve, &b, decoIndent|decoBullet|decoOrdered|decoTask)
	case ast.KindListItem:
		listItemFlows(n, src, preserve, &b, decoIndent|decoBullet|decoOrdered|decoTask)
	case ast.KindBlockquote:
		blockquoteFlows(n, src, preserve, &b, decoIndent|decoBar)
	case ast.KindThematicBreak:
		return nil, true
	default:
		return nil, false
	}
	return b.flows, true
}

// inlineFlows walks inline nodes and records their text with source spans.
func inlineFlows(n ast.Node, src []byte, b *flowBuilder, mode breakMode, preserve bool) {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch t := c.(type) {
		case *ast.Text:
			b.add(html.UnescapeString(string(t.Segment.Value(src))), spanOf(t.Segment))
			if !t.HardLineBreak() && !t.SoftLineBreak() {
				continue
			}
			if preserve || mode == breakBlock {
				b.endFlow()
			} else {
				b.add(" ", sourcemap.Span{})
			}
		case *ast.String:
			b.add(string(t.Value), sourcemap.Span{})
		case *ast.CodeSpan:
			b.add("`", sourcemap.Span{})
			for cc := c.FirstChild(); cc != nil; cc = cc.NextSibling() {
				if ct, ok := cc.(*ast.Text); ok {
					b.add(html.UnescapeString(string(ct.Segment.Value(src))), spanOf(ct.Segment))
				}
			}
			b.add("`", sourcemap.Span{})
		case *ast.Emphasis:
			inlineFlows(c, src, b, mode, preserve)
		case *astext.Strikethrough:
			inlineFlows(c, src, b, mode, preserve)
		case *astext.TaskCheckBox:
			// The rendered checkbox is stripped as row decoration; the
			// source text segments start after it.
		default:
			inlineFlows(c, src, b, mode, preserve)
		}
	}
}

// codeFlows makes every code line its own flow.
func codeFlows(n ast.Node, src []byte, b *flowBuilder) {
	lines := n.Lines()
	for i := 0; i < lines.Len(); i++ {
		seg := lines.At(i)
		line := string(seg.Value(src))
		line = strings.TrimSuffix(line, "\n")
		line = strings.TrimSuffix(line, "\r")
		b.add(line, sourcemap.Span{Start: seg.Start, End: seg.Start + len(line)})
		b.endFlow()
	}
}

// listFlows collects list item text in render order. deco is the decoration
// inherited from enclosing containers.
func listFlows(n ast.Node, src []byte, preserve bool, b *flowBuilder, deco rowDecoration) {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch c.Kind() {
		case ast.KindListItem:
			listItemFlows(c, src, preserve, b, deco)
		case ast.KindList:
			listFlows(c, src, preserve, b, deco)
		}
	}
}

func listItemFlows(item ast.Node, src []byte, preserve bool, b *flowBuilder, deco rowDecoration) {
	for c := item.FirstChild(); c != nil; c = c.NextSibling() {
		switch c.Kind() {
		case ast.KindTextBlock:
			b.deco = deco
			inlineFlows(c, src, b, breakBlock, preserve)
			b.endFlowIfDirty()
		case ast.KindParagraph:
			b.deco = deco | decoIndent
			inlineFlows(c, src, b, breakParagraph, preserve)
			b.endFlowIfDirty()
		case ast.KindList:
			listFlows(c, src, preserve, b, deco)
		case ast.KindBlockquote:
			blockquoteFlows(c, src, preserve, b, deco|decoBar)
		case ast.KindCodeBlock, ast.KindFencedCodeBlock:
			b.deco = decoIndent | (deco & decoBar)
			codeFlows(c, src, b)
		}
	}
}

func blockquoteFlows(n ast.Node, src []byte, preserve bool, b *flowBuilder, deco rowDecoration) {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch c.Kind() {
		case ast.KindHeading:
			b.deco = deco | decoIndent | decoHash
			inlineFlows(c, src, b, breakParagraph, preserve)
			b.endFlowIfDirty()
		case ast.KindParagraph:
			b.deco = deco | decoIndent
			inlineFlows(c, src, b, breakParagraph, preserve)
			b.endFlowIfDirty()
		case ast.KindTextBlock:
			b.deco = deco | decoIndent | decoBullet | decoOrdered | decoTask
			inlineFlows(c, src, b, breakBlock, preserve)
			b.endFlowIfDirty()
		case ast.KindList:
			listFlows(c, src, preserve, b, deco|decoIndent|decoBullet|decoOrdered|decoTask)
		case ast.KindBlockquote:
			blockquoteFlows(c, src, preserve, b, deco|decoBar)
		case ast.KindCodeBlock, ast.KindFencedCodeBlock:
			b.deco = decoIndent | (deco & decoBar)
			codeFlows(c, src, b)
		}
	}
}

// plainFlows makes every source line its own flow for plain wrapped text.
func plainFlows(source string) []mapFlow {
	lines := strings.Split(source, "\n")
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	flows := make([]mapFlow, 0, len(lines))
	offset := 0
	for i, raw := range lines {
		line := strings.TrimSuffix(raw, "\r")
		f := mapFlow{id: i, text: line}
		if line != "" {
			f.segments = []flowSegment{{
				start:  0,
				end:    len(line),
				source: sourcemap.Span{Start: offset, End: offset + len(line)},
			}}
		}
		flows = append(flows, f)
		offset += len(raw) + 1
	}
	return flows
}

// alignFlows maps rendered rows onto flows in order. stripDecoration controls
// whether renderer-added row prefixes (bullets, quote bars, heading marks) are
// removed before matching; plain text disables it.
func alignFlows(rows []string, flows []mapFlow, stripDecoration bool) ([]sourcemap.Line, bool) {
	if len(flows) == 0 {
		return nil, false
	}
	out := make([]sourcemap.Line, 0, len(rows))
	fi, off := 0, 0
	for _, row := range rows {
		if row == "" {
			if fi < len(flows) && strings.TrimSpace(flows[fi].text) == "" {
				out = append(out, sourcemap.Line{Kind: sourcemap.Content, Flow: flows[fi].id})
				fi++
				off = 0
				continue
			}
			out = append(out, sourcemap.Line{Kind: sourcemap.Margin, Flow: -1})
			continue
		}

		// Empty flows render as blank rows; skip them while there is text
		// left to match.
		for fi < len(flows) && strings.TrimSpace(flows[fi].text) == "" {
			fi++
			off = 0
		}
		if fi >= len(flows) {
			return nil, false
		}

		line, next, ok := matchRow(row, flows[fi], off, stripDecoration)
		if !ok {
			// The row may start the next flow (a new list item or block
			// line). Try the following flows before giving up.
			matched := false
			for nfi := fi + 1; nfi < len(flows); nfi++ {
				if strings.TrimSpace(flows[nfi].text) == "" {
					continue
				}
				if line, next, ok = matchRow(row, flows[nfi], 0, stripDecoration); ok {
					fi, off = nfi, next
					matched = true
					break
				}
			}
			if !matched {
				return nil, false
			}
		} else {
			off = next
		}
		out = append(out, line)
		if flowExhausted(flows[fi].text, off) {
			fi++
			off = 0
		}
	}
	return out, true
}

// matchRow matches one rendered row against a flow starting at off. It returns
// the row's mapping and the offset to continue from in the same flow.
func matchRow(row string, flow mapFlow, off int, stripDecoration bool) (sourcemap.Line, int, bool) {
	prefix, rest := "", row
	if stripDecoration {
		prefix, rest = splitRowDecoration(row, flow.deco)
	}
	if rest == "" {
		return sourcemap.Line{}, 0, false
	}
	first, last, next, ok := matchText(rest, flow.text, off)
	if !ok {
		return sourcemap.Line{}, 0, false
	}
	line := sourcemap.Line{Kind: sourcemap.Content, Flow: flow.id}
	if prefix != "" {
		line.Runs = append(line.Runs, sourcemap.Run{Text: prefix, Synthetic: true})
	}
	line.Runs = append(line.Runs, flowRuns(flow, first, last)...)
	if _, found := line.First(); !found {
		return sourcemap.Line{}, 0, false
	}
	return line, next, true
}

// flowRuns turns a range of a flow's text into runs carrying source spans.
func flowRuns(flow mapFlow, first, last int) []sourcemap.Run {
	var runs []sourcemap.Run
	for _, seg := range flow.segments {
		start := max(first, seg.start)
		end := min(last, seg.end)
		if start >= end {
			continue
		}
		text := flow.text[start:end]
		if seg.synthetic || !seg.source.Valid() {
			runs = append(runs, sourcemap.Run{Text: text, Synthetic: true})
			continue
		}
		srcStart := seg.source.Start + (start - seg.start)
		srcEnd := srcStart + len(text)
		if srcEnd > seg.source.End {
			srcEnd = seg.source.End
		}
		if srcEnd <= srcStart {
			runs = append(runs, sourcemap.Run{Text: text, Synthetic: true})
			continue
		}
		runs = append(runs, sourcemap.Run{
			Text:   text,
			Source: sourcemap.Span{Start: srcStart, End: srcEnd},
		})
	}
	return runs
}

// matchText matches rest against flow starting at off, treating any run of
// whitespace as equivalent. It returns the byte range of the matched flow
// text and where to continue in the flow.
func matchText(rest, flow string, off int) (first, last, next int, ok bool) {
	rowPos := 0
	flowPos := off
	first = -1
	last = -1
	for rowPos < len(rest) {
		r, size := utf8.DecodeRuneInString(rest[rowPos:])
		if unicode.IsSpace(r) {
			for flowPos < len(flow) {
				fr, fs := utf8.DecodeRuneInString(flow[flowPos:])
				if !unicode.IsSpace(fr) {
					break
				}
				flowPos += fs
			}
			rowPos += size
			continue
		}

		// Skip whitespace in the flow before the next visible character.
		for flowPos < len(flow) {
			fr, fs := utf8.DecodeRuneInString(flow[flowPos:])
			if !unicode.IsSpace(fr) {
				break
			}
			flowPos += fs
		}
		if flowPos >= len(flow) {
			return 0, 0, 0, false
		}
		fr, fs := utf8.DecodeRuneInString(flow[flowPos:])
		if fr != r {
			return 0, 0, 0, false
		}
		if first < 0 {
			first = flowPos
		}
		flowPos += fs
		last = flowPos
		rowPos += size
	}
	if first < 0 {
		return 0, 0, 0, false
	}
	return first, last, flowPos, true
}

// flowExhausted reports whether the flow has no visible text after off.
func flowExhausted(flow string, off int) bool {
	if off >= len(flow) {
		return true
	}
	for _, r := range flow[off:] {
		if !unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

// splitRowDecoration removes renderer-added prefixes from a row: leading
// indentation, blockquote bars, list bullets or enumerations, heading marks,
// and task checkboxes. It returns the prefix exactly as it appeared in the row
// and the remaining text.
func splitRowDecoration(row string, deco rowDecoration) (string, string) {
	i := 0
	for {
		for i < len(row) && (row[i] == ' ' || row[i] == '\t') {
			i++
		}
		if i >= len(row) {
			break
		}
		r, size := utf8.DecodeRuneInString(row[i:])
		switch {
		case deco&decoBar != 0 && isBarRune(r):
			i += size
			if i < len(row) && (row[i] == ' ' || row[i] == '\t') {
				i++
			}
			continue
		case deco&decoHash != 0 && r == '#':
			for i < len(row) && row[i] == '#' {
				i++
			}
			if i < len(row) && row[i] == ' ' {
				i++
			}
			continue
		case deco&decoBullet != 0 && isBulletRune(r):
			if i+size < len(row) && (row[i+size] == ' ' || row[i+size] == '\t') {
				i += size
				for i < len(row) && (row[i] == ' ' || row[i] == '\t') {
					i++
				}
				continue
			}
		case deco&decoTask != 0 && r == '[':
			if i+2 < len(row) && row[i+2] == ']' &&
				(i+3 >= len(row) || row[i+3] == ' ') {
				i += 3
				for i < len(row) && row[i] == ' ' {
					i++
				}
				continue
			}
		case deco&decoOrdered != 0 && row[i] >= '0' && row[i] <= '9':
			j := i
			for j < len(row) && row[j] >= '0' && row[j] <= '9' {
				j++
			}
			if j < len(row) && (row[j] == '.' || row[j] == ')') &&
				j+1 < len(row) && (row[j+1] == ' ' || row[j+1] == '\t') {
				i = j + 1
				for i < len(row) && (row[i] == ' ' || row[i] == '\t') {
					i++
				}
				continue
			}
		}
		break
	}
	return row[:i], row[i:]
}

// isBarRune reports whether r is a blockquote or table bar the renderer adds.
func isBarRune(r rune) bool {
	switch r {
	case '│', '┃', '▌', '▎', '▏', '▕', '|', '>':
		return true
	}
	return false
}

// isBulletRune reports whether r is a list bullet glyph the renderer adds.
func isBulletRune(r rune) bool {
	switch r {
	case '•', '*', '+', '-':
		return true
	}
	return false
}

// normalizeMapRows strips ANSI styling and converts inline-code padding back
// to backticks so rows can be compared with source-derived text.
func normalizeMapRows(s string) []string {
	rows := strings.Split(s, "\n")
	for i, row := range rows {
		row = ansi.Strip(row)
		row = strings.ReplaceAll(row, styles.CodespanPadding, "`")
		rows[i] = strings.TrimRight(row, " \t\r")
	}
	return rows
}

// trimBlankRows drops renderer margins at the top and bottom of a block.
func trimBlankRows(rows []string) []string {
	for len(rows) > 0 && strings.TrimSpace(rows[0]) == "" {
		rows = rows[1:]
	}
	for len(rows) > 0 && strings.TrimSpace(rows[len(rows)-1]) == "" {
		rows = rows[:len(rows)-1]
	}
	return rows
}

// findRowSequence locates blockRows in docRows at or after from.
func findRowSequence(docRows, blockRows []string, from int) int {
	if len(blockRows) == 0 || from < 0 {
		return -1
	}
	for i := from; i+len(blockRows) <= len(docRows); i++ {
		match := true
		for j := range blockRows {
			if docRows[i+j] != blockRows[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

// spanOf converts a goldmark text segment to a source span.
func spanOf(seg text.Segment) sourcemap.Span {
	return sourcemap.Span{Start: seg.Start, End: seg.Stop}
}

// lineStart returns the byte offset of the start of the line containing start.
func lineStart(src []byte, start int) int {
	start = min(max(start, 0), len(src))
	i := bytes.LastIndexByte(src[:start], '\n')
	return i + 1
}

// lineEnd returns the byte offset of the newline ending the line containing
// stop, or len(src) when that line is the last one.
func lineEnd(src []byte, stop int) int {
	stop = min(max(stop, 0), len(src))
	for stop > 0 && (src[stop-1] == '\n' || src[stop-1] == '\r') {
		stop--
	}
	if i := bytes.IndexByte(src[stop:], '\n'); i >= 0 {
		return stop + i
	}
	return len(src)
}

// isFenceLine reports whether a source line is a fenced code block delimiter.
func isFenceLine(line []byte) bool {
	line = bytes.TrimSpace(line)
	return bytes.HasPrefix(line, []byte("```")) || bytes.HasPrefix(line, []byte("~~~"))
}
