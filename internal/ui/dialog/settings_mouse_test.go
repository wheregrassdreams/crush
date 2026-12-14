package dialog

import (
	"fmt"
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/commands"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

// drawDialogArea paints a dialog at an explicit screen size and returns the
// resulting screen buffer.
func drawDialogArea(d Dialog, width, height int) uv.ScreenBuffer {
	scr := uv.NewScreenBuffer(width, height)
	d.Draw(scr, image.Rect(0, 0, width, height))
	return scr
}

// wheelDialog sends a coalesced wheel event to a dialog at a screen cell.
func wheelDialog(d Dialog, x, y int, deltaY float64) Action {
	return d.HandleMsg(common.CoalescedWheelMsg{
		Mouse:  tea.Mouse{X: x, Y: y},
		DeltaY: deltaY,
	})
}

func TestNotificationsWheelScrollsWithoutMovingSelection(t *testing.T) {
	t.Parallel()

	n := NewNotifications(newHoverCommon())
	// A short area forces the option list to overflow its viewport.
	drawDialogArea(n, 100, 10)
	require.False(t, n.listArea.Empty(), "list geometry must be published")
	require.Less(t, n.list.Height(), n.list.Len(), "the list must overflow")
	require.Zero(t, n.list.Offset())

	selected := n.list.Selected()
	wheelDialog(n, n.listArea.Min.X+1, n.listArea.Min.Y, 1)
	require.Equal(t, 2, n.list.Offset(), "one wheel unit must scroll two rows")
	require.Equal(t, selected, n.list.Selected(), "the wheel must not move the selection")

	// Redrawing must preserve the offset the wheel chose.
	drawDialogArea(n, 100, 10)
	require.Equal(t, 2, n.list.Offset())
	require.Equal(t, selected, n.list.Selected())

	// The wheel outside the rendered list is ignored.
	wheelDialog(n, 0, 0, 1)
	require.Equal(t, 2, n.list.Offset())
}

func TestAuthWheelScrollsWithoutMovingSelection(t *testing.T) {
	t.Parallel()

	methods := make([]workspace.AuthMethod, 20)
	for i := range methods {
		methods[i] = workspace.AuthMethod{
			ID:   fmt.Sprintf("method-%02d", i),
			Name: fmt.Sprintf("Method %02d", i),
		}
	}
	a := NewAuth(newHoverCommon(), methods)
	drawHoverDialog(a)
	require.False(t, a.listArea.Empty(), "list geometry must be published")
	require.Less(t, a.list.Height(), a.list.Len(), "the list must overflow")
	require.Zero(t, a.list.Offset())

	selected := a.list.Selected()
	wheelDialog(a, a.listArea.Min.X+1, a.listArea.Min.Y, 2)
	require.Equal(t, 4, a.list.Offset(), "two wheel units must scroll four rows")
	require.Equal(t, selected, a.list.Selected(), "the wheel must not move the selection")

	// Redrawing must preserve the offset the wheel chose.
	drawHoverDialog(a)
	require.Equal(t, 4, a.list.Offset())
	require.Equal(t, selected, a.list.Selected())
}

func TestThemeWheelScrollsWithoutMovingSelection(t *testing.T) {
	t.Parallel()

	th := NewTheme(newHoverCommon())
	// A short area forces the theme list to overflow its viewport.
	drawDialogArea(th, 100, 10)
	require.False(t, th.listArea.Empty(), "list geometry must be published")
	require.Less(t, th.list.Height(), th.list.Len(), "the list must overflow")

	start := th.list.Offset()
	selected := th.list.Selected()
	wheelDialog(th, th.listArea.Min.X+1, th.listArea.Min.Y, 1)
	require.Greater(t, th.list.Offset(), start, "the wheel must scroll the viewport")
	require.Equal(t, selected, th.list.Selected(), "the wheel must not move the selection")

	// Redrawing must preserve the offset the wheel chose.
	after := th.list.Offset()
	drawDialogArea(th, 100, 10)
	require.Equal(t, after, th.list.Offset())
	require.Equal(t, selected, th.list.Selected())
}

func TestThemeEditorWheelScrollsWithoutMovingSelection(t *testing.T) {
	t.Parallel()

	ed := NewThemeEditor(newHoverCommon(), "charmtone-panther")
	drawHoverDialog(ed)
	require.False(t, ed.listArea.Empty(), "list geometry must be published")
	require.Greater(t, len(ed.slots), ed.listArea.Dy(), "the slot list must overflow")
	require.Zero(t, ed.scroll)
	require.Zero(t, ed.index)

	wheelDialog(ed, ed.listArea.Min.X+1, ed.listArea.Min.Y, 4)
	require.Equal(t, 8, ed.scroll, "four wheel units must scroll eight rows")
	require.Zero(t, ed.index, "the wheel must not move the selected slot")

	// Redrawing must preserve the offset the wheel chose.
	drawHoverDialog(ed)
	require.Equal(t, 8, ed.scroll)
	require.Zero(t, ed.index)

	// A key press hands scrolling back to selection following.
	ed.HandleMsg(keyMsg('x'))
	drawHoverDialog(ed)
	require.Zero(t, ed.scroll, "navigation must bring the selected slot back into view")
}

// argumentsForTest builds a dialog with enough fields to overflow the
// viewport while keeping each field's label unique.
func argumentsForTest(t *testing.T, count int) *Arguments {
	t.Helper()
	args := make([]commands.Argument, count)
	for i := range args {
		args[i] = commands.Argument{
			ID:          fmt.Sprintf("field-%02d", i),
			Title:       fmt.Sprintf("field_%02d", i),
			Description: fmt.Sprintf("value for field %02d", i),
		}
	}
	return NewArguments(newHoverCommon(), "Run Command", "Fill in the arguments.", args, ActionRunCustomCommand{})
}

func TestArgumentsWheelScrollsWithoutMovingFocus(t *testing.T) {
	t.Parallel()

	a := argumentsForTest(t, 10)
	drawHoverDialog(a)
	require.False(t, a.fieldsArea.Empty(), "field geometry must be published")
	require.Greater(t, a.viewport.TotalLineCount(), a.viewport.Height(), "fields must overflow")
	require.Zero(t, a.viewport.YOffset())
	require.Zero(t, a.focused)

	wheelDialog(a, a.fieldsArea.Min.X+1, a.fieldsArea.Min.Y, 5)
	require.Equal(t, 10, a.viewport.YOffset(), "five wheel units must scroll ten lines")
	require.Zero(t, a.focused, "the wheel must not move the focused field")

	// Redrawing must preserve the offset the wheel chose.
	drawHoverDialog(a)
	require.Equal(t, 10, a.viewport.YOffset())
	require.Zero(t, a.focused)

	// The wheel outside the rendered viewport is ignored, matching the
	// other settings list dialogs.
	wheelDialog(a, 0, 0, 1)
	require.Equal(t, 10, a.viewport.YOffset())
}

// findScreenText returns the screen cell where needle starts.
func findScreenText(scr uv.ScreenBuffer, needle string) (image.Point, bool) {
	bounds := scr.Bounds()
	runes := []rune(needle)
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x+len(runes) <= bounds.Max.X; x++ {
			match := true
			for i, r := range runes {
				cell := scr.CellAt(x+i, y)
				if cell == nil || cell.Content != string(r) {
					match = false
					break
				}
			}
			if match {
				return image.Pt(x, y), true
			}
		}
	}
	return image.Point{}, false
}

