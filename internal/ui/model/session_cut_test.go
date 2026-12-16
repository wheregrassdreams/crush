package model

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/sideband"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

// cutUIWorkspace is a workspace with the optional SessionCutHost capability.
// It records the anchor IDs the UI passes and serves the source and branch
// sessions through the normal load path so the whole fork/rewind flow runs
// through Update without an ACP agent.
type cutUIWorkspace struct {
	workspace.Workspace

	canCut bool
	// sessions and messages model the workspace's local store. source is
	// seeded by newCutUIWorkspace and must never be mutated by the UI.
	sessions map[string]session.Session
	messages map[string][]message.Message
	current  string

	forkCalls     int
	forkSessionID string
	forkMessageID string
	forkResult    session.Session
	forkErr       error

	rewindCalls     int
	rewindSessionID string
	rewindMessageID string
	rewindResult    session.Session
	rewindPrompt    string
	rewindErr       error

	runPrompts []string
}

func newCutUIWorkspace(canCut bool) *cutUIWorkspace {
	return &cutUIWorkspace{
		canCut: canCut,
		sessions: map[string]session.Session{
			"source": {ID: "source", Title: "Source session"},
		},
		messages: map[string][]message.Message{
			"source": {
				{
					ID:        "msg-user-1",
					Role:      message.User,
					SessionID: "source",
					Parts:     []message.ContentPart{message.TextContent{Text: "first prompt"}},
				},
				{
					ID:        "msg-assistant-1",
					Role:      message.Assistant,
					SessionID: "source",
					Parts:     []message.ContentPart{message.TextContent{Text: "first answer"}},
				},
				{
					ID:        "msg-user-2",
					Role:      message.User,
					SessionID: "source",
					Parts:     []message.ContentPart{message.TextContent{Text: "second prompt"}},
				},
			},
		},
	}
}

func (w *cutUIWorkspace) CanCutSession() bool { return w.canCut }

func (w *cutUIWorkspace) ForkSessionFrom(_ context.Context, sessionID, messageID string) (session.Session, error) {
	w.forkCalls++
	w.forkSessionID = sessionID
	w.forkMessageID = messageID
	if w.forkErr != nil {
		return session.Session{}, w.forkErr
	}
	w.registerBranch(w.forkResult)
	return w.forkResult, nil
}

func (w *cutUIWorkspace) RewindSessionTo(_ context.Context, sessionID, messageID string) (session.Session, string, error) {
	w.rewindCalls++
	w.rewindSessionID = sessionID
	w.rewindMessageID = messageID
	if w.rewindErr != nil {
		return session.Session{}, "", w.rewindErr
	}
	w.registerBranch(w.rewindResult)
	return w.rewindResult, w.rewindPrompt, nil
}

func (w *cutUIWorkspace) registerBranch(branch session.Session) {
	if branch.ID == "" {
		return
	}
	if _, exists := w.sessions[branch.ID]; !exists {
		w.sessions[branch.ID] = branch
	}
	if _, exists := w.messages[branch.ID]; !exists {
		w.messages[branch.ID] = nil
	}
}

func (w *cutUIWorkspace) SetCurrentSession(_ context.Context, sessionID string) error {
	w.current = sessionID
	return nil
}

func (w *cutUIWorkspace) GetSession(_ context.Context, sessionID string) (session.Session, error) {
	if sess, ok := w.sessions[sessionID]; ok {
		return sess, nil
	}
	return session.Session{}, errors.New("session not found")
}

func (w *cutUIWorkspace) ListMessages(_ context.Context, sessionID string) ([]message.Message, error) {
	return append([]message.Message(nil), w.messages[sessionID]...), nil
}

func (w *cutUIWorkspace) AgentRun(_ context.Context, _ string, prompt string, _ ...message.Attachment) error {
	w.runPrompts = append(w.runPrompts, prompt)
	return nil
}

func (w *cutUIWorkspace) AgentModel() workspace.AgentModel {
	return workspace.AgentModel{Agent: "acp"}
}

