package dialog

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/stretchr/testify/require"
)

type presetHostWorkspace struct {
	*hoverTestWorkspace
	catalog  workspace.PermissionPresetCatalog
	states   map[string]workspace.PermissionState
	setErr   error
	setCalls []struct {
		sessionID string
		presetID  string
	}
	mode permission.PermissionMode
}

func (w *presetHostWorkspace) PermissionMode() permission.PermissionMode { return w.mode }
func (w *presetHostWorkspace) PermissionSetMode(mode permission.PermissionMode) {
	w.mode = mode
}

func (w *presetHostWorkspace) PermissionPresetCatalog() workspace.PermissionPresetCatalog {
	return w.catalog
}

func (w *presetHostWorkspace) PermissionPresetState(sessionID string) (workspace.PermissionState, bool) {
	state, ok := w.states[sessionID]
	return state, ok
}

func (w *presetHostWorkspace) SetPermissionPreset(_ context.Context, sessionID, presetID string) error {
	w.setCalls = append(w.setCalls, struct {
		sessionID string
		presetID  string
	}{sessionID: sessionID, presetID: presetID})
	return w.setErr
}

func newPresetModePicker(t *testing.T, catalog workspace.PermissionPresetCatalog, current string) (*PermissionMode, *presetHostWorkspace) {
	t.Helper()
	com := newHoverCommon()
	ws := &presetHostWorkspace{
		hoverTestWorkspace: &hoverTestWorkspace{cfg: com.Workspace.Config()},
		catalog:            catalog,
		states: map[string]workspace.PermissionState{
			"sess-a": {SessionID: "sess-a", Current: current},
		},
	}
	com.Workspace = ws
	p := NewPermissionMode(com, "sess-a")
	drawHoverDialog(p)
	return p, ws
}

func testPresetCatalog() workspace.PermissionPresetCatalog {
	return workspace.PermissionPresetCatalog{
		DefaultPreset: "workspace-write",
		Options: []workspace.PermissionPreset{
			{ID: "read-only", Name: "read-only", Label: "Read only", Description: "Read files only", Available: true},
			{ID: "workspace-write", Name: "workspace-write", Label: "Workspace write", Description: "Write inside the workspace", Available: true},
			{ID: "danger-full-access", Name: "danger-full-access", Label: "Full access", Description: "No sandbox", Available: true},
		},
	}
}

func TestPermissionModePickerUsesSidebandPresets(t *testing.T) {
	t.Parallel()

	p, _ := newPresetModePicker(t, testPresetCatalog(), "workspace-write")
	rendered := dialogText(p)

	require.Contains(t, rendered, "Read only")
	require.Contains(t, rendered, "Workspace write")
	require.Contains(t, rendered, "Full access")
	require.Contains(t, rendered, "Write inside the workspace")
	require.NotContains(t, rendered, "Sysadmin", "sideband presets replace the hardcoded modes")
	require.Equal(t, 1, strings.Count(rendered, "current"))

	items := permissionModeItems(p)
	require.Len(t, items, 3)
	require.Equal(t, 1, p.list.Selected(), "the current sideband preset must be preselected")
	require.Equal(t, "workspace-write", items[1].option.PresetID)
	require.True(t, items[1].current)

	action := p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyUp})
	require.Nil(t, action)
	action = p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	selected, ok := action.(ActionSetPermissionPreset)
	require.True(t, ok, "enter must choose a sideband preset, got %T", action)
	require.Equal(t, "sess-a", selected.SessionID)
	require.Equal(t, "read-only", selected.PresetID)
	require.Equal(t, "Read only", selected.Name)
}

func TestPermissionModePickerDisablesUnavailablePreset(t *testing.T) {
	t.Parallel()

	catalog := testPresetCatalog()
	catalog.Options = append(catalog.Options, workspace.PermissionPreset{
		ID:          "locked",
		Name:        "locked",
		Description: "Not available here",
		Available:   false,
	})
	p, _ := newPresetModePicker(t, catalog, "read-only")
	for _, r := range "locked" {
		p.HandleMsg(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	require.Len(t, p.list.FilteredItems(), 1)
	drawHoverDialog(p)
	rendered := dialogText(p)
	require.Contains(t, rendered, "locked")
	require.Contains(t, rendered, "unavailable")
	action := p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Nil(t, action, "an unavailable preset must not be selectable")
}

func TestPermissionModePickerFallsBackWhenCatalogEmpty(t *testing.T) {
	t.Parallel()

	com := newHoverCommon()
	ws := &presetHostWorkspace{
		hoverTestWorkspace: &hoverTestWorkspace{cfg: com.Workspace.Config()},
		states:             map[string]workspace.PermissionState{},
		mode:               permission.PermissionModeNormal,
	}
	com.Workspace = ws
	p := NewPermissionMode(com, "sess-a")
	items := permissionModeItems(p)
	require.Len(t, items, 3)
	require.Equal(t, permission.PermissionModeNormal, items[0].option.Mode)
	require.Equal(t, permission.PermissionModeYolo, items[1].option.Mode)
	require.Equal(t, permission.PermissionModeSysadmin, items[2].option.Mode)
}

func TestPermissionModePickerRefreshAppliesCatalogChange(t *testing.T) {
	t.Parallel()

	p, ws := newPresetModePicker(t, testPresetCatalog(), "read-only")
	ws.catalog = workspace.PermissionPresetCatalog{
		DefaultPreset: "read-only",
		Options: []workspace.PermissionPreset{
			{ID: "read-only", Name: "read-only", Label: "Read only", Description: "Read files only", Available: true},
			{ID: "auto", Name: "auto", Label: "Auto", Description: "Auto review", Available: true},
		},
	}
	ws.states["sess-a"] = workspace.PermissionState{SessionID: "sess-a", Current: "auto"}
	p.Refresh()
	rendered := dialogText(p)
	require.Contains(t, rendered, "Auto")
	require.NotContains(t, rendered, "Workspace write")
	items := permissionModeItems(p)
	require.Len(t, items, 2)
	require.Equal(t, 1, p.list.Selected(), "refresh must select the new current preset")
	require.Equal(t, "auto", items[1].option.PresetID)
}
