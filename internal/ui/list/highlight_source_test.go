package list

import (
	"testing"

	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

// copyWithSource copies the whole content region at width, using source to
// resolve row boundaries.
func copyWithSource(content, source string, width int) string {
	// Size the buffer so content that wraps in the buffer is not clipped.
	height := lipgloss.Height(content) + len(content)
	return HighlightContentWithSource(content, uv.Rect(0, 0, width, height), 0, 0, -1, -1, source)
}

// TestHighlightContentWithSourceWrappedProse is the regression test for the
// reported symptom: a wrapped paragraph is joined with spaces even when the
// renderer wrapped well short of the viewport width (narrow content width,
// indentation, margins).
func TestHighlightContentWithSourceWrappedProse(t *testing.T) {
	t.Parallel()

	source := "The quick brown fox jumps over the lazy dog"
	// The first row is only about half the width: the width heuristic would
	// mistake its boundary for a real newline.
	content := "The quick brown fox jumps over\nthe lazy dog"

	require.Equal(t, source+"\n", copyWithSource(content, source, 60))

	// Without a source the width heuristic keeps its old (wrong here) answer;
	// this pins that the difference comes from the source.
	require.Equal(t,
		"The quick brown fox jumps over\nthe lazy dog\n",
		HighlightContent(content, uv.Rect(0, 0, 60, 2), 0, 0, -1, -1),
	)
}

// TestHighlightContentWithSourceHardNewline verifies a real newline in the
// source survives even when the row before it is wide enough to look wrapped.
func TestHighlightContentWithSourceHardNewline(t *testing.T) {
	t.Parallel()

	source := "This line is quite long and reaches far  \nnext line"
	content := "This line is quite long and reaches far\nnext line"

	result := copyWithSource(content, source, 50)
	require.Equal(t, "This line is quite long and reaches far\nnext line\n", result)
}

// TestHighlightContentWithSourceParagraphBreak verifies the source's blank
// line is kept and the renderer's extra margin rows do not multiply it.
func TestHighlightContentWithSourceParagraphBreak(t *testing.T) {
	t.Parallel()

	source := "first paragraph that is fairly long\n\nsecond paragraph that also wraps at some point"
	// The renderer leaves two blank rows between blocks; the source has one.
	content := "first paragraph that is fairly long\n\n\nsecond paragraph that also wraps at some point"

	require.Equal(t, source+"\n", copyWithSource(content, source, 60))
}

// TestHighlightContentWithSourceCodeBlock verifies preformatted rows keep
// their newlines instead of being joined with spaces when a code row is wide.
func TestHighlightContentWithSourceCodeBlock(t *testing.T) {
	t.Parallel()

	source := "```go\nfunc main() {\n    return aVeryLongIdentifierThatWraps\n}\n```"
	content := "func main() {\n    return aVeryLongIdentifierThatWraps\n}"

	require.Equal(t,
		"func main() {\n    return aVeryLongIdentifierThatWraps\n}\n",
		copyWithSource(content, source, 45),
	)
}

// TestHighlightContentWithSourceCodeHardWrap verifies a long token broken by
// the renderer is rejoined without inventing a space.
func TestHighlightContentWithSourceCodeHardWrap(t *testing.T) {
	t.Parallel()

	source := "fmt.Println(aVeryLongIdentifierThatTheRendererBreaks)"
	content := "fmt.Println(aVeryLongIdenti\nfierThatTheRendererBreaks)"

	require.Equal(t, source+"\n", copyWithSource(content, source, 30))
}

// TestHighlightContentWithSourceIndentedList verifies indented continuation
// rows stay on the source line even at narrow widths.
func TestHighlightContentWithSourceIndentedList(t *testing.T) {
	t.Parallel()

	source := "1. A list item whose text keeps going and going and going"
	content := "1. A list item whose text keeps\n   going and going and going"

	require.Equal(t, source+"\n", copyWithSource(content, source, 70))
}

// TestHighlightContentWithSourceMarkdownBlocks verifies Markdown block
// markers are matched through the renderer's rewritten form (bullet glyphs,
// emphasis markers) and that blocks stay on their own lines.
func TestHighlightContentWithSourceMarkdownBlocks(t *testing.T) {
	t.Parallel()

	source := "# Heading\n\n- **bold** first item that is long enough to wrap\n- second item"
	content := "Heading\n\n• bold first item that is long\nenough to wrap\n• second item"

	require.Equal(t,
		"Heading\n\n• bold first item that is long enough to wrap\n• second item\n",
		copyWithSource(content, source, 30),
	)
}

// TestHighlightContentWithSourceFallsBack verifies rows that cannot be aligned
// with the source keep the heuristic join rather than guessing.
func TestHighlightContentWithSourceFallsBack(t *testing.T) {
	t.Parallel()

	source := "hello world"
	content := "hello world\n│ table │ cell │"
	width := 30

	got := copyWithSource(content, source, width)
	want := HighlightContent(content, uv.Rect(0, 0, width, lipgloss.Height(content)), 0, 0, -1, -1)
	require.Equal(t, want, got)
}

// TestHighlightContentWithSourcePartialRows verifies the source-aware join
// leaves column-trimmed rows alone: only boundaries change.
func TestHighlightContentWithSourcePartialRows(t *testing.T) {
	t.Parallel()

	source := "alpha beta gamma delta epsilon zeta eta theta"
	content := "alpha beta\ngamma delta\nepsilon zeta\neta theta"

	got := HighlightContentWithSource(content, uv.Rect(0, 0, 20, 4), 0, 6, 2, 7, source)
	// "beta" .. "epsilon" in source, one row boundary between them is a wrap.
	require.Equal(t, "beta gamma delta epsilon\n", got)
}
