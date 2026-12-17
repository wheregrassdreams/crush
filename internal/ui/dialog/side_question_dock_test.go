package dialog

import (
	"image"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

func drawBtwDock(d *SideQuestion, w, h int, fullscreen bool) *tea.Cursor {
	scr := uv.NewScreenBuffer(w, h)
	return d.DrawDock(scr, image.Rect(0, 0, w, h), fullscreen)
}

func TestSideQuestionDockRenderingHeaderAndActions(t *testing.T) {
	t.Parallel()

	com := newHoverCommon()
	d := NewSideQuestion(com, "s1", nil)
	require.NotPanics(t, func() {
		d.DrawDock(uv.NewScreenBuffer(20, 8), image.Rect(0, 0, 20, 8), false)
	})
	scr := uv.NewScreenBuffer(40, 20)
	d.DrawDock(scr, image.Rect(0, 0, 40, 20), false)
	text := dialogScreenText(scr)
	require.Contains(t, text, "Side Question (BTW)")
	require.Contains(t, text, "Side thread")
	require.NotEmpty(t, d.dockCloseRect)
	require.NotEmpty(t, d.dockExpandRect)
	require.NotEmpty(t, d.dockInputRect)

	// Header affordances close and expand/restore the dock.
	closeAction := d.HandleDockClick(tea.MouseClickMsg(tea.Mouse{
		X: d.dockCloseRect.Min.X, Y: d.dockCloseRect.Min.Y, Button: tea.MouseLeft,
	}))
	_, ok := closeAction.(ActionClose)
	require.True(t, ok)
	expandAction := d.HandleDockClick(tea.MouseClickMsg(tea.Mouse{
		X: d.dockExpandRect.Min.X, Y: d.dockExpandRect.Min.Y, Button: tea.MouseLeft,
	}))
	_, ok = expandAction.(ActionSideQuestionFullscreen)
	require.True(t, ok)

	// Clicking outside the dock's own rectangles does nothing (there is no
	// backdrop close for a non-modal dock).
	require.Nil(t, d.HandleDockClick(tea.MouseClickMsg(tea.Mouse{X: 0, Y: 0, Button: tea.MouseLeft})))

	// Input clicks are allowed and place the caret; the input row returns a
	// cursor only while the input is focused.
	require.NotNil(t, drawBtwDock(d, 40, 20, false))
	d.BlurInput()
	require.Nil(t, drawBtwDock(d, 40, 20, false))
	d.FocusInput()

	// With a completed answer the Insert/Copy/New/Close buttons are painted
	// and hit the same actions as the overlay.
	d.SetAnswer("q", "the answer")
	drawBtwDock(d, 40, 20, false)
	x, y := btwButtonPoint(t, d, 0)
	insert, ok := d.HandleDockClick(tea.MouseClickMsg(tea.Mouse{X: x, Y: y, Button: tea.MouseLeft})).(ActionSideQuestionInsert)
	require.True(t, ok)
	require.Equal(t, "the answer", insert.Text)
	x, y = btwButtonPoint(t, d, 1)
	_, ok = d.HandleDockClick(tea.MouseClickMsg(tea.Mouse{X: x, Y: y, Button: tea.MouseLeft})).(ActionSideQuestionCopy)
	require.True(t, ok)
	x, y = btwButtonPoint(t, d, 2)
	_, ok = d.HandleDockClick(tea.MouseClickMsg(tea.Mouse{X: x, Y: y, Button: tea.MouseLeft})).(ActionSideQuestionReset)
	require.True(t, ok)
	require.Empty(t, d.Turns())
	// Reset drops Insert/Copy, so redraw and click the remaining Close button.
	drawBtwDock(d, 40, 20, false)
	x, y = btwButtonPoint(t, d, 1)
	_, ok = d.HandleDockClick(tea.MouseClickMsg(tea.Mouse{X: x, Y: y, Button: tea.MouseLeft})).(ActionClose)
	require.True(t, ok)

	// Loading renders Cancel/Close and the dock key handler cancels.
	d.SetPending("waiting")
	scr = uv.NewScreenBuffer(40, 20)
	d.DrawDock(scr, image.Rect(0, 0, 40, 20), false)
	text = dialogScreenText(scr)
	require.Contains(t, text, "Asking")
	x, y = btwButtonPoint(t, d, 0)
	_, ok = d.HandleDockClick(tea.MouseClickMsg(tea.Mouse{X: x, Y: y, Button: tea.MouseLeft})).(ActionSideQuestionCancel)
	require.True(t, ok)
}

func TestSideQuestionDockKeysDoNotUseOverlayClose(t *testing.T) {
	t.Parallel()

	d := NewSideQuestion(newHoverCommon(), "s1", nil)
	for _, r := range "question" {
		d.HandleDockKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	require.Equal(t, "question", d.InputValue())
	// Esc is owned by the model's focus ladder; the dock key handler never
	// returns ActionClose for it.
	action := d.HandleDockKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	_, isClose := action.(ActionClose)
	require.False(t, isClose)
	ask, ok := d.HandleDockKey(tea.KeyPressMsg{Code: tea.KeyEnter}).(ActionSideQuestionAsk)
	require.True(t, ok)
	require.Equal(t, "question", ask.Question)
	require.True(t, d.Loading())

	// While loading, printable keys are ignored and the dock key handler does
	// not close.
	for _, r := range "ignored" {
		d.HandleDockKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	require.Empty(t, d.InputValue())
	action = d.HandleDockKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	_, isClose = action.(ActionClose)
	require.False(t, isClose)
}

func TestSideQuestionFullscreenDockRendering(t *testing.T) {
	t.Parallel()

	d := NewSideQuestion(newHoverCommon(), "s1", nil)
	d.SetAnswer("q", "long answer")
	scr := uv.NewScreenBuffer(100, 30)
	cur := d.DrawDock(scr, image.Rect(0, 0, 100, 30), true)
	text := dialogScreenText(scr)
	require.True(t, strings.Contains(text, "full screen"))
	require.Contains(t, text, "Side Question (BTW)")
	require.NotNil(t, cur)
}
