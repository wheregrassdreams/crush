package dialog

import (
	"testing"

	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/stretchr/testify/require"
)

// TestCommandsWheelStepScrollsTwoRowsPerUnit proves the list dialogs share
// the chat and sidebar step size: one coalesced wheel unit scrolls two rows,
// and multi-unit deltas scale proportionally instead of collapsing to one
// step.
func TestCommandsWheelStepScrollsTwoRowsPerUnit(t *testing.T) {
	t.Parallel()

	c := newGroupedCommands(t, nil, true, false)
	c.list.SetSize(40, 3)
	c.setCommandItems(SystemCommands)
	c.list.ScrollToTop()

	c.HandleMsg(common.CoalescedWheelMsg{DeltaY: 1})
	require.Equal(t, 2, c.list.Offset(), "one wheel unit must scroll two rows")

	c.HandleMsg(common.CoalescedWheelMsg{DeltaY: 2})
	require.Equal(t, 6, c.list.Offset(), "two coalesced units must scroll four more rows")

	c.HandleMsg(common.CoalescedWheelMsg{DeltaY: -1})
	require.Equal(t, 4, c.list.Offset(), "wheel up must be symmetric")

	c.HandleMsg(common.CoalescedWheelMsg{DeltaY: -100})
	require.Zero(t, c.list.Offset(), "wheel up must clamp at the top")

	c.list.ScrollToBottom()
	bottom := c.list.Offset()
	c.HandleMsg(common.CoalescedWheelMsg{DeltaY: 100})
	require.Equal(t, bottom, c.list.Offset(), "wheel down must clamp at the bottom")
}
