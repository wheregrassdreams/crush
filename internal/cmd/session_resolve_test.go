package cmd

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/workspace"
)

// sessionResolveWorkspace is a workspace with a fixed session list, enough
// for the -s/--session resolver.
type sessionResolveWorkspace struct {
	workspace.Workspace
	sessions []session.Session
}

func (w *sessionResolveWorkspace) GetSession(_ context.Context, id string) (session.Session, error) {
	for _, sess := range w.sessions {
		if sess.ID == id {
			return sess, nil
		}
	}
	return session.Session{}, fmt.Errorf("session %s not found", id)
}

func (w *sessionResolveWorkspace) ListSessions(context.Context) ([]session.Session, error) {
	return w.sessions, nil
}

func TestResolveWorkspaceSessionID(t *testing.T) {
	t.Parallel()

	first := session.Session{ID: "first-session-id", UpdatedAt: 20}
	second := session.Session{ID: "second-session-id", UpdatedAt: 10}
	ws := &sessionResolveWorkspace{
		// ListSessions is newest first, as the workspace contract requires.
		sessions: []session.Session{first, second},
	}

	t.Run("full ID", func(t *testing.T) {
		t.Parallel()
		got, err := resolveWorkspaceSessionID(context.Background(), ws, second.ID)
		require.NoError(t, err)
		require.Equal(t, second.ID, got.ID)
	})

	t.Run("hash prefix", func(t *testing.T) {
		t.Parallel()
		prefix := session.HashID(second.ID)[:7]
		got, err := resolveWorkspaceSessionID(context.Background(), ws, prefix)
		require.NoError(t, err)
		require.Equal(t, second.ID, got.ID)
	})

	t.Run("unknown ID", func(t *testing.T) {
		t.Parallel()
		_, err := resolveWorkspaceSessionID(context.Background(), ws, "does-not-exist")
		require.Error(t, err)
	})
}
