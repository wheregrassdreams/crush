package chat

import (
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

func TestSelectionSourceMapShellHasNone(t *testing.T) {
	t.Parallel()

	sty := blockTestStyles()
	item := NewShellItem(sty, "echo hi", "hi\n", 0)
	item.RawRender(60)
	require.Nil(t, SelectionSourceMapFor(item), "shell output keeps its rendered rows")
}
