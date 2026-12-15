package model

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
)

type sessionsDialogWorkspace struct {
	workspace.Workspace
	sessions  []session.Session
	listCalls int
}

func (w *sessionsDialogWorkspace) ListSessions(context.Context) ([]session.Session, error) {
	w.listCalls++
	return append([]session.Session(nil), w.sessions...), nil
}

func sessionsDialogScreenText(scr uv.ScreenBuffer) string {
	var out []byte
	bounds := scr.Bounds()
	for y := range bounds.Dy() {
		for x := range bounds.Dx() {
			if cell := scr.CellAt(x, y); cell != nil {
				out = append(out, cell.Content...)
			}
		}
		out = append(out, '\n')
	}
	return string(out)
}

func TestOpenSessionsDialogAppliesEventsWithoutRelisting(t *testing.T) {
	u := newTestUI()
	ws := &sessionsDialogWorkspace{sessions: []session.Session{
		{ID: "s1", Title: "First", UpdatedAt: 10},
		{ID: "s2", Title: "Second", UpdatedAt: 5},
	}}
	u.com.Workspace = ws
	u.dialog = dialog.NewOverlay()

	require.Nil(t, u.openSessionsDialog())
	require.True(t, u.dialog.ContainsDialog(dialog.SessionsID))
	require.Equal(t, 1, ws.listCalls)

	_, _ = u.Update(pubsub.Event[session.Session]{
		Type:    pubsub.UpdatedEvent,
		Payload: session.Session{ID: "s1", Title: "Live Title", UpdatedAt: 20},
	})
	_, _ = u.Update(pubsub.Event[session.Session]{
		Type:    pubsub.CreatedEvent,
		Payload: session.Session{ID: "s3", Title: "Created Live", UpdatedAt: 30},
	})
	require.Equal(t, 1, ws.listCalls, "open-dialog updates must not trigger ListSessions")

	scr := uv.NewScreenBuffer(120, 40)
	u.dialog.Draw(scr, uv.Rect(0, 0, 120, 40))
	rendered := sessionsDialogScreenText(scr)
	require.Contains(t, rendered, "Live Title")
	require.Contains(t, rendered, "Created Live")

	_, _ = u.Update(pubsub.Event[session.Session]{
		Type:    pubsub.DeletedEvent,
		Payload: session.Session{ID: "s1"},
	})
	require.Equal(t, 1, ws.listCalls)
	scr = uv.NewScreenBuffer(120, 40)
	u.dialog.Draw(scr, uv.Rect(0, 0, 120, 40))
	require.NotContains(t, sessionsDialogScreenText(scr), "Live Title")
}
