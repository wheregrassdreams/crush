package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	acpclient "github.com/charmbracelet/crush/internal/acpclient"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/session"
)

func waitWorkspaceEvent[T any](t *testing.T, w *ACPWorkspace) T {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case raw := <-w.events:
			if ev, ok := raw.(T); ok {
				return ev
			}
		case <-deadline:
			var zero T
			t.Fatalf("timed out waiting for workspace event %T", zero)
			return zero
		}
	}
}

func TestAgentExitFinalizesInFlightTurn(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	release := make(chan struct{})
	var promptCalls atomic.Int32
	w := newTurnLifecycleWorkspace(t, func(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
		promptCalls.Add(1)
		close(started)
		<-release
		return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonEndTurn}, nil
	})
	t.Cleanup(func() { close(release) })

	require.True(t, w.AgentIsReady())
	require.NoError(t, w.AgentReadyErr())
	require.NoError(t, w.run(context.Background(), "sess", "hello", nil))
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("prompt never started")
	}

	w.handleAgentExit(acpclient.ProcessExit{
		Err:        errors.New("exit status 1"),
		ExitCode:   1,
		StderrTail: []string{"panic: boom"},
	})

	complete, events := collectUntilRunComplete(t, w, 3*time.Second)
	require.Contains(t, complete.Error, "agent exited")
	require.Contains(t, complete.Error, "exit status 1")
	require.False(t, complete.Cancelled)

	stamped, ok := stampedAssistantEvent(events)
	require.True(t, ok, "the in-flight turn must get an error Finish part")
	finish := stamped.FinishPart()
	require.NotNil(t, finish)
	require.Equal(t, message.FinishReasonError, finish.Reason)
	require.Contains(t, finish.Message, "agent exited")
	require.Contains(t, finish.Details, "panic: boom")
	require.False(t, w.AgentIsSessionBusy("sess"), "exiting must clear busy")

	var exited *AgentExited
	for _, raw := range events {
		if ev, ok := raw.(AgentExited); ok {
			copied := ev
			exited = &copied
		}
	}
	require.NotNil(t, exited, "the workspace must announce the exit")
	require.Error(t, exited.Err)
	require.Contains(t, exited.Err.Error(), "exit status 1")
	require.Equal(t, []string{"panic: boom"}, exited.StderrTail)

	require.False(t, w.AgentIsReady())
	readyErr := w.AgentReadyErr()
	require.Error(t, readyErr)
	require.Contains(t, readyErr.Error(), "agent exited")
	require.Contains(t, readyErr.Error(), "exit status 1")

	// A prompt submitted after the exit fails visibly and never reaches the
	// dead transport.
	err := w.run(context.Background(), "sess", "after exit", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "agent exited")
	require.Equal(t, int32(1), promptCalls.Load())
	require.False(t, w.AgentIsSessionBusy("sess"))
}

func TestPermissionModeFailureRevertsAndWarns(t *testing.T) {
	t.Parallel()

	w := newTurnLifecycleWorkspace(t, nil)
	w.mu.Lock()
	w.sessions["sess"] = session.Session{ID: "sess"}
	w.current = "sess"
	w.mu.Unlock()
	require.Equal(t, permission.PermissionModeNormal, w.PermissionMode())

	w.setModeCall = func(_ context.Context, req acpsdk.SetSessionModeRequest) (acpsdk.SetSessionModeResponse, error) {
		require.Equal(t, acpsdk.SessionId("sess"), req.SessionId)
		require.Equal(t, acpsdk.SessionModeId("code"), req.ModeId)
		return acpsdk.SetSessionModeResponse{}, errors.New("mode rejected")
	}
	w.PermissionSetMode(permission.PermissionModeYolo)
	require.Equal(t, permission.PermissionModeNormal, w.PermissionMode(),
		"a rejected switch must keep the previous local mode")

	warning := waitWorkspaceEvent[PermissionModeWarning](t, w)
	require.Equal(t, "sess", warning.SessionID)
	require.Equal(t, permission.PermissionModeYolo, warning.Requested)
	require.Equal(t, permission.PermissionModeNormal, warning.Kept)
	require.Contains(t, warning.Message, "mode rejected")
	require.Contains(t, warning.Message, "Normal")

	w.setModeCall = func(context.Context, acpsdk.SetSessionModeRequest) (acpsdk.SetSessionModeResponse, error) {
		return acpsdk.SetSessionModeResponse{}, nil
	}
	w.PermissionSetMode(permission.PermissionModeYolo)
	require.Equal(t, permission.PermissionModeYolo, w.PermissionMode())
	w.mu.Lock()
	require.Equal(t, "code", w.modes["sess"])
	w.mu.Unlock()
}