func (w *cutUIWorkspace) AgentIsReady() bool             { return true }
func (w *cutUIWorkspace) AgentIsBusy() bool              { return false }
func (w *cutUIWorkspace) AgentIsSessionBusy(string) bool { return false }

func (w *cutUIWorkspace) PermissionMode() permission.PermissionMode {
	return permission.PermissionModeNormal
}

func (w *cutUIWorkspace) AgentQueuedPromptsList(string) []string { return nil }
func (w *cutUIWorkspace) Config() *config.Config                 { return nil }
func (w *cutUIWorkspace) WorkingDir() string                     { return "/tmp/crush-test" }

// newCutTestUI builds a chat UI with source active and the workspace wired.
func newCutTestUI(t *testing.T, ws workspace.Workspace) *UI {
	t.Helper()
	u := newAgentRefreshUI(ws)
	u.session = &session.Session{ID: "source", Title: "Source session"}
	u.updateLayoutAndSize()
	return u
}

// runCutCmds drives the async commands produced by a cut action: the
// host call, the sessionCutMsg result, and the branch session load, feeding
// loadSessionMsg back through Update like the program loop.
func runCutCmds(t *testing.T, u *UI, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			runCutCmds(t, u, c)
		}
	case sessionCutMsg:
		_, next := u.Update(msg)
		runCutCmds(t, u, next)
	case loadSessionMsg:
		_, next := u.Update(msg)
		runCmds(u, next)
	}
}

// collectInfoCmds executes a command tree and returns every info message so
// warning assertions can inspect what the UI reported.
func collectInfoCmds(cmd tea.Cmd) []util.InfoMsg {
	if cmd == nil {
		return nil
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		var out []util.InfoMsg
		for _, c := range msg {
			out = append(out, collectInfoCmds(c)...)
		}
		return out
	case util.InfoMsg:
		return []util.InfoMsg{msg}
	}
	return nil
}

func TestForkHereCallsHostWithAnchorAndLoadsBranch(t *testing.T) {
	t.Parallel()

	ws := newCutUIWorkspace(true)
	ws.forkResult = session.Session{ID: "fork-branch", Title: "Source session (fork)"}
	ws.sessions["fork-branch"] = ws.forkResult
	sourceMessages := append([]message.Message(nil), ws.messages["source"]...)

	u := newCutTestUI(t, ws)
	u.textarea.SetValue("keep my draft")

	cmd := u.handleMessageAction(dialog.ActionMessageAction{
		ItemID: "msg-user-2",
		Kind:   dialog.MessageActionForkHere,
		Text:   "second prompt",
	})
	require.NotNil(t, cmd)
	msg := cmd()
	cut, ok := msg.(sessionCutMsg)
	require.True(t, ok, "fork must produce sessionCutMsg, got %T", msg)
	require.NoError(t, cut.err)
	require.True(t, cut.fork)
	require.Equal(t, "fork-branch", cut.session.ID)

	_, loadCmd := u.Update(cut)
	runCutCmds(t, u, loadCmd)

	require.Equal(t, 1, ws.forkCalls)
	require.Equal(t, "source", ws.forkSessionID)
	require.Equal(t, "msg-user-2", ws.forkMessageID)
	require.Zero(t, ws.rewindCalls)
	require.Equal(t, "fork-branch", u.session.ID, "the UI must select the forked branch")
	require.Equal(t, "fork-branch", ws.current, "the branch must be reported as current")
	require.Equal(t, "keep my draft", u.textarea.Value(), "fork must not touch the composer")
	require.Empty(t, ws.runPrompts, "fork must not send a prompt")

	// The source session stays in the store untouched.
	source, ok := ws.sessions["source"]
	require.True(t, ok, "the source session must remain available")
	require.Equal(t, "Source session", source.Title)
	require.Equal(t, sourceMessages, ws.messages["source"], "the source transcript must be untouched")
}

