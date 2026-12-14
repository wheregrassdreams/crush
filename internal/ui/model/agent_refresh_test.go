package model

import (
	"context"
	"slices"
	"testing"

	"charm.land/bubbles/v2/textarea"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/workspace"
)

// sessionModelWorkspace is a workspace whose AgentModel resolves from the
// session the UI last reported through SetCurrentSession, matching how a
// real workspace answers for the session the client is viewing. It records
// every call order so tests can pin the report-before-load ordering.
type sessionModelWorkspace struct {
	workspace.Workspace

	models  map[string]workspace.AgentModel
	current string
	calls   []string
}

func (w *sessionModelWorkspace) SetCurrentSession(_ context.Context, sessionID string) error {
	w.calls = append(w.calls, "SetCurrentSession")
	w.current = sessionID
	return nil
}

func (w *sessionModelWorkspace) GetSession(_ context.Context, sessionID string) (session.Session, error) {
	w.calls = append(w.calls, "GetSession")
	return session.Session{ID: sessionID}, nil
}

func (w *sessionModelWorkspace) ListMessages(context.Context, string) ([]message.Message, error) {
	w.calls = append(w.calls, "ListMessages")
	return nil, nil
}

func (w *sessionModelWorkspace) AgentModel() workspace.AgentModel {
	w.calls = append(w.calls, "AgentModel")
	if model, ok := w.models[w.current]; ok {
		return model
	}
	// A session that advertises no model options still reports its agent,
	// exactly as the ACP workspace's agent-only fallback does.
	return workspace.AgentModel{Agent: "acp"}
}

func (w *sessionModelWorkspace) AgentIsReady() bool             { return true }
func (w *sessionModelWorkspace) AgentIsBusy() bool              { return false }
func (w *sessionModelWorkspace) AgentIsSessionBusy(string) bool { return false }

func (w *sessionModelWorkspace) PermissionMode() permission.PermissionMode {
	return permission.PermissionModeNormal
}

func (w *sessionModelWorkspace) AgentQueuedPromptsList(string) []string { return nil }
func (w *sessionModelWorkspace) WorkingDir() string                     { return "/tmp/crush-test" }
func (w *sessionModelWorkspace) Config() *config.Config                 { return nil }

// newAgentRefreshUI builds a UI wired to ws with enough state for Update and
// modelInfo to run end to end.
func newAgentRefreshUI(ws workspace.Workspace) *UI {
	com := common.DefaultCommon(ws)
	u := &UI{
		com:         com,
		status:      NewStatus(com, nil),
		chat:        NewChat(com, config.ScrollbarDefault),
		textarea:    textarea.New(),
		state:       uiChat,
		focus:       uiFocusEditor,
		width:       140,
		height:      45,
		keyMap:      DefaultKeyMap(),
		dialog:      dialog.NewOverlay(),
		attachments: attachments.New(nil, attachments.Keymap{}),
	}
	u.agentReady = true
	return u
}

// switchSession runs the real session-switch command, feeds its result back
// through Update, and drains the off-thread refreshes it scheduled.
func switchSession(t *testing.T, u *UI, sessionID string) {
	t.Helper()
	msg, ok := u.loadSession(sessionID)().(loadSessionMsg)
	require.True(t, ok, "loadSession must return a loadSessionMsg")
	_, cmd := u.Update(msg)
	runCmds(u, cmd)
}

// TestSessionSwitchRefreshesAgentModel pins the session-switch label fix:
// loading a session must re-read the agent/model the workspace resolves for
// that session, in both directions, and the current-session report must land
// before the load asks for it.
func TestSessionSwitchRefreshesAgentModel(t *testing.T) {
	pinTTLs(t)

	modelA := workspace.AgentModel{
		Agent:    config.AgentCoder,
		Name:     "Model A",
		ModelCfg: workspace.ModelCfg{Model: "model-a"},
	}
	modelB := workspace.AgentModel{
		Agent:    config.AgentCoder,
		Name:     "Model B",
		ModelCfg: workspace.ModelCfg{Model: "model-b"},
	}
	ws := &sessionModelWorkspace{models: map[string]workspace.AgentModel{
		"s1": modelA,
		"s2": modelB,
	}}
	u := newAgentRefreshUI(ws)

	switchSession(t, u, "s1")
	require.Equal(t, modelA, u.agentModel, "loading session 1 must memoize its model")
	require.Contains(t, ansi.Strip(u.modelInfo(60)), "Model A")

	ws.calls = nil
	switchSession(t, u, "s2")
	require.Equal(t, "s2", ws.current)
	require.Less(t, slices.Index(ws.calls, "SetCurrentSession"), slices.Index(ws.calls, "GetSession"),
		"the current-session report must land before the session is loaded")
	require.Less(t, slices.Index(ws.calls, "GetSession"), slices.Index(ws.calls, "AgentModel"),
		"the model must be read after the session is loaded")
	require.Equal(t, modelB, u.agentModel, "switching to session 2 must replace the memoized model")
	info := ansi.Strip(u.modelInfo(60))
	require.Contains(t, info, "Model B")
	require.NotContains(t, info, "Model A", "the sidebar/header must not keep the previous session's model")

	ws.calls = nil
	switchSession(t, u, "s1")
	require.Equal(t, "s1", ws.current)
	require.Equal(t, modelA, u.agentModel, "switching back must restore session 1's model")
	info = ansi.Strip(u.modelInfo(60))
	require.Contains(t, info, "Model A")
	require.NotContains(t, info, "Model B", "switching back must not keep session 2's model")
}

// TestSessionSwitchToSessionWithoutModelOptionsClearsLabel pins that a
// session which advertises no model options drops the previous session's
// model name instead of rendering it as if it still applied.
func TestSessionSwitchToSessionWithoutModelOptionsClearsLabel(t *testing.T) {
	pinTTLs(t)

	ws := &sessionModelWorkspace{models: map[string]workspace.AgentModel{
		"s1": {
			Agent:    config.AgentCoder,
			Name:     "Model A",
			ModelCfg: workspace.ModelCfg{Model: "model-a"},
		},
	}}
	u := newAgentRefreshUI(ws)

	switchSession(t, u, "s1")
	require.Equal(t, "Model A", u.agentModel.Name)

	switchSession(t, u, "s2")
	require.Empty(t, u.agentModel.Name,
		"a session with no model options must not keep the previous model name")
	require.Equal(t, "acp", u.agentModel.Agent,
		"the agent-only fallback must still be shown")
	info := ansi.Strip(u.modelInfo(60))
	require.NotContains(t, info, "Model A")
	require.Contains(t, info, "acp")
}
