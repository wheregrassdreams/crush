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

func TestSessionItemUsesCwdInFallbackTitle(t *testing.T) {
	t.Parallel()

	item := newSessionItem(0, "")
	item.Cwd = "/home/clover/projects/crush"

	expected := "crush · " + session.HashID(item.Session.ID)[:7]
	require.Equal(t, expected, item.Filter())
	require.Contains(t, item.Render(60), expected)
}

func TestSessionItemShowsReportedCwdAndTime(t *testing.T) {
	t.Parallel()

	item := newSessionItem(time.Now().Add(-2*time.Hour).Unix(), "a title")
	item.Cwd = "/tmp/projects/crush"

	info := item.InfoText()
	require.Contains(t, info, "hours ago")
	require.Contains(t, info, "projects/crush")

	rendered := item.Render(80)
	require.Contains(t, rendered, "hours ago")
	require.Contains(t, rendered, "projects/crush")
}

func TestSessionItemHidesTimeMissingFromAgent(t *testing.T) {
	t.Parallel()

	item := newSessionItem(0, "")
	item.Cwd = "/tmp/projects/crush"

	require.NotContains(t, item.InfoText(), "ago", "a missing timestamp must not be invented")
	require.Contains(t, item.InfoText(), "projects/crush")
	require.NotContains(t, item.Render(80), "1970")
}

func TestSessionItemDimsBlockedRow(t *testing.T) {
	t.Parallel()

	plain := newSessionItem(0, "a title")
	plain.Cwd = "/tmp/projects/crush"
	blocked := newSessionItem(0, "a title")
	blocked.Cwd = "/tmp/projects/crush"
	blocked.resumeReason = "Sessions cannot be resumed by DSH"

	require.Contains(t, blocked.InfoText(), "unavailable")
	require.NotContains(t, plain.InfoText(), "unavailable")

	rendered := blocked.Render(80)
	require.NotEqual(t, plain.Render(80), rendered, "a blocked row must render differently")
	require.Contains(t, rendered, "\x1b[2;", "a blocked row must be dimmed")
}

func TestShortCwd(t *testing.T) {
	t.Parallel()

	require.Empty(t, shortCwd(""))
	require.Equal(t, "/tmp", shortCwd("/tmp"))
	require.Equal(t, "…/projects/crush", shortCwd("/opt/projects/crush"))
}
