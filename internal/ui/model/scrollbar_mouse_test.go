package model

import (
	"fmt"
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/stretchr/testify/require"
)

// clickScrollbar sends a left click at a point inside the chat scrollbar.
func clickScrollbar(u *UI, p image.Point) {
	u.Update(tea.MouseClickMsg(tea.Mouse{X: p.X, Y: p.Y, Button: tea.MouseLeft}))
}

// dragScrollbar sends one motion event to a captured chat scrollbar drag.
func dragScrollbar(u *UI, p image.Point) {
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: p.X, Y: p.Y}))
}

func TestChatScrollbarTrackClickPages(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.chat.ScrollToBottom()
	u.View()

	area := u.chat.ScrollbarArea()
	require.False(t, area.Empty(), "an overflowing transcript must paint a scrollbar")
	geo := u.chat.scrollbarGeo
	require.True(t, geo.Visible())
	require.Greater(t, geo.ThumbTop, 0, "at the bottom the thumb sits below the top track")

	before := u.chat.Offset()
	selected := u.chat.Selected()
	clickScrollbar(u, image.Pt(area.Min.X, area.Min.Y))

	require.Less(t, u.chat.Offset(), before, "clicking above the thumb must page up")
	require.False(t, u.chat.IsDragging(), "a scrollbar click must not start a selection drag")
	require.False(t, u.chat.HasHighlight(), "a scrollbar click must not select text")
	require.Equal(t, selected, u.chat.Selected(), "a scrollbar click must not select an item")
}

func TestChatScrollbarThumbDragScrollsAndReleaseEnds(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.chat.ScrollToTop()
	u.chat.ScrollBy(40)
	u.View()

	area := u.chat.ScrollbarArea()
	geo := u.chat.scrollbarGeo
	require.True(t, geo.Visible())
	require.Greater(t, geo.ThumbSize, 0)

	before := u.chat.Offset()
	thumb := image.Pt(area.Min.X, area.Min.Y+geo.ThumbTop+geo.ThumbSize/2)
	clickScrollbar(u, thumb)
	require.True(t, u.chat.scrollbarDragging, "pressing the thumb must start a drag")

	dragScrollbar(u, image.Pt(area.Min.X, area.Min.Y+geo.Height-1))
	after := u.chat.Offset()
	require.Greater(t, after, before, "dragging the thumb down must scroll the transcript")
	require.False(t, u.chat.HasHighlight(), "a thumb drag must not select text")

	// Releasing outside the bar still ends the captured drag.
	u.Update(tea.MouseReleaseMsg(tea.Mouse{X: area.Min.X - 10, Y: 0, Button: tea.MouseLeft}))
	require.False(t, u.chat.scrollbarDragging)
	require.False(t, u.chat.IsDragging())
	require.Equal(t, after, u.chat.Offset(), "release must not snap the scroll position")
}

func TestChatScrollbarHoverAndWheel(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.mouseHover = true
	u.chat.ScrollToTop()
	u.View()

	area := u.chat.ScrollbarArea()
	geo := u.chat.scrollbarGeo
	require.True(t, geo.Visible())

	thumb := image.Pt(area.Min.X, area.Min.Y+geo.ThumbTop+geo.ThumbSize/2)
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: thumb.X, Y: thumb.Y}))
	require.Equal(t, "chat-scrollbar", u.router().Hovered())
	require.True(t, u.chat.scrollbarHovered, "hovering must raise the thumb affordance")

	// Moving back into the list leaves the scrollbar hover.
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: area.Min.X - 2, Y: thumb.Y}))
	require.False(t, u.chat.scrollbarHovered)

	// The wheel over the bar still scrolls the transcript through the
	// legacy path, as it did before the bar became a pointer target.
	before := u.chat.Offset()
	u.Update(common.CoalescedWheelMsg{
		Mouse:  tea.Mouse{X: area.Min.X, Y: area.Min.Y + 1},
		DeltaY: 2,
	})
	require.Greater(t, u.chat.Offset(), before, "the wheel over the scrollbar must scroll the chat")
}

