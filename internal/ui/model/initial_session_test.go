package model

import (
	"context"
	"testing"

	tea "charm.land/bubbletea/v2"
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

func (w *continueWorkspace) SkillsDisabled(context.Context) ([]string, error) { return nil, nil }
func (w *continueWorkspace) SkillsEnabled(context.Context) ([]string, error)  { return nil, nil }

func (w *continueWorkspace) SetCurrentSession(context.Context, string) error { return nil }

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

	batch, ok := u.loadInitialSession()().(tea.BatchMsg)
	require.True(t, ok, "the startup path must load the session through a command batch")

	var loaded *loadSessionMsg
	for _, cmd := range batch {
		if cmd == nil {
			continue
		}
		if msg, ok := cmd().(loadSessionMsg); ok {
			loaded = &msg
		}
	}
	require.NotNil(t, loaded, "the newest session must be loaded")
	require.Equal(t, newest.ID, loaded.session.ID)
}