func TestArgumentsFieldClickFocusesAndPlacesCaret(t *testing.T) {
	t.Parallel()

	a := argumentsForTest(t, 2)
	a.inputs[1].SetValue("abcdef")
	scr := drawDialogArea(a, 100, 40)

	// Locate the painted value so the click lands on the real screen cell,
	// not just on test-side geometry.
	valuePoint, ok := findScreenText(scr, "abcdef")
	require.True(t, ok, "the second field value must be painted")
	require.False(t, a.inputRects[1].Empty(), "the input row must be published")
	point := image.Pt(valuePoint.X+2, valuePoint.Y)
	require.True(t, point.In(a.inputRects[1]), "the click point must hit the published input row")

	action := a.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X:      point.X,
		Y:      point.Y,
		Button: tea.MouseLeft,
	}))
	require.Nil(t, action, "clicking a field only focuses it")
	require.Equal(t, 1, a.focused, "the clicked field takes focus")
	require.True(t, a.inputs[1].Focused())
	require.False(t, a.inputs[0].Focused())
	require.Equal(t, 2, a.inputs[1].Position(), "the caret lands under the click")

	// Clicking the label row focuses the field without requiring the input
	// row itself.
	require.False(t, a.fieldRects[0].Empty())
	action = a.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X:      a.fieldRects[0].Min.X,
		Y:      a.fieldRects[0].Min.Y,
		Button: tea.MouseLeft,
	}))
	require.Nil(t, action)
	require.Zero(t, a.focused, "clicking a field label focuses that field")
	require.True(t, a.inputs[0].Focused())
}

func TestLightweightDialogsCloseOnBackdropClick(t *testing.T) {
	t.Parallel()

	com := newHoverCommon()
	cases := []struct {
		name string
		d    Dialog
	}{
		{"info", NewInfo(com, "Info", "Some body text.")},
		{"rename session", NewRenameSession(com, "Current title")},
		{"theme new", NewThemeNew(com, "")},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			drawHoverDialog(tc.d)
			require.Implements(t, (*BackdropCloser)(nil), tc.d)

			// A left click inside the dialog frame is not a backdrop click.
			inside := tea.MouseClickMsg(tea.Mouse{X: 50, Y: 20, Button: tea.MouseLeft})
			require.Nil(t, tc.d.HandleMsg(inside), "a click inside the frame must not close")

			outside := tea.MouseClickMsg(tea.Mouse{X: 0, Y: 0, Button: tea.MouseLeft})
			action := tc.d.HandleMsg(outside)
			require.IsType(t, ActionClose{}, action, "a backdrop click must close")

			overlay := NewOverlay(tc.d)
			require.IsType(t, ActionClose{}, overlay.Update(outside),
				"the overlay must forward the backdrop click")

			rightClick := tea.MouseClickMsg(tea.Mouse{X: 0, Y: 0, Button: tea.MouseRight})
			require.Nil(t, tc.d.HandleMsg(rightClick), "only the left button enacts the backdrop policy")
		})
	}
}

