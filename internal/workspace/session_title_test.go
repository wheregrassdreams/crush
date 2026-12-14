package workspace

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
)

func TestSessionTitleFromPrompt(t *testing.T) {
	t.Parallel()

	require.Equal(t, "build the parser", sessionTitleFromPrompt("  build   the parser\nsecond line"))
	require.Empty(t, sessionTitleFromPrompt(" \n\t"))

	long := strings.Repeat("a", 80)
	title := sessionTitleFromPrompt(long)
	require.LessOrEqual(t, len([]rune(title)), 60)
	require.True(t, strings.HasSuffix(title, "…"))
}

func TestACPWorkspaceRemembersFirstPromptTitle(t *testing.T) {
	t.Parallel()

	w := &ACPWorkspace{
		sessions:      map[string]session.Session{"s": {ID: "s"}},
		titleOverride: map[string]string{},
		events:        make(chan tea.Msg, 4),
	}

	w.rememberPromptTitle("s", "  review   the   parser\nsecond")
	require.Equal(t, "review the parser", w.sessions["s"].Title)
	require.Equal(t, "review the parser", w.titleOverride["s"])

	select {
	case msg := <-w.events:
		event, ok := msg.(pubsub.Event[session.Session])
		require.True(t, ok)
		require.Equal(t, pubsub.UpdatedEvent, event.Type)
		require.Equal(t, "review the parser", event.Payload.Title)
	default:
		t.Fatal("the title change must tell the UI")
	}

	// A later prompt must not rename the session.
	w.rememberPromptTitle("s", "something else")
	require.Equal(t, "review the parser", w.sessions["s"].Title)
}
