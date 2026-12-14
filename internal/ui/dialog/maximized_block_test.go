package dialog

import (
	"fmt"
	"image"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

func TestMaximizedBlockRendersScrollsAndCloses(t *testing.T) {
	t.Parallel()

	lines := make([]string, 120)
	for i := range lines {
		lines[i] = fmt.Sprintf("block line %03d", i)
	}
	text := strings.Join(lines, "\n")
	d := NewMaximizedBlock(newHoverCommon(), "Block", text)
	require.Equal(t, MaximizedBlockID, d.ID())
	require.Equal(t, "Block", d.Title())
	require.Equal(t, text, d.Text())
	require.True(t, d.ClosesOnBackdrop())

	area := image.Rect(0, 0, 120, 40)
	draw := func() string {
		scr := uv.NewScreenBuffer(area.Dx(), area.Dy())
		d.Draw(scr, area)
		return screenText(scr)
	}

	out := draw()
	require.Contains(t, out, "Block")
	require.Contains(t, out, "block line 000")
	require.NotContains(t, out, "block line 119", "the last line starts below the viewport")
	require.Equal(t, 0, d.viewport.YOffset())

	// Wheel and keyboard both scroll the body.
	d.HandleMsg(common.CoalescedWheelMsg{DeltaY: 1})
	require.Equal(t, 2, d.viewport.YOffset(), "one wheel unit scrolls two lines")
	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	require.Equal(t, 3, d.viewport.YOffset())

	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyPgDown}))
	require.Greater(t, d.viewport.YOffset(), 3)

	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnd})
	out = draw()
	require.Contains(t, out, "block line 119", "End jumps to the end of the block")

	// Escape closes.
	require.Equal(t, ActionClose{}, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEscape}))

	// A click inside the painted frame does nothing; a click outside closes.
	out = draw()
	require.NotEmpty(t, out)
	inside := d.backdrop.frame.Min.Add(image.Pt(2, 2))
	require.Nil(t, d.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X:      inside.X,
		Y:      inside.Y,
		Button: tea.MouseLeft,
	})))
	require.Equal(t, ActionClose{}, d.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X:      0,
		Y:      0,
		Button: tea.MouseLeft,
	})))
}

func TestMaximizedBlockFitsNarrowTerminal(t *testing.T) {
	t.Parallel()

	d := NewMaximizedBlock(newHoverCommon(), "Block", strings.Repeat("a long block line\n", 40))
	area := image.Rect(0, 0, 20, 5)
	scr := uv.NewScreenBuffer(area.Dx(), area.Dy())
	require.NotPanics(t, func() {
		d.Draw(scr, area)
	})
	require.Contains(t, screenText(scr), "Block")
}