func TestSettingsDialogsCloseOnBackdropClick(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		d    Dialog
		want Action
	}{
		{"notifications", NewNotifications(newHoverCommon()), ActionClose{}},
		{"auth", NewAuth(newHoverCommon(), []workspace.AuthMethod{
			{ID: "one", Name: "First"},
			{ID: "two", Name: "Second"},
		}), ActionClose{}},
		{"arguments", argumentsForTest(t, 2), ActionClose{}},
		{"theme", NewTheme(newHoverCommon()), ActionRevertThemePreview{}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			drawHoverDialog(tc.d)
			require.Implements(t, (*BackdropCloser)(nil), tc.d)

			var frame image.Rectangle
			switch d := tc.d.(type) {
			case *Notifications:
				frame = d.backdrop.frame
			case *Auth:
				frame = d.backdrop.frame
			case *Arguments:
				frame = d.backdrop.frame
			case *Theme:
				frame = d.backdrop.frame
			}
			require.False(t, frame.Empty(), "the dialog must publish its frame")

			// A click inside the dialog frame (on its border) is not a
			// backdrop click.
			inside := tea.MouseClickMsg(tea.Mouse{
				X:      frame.Min.X,
				Y:      frame.Min.Y,
				Button: tea.MouseLeft,
			})
			require.Nil(t, tc.d.HandleMsg(inside), "a click inside the frame must not close")

			outside := tea.MouseClickMsg(tea.Mouse{X: 0, Y: 0, Button: tea.MouseLeft})
			action := tc.d.HandleMsg(outside)
			require.IsType(t, tc.want, action, "a backdrop click must close")

			overlay := NewOverlay(tc.d)
			require.IsType(t, tc.want, overlay.Update(outside),
				"the overlay must forward the backdrop click")

			rightClick := tea.MouseClickMsg(tea.Mouse{X: 0, Y: 0, Button: tea.MouseRight})
			require.Nil(t, tc.d.HandleMsg(rightClick), "only the left button enacts the backdrop policy")
		})
	}
}

func TestArgumentsBackdropClickDoesNotCloseWhileLoading(t *testing.T) {
	t.Parallel()

	a := argumentsForTest(t, 2)
	drawHoverDialog(a)
	require.Implements(t, (*BackdropCloser)(nil), a)

	a.StartLoading()
	outside := tea.MouseClickMsg(tea.Mouse{X: 0, Y: 0, Button: tea.MouseLeft})
	require.Nil(t, a.HandleMsg(outside), "a backdrop click must not dismiss mid-submit")

	a.StopLoading()
	require.IsType(t, ActionClose{}, a.HandleMsg(outside),
		"once loading finishes, a backdrop click closes")
}

func TestThemeEditorBackdropClickRevertsPreview(t *testing.T) {
	t.Parallel()

	ed := NewThemeEditor(newHoverCommon(), "charmtone-panther")
	drawHoverDialog(ed)
	require.Implements(t, (*BackdropCloser)(nil), ed)

	action := ed.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: 0, Y: 0, Button: tea.MouseLeft}))
	require.IsType(t, ActionRevertThemePalette{}, action)
}

func TestModalDialogDoesNotCloseOnBackdropClick(t *testing.T) {
	t.Parallel()

	q := newTestQuit()
	drawQuit(t, q)
	require.NotImplements(t, (*BackdropCloser)(nil), q,
		"a dialog that requires a choice must not opt into backdrop dismissal")

	outside := tea.MouseClickMsg(tea.Mouse{X: 0, Y: 0, Button: tea.MouseLeft})
	require.Nil(t, q.HandleMsg(outside), "a backdrop click must not answer the quit prompt")

	overlay := NewOverlay(q)
	require.Nil(t, overlay.Update(outside), "the overlay must not dismiss a modal dialog")
}

func TestNotificationsDialogHoverHighlightsRow(t *testing.T) {
	t.Parallel()

	n := NewNotifications(newHoverCommon())
	drawHoverDialog(n)
	assertRowHover(t, n, n.list.List, n.listArea, n.HandleMsg)
}

func TestAuthDialogHoverHighlightsRow(t *testing.T) {
	t.Parallel()

	a := NewAuth(newHoverCommon(), []workspace.AuthMethod{
		{ID: "one", Name: "First"},
		{ID: "two", Name: "Second"},
	})
	drawHoverDialog(a)
	assertRowHover(t, a, a.list.List, a.listArea, a.HandleMsg)
}
