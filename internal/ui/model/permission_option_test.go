package model

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/workspace"
)

// optionWorkspace records which permission resolution path the UI took.
type optionWorkspace struct {
	workspace.Workspace

	selectedOption string
	selectedPerm   permission.PermissionRequest
	grantCalls     int
	denyCalls      int
}

func (w *optionWorkspace) PermissionSelectOption(perm permission.PermissionRequest, optionID string) bool {
	w.selectedOption = optionID
	w.selectedPerm = perm
	return true
}

func (w *optionWorkspace) PermissionGrant(permission.PermissionRequest) bool {
	w.grantCalls++
	return true
}

func (w *optionWorkspace) PermissionDeny(permission.PermissionRequest) bool {
	w.denyCalls++
	return true
}

// TestPermissionResponseSendsExactOptionID verifies that an agent option
// chosen in the dialog goes to the workspace as its own ID, not as a binary
// grant.
func TestPermissionResponseSendsExactOptionID(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.dialog = dialog.NewOverlay()
	ws := &optionWorkspace{}
	u.com.Workspace = ws

	perm := permission.PermissionRequest{
		ID:         "perm-1",
		ToolCallID: "call-1",
		Options: []permission.PermissionOption{
			{ID: "allow-once", Name: "Allow once", Kind: permission.OptionKindAllowOnce},
			{ID: "allow-always", Name: "Always allow", Kind: permission.OptionKindAllowAlways},
		},
	}
	u.dialog.OpenDialog(dialog.NewPermissions(u.com, perm))
	u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyTab})
	u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEnter})

	require.Equal(t, "allow-always", ws.selectedOption)
	require.Equal(t, perm, ws.selectedPerm)
	require.Zero(t, ws.grantCalls, "the exact option path must not fall back to a bool")
	require.Zero(t, ws.denyCalls)
}

// TestPermissionResponseWithoutOptionIDFallsBack verifies that the legacy
// three-button dialog still resolves through the binary methods.
func TestPermissionResponseWithoutOptionIDFallsBack(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.dialog = dialog.NewOverlay()
	ws := &optionWorkspace{}
	u.com.Workspace = ws

	perm := permission.PermissionRequest{ID: "perm-2", ToolCallID: "call-2"}
	u.dialog.OpenDialog(dialog.NewPermissions(u.com, perm))
	u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEnter})

	require.Empty(t, ws.selectedOption)
	require.Equal(t, 1, ws.grantCalls)
	require.Zero(t, ws.denyCalls)
}
