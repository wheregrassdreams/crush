package model

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/workspace"
	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"
)

type authTestWorkspace struct {
	*lifecycleWorkspace
	methods   []workspace.AuthMethod
	authFn    func(context.Context, string) error
	authCalls int
}

func (w *authTestWorkspace) AuthMethods() []workspace.AuthMethod {
	return append([]workspace.AuthMethod(nil), w.methods...)
}

func (w *authTestWorkspace) Authenticate(ctx context.Context, methodID string) error {
	w.authCalls++
	if w.authFn != nil {
		return w.authFn(ctx, methodID)
	}
	return nil
}

func newAuthUI(t *testing.T, ws *lifecycleWorkspace, methods ...workspace.AuthMethod) (*UI, *authTestWorkspace) {
	t.Helper()
	u := newLifecycleUI(t, ws)
	aw := &authTestWorkspace{lifecycleWorkspace: ws, methods: methods}
	if len(methods) == 0 {
		aw.methods = []workspace.AuthMethod{{ID: "browser", Name: "Sign in with browser"}}
	}
	u.com.Workspace = aw
	return u, aw
}

// enterDialogKey routes a key into the open dialog and returns its command.
func enterDialogKey(t *testing.T, u *UI, key tea.KeyPressMsg) tea.Cmd {
	t.Helper()
	return u.handleDialogMsg(key)
}

// TestAuthRequiredSendKeepsDraftAndRetriesAfterAuth proves the session
// creation failure keeps the draft/attachments, opens auth, and auth success
// automatically retries the session creation and prompt.
func TestAuthRequiredSendKeepsDraftAndRetriesAfterAuth(t *testing.T) {
	authErr := fmt.Errorf("new session: %w", acpsdk.NewAuthRequired(nil))
	var creates int
	ws := &lifecycleWorkspace{countingWorkspace: &countingWorkspace{ready: true}}
	ws.createFn = func(context.Context, string) (session.Session, error) {
		creates++
		if creates == 1 {
			return session.Session{}, authErr
		}
		return session.Session{ID: "new-sess"}, nil
	}
	u, aw := newAuthUI(t, ws)
	u.dialog = dialog.NewOverlay()
	noSessionComposer(t, u, "hello")
	require.True(t, u.attachments.Update(message.Attachment{
		FileName: "note.txt", MimeType: "text/plain", Content: []byte("attachment"),
	}))

	cmd := pressEnter(t, u)
	var created *sessionCreatedMsg
	for _, leaf := range batchLeaves(cmd) {
		if msg, ok := leaf().(sessionCreatedMsg); ok {
			created = &msg
		}
	}
	require.NotNil(t, created)
	require.ErrorIs(t, created.err, authErr)

	_, _ = u.Update(*created)
	require.False(t, u.creatingSession)
	require.True(t, u.dialog.ContainsDialog(dialog.AuthID), "an auth-required failure opens the dialog")
	require.Equal(t, "hello", u.textarea.Value(), "the draft is preserved for auth")
	require.Len(t, u.attachments.List(), 1, "attachments survive the auth failure")
	require.NoError(t, u.sessionCreateErr)
	require.NotNil(t, u.pendingSessionAction)

	// Choose the method: the dialog stays open with a loading state.
	authCmd := enterDialogKey(t, u, tea.KeyPressMsg{Code: tea.KeyEnter})
	a, ok := u.dialog.Dialog(dialog.AuthID).(*dialog.Auth)
	require.True(t, ok)
	require.True(t, a.Loading(), "auth dialog shows loading while authenticate runs")
	require.Equal(t, 1, ws.createCalls, "no session creation while waiting on auth")

	// Execute authenticate.
	var done *authDoneMsg
	for _, leaf := range batchLeaves(authCmd) {
		if msg, ok := leaf().(authDoneMsg); ok {
			done = &msg
		}
	}
	require.NotNil(t, done)
	require.NoError(t, done.err)
	require.Equal(t, 1, aw.authCalls)

	_, follow := u.Update(*done)
	require.False(t, u.dialog.ContainsDialog(dialog.AuthID))
	require.True(t, u.creatingSession, "auth success retries session creation automatically")
	var retried *sessionCreatedMsg
	for _, leaf := range batchLeaves(follow) {
		if msg, ok := leaf().(sessionCreatedMsg); ok {
			retried = &msg
		}
	}
	require.NotNil(t, retried, "the pending session creation is retried without user action")
	require.Equal(t, 2, ws.createCalls)
	require.NoError(t, retried.err)

	_, follow = u.Update(*retried)
	for _, leaf := range batchLeaves(follow) {
		msg := leaf()
		if _, ok := msg.(loadSessionMsg); ok {
			_, _ = u.Update(msg)
		}
	}
	require.True(t, u.hasSession())
	require.Equal(t, "new-sess", u.session.ID)
	require.Equal(t, []string{"hello"}, ws.runPrompts, "the original prompt is sent after auth")
	require.Empty(t, u.textarea.Value())
	require.Empty(t, u.attachments.List())
}

