package model

import (
	"fmt"
	"image"
	"strings"
	"testing"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

// newComposerMouseTestUI builds a composer with the given value and the
// router regions a painted frame would publish.
func newComposerMouseTestUI(t *testing.T, value string) *UI {
	t.Helper()

	u := newSelectionTestUI()
	u.textarea.SetValue(value)
	u.updateLayoutAndSize()
	u.registerMouseRegions(image.Rect(0, 0, u.width, u.height))
	return u
}

// composerCellAt maps a textarea buffer position to the screen cell whose
// click lands there.
func composerCellAt(t *testing.T, u *UI, pos textarea.Position) image.Point {
	t.Helper()

	local, ok := u.textareaPointAt(pos)
	require.True(t, ok, "buffer position %v must map to a visible cell", pos)
	return u.composerTextareaRect().Min.Add(local)
}

// composerClick sends a press and release at a screen cell.
func composerClick(u *UI, p image.Point) {
	u.Update(tea.MouseClickMsg(tea.Mouse{X: p.X, Y: p.Y, Button: uv.MouseLeft}))
	u.Update(tea.MouseReleaseMsg(tea.Mouse{X: p.X, Y: p.Y, Button: uv.MouseLeft}))
}

func TestComposerDoubleClickSelectsWord(t *testing.T) {
	t.Parallel()

	u := newComposerMouseTestUI(t, "hello world")
	cell := composerCellAt(t, u, textarea.Position{Row: 0, Col: 3})

	composerClick(u, cell)
	require.False(t, u.textarea.HasSelection(), "one click must only place the caret")

	// The second click arrives inside the double-click window and selects
	// the word under the pointer instead of extending the first click.
	composerClick(u, cell)
	require.Equal(t, "hello", u.textarea.SelectedText())
	require.False(t, u.composerMouse.dragging,
		"a double click must not arm a free drag selection")

	// A wobble after the double click must not replace the word with an
	// arbitrary drag range.
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: cell.X + 6, Y: cell.Y, Button: uv.MouseLeft}))
	u.Update(tea.MouseReleaseMsg(tea.Mouse{X: cell.X + 6, Y: cell.Y, Button: uv.MouseLeft}))
	require.Equal(t, "hello", u.textarea.SelectedText())
}

func TestComposerTripleClickSelectsLine(t *testing.T) {
	t.Parallel()

	u := newComposerMouseTestUI(t, "hello world\nsecond line")
	cell := composerCellAt(t, u, textarea.Position{Row: 0, Col: 3})

	composerClick(u, cell)
	composerClick(u, cell)
	composerClick(u, cell)

	// The editor-appropriate unit is the logical line, so the selection
	// stops at the newline rather than covering the following line.
	require.Equal(t, "hello world", u.textarea.SelectedText())
	require.Zero(t, u.composerMouse.count, "a triple click must reset the run")
}

func TestComposerClickPositionsCaret(t *testing.T) {
	t.Parallel()

	u := newComposerMouseTestUI(t, "hello world")
	cell := composerCellAt(t, u, textarea.Position{Row: 0, Col: 7})

	composerClick(u, cell)

	require.False(t, u.textarea.HasSelection())
	require.Equal(t, 0, u.textarea.Line())
	require.Equal(t, 7, u.textarea.Column())
}

func TestComposerDragSelectionStillWorks(t *testing.T) {
	t.Parallel()

	u := newComposerMouseTestUI(t, "hello world")
	start := composerCellAt(t, u, textarea.Position{Row: 0, Col: 0})
	end := composerCellAt(t, u, textarea.Position{Row: 0, Col: 5})

	u.Update(tea.MouseClickMsg(tea.Mouse{X: start.X, Y: start.Y, Button: uv.MouseLeft}))
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: end.X, Y: end.Y, Button: uv.MouseLeft}))
	u.Update(tea.MouseReleaseMsg(tea.Mouse{X: end.X, Y: end.Y, Button: uv.MouseLeft}))

	require.Equal(t, "hello", u.textarea.SelectedText())
}

func TestComposerDragPastBottomEdgeAutoScrolls(t *testing.T) {
	t.Parallel()

	lines := make([]string, 30)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %02d", i)
	}
	u := newComposerMouseTestUI(t, strings.Join(lines, "\n"))
	require.Equal(t, TextareaMaxHeight, u.textarea.Height(),
		"the fixture must fill the textarea so the draft can scroll")
	require.Equal(t, 0, u.textarea.ScrollYOffset())

	start := composerCellAt(t, u, textarea.Position{Row: 0, Col: 0})
	rect := u.composerTextareaRect()
	u.Update(tea.MouseClickMsg(tea.Mouse{X: start.X, Y: start.Y, Button: uv.MouseLeft}))

	// Drag well past the bottom edge. Each motion scrolls one visible line
	// and extends the selection to the new bottom row.
	outside := image.Pt(rect.Min.X+10, rect.Max.Y+2)
	for range 3 {
		u.Update(tea.MouseMotionMsg(tea.Mouse{
			X:      outside.X,
			Y:      outside.Y,
			Button: uv.MouseLeft,
		}))
	}
	require.Equal(t, 3, u.textarea.ScrollYOffset(),
		"dragging past the bottom edge must auto-scroll the draft")
	require.Contains(t, u.textarea.SelectedText(), "line 00")
	require.Contains(t, u.textarea.SelectedText(), "line 17",
		"the selection must follow the scrolled viewport")

	u.Update(tea.MouseReleaseMsg(tea.Mouse{
		X:      outside.X,
		Y:      outside.Y,
		Button: uv.MouseLeft,
	}))
	require.False(t, u.composerMouse.dragging)

	// Dragging past the top edge scrolls back up the same way.
	top := image.Pt(rect.Min.X+30, rect.Min.Y)
	u.Update(tea.MouseClickMsg(tea.Mouse{X: top.X, Y: top.Y, Button: uv.MouseLeft}))
	for range 2 {
		u.Update(tea.MouseMotionMsg(tea.Mouse{
			X:      top.X,
			Y:      rect.Min.Y - 2,
			Button: uv.MouseLeft,
		}))
	}
	require.Equal(t, 1, u.textarea.ScrollYOffset(),
		"dragging past the top edge must auto-scroll back up")
	u.Update(tea.MouseReleaseMsg(tea.Mouse{
		X:      top.X,
		Y:      rect.Min.Y - 2,
		Button: uv.MouseLeft,
	}))
}
