package model

import (
	"strings"
	"testing"

	"github.com/charmbracelet/crush/internal/message"
	tools "github.com/charmbracelet/crush/internal/toolmeta"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/stretchr/testify/require"
)

// TestShortToolCardMenuAndEnterAreInert guards that a card whose output
// already fits gets no Expand row and ignores the Enter/Space toggles.
func TestShortToolCardMenuAndEnterAreInert(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.chat.SetSize(80, 40)
	item := newToolWithContent(t, u, "tool-1", "package main")
	_ = item.Render(u.chat.list.Width())
	u.chat.SetMessages(item)
	u.chat.SetSelected(0)

	actions, ok := blockMenuActions(item)
	require.True(t, ok)
	labels := menuLabels(actions)
	require.NotContains(t, labels, "Expand", "a short card has nothing to expand")
	require.NotContains(t, labels, "Collapse")

	require.False(t, u.chat.ToggleFocusedToolExpanded(),
		"Enter on a non-expandable tool card must be a no-op")
	u.chat.ToggleExpandedSelectedItem()
	_, expanded := chat.BlockExpandable(item)
	require.False(t, expanded, "the expand shortcut must be a no-op")
}

// TestTruncatedToolCardMenuAndKeyboardToggle guards that a card with hidden
// lines offers Expand, toggles, and then offers Collapse.
func TestTruncatedToolCardMenuAndKeyboardToggle(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.chat.SetSize(80, 40)
	item := newToolWithContent(t, u, "tool-1", strings.Repeat("line\n", 30))
	_ = item.Render(u.chat.list.Width())
	u.chat.SetMessages(item)
	u.chat.SetSelected(0)

	actions, ok := blockMenuActions(item)
	require.True(t, ok)
	require.Contains(t, menuLabels(actions), "Expand")

	require.True(t, u.chat.ToggleFocusedToolExpanded())
	_, expanded := chat.BlockExpandable(item)
	require.True(t, expanded)

	actions, ok = blockMenuActions(item)
	require.True(t, ok)
	require.Contains(t, menuLabels(actions), "Collapse")

	u.chat.ToggleExpandedSelectedItem()
	_, expanded = chat.BlockExpandable(item)
	require.False(t, expanded, "the expand shortcut must collapse the card")
}

// TestAutoExpandedErrorMenuOffersCollapse guards the error card's menu.
func TestAutoExpandedErrorMenuOffersCollapse(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	item := chat.NewToolMessageItem(u.com.Styles, "msg-err", message.ToolCall{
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

	actions, ok := blockMenuActions(item)
	require.True(t, ok)
	require.Contains(t, menuLabels(actions), "Collapse")
	require.NotContains(t, menuLabels(actions), "Expand")
}