func TestRewindHereConfirmsThenLoadsBranchAndRestoresPrompt(t *testing.T) {
	t.Parallel()

	ws := newCutUIWorkspace(true)
	ws.rewindResult = session.Session{ID: "rewind-branch", Title: "Source session (rewound)"}
	ws.sessions["rewind-branch"] = ws.rewindResult
	ws.rewindPrompt = "second prompt"

	u := newCutTestUI(t, ws)
	u.textarea.SetValue("stale draft")
	u.focus = uiFocusMain

	cmd := u.handleMessageAction(dialog.ActionMessageAction{
		ItemID: "msg-user-2",
		Kind:   dialog.MessageActionRewindHere,
		Text:   "second prompt",
	})
	require.Nil(t, cmd, "opening the confirmation dialog must not call the host yet")
	require.True(t, u.dialog.ContainsDialog(dialog.RewindConfirmID),
		"rewind must ask for confirmation before replacing the session")
	require.Zero(t, ws.rewindCalls, "nothing may be cut before confirmation")
	require.Equal(t, "source", u.session.ID)

	_, confirmCmd := u.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	require.False(t, u.dialog.ContainsDialog(dialog.RewindConfirmID))
	runCutCmds(t, u, confirmCmd)

	require.Equal(t, 1, ws.rewindCalls)
	require.Equal(t, "source", ws.rewindSessionID)
	require.Equal(t, "msg-user-2", ws.rewindMessageID)
	require.Zero(t, ws.forkCalls)
	require.Equal(t, "rewind-branch", u.session.ID, "the UI must select the rewound branch")
	require.Equal(t, "rewind-branch", ws.current)
	require.Equal(t, "second prompt", u.textarea.Value(),
		"rewind must restore the selected prompt into the composer")
	require.Equal(t, uiFocusEditor, u.focus, "restored prompt must focus the composer")
	require.Empty(t, ws.runPrompts, "rewind must never auto-send the restored prompt")

	// The source session remains in the store untouched.
	source, ok := ws.sessions["source"]
	require.True(t, ok, "the source session must remain in the session list")
	require.Equal(t, "Source session", source.Title)
}

func TestRewindHereUsesMenuSnapshotWhenHostReturnsNoPrompt(t *testing.T) {
	t.Parallel()

	ws := newCutUIWorkspace(true)
	ws.rewindResult = session.Session{ID: "rewind-branch"}
	ws.sessions["rewind-branch"] = ws.rewindResult
	ws.rewindPrompt = ""

	u := newCutTestUI(t, ws)
	u.handleMessageAction(dialog.ActionMessageAction{
		ItemID: "msg-user-2",
		Kind:   dialog.MessageActionRewindHere,
		Text:   "snapshot prompt",
	})
	_, confirmCmd := u.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	runCutCmds(t, u, confirmCmd)

	require.Equal(t, "rewind-branch", u.session.ID)
	require.Equal(t, "snapshot prompt", u.textarea.Value())
	require.Empty(t, ws.runPrompts)
}

func TestRewindHereCancelLeavesEverythingUnchanged(t *testing.T) {
	t.Parallel()

	ws := newCutUIWorkspace(true)
	ws.rewindResult = session.Session{ID: "rewind-branch"}
	ws.rewindPrompt = "second prompt"

	u := newCutTestUI(t, ws)
	u.textarea.SetValue("draft")
	u.focus = uiFocusMain
	sourceMessages := append([]message.Message(nil), ws.messages["source"]...)

	u.handleMessageAction(dialog.ActionMessageAction{
		ItemID: "msg-user-2",
		Kind:   dialog.MessageActionRewindHere,
		Text:   "second prompt",
	})
	require.True(t, u.dialog.ContainsDialog(dialog.RewindConfirmID))

	// Escape cancels the confirmation dialog.
	u.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	require.False(t, u.dialog.ContainsDialog(dialog.RewindConfirmID))
	require.Zero(t, ws.rewindCalls)
	require.Equal(t, "source", u.session.ID)
	require.Equal(t, "source", ws.sessions["source"].ID)
	require.Equal(t, sourceMessages, ws.messages["source"])
	require.Equal(t, "draft", u.textarea.Value())
	require.Empty(t, ws.runPrompts)

	// The default (Cancel) is what enter activates too.
	u.handleMessageAction(dialog.ActionMessageAction{
		ItemID: "msg-user-2",
		Kind:   dialog.MessageActionRewindHere,
		Text:   "second prompt",
	})
	u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.False(t, u.dialog.ContainsDialog(dialog.RewindConfirmID))
	require.Zero(t, ws.rewindCalls)
	require.Equal(t, "source", u.session.ID)
	require.Equal(t, "draft", u.textarea.Value())
}

