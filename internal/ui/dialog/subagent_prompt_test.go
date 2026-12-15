package dialog

import (
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

func newSubagentPromptDialog(t *testing.T) *SubagentPrompt {
	t.Helper()
	com := newHoverCommon()
	return NewSubagentPrompt(com, "parent-1", workspace.Subagent{
		SessionID: "child-1",
		Title:     "Explore parser",
		State:     workspace.SubagentWorking,
		CanPrompt: true,
	})
}

func TestSubagentPromptDialogValidatesTogglesDeliveryAndSubmits(t *testing.T) {
	t.Parallel()

	d := newSubagentPromptDialog(t)
	require.Equal(t, SubagentPromptID, d.ID())
	require.Equal(t, SubagentPromptDeliveryQueue, d.Delivery())

	// Empty submissions stay in the dialog with an inline error.
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}))
	require.Contains(t, d.ErrText(), "cannot be empty")
	require.False(t, d.Submitting())

	// Typing clears the stale validation error.
	d.HandleMsg(tea.PasteMsg{Content: "  Please check edge cases"})
	require.Empty(t, d.ErrText())
	require.Equal(t, "Please check edge cases", d.Text())

	// The first submission queues.
	action := d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	submitted, ok := action.(ActionSubagentPrompt)
	require.True(t, ok)
	require.Equal(t, "parent-1", submitted.ParentSessionID)
	require.Equal(t, "child-1", submitted.ChildSessionID)
	require.Equal(t, "Explore parser", submitted.ChildLabel)
	require.Equal(t, "Please check edge cases", submitted.Text)
	require.Equal(t, SubagentPromptDeliveryQueue, submitted.Delivery)
	require.True(t, d.Submitting())

	// While the request is in flight input and confirmation are ignored,
	// but escape can still dismiss the dialog.
	require.Nil(t, d.HandleMsg(tea.PasteMsg{Content: " more"}))
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}))
	require.Equal(t, "Please check edge cases", d.Text())
	require.Len(t, d.ShortHelp(), 1)

	// A failed request returns the dialog to editable with the error.
	d.SetSubmitting(false)
	d.SetError("rpc failed")
	require.False(t, d.Submitting())
	require.Equal(t, "rpc failed", d.ErrText())

	// Tab toggles between queue and steer and clears the stale error.
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyTab}))
	require.Equal(t, SubagentPromptDeliverySteer, d.Delivery())
	require.Empty(t, d.ErrText())
	d.HandleMsg(tea.PasteMsg{Content: " and retry"})
	action = d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	submitted, ok = action.(ActionSubagentPrompt)
	require.True(t, ok)
	require.Equal(t, SubagentPromptDeliverySteer, submitted.Delivery)
	require.Equal(t, "Please check edge cases and retry", submitted.Text)
}

func TestSubagentPromptDialogDrawsAndDismisses(t *testing.T) {
	t.Parallel()

	d := newSubagentPromptDialog(t)
	area := image.Rect(0, 0, 90, 24)
	scr := uv.NewScreenBuffer(90, 24)
	d.Draw(scr, area)
	text := screenText(scr)
	require.Contains(t, text, "Prompt Subagent")
	require.Contains(t, text, "Follow up with Explore parser")
	require.Contains(t, text, "Delivery: queue")
	require.Contains(t, text, "tab")

	// Backdrop clicks and escape both close the lightweight dialog.
	require.IsType(t, ActionClose{}, d.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X: 0, Y: 0, Button: tea.MouseLeft,
	})))
	require.IsType(t, ActionClose{}, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEsc}))
}
