package dialog

import (
	"context"
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

// hoverTestWorkspace is the minimal workspace the list dialogs need: the
// config for their theme/command defaults and a session list for the
// sessions picker.
type hoverTestWorkspace struct {
	workspace.Workspace
	cfg      *config.Config
	sessions []session.Session
}

func (w *hoverTestWorkspace) Config() *config.Config { return w.cfg }

func (w *hoverTestWorkspace) ListSessions(context.Context) ([]session.Session, error) {
	return w.sessions, nil
}

func newHoverCommon() *common.Common {
	sty := styles.CharmtonePantera()
	return &common.Common{
		Workspace: &hoverTestWorkspace{cfg: &config.Config{}},
		Styles:    &sty,
	}
}

func drawHoverDialog(d Dialog) {
	scr := uv.NewScreenBuffer(100, 40)
	d.Draw(scr, image.Rect(0, 0, 100, 40))
}

// firstHoverableRow returns the first unselected list row that accepts
// hover and its viewport-relative y offset. Hovering the selected row would
// be invisible because the selection style wins.
func firstHoverableRow(t *testing.T, l *list.List) (int, int) {
	t.Helper()
	for idx := 0; idx < l.Len(); idx++ {
		if idx == l.Selected() {
			continue
		}
		if _, ok := l.ItemAt(idx).(list.Hoverable); !ok {
			continue
		}
		for y := 0; y < l.Height(); y++ {
			got, _ := l.ItemIndexAtPosition(1, y)
			if got == idx {
				return idx, y
			}
			if got > idx {
				break
			}
		}
	}
	require.FailNow(t, "no hoverable row is visible")
	return 0, 0
}

// assertRowHover checks the shared contract for every list dialog: motion
// over a row highlights it without moving the selection, and moving off the
// list clears the highlight.
func assertRowHover(t *testing.T, d Dialog, l *list.List, area image.Rectangle, handle func(tea.Msg) Action) {
	t.Helper()
	require.False(t, area.Empty(), "dialog list must have been laid out")
	require.True(t, d.(HoverDialog).HandlesHover(), "a populated list must request hover events")

	drawHoverDialog(d)
	idx, y := firstHoverableRow(t, l)
	item := l.ItemAt(idx)
	before := item.Render(l.Width())
	selected := l.Selected()

	inside := tea.MouseMotionMsg(tea.Mouse{X: area.Min.X + 1, Y: area.Min.Y + y})
	handle(inside)
	require.Equal(t, selected, l.Selected(), "hover must not move the selection")
	require.True(t, item == l.HoverItem(), "the row under the pointer must be the hover target")

	// Rendering applies the hover state to the row.
	drawHoverDialog(d)
	require.NotEqual(t, before, item.Render(l.Width()), "hovered row must render highlighted")

	outside := tea.MouseMotionMsg(tea.Mouse{X: area.Min.X - 1, Y: area.Min.Y - 1})
	handle(outside)
	require.Nil(t, l.HoverItem(), "leaving the list must clear the hover target")
	drawHoverDialog(d)
	require.Equal(t, before, item.Render(l.Width()), "unhovered row must render normally")
}

func TestCommandsDialogHoverHighlightsRow(t *testing.T) {
	t.Parallel()

	commands, err := NewCommands(newHoverCommon(), "", false, false, false, false, nil)
	require.NoError(t, err)
	drawHoverDialog(commands)
	assertRowHover(t, commands, commands.list.List, commands.listArea, commands.HandleMsg)
}

func TestSessionsDialogHoverHighlightsRow(t *testing.T) {
	t.Parallel()

	com := newHoverCommon()
	com.Workspace = &hoverTestWorkspace{
		cfg: &config.Config{},
		sessions: []session.Session{
			{ID: "s1", Title: "First"},
			{ID: "s2", Title: "Second"},
		},
	}
	sessions, err := NewSessions(com, "s1")
	require.NoError(t, err)
	drawHoverDialog(sessions)
	assertRowHover(t, sessions, sessions.list.List, sessions.sessionListArea(), sessions.HandleMsg)
}

func TestModelsDialogHoverHighlightsRow(t *testing.T) {
	t.Parallel()

	models := NewModels(newHoverCommon(), testModelOption())
	drawHoverDialog(models)
	assertRowHover(t, models, models.list.List, models.listArea, models.HandleMsg)
}

func TestThemeDialogHoverHighlightsRow(t *testing.T) {
	t.Parallel()

	theme := NewTheme(newHoverCommon())
	drawHoverDialog(theme)
	assertRowHover(t, theme, theme.list.List, theme.listArea, theme.HandleMsg)
}
