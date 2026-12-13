package dialog

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"
)

func TestInfoDialogRendersAndCloses(t *testing.T) {
	t.Parallel()

	d := NewInfo(newHoverCommon(), "Session Status", "Session:   sess-1\nMessages:  2")
	rendered := dialogText(d)
	require.Contains(t, rendered, "Session Status")
	require.Contains(t, rendered, "sess-1")
	require.Contains(t, rendered, "Messages:  2")

	for _, key := range []tea.KeyPressMsg{
		{Code: tea.KeyEscape},
		{Code: tea.KeyEnter},
		{Code: 'q', Text: "q"},
	} {
		_, ok := d.HandleMsg(key).(ActionClose)
		require.True(t, ok, "%q must close the info dialog", key.String())
	}
}

func TestRenameSessionDialogConfirmsTitle(t *testing.T) {
	t.Parallel()

	d := NewRenameSession(newHoverCommon(), "Old title")
	require.Equal(t, "Old title", d.input.Value())
	require.Contains(t, dialogText(d), "Rename Session")

	d.input.SetValue("  New title  ")
	action := d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	rename, ok := action.(ActionRenameSession)
	require.True(t, ok, "enter must submit the title, got %T", action)
	require.Equal(t, "New title", rename.Title)
}

func TestRenameSessionDialogRejectsEmptyTitle(t *testing.T) {
	t.Parallel()

	d := NewRenameSession(newHoverCommon(), "")
	d.input.SetValue("   ")
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}))
	require.NotEmpty(t, d.err)
	require.Contains(t, dialogText(d), "Session title cannot be empty.")

	_, ok := d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEscape}).(ActionClose)
	require.True(t, ok)
}
