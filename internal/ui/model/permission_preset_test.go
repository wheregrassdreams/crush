package model

import (
	"context"
	"errors"
	"image"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

type presetModelWorkspace struct {
	*countingWorkspace
	cfg                 *config.Config
	catalog             workspace.PermissionPresetCatalog
	states              map[string]workspace.PermissionState
	setErr              error
	modeSetCalls        int
	resolve             bool
	grantCalls          int
	denyCalls           int
	selectedOptionCalls int
	presetSetCalls      []struct{ sessionID, presetID string }
}

func (w *presetModelWorkspace) Config() *config.Config { return w.cfg }

func (w *presetModelWorkspace) PermissionGrant(permission.PermissionRequest) bool {
	w.grantCalls++
	return w.resolve
}

func (w *presetModelWorkspace) PermissionGrantPersistent(permission.PermissionRequest) bool {
	return w.resolve
}

func (w *presetModelWorkspace) PermissionDeny(permission.PermissionRequest) bool {
	w.denyCalls++
	return w.resolve
}

func (w *presetModelWorkspace) PermissionSelectOption(permission.PermissionRequest, string) bool {
	w.selectedOptionCalls++
	return w.resolve
}

func (w *presetModelWorkspace) PermissionSetMode(mode permission.PermissionMode) {
	w.modeSetCalls++
	w.countingWorkspace.PermissionSetMode(mode)
}

func (w *presetModelWorkspace) PermissionPresetCatalog() workspace.PermissionPresetCatalog {
	return w.catalog
}

func (w *presetModelWorkspace) PermissionPresetState(sessionID string) (workspace.PermissionState, bool) {
	state, ok := w.states[sessionID]
	return state, ok
}

func (w *presetModelWorkspace) SetPermissionPreset(_ context.Context, sessionID, presetID string) error {
	w.presetSetCalls = append(w.presetSetCalls, struct{ sessionID, presetID string }{sessionID, presetID})
	if w.setErr != nil {
		return w.setErr
	}
	state := w.states[sessionID]
	state.SessionID = sessionID
	state.Current = presetID
	w.states[sessionID] = state
	return nil
}

func newPresetModeUI(t *testing.T) (*UI, *presetModelWorkspace) {
	t.Helper()
	pinTTLs(t)
	ws := &presetModelWorkspace{
		countingWorkspace: &countingWorkspace{ready: true},
		cfg:               &config.Config{Options: &config.Options{TUI: &config.TUIOptions{}}},
		resolve:           true,
		catalog: workspace.PermissionPresetCatalog{
			DefaultPreset: "workspace-write",
			Options: []workspace.PermissionPreset{
				{ID: "read-only", Name: "read-only", Label: "Read only", Description: "Read files only", Available: true},
				{ID: "workspace-write", Name: "workspace-write", Label: "Workspace write", Description: "Write in workspace", Available: true},
				{ID: "danger-full-access", Name: "danger-full-access", Label: "Full access", Description: "No sandbox", Available: true},
			},
		},
		states: map[string]workspace.PermissionState{
			"s1": {SessionID: "s1", Current: "workspace-write"},
		},
	}
	u := newBusyUI(ws.countingWorkspace)
	u.com.Workspace = ws
	u.session = &session.Session{ID: "s1"}
	return u, ws
}

func drawDialogText(t *testing.T, d dialog.Dialog) string {
	t.Helper()
	scr := uv.NewScreenBuffer(140, 45)
	d.Draw(scr, image.Rect(0, 0, 140, 45))
	return ansi.Strip(scr.Render())
}

func TestPermissionModePickerShowsSidebandPresetsAndCallsSet(t *testing.T) {
	t.Setenv("CRUSH_PERMISSIONS_PIPED", "")
	u, ws := newPresetModeUI(t)
	u.openPermissionModeDialog()
	require.True(t, u.dialog.ContainsDialog(dialog.PermissionModeID))

	d := u.dialog.Dialog(dialog.PermissionModeID)
	text := drawDialogText(t, d)
	require.Contains(t, text, "Read only")
	require.Contains(t, text, "Workspace write")
	require.Contains(t, text, "Full access")
	require.NotContains(t, text, "Sysadmin")
	require.Equal(t, 1, strings.Count(text, "current"))

	// Move from the current workspace-write row to read-only and confirm.
	action := u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyUp})
	require.Nil(t, action)
	cmd := u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.False(t, u.dialog.ContainsDialog(dialog.PermissionModeID))
	require.NotNil(t, cmd)

	msg := cmd()
	setMsg, ok := msg.(permissionPresetSetMsg)
	require.True(t, ok, "expected async preset set, got %T", msg)
	require.Equal(t, "s1", setMsg.SessionID)
	require.Equal(t, "read-only", setMsg.PresetID)

	_, next := u.Update(msg)
	infos := collectInfoMsgs(t, []tea.Cmd{next})
	require.NotEmpty(t, infos)
	require.Equal(t, util.InfoTypeInfo, infos[0].Type)
	require.Contains(t, infos[0].Msg, "Read only")

	require.Len(t, ws.presetSetCalls, 1)
	require.Equal(t, "s1", ws.presetSetCalls[0].sessionID)
	require.Equal(t, "read-only", ws.presetSetCalls[0].presetID)
	require.Zero(t, ws.modeSetCalls, "selecting a sideband preset must not call PermissionSetMode/session.set_mode")
	state, ok := ws.PermissionPresetState("s1")
	require.True(t, ok)
	require.Equal(t, "read-only", state.Current)
}

