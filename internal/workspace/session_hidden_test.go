package workspace

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/session"
)

// newHiddenTestWorkspace builds a workspace with a real config store under
// t.TempDir and a fake ACP transport, so hidden-session persistence is
// exercised without spawning an agent.
func newHiddenTestWorkspace(t *testing.T, caps Capabilities, io *fakeSessionIO) (*ACPWorkspace, *config.ConfigStore, string) {
	t.Helper()
	globalConfigDir := t.TempDir()
	globalDataDir := t.TempDir()
	t.Setenv("CRUSH_GLOBAL_CONFIG", globalConfigDir)
	t.Setenv("CRUSH_GLOBAL_DATA", globalDataDir)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	store, err := config.Init(ctx, t.TempDir(), "", false)
	require.NoError(t, err)

	w, _ := newHistoryTestWorkspace(t, caps, io)
	w.store = store
	w.cfg = store.Config()
	w.cwd = store.WorkingDir()
	w.titleOverride = make(map[string]string)
	w.hidden = make(map[string]bool)
	return w, store, filepath.Join(globalDataDir, "crush.json")
}

func TestDeleteSessionCloseOnlyHidesAndPersists(t *testing.T) {
	io := &fakeSessionIO{
		listResp: acpsdk.ListSessionsResponse{Sessions: []acpsdk.SessionInfo{
			{SessionId: "keep"},
			{SessionId: "hide"},
		}},
	}
	w, store, cfgPath := newHiddenTestWorkspace(t, Capabilities{ListSessions: true}, io)
	ctx := context.Background()

	sessions, err := w.ListSessions(ctx)
	require.NoError(t, err)
	require.Len(t, sessions, 2)

	require.NoError(t, w.DeleteSession(ctx, "hide"))
	require.Equal(t, 1, io.closeCalls, "DeleteSession must close the agent session")
	require.Zero(t, io.deleteCalls, "a close-only agent must not receive session/delete")

	beforeListCalls := io.listCalls
	sessions, err = w.ListSessions(ctx)
	require.NoError(t, err)
	require.Len(t, sessions, 1, "session/list must not bring a hidden session back")
	require.Equal(t, "keep", sessions[0].ID)
	require.Greater(t, io.listCalls, beforeListCalls, "the agent was re-listed after the delete")

	require.Equal(t, []string{"hide"}, store.Config().Options.SessionHidden)
	data, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	require.Contains(t, string(data), `"session_hidden"`)
	require.Contains(t, string(data), `"hide"`)

	// A workspace restarted on the same config loads the hidden set and
	// keeps filtering the agent's session/list.
	restarted, _ := newHistoryTestWorkspace(t, Capabilities{ListSessions: true}, io)
	restarted.loadHiddenSessions(store.Config())
	sessions, err = restarted.ListSessions(ctx)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	require.Equal(t, "keep", sessions[0].ID)
}

func TestDeleteSessionDeleteCapableSendsDeleteRPC(t *testing.T) {
	io := &fakeSessionIO{
		listResp: acpsdk.ListSessionsResponse{Sessions: []acpsdk.SessionInfo{
			{SessionId: "gone"},
		}},
	}
	w, store, _ := newHiddenTestWorkspace(t, Capabilities{ListSessions: true, DeleteSession: true}, io)
	ctx := context.Background()

	sessions, err := w.ListSessions(ctx)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	require.True(t, w.SessionDeleteCapabilities())

	require.NoError(t, w.DeleteSession(ctx, "gone"))
	require.Equal(t, 1, io.closeCalls)
	require.Equal(t, 1, io.deleteCalls, "a delete-capable agent must receive session/delete")

	// The agent list is unchanged on the fake; the local hide still wins.
	sessions, err = w.ListSessions(ctx)
	require.NoError(t, err)
	require.Empty(t, sessions)
	require.Equal(t, []string{"gone"}, store.Config().Options.SessionHidden)
}

