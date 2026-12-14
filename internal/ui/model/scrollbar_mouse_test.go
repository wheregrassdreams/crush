package model

import (
	"fmt"
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/completions"
	"github.com/charmbracelet/crush/internal/ui/styles"
	uv "github.com/charmbracelet/ultraviolet"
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

// chatScrollbarThumbCell paints the chat's scrollbar and returns the cell in
// the middle row of the thumb.
func chatScrollbarThumbCell(t *testing.T, u *UI) *uv.Cell {
	t.Helper()

	scr := uv.NewScreenBuffer(u.width, u.height)
	u.chat.Draw(scr, u.layout.main)
	area := u.chat.ScrollbarArea()
	geo := u.chat.scrollbarGeo
	require.True(t, geo.Visible())
	cell := scr.CellAt(area.Min.X, area.Min.Y+geo.ThumbTop+geo.ThumbSize/2)
	require.NotNil(t, cell)
	return cell
}

func TestChatScrollbarDragGlyph(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.mouseHover = true
	u.chat.ScrollToTop()
	u.chat.ScrollBy(40)
	u.View()

	area := u.chat.ScrollbarArea()
	geo := u.chat.scrollbarGeo
	thumb := image.Pt(area.Min.X, area.Min.Y+geo.ThumbTop+geo.ThumbSize/2)

	idle := chatScrollbarThumbCell(t, u)
	require.Equal(t, styles.ScrollbarThumb, idle.Content,
		"the resting thumb is a thin centre line")
	require.Equal(t, 1, idle.Width)

	u.Update(tea.MouseMotionMsg(tea.Mouse{X: thumb.X, Y: thumb.Y}))
	require.True(t, u.chat.scrollbarHovered)
	hover := chatScrollbarThumbCell(t, u)
	require.Equal(t, styles.ScrollbarThumbHover, hover.Content,
		"hovering fills the thumb cell without moving it")
	require.NotEqual(t, idle.Content, hover.Content)
	require.Equal(t, idle.Style.Fg, hover.Style.Fg,
		"hovering must keep the idle thumb colour")
	require.Equal(t, 1, hover.Width)

	clickScrollbar(u, thumb)
	require.True(t, u.chat.scrollbarDragging)
	drag := chatScrollbarThumbCell(t, u)
	require.Equal(t, hover.Content, drag.Content,
		"dragging keeps the hover glyph")
	require.Equal(t, hover.Style, drag.Style,
		"dragging keeps the hover thumb colour")
	require.Equal(t, 1, drag.Width)

	u.Update(tea.MouseReleaseMsg(tea.Mouse{X: area.Min.X - 10, Y: 0, Button: tea.MouseLeft}))
	require.False(t, u.chat.scrollbarDragging)
	released := chatScrollbarThumbCell(t, u)
	require.Equal(t, hover.Content, released.Content,
		"release reverts to the hover glyph while the pointer stays on the bar")
	require.Equal(t, hover.Style, released.Style)
}

// sidebarScrollbarThumbCell paints the sidebar and returns the cell in the
// middle row of its scrollbar thumb.
func sidebarScrollbarThumbCell(t *testing.T, u *UI) *uv.Cell {
	t.Helper()

	scr := uv.NewScreenBuffer(u.width, u.height)
	u.drawSidebar(scr, u.layout.sidebar)
	area := u.sidebarScrollbarArea
	geo := u.sidebarScrollbarGeo
	require.True(t, geo.Visible())
	cell := scr.CellAt(area.Min.X, area.Min.Y+geo.ThumbTop+geo.ThumbSize/2)
	require.NotNil(t, cell)
	return cell
}

func TestSidebarScrollbarDragGlyph(t *testing.T) {
	t.Parallel()

	u := newSidebarScrollTestUI(t)
	u.mouseHover = true
	area := u.sidebarScrollbarArea
	geo := u.sidebarScrollbarGeo
	thumb := image.Pt(area.Min.X, area.Min.Y+geo.ThumbTop+geo.ThumbSize/2)

	idle := sidebarScrollbarThumbCell(t, u)
	require.Equal(t, styles.ScrollbarThumb, idle.Content)
	require.Equal(t, 1, idle.Width)

	u.Update(tea.MouseMotionMsg(tea.Mouse{X: thumb.X, Y: thumb.Y}))
	require.True(t, u.sidebarScrollbarHovered)
	hover := sidebarScrollbarThumbCell(t, u)
	require.Equal(t, styles.ScrollbarThumbHover, hover.Content)
	require.NotEqual(t, idle.Content, hover.Content,
		"hovering must fill the thumb cell")
	require.Equal(t, idle.Style.Fg, hover.Style.Fg,
		"hovering must keep the idle thumb colour")
	require.Equal(t, 1, hover.Width)

	u.Update(tea.MouseClickMsg(tea.Mouse{X: thumb.X, Y: thumb.Y, Button: tea.MouseLeft}))
	require.True(t, u.sidebarScrollbarDragging)
	drag := sidebarScrollbarThumbCell(t, u)
	require.Equal(t, hover.Content, drag.Content,
		"dragging keeps the hover glyph")
	require.Equal(t, hover.Style, drag.Style,
		"dragging keeps the hover thumb colour")
	require.Equal(t, 1, drag.Width)

	u.Update(tea.MouseReleaseMsg(tea.Mouse{X: area.Min.X - 5, Y: 0, Button: tea.MouseLeft}))
	require.False(t, u.sidebarScrollbarDragging)
	released := sidebarScrollbarThumbCell(t, u)
	require.Equal(t, hover.Content, released.Content)
	require.Equal(t, hover.Style, released.Style)
}

// newCompletionsScrollTestUI builds a UI with an overflowing @ popup placed
// over the composer textarea, so a press on its scrollbar would start a text
// selection if the popup region did not claim the pointer first.
func newCompletionsScrollTestUI(t *testing.T) *UI {
	t.Helper()

	u := newFrameTestUI(t)
	u.focus = uiFocusEditor
	u.mouseHover = true
	u.textarea.SetValue("hello world")
	u.chat.SetSelected(0)
	u.updateLayoutAndSize()

	u.completions = completions.New(
		u.com.Styles.Completions.Normal,
		u.com.Styles.Completions.Focused,
		u.com.Styles.Completions.Hovered,
		u.com.Styles.Completions.Match,
	)
	u.completions.SetScrollbarStyles(u.com.Styles)
	u.completionsOpen = true
	items := make([]completions.FileCompletionValue, 20)
	for i := range items {
		items[i] = completions.FileCompletionValue{Path: fmt.Sprintf("file-%02d.go", i)}
	}
	u.completions.SetItems(items)

	// The popup height is ten rows; anchor its bottom so its first row lands
	// on the first textarea row.
	ta := u.composerTextareaRect()
	require.False(t, ta.Empty())
	u.completionsPositionStart = image.Pt(ta.Min.X, ta.Min.Y+9)
	u.View()
	require.False(t, u.completionsArea.Empty())
	return u
}

func TestCompletionsScrollbarPointerIsInteractiveAndSuppressesSelection(t *testing.T) {
	t.Parallel()

	u := newCompletionsScrollTestUI(t)
	area := u.completionsArea
	require.Equal(t, 10, area.Dy(), "the popup shows ten rows")
	barX := area.Max.X - 1
	require.True(t, image.Pt(barX, area.Min.Y).In(u.composerTextareaRect()),
		"the bar must overlap the textarea for this test to be meaningful")

	selectedChat := u.chat.Selected()
	require.Zero(t, u.completions.Offset())

	// Hovering the bar highlights it without hovering a completion row.
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: barX, Y: area.Min.Y}))
	require.Equal(t, "completions", u.router().Hovered())

	// Dragging the thumb from the top row to the bottom row scrolls to the
	// end and never starts a textarea or chat selection.
	u.Update(tea.MouseClickMsg(tea.Mouse{X: barX, Y: area.Min.Y, Button: tea.MouseLeft}))
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: barX, Y: area.Max.Y - 1}))
	require.Equal(t, 10, u.completions.Offset(), "dragging the thumb scrolls the popup")
	require.Zero(t, u.completions.Selected(), "dragging must not select a completion")
	require.False(t, u.composerMouse.dragging, "grabbing the bar must not start text selection")
	require.False(t, u.textarea.HasSelection(), "grabbing the bar must not select textarea text")
	require.False(t, u.chat.IsDragging(), "grabbing the bar must not start a chat selection")
	require.False(t, u.chat.HasHighlight())
	require.Equal(t, selectedChat, u.chat.Selected())

	u.Update(tea.MouseReleaseMsg(tea.Mouse{X: barX, Y: area.Max.Y - 1, Button: tea.MouseLeft}))
	u.View()

	// The thumb now sits at the bottom, so clicking the top row tracks
	// pages back toward the start without selecting the row there.
	u.Update(tea.MouseClickMsg(tea.Mouse{X: barX, Y: area.Min.Y, Button: tea.MouseLeft}))
	require.Zero(t, u.completions.Offset(), "clicking above the thumb pages up")
	require.Zero(t, u.completions.Selected(), "a track click must not move the selection")
	require.False(t, u.composerMouse.dragging)
	require.False(t, u.textarea.HasSelection())
	u.Update(tea.MouseReleaseMsg(tea.Mouse{X: barX, Y: area.Min.Y, Button: tea.MouseLeft}))

	// The wheel over the bar still scrolls the popup.
	u.Update(common.CoalescedWheelMsg{
		Mouse:  tea.Mouse{X: barX, Y: area.Min.Y},
		DeltaY: 2,
	})
	require.Greater(t, u.completions.Offset(), 0, "the wheel over the bar still scrolls")
	require.Zero(t, u.completions.Selected())
}
