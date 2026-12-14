package dialog

import (
	"image"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

// coalescedWheel returns the wheel message the input filter delivers at
// runtime, in the direction of delta.
func coalescedWheel(x, y int, delta float64) common.CoalescedWheelMsg {
	button := tea.MouseWheelDown
	if delta < 0 {
		button = tea.MouseWheelUp
	}
	return common.CoalescedWheelMsg{
		Mouse:  tea.Mouse{X: x, Y: y, Button: button},
		DeltaY: delta,
	}
}

// scrollPos returns a list's scroll position as a comparable pair.
func scrollPos(l interface{ ScrollPosition() (int, int) }) [2]int {
	idx, line := l.ScrollPosition()
	return [2]int{idx, line}
}

// requireListBodyMatchesViewport guards the layout invariant the wheel
// relies on: the painted list body must be exactly as tall as the list
// viewport, or bottom clamping is computed against rows nobody can see.
func requireListBodyMatchesViewport(t *testing.T, bodyArea image.Rectangle, listHeight int) {
	t.Helper()
	require.Equal(t, listHeight, bodyArea.Dy(),
		"painted list body must match the list viewport height")
}

// requireItemFullyVisible asserts that the item at index occupies whole
// rows inside the viewport.
func requireItemFullyVisible(t *testing.T, list interface {
	ItemViewportBounds(int) (int, int, bool)
}, index, viewportHeight int) {
	t.Helper()
	top, height, ok := list.ItemViewportBounds(index)
	require.True(t, ok, "item %d must be inside the rendered window", index)
	require.GreaterOrEqual(t, top, 0, "item %d must not start above the viewport", index)
	require.LessOrEqual(t, top+height, viewportHeight,
		"item %d must end inside the viewport", index)
}

// TestCommandsWheelReachesBottom covers a long palette at narrow and wide
// widths: repeated wheel-down must land on the true bottom, with the final
// command (Quit) fully visible, and further wheel movement must be a no-op.
func TestCommandsWheelReachesBottom(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		width, height int
	}{
		{name: "narrow", width: 40, height: 30},
		{name: "standard", width: 80, height: 30},
		{name: "wide", width: 140, height: 40},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			area := image.Rect(0, 0, tc.width, tc.height)
			c := newGroupedCommands(t, nil, true, true)
			c.Draw(uv.NewScreenBuffer(tc.width, tc.height), area)

			require.Greater(t, c.list.TotalHeight(), c.list.Height(),
				"fixture must overflow so the wheel can reach a bottom")
			requireListBodyMatchesViewport(t, c.listArea, c.list.Height())

			// Reference bottom position for an identical palette.
			ref := newGroupedCommands(t, nil, true, true)
			ref.Draw(uv.NewScreenBuffer(tc.width, tc.height), area)
			ref.list.ScrollToBottom()
			wantIdx, wantLine := ref.list.ScrollPosition()
			want := [2]int{wantIdx, wantLine}

			scr := uv.NewScreenBuffer(tc.width, tc.height)
			c.Draw(scr, area)
			reachedAt := -1
			previousOffset := -1
			for tick := range 400 {
				c.HandleMsg(coalescedWheel(1, 1, 1))
				c.Draw(scr, area)

				offset := c.list.Offset()
				require.GreaterOrEqual(t, offset, previousOffset,
					"wheel-down must never scroll back up")
				previousOffset = offset

				idx, line := c.list.ScrollPosition()
				if [2]int{idx, line} == want {
					reachedAt = tick
					break
				}
			}
			require.GreaterOrEqual(t, reachedAt, 0, "wheel never reached the bottom")
			require.Less(t, reachedAt, 100, "bottom must need a bounded number of ticks")

			lastIdx := c.list.Len() - 1
			requireItemFullyVisible(t, c.list, lastIdx, c.list.Height())
			rows := strings.Split(screenText(scr), "\n")
			require.Contains(t, rows[c.listArea.Max.Y-1], "Quit",
				"the final command row must be painted on the last list body row")
			bottomText := screenText(scr)

			// No overscroll and no jitter: another wheel tick is a no-op
			// both in position and in rendered output.
			c.HandleMsg(coalescedWheel(1, 1, 1))
			c.Draw(scr, area)
			idx, line := c.list.ScrollPosition()
			require.Equal(t, want, [2]int{idx, line}, "wheel at bottom must not move")
			require.Equal(t, bottomText, screenText(scr), "wheel at bottom must not repaint")

			// Wheel-up from the bottom must still scroll away.
			c.HandleMsg(coalescedWheel(1, 1, -1))
			c.Draw(scr, area)
			require.Less(t, c.list.Offset(), previousOffset,
				"wheel-up from the bottom must scroll toward earlier content")
			require.NotEqual(t, want, scrollPos(c.list))

			// And wheel-down returns to exactly the same bottom.
			c.HandleMsg(coalescedWheel(1, 1, 1))
			c.Draw(scr, area)
			idx, line = c.list.ScrollPosition()
			require.Equal(t, want, [2]int{idx, line}, "wheel-down must return to the bottom")
			require.Equal(t, bottomText, screenText(scr))
		})
	}
}

// TestSessionWheelReachesBottom proves the sessions picker shares the same
// bottom invariant; it uses the same filterable list as the palette.
func TestSessionWheelReachesBottom(t *testing.T) {
	t.Parallel()

	area := image.Rect(0, 0, 80, 30)
	d := newScrollbarSessionsDialog(t)
	d.Draw(uv.NewScreenBuffer(80, 30), area)

	require.Greater(t, d.list.TotalHeight(), d.list.Height(),
		"fixture must overflow so the wheel can reach a bottom")
	requireListBodyMatchesViewport(t, d.sessionListArea(), d.list.Height())
	listArea := d.sessionListArea()

	ref := newScrollbarSessionsDialog(t)
	ref.Draw(uv.NewScreenBuffer(80, 30), area)
	ref.list.ScrollToBottom()
	wantIdx, wantLine := ref.list.ScrollPosition()
	want := [2]int{wantIdx, wantLine}

	scr := uv.NewScreenBuffer(80, 30)
	d.Draw(scr, area)
	point := image.Pt(listArea.Min.X+1, listArea.Min.Y+1)
	reachedAt := -1
	for tick := range 400 {
		d.HandleMsg(coalescedWheel(point.X, point.Y, 1))
		d.Draw(scr, area)
		idx, line := d.list.ScrollPosition()
		if [2]int{idx, line} == want {
			reachedAt = tick
			break
		}
	}
	require.GreaterOrEqual(t, reachedAt, 0, "wheel never reached the sessions bottom")

	lastIdx := d.list.Len() - 1
	requireItemFullyVisible(t, d.list, lastIdx, d.list.Height())
	rows := strings.Split(screenText(scr), "\n")
	require.Contains(t, rows[listArea.Max.Y-1], "Session 39",
		"the final session row must be painted on the last list body row")
	bottomText := screenText(scr)

	d.HandleMsg(coalescedWheel(point.X, point.Y, 1))
	d.Draw(scr, area)
	idx, line := d.list.ScrollPosition()
	require.Equal(t, want, [2]int{idx, line}, "wheel at bottom must not move")
	require.Equal(t, bottomText, screenText(scr), "wheel at bottom must not repaint")

	d.HandleMsg(coalescedWheel(point.X, point.Y, -1))
	d.Draw(scr, area)
	require.NotEqual(t, want, scrollPos(d.list),
		"wheel-up from the bottom must scroll toward earlier sessions")
}