func TestForkHereUnsupportedAndMissingHostWarn(t *testing.T) {
	t.Parallel()

	t.Run("host reports capability false", func(t *testing.T) {
		t.Parallel()
		ws := newCutUIWorkspace(false)
		u := newCutTestUI(t, ws)

		cmd := u.handleMessageAction(dialog.ActionMessageAction{
			ItemID: "msg-user-2",
			Kind:   dialog.MessageActionForkHere,
			Text:   "second prompt",
		})
		require.NotNil(t, cmd)
		info, ok := cmd().(util.InfoMsg)
		require.True(t, ok, "unsupported fork must warn, got %T", cmd())
		require.Equal(t, util.InfoTypeWarn, info.Type)
		require.Contains(t, info.Msg, "does not support forking")
		require.Zero(t, ws.forkCalls, "the host must not be asked to fork")
		require.Equal(t, "source", u.session.ID)
	})

	t.Run("workspace does not implement host", func(t *testing.T) {
		t.Parallel()
		ws := &sessionModelWorkspace{}
		u := newCutTestUI(t, ws)

		cmd := u.handleMessageAction(dialog.ActionMessageAction{
			ItemID: "msg-user-2",
			Kind:   dialog.MessageActionForkHere,
			Text:   "second prompt",
		})
		require.NotNil(t, cmd)
		info, ok := cmd().(util.InfoMsg)
		require.True(t, ok, "missing host must warn, got %T", cmd())
		require.Equal(t, util.InfoTypeWarn, info.Type)
		require.Contains(t, info.Msg, "does not support forking")
		require.Equal(t, "source", u.session.ID)
	})
}

func TestRewindHereUnsupportedAndMissingHostWarn(t *testing.T) {
	t.Parallel()

	t.Run("host reports capability false", func(t *testing.T) {
		t.Parallel()
		ws := newCutUIWorkspace(false)
		u := newCutTestUI(t, ws)

		cmd := u.handleMessageAction(dialog.ActionMessageAction{
			ItemID: "msg-user-2",
			Kind:   dialog.MessageActionRewindHere,
			Text:   "second prompt",
		})
		require.NotNil(t, cmd)
		info, ok := cmd().(util.InfoMsg)
		require.True(t, ok, "unsupported rewind must warn, got %T", cmd())
		require.Equal(t, util.InfoTypeWarn, info.Type)
		require.Contains(t, info.Msg, "does not support rewinding")
		require.False(t, u.dialog.ContainsDialog(dialog.RewindConfirmID),
			"unsupported rewind must not open a confirmation dialog")
		require.Zero(t, ws.rewindCalls)
		require.Equal(t, "source", u.session.ID)
	})

	t.Run("workspace does not implement host", func(t *testing.T) {
		t.Parallel()
		ws := &sessionModelWorkspace{}
		u := newCutTestUI(t, ws)

		cmd := u.handleMessageAction(dialog.ActionMessageAction{
			ItemID: "msg-user-2",
			Kind:   dialog.MessageActionRewindHere,
			Text:   "second prompt",
		})
		require.NotNil(t, cmd)
		info, ok := cmd().(util.InfoMsg)
		require.True(t, ok, "missing host must warn, got %T", cmd())
		require.Equal(t, util.InfoTypeWarn, info.Type)
		require.Contains(t, info.Msg, "does not support rewinding")
		require.False(t, u.dialog.ContainsDialog(dialog.RewindConfirmID))
		require.Equal(t, "source", u.session.ID)
	})
}

