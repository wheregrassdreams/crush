package model

import (
	"image"
	"strings"
	"testing"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/attachments"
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

func TestComposerAttachmentHoverHighlightsWithoutLayoutShift(t *testing.T) {
	t.Parallel()

	u := newSelectionTestUI()
	u.mouseHover = true
	renderer := attachments.NewRenderer(u.com.Styles.Attachments)
	u.attachments = attachments.New(renderer, attachments.Keymap{})
	require.True(t, u.attachments.Update(message.Attachment{
		FileName: "test.txt",
		MimeType: "text/plain",
	}))
	u.updateLayoutAndSize()

	width := u.layout.editor.Dx()
	band := u.composerAttachmentsRect()
	require.False(t, band.Empty())
	u.registerMouseRegions(image.Rect(0, 0, u.width, u.height))

	before := u.attachments.Render(width)

	// Hover the first cell of the chip.
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: band.Min.X + 1, Y: band.Min.Y}))

	after := u.attachments.Render(width)
	require.NotEqual(t, before, after, "the hovered chip must change appearance")
	require.Equal(t, lipgloss.Width(before), lipgloss.Width(after),
		"hover must not change the chip width")
	require.Equal(t, strings.Count(before, "\n"), strings.Count(after, "\n"),
		"hover must not change the band height")

	// Leaving the band clears the highlight again.
	u.Update(tea.MouseMotionMsg(tea.Mouse{
		X: u.layout.main.Min.X + 1,
		Y: u.layout.main.Min.Y + 1,
	}))
	require.Equal(t, before, u.attachments.Render(width))
}

func TestComposerAttachmentHoverKeepsClicksIntact(t *testing.T) {
	t.Parallel()

	u := newSelectionTestUI()
	u.mouseHover = true
	renderer := attachments.NewRenderer(u.com.Styles.Attachments)
	u.attachments = attachments.New(renderer, attachments.Keymap{})
	require.True(t, u.attachments.Update(message.Attachment{
		FileName: "test.txt",
		MimeType: "text/plain",
	}))
	u.updateLayoutAndSize()
	width := u.layout.editor.Dx()
	_ = u.attachments.Render(width)
	u.registerMouseRegions(image.Rect(0, 0, u.width, u.height))

	band := u.composerAttachmentsRect()
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: band.Min.X + 1, Y: band.Min.Y}))

	// Clicking the chip body (not the remove button) must still do nothing
	// after hovering it.
	composerClick(u, image.Pt(band.Min.X+1, band.Min.Y))
	require.Len(t, u.attachments.List(), 1)

	// The remove button keeps deleting even while the chip is hovered.
	removeX := -1
	for x := range width {
		if renderer.HitTestRemove(u.attachments.List(), x) == 0 {
			removeX = x
			break
		}
	}
	require.NotEqual(t, -1, removeX, "the remove button must be rendered")
	composerClick(u, image.Pt(band.Min.X+removeX, band.Min.Y))
	require.Empty(t, u.attachments.List())
}
