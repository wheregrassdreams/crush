package dialog

import (
	"fmt"
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/styles"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

// newScrollbarSessionsDialog builds a sessions picker long enough to show a
// scrollbar.
func newScrollbarSessionsDialog(t *testing.T) *Session {
	t.Helper()

	sessions := make([]session.Session, 40)
	for i := range sessions {
		sessions[i] = session.Session{
			ID:    fmt.Sprintf("s%02d", i),
			Title: fmt.Sprintf("Session %02d", i),
		}
	}
	return newSessionMouseDialog(t, sessions, "s00")
}

func TestSessionScrollbarTrackClickPages(t *testing.T) {
	t.Parallel()

	dialog := newScrollbarSessionsDialog(t)
	scr := uv.NewScreenBuffer(80, 30)
	dialog.Draw(scr, image.Rect(0, 0, 80, 30))

	area := dialog.sessionListArea()
	bar := dialog.scrollbar.ScrollbarRect(area)
	require.False(t, bar.Empty(), "an overflowing session list must paint a scrollbar")
	require.True(t, dialog.scrollbar.geo.Visible())

	selected := dialog.selectedSessionItem().ID()
	require.Zero(t, dialog.list.Offset())

	dialog.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X:      bar.Min.X,
		Y:      bar.Max.Y - 1,
		Button: tea.MouseLeft,
	}))

	require.Greater(t, dialog.list.Offset(), 0, "clicking below the thumb must page down")
	require.Equal(t, selected, dialog.selectedSessionItem().ID(),
		"a scrollbar click must not move the row selection")
}

func TestSessionScrollbarThumbDragAndRelease(t *testing.T) {
	t.Parallel()

	dialog := newScrollbarSessionsDialog(t)
	scr := uv.NewScreenBuffer(80, 30)
	dialog.Draw(scr, image.Rect(0, 0, 80, 30))

	area := dialog.sessionListArea()
	bar := dialog.scrollbar.ScrollbarRect(area)
	dialog.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X:      bar.Min.X,
		Y:      bar.Max.Y - 1,
		Button: tea.MouseLeft,
	}))
	require.Greater(t, dialog.list.Offset(), 0)

	// Redraw so drag mapping uses the current thumb geometry.
	dialog.Draw(scr, image.Rect(0, 0, 80, 30))
	geo := dialog.scrollbar.geo
	before := dialog.list.Offset()
	thumb := image.Pt(bar.Min.X, area.Min.Y+geo.ThumbTop+geo.ThumbSize/2)

	dialog.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X:      thumb.X,
		Y:      thumb.Y,
		Button: tea.MouseLeft,
	}))
	require.True(t, dialog.scrollbar.dragging, "pressing the thumb must start a drag")

	dialog.HandleMsg(tea.MouseMotionMsg(tea.Mouse{X: bar.Min.X, Y: area.Min.Y}))
	require.Less(t, dialog.list.Offset(), before, "dragging the thumb up must scroll up")

	dialog.HandleMsg(tea.MouseReleaseMsg(tea.Mouse{X: bar.Min.X - 10, Y: 0}))
	require.False(t, dialog.scrollbar.dragging, "release outside the bar must end the drag")
}

func TestSessionScrollbarHover(t *testing.T) {
	t.Parallel()

	dialog := newScrollbarSessionsDialog(t)
	scr := uv.NewScreenBuffer(80, 30)
	dialog.Draw(scr, image.Rect(0, 0, 80, 30))

	area := dialog.sessionListArea()
	bar := dialog.scrollbar.ScrollbarRect(area)
	geo := dialog.scrollbar.geo

	dialog.HandleMsg(tea.MouseMotionMsg(tea.Mouse{
		X: bar.Min.X,
		Y: area.Min.Y + geo.ThumbTop + geo.ThumbSize/2,
	}))
	require.True(t, dialog.scrollbar.hovered, "hovering the bar must raise its affordance")
	require.Nil(t, dialog.list.HoverItem(), "the bar is not a list row")

	dialog.HandleMsg(tea.MouseMotionMsg(tea.Mouse{X: area.Min.X + 2, Y: area.Min.Y}))
	require.False(t, dialog.scrollbar.hovered)
}

// sessionScrollbarThumbCell paints the sessions dialog and returns the cell
// in the middle row of its scrollbar thumb.
func sessionScrollbarThumbCell(t *testing.T, dialog *Session) *uv.Cell {
	t.Helper()

	scr := uv.NewScreenBuffer(80, 30)
	dialog.Draw(scr, image.Rect(0, 0, 80, 30))
	area := dialog.sessionListArea()
	bar := dialog.scrollbar.ScrollbarRect(area)
	require.False(t, bar.Empty())
	geo := dialog.scrollbar.geo
	cell := scr.CellAt(bar.Min.X, area.Min.Y+geo.ThumbTop+geo.ThumbSize/2)
	require.NotNil(t, cell)
	return cell
}

func TestSessionScrollbarDragGlyph(t *testing.T) {
	t.Parallel()

	dialog := newScrollbarSessionsDialog(t)
	dialog.Draw(uv.NewScreenBuffer(80, 30), image.Rect(0, 0, 80, 30))
	area := dialog.sessionListArea()
	bar := dialog.scrollbar.ScrollbarRect(area)
	geo := dialog.scrollbar.geo
	thumb := image.Pt(bar.Min.X, area.Min.Y+geo.ThumbTop+geo.ThumbSize/2)

	idle := sessionScrollbarThumbCell(t, dialog)
	require.Equal(t, styles.ScrollbarThumb, idle.Content,
		"the resting thumb is a thin centre line")
	require.Equal(t, "┃", idle.Content)
	require.Equal(t, 1, idle.Width)

	dialog.HandleMsg(tea.MouseMotionMsg(tea.Mouse{X: thumb.X, Y: thumb.Y}))
	require.True(t, dialog.scrollbar.hovered)
	hover := sessionScrollbarThumbCell(t, dialog)
	require.Equal(t, styles.ScrollbarThumbHover, hover.Content,
		"hovering fills the thumb cell with a full block")
	require.Equal(t, "█", hover.Content)
	require.NotEqual(t, idle.Content, hover.Content)
	require.Equal(t, idle.Style.Fg, hover.Style.Fg,
		"hovering must keep the idle thumb colour")
	require.Equal(t, 1, hover.Width)

	dialog.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X:      thumb.X,
		Y:      thumb.Y,
		Button: tea.MouseLeft,
	}))
	require.True(t, dialog.scrollbar.dragging)
	drag := sessionScrollbarThumbCell(t, dialog)
	require.Equal(t, hover.Content, drag.Content,
		"dragging keeps the hover glyph")
	require.Equal(t, hover.Style, drag.Style,
		"dragging keeps the hover thumb colour")
	require.Equal(t, 1, drag.Width)

	dialog.HandleMsg(tea.MouseReleaseMsg(tea.Mouse{X: bar.Min.X - 10, Y: 0}))
	require.False(t, dialog.scrollbar.dragging)
	released := sessionScrollbarThumbCell(t, dialog)
	require.Equal(t, hover.Content, released.Content,
		"release reverts to the hover glyph while the pointer stays on the bar")
	require.Equal(t, hover.Style, released.Style)
}
