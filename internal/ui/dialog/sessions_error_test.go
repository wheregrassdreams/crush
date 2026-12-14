package dialog

import (
	"context"
	"errors"
	"image"
	"testing"

	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

type listErrorWorkspace struct {
	workspace.Workspace
	err error
}

func (w *listErrorWorkspace) ListSessions(context.Context) ([]session.Session, error) {
	return nil, w.err
}

func TestSessionsDialogShowsListError(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	d, err := NewSessions(&common.Common{
		Workspace: &listErrorWorkspace{err: errors.New("agent offline\x1b[31m")},
		Styles:    &sty,
	}, "")
	require.NoError(t, err)

	scr := uv.NewScreenBuffer(100, 40)
	d.Draw(scr, image.Rect(0, 0, 100, 40))
	rendered := commandsScreenText(scr)
	require.Contains(t, rendered, "Could not list sessions")
	require.Contains(t, rendered, "agent offline")
	require.NotContains(t, rendered, "No sessions yet")
	require.NotContains(t, rendered, "\x1b[31m")
}