func TestCreateSessionDoesNotHide(t *testing.T) {
	io := &fakeSessionIO{}
	w, store, _ := newHiddenTestWorkspace(t, Capabilities{}, io)
	w.configIO = &fakeConfigIO{
		base:    modelConfigOptions("model-a", "model-a"),
		session: make(map[acpsdk.SessionId][]acpsdk.SessionConfigOption),
	}
	ctx := context.Background()

	sess, err := w.CreateSession(ctx, "fresh")
	require.NoError(t, err)

	w.mu.Lock()
	hidden := w.isHiddenLocked(sess.ID)
	w.mu.Unlock()
	require.False(t, hidden, "creating a session must not hide it")
	require.NotContains(t, store.Config().Options.SessionHidden, sess.ID)
}

func TestGetSessionUnhidesResumedSession(t *testing.T) {
	io := &fakeSessionIO{
		listResp: acpsdk.ListSessionsResponse{Sessions: []acpsdk.SessionInfo{
			{SessionId: "hidden"},
		}},
	}
	w, store, _ := newHiddenTestWorkspace(t, Capabilities{ListSessions: true}, io)
	ctx := context.Background()
	require.NoError(t, store.SetConfigField(config.ScopeGlobal, "options.session_hidden", []string{"hidden"}))
	w.loadHiddenSessions(store.Config())

	sessions, err := w.ListSessions(ctx)
	require.NoError(t, err)
	require.Empty(t, sessions)

	sess, err := w.GetSession(ctx, "hidden")
	require.NoError(t, err)
	require.Equal(t, "hidden", sess.ID)
	require.NotContains(t, store.Config().Options.SessionHidden, "hidden",
		"resuming a hidden session must unhide it")

	sessions, err = w.ListSessions(ctx)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	require.Equal(t, "hidden", sessions[0].ID)
}

func TestCreateSessionUnhidesReusedAgentID(t *testing.T) {
	io := &fakeSessionIO{}
	w, store, _ := newHiddenTestWorkspace(t, Capabilities{}, io)
	w.configIO = &fakeConfigIO{
		base:    modelConfigOptions("model-a", "model-a"),
		session: make(map[acpsdk.SessionId][]acpsdk.SessionConfigOption),
	}
	require.NoError(t, store.SetConfigField(config.ScopeGlobal, "options.session_hidden", []string{"session-1"}))
	w.loadHiddenSessions(store.Config())

	sess, err := w.CreateSession(context.Background(), "reused")
	require.NoError(t, err)
	require.Equal(t, "session-1", sess.ID)

	w.mu.Lock()
	hidden := w.isHiddenLocked(sess.ID)
	w.mu.Unlock()
	require.False(t, hidden)
	require.NotContains(t, store.Config().Options.SessionHidden, sess.ID)
}

func TestHiddenSessionsRoundTripInConfig(t *testing.T) {
	t.Setenv("CRUSH_GLOBAL_CONFIG", t.TempDir())
	t.Setenv("CRUSH_GLOBAL_DATA", t.TempDir())
	ctx := context.Background()
	store, err := config.Init(ctx, t.TempDir(), "", false)
	require.NoError(t, err)

	require.NoError(t, store.SetConfigField(config.ScopeGlobal, "options.session_hidden",
		[]string{"s-b", "s-a"}))
	require.Equal(t, []string{"s-b", "s-a"}, store.Config().Options.SessionHidden)

	// Reloading a fresh store from the same global directory reads it back.
	reloaded, err := config.Init(ctx, t.TempDir(), "", false)
	require.NoError(t, err)
	require.Equal(t, []string{"s-b", "s-a"}, reloaded.Config().Options.SessionHidden)

	// Clearing the list is the explicit reset path.
	require.NoError(t, reloaded.SetConfigField(config.ScopeGlobal, "options.session_hidden", []string{}))
	require.Empty(t, reloaded.Config().Options.SessionHidden)
}

func TestListSessionsSkipsHiddenEvenIfCached(t *testing.T) {
	io := &fakeSessionIO{}
	w, _, _ := newHiddenTestWorkspace(t, Capabilities{}, io)
	w.sessions["hidden"] = session.Session{ID: "hidden"}
	w.sessions["visible"] = session.Session{ID: "visible"}
	w.order = []string{"hidden", "visible"}
	w.hidden["hidden"] = true

	sessions, err := w.ListSessions(context.Background())
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	require.Equal(t, "visible", sessions[0].ID)
}
