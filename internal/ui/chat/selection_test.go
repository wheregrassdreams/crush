package chat

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/sourcemap"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// selectionRows returns item's rendered rows, ANSI stripped and right
// trimmed, and their source map.
func selectionRows(t *testing.T, item MessageItem, width int) ([]string, *sourcemap.Map) {
	t.Helper()
	rendered := item.RawRender(width)
	m := SelectionSourceMapFor(item)
	rows := strings.Split(rendered, "\n")
	for i, row := range rows {
		row = strings.ReplaceAll(ansi.Strip(row), styles.CodespanPadding, "`")
		rows[i] = strings.TrimRight(row, " ")
	}
	return rows, m
}

// contentRange returns the first and last mapped content rows in m.
func contentRange(m *sourcemap.Map) (int, int) {
	first, last := -1, -1
	for i, line := range m.Lines {
		if line.Kind != sourcemap.Content {
			continue
		}
		if first < 0 {
			first = i
		}
		last = i
	}
	return first, last
}

func TestSelectionSourceMapAssistant(t *testing.T) {
	t.Parallel()

	sty := blockTestStyles()
	item := blockTestAssistant(sty, "response body that wraps across the width of the item", "private reasoning")
	rows, m := selectionRows(t, item, 30)
	require.NotNil(t, m)

	// The thinking section is above the content and is intentionally
	// unmapped; join only the content rows.
	first, last := contentRange(m)
	require.GreaterOrEqual(t, first, 0)
	joined, ok := sourcemap.JoinRows(rows[first:last+1], m.Lines[first:last+1], m.Source)
	require.True(t, ok)
	require.Equal(t, "response body that wraps across the width of the item", joined)
}

func TestSelectionSourceMapUser(t *testing.T) {
	t.Parallel()

	sty := blockTestStyles()
	item := blockTestUser(sty, "first line\nsecond line")
	rows, m := selectionRows(t, item, 60)
	require.NotNil(t, m)

	joined, ok := sourcemap.JoinRows(rows, m.Lines, m.Source)
	require.True(t, ok)
	require.Equal(t, "first line\nsecond line", joined)
}

func TestSelectionSourceMapNotice(t *testing.T) {
	t.Parallel()

	sty := blockTestStyles()
	item := NewNoticeItem(sty, "a local note that is long enough to wrap around the width")
	rows, m := selectionRows(t, item, 30)
	require.NotNil(t, m)

	joined, ok := sourcemap.JoinRows(rows, m.Lines, m.Source)
	require.True(t, ok)
	require.Equal(t, "a local note that is long enough to wrap around the width", joined)
}

func TestSelectionSourceMapToolHasNone(t *testing.T) {
	t.Parallel()

	sty := blockTestStyles()
	item := NewToolMessageItem(sty, "msg-1", message.ToolCall{
		ID:       "tool-1",
		Name:     "view",
		Input:    `{"file_path":"main.go"}`,
		Finished: true,
	}, &message.ToolResult{
		ToolCallID: "tool-1",
		Name:       "view",
		Content:    "package main",
	}, false, "/tmp")
	item.RawRender(60)
	require.Nil(t, SelectionSourceMapFor(item), "tool cards keep their rendered rows")
}

// bashSelectionItem builds a finished Bash tool item whose input carries the
// given command and optional description.
func bashSelectionItem(t *testing.T, sty *styles.Styles, command, description string) MessageItem {
	t.Helper()
	input, err := json.Marshal(map[string]string{
		"command":     command,
		"description": description,
	})
	require.NoError(t, err)
	return NewBashToolMessageItem(sty, message.ToolCall{
		ID:       "bash-1",
		Name:     "bash",
		Input:    string(input),
		Finished: true,
	}, &message.ToolResult{
		ToolCallID: "bash-1",
		Name:       "bash",
		Content:    "out line",
	}, false, "")
}

// TestSelectionSourceMapBashCommand verifies the Bash command rows map back
// to the unwrapped command source, both in the header and under a
// description, with no ANSI or source corruption.
func TestSelectionSourceMapBashCommand(t *testing.T) {
	t.Parallel()

	sty := blockTestStyles()
	command := `curl -sL --max-time 30 "https://docs.blinko.space/en/plugins/api-reference.md" | grep -i something with words`
	for _, description := range []string{"", "fetch docs"} {
		t.Run("desc="+description, func(t *testing.T) {
			item := bashSelectionItem(t, sty, command, description)
			rows, m := selectionRows(t, item, 60)
			require.NotNil(t, m)

			first, last := contentRange(m)
			require.Greater(t, last, first, "command must wrap at this width")
			joined, ok := sourcemap.JoinRows(rows[first:last+1], m.Lines[first:last+1], m.Source)
			require.True(t, ok)
			require.Equal(t, command, joined)
			require.NotContains(t, joined, "\n")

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
					require.LessOrEqual(t, run.Source.End, len(m.Source))
					require.LessOrEqual(t, run.Source.Start, run.Source.End)
				}
			}
		})
	}
}

// TestSelectionSourceMapBashMultiline verifies real newlines, blank lines,
// repeated spaces, and quotes survive a partial command mapping.
func TestSelectionSourceMapBashMultiline(t *testing.T) {
	t.Parallel()

	sty := blockTestStyles()
	command := "if true; then\n  echo    \"a  b\"\n\n  echo done\nfi"
	item := bashSelectionItem(t, sty, command, "")
	rows, m := selectionRows(t, item, 34)
	require.NotNil(t, m)

	first, last := contentRange(m)
	require.Greater(t, last, first)
	joined, ok := sourcemap.JoinRows(rows[first:last+1], m.Lines[first:last+1], m.Source)
	require.True(t, ok)
	require.Equal(t, command, joined)
	require.Contains(t, joined, "\n\n", "blank command line must survive")
	require.Contains(t, joined, "echo    \"a  b\"")
}

func TestSelectionSourceMapShellHasNone(t *testing.T) {
	t.Parallel()

	sty := blockTestStyles()
	item := NewShellItem(sty, "echo hi", "hi\n", 0)
	item.RawRender(60)
	require.Nil(t, SelectionSourceMapFor(item), "shell output keeps its rendered rows")
}
