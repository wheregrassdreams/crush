package dialog

import (
	"image"
	"testing"

	"github.com/charmbracelet/crush/internal/session"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

func TestSessionsDialogApplySessionUpdateAndDelete(t *testing.T) {
	t.Parallel()

	d := newResumeTestDialog(t, true, false)
	require.Len(t, d.sessions, 2)

	d.ApplySessionUpdate(session.Session{ID: "s2", Title: "Renamed Second", UpdatedAt: 500})
	require.Len(t, d.sessions, 2, "updating an existing session must not duplicate its row")
	require.Equal(t, "Renamed Second", d.sessions[1].Title)

	d.ApplySessionUpdate(session.Session{ID: "s2", Title: "Renamed Again", UpdatedAt: 600})
	require.Len(t, d.sessions, 2)
	require.Len(t, d.list.Items(), 2, "repeated events for one session keep one row")

	d.ApplySessionUpdate(session.Session{ID: "s3", Title: "Newest", CreatedAt: 1000, UpdatedAt: 1000})
	require.Len(t, d.sessions, 3)
	require.Equal(t, "s3", d.sessions[0].ID, "a live-created session joins the newest-first order")
	require.Equal(t, "s1", d.selectedSessionItem().ID(), "live updates preserve the selection")

	scr := uv.NewScreenBuffer(120, 40)
	d.Draw(scr, image.Rect(0, 0, 120, 40))
	rendered := commandsScreenText(scr)
	require.Contains(t, rendered, "Renamed Again")
	require.Contains(t, rendered, "Newest")
	require.NotContains(t, rendered, "Renamed Second")

	d.ApplySessionDelete("s2")
	require.Len(t, d.sessions, 2)
	for _, sess := range d.sessions {
		require.NotEqual(t, "s2", sess.ID)
	}
	scr = uv.NewScreenBuffer(120, 40)
	d.Draw(scr, image.Rect(0, 0, 120, 40))
	require.NotContains(t, commandsScreenText(scr), "Renamed Again")
}