// Non-auth session creation errors keep the draft and do not open the auth
// dialog.
func TestNonAuthCreateErrorDoesNotOpenAuthDialog(t *testing.T) {
	ws := &lifecycleWorkspace{countingWorkspace: &countingWorkspace{ready: true}}
	ws.createFn = func(context.Context, string) (session.Session, error) {
		return session.Session{}, errors.New("invalid params")
	}
	u, _ := newAuthUI(t, ws)
	noSessionComposer(t, u, "hello")

	cmd := pressEnter(t, u)
	var created *sessionCreatedMsg
	for _, leaf := range batchLeaves(cmd) {
		if msg, ok := leaf().(sessionCreatedMsg); ok {
			created = &msg
		}
	}
	require.NotNil(t, created)
	_, _ = u.Update(*created)
	require.False(t, u.dialog.ContainsDialog(dialog.AuthID))
	require.Error(t, u.sessionCreateErr)
	require.Equal(t, "hello", u.textarea.Value())
}

func TestAuthFailureShowsDialogErrorAndCancelStopsWaiting(t *testing.T) {
	ws := &lifecycleWorkspace{countingWorkspace: &countingWorkspace{ready: true}}
	u, aw := newAuthUI(t, ws, workspace.AuthMethod{ID: "browser", Name: "Sign in with browser"})
	u.dialog = dialog.NewOverlay()
	require.True(t, u.openAuthDialog())
	aw.authFn = func(context.Context, string) error { return nil }

	authCmd := enterDialogKey(t, u, tea.KeyPressMsg{Code: tea.KeyEnter})
	require.NotNil(t, authCmd)
	require.True(t, u.authInFlight)
	a, ok := u.dialog.Dialog(dialog.AuthID).(*dialog.Auth)
	require.True(t, ok)
	require.True(t, a.Loading())
	gen := u.authGen

	// The real command produces the authDoneMsg; feed an error result for
	// that generation without blocking the test.
	_, _ = u.Update(authDoneMsg{methodID: "browser", gen: gen, err: errors.New("bad credentials\x1b[31m")})
	a, ok = u.dialog.Dialog(dialog.AuthID).(*dialog.Auth)
	require.True(t, ok, "auth dialog stays open with the error")
	require.False(t, a.Loading())
	require.Contains(t, a.Error(), "bad credentials")
	require.NotContains(t, a.Error(), "\x1b[31m")
	require.False(t, u.authInFlight)

	// A new attempt can be canceled while in flight without waiting.
	started := make(chan struct{})
	aw.authFn = func(ctx context.Context, _ string) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	authCmd = enterDialogKey(t, u, tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, u.authInFlight)
	require.NotNil(t, u.authCancel)
	staleGen := u.authGen
	doneCh := make(chan tea.Msg, 1)
	go func() {
		for _, leaf := range batchLeaves(authCmd) {
			if msg, ok := leaf().(authDoneMsg); ok {
				doneCh <- msg
				return
			}
		}
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("Authenticate never started")
	}

	cancelCmd := enterDialogKey(t, u, tea.KeyPressMsg{Code: tea.KeyEscape})
	require.NotNil(t, cancelCmd)
	require.False(t, u.dialog.ContainsDialog(dialog.AuthID), "esc cancels and closes while in flight")
	require.False(t, u.authInFlight)
	require.Nil(t, u.authCancel)

	select {
	case raw := <-doneCh:
		done, ok := raw.(authDoneMsg)
		require.True(t, ok)
		require.ErrorIs(t, done.err, context.Canceled, "cancel aborts the UI-side auth wait")
		require.Equal(t, staleGen, done.gen)
		_, _ = u.Update(done)
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight auth did not return after cancel")
	}
	require.False(t, u.dialog.ContainsDialog(dialog.AuthID), "a canceled auth result must not reopen the dialog")
}

// A mid-session prompt failure reporting auth-required opens the auth dialog
// and resends the last prompt after authentication.
func TestMidSessionAuthRequiredOpensDialogAndRetriesPrompt(t *testing.T) {
	ws := &lifecycleWorkspace{countingWorkspace: &countingWorkspace{ready: true}}
	u, aw := newAuthUI(t, ws, workspace.AuthMethod{ID: "browser", Name: "Sign in with browser"})
	u.dialog = dialog.NewOverlay()
	u.session = &session.Session{ID: "s1"}
	u.agentReady = true

	sendCmd := u.sendMessage("secret prompt")
	for _, leaf := range batchLeaves(sendCmd) {
		_ = leaf()
	}
	require.Equal(t, []string{"secret prompt"}, ws.runPrompts)

	_, cmds := u.Update(pubsub.Event[workspace.RunComplete]{
		Type: pubsub.UpdatedEvent,
		Payload: workspace.RunComplete{
			SessionID: "s1",
			Error:     `prompt: {"code":-32000,"message":"Authentication required"}`,
		},
	})
	require.True(t, u.dialog.ContainsDialog(dialog.AuthID), "mid-session auth failure opens auth dialog for current session")
	_ = cmds
	require.NotNil(t, u.pendingSessionAction)
	require.Equal(t, "secret prompt", u.pendingSessionAction.prompt)
	require.Equal(t, "s1", u.pendingSessionAction.sessionID)

	authCmd := enterDialogKey(t, u, tea.KeyPressMsg{Code: tea.KeyEnter})
	var done *authDoneMsg
	for _, leaf := range batchLeaves(authCmd) {
		if msg, ok := leaf().(authDoneMsg); ok {
			done = &msg
		}
	}
	require.NotNil(t, done)
	require.NoError(t, done.err)
	require.Equal(t, 1, aw.authCalls)

	_, follow := u.Update(*done)
	for _, leaf := range batchLeaves(follow) {
		_ = leaf()
	}
	require.False(t, u.dialog.ContainsDialog(dialog.AuthID))
	require.Equal(t, []string{"secret prompt", "secret prompt"}, ws.runPrompts,
		"auth success resends the prompt that failed for auth")
}
