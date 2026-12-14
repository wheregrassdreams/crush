package model

import (
	"image"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// TestPermissionModePickerOpensFromPalette walks the real palette path: the
// Permission command opens the picker and closes the palette, and choosing a
// mode closes the picker and applies the mode.
func TestPermissionModePickerOpensFromPalette(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.dialog = dialog.NewOverlay()
	ws := &testWorkspace{cfg: &config.Config{}}
	u.com.Workspace = ws

	u.openCommandsDialog()
	require.True(t, u.dialog.ContainsDialog(dialog.CommandsID))

	for _, r := range "permission" {
		u.handleDialogMsg(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEnter})

	require.True(t, u.dialog.ContainsDialog(dialog.PermissionModeID),
		"the Permission palette action must open the permission mode picker")
	require.False(t, u.dialog.ContainsDialog(dialog.CommandsID),
		"opening the picker must close the command palette")

	// The current mode (Normal) is preselected; walk to Sysadmin and pick it.
	u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEnter})

	require.False(t, u.dialog.ContainsDialog(dialog.PermissionModeID),
		"choosing a mode must close the picker")
	require.Equal(t, permission.PermissionModeSysadmin, ws.permMode)
}

// TestPermissionModePickerClickAppliesModeThroughRouter opens the picker
// from the palette and clicks a mode row in a painted frame. The click has
// to travel through the z-ordered router's modal region, which is published
// by Draw, and still apply the mode exactly like Enter does.
func TestPermissionModePickerClickAppliesModeThroughRouter(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	ws := &testWorkspace{cfg: &config.Config{}}
	u.com.Workspace = ws

	u.openCommandsDialog()
	for _, r := range "permission" {
		u.handleDialogMsg(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, u.dialog.ContainsDialog(dialog.PermissionModeID))
	require.False(t, u.dialog.ContainsDialog(dialog.CommandsID))

	// Paint the frame so the router registers the modal's screen region.
	u.mouseEnabled = true
	view := u.View()
	require.Equal(t, tea.MouseModeAllMotion, view.MouseMode,
		"a hoverable modal must request motion for its row highlighting")

	row := -1
	for i, line := range strings.Split(ansi.Strip(view.Content), "\n") {
		if strings.Contains(line, "Sysadmin") {
			row = i
			break
		}
	}
	require.NotEqual(t, -1, row, "the Sysadmin row must be visible")

	point := image.Pt(u.width/2, row)
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: point.X, Y: point.Y}))
	require.Equal(t, "dialog", u.router().Hovered(),
		"the painted modal region must own the pointer at the row")

	u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))

	require.False(t, u.dialog.ContainsDialog(dialog.PermissionModeID),
		"clicking a mode row must close the picker")
	require.Equal(t, permission.PermissionModeSysadmin, ws.permMode,
		"clicking a mode row must apply that mode")
}