func TestPermissionModePickerFailedPresetSetShowsWarning(t *testing.T) {
	t.Setenv("CRUSH_PERMISSIONS_PIPED", "")
	u, ws := newPresetModeUI(t)
	ws.setErr = errors.New("permissions.set failed: service unavailable")
	u.openPermissionModeDialog()
	u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyUp})
	cmd := u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.NotNil(t, cmd)
	msg := cmd()
	_, next := u.Update(msg)
	infos := collectInfoMsgs(t, []tea.Cmd{next})
	require.Len(t, infos, 1)
	require.Equal(t, util.InfoTypeWarn, infos[0].Type)
	require.Contains(t, infos[0].Msg, "Could not set permission preset")
	require.Contains(t, infos[0].Msg, "service unavailable")
	require.Zero(t, ws.modeSetCalls)
	state, _ := ws.PermissionPresetState("s1")
	require.Equal(t, "workspace-write", state.Current, "a failed set must keep the current preset")
}

func TestPermissionModePickerRefreshesOnCatalogChange(t *testing.T) {
	t.Setenv("CRUSH_PERMISSIONS_PIPED", "")
	u, ws := newPresetModeUI(t)
	u.openPermissionModeDialog()
	d := u.dialog.Dialog(dialog.PermissionModeID)
	require.NotContains(t, drawDialogText(t, d), "Auto")

	ws.catalog = workspace.PermissionPresetCatalog{
		DefaultPreset: "read-only",
		Options: []workspace.PermissionPreset{
			{ID: "read-only", Name: "read-only", Label: "Read only", Description: "Read files only", Available: true},
			{ID: "auto", Name: "auto", Label: "Auto", Description: "Auto review", Available: true},
		},
	}
	ws.states["s1"] = workspace.PermissionState{SessionID: "s1", Current: "auto"}
	_, _ = u.Update(workspace.PermissionPresetsUpdate{CatalogChanged: true})

	refreshed := drawDialogText(t, d)
	require.Contains(t, refreshed, "Auto")
	require.NotContains(t, refreshed, "Workspace write")
}

func TestApprovalMetadataEnrichesMatchingPermissionDialogWithoutResolving(t *testing.T) {
	t.Setenv("CRUSH_PERMISSIONS_PIPED", "")
	u, ws := newPresetModeUI(t)
	u.session = &session.Session{ID: "s1"}

	perm := permission.PermissionRequest{
		ID:          "perm-1",
		SessionID:   "s1",
		ToolCallID:  "call-1",
		ToolName:    "bash",
		Description: "run command",
	}
	u.dialog.OpenDialog(dialog.NewPermissions(u.com, perm))
	require.True(t, u.dialog.ContainsDialog(dialog.PermissionsID))
	d, ok := u.dialog.Dialog(dialog.PermissionsID).(*dialog.Permissions)
	require.True(t, ok)

	_, _ = u.Update(workspace.ApprovalMetadata{
		RequestID:     "appr-1",
		SessionID:     "s1",
		ToolName:      "edit",
		CallID:        "call-1",
		ApprovalID:    "approval-uuid-1",
		Reason:        "writes outside the workspace",
		DisplayReason: "Writes outside the workspace",
	})

	require.True(t, u.dialog.ContainsDialog(dialog.PermissionsID),
		"approval metadata must not close or resolve the pending dialog")
	require.Equal(t, "edit", d.ToolName())
	require.Equal(t, "approval-uuid-1", d.ApprovalID())
	text := drawDialogText(t, d)
	require.Contains(t, text, "Writes outside the workspace")
	require.Contains(t, text, "writes outside the workspace")
	require.Equal(t, "edit", d.ToolName())

	// No decision path was invoked by the metadata.
	require.Zero(t, ws.grantCalls)
	require.Zero(t, ws.denyCalls)
	require.Zero(t, ws.selectedOptionCalls)

	// The actual dialog answer still resolves through the workspace.
	u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, u.dialog.ContainsDialog(dialog.PermissionsID))
	require.Equal(t, 1, ws.denyCalls)
}

func TestApprovalMetadataBeforeRequestEnrichesWhenDialogOpens(t *testing.T) {
	t.Setenv("CRUSH_PERMISSIONS_PIPED", "")
	u, ws := newPresetModeUI(t)
	u.session = &session.Session{ID: "s1"}

	_, _ = u.Update(workspace.ApprovalMetadata{
		ToolName:      "bash",
		CallID:        "call-2",
		ApprovalID:    "approval-2",
		Reason:        "needs write",
		DisplayReason: "Needs write",
	})
	require.False(t, u.dialog.ContainsDialog(dialog.PermissionsID),
		"metadata alone must never open a permission dialog")

	_, _ = u.Update(pubsub.Event[permission.PermissionRequest]{
		Type: pubsub.CreatedEvent,
		Payload: permission.PermissionRequest{
			ID:         "perm-2",
			SessionID:  "s1",
			ToolCallID: "call-2",
			ToolName:   "bash",
		},
	})
	require.True(t, u.dialog.ContainsDialog(dialog.PermissionsID))
	d, ok := u.dialog.Dialog(dialog.PermissionsID).(*dialog.Permissions)
	require.True(t, ok)
	require.Equal(t, "approval-2", d.ApprovalID())
	require.Equal(t, "bash", d.ToolName())
	text := drawDialogText(t, d)
	require.Contains(t, text, "Needs write")
	require.Contains(t, text, "needs write")
	require.Zero(t, ws.grantCalls)
	require.Zero(t, ws.denyCalls)
}
