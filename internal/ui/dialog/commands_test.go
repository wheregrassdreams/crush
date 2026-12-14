package dialog

import (
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/ui/common"
)

func TestCommandsWheelScrollsWithoutMovingSelection(t *testing.T) {
	t.Parallel()

	c := newGroupedCommands(t, nil, true, false)
	c.list.SetSize(40, 3)
	c.listArea = image.Rect(0, 0, 40, 3)
	c.setCommandItems(SystemCommands)
	c.list.ScrollToTop()

	idxBefore, lineBefore := c.list.ScrollPosition()
	selected := c.list.Selected()

	// The input filter hands wheel events to the model as CoalescedWheelMsg.
	c.HandleMsg(common.CoalescedWheelMsg{
		Mouse:  tea.Mouse{X: 1, Y: 1, Button: tea.MouseWheelDown},
		DeltaY: 1,
	})

	idxAfter, lineAfter := c.list.ScrollPosition()
	require.NotEqual(t, [2]int{idxBefore, lineBefore}, [2]int{idxAfter, lineAfter},
		"wheel must scroll the viewport")
	require.Equal(t, selected, c.list.Selected(), "wheel must not move the selection")
}

func TestCommandsWheelScrollsWhereverThePointerIs(t *testing.T) {
	t.Parallel()

	c := newGroupedCommands(t, nil, true, false)
	c.list.SetSize(40, 3)
	c.setCommandItems(SystemCommands)
	c.list.ScrollToTop()

	idxBefore, lineBefore := c.list.ScrollPosition()

	// The palette is modal: routing already handed the wheel here, so it
	// scrolls even when the pointer sits over the filter line.
	c.HandleMsg(common.CoalescedWheelMsg{
		Mouse:  tea.Mouse{X: 1, Y: 0, Button: tea.MouseWheelDown},
		DeltaY: 1,
	})

	idxAfter, lineAfter := c.list.ScrollPosition()
	require.NotEqual(t, [2]int{idxBefore, lineBefore}, [2]int{idxAfter, lineAfter},
		"the wheel scrolls the palette list")
}
