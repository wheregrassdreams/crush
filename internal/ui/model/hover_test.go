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
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// newHoverTestTool builds a finished tool card for hover tests.
func newHoverTestTool(t *testing.T, u *UI, id, path string) chat.ToolMessageItem {
	t.Helper()
	return newHoverTestToolWithOutput(t, u, id, path, "package hover")
}

// newHoverTestToolWithOutput builds a hover fixture whose result is output.
func newHoverTestToolWithOutput(t *testing.T, u *UI, id, path, output string) chat.ToolMessageItem {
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
			Content:      output,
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
	_, ok := u.chat.HoverTooltip(80)
	require.False(t, ok)
}

// TestChatHoverSameItemNoRepaint asserts that moving within the same card
// reports no target change. The UI still reuses the frame for the same cell
// and only re-renders when the cell (tooltip placement) moves.
func TestChatHoverSameItemNoRepaint(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	tool := newHoverTestTool(t, u, "tool-1", "a.go")
	u.chat.SetSize(80, 40)
	u.chat.SetMessages(tool)

	require.True(t, u.chat.SetHover(2, 0))
	require.False(t, u.chat.SetHover(2, 0), "same cell must not report a change")
	require.False(t, u.chat.SetHover(3, 0), "another cell in the same card is still the same target")

	pt, ok := u.chat.HoverPoint()
	require.True(t, ok)
	require.Equal(t, image.Pt(3, 0), pt, "hover point tracks the pointer for tooltip placement")
	require.Equal(t, "tool-1", u.chat.HoverTargetID())
}

// TestToolCardHoverRendersAccentAndHint checks the hovered card is accented,
// gains the expansion hint in its footer, and keeps its layout.
func TestToolCardHoverRendersAccentAndHint(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	// The card needs output that does not fit collapsed, otherwise the
	// expand affordance is rightly absent.
	item := newHoverTestToolWithOutput(t, u, "tool-1", "internal/ui/model/ui.go",
		strings.Repeat("line\n", 20))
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

// TestToolCardHoverInfo checks the tooltip summary reuses the call's name,
// primary parameter, and elapsed time.
func TestToolCardHoverInfo(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	item := newHoverTestTool(t, u, "tool-1", "internal/ui/model/ui.go")
	hoverable := item.(chat.Hoverable)

	info := hoverable.HoverInfo()
	require.Equal(t, "View", info.Title)
	require.Contains(t, info.Detail, "ui.go")
	require.Contains(t, info.Meta, "done")
	require.Contains(t, info.Meta, "s · done", "meta must show the elapsed time and status")
}

// TestHoverTooltipHidesOnLeaveOrKeypress covers the two dismissal paths the
// tooltip promises: the pointer leaving the viewport and any keypress.
func TestHoverTooltipHidesOnLeaveOrKeypress(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.mouseHover = true
	u.chat.SetMessages(newHoverTestTool(t, u, "tool-1", "a.go"))
	u.chat.ScrollToBottom()
	u.updateLayoutAndSize()

	inside := tea.MouseMotionMsg{X: u.layout.main.Min.X + 2, Y: u.layout.main.Min.Y}
	u.Update(inside)
	tip, ok := u.chat.HoverTooltip(u.layout.main.Dx())
	require.True(t, ok, "hovering a tool card must show a tooltip")
	require.Contains(t, ansi.Strip(tip), "View")

	// Moving into the editor below the chat leaves the chat viewport.
	outside := tea.MouseMotionMsg{X: u.layout.main.Min.X + 2, Y: u.layout.editor.Min.Y}
	u.Update(outside)
	_, ok = u.chat.HoverTooltip(u.layout.main.Dx())
	require.False(t, ok, "leaving the chat must hide the tooltip")
	_, hovered := u.chat.HoverPoint()
	require.False(t, hovered)

	// Re-enter and dismiss with a keypress.
	u.Update(inside)
	_, ok = u.chat.HoverTooltip(u.layout.main.Dx())
	require.True(t, ok)
	u.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	_, ok = u.chat.HoverTooltip(u.layout.main.Dx())
	require.False(t, ok, "any keypress must hide the tooltip")
}

// TestHoverTooltipDisabledDrawsNothing checks the feature flag keeps the
// floating tooltip off even while a tool card is hovered. The content
// builder is untouched, so re-enabling only needs to flip
// hoverTooltipEnabled back to true.
func TestHoverTooltipDisabledDrawsNothing(t *testing.T) {
	t.Parallel()
	if hoverTooltipEnabled {
		t.Skip("hover tooltip is enabled; this test covers the disabled path")
	}

	u := newFrameTestUI(t)
	u.mouseHover = true
	u.chat.SetMessages(newHoverTestTool(t, u, "tool-1", "a.go"))
	u.chat.ScrollToBottom()
	u.updateLayoutAndSize()

	inside := tea.MouseMotionMsg{X: u.layout.main.Min.X + 2, Y: u.layout.main.Min.Y}
	u.Update(inside)
	require.Equal(t, "tool-1", u.chat.HoverTargetID(),
		"the pointer must hover the tool card")
	pt, hovered := u.chat.HoverPoint()
	require.True(t, hovered, "the pointer must be over the chat viewport")

	// The tooltip content still resolves for the hovered card; only the
	// paint path is disabled.
	area := u.layout.main
	tip, ok := u.chat.HoverTooltip(area.Dx())
	require.True(t, ok, "tooltip content must remain available at the unit level")
	require.Contains(t, ansi.Strip(tip), "View")

	// The draw path is a no-op on an empty screen: if the flag failed to
	// short-circuit, the box would paint into this buffer.
	scr := uv.NewScreenBuffer(area.Dx(), area.Dy())
	blank := scr.Render()
	u.drawHoverTooltip(scr, image.Rect(0, 0, area.Dx(), area.Dy()))
	require.Equal(t, blank, scr.Render(),
		"the disabled tooltip must not paint any cell")

	// View runs the same path; the tooltip's rounded top-left corner
	// must not appear where it would have been placed.
	w, h := lipgloss.Width(tip), lipgloss.Height(tip)
	origin := tooltipOrigin(image.Pt(area.Min.X+pt.X, area.Min.Y+pt.Y), w, h, area)
	lines := strings.Split(ansi.Strip(u.View().Content), "\n")
	require.Greater(t, len(lines), origin.Y)
	if row := []rune(lines[origin.Y]); origin.X < len(row) {
		require.NotEqual(t, "╭", string(row[origin.X]),
			"View must not paint the tooltip's top-left corner")
	}
}

// TestHoverAccentSurvivesDisabledTooltip checks that turning the floating
// tooltip off leaves the hover affordances intact: motion tracking is still
// requested and the hovered tool card still draws its accent and hint.
func TestHoverAccentSurvivesDisabledTooltip(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.mouseHover = true
	// The card needs output that does not fit collapsed, otherwise the
	// expand hint is rightly absent.
	item := newHoverTestToolWithOutput(t, u, "tool-1", "a.go", strings.Repeat("line\n", 20))
	u.chat.SetMessages(item)
	u.chat.ScrollToBottom()
	u.updateLayoutAndSize()

	require.True(t, u.mouseHover, "mouse hover must stay enabled")
	require.True(t, u.wantsChatHover(),
		"motion reporting must stay on for hover affordances")

	inside := tea.MouseMotionMsg{X: u.layout.main.Min.X + 2, Y: u.layout.main.Min.Y}
	u.Update(inside)
	require.Equal(t, "tool-1", u.chat.HoverTargetID())

	rendered := item.Render(u.chat.list.Width())
	require.Contains(t, rendered, "▌", "the hovered card must still draw the accent")
	require.Contains(t, rendered, "click to expand",
		"the hovered card must still show its expansion hint")
}

// TestHoverMotionFrameReuse checks the two halves of the repaint contract:
// an unchanged hover cell reuses the memoized frame, while a new cell
// repaints so the tooltip follows the pointer.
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

	// New cell in the same card: no target change, but the tooltip moves,
	// so the frame key changes and the frame is rendered again.
	misses := u.frames.misses
	u.lastHover = time.Time{}
	u.Update(tea.MouseMotionMsg{X: x + 1, Y: y})
	u.View()
	require.Equal(t, hits+1, u.frames.hits, "a moved tooltip must not reuse the old frame")
	require.Equal(t, misses+1, u.frames.misses)
}

