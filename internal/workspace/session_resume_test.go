package workspace

import (
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/session"
)

func TestSessionResumeCapabilities(t *testing.T) {
	t.Parallel()

	host := SessionResumeHost(&ACPWorkspace{caps: Capabilities{
		LoadSession:   true,
		ResumeSession: false,
	}})
	load, resume := host.SessionResumeCapabilities()
	require.True(t, load)
	require.False(t, resume)
}

// TestMergeAgentSessionInfoLeavesMissingMetadataZero verifies that an agent
// which reports only sessionId and cwd does not get invented title or
// timestamps from the frontend.
func TestMergeAgentSessionInfoLeavesMissingMetadataZero(t *testing.T) {
	t.Parallel()

	w := &ACPWorkspace{}
	got := w.mergeAgentSessionInfo(session.Session{ID: "s1"}, acpsdk.SessionInfo{
		SessionId: "s1",
		Cwd:       "/home/clover/projects/crush",
	})

	require.Equal(t, "s1", got.ID)
	require.Empty(t, got.Title, "an agent-supplied title was not reported")
	require.Equal(t, "/home/clover/projects/crush", got.Cwd)
	require.Zero(t, got.UpdatedAt, "a missing updatedAt must not become now")
	require.Zero(t, got.CreatedAt, "a missing updatedAt must not invent a creation time")
}

func TestMergeAgentSessionInfoUsesReportedMetadata(t *testing.T) {
	t.Parallel()

	updatedAt := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	updated := updatedAt.Format(time.RFC3339)
	title := "agent title"
	w := &ACPWorkspace{}
	got := w.mergeAgentSessionInfo(session.Session{ID: "s1"}, acpsdk.SessionInfo{
		SessionId: "s1",
		Cwd:       "/home/clover/projects/crush",
		Title:     &title,
		UpdatedAt: &updated,
	})

	require.Equal(t, title, got.Title)
	require.Equal(t, updatedAt.Unix(), got.UpdatedAt)
	require.Equal(t, updatedAt.Unix(), got.CreatedAt, "a first report seeds CreatedAt from UpdatedAt")
}
