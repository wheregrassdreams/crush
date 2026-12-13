package model

import (
	"image"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/stretchr/testify/require"
)

// newHoverTestTool builds a finished tool card for hover tests.
func newHoverTestTool(t *testing.T, u *UI, id, path string) chat.ToolMessageItem {
	t.Helper()
	now := time.Now()
	item := chat.NewToolMessageItem(
		u.com.Styles,
		"msg-"+id,
		message.ToolCall{
			ID:          id,
			Name:        "view",
			Input:       `{"file_path":"` + path + `"}`,
			Finished:    true,
			StartedAtMs: now.Add(-1500 * time.Millisecond).UnixMilli(),
		},
		&message.ToolResult{
			ToolCallID:   id,
			Name:         "view",
			Content:      "package hover",
			FinishedAtMs: now.UnixMilli(),
		},
		false,
		"/tmp",
	)
	return item
}

func lineWidth(s string) int {
	w := 0
	for line := range strings.SplitSeq(s, "\n") {
		w = max(w, lipgloss.Width(line))
	}
	return w
}

// TestChatSetHoverHitTest maps pointer cells to the item under them,
// covering inside a tool card, the gap between items, and outside the
// viewport.
func TestChatSetHoverHitTest(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	tool := newHoverTestTool(t, u, "tool-1", "internal/ui/model/ui.go")
	plain := testMessageItem{id: "plain", text: "just text"}

	u.chat.SetSize(80, 40)
	u.chat.SetMessages(tool, plain)

	width := u.chat.list.Width()
	toolHeight := lipgloss.Height(u.chat.list.ItemAt(0).Render(width))
	require.Greater(t, toolHeight, 1, "tool card must span several rows")

	// Inside the tool card.
	require.True(t, u.chat.SetHover(2, 0), "entering a tool card changes the target")
	require.Equal(t, "tool-1", u.chat.HoverTargetID())

	// The list reserves one gap row between items: it is not a card.
	gapY := toolHeight
	require.True(t, u.chat.SetHover(2, gapY), "leaving the card for a gap changes the target")
	require.Empty(t, u.chat.HoverTargetID())

	// Inside a non-hoverable message: the target stays empty.
	require.False(t, u.chat.SetHover(2, gapY+1))

	// Re-enter, then leave the viewport entirely.
	require.True(t, u.chat.SetHover(2, 0))
	require.True(t, u.chat.SetHover(2, u.chat.Height()), "moving past the viewport clears the target")
	require.Empty(t, u.chat.HoverTargetID())
}

// TestChatHoverSameItemNoRepaint asserts that moving within the same card
// reports no target change. The UI still reuses the frame for the same cell.
func TestChatHoverSameItemNoRepaint(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	tool := newHoverTestTool(t, u, "tool-1", "a.go")
	u.chat.SetSize(80, 40)
	u.chat.SetMessages(tool)

	require.True(t, u.chat.SetHover(2, 0))
	require.False(t, u.chat.SetHover(2, 0), "same cell must not report a change")
	require.False(t, u.chat.SetHover(3, 0), "another cell in the same card is still the same target")

	require.Equal(t, "tool-1", u.chat.HoverTargetID())
	require.Equal(t, image.Pt(3, 0), image.Pt(u.chat.hoverX, u.chat.hoverY),
		"hover point tracks the pointer")
}

// TestToolCardHoverRendersAccentAndHint checks the hovered card is accented,
// gains the expansion hint in its footer, and keeps its layout.
func TestToolCardHoverRendersAccentAndHint(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	item := newHoverTestTool(t, u, "tool-1", "internal/ui/model/ui.go")
	hoverable, ok := item.(chat.Hoverable)
	require.True(t, ok, "tool cards must be hoverable")

	const width = 90
	before := item.Render(width)
	require.NotContains(t, before, "click to expand")

	require.True(t, hoverable.SetHovered(true))
	require.False(t, hoverable.SetHovered(true), "repeated hover must be a no-op")

	after := item.Render(width)
	require.Contains(t, after, "click to expand")
	require.Contains(t, after, "▌", "hovered card must draw the accent border")
	require.Equal(t, lipgloss.Height(before), lipgloss.Height(after),
		"hover must not change the card height")
	require.LessOrEqual(t, lineWidth(after), width, "hover must not overflow the card width")
	require.Equal(t,
		lipgloss.Width(strings.Split(before, "\n")[0]),
		lipgloss.Width(strings.Split(after, "\n")[0]),
		"hover must keep the header width")
}

// TestHoverClearsOnLeave covers pointer motion leaving the chat viewport.
func TestHoverClearsOnLeave(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.mouseHover = true
	tool := newHoverTestTool(t, u, "tool-1", "a.go")
	u.chat.SetMessages(tool)
	u.chat.ScrollToBottom()
	u.updateLayoutAndSize()

	inside := tea.MouseMotionMsg{X: u.layout.main.Min.X + 2, Y: u.layout.main.Min.Y}
	u.Update(inside)
	require.Equal(t, "tool-1", u.chat.HoverTargetID())
	require.Contains(t, tool.Render(u.chat.list.Width()), "click to expand")

	// Moving into the editor below the chat leaves the chat viewport.
	outside := tea.MouseMotionMsg{X: u.layout.main.Min.X + 2, Y: u.layout.editor.Min.Y}
	u.Update(outside)
	require.Empty(t, u.chat.HoverTargetID(), "leaving the chat clears the hover")
	require.NotContains(t, tool.Render(u.chat.list.Width()), "click to expand")
}

// TestHoverMotionFrameReuse checks that motion within the same hover cell
// reuses the memoized frame instead of repainting.
func TestHoverMotionFrameReuse(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.mouseHover = true
	u.chat.SetMessages(newHoverTestTool(t, u, "tool-1", "a.go"))
	u.chat.ScrollToBottom()
	u.updateLayoutAndSize()

	x := u.layout.main.Min.X + 2
	y := u.layout.main.Min.Y
	u.Update(tea.MouseMotionMsg{X: x, Y: y})
	u.View()
	hits := u.frames.hits

	// Same cell: SetHover reports no change, the update is frame-only, and
	// View serves the memoized frame.
	u.lastHover = time.Time{} // bypass the motion throttle for the test
	u.Update(tea.MouseMotionMsg{X: x, Y: y})
	u.View()
	require.Equal(t, hits+1, u.frames.hits, "unchanged hover must reuse the frame")
}
