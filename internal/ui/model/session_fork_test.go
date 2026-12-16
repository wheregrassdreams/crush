package model

import (
	"context"
	"errors"
	"testing"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
)

// forkUIWorkspace is a workspace with the optional SessionForkHost
// capability, so the fork command and the resulting session switch can run
// without an ACP agent.
type forkUIWorkspace struct {
	workspace.Workspace

	canFork bool
	forked  session.Session
	forkErr error
	calls   int
	current string
}

func (w *forkUIWorkspace) CanForkSession() bool { return w.canFork }

// sidebandForkUIWorkspace models an ACP workspace whose sideband session-cut
// feature can fork whole sessions while the ACP strategy table still reports
// session/fork unavailable.
type sidebandForkUIWorkspace struct {
	*forkUIWorkspace
}

func (*sidebandForkUIWorkspace) Resolve(workspace.Action) (workspace.Strategy, error) {
	return workspace.Strategy{}, errors.New("session/fork is not advertised")
}

func (*sidebandForkUIWorkspace) ResolveForSession(workspace.Action, string) (workspace.Strategy, error) {
	return workspace.Strategy{}, errors.New("session/fork is not advertised")
}

func (w *forkUIWorkspace) ForkSession(context.Context, string) (session.Session, error) {
	w.calls++
	return w.forked, w.forkErr
}

func (w *forkUIWorkspace) SetCurrentSession(_ context.Context, sessionID string) error {
	w.current = sessionID
	return nil
}

func (w *forkUIWorkspace) GetSession(_ context.Context, sessionID string) (session.Session, error) {
	if w.forked.ID == sessionID {
		return w.forked, nil
	}
	return session.Session{ID: sessionID}, nil
}

func (w *forkUIWorkspace) ListMessages(context.Context, string) ([]message.Message, error) {
	return nil, nil
}

func (w *forkUIWorkspace) AgentModel() workspace.AgentModel {
	return workspace.AgentModel{Agent: "acp"}
}

func (w *forkUIWorkspace) AgentIsReady() bool             { return true }
func (w *forkUIWorkspace) AgentIsBusy() bool              { return false }
func (w *forkUIWorkspace) AgentIsSessionBusy(string) bool { return false }

func (w *forkUIWorkspace) PermissionMode() permission.PermissionMode {
	return permission.PermissionModeNormal
}

func (w *forkUIWorkspace) AgentQueuedPromptsList(string) []string { return nil }
func (w *forkUIWorkspace) Config() *config.Config                 { return nil }
func (w *forkUIWorkspace) WorkingDir() string                     { return "/tmp/crush-test" }

// TestForkCommandWarnsForUnsupportedAgent pins honest degradation: the
// command reports why it cannot fork instead of doing nothing or hiding.
func TestForkCommandWarnsForUnsupportedAgent(t *testing.T) {
	t.Parallel()

	ws := &forkUIWorkspace{canFork: false}
	u := newAgentRefreshUI(ws)
	u.session = &session.Session{ID: "parent"}

	msg := u.forkSession()()
	info, ok := msg.(util.InfoMsg)
	require.True(t, ok, "an unsupported agent must report a warning, got %T", msg)
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "does not support forking")
	require.Zero(t, ws.calls, "the agent must not be asked to fork")
}

// TestForkCommandWarnsWithoutHost covers workspaces that do not implement the
// optional capability at all.
func TestForkCommandWarnsWithoutHost(t *testing.T) {
	t.Parallel()

	u := newAgentRefreshUI(&sessionModelWorkspace{})
	u.session = &session.Session{ID: "parent"}

	msg := u.forkSession()()
	info, ok := msg.(util.InfoMsg)
	require.True(t, ok, "a workspace without the host must report a warning, got %T", msg)
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "does not support forking")
}

// TestForkCommandRequiresSession pins that the palette entry is actionable
// without a session but explains what is missing.
func TestForkCommandRequiresSession(t *testing.T) {
	t.Parallel()

	ws := &forkUIWorkspace{canFork: true}
	u := newAgentRefreshUI(ws)

	msg := u.forkSession()()
	info, ok := msg.(util.InfoMsg)
	require.True(t, ok, "no session must report a warning, got %T", msg)
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "No active session")
	require.Zero(t, ws.calls)
}

// TestForkSuccessLoadsAndSelectsSession covers the UI half of a successful
// fork: the returned session is loaded, reported as current, and becomes the
// active session.
func TestForkSuccessLoadsAndSelectsSession(t *testing.T) {
	t.Parallel()

	ws := &forkUIWorkspace{
		canFork: true,
		forked:  session.Session{ID: "child", Title: "Parent work (fork)"},
	}
	u := newAgentRefreshUI(ws)
	u.session = &session.Session{ID: "parent"}

	msg := u.forkSession()()
	forked, ok := msg.(forkSessionMsg)
	require.True(t, ok, "a successful fork must return forkSessionMsg, got %T", msg)
	require.NoError(t, forked.err)
	require.Equal(t, "child", forked.session.ID)

	_, cmd := u.Update(forked)
	runForkCmds(u, cmd)

	require.Equal(t, 1, ws.calls)
	require.Equal(t, "child", ws.current,
		"the fork must be reported as the current session")
	require.NotNil(t, u.session)
	require.Equal(t, "child", u.session.ID, "the UI must select the forked session")
	require.Equal(t, "Parent work (fork)", u.session.Title)
}

