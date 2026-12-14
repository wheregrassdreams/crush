package dialog

import (
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

// deleteCapWorkspace adds the optional delete capability to the resume test
// workspace.
type deleteCapWorkspace struct {
	*resumeTestWorkspace
	deleteSupported bool
}

func (w *deleteCapWorkspace) SessionDeleteCapabilities() bool {
	return w.deleteSupported
}

var _ workspace.SessionDeleteHost = (*deleteCapWorkspace)(nil)

func newDeleteCapDialog(t *testing.T, deleteSupported bool) *Session {
	t.Helper()

	sty := styles.CharmtonePantera()
	base := &resumeTestWorkspace{
		sessions: []session.Session{{ID: "s1", Title: "First"}},
		load:     true,
	}
	dialog, err := NewSessions(&common.Common{
		Workspace: &deleteCapWorkspace{
			resumeTestWorkspace: base,
			deleteSupported:     deleteSupported,
		},
		Styles: &sty,
	}, "s1")
	require.NoError(t, err)
	return dialog
}

func TestSessionsCloseOnlyUsesHideWording(t *testing.T) {
	t.Parallel()

	dialog := newDeleteCapDialog(t, false)
	require.Equal(t, "hide", dialog.keyMap.Delete.Help().Desc)
	require.Equal(t, "hide", dialog.keyMap.ConfirmDelete.Help().Desc)

	dialog.HandleMsg(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	require.Equal(t, sessionsModeDeleting, dialog.sessionsMode)

	scr := uv.NewScreenBuffer(100, 40)
	dialog.Draw(scr, image.Rect(0, 0, 100, 40))
	rendered := commandsScreenText(scr)
	require.Contains(t, rendered, "Hide this session")
	require.Contains(t, rendered, "still exists on the agent")
	require.NotContains(t, rendered, "Delete this session?")
}

func TestSessionsDeleteCapableUsesDeleteWording(t *testing.T) {
	t.Parallel()

	dialog := newDeleteCapDialog(t, true)
	require.Equal(t, "delete", dialog.keyMap.Delete.Help().Desc)
	require.Equal(t, "delete", dialog.keyMap.ConfirmDelete.Help().Desc)

	dialog.HandleMsg(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	require.Equal(t, sessionsModeDeleting, dialog.sessionsMode)

	scr := uv.NewScreenBuffer(100, 40)
	dialog.Draw(scr, image.Rect(0, 0, 100, 40))
	rendered := commandsScreenText(scr)
	require.Contains(t, rendered, "Delete this session?")
	require.NotContains(t, rendered, "still exists on the agent")
}

func TestSessionsDeleteKeybindingStillWorks(t *testing.T) {
	t.Parallel()

	dialog := newDeleteCapDialog(t, false)
	dialog.HandleMsg(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	require.Equal(t, sessionsModeDeleting, dialog.sessionsMode)
	action := dialog.HandleMsg(tea.KeyPressMsg{Code: 'y'})
	require.Equal(t, sessionsModeNormal, dialog.sessionsMode)
	cmdAction, ok := action.(ActionCmd)
	require.True(t, ok, "confirming must still trigger deletion: %#v", action)
	require.NotNil(t, cmdAction.Cmd)
}
