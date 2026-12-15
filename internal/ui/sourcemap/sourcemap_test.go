package sourcemap

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func content(flow int, runs ...Run) Line {
	return Line{Kind: Content, Flow: flow, Runs: runs}
}

func mapped(text string, start, end int) Run {
	return Run{Text: text, Source: Span{Start: start, End: end}}
}

func TestJoinRowsWrappedFlow(t *testing.T) {
	t.Parallel()

	source := "The quick brown fox jumps over the lazy dog"
	lines := []Line{
		content(0, mapped("The quick brown fox jumps over", 0, 30)),
		content(0, mapped("the lazy dog", 31, 43)),
	}

	got, ok := JoinRows([]string{"The quick brown fox jumps over", "the lazy dog"}, lines, source)
	require.True(t, ok)
	require.Equal(t, source, got)
}

func TestJoinRowsHardTokenBreak(t *testing.T) {
	t.Parallel()

	source := "fmt.Println(aVeryLongIdentifierThatTheRendererBreaks)"
	lines := []Line{
		content(0, mapped("fmt.Println(aVeryLongIdenti", 0, 28)),
		content(0, mapped("fierThatTheRendererBreaks)", 28, 58)),
	}

	got, ok := JoinRows([]string{"fmt.Println(aVeryLongIdenti", "fierThatTheRendererBreaks)"}, lines, source)
	require.True(t, ok)
	require.Equal(t, source, got)
}

func TestJoinRowsHardNewline(t *testing.T) {
	t.Parallel()

	source := "first line\nsecond line"
	lines := []Line{
		content(0, mapped("first line", 0, 10)),
		content(1, mapped("second line", 11, 22)),
	}

	got, ok := JoinRows([]string{"first line", "second line"}, lines, source)
	require.True(t, ok)
	require.Equal(t, source, got)
}

func TestJoinRowsParagraphBreak(t *testing.T) {
	t.Parallel()

	source := "first paragraph\n\nsecond paragraph"
	lines := []Line{
		content(0, mapped("first paragraph", 0, 15)),
		{Kind: Margin},
		content(1, mapped("second paragraph", 17, 33)),
	}

	got, ok := JoinRows([]string{"first paragraph", "", "second paragraph"}, lines, source)
	require.True(t, ok)
	require.Equal(t, source, got)
}

func TestJoinRowsCodeFenceDoesNotLeak(t *testing.T) {
	t.Parallel()

	source := "```go\nfunc main() {\n    return\n}\n```"
	lines := []Line{
		content(0, mapped("func main() {", 6, 19)),
		content(1, mapped("    return", 20, 30)),
		content(2, mapped("}", 31, 32)),
	}

	got, ok := JoinRows([]string{"func main() {", "    return", "}"}, lines, source)
	require.True(t, ok)
	require.Equal(t, "func main() {\n    return\n}", got)
}

func TestJoinRowsBlankCodeLine(t *testing.T) {
	t.Parallel()

	source := "func a() {\n\n\treturn\n}"
	lines := []Line{
		content(0, mapped("func a() {", 0, 10)),
		{Kind: Margin},
		content(2, mapped("\treturn", 12, 19)),
		content(3, mapped("}", 20, 21)),
	}

	got, ok := JoinRows([]string{"func a() {", "", "\treturn", "}"}, lines, source)
	require.True(t, ok)
	require.Equal(t, "func a() {\n\n\treturn\n}", got)
}

func TestJoinRowsSkipsMargin(t *testing.T) {
	t.Parallel()

	source := "body"
	lines := []Line{
		{Kind: Margin},
		content(0, mapped("body", 0, 4)),
		{Kind: Margin},
	}

	got, ok := JoinRows([]string{"", "body", ""}, lines, source)
	require.True(t, ok)
	require.Equal(t, "body", got)
}

func TestJoinRowsUnmappedFallsBack(t *testing.T) {
	t.Parallel()

	source := "hello"
	lines := []Line{
		content(0, mapped("hello", 0, 5)),
		{Kind: Unmapped},
	}

	_, ok := JoinRows([]string{"hello", "│ table │"}, lines, source)
	require.False(t, ok)
}

func TestJoinRowsSyntheticPrefix(t *testing.T) {
	t.Parallel()

	source := "- first item that wraps"
	lines := []Line{
		content(0,
			Run{Text: "• ", Synthetic: true},
			mapped("first item that", 2, 17),
		),
		content(0, mapped("wraps", 18, 23)),
	}

	got, ok := JoinRows([]string{"• first item that", "wraps"}, lines, source)
	require.True(t, ok)
	require.Equal(t, "• first item that wraps", got)
}

func TestJoinRowsTrimSynthetic(t *testing.T) {
	t.Parallel()

	source := "echo hi"
	lines := []Line{{
		Kind:          Content,
		Flow:          0,
		TrimSynthetic: true,
		Runs: []Run{
			{Text: "$ ", Synthetic: true},
			mapped("echo hi", 0, 7),
			{Text: " (cwd=sub)", Synthetic: true},
		},
	}}

	got, ok := JoinRows([]string{"$ echo hi (cwd=sub)"}, lines, source)
	require.True(t, ok)
	require.Equal(t, "echo hi", got)
}

func TestJoinRowsPreserveWrapGap(t *testing.T) {
	t.Parallel()

	source := "echo    a     b"
	lines := []Line{
		{
			Kind: Content, Flow: 0, TrimSynthetic: true, PreserveWrapGap: true,
			Runs: []Run{
				{Text: "$ ", Synthetic: true},
				mapped("echo    a", 0, 9),
			},
		},
		{
			Kind: Content, Flow: 0, TrimSynthetic: true, PreserveWrapGap: true,
			Runs: []Run{
				{Text: "$ ", Synthetic: true},
				mapped("b", 14, 15),
			},
		},
	}

	got, ok := JoinRows([]string{"$ echo    a", "$ b"}, lines, source)
	require.True(t, ok)
	require.Equal(t, source, got)
}

func TestLineOffsetAt(t *testing.T) {
	t.Parallel()

	line := content(0,
		Run{Text: "• ", Synthetic: true},
		mapped("hello world", 10, 21),
	)
	require.Equal(t, "• hello world", line.Text())

	// Columns are byte offsets into the visible text; "• " is four bytes.
	off, ok := line.OffsetAt(4)
	require.True(t, ok)
	require.Equal(t, 10, off)

	off, ok = line.OffsetAt(10)
	require.True(t, ok)
	require.Equal(t, 16, off)
}

func TestWithOffset(t *testing.T) {
	t.Parallel()

	m := &Map{Source: "x", Lines: []Line{content(0, mapped("x", 0, 1))}}
	shifted := m.WithOffset(2)
	require.Equal(t, 3, shifted.Rows())
	require.Equal(t, Margin, shifted.Lines[0].Kind)
	require.Equal(t, Margin, shifted.Lines[1].Kind)
	require.Equal(t, Content, shifted.Lines[2].Kind)
}
