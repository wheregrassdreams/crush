package model

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/ui/dialog"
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
