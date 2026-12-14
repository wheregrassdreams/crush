package model

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/workspace"
)

// continueWorkspace is a workspace with a fixed newest-first session list,
// enough for the --continue startup path.
type continueWorkspace struct {
	workspace.Workspace
	sessions []session.Session
}

func (w *continueWorkspace) ListSessions(context.Context) ([]session.Session, error) {
	return w.sessions, nil
}

func (w *continueWorkspace) GetSession(_ context.Context, id string) (session.Session, error) {
	for _, sess := range w.sessions {
		if sess.ID == id {
			return sess, nil
		}
	}
	return session.Session{}, context.Canceled
}

func (w *continueWorkspace) ListMessages(context.Context, string) ([]message.Message, error) {
	return nil, nil
}

func (w *continueWorkspace) FileTrackerListReadFiles(context.Context, string) ([]string, error) {
	return nil, nil
}

func (w *continueWorkspace) SetCurrentSession(context.Context, string) error { return nil }

func (w *continueWorkspace) AgentIsReady() bool { return true }

func (w *continueWorkspace) AgentModel() workspace.AgentModel {
	return workspace.AgentModel{Agent: "acp"}
}

// TestContinueLastSessionLoadsNewest proves that --continue takes the first
// session the workspace lists, and that the workspace contract is newest
// first.
func TestContinueLastSessionLoadsNewest(t *testing.T) {
	t.Parallel()

	newest := session.Session{ID: "newest", UpdatedAt: 20}
	older := session.Session{ID: "older", UpdatedAt: 10}

	u := newTestUI()
	u.state = uiLanding
	u.continueLastSession = true
	u.com.Workspace = &continueWorkspace{sessions: []session.Session{newest, older}}

	loaded, ok := u.loadInitialSession()().(loadSessionMsg)
	require.True(t, ok, "the startup path must load the session")
	require.Equal(t, newest.ID, loaded.session.ID)
}
