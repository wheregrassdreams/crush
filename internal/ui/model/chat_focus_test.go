package model

import (
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/stretchr/testify/require"
)

// focusTestItem builds one focusable one-line message.
func focusTestItem(id string) *focusableTestItem {
	return &focusableTestItem{testMessageItem: testMessageItem{id: id, text: id}}
}

func focusTestItems(n int) []*focusableTestItem {
	items := make([]*focusableTestItem, n)
	for i := range items {
		items[i] = focusTestItem(string(rune('a' + i)))
	}
	return items
}

// TestChatFocusMessageSkipsGaps moves the cursor across a non-focusable
// separator item.
func TestChatFocusMessageSkipsGaps(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.chat.SetSize(80, 40)
	first, second := focusTestItem("a"), focusTestItem("b")
	separator := testMessageItem{id: "info", text: "info"}
	u.chat.SetMessages(first, separator, second)
	u.chat.SetSelected(0)

	require.True(t, u.chat.FocusMessage(1))
	require.Equal(t, 2, u.chat.Selected(), "non-focusable items must be skipped")
	require.Equal(t, "b", u.chat.list.ItemAt(2).(interface{ ID() string }).ID())

	require.True(t, u.chat.FocusMessage(-1))
	require.Equal(t, 0, u.chat.Selected())
}

// TestChatFocusClampsAtEnds checks the cursor does not wrap.
func TestChatFocusClampsAtEnds(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.chat.SetSize(80, 40)
	items := focusTestItems(3)
	u.chat.SetMessages(items[0], items[1], items[2])

	u.chat.SetSelected(0)
	require.False(t, u.chat.FocusMessage(-1))
	require.Equal(t, 0, u.chat.Selected())

	u.chat.SetSelected(2)
	require.False(t, u.chat.FocusMessage(1))
	require.Equal(t, 2, u.chat.Selected())
}

// TestChatFocusScrollsIntoView moves through a long transcript and checks the
// focused message becomes visible; focusing the last message re-enables
// follow so a streaming tail stays on screen.
func TestChatFocusScrollsIntoView(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.chat.SetSize(60, 8)
	items := focusTestItems(40)
	msgs := make([]chat.MessageItem, len(items))
	for i, item := range items {
		msgs[i] = item
	}
	u.chat.SetMessages(msgs...)
	u.chat.ScrollToTop()
	u.chat.SetSelected(0)

	require.True(t, u.chat.FocusMessage(20))
	require.Equal(t, 20, u.chat.Selected())
	require.True(t, u.chat.SelectedItemInView(), "focused message must be scrolled into view")
	require.Positive(t, u.chat.Offset())

	// The last message focuses with follow mode re-enabled.
	u.chat.SetSelected(u.chat.Len() - 2)
	require.True(t, u.chat.FocusMessage(1))
	require.Equal(t, u.chat.Len()-1, u.chat.Selected())
	require.True(t, u.chat.Follow(), "focusing the last message must follow the streaming tail")
}

// TestChatFocusClearsOnEscAndClick covers the two dismissal paths.
func TestChatFocusClearsOnEscAndClick(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.chat.SetMessages(focusTestItem("a"), focusTestItem("b"), focusTestItem("c"))
	u.updateLayoutAndSize()
	u.chat.ScrollToTop()

	u.chat.SetSelected(0)
	u.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	require.Equal(t, -1, u.chat.Selected(), "esc must clear the message cursor")

	// A click on a message focuses that message.
	point := image.Pt(u.layout.main.Min.X+2, u.layout.main.Min.Y+2)
	u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))
	require.Equal(t, 1, u.chat.Selected(), "clicking a message must focus it")

	// A click on empty space clears it again.
	u.Update(tea.MouseClickMsg(tea.Mouse{
		X:      u.layout.main.Min.X + 2,
		Y:      u.layout.main.Max.Y - 1,
		Button: tea.MouseLeft,
	}))
	require.Equal(t, -1, u.chat.Selected())
}

// TestChatEnterTogglesFocusedToolCard exercises the Enter path on a focused
// tool card and the no-op on other items.
func TestChatEnterTogglesFocusedToolCard(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.chat.SetSize(80, 40)
	content := ""
	for i := 0; i < 30; i++ {
		content += "line\n"
	}
	tool := newToolWithContent(t, u, "tool-1", content)
	plain := focusTestItem("plain")
	u.chat.SetMessages(tool, plain)
	u.chat.SetSelected(0)

	before := tool.Render(u.chat.list.Width())
	require.True(t, u.chat.ToggleFocusedToolExpanded())
	require.NotEqual(t, before, tool.Render(u.chat.list.Width()),
		"Enter must expand the focused tool card")

	u.chat.SetSelected(1)
	require.False(t, u.chat.ToggleFocusedToolExpanded(),
		"Enter on a non-tool message must be a no-op")
}