// TestTooltipOriginClampedToEdges checks placement near the right and bottom
// edges, and that a tooltip is never placed outside the viewport.
func TestTooltipOriginClampedToEdges(t *testing.T) {
	t.Parallel()

	area := image.Rect(5, 3, 45, 23) // 40x20 viewport
	const w, h = 20, 5

	tests := []struct {
		name   string
		cursor image.Point
		want   image.Point
	}{
		{name: "below right of cursor", cursor: image.Pt(10, 6), want: image.Pt(11, 7)},
		{name: "clamped at right edge", cursor: image.Pt(44, 6), want: image.Pt(25, 7)},
		{name: "clamped at bottom edge", cursor: image.Pt(10, 22), want: image.Pt(11, 18)},
		{name: "clamped at both edges", cursor: image.Pt(44, 22), want: image.Pt(25, 18)},
		{name: "before top left corner", cursor: image.Pt(-10, -10), want: image.Pt(5, 3)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := tooltipOrigin(tt.cursor, w, h, area)
			require.Equal(t, tt.want, got)

			// A box that fits must stay inside the frame.
			require.GreaterOrEqual(t, got.X, area.Min.X)
			require.GreaterOrEqual(t, got.Y, area.Min.Y)
			require.LessOrEqual(t, got.X+w, area.Max.X)
			require.LessOrEqual(t, got.Y+h, area.Max.Y)
		})
	}

	// A box larger than the viewport cannot fit; it is pinned to the
	// top-left corner instead of running off the frame.
	require.Equal(t, image.Pt(5, 3), tooltipOrigin(image.Pt(30, 15), 100, 30, area))
}

// TestChatHoverMessageCards checks the transcript's own message cards, not
// just tool cards, become hover targets. They draw an accent but no tooltip.
func TestChatHoverMessageCards(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	user := chat.NewUserMessageItem(u.com.Styles, &message.Message{
		ID:    "user-1",
		Role:  message.User,
		Parts: []message.ContentPart{message.TextContent{Text: "hello"}},
	}, nil)
	assistant := chat.NewAssistantMessageItem(u.com.Styles, &message.Message{
		ID:    "assistant-1",
		Role:  message.Assistant,
		Parts: []message.ContentPart{message.TextContent{Text: "hello back"}},
	})

	u.chat.SetSize(80, 40)
	u.chat.SetMessages(user, assistant)

	require.True(t, u.chat.SetHover(2, 0), "entering a message card changes the target")
	require.Equal(t, "user-1", u.chat.HoverTargetID())

	_, ok := u.chat.HoverTooltip(80)
	require.False(t, ok, "message cards use the accent, not a tooltip")

	// Move onto the assistant card.
	require.True(t, u.chat.SetHover(2, 2))
	require.Equal(t, "assistant-1", u.chat.HoverTargetID())

	// Leaving the transcript clears the target.
	require.True(t, u.chat.SetHover(2, u.chat.Height()))
	require.Empty(t, u.chat.HoverTargetID())
}
