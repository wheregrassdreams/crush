// Package sourcemap maps rendered terminal rows back to the source text they
// were rendered from. Renderers wrap and decorate text, so a screen row alone
// cannot tell a line break the author wrote from one the renderer inserted.
// A Map records, for every rendered row, the source byte ranges its visible
// text came from. Selection copy uses those ranges to decide row boundaries
// exactly instead of guessing from row widths.
package sourcemap

import "strings"

// Span is a half-open range of bytes in a source document. Offsets are byte
// offsets into the original UTF-8 source, so slicing a Span yields the exact
// source text without any renderer transformation.
type Span struct {
	Start int
	End   int
}

// Valid reports whether the span is well formed and non-empty.
func (s Span) Valid() bool {
	return s.Start >= 0 && s.End > s.Start
}

// Len returns the number of source bytes in the span.
func (s Span) Len() int {
	if !s.Valid() {
		return 0
	}
	return s.End - s.Start
}

// Kind classifies a rendered row.
type Kind uint8

const (
	// Unmapped means the row has visible text that cannot be mapped to the
	// source, for example a table border or a renderer-rewritten block.
	// Selecting such a row must fall back to the rendered-row heuristic.
	Unmapped Kind = iota
	// Margin means the row is renderer spacing rather than content. It is
	// skipped when joining rows.
	Margin
	// Content means the row's visible text is accounted for by its runs.
	Content
)

// Run is a contiguous piece of a rendered row's visible text and the source
// range it came from. Synthetic runs (bullet glyphs, blockquote bars,
// renderer-inserted spaces) have no source range; they are copied as rendered
// text but never define a source boundary.
type Run struct {
	// Text is the visible text of the run, without ANSI escape sequences.
	Text string
	// Source is the byte range in the source document that produced Text.
	// It is the zero value for synthetic runs.
	Source Span
	// Synthetic marks text the renderer generated rather than copied from
	// the source.
	Synthetic bool
}

// Line is the mapping for one rendered row.
type Line struct {
	// Kind classifies the row.
	Kind Kind
	// Flow identifies the source line the row's text flows from. Rows with
	// the same Flow are pieces of one line that the renderer wrapped, so
	// they are joined without a newline. Rows with different Flows are
	// separate lines and are joined with source newlines.
	Flow int
	// Runs are the ordered pieces of the row's visible text.
	Runs []Run
	// TrimSynthetic, when set, tells JoinRows to drop the row's leading and
	// trailing synthetic runs from the copied row text. Renderers that add
	// decoration around source-backed text (tool header prefixes, hanging
	// indents, rendered options) set it so a partial copy reproduces the
	// source without the decoration.
	TrimSynthetic bool
	// PreserveWrapGap, when set, tells JoinRows to reproduce the exact
	// source whitespace between two rows of the same flow instead of a
	// single space, so repeated spaces at a wrap boundary survive.
	PreserveWrapGap bool
}

// Text returns the row's visible text as recorded by its runs.
func (l Line) Text() string {
	if len(l.Runs) == 0 {
		return ""
	}
	if len(l.Runs) == 1 {
		return l.Runs[0].Text
	}
	var sb strings.Builder
	for _, r := range l.Runs {
		sb.WriteString(r.Text)
	}
	return sb.String()
}

// First returns the first source range the row's text came from.
func (l Line) First() (Span, bool) {
	for _, r := range l.Runs {
		if !r.Synthetic && r.Source.Valid() {
			return r.Source, true
		}
	}
	return Span{}, false
}

// Last returns the last source range the row's text came from.
func (l Line) Last() (Span, bool) {
	for i := len(l.Runs) - 1; i >= 0; i-- {
		r := l.Runs[i]
		if !r.Synthetic && r.Source.Valid() {
			return r.Source, true
		}
	}
	return Span{}, false
}

// OffsetAt maps a byte column in [Line.Text] to a source byte offset. It
// reports false when the column falls on synthetic text with no nearby mapped
// run.
func (l Line) OffsetAt(col int) (int, bool) {
	if col < 0 {
		return 0, false
	}
	pos := 0
	for _, r := range l.Runs {
		if col < pos+len(r.Text) {
			if r.Synthetic || !r.Source.Valid() {
				if r.Source.Valid() {
					return r.Source.Start, true
				}
				return 0, false
			}
			off := r.Source.Start + (col - pos)
			if off > r.Source.End {
				off = r.Source.End
			}
			return off, true
		}
		pos += len(r.Text)
	}
	if s, ok := l.Last(); ok {
		return s.End, true
	}
	return 0, false
}

// Map is the row-to-source mapping for one rendered document.
type Map struct {
	// key is opaque cache identity used by renderers to avoid rebuilding
	// an unchanged map. It is not part of the public mapping contract.
	key any
	// Source is the exact text the rows were rendered from.
	Source string
	// Lines holds one entry per rendered row, in row order.
	Lines []Line
}

// LineAt returns the mapping for row i.
func (m *Map) LineAt(i int) (Line, bool) {
	if m == nil || i < 0 || i >= len(m.Lines) {
		return Line{}, false
	}
	return m.Lines[i], true
}

// Rows returns the number of mapped rows.
func (m *Map) Rows() int {
	if m == nil {
		return 0
	}
	return len(m.Lines)
}

// WithOffset returns a copy of the map shifted down by n rows. The added rows
// are margins, so selections that include them skip them. It is used to place
// a section's mapping inside an item that renders other sections above it.
func (m *Map) WithOffset(n int) *Map {
	if m == nil || n <= 0 {
		return m
	}
	lines := make([]Line, n, n+len(m.Lines))
	for i := range lines {
		lines[i] = Line{Kind: Margin, Flow: -1}
	}
	lines = append(lines, m.Lines...)
	return &Map{Source: m.Source, Lines: lines}
}