// TestChatClickFocusesMessage checks click-to-focus at the UI level.
func TestChatClickFocusesMessage(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.chat.SetMessages(focusTestItem("a"), focusTestItem("b"))
	u.updateLayoutAndSize()
	u.chat.ScrollToTop()
	u.chat.SetSelected(-1)

	point := image.Pt(u.layout.main.Min.X+2, u.layout.main.Min.Y+2)
	u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))
	require.Equal(t, 1, u.chat.Selected())
}

// TestChatHoverClearsMessageFocus checks hover wins visually: resting on a
// different tool card drops the keyboard cursor without moving it.
func TestChatHoverClearsMessageFocus(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.mouseHover = true
	first := newHoverTestTool(t, u, "tool-1", "a.go")
	second := newHoverTestTool(t, u, "tool-2", "b.go")
	u.chat.SetMessages(first, second)
	u.updateLayoutAndSize()
	u.chat.ScrollToTop()
	u.chat.SetSelected(0)

	secondRow := lipgloss.Height(first.Render(u.chat.list.Width())) + 1 // card plus list gap
	u.Update(tea.MouseMotionMsg(tea.Mouse{
		X: u.layout.main.Min.X + 2,
		Y: u.layout.main.Min.Y + secondRow,
	}))
	require.Equal(t, "tool-2", u.chat.HoverTargetID())
	require.Equal(t, -1, u.chat.Selected(), "hovering another message must clear the cursor")
}

// TestChatFocusMessageKeys checks ctrl+n/p are wired in the chat focus.
func TestChatFocusMessageKeys(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.chat.SetMessages(focusTestItem("a"), focusTestItem("b"))
	u.updateLayoutAndSize()
	u.chat.ScrollToTop()
	u.chat.SetSelected(0)

	u.Update(tea.KeyPressMsg{Code: 'n', Mod: tea.ModCtrl})
	require.Equal(t, 1, u.chat.Selected())
	u.Update(tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
	require.Equal(t, 0, u.chat.Selected())
}

// newToolWithContent builds a finished tool card whose result is long enough
// that expanding it changes the rendered output.
func newToolWithContent(t *testing.T, u *UI, id, content string) chat.ToolMessageItem {
	t.Helper()
	item := chat.NewToolMessageItem(
		u.com.Styles,
		"msg-"+id,
		message.ToolCall{
			ID:       id,
			Name:     "view",
			Input:    `{"file_path":"a.go"}`,
			Finished: true,
		},
		&message.ToolResult{ToolCallID: id, Name: "view", Content: content},
		false,
		"/tmp",
	)
	return item
}

// TestChatNonLeftClickDoesNotSelect guards the transcript's button filter: a
// right or middle click must not start a text selection or expansion.
func TestChatNonLeftClickDoesNotSelect(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.chat.SetMessages(focusTestItem("a"), focusTestItem("b"))
	u.updateLayoutAndSize()
	u.chat.ScrollToTop()

	point := image.Pt(u.layout.main.Min.X+2, u.layout.main.Min.Y+2)
	u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseRight}))
	require.Equal(t, -1, u.chat.Selected(), "a right click must not select a message")
	require.False(t, u.chat.IsDragging(), "a right click must not start a selection drag")
}

// TestChatDragAtTopEdgeAutoScrolls checks the drag edge test uses chat-local
// rows. The chat starts below the header, so comparing screen Y with the
// chat height made the top edge unreachable outside compact mode.
func TestChatDragAtTopEdgeAutoScrolls(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.updateLayoutAndSize()
	require.Greater(t, u.layout.main.Min.Y, 0, "the chat must not start at screen row 0")

	u.chat.ScrollToBottom()
	u.chat.ScrollBy(-20)
	beforeIdx, beforeLine := u.chat.list.ScrollPosition()

	// Find a visible, selectable row instead of assuming the first rows
	// are not a list gap or a partial item.
	localY := -1
	for y := range u.chat.Height() {
		if idx, _ := u.chat.list.ItemIndexAtPosition(2, y); idx >= 0 && u.chat.isSelectable(idx) {
			localY = y
			break
		}
	}
	require.GreaterOrEqual(t, localY, 0, "the transcript must show a selectable row")

	point := image.Pt(u.layout.main.Min.X+2, u.layout.main.Min.Y+localY)
	u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))
	require.True(t, u.chat.IsDragging(), "the click must start a selection drag")

	u.Update(tea.MouseMotionMsg(tea.Mouse{X: point.X, Y: u.layout.main.Min.Y}))
	afterIdx, afterLine := u.chat.list.ScrollPosition()
	require.True(t,
		afterIdx < beforeIdx || (afterIdx == beforeIdx && afterLine < beforeLine),
		"dragging to the chat's top row must scroll up, got %v -> %v",
		[2]int{beforeIdx, beforeLine}, [2]int{afterIdx, afterLine})
}
