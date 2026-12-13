package dialog

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"
)

func TestCommandsWheelScrollsWithoutMovingSelection(t *testing.T) {
	t.Parallel()

	c := newGroupedCommands(t, nil, true, false)
	c.list.SetSize(40, 3)
	c.setCommandItems(SystemCommands)
	c.list.ScrollToTop()

	idxBefore, lineBefore := c.list.ScrollPosition()
	selected := c.list.Selected()

	c.HandleMsg(tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelDown}))

	idxAfter, lineAfter := c.list.ScrollPosition()
	require.NotEqual(t, [2]int{idxBefore, lineBefore}, [2]int{idxAfter, lineAfter},
		"wheel must scroll the viewport")
	require.Equal(t, selected, c.list.Selected(), "wheel must not move the selection")
}