// TestForkErrorReportsWithoutSwitching pins that a failed fork leaves the
// current session alone and surfaces the error.
func TestForkErrorReportsWithoutSwitching(t *testing.T) {
	t.Parallel()

	ws := &forkUIWorkspace{canFork: true, forkErr: workspace.ErrACPUnsupported}
	u := newAgentRefreshUI(ws)
	u.session = &session.Session{ID: "parent"}

	msg := u.forkSession()()
	forked, ok := msg.(forkSessionMsg)
	require.True(t, ok)
	require.ErrorIs(t, forked.err, workspace.ErrACPUnsupported)

	_, cmd := u.Update(forked)
	runCmds(u, cmd)

	require.Equal(t, "parent", u.session.ID, "a failed fork must not switch sessions")
	require.Zero(t, ws.current)
}

// TestForkSessionPaletteUsesSidebandForkDespiteACPStrategyUnavailable pins
// that the UI honors SessionForkHost.CanForkSession instead of gating on the
// ACP strategy table first, so sideband whole-session forks remain reachable
// from the command palette.
func TestForkSessionPaletteUsesSidebandForkDespiteACPStrategyUnavailable(t *testing.T) {
	t.Parallel()

	ws := &sidebandForkUIWorkspace{forkUIWorkspace: &forkUIWorkspace{
		canFork: true,
		forked:  session.Session{ID: "child", Title: "Parent work (fork)"},
	}}
	u := newAgentRefreshUI(ws)
	u.session = &session.Session{ID: "parent"}

	cmd := dispatchDialogAction(u, dialog.ActionForkSession{})
	require.NotNil(t, cmd, "Fork Session palette action must schedule a fork")
	driveForkCmd(u, cmd)

	require.Equal(t, 1, ws.calls, "the sideband-capable fork host must be called")
	require.Equal(t, "child", ws.current, "the fork must become the current session")
	require.NotNil(t, u.session)
	require.Equal(t, "child", u.session.ID)
	require.Equal(t, "Parent work (fork)", u.session.Title)
}

// TestForkSessionPaletteWarnsWhenNeitherSidebandNorACPForkIsAvailable pins
// the honest warning when both paths are unavailable.
func TestForkSessionPaletteWarnsWhenNeitherSidebandNorACPForkIsAvailable(t *testing.T) {
	t.Parallel()

	ws := &sidebandForkUIWorkspace{forkUIWorkspace: &forkUIWorkspace{canFork: false}}
	u := newAgentRefreshUI(ws)
	u.session = &session.Session{ID: "parent"}

	cmd := dispatchDialogAction(u, dialog.ActionForkSession{})
	require.NotNil(t, cmd)
	infos := collectInfoCmds(cmd)
	require.NotEmpty(t, infos, "unavailable fork must report a warning")
	require.Equal(t, util.InfoTypeWarn, infos[0].Type)
	require.Contains(t, infos[0].Msg, "does not support forking")
	require.Zero(t, ws.calls)
	require.Equal(t, "parent", u.session.ID)
}

// driveForkCmd executes the command tree produced by the Fork Session palette
// action, feeding forkSessionMsg and the resulting load back through Update.
func driveForkCmd(u *UI, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			driveForkCmd(u, c)
		}
	case forkSessionMsg:
		_, next := u.Update(msg)
		runForkCmds(u, next)
	case loadSessionMsg:
		_, next := u.Update(msg)
		runCmds(u, next)
	}
}

// TestCompactActionTogglesLayoutOnly pins that the Compact palette entry is
// the existing layout toggle: it persists the preference and never starts an
// agent turn or touches the session.
func TestCompactActionTogglesLayoutOnly(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	ws := &testWorkspace{cfg: &config.Config{}}
	com := &common.Common{Workspace: ws, Styles: &sty}
	keyMap := DefaultKeyMap()
	u := &UI{
		com:         com,
		keyMap:      keyMap,
		state:       uiChat,
		focus:       uiFocusEditor,
		session:     &session.Session{ID: "sess-1"},
		chat:        NewChat(com, config.ScrollbarDefault),
		textarea:    textarea.New(),
		dialog:      dialog.NewOverlay(),
		attachments: attachments.New(nil),
		width:       140,
		height:      45,
	}
	u.status = NewStatus(com, u)

	u.dialog.OpenDialog(&fixedActionDialog{action: dialog.ActionToggleCompactMode{}})
	_, cmd := u.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	runCmds(u, cmd)

	require.True(t, u.forceCompactMode)
	require.True(t, u.isCompact)
	require.Equal(t, []bool{true}, ws.compactCalls)
	require.Empty(t, ws.runPrompts, "compact mode is a layout preference, not an agent turn")
	require.Equal(t, "sess-1", u.session.ID, "compact mode must not change the session")

	// Running it again restores the full layout through the same path.
	_, cmd = u.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	runCmds(u, cmd)
	require.False(t, u.forceCompactMode)
	require.False(t, u.isCompact)
	require.Equal(t, []bool{true, false}, ws.compactCalls)
}

// fixedActionDialog returns a preset action for any message, standing in for
// the command palette so the test drives Update's real dialog routing.
type fixedActionDialog struct {
	action dialog.Action
}

func (d *fixedActionDialog) ID() string { return "test-fixed-action" }

func (d *fixedActionDialog) HandleMsg(tea.Msg) dialog.Action { return d.action }

func (d *fixedActionDialog) Draw(uv.Screen, uv.Rectangle) *tea.Cursor { return nil }

// runForkCmds executes the commands a forkSessionMsg schedules, feeding the
// loadSessionMsg back through Update the way the program loop does.
func runForkCmds(u *UI, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			runForkCmds(u, c)
		}
	case loadSessionMsg:
		_, next := u.Update(msg)
		runCmds(u, next)
	}
}
