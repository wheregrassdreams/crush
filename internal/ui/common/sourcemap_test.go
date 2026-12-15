package common

import (
	"strings"

	"charm.land/glamour/v2"
	"testing"

	"github.com/charmbracelet/crush/internal/ui/sourcemap"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// mapTestRenderer returns a renderer for the standard markdown style at width.
func mapTestRenderer(t *testing.T, width int, user bool) *glamour.TermRenderer {
	t.Helper()
	sty := styles.CharmtonePantera()
	if user {
		return UserMarkdownRenderer(&sty, width)
	}
	return MarkdownRenderer(&sty, width)
}

// renderWithMap renders source and builds its source map under the renderer's
// lock.
func renderWithMap(t *testing.T, source string, width int, user bool) (string, *sourcemap.Map) {
	t.Helper()
	r := mapTestRenderer(t, width, user)
	mu := LockMarkdownRenderer(r)
	mu.Lock()
	defer mu.Unlock()
	rendered, err := r.Render(source)
	require.NoError(t, err)
	return rendered, BuildMarkdownSourceMap(r, source, rendered, user)
}

// mapRows returns the ANSI-stripped rows of rendered.
func mapRows(rendered string) []string {
	rows := strings.Split(rendered, "\n")
	for i, row := range rows {
		row = strings.ReplaceAll(ansi.Strip(row), styles.CodespanPadding, "`")
		rows[i] = strings.TrimRight(row, " ")
	}
	return rows
}

func TestBuildMarkdownSourceMapWrappedParagraph(t *testing.T) {
	t.Parallel()

	source := "The quick brown fox jumps over the lazy dog and keeps running until it reaches the end of the paragraph."
	rendered, m := renderWithMap(t, source, 24, false)
	require.NotNil(t, m)

	rows := mapRows(rendered)
	joined, ok := sourcemap.JoinRows(rows, m.Lines, source)
	require.True(t, ok)
	require.Equal(t, source, joined)
}

func TestBuildMarkdownSourceMapHardNewline(t *testing.T) {
	t.Parallel()

	source := "first line\nsecond line\nthird line"
	rendered, m := renderWithMap(t, source, 40, true)
	require.NotNil(t, m)

	rows := mapRows(rendered)
	joined, ok := sourcemap.JoinRows(rows, m.Lines, source)
	require.True(t, ok)
	require.Equal(t, source, joined)
}

func TestBuildMarkdownSourceMapCodeBlock(t *testing.T) {
	t.Parallel()

	source := "```go\nfunc main() {\n    fmt.Println(\"hello\")\n}\n```"
	rendered, m := renderWithMap(t, source, 24, false)
	require.NotNil(t, m)

	rows := mapRows(rendered)
	joined, ok := sourcemap.JoinRows(rows, m.Lines, source)
	require.True(t, ok)
	// Copied rows are the rendered code, including the code block's own
	// indent. What matters is that every source line stays on its own line.
	require.Equal(t, "func main() {\n      fmt.Println(\"hello\")\n  }", joined)
}

func TestBuildMarkdownSourceMapList(t *testing.T) {
	t.Parallel()

	source := "- first item with enough text to wrap around the width\n- second item"
	rendered, m := renderWithMap(t, source, 24, false)
	require.NotNil(t, m)

	rows := mapRows(rendered)
	joined, ok := sourcemap.JoinRows(rows, m.Lines, source)
	require.True(t, ok)
	// The first item is one source line, so its renderer wraps are joined;
	// the second item is a separate source line and starts a new line.
	require.Equal(t, "• first item with enough text to wrap around the width\n• second item", joined)
}

func TestBuildMarkdownSourceMapParagraphBreak(t *testing.T) {
	t.Parallel()

	source := "first paragraph\n\nsecond paragraph"
	rendered, m := renderWithMap(t, source, 60, false)
	require.NotNil(t, m)

	rows := mapRows(rendered)
	joined, ok := sourcemap.JoinRows(rows, m.Lines, source)
	require.True(t, ok)
	require.Equal(t, source, joined)
}

func TestBuildMarkdownSourceMapTableFallsBack(t *testing.T) {
	t.Parallel()

	source := "| a | b |\n|---|---|\n| 1 | 2 |"
	rendered, m := renderWithMap(t, source, 40, false)
	require.NotNil(t, m)

	rows := mapRows(rendered)
	_, ok := sourcemap.JoinRows(rows, m.Lines, source)
	require.False(t, ok, "table rows must be unmapped")
}

func TestBuildMarkdownSourceMapImageFallsBack(t *testing.T) {
	t.Parallel()

	source := "Look ![alt text](img.png) here."
	rendered, m := renderWithMap(t, source, 60, false)
	require.NotNil(t, m)

	rows := mapRows(rendered)
	_, ok := sourcemap.JoinRows(rows, m.Lines, source)
	require.False(t, ok, "image rows must be unmapped")
}

func TestBuildMarkdownSourceMapNoANSIOrCorruption(t *testing.T) {
	t.Parallel()

	source := "# Heading\n\nA paragraph with **bold** and `code`.\n\n- one\n- two"
	rendered, m := renderWithMap(t, source, 40, false)
	require.NotNil(t, m)

	rows := mapRows(rendered)
	for i, line := range m.Lines {
		if line.Kind != sourcemap.Content {
			continue
		}
		require.NotContains(t, line.Text(), "\x1b", "row %d carries ANSI", i)
		require.Equal(t, rows[i], line.Text(), "row %d text mismatch", i)
		for _, run := range line.Runs {
			if run.Synthetic {
				continue
			}
			require.GreaterOrEqual(t, run.Source.Start, 0)
			require.LessOrEqual(t, run.Source.End, len(source))
			require.LessOrEqual(t, run.Source.Start, run.Source.End)
		}
	}
}

func TestBuildPlainSourceMap(t *testing.T) {
	t.Parallel()

	source := "alpha beta gamma\ndelta epsilon"
	rendered := "alpha beta\ngamma\ndelta epsilon"
	m := BuildPlainSourceMap(rendered, source)
	require.NotNil(t, m)

	joined, ok := sourcemap.JoinRows(mapRows(rendered), m.Lines, source)
	require.True(t, ok)
	require.Equal(t, source, joined)
}

func TestBuildWrappedSourceMap(t *testing.T) {
	t.Parallel()

	source := `curl -sL "https://example.com/api-reference.md" | grep x`
	rows := []string{
		`✓ Bash curl -sL "https://example.com/api-`,
		`       reference.md" | grep x`,
	}
	prefixes := []string{"✓ Bash ", "       "}
	m := BuildWrappedSourceMap(rows, source, prefixes)
	require.NotNil(t, m)

	joined, ok := sourcemap.JoinRows(mapRows(strings.Join(rows, "\n")), m.Lines, source)
	require.True(t, ok)
	require.Equal(t, source, joined)
}

func TestBuildWrappedSourceMapSyntheticSuffix(t *testing.T) {
	t.Parallel()

	source := "echo hi"
	rows := []string{"✓ Bash echo hi (cwd=sub)"}
	m := BuildWrappedSourceMap(rows, source, []string{"✓ Bash "})
	require.NotNil(t, m)

	joined, ok := sourcemap.JoinRows(mapRows(rows[0]), m.Lines, source)
	require.True(t, ok)
	require.Equal(t, source, joined)
}

func TestBuildMarkdownSourceMapHeadings(t *testing.T) {
	t.Parallel()

	source := "# One\n\n## Two\n\n### Three"
	rendered, m := renderWithMap(t, source, 40, false)
	require.NotNil(t, m)

	rows := mapRows(rendered)
	joined, ok := sourcemap.JoinRows(rows, m.Lines, source)
	require.True(t, ok)
	require.Equal(t, "One\n\n## Two\n\n### Three", joined)
}

func TestBuildMarkdownSourceMapOrderedList(t *testing.T) {
	t.Parallel()

	source := "1. first item\n2. second item"
	rendered, m := renderWithMap(t, source, 40, false)
	require.NotNil(t, m)

	rows := mapRows(rendered)
	joined, ok := sourcemap.JoinRows(rows, m.Lines, source)
	require.True(t, ok)
	require.Equal(t, "1. first item\n2. second item", joined)
}

func TestBuildMarkdownSourceMapNestedList(t *testing.T) {
	t.Parallel()

	source := "- parent\n  - child one\n  - child two"
	rendered, m := renderWithMap(t, source, 40, false)
	require.NotNil(t, m)

	rows := mapRows(rendered)
	joined, ok := sourcemap.JoinRows(rows, m.Lines, source)
	require.True(t, ok)
	require.Equal(t, "• parent\n  • child one\n  • child two", joined)
}

func TestBuildMarkdownSourceMapBlockquote(t *testing.T) {
	t.Parallel()

	source := "> quoted line one\n> quoted line two"
	rendered, m := renderWithMap(t, source, 40, false)
	require.NotNil(t, m)

	rows := mapRows(rendered)
	joined, ok := sourcemap.JoinRows(rows, m.Lines, source)
	require.True(t, ok)
	require.Equal(t, "│ quoted line one quoted line two", joined)
}

func TestBuildMarkdownSourceMapCodeBlankLine(t *testing.T) {
	t.Parallel()

	source := "```go\nfunc a() {\n\n\treturn\n}\n```"
	rendered, m := renderWithMap(t, source, 40, false)
	require.NotNil(t, m)

	rows := mapRows(rendered)
	joined, ok := sourcemap.JoinRows(rows, m.Lines, source)
	require.True(t, ok)
	require.Contains(t, joined, "\n\n", "the blank code line must survive")
	require.NotContains(t, joined, "```", "fences are markdown syntax, not content")
}

func TestBuildMarkdownSourceMapCodeHardWrap(t *testing.T) {
	t.Parallel()

	token := "aVeryLongIdentifierThatKeepsGoingAndGoingAndGoingAndGoing"
	source := "```\n" + token + "\n```"
	rendered, m := renderWithMap(t, source, 20, false)
	require.NotNil(t, m)

	rows := mapRows(rendered)
	joined, ok := sourcemap.JoinRows(rows, m.Lines, source)
	require.True(t, ok)
	require.NotContains(t, joined, "\n", "one code line must stay one line")
	require.Equal(t, token, strings.TrimSpace(joined))
}

func TestBuildMarkdownSourceMapLinkFallsBack(t *testing.T) {
	t.Parallel()

	source := "See [the docs](https://example.com/docs) for details."
	rendered, m := renderWithMap(t, source, 60, false)
	require.NotNil(t, m)

	rows := mapRows(rendered)
	_, ok := sourcemap.JoinRows(rows, m.Lines, source)
	require.False(t, ok, "link rows are rewritten by the renderer")
}

func TestBuildMarkdownSourceMapCodeLeadingMarkers(t *testing.T) {
	t.Parallel()

	source := "```\n#include <stdio.h>\n| pipe |\n- dash\n> quote\n# hash\n```"
	rendered, m := renderWithMap(t, source, 40, false)
	require.NotNil(t, m)

	rows := mapRows(rendered)
	joined, ok := sourcemap.JoinRows(rows, m.Lines, source)
	require.True(t, ok, "leading markdown-looking characters are code content")
	require.Equal(t, "#include <stdio.h>\n  | pipe |\n  - dash\n  > quote\n  # hash", joined)
}
