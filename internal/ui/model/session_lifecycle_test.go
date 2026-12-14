package model

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/stretchr/testify/require"
)

// lifecycleWorkspace is a counting stub with programmable session creation
// and loading.
type lifecycleWorkspace struct {
	*countingWorkspace
	createFn        func(context.Context, string) (session.Session, error)
	createCalls     int
	getFn           func(context.Context, string) (session.Session, error)
	getCalls        int
	listMessagesFn  func(context.Context, string) ([]message.Message, error)
	runPrompts      []string
	runErr          error
	setCurrentCalls int
}

func (w *lifecycleWorkspace) CreateSession(ctx context.Context, title string) (session.Session, error) {
	w.createCalls++
	if w.createFn != nil {
		return w.createFn(ctx, title)
	}
	return session.Session{ID: "new-sess"}, nil
}

func (w *lifecycleWorkspace) GetSession(ctx context.Context, id string) (session.Session, error) {
	w.getCalls++
	if w.getFn != nil {
		return w.getFn(ctx, id)
	}
	return session.Session{ID: id}, nil
}

func (w *lifecycleWorkspace) ListMessages(ctx context.Context, id string) ([]message.Message, error) {
	if w.listMessagesFn != nil {
		return w.listMessagesFn(ctx, id)
	}
	return nil, nil
}

func (w *lifecycleWorkspace) SetCurrentSession(context.Context, string) error {
	w.setCurrentCalls++
	return nil
}

func (w *lifecycleWorkspace) AgentRun(_ context.Context, _ string, prompt string, _ ...message.Attachment) error {
	w.runPrompts = append(w.runPrompts, prompt)
	return w.runErr
}

func newLifecycleUI(t *testing.T, ws *lifecycleWorkspace) *UI {
	t.Helper()
	pinTTLs(t)
	base := newBusyUI(ws.countingWorkspace)
	base.com.Workspace = ws
	return base
}

// noSessionComposer places a model in the landing state with a draft ready
// to send.
func noSessionComposer(t *testing.T, u *UI, draft string) {
	t.Helper()
	u.session = nil
	u.state = uiLanding
	u.focus = uiFocusEditor
	u.textarea.Focus()
	u.textarea.SetValue(draft)
	u.updateLayoutAndSize()
}

// batchLeaves executes a command tree and returns its leaf commands.
func batchLeaves(cmd tea.Cmd) []tea.Cmd {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if msg == nil {
		return nil
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		var leaves []tea.Cmd
		for _, child := range batch {
			leaves = append(leaves, batchLeaves(child)...)
		}
		return leaves
	}
	return []tea.Cmd{func() tea.Msg { return msg }}
}

// pressEnter sends the current composer draft through Update and returns the
// resulting command.
func pressEnter(t *testing.T, u *UI) tea.Cmd {
	t.Helper()
	_, cmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	return cmd
}

// TestSendBeforeSessionCreatesOffUpdatePath proves CreateSession never runs
// on the Update goroutine, the draft is kept while creating, and the prompt
// is sent once the session arrives.
func TestSendBeforeSessionCreatesOffUpdatePath(t *testing.T) {
	ws := &lifecycleWorkspace{countingWorkspace: &countingWorkspace{ready: true}}
	u := newLifecycleUI(t, ws)
	noSessionComposer(t, u, "hello")

	cmd := pressEnter(t, u)
	require.Zero(t, ws.createCalls, "Update must not call CreateSession synchronously")
	require.True(t, u.creatingSession)
	require.Equal(t, "hello", u.textarea.Value(), "draft is kept while creating")
	require.Contains(t, u.textarea.Placeholder, "creating session")

	var created *sessionCreatedMsg
	for _, leaf := range batchLeaves(cmd) {
		if msg, ok := leaf().(sessionCreatedMsg); ok {
			created = &msg
		}
	}
	require.NotNil(t, created)
	require.Equal(t, 1, ws.createCalls)

	_, follow := u.Update(*created)
	for _, leaf := range batchLeaves(follow) {
		msg := leaf()
		if _, ok := msg.(loadSessionMsg); ok {
			_, _ = u.Update(msg)
		}
	}
	require.False(t, u.creatingSession)
	require.True(t, u.hasSession())
	require.Equal(t, "new-sess", u.session.ID)
	require.Empty(t, u.textarea.Value(), "draft clears once accepted")
	require.Equal(t, []string{"hello"}, ws.runPrompts)
}

