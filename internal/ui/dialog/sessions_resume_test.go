package dialog

import (
	"context"
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

// resumeTestWorkspace reports the agent identity and resume capabilities the
// picker needs to preflight a selection.
type resumeTestWorkspace struct {
	workspace.Workspace
	sessions []session.Session
	load     bool
	resume   bool
}

func (w *resumeTestWorkspace) ListSessions(context.Context) ([]session.Session, error) {
	return w.sessions, nil
}

func (w *resumeTestWorkspace) AgentIsReady() bool { return false }

func (w *resumeTestWorkspace) AgentIdentity() (name, title, version, profileID string, nativeQueue bool) {
	return "dsh", "DSH", "1.0.0", "generic", false
}

func (w *resumeTestWorkspace) AgentExtensions() []string { return nil }

func (w *resumeTestWorkspace) AgentSkillPrefix() string { return "" }

func (w *resumeTestWorkspace) SessionResumeCapabilities() (load, resume bool) {
	return w.load, w.resume
}

var (
	_ workspace.Workspace         = (*resumeTestWorkspace)(nil)
	_ workspace.AgentProfileHost  = (*resumeTestWorkspace)(nil)
	_ workspace.SessionResumeHost = (*resumeTestWorkspace)(nil)
)

func newResumeTestDialog(t *testing.T, load, resume bool) *Session {
	t.Helper()

	sty := styles.CharmtonePantera()
	dialog, err := NewSessions(&common.Common{
		Workspace: &resumeTestWorkspace{
			sessions: []session.Session{
				{ID: "s1", Title: "First", Cwd: "/tmp/project"},
				{ID: "s2", Title: "Second", Cwd: "/tmp/project"},
			},
			load:   load,
			resume: resume,
		},
		Styles: &sty,
	}, "s1")
	require.NoError(t, err)
	return dialog
}

func drawResumeTestDialog(t *testing.T, dialog *Session) string {
	t.Helper()

	scr := uv.NewScreenBuffer(100, 40)
	dialog.Draw(scr, image.Rect(0, 0, 100, 40))
	return commandsScreenText(scr)
}

func TestSessionsBannerExplainsUnsupportedAgent(t *testing.T) {
	t.Parallel()

	rendered := drawResumeTestDialog(t, newResumeTestDialog(t, false, false))
	require.Contains(t, rendered, "cannot be resumed by DSH")
	require.Contains(t, rendered, "these rows cannot be reopened")
}

func TestSessionsBannerNamesAgentWhenResumeWorks(t *testing.T) {
	t.Parallel()

	rendered := drawResumeTestDialog(t, newResumeTestDialog(t, true, false))
	require.Contains(t, rendered, "Resume sessions with DSH")
	require.NotContains(t, rendered, "cannot resume")
}

func TestSessionsUnsupportedCannotBeSelected(t *testing.T) {
	t.Parallel()

	dialog := newResumeTestDialog(t, false, false)
	action := dialog.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})

	cmdAction, ok := action.(ActionCmd)
	require.True(t, ok, "a blocked session must not produce a selection: %#v", action)
	require.NotNil(t, cmdAction.Cmd)

	msg, ok := cmdAction.Cmd().(util.InfoMsg)
	require.True(t, ok)
	require.Equal(t, util.InfoTypeWarn, msg.Type)
	require.Contains(t, msg.Msg, "cannot be resumed")
}

func TestSessionsUnsupportedDoubleClickCannotSelect(t *testing.T) {
	t.Parallel()

	dialog := newResumeTestDialog(t, false, false)
	scr := uv.NewScreenBuffer(100, 40)
	dialog.Draw(scr, image.Rect(0, 0, 100, 40))
	area := dialog.sessionListArea()
	click := tea.MouseClickMsg(tea.Mouse{
		X:      area.Min.X,
		Y:      area.Min.Y + 1,
		Button: tea.MouseLeft,
	})

	require.Nil(t, dialog.HandleMsg(click))
	require.Equal(t, "s2", dialog.selectedSessionItem().ID(), "the banner must not shift the list hit area")
	action := dialog.HandleMsg(click)

	_, selected := action.(ActionSelectSession)
	require.False(t, selected, "double-clicking a blocked session must not select it")
	cmdAction, ok := action.(ActionCmd)
	require.True(t, ok, "double-clicking a blocked session must not select it: %#v", action)
	require.NotNil(t, cmdAction.Cmd)
}

func TestSessionsSupportedSessionStillSelects(t *testing.T) {
	t.Parallel()

	dialog := newResumeTestDialog(t, true, false)
	action := dialog.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})

	selected, ok := action.(ActionSelectSession)
	require.True(t, ok, "a resumable session must stay selectable: %#v", action)
	require.Equal(t, "s1", selected.Session.ID)
}
