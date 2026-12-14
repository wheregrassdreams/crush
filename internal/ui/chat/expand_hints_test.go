package chat

import (
	"strings"
	"testing"

	"github.com/charmbracelet/crush/internal/message"
	tools "github.com/charmbracelet/crush/internal/toolmeta"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// expandTestTool builds a finished tool call showing content.
func expandTestTool(t *testing.T, sty *styles.Styles, name, content string) ToolMessageItem {
	t.Helper()
	return NewToolMessageItem(sty, "msg-1", message.ToolCall{
		ID:       "tool-1",
		Name:     name,
		Input:    `{}`,
		Finished: true,
	}, &message.ToolResult{
		ToolCallID: "tool-1",
		Name:       name,
		Content:    content,
	}, false, "/tmp")
}

// setTestHovered drives the item's hover state without a real pointer.
func setTestHovered(item ToolMessageItem, hovered bool) {
	item.(Hoverable).SetHovered(hovered)
}

// setTestFocused drives the item's focus state without a real transcript.
func setTestFocused(item ToolMessageItem, focused bool) {
	item.(list.Focusable).SetFocused(focused)
}

// TestToolCardExpandHintRequiresOverflow guards that the hover/focus footer
// hints appear only when the collapsed card actually hides content.
func TestToolCardExpandHintRequiresOverflow(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()

	t.Run("short card has no hint and no toggle", func(t *testing.T) {
		t.Parallel()

		item := expandTestTool(t, &sty, tools.ViewToolName, "package main")
		_ = item.Render(80)
		expandable, _ := BlockExpandable(item)
		require.False(t, expandable, "a card whose output fits cannot expand")

		setTestHovered(item, true)
		out := ansi.Strip(item.Render(80))
		require.NotContains(t, out, "click to expand")
		require.NotContains(t, out, "click to collapse")

		setTestHovered(item, false)
		setTestFocused(item, true)
		out = ansi.Strip(item.Render(80))
		require.NotContains(t, out, "enter to expand")
		require.NotContains(t, out, "enter to collapse")

		require.False(t, item.(Expandable).ToggleExpanded(),
			"toggling a short card must be a no-op")
	})

	t.Run("truncated card expands and advertises collapse", func(t *testing.T) {
		t.Parallel()

		item := expandTestTool(t, &sty, tools.ViewToolName, strings.Repeat("line\n", 20))
		_ = item.Render(80)
		expandable, expanded := BlockExpandable(item)
		require.True(t, expandable)
		require.False(t, expanded)

		setTestHovered(item, true)
		require.Contains(t, ansi.Strip(item.Render(80)), "click to expand")

		setTestHovered(item, false)
		setTestFocused(item, true)
		require.Contains(t, ansi.Strip(item.Render(80)), "enter to expand")

		require.True(t, item.(Expandable).ToggleExpanded())
		_ = item.Render(80)
		out := ansi.Strip(item.Render(80))
		require.Contains(t, out, "enter to collapse")
		require.NotContains(t, out, "enter to expand")
	})
}

// TestAutoExpandedErrorCardAdvertisesCollapse guards the error case: the
// card opens by policy, so its hint and menu action must say Collapse even
// when the expanded output no longer truncates.
func TestAutoExpandedErrorCardAdvertisesCollapse(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewToolMessageItem(&sty, "msg-err", message.ToolCall{
		ID:       "tool-err",
		Name:     tools.BashToolName,
		Input:    `{"command":"false"}`,
		Finished: true,
	}, nil, false, "/tmp")
	item.SetResult(&message.ToolResult{
		ToolCallID: "tool-err",
		Name:       tools.BashToolName,
		Content:    "boom",
		IsError:    true,
	})
	_ = item.Render(80)
	expandable, expanded := BlockExpandable(item)
	require.True(t, expandable)
	require.True(t, expanded, "a failed call auto-expands")

	setTestHovered(item, true)
	out := ansi.Strip(item.Render(80))
	require.Contains(t, out, "click to collapse")
	require.NotContains(t, out, "click to expand")

	setTestHovered(item, false)
	setTestFocused(item, true)
	require.Contains(t, ansi.Strip(item.Render(80)), "enter to collapse")
}

// TestTruncatedRenderersMarkToolCardExpandable covers the renderers that
// hide lines: plain output, syntax-highlighted code, and generic results.
func TestTruncatedRenderersMarkToolCardExpandable(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	tests := []struct {
		name string
		tool string
	}{
		{"plain output", tools.BashToolName},
		{"code output", tools.ViewToolName},
		{"generic output", "mcp_server_tool"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			short := expandTestTool(t, &sty, tt.tool, "one line")
			_ = short.Render(80)
			expandable, _ := BlockExpandable(short)
			require.False(t, expandable, "a single line fits collapsed")

			long := expandTestTool(t, &sty, tt.tool, strings.Repeat("line\n", 20))
			_ = long.Render(80)
			expandable, _ = BlockExpandable(long)
			require.True(t, expandable, "the renderer must report its truncation")
		})
	}
}