// newSidebarScrollTestUI builds a chat UI whose sidebar overflows, with the
// sidebar focused so its scrollbar is always painted.
func newSidebarScrollTestUI(t *testing.T) *UI {
	t.Helper()

	u := newFrameTestUI(t)
	u.session = &session.Session{ID: "s1", Title: "Sidebar scroll test"}
	u.sessionFiles = make([]SessionFile, 40)
	for i := range u.sessionFiles {
		u.sessionFiles[i] = SessionFile{Path: fmt.Sprintf("/tmp/file%02d.go", i)}
	}
	u.focus = uiFocusSidebar
	u.updateLayoutAndSize()
	u.View()
	return u
}

func TestSidebarScrollbarTrackClickPages(t *testing.T) {
	t.Parallel()

	u := newSidebarScrollTestUI(t)
	area := u.sidebarScrollbarArea
	require.False(t, area.Empty(), "an overflowing sidebar must paint a scrollbar")
	geo := u.sidebarScrollbarGeo
	require.True(t, geo.Visible())

	u.Update(tea.MouseClickMsg(tea.Mouse{X: area.Min.X, Y: area.Min.Y + geo.Height - 1, Button: tea.MouseLeft}))

	require.Greater(t, u.sidebarOffset, 0, "clicking below the thumb must page down")
	require.Zero(t, u.sidebarHoverFile, "a scrollbar click must not activate a file row")
}

func TestSidebarScrollbarThumbDragAndRelease(t *testing.T) {
	t.Parallel()

	u := newSidebarScrollTestUI(t)
	area := u.sidebarScrollbarArea
	geo := u.sidebarScrollbarGeo
	require.True(t, geo.Visible())

	// Page down first so the thumb is away from the top.
	u.Update(tea.MouseClickMsg(tea.Mouse{X: area.Min.X, Y: area.Min.Y + geo.Height - 1, Button: tea.MouseLeft}))
	require.Greater(t, u.sidebarOffset, 0)
	u.View()

	area = u.sidebarScrollbarArea
	geo = u.sidebarScrollbarGeo
	before := u.sidebarOffset
	thumb := image.Pt(area.Min.X, area.Min.Y+geo.ThumbTop+geo.ThumbSize/2)

	u.Update(tea.MouseClickMsg(tea.Mouse{X: thumb.X, Y: thumb.Y, Button: tea.MouseLeft}))
	require.True(t, u.sidebarScrollbarDragging)

	u.Update(tea.MouseMotionMsg(tea.Mouse{X: area.Min.X, Y: area.Min.Y}))
	require.Less(t, u.sidebarOffset, before, "dragging the thumb to the top must scroll up")

	u.Update(tea.MouseReleaseMsg(tea.Mouse{X: area.Min.X - 5, Y: 0, Button: tea.MouseLeft}))
	require.False(t, u.sidebarScrollbarDragging, "releasing outside the bar must end the drag")
}

func TestSidebarScrollbarHover(t *testing.T) {
	t.Parallel()

	u := newSidebarScrollTestUI(t)
	u.mouseHover = true
	area := u.sidebarScrollbarArea
	geo := u.sidebarScrollbarGeo
	require.True(t, geo.Visible())

	thumb := image.Pt(area.Min.X, area.Min.Y+geo.ThumbTop+geo.ThumbSize/2)
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: thumb.X, Y: thumb.Y}))
	require.Equal(t, "sidebar-scrollbar", u.router().Hovered())
	require.True(t, u.sidebarScrollbarHovered)

	u.Update(tea.MouseMotionMsg(tea.Mouse{X: u.layout.main.Min.X + 2, Y: thumb.Y}))
	require.False(t, u.sidebarScrollbarHovered)
}