// JoinRows joins extracted rendered rows using their mapping. rows and lines
// are parallel slices covering the selected rows in order. It reports false
// when any selected row with visible text has no usable mapping, so the caller
// can fall back to the rendered-row heuristic.
//
// The join reproduces the source's line structure:
//
//   - Rows from the same flow were wrapped by the renderer. They are joined
//     with a space when the source had whitespace at the break, and with
//     nothing when the renderer broke a long token.
//   - Rows from different flows keep the source's newlines. Blank source lines
//     between them are preserved; markdown syntax lines (code fences, table
//     rules, list markers) are not.
//   - Renderer margins are dropped. A blank content row (an empty line inside
//     a code block) contributes through the source gap between its neighbours.
func JoinRows(rows []string, lines []Line, source string) (string, bool) {
	if len(rows) != len(lines) {
		return "", false
	}

	type keptRow struct {
		text string
		line Line
	}
	var kept []keptRow
	for i, row := range rows {
		line := lines[i]
		blank := strings.TrimSpace(row) == ""
		switch line.Kind {
		case Margin:
			if !blank {
				return "", false
			}
			continue
		case Unmapped:
			if blank {
				continue
			}
			return "", false
		case Content:
			if blank {
				// A blank content row (for example an empty code line).
				// The source gap between the surrounding kept rows carries
				// the newline, so the row itself adds nothing.
				continue
			}
			if _, ok := line.First(); !ok {
				return "", false
			}
			text := row
			if line.TrimSynthetic {
				text = trimSyntheticRuns(text, line.Runs)
			}
			kept = append(kept, keptRow{text: text, line: line})
		default:
			return "", false
		}
	}

	if len(kept) == 0 {
		return "", true
	}

	var sb strings.Builder
	for i, k := range kept {
		if i == 0 {
			sb.WriteString(strings.TrimRight(k.text, " "))
			continue
		}
		prev := kept[i-1]
		prevEnd, _ := prev.line.Last()
		nextStart, _ := k.line.First()
		if prev.line.Flow == k.line.Flow {
			if prev.line.PreserveWrapGap || k.line.PreserveWrapGap {
				sb.WriteString(wrapGap(source, prevEnd, nextStart))
			} else if hasSpaceBetween(source, prevEnd, nextStart) {
				sb.WriteString(" ")
			}
			sb.WriteString(strings.TrimRight(strings.TrimLeft(k.text, " "), " "))
			continue
		}
		sb.WriteString(strings.Repeat("\n", newlinesBetween(source, prevEnd, nextStart)))
		sb.WriteString(strings.TrimRight(k.text, " "))
	}

	return strings.TrimSpace(sb.String()), true
}

// trimSyntheticRuns removes the leading and trailing synthetic runs recorded
// for a row from its extracted text.
func trimSyntheticRuns(row string, runs []Run) string {
	first, last := -1, -1
	for i, r := range runs {
		if !r.Synthetic && r.Source.Valid() {
			if first < 0 {
				first = i
			}
			last = i
		}
	}
	if first < 0 {
		return row
	}
	var prefix, suffix strings.Builder
	for _, r := range runs[:first] {
		if r.Synthetic {
			prefix.WriteString(r.Text)
		}
	}
	for _, r := range runs[last+1:] {
		if r.Synthetic {
			suffix.WriteString(r.Text)
		}
	}
	if p := prefix.String(); p != "" && strings.HasPrefix(row, p) {
		row = row[len(p):]
	}
	if s := suffix.String(); s != "" {
		trimmed := strings.TrimRight(row, " ")
		if strings.HasSuffix(trimmed, s) {
			row = trimmed[:len(trimmed)-len(s)]
		}
	}
	return row
}

// wrapGap returns the source whitespace between two wrapped rows of the same
// flow. Newlines are not expected inside a flow; if one appears, fall back to
// the single-space rule.
func wrapGap(source string, a, b Span) string {
	if a.End < 0 || b.Start > len(source) || a.End >= b.Start {
		return ""
	}
	gap := source[a.End:b.Start]
	if gap == "" {
		return ""
	}
	if strings.ContainsAny(gap, "\n\r") {
		return " "
	}
	if strings.TrimSpace(gap) == "" {
		return gap
	}
	return " "
}

// hasSpaceBetween reports whether the source between two spans contains
// whitespace, which means a wrap there consumed a real space.
func hasSpaceBetween(source string, a, b Span) bool {
	if a.End < 0 || b.Start > len(source) || a.End >= b.Start {
		return false
	}
	return strings.ContainsAny(source[a.End:b.Start], " \t\n\r")
}

// newlinesBetween returns how many newlines separate two source spans: one for
// the line break itself, plus one for every blank source line strictly between
// them. Markdown syntax lines are not blank and add nothing, so a code fence
// or a list marker does not leak into copied text.
func newlinesBetween(source string, a, b Span) int {
	if a.End < 0 || b.Start > len(source) || a.End >= b.Start {
		return 1
	}
	from := a.End
	to := b.Start
	lineA := strings.Count(source[:from], "\n")
	lineB := strings.Count(source[:to], "\n")
	if lineB <= lineA {
		return 1
	}
	lines := strings.Split(source, "\n")
	blank := 0
	for l := lineA + 1; l < lineB && l < len(lines); l++ {
		if strings.TrimSpace(lines[l]) == "" {
			blank++
		}
	}
	return 1 + blank
}