func TestCreateSessionTimeoutShowsErrorAndRetry(t *testing.T) {
	old := sessionCreateTimeout
	sessionCreateTimeout = 20 * time.Millisecond
	t.Cleanup(func() { sessionCreateTimeout = old })

	var calls int
	ws := &lifecycleWorkspace{countingWorkspace: &countingWorkspace{ready: true}}
	ws.createFn = func(ctx context.Context, _ string) (session.Session, error) {
		calls++
		if calls == 1 {
			<-ctx.Done()
			return session.Session{}, ctx.Err()
		}
		return session.Session{ID: "new-sess"}, nil
	}
	u := newLifecycleUI(t, ws)
	noSessionComposer(t, u, "hello")

	cmd := pressEnter(t, u)
	var created *sessionCreatedMsg
	for _, leaf := range batchLeaves(cmd) {
		if msg, ok := leaf().(sessionCreatedMsg); ok {
			created = &msg
		}
	}
	require.NotNil(t, created)
	require.ErrorIs(t, created.err, context.DeadlineExceeded)

	_, follow := u.Update(*created)
	require.False(t, u.creatingSession)
	require.ErrorIs(t, u.sessionCreateErr, context.DeadlineExceeded)
	require.Equal(t, "hello", u.textarea.Value(), "draft survives a creation failure")
	require.NotEmpty(t, u.lifecycleNoticeLines(80), "failure renders a visible error")
	require.Contains(t, strings.Join(u.lifecycleNoticeLines(80), " "), "Could not create session")
	require.Contains(t, strings.Join(u.lifecycleNoticeLines(80), " "), "retry")
	// The error also reaches the status bar.
	for _, leaf := range batchLeaves(follow) {
		if msg, ok := leaf().(util.InfoMsg); ok {
			_, _ = u.Update(msg)
		}
	}
	require.Equal(t, util.InfoTypeError, u.status.msg.Type)

	// Retrying sends the same preserved draft and completes creation.
	retryCmd := pressEnter(t, u)
	require.True(t, u.creatingSession)
	var retried *sessionCreatedMsg
	for _, leaf := range batchLeaves(retryCmd) {
		if msg, ok := leaf().(sessionCreatedMsg); ok {
			retried = &msg
		}
	}
	require.NotNil(t, retried)
	require.NoError(t, retried.err)
	_, follow = u.Update(*retried)
	for _, leaf := range batchLeaves(follow) {
		msg := leaf()
		if _, ok := msg.(loadSessionMsg); ok {
			_, _ = u.Update(msg)
		}
	}
	require.NoError(t, u.sessionCreateErr)
	require.True(t, u.hasSession())
	require.Equal(t, "new-sess", u.session.ID)
	require.Equal(t, []string{"hello"}, ws.runPrompts)
}

func TestSessionLoadShowsLoadingAndSurfacesErrorWithRetry(t *testing.T) {
	loadErr := errors.New("resume session: agent attach refused")
	ws := &lifecycleWorkspace{countingWorkspace: &countingWorkspace{ready: true}}
	ws.getFn = func(_ context.Context, id string) (session.Session, error) {
		if loadErr != nil {
			return session.Session{}, loadErr
		}
		return session.Session{ID: id}, nil
	}
	u := newLifecycleUI(t, ws)
	u.updateLayoutAndSize()

	cmd := u.beginSessionLoad("s2")
	require.True(t, u.loadingSession)
	require.Equal(t, "s2", u.loadingSessionID)
	notice := strings.Join(u.lifecycleNoticeLines(80), " ")
	require.Contains(t, notice, "Loading session")

	var failed *sessionLoadFailedMsg
	for _, leaf := range batchLeaves(cmd) {
		if msg, ok := leaf().(sessionLoadFailedMsg); ok {
			failed = &msg
		}
	}
	require.NotNil(t, failed, "a workspace load error must become a load failure message")

	_, follow := u.Update(*failed)
	require.False(t, u.loadingSession)
	require.ErrorIs(t, u.sessionLoadErr, loadErr)
	require.Equal(t, "s2", u.sessionLoadErrID)
	notice = strings.Join(u.lifecycleNoticeLines(80), " ")
	require.Contains(t, notice, "Could not load session")
	require.Contains(t, notice, "agent attach refused")
	require.Contains(t, notice, "retry")
	for _, leaf := range batchLeaves(follow) {
		if msg, ok := leaf().(util.InfoMsg); ok {
			_, _ = u.Update(msg)
		}
	}
	require.Equal(t, util.InfoTypeError, u.status.msg.Type)

	// Retry succeeds and clears the error.
	loadErr = nil
	retry := u.retrySessionLoad()
	require.NotNil(t, retry)
	require.True(t, u.loadingSession)
	var loaded *loadSessionMsg
	for _, leaf := range batchLeaves(retry) {
		if msg, ok := leaf().(loadSessionMsg); ok {
			loaded = &msg
		}
	}
	require.NotNil(t, loaded)
	_, _ = u.Update(*loaded)
	require.NoError(t, u.sessionLoadErr)
	require.False(t, u.loadingSession)
	require.NotNil(t, u.session)
	require.Equal(t, "s2", u.session.ID)
}

func TestStaleSessionLoadFailureIgnored(t *testing.T) {
	ws := &lifecycleWorkspace{countingWorkspace: &countingWorkspace{ready: true}}
	u := newLifecycleUI(t, ws)
	u.updateLayoutAndSize()

	_ = u.beginSessionLoad("old")
	staleGen := u.loadGen
	_ = u.beginSessionLoad("new")

	_, _ = u.Update(sessionLoadFailedMsg{
		gen:       staleGen,
		sessionID: "old",
		err:       errors.New("late failure"),
	})
	require.NoError(t, u.sessionLoadErr, "a stale load must not overwrite the newer load")
	require.True(t, u.loadingSession)
	require.Equal(t, "new", u.loadingSessionID)
}

func sessionForTest(id string) *session.Session {
	return &session.Session{ID: id}
}
