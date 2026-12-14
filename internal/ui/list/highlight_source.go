package list

import "strings"

// joinRowsFromSource stitches rendered rows back into text using the source
// text they were rendered from. It reports false when the rows cannot be
// aligned with the source, in which case the caller falls back to the
// heuristic [joinRows].
//
// The join is deliberately conservative: every non-blank row must match a
// slice of one normalized source line, and the matches must advance
// monotonically through the source. When that holds, the boundaries come from
// the source:
//
//   - Rows that are pieces of the same source line were wrapped by the
//     renderer. They are joined with the separator the source used: a space
//     when the wrap fell on whitespace, nothing when the renderer broke a
//     long token or a code line.
//   - Rows from different source lines keep the source's newlines, with
//     blank source lines counted as paragraph breaks.
//   - Blank rendered rows are dropped: they are the renderer's own margins
//     and spacing, not content. The real paragraph breaks come from the
//     source lines the mapped rows sit on.
//
// This preserves real source newlines, paragraph breaks, and preformatted
// code, and it stops the heuristic from inventing newlines in wrapped prose
// or joining wrapped code with spaces.
//
// Known limitation: a rendered row that spans more than one source line (for
// example a paragraph whose source is soft-wrapped by the author) cannot be
// mapped, and the caller falls back to the heuristic. Markdown the renderer
// rewrites wholesale (tables, images) is likewise left to the heuristic.
func joinRowsFromSource(rows []string, source string) (string, bool) {
	if len(rows) == 0 {
		return "", true
	}

	lines := strings.Split(source, "\n")
	sourceLines := normalizeSourceLines(source)
	spans, ok := alignRowsToSource(rows, sourceLines)
	if !ok {
		return "", false
	}

	var sb strings.Builder
	previous := -1
	for i, row := range rows {
		if spans[i].line < 0 {
			// Blank rendered row: renderer spacing, not content.
			continue
		}

		text := strings.TrimRight(row, " ")
		if previous >= 0 {
			a, b := spans[previous], spans[i]
			switch {
			case a.line == b.line:
				if strings.ContainsRune(sourceLines[a.line][a.end:b.start], ' ') {
					sb.WriteString(" ")
				}
				// A continuation row's leading spaces are the renderer's
				// indentation (lists, nested blocks, code blocks), not text.
				text = strings.TrimLeft(text, " ")
			default:
				sb.WriteString(strings.Repeat("\n", sourceLineGap(lines, a.line, b.line)))
			}
		}
		sb.WriteString(text)
		previous = i
	}
	return strings.TrimSpace(sb.String()), true
}

// sourceLineGap returns how many newlines separate two matched source lines,
// including the user's blank lines between them. Lines the renderer dropped
// (code fences) are not blank and add nothing.
func sourceLineGap(lines []string, from, to int) int {
	if to <= from {
		return 0
	}
	gap := 1
	for l := from + 1; l < to; l++ {
		if strings.TrimSpace(lines[l]) == "" {
			gap++
		}
	}
	return gap
}

// sourceSpan locates a rendered row inside one normalized source line. A line
// of -1 marks a blank row, which has no source span.
type sourceSpan struct {
	line  int
	start int
	end   int
}

// alignRowsToSource maps every non-blank row onto a slice of a normalized
// source line, advancing forward through the source. It reports false when a
// row cannot be found, which means the rendered output no longer follows the
// source closely enough to trust the mapping.
func alignRowsToSource(rows, sourceLines []string) ([]sourceSpan, bool) {
	spans := make([]sourceSpan, len(rows))
	line, offset := 0, 0
	for i, row := range rows {
		norm := normalizeForMatch(row)
		if norm == "" {
			spans[i] = sourceSpan{line: -1}
			continue
		}

		foundLine, foundOffset := -1, -1
		for l := line; l < len(sourceLines); l++ {
			from := 0
			if l == line {
				from = offset
			}
			if from > len(sourceLines[l]) {
				continue
			}
			if at := strings.Index(sourceLines[l][from:], norm); at >= 0 {
				foundLine, foundOffset = l, from+at
				break
			}
		}
		if foundLine < 0 {
			return nil, false
		}

		spans[i] = sourceSpan{line: foundLine, start: foundOffset, end: foundOffset + len(norm)}
		line, offset = foundLine, foundOffset+len(norm)
	}
	return spans, true
}

// normalizeSourceLines reduces the source to one matchable line per newline.
func normalizeSourceLines(source string) []string {
	lines := strings.Split(source, "\n")
	normalized := make([]string, len(lines))
	for i, line := range lines {
		normalized[i] = normalizeForMatch(line)
	}
	return normalized
}

// matchDecoration lists characters that markdown renderers either consume or
// draw as decoration instead of text. Dropping them from both the source and
// the rendered row makes the two comparable; the copied text always comes from
// the rendered rows, so this only affects alignment.
const matchDecoration = "*_~`•·│┃▌▎▏▕|"

// normalizeForMatch reduces a source line or rendered row to a form that can
// be compared across the renderer: decoration is dropped, runs of whitespace
// collapse to one space, and markdown block markers lose their prefix.
func normalizeForMatch(s string) string {
	var b strings.Builder
	pendingSpace := false
	for _, r := range s {
		switch {
		case r == ' ' || r == '\t' || r == '\r' || r == '\n':
			pendingSpace = b.Len() > 0
			continue
		case strings.ContainsRune(matchDecoration, r):
			continue
		}
		if pendingSpace {
			b.WriteByte(' ')
			pendingSpace = false
		}
		b.WriteRune(r)
	}
	return stripBlockPrefix(b.String())
}

// stripBlockPrefix removes the markers markdown uses to start a block (a
// bullet, an ordered item, a heading, a quote) so a rendered row compares
// equal to the source line that produced it.
func stripBlockPrefix(s string) string {
	s = strings.TrimLeft(s, " ")
	for {
		trimmed := strings.TrimLeft(s, " ")
		switch {
		case strings.HasPrefix(trimmed, "- "), strings.HasPrefix(trimmed, "+ "):
			s = trimmed[1:]
		case strings.HasPrefix(trimmed, ">"):
			s = strings.TrimPrefix(trimmed, ">")
		case strings.HasPrefix(trimmed, "#"):
			s = strings.TrimPrefix(strings.TrimLeft(trimmed, "#"), " ")
		default:
			n := orderedPrefixLen(trimmed)
			if n == 0 {
				return trimmed
			}
			s = trimmed[n:]
		}
	}
}

// orderedPrefixLen returns the length of an ordered list marker ("1. ", "2) ")
// at the start of s, or zero when there is none.
func orderedPrefixLen(s string) int {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 || i > 3 || i+1 >= len(s) {
		return 0
	}
	if (s[i] != '.' && s[i] != ')') || s[i+1] != ' ' {
		return 0
	}
	return i + 2
}