func TestForkHereHostErrorWarnsAndKeepsOriginal(t *testing.T) {
	t.Parallel()

	ws := newCutUIWorkspace(true)
	ws.forkErr = errors.New("agent refused fork")
	u := newCutTestUI(t, ws)
	u.textarea.SetValue("draft")

	cmd := u.handleMessageAction(dialog.ActionMessageAction{
		ItemID: "msg-user-2",
		Kind:   dialog.MessageActionForkHere,
		Text:   "second prompt",
	})
	msg := cmd()
	cut, ok := msg.(sessionCutMsg)
	require.True(t, ok)
	require.ErrorContains(t, cut.err, "agent refused fork")
	require.Equal(t, 1, ws.forkCalls)

	_, next := u.Update(cut)
	infos := collectInfoCmds(next)
	require.NotEmpty(t, infos)
	require.Equal(t, util.InfoTypeWarn, infos[0].Type)
	require.Contains(t, infos[0].Msg, "Could not fork")
	require.Contains(t, infos[0].Msg, "agent refused fork")
	require.Equal(t, "source", u.session.ID, "a failed fork must keep the original session")
	require.Empty(t, ws.current)
	require.Equal(t, "draft", u.textarea.Value())
}

func TestForkHereMessageNotFoundWarnsAndKeepsOriginal(t *testing.T) {
	t.Parallel()

	ws := newCutUIWorkspace(true)
	ws.forkErr = &sideband.RPCError{
		Code:    sideband.CodeNotFound,
		Message: "message not found",
		Data:    json.RawMessage(`{"code":"MESSAGE_NOT_FOUND"}`),
	}
	u := newCutTestUI(t, ws)
	u.textarea.SetValue("keep this draft")

	cmd := u.handleMessageAction(dialog.ActionMessageAction{
		ItemID: "local-msg-id",
		Kind:   dialog.MessageActionForkHere,
		Text:   "second prompt",
	})
	require.NotNil(t, cmd)
	cut, ok := cmd().(sessionCutMsg)
	require.True(t, ok)
	require.Error(t, cut.err)

	_, next := u.Update(cut)
	infos := collectInfoCmds(next)
	require.NotEmpty(t, infos)
	require.Equal(t, util.InfoTypeWarn, infos[0].Type)
	require.Contains(t, infos[0].Msg, "Could not fork")
	require.Contains(t, infos[0].Msg, "MESSAGE_NOT_FOUND")
	require.Equal(t, "source", u.session.ID, "a missing DSH message must keep the source session active")
	require.Empty(t, ws.current)
	require.Equal(t, "keep this draft", u.textarea.Value())
}

func TestRewindHereHostErrorWarnsAndKeepsOriginal(t *testing.T) {
	t.Parallel()

	ws := newCutUIWorkspace(true)
	ws.rewindErr = errors.New("agent refused rewind")
	u := newCutTestUI(t, ws)
	u.textarea.SetValue("draft")

	u.handleMessageAction(dialog.ActionMessageAction{
		ItemID: "msg-user-2",
		Kind:   dialog.MessageActionRewindHere,
		Text:   "second prompt",
	})
	_, confirmCmd := u.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	require.NotNil(t, confirmCmd)

	// The host call is a command; execute it to get the error result.
	var cut sessionCutMsg
	var found bool
	var drive func(tea.Cmd)
	drive = func(cmd tea.Cmd) {
		if cmd == nil || found {
			return
		}
		switch msg := cmd().(type) {
		case tea.BatchMsg:
			for _, c := range msg {
				drive(c)
			}
		case sessionCutMsg:
			cut, found = msg, true
		}
	}
	drive(confirmCmd)
	require.True(t, found, "the confirmed rewind must call the host")
	require.ErrorContains(t, cut.err, "agent refused rewind")
	require.Equal(t, 1, ws.rewindCalls)

	_, next := u.Update(cut)
	infos := collectInfoCmds(next)
	require.NotEmpty(t, infos)
	require.Equal(t, util.InfoTypeWarn, infos[0].Type)
	require.Contains(t, infos[0].Msg, "Could not rewind")
	require.Contains(t, infos[0].Msg, "agent refused rewind")
	require.Equal(t, "source", u.session.ID, "a failed rewind must keep the original session")
	require.Empty(t, ws.current)
	require.Equal(t, "draft", u.textarea.Value())
}

