package dialog

import (
	"testing"

	ta "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"
)

func TestCommandsPaletteHasNativeQueueActions(t *testing.T) {
	t.Parallel()

	com := newHoverCommon()
	d, err := NewCommands(com, "sess", true, false, true, false, nil)
	require.NoError(t, err)
	titles := commandTitles(d)
	require.Contains(t, titles, "Steer Prompt")
	require.Contains(t, titles, "Clear Queue")

	// Without a session or queue, the queue-only entries stay hidden.
	d, err = NewCommands(com, "", false, false, false, false, nil)
	require.NoError(t, err)
	titles = commandTitles(d)
	require.NotContains(t, titles, "Steer Prompt")
	require.NotContains(t, titles, "Clear Queue")
}

func TestQueueEditDialogPrefillsAndValidates(t *testing.T) {
	t.Parallel()

	com := newHoverCommon()
	d := NewQueueEdit(com, "item-1", "first\nsecond")
	require.Equal(t, QueueEditID, d.ID())
	require.Equal(t, "first second", d.input.Value())

	// Empty content is rejected without producing an action.
	d.input.SetValue("   ")
	require.Nil(t, d.HandleMsg(ta.KeyPressMsg{Code: ta.KeyEnter}))
	d.err = ""
	d.input.SetValue("revised")
	action := d.HandleMsg(ta.KeyPressMsg{Code: ta.KeyEnter})
	edit, ok := action.(ActionQueueEdit)
	require.True(t, ok)
	require.Equal(t, "item-1", edit.ItemID)
	require.Equal(t, "revised", edit.Content)
}
