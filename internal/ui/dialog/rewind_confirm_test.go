package dialog

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/ui/common"
)

func findConfirmButton(t *testing.T, d *RewindConfirm, index int) (int, int) {
	t.Helper()
	for y := 0; y < 40; y++ {
		for x := 0; x < 100; x++ {
			if common.HitButtonIndex(d.compositor, x, y) == index {
				return x, y
			}
		}
	}
	require.FailNowf(t, "button not found", "index=%d", index)
	return 0, 0
}

func TestRewindConfirmDefaultsToCancel(t *testing.T) {
	t.Parallel()

	d := NewRewindConfirm(newHoverCommon(), "source", "msg-user", "prompt text")
	require.Equal(t, RewindConfirmID, d.ID())
	require.Contains(t, dialogText(d), "Rewind here?")
	require.Contains(t, dialogText(d), "Rewind")
	require.Contains(t, dialogText(d), "Cancel")

	// The default selected option is Cancel, so enter closes without
	// confirming.
	action := d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	_, ok := action.(ActionClose)
	require.True(t, ok, "default enter must cancel, got %T", action)

	// Escape and n cancel too.
	for _, key := range []tea.KeyPressMsg{
		{Code: tea.KeyEsc},
		{Code: 'n', Text: "n"},
		{Code: 'N', Text: "N"},
	} {
		action := d.HandleMsg(key)
		_, ok := action.(ActionClose)
		require.True(t, ok, "%q must cancel, got %T", key.String(), action)
	}
}

func TestRewindConfirmConfirmsWithSnapshot(t *testing.T) {
	t.Parallel()

	d := NewRewindConfirm(newHoverCommon(), "source", "msg-user", "prompt text")

	action := d.HandleMsg(tea.KeyPressMsg{Code: 'y', Text: "y"})
	confirm, ok := action.(ActionConfirmRewind)
	require.True(t, ok, "y must confirm, got %T", action)
	require.Equal(t, ActionConfirmRewind{
		SessionID: "source",
		MessageID: "msg-user",
		Prompt:    "prompt text",
	}, confirm)

	// Toggling to the Rewind button and pressing enter confirms as well.
	d = NewRewindConfirm(newHoverCommon(), "source", "msg-user", "prompt text")
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyRight}))
	action = d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	confirm, ok = action.(ActionConfirmRewind)
	require.True(t, ok, "enter on Rewind must confirm, got %T", action)
	require.Equal(t, "msg-user", confirm.MessageID)
}

func TestRewindConfirmMouseButtons(t *testing.T) {
	t.Parallel()

	d := NewRewindConfirm(newHoverCommon(), "source", "msg-user", "prompt text")
	drawHoverDialog(d)

	// Clicking outside the buttons does nothing.
	require.Nil(t, d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: 0, Y: 0, Button: tea.MouseLeft})))

	cancelX, cancelY := findConfirmButton(t, d, 1)
	action := d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: cancelX, Y: cancelY, Button: tea.MouseLeft}))
	_, ok := action.(ActionClose)
	require.True(t, ok, "clicking Cancel must close, got %T", action)

	confirmX, confirmY := findConfirmButton(t, d, 0)
	action = d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: confirmX, Y: confirmY, Button: tea.MouseLeft}))
	confirm, ok := action.(ActionConfirmRewind)
	require.True(t, ok, "clicking Rewind must confirm, got %T", action)
	require.Equal(t, "source", confirm.SessionID)
	require.Equal(t, "msg-user", confirm.MessageID)
}