func TestSessionCutBlockedWhileAgentBusy(t *testing.T) {
	t.Parallel()

	ws := newCutUIWorkspace(true)
	ws.forkResult = session.Session{ID: "fork-branch"}
	ws.rewindResult = session.Session{ID: "rewind-branch"}
	u := newCutTestUI(t, ws)
	u.agentBusyCache.set(true)

	forkCmd := u.handleMessageAction(dialog.ActionMessageAction{
		ItemID: "msg-user-2",
		Kind:   dialog.MessageActionForkHere,
		Text:   "second prompt",
	})
	forkInfo, ok := forkCmd().(util.InfoMsg)
	require.True(t, ok, "busy fork must warn")
	require.Equal(t, util.InfoTypeWarn, forkInfo.Type)
	require.Contains(t, forkInfo.Msg, "busy")
	require.Zero(t, ws.forkCalls)
	require.Equal(t, "source", u.session.ID)

	rewindCmd := u.handleMessageAction(dialog.ActionMessageAction{
		ItemID: "msg-user-2",
		Kind:   dialog.MessageActionRewindHere,
		Text:   "second prompt",
	})
	rewindInfo, ok := rewindCmd().(util.InfoMsg)
	require.True(t, ok, "busy rewind must warn")
	require.Equal(t, util.InfoTypeWarn, rewindInfo.Type)
	require.Contains(t, rewindInfo.Msg, "busy")
	require.False(t, u.dialog.ContainsDialog(dialog.RewindConfirmID))
	require.Zero(t, ws.rewindCalls)
	require.Equal(t, "source", u.session.ID)
}

func TestRewindConfirmRechecksBusyAndSession(t *testing.T) {
	t.Parallel()

	ws := newCutUIWorkspace(true)
	ws.rewindResult = session.Session{ID: "rewind-branch"}
	u := newCutTestUI(t, ws)
	u.handleMessageAction(dialog.ActionMessageAction{
		ItemID: "msg-user-2",
		Kind:   dialog.MessageActionRewindHere,
		Text:   "second prompt",
	})
	require.True(t, u.dialog.ContainsDialog(dialog.RewindConfirmID))

	// The agent becomes busy while the confirmation dialog is open.
	u.agentBusyCache.set(true)
	_, confirmCmd := u.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	require.False(t, u.dialog.ContainsDialog(dialog.RewindConfirmID))
	infos := collectInfoCmds(confirmCmd)
	require.NotEmpty(t, infos)
	require.Equal(t, util.InfoTypeWarn, infos[0].Type)
	require.Contains(t, infos[0].Msg, "busy")
	require.Zero(t, ws.rewindCalls)
	require.Equal(t, "source", u.session.ID)
}

func TestRewindSessionSameAsSourceWarns(t *testing.T) {
	t.Parallel()

	ws := newCutUIWorkspace(true)
	ws.rewindResult = session.Session{ID: "source"}
	ws.rewindPrompt = "second prompt"
	u := newCutTestUI(t, ws)
	u.textarea.SetValue("draft")

	u.handleMessageAction(dialog.ActionMessageAction{
		ItemID: "msg-user-2",
		Kind:   dialog.MessageActionRewindHere,
		Text:   "second prompt",
	})
	_, confirmCmd := u.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	var msg tea.Msg
	var found bool
	var drive func(tea.Cmd)
	drive = func(cmd tea.Cmd) {
		if cmd == nil || found {
			return
		}
		switch m := cmd().(type) {
		case tea.BatchMsg:
			for _, c := range m {
				drive(c)
			}
		case sessionCutMsg:
			msg, found = m, true
		}
	}
	drive(confirmCmd)
	require.True(t, found)
	_, next := u.Update(msg)
	infos := collectInfoCmds(next)
	require.NotEmpty(t, infos)
	require.Contains(t, infos[0].Msg, "source session")
	require.Equal(t, "source", u.session.ID)
	require.Equal(t, "draft", u.textarea.Value())
}