func TestCreateSessionSurfacesMCPWarnings(t *testing.T) {
	globalDir := t.TempDir()
	t.Setenv("CRUSH_GLOBAL_CONFIG", globalDir)
	t.Setenv("CRUSH_GLOBAL_DATA", globalDir)
	require.NoError(t, os.WriteFile(filepath.Join(globalDir, "crush.json"), []byte(`{
		"mcp": {
			"missing": {"type": "stdio", "command": "definitely-not-a-real-mcp-command-xyz"}
		}
	}`), 0o600))

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	store, err := config.Init(ctx, t.TempDir(), "", false)
	require.NoError(t, err)

	w, _ := newHistoryTestWorkspace(t, Capabilities{}, &fakeSessionIO{})
	w.store = store
	w.cfg = store.Config()
	w.cwd = store.WorkingDir()
	w.configIO = &fakeConfigIO{
		base:    modelConfigOptions("model-a", "model-a"),
		session: make(map[acpsdk.SessionId][]acpsdk.SessionConfigOption),
	}

	sess, err := w.CreateSession(ctx, "mcp warning")
	require.NoError(t, err)
	warning := waitWorkspaceEvent[SessionWarning](t, w)
	require.Equal(t, sess.ID, warning.SessionID)
	require.True(t, warning.Notice)
	require.Contains(t, warning.Message, "not found on PATH")
	require.Contains(t, warning.Message, "missing")
}

func TestDeleteSessionFailureWarns(t *testing.T) {
	t.Run("delete failure", func(t *testing.T) {
		io := &fakeSessionIO{deleteErr: errors.New("delete rejected")}
		w, store, _ := newHiddenTestWorkspace(t, Capabilities{ListSessions: true, DeleteSession: true}, io)
		require.NoError(t, w.DeleteSession(context.Background(), "gone"))

		warning := waitWorkspaceEvent[SessionWarning](t, w)
		require.False(t, warning.Notice)
		require.Contains(t, warning.Message, "hidden locally")
		require.Contains(t, warning.Message, "could not delete")
		require.Contains(t, warning.Message, "delete rejected")
		require.Contains(t, store.Config().Options.SessionHidden, "gone")
	})

	t.Run("close failure", func(t *testing.T) {
		io := &fakeSessionIO{closeErr: errors.New("close rejected")}
		w, _, _ := newHiddenTestWorkspace(t, Capabilities{ListSessions: true}, io)
		require.NoError(t, w.DeleteSession(context.Background(), "hide"))

		warning := waitWorkspaceEvent[SessionWarning](t, w)
		require.Contains(t, warning.Message, "hidden locally")
		require.Contains(t, warning.Message, "could not close")
		require.Contains(t, warning.Message, "close rejected")
	})
}

func TestListSessionsPropagatesAgentError(t *testing.T) {
	t.Parallel()

	io := &fakeSessionIO{listErr: errors.New("agent offline")}
	w, _ := newHistoryTestWorkspace(t, Capabilities{ListSessions: true}, io)
	sessions, err := w.ListSessions(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "agent offline")
	require.Empty(t, sessions)
}

func TestCancelFailureWarns(t *testing.T) {
	t.Parallel()

	w := newTurnLifecycleWorkspace(t, nil)
	w.cancelCall = func(context.Context, acpsdk.CancelNotification) error {
		return errors.New("cancel rejected")
	}
	w.AgentCancel("sess")

	warning := waitWorkspaceEvent[SessionWarning](t, w)
	require.Equal(t, "sess", warning.SessionID)
	require.Contains(t, warning.Message, "Could not cancel")
	require.Contains(t, warning.Message, "cancel rejected")
}
