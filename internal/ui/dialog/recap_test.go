package dialog

import (
	"image"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/workspace"
)

func dialogScreenText(scr uv.ScreenBuffer) string {
	bounds := scr.Bounds()
	rows := make([]string, bounds.Dy())
	for y := range bounds.Dy() {
		var b strings.Builder
		for x := range bounds.Dx() {
			if cell := scr.CellAt(x, y); cell != nil {
				b.WriteString(cell.Content)
			}
		}
		rows[y] = b.String()
	}
	return strings.Join(rows, "\n")
}

func recapButtonPoint(t *testing.T, d *Recap, index int) (int, int) {
	t.Helper()
	for y := 0; y < 40; y++ {
		for x := 0; x < 120; x++ {
			if common.HitButtonIndex(d.compositor, x, y) == index {
				return x, y
			}
		}
	}
	t.Fatalf("recap button %d not found", index)
	return 0, 0
}

func btwButtonPoint(t *testing.T, d *SideQuestion, index int) (int, int) {
	t.Helper()
	for y := 0; y < 40; y++ {
		for x := 0; x < 120; x++ {
			if common.HitButtonIndex(d.compositor, x, y) == index {
				return x, y
			}
		}
	}
	t.Fatalf("side question button %d not found", index)
	return 0, 0
}

func TestRecapDialogStatesAndActions(t *testing.T) {
	t.Parallel()

	com := newHoverCommon()
	d := NewRecap(com)
	require.Equal(t, RecapID, d.ID())
	require.True(t, d.Loading())
	require.NotNil(t, d.StartLoading())
	rendered := dialogText(d)
	require.Contains(t, rendered, "Recap")
	require.Contains(t, rendered, "Generating recap")

	// Loading ignores result shortcuts and closes on escape.
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: 'a', Text: "a"}))
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: 'c', Text: "c"}))
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: 'r', Text: "r"}))
	_, ok := d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEscape}).(ActionClose)
	require.True(t, ok)

	d.SetError("No activity to recap yet.")
	require.False(t, d.Loading())
	require.Contains(t, dialogText(d), "No activity to recap yet.")
	_, ok = d.HandleMsg(tea.KeyPressMsg{Code: 'r', Text: "r"}).(ActionRecapRetry)
	require.True(t, ok)

	d.SetResult(workspace.RecapResult{Summary: "We fixed the parser.", Title: "Parser fixes"})
	require.False(t, d.Loading())
	require.True(t, d.HasResult())
	require.Equal(t, "We fixed the parser.", d.Summary())
	require.Equal(t, "Parser fixes", d.SuggestedTitle())
	rendered = dialogText(d)
	require.Contains(t, rendered, "Suggested title: Parser fixes")
	require.Contains(t, rendered, "We fixed the parser.")

	apply, ok := d.HandleMsg(tea.KeyPressMsg{Code: 'a', Text: "a"}).(ActionRecapApplyTitle)
	require.True(t, ok)
	require.Equal(t, "Parser fixes", apply.Title)
	copyAction, ok := d.HandleMsg(tea.KeyPressMsg{Code: 'c', Text: "c"}).(ActionRecapCopy)
	require.True(t, ok)
	require.Equal(t, "We fixed the parser.", copyAction.Text)
	_, ok = d.HandleMsg(tea.KeyPressMsg{Code: 'r', Text: "r"}).(ActionRecapRetry)
	require.True(t, ok)
	_, ok = d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEscape}).(ActionClose)
	require.True(t, ok)

	// Without a suggested title, apply does nothing.
	d.SetResult(workspace.RecapResult{Summary: "Only a summary."})
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: 'a', Text: "a"}))
	require.NotContains(t, dialogText(d), "Suggested title")
}

func TestRecapDialogMouseButtonsAndNarrowWidth(t *testing.T) {
	t.Parallel()

	com := newHoverCommon()
	d := NewRecap(com)
	d.SetResult(workspace.RecapResult{Summary: "We fixed the parser.", Title: "Parser fixes"})
	drawHoverDialog(d)

	x, y := recapButtonPoint(t, d, 0)
	apply, ok := d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: x, Y: y, Button: tea.MouseLeft})).(ActionRecapApplyTitle)
	require.True(t, ok)
	require.Equal(t, "Parser fixes", apply.Title)

	x, y = recapButtonPoint(t, d, 1)
	copied, ok := d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: x, Y: y, Button: tea.MouseLeft})).(ActionRecapCopy)
	require.True(t, ok)
	require.Equal(t, "We fixed the parser.", copied.Text)

	x, y = recapButtonPoint(t, d, 2)
	_, ok = d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: x, Y: y, Button: tea.MouseLeft})).(ActionRecapRetry)
	require.True(t, ok)

	x, y = recapButtonPoint(t, d, 3)
	_, ok = d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: x, Y: y, Button: tea.MouseLeft})).(ActionClose)
	require.True(t, ok)

	// Clicking outside the painted frame closes.
	_, ok = d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: 0, Y: 0, Button: tea.MouseLeft})).(ActionClose)
	if !ok {
		_, ok = d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: 1, Y: 1, Button: tea.MouseLeft})).(ActionClose)
	}
	require.True(t, ok)

	// Narrow terminal: drawing stays within the area and buttons are still
	// represented without panicking.
	for _, size := range []image.Point{{24, 8}, {12, 4}} {
		scr := uv.NewScreenBuffer(size.X, size.Y)
		require.NotPanics(t, func() {
			d.Draw(scr, image.Rect(0, 0, size.X, size.Y))
		})
		text := dialogScreenText(scr)
		require.Contains(t, text, "Recap")
		for _, line := range strings.Split(text, "\n") {
			require.LessOrEqual(t, len([]rune(strings.TrimRight(line, " "))), size.X)
		}
	}
}

func TestRecapDialogScrollingLongSummary(t *testing.T) {
	t.Parallel()

	com := newHoverCommon()
	d := NewRecap(com)
	long := strings.Repeat("line of summary\n", 40)
	d.SetResult(workspace.RecapResult{Summary: long})
	scr := uv.NewScreenBuffer(80, 14)
	d.Draw(scr, image.Rect(0, 0, 80, 14))
	d.HandleMsg(common.CoalescedWheelMsg{DeltaY: 3})
	before := d.viewport.YOffset()
	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyPgDown})
	require.GreaterOrEqual(t, d.viewport.YOffset(), before)
}
