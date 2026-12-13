package dialog

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/stretchr/testify/require"
)

func newSessionItem(updatedAt int64, title string) *SessionItem {
	sty := styles.CharmtonePantera()
	return &SessionItem{
		Versioned: list.NewVersioned(),
		Session:   session.Session{ID: "session-id", Title: title, UpdatedAt: updatedAt},
		t:         &sty,
	}
}

func TestSessionItemHidesUnknownTimestamp(t *testing.T) {
	t.Parallel()

	item := newSessionItem(0, "a title")
	require.Empty(t, item.InfoText(), "the zero timestamp must render as no time at all")

	rendered := item.Render(60)
	require.Contains(t, rendered, "a title")
	require.NotContains(t, rendered, "1970")
	require.NotContains(t, rendered, "years ago")
}

func TestSessionItemShowsPlausibleTimestamp(t *testing.T) {
	t.Parallel()

	item := newSessionItem(time.Now().Add(-2*time.Hour).Unix(), "a title")
	require.Contains(t, item.InfoText(), "hours ago")

	rendered := item.Render(60)
	require.Contains(t, rendered, "hours ago")
	require.NotContains(t, rendered, "1970")
}

func TestSessionItemFallsBackToDisplayTitle(t *testing.T) {
	t.Parallel()

	item := newSessionItem(0, "")
	require.NotEmpty(t, item.Filter(), "an untitled session must still be searchable")
	require.True(t, strings.HasPrefix(item.Filter(), "session "), item.Filter())

	rendered := item.Render(60)
	require.Contains(t, rendered, "session ")
}
