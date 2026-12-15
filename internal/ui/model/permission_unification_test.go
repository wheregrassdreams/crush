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
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

type presetPlanModelWorkspace struct {
	*presetModelWorkspace
	planAvailable bool
	planStates    map[string]workspace.PlanModeState
	planSetCalls  []bool
}

func (w *presetPlanModelWorkspace) PlanModeAvailable() bool { return w.planAvailable }

func (w *presetPlanModelWorkspace) PlanModeState(sessionID string) (workspace.PlanModeState, bool) {
	state, ok := w.planStates[sessionID]
	return state, ok
}

func (w *presetPlanModelWorkspace) SetPlanMode(_ context.Context, sessionID string, active bool) (workspace.PlanModeState, error) {
	w.planSetCalls = append(w.planSetCalls, active)
	state := workspace.PlanModeState{Active: active}
	if w.planStates == nil {
		w.planStates = make(map[string]workspace.PlanModeState)
	}
	w.planStates[sessionID] = state
	return state, nil
}

func presetUnificationCatalog() workspace.PermissionPresetCatalog {
	return workspace.PermissionPresetCatalog{
		DefaultPreset: workspace.PermissionPresetWorkspaceWrite,
		Options: []workspace.PermissionPreset{
			{ID: workspace.PermissionPresetReadOnly, Name: "read-only", Label: "Read only", Description: "Read files only", Available: true},
			{ID: workspace.PermissionPresetWorkspaceWrite, Name: "workspace-write", Label: "Workspace write", Description: "Write in workspace", Available: true},
			{ID: workspace.PermissionPresetDangerFullAccess, Name: "danger-full-access", Label: "Full access", Description: "No sandbox", Available: true},
		},
	}
}

func newPresetUnificationUI(t *testing.T, current string, withPlan bool) (*UI, *presetPlanModelWorkspace) {
	t.Helper()
	pinTTLs(t)
	base := &presetModelWorkspace{
		countingWorkspace: &countingWorkspace{ready: true},
		cfg:               &config.Config{Options: &config.Options{TUI: &config.TUIOptions{}}},
		resolve:           true,
		catalog:           presetUnificationCatalog(),
		states: map[string]workspace.PermissionState{
			"s1": {SessionID: "s1", Current: current},
		},
	}
	ws := &presetPlanModelWorkspace{
		presetModelWorkspace: base,
		planAvailable:        withPlan,
		planStates:           map[string]workspace.PlanModeState{},
	}
	u := newBusyUI(base.countingWorkspace)
	u.com.Workspace = ws
	u.session = &session.Session{ID: "s1"}
	u.textarea.Focus()
	u.textarea.SetWidth(40)
	u.mode = uiInputModeCode
	u.permModeCache.set(permission.PermissionModeNormal)
	u.setEditorPrompt(permission.PermissionModeNormal)
	return u, ws
}

func altYMsg() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: 'y', Mod: tea.ModAlt}
}

func shiftTabMsg() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
}

func TestSidebandPresetYoloToggleUsesPermissionsSetAndRestoresPrevious(t *testing.T) {
	t.Setenv("CRUSH_PERMISSIONS_PIPED", "")
	for _, start := range []string{
		workspace.PermissionPresetReadOnly,
		workspace.PermissionPresetWorkspaceWrite,
	} {
		t.Run(start, func(t *testing.T) {
			u, ws := newPresetUnificationUI(t, start, false)
			normalPrompt := ansi.Strip(u.textarea.View())

			_, cmd := u.Update(altYMsg())
			require.NotNil(t, cmd)
			msgs := runUICommand(u, cmd)

			require.Len(t, ws.presetSetCalls, 1)
			require.Equal(t, "s1", ws.presetSetCalls[0].sessionID)
			require.Equal(t, workspace.PermissionPresetDangerFullAccess, ws.presetSetCalls[0].presetID)
			require.Zero(t, ws.modeSetCalls, "sideband YOLO must not call PermissionSetMode/session/set_mode")
			require.Equal(t, permission.PermissionModeYolo, u.permModeCached())
			require.True(t, u.yoloActive())
			require.Contains(t, msgs, util.InfoMsg{Type: util.InfoTypeYolo, Msg: yoloModeBannerMsg})
			yoloPrompt := ansi.Strip(u.textarea.View())
			require.NotEqual(t, normalPrompt, yoloPrompt, "YOLO presentation must update the prompt")
			require.Contains(t, yoloPrompt, "!")

			// Toggling off restores the exact non-danger preset we started on.
			_, cmd = u.Update(altYMsg())
			require.NotNil(t, cmd)
			msgs = runUICommand(u, cmd)

			require.Len(t, ws.presetSetCalls, 2)
			require.Equal(t, start, ws.presetSetCalls[1].presetID)
			require.Zero(t, ws.modeSetCalls, "toggling off must also stay on permissions.set")
			require.Equal(t, permission.PermissionModeNormal, u.permModeCached())
			require.False(t, u.yoloActive())
			require.Equal(t, normalPrompt, ansi.Strip(u.textarea.View()),
				"turning YOLO off must restore the normal prompt")
			require.NotEmpty(t, msgs)
		})
	}
}

func TestSidebandPresetYoloToggleFallbackRestoreWorkspaceWrite(t *testing.T) {
	t.Setenv("CRUSH_PERMISSIONS_PIPED", "")
	u, ws := newPresetUnificationUI(t, workspace.PermissionPresetDangerFullAccess, false)

	// Current preset is danger-full-access and no previous preset was
	// remembered: toggling off falls back to workspace-write.
	_, cmd := u.Update(altYMsg())
	require.NotNil(t, cmd)
	runUICommand(u, cmd)

	require.Len(t, ws.presetSetCalls, 1)
	require.Equal(t, workspace.PermissionPresetWorkspaceWrite, ws.presetSetCalls[0].presetID)
	require.Zero(t, ws.modeSetCalls)
	require.Equal(t, permission.PermissionModeNormal, u.permModeCached())
	require.False(t, u.yoloActive())
}

func TestSidebandPresetShiftTabYoloRungUsesPresetToggle(t *testing.T) {
	t.Setenv("CRUSH_PERMISSIONS_PIPED", "")
	for _, start := range []string{
		workspace.PermissionPresetReadOnly,
		workspace.PermissionPresetWorkspaceWrite,
	} {
		t.Run(start, func(t *testing.T) {
			u, ws := newPresetUnificationUI(t, start, true)

			// code -> plan: the plan rung stays native DSH plan mode.
			_, cmd := u.Update(shiftTabMsg())
			require.NotNil(t, cmd)
			msgs := runUICommand(u, cmd)
			require.Equal(t, []bool{true}, ws.planSetCalls)
			require.Empty(t, ws.presetSetCalls)
			require.Equal(t, uiInputModePlan, u.mode)
			require.Contains(t, msgs, util.InfoMsg{Type: util.InfoTypePlan, Msg: planModeBannerMsg})

			// plan -> YOLO: leaves plan.set and selects danger-full-access via
			// permissions.set, with no ACP session/set_mode.
			_, cmd = u.Update(shiftTabMsg())
			require.NotNil(t, cmd)
			msgs = runUICommand(u, cmd)
			require.Equal(t, []bool{true, false}, ws.planSetCalls)
			require.Len(t, ws.presetSetCalls, 1)
			require.Equal(t, workspace.PermissionPresetDangerFullAccess, ws.presetSetCalls[0].presetID)
			require.Zero(t, ws.modeSetCalls)
			require.Equal(t, uiInputModeCode, u.mode)
			require.Equal(t, permission.PermissionModeYolo, u.permModeCached())
			require.True(t, u.yoloActive())
			require.Contains(t, msgs, util.InfoMsg{Type: util.InfoTypeYolo, Msg: yoloModeBannerMsg})
			u.status.SetMode(u.mode, u.permModeCached())
			require.Contains(t, ansi.Strip(u.status.modeBadge()), "YOLO MODE")

			// code + YOLO -> code: the YOLO rung turns off via permissions.set
			// and restores the previous non-danger preset.
			_, cmd = u.Update(shiftTabMsg())
			require.NotNil(t, cmd)
			msgs = runUICommand(u, cmd)
			require.Equal(t, []bool{true, false}, ws.planSetCalls)
			require.Len(t, ws.presetSetCalls, 2)
			require.Equal(t, start, ws.presetSetCalls[1].presetID)
			require.Zero(t, ws.modeSetCalls)
			require.Equal(t, uiInputModeCode, u.mode)
			require.Equal(t, permission.PermissionModeNormal, u.permModeCached())
			require.False(t, u.yoloActive())
			require.Contains(t, msgs, util.InfoMsg{Type: util.InfoTypeInfo, Msg: "input mode: code"})
		})
	}
}

func TestSidebandPermissionNotificationsSyncBadgeAndPrompt(t *testing.T) {
	t.Setenv("CRUSH_PERMISSIONS_PIPED", "")
	u, _ := newPresetUnificationUI(t, workspace.PermissionPresetWorkspaceWrite, false)
	normalPrompt := ansi.Strip(u.textarea.View())

	// A sideband notification that reports danger-full-access switches the
	// local UI to YOLO presentation without any ACP mode call.
	_, _ = u.Update(workspace.PermissionPresetsUpdate{
		SessionID:    "s1",
		StateChanged: true,
		State:        workspace.PermissionState{SessionID: "s1", Current: workspace.PermissionPresetDangerFullAccess},
	})
	require.Equal(t, permission.PermissionModeYolo, u.permModeCached())
	require.True(t, u.yoloActive())
	require.NotEqual(t, normalPrompt, ansi.Strip(u.textarea.View()))
	require.Contains(t, ansi.Strip(u.textarea.View()), "!")
	u.status.SetMode(u.mode, u.permModeCached())
	require.Contains(t, ansi.Strip(u.status.modeBadge()), "YOLO MODE")
	require.NotContains(t, ansi.Strip(u.status.modeBadge()), "SYSADMIN")

	// Any other preset maps back to normal presentation, never Sysadmin.
	_, _ = u.Update(workspace.PermissionPresetsUpdate{
		SessionID:    "s1",
		StateChanged: true,
		State:        workspace.PermissionState{SessionID: "s1", Current: workspace.PermissionPresetReadOnly},
	})
	require.Equal(t, permission.PermissionModeNormal, u.permModeCached())
	require.False(t, u.yoloActive())
	require.Equal(t, normalPrompt, ansi.Strip(u.textarea.View()))
	u.status.SetMode(u.mode, u.permModeCached())
	require.Empty(t, ansi.Strip(u.status.modeBadge()))
}

func TestSidebandPermissionSetErrorsRollbackAndWarn(t *testing.T) {
	t.Setenv("CRUSH_PERMISSIONS_PIPED", "")
	t.Run("toggle on failure", func(t *testing.T) {
		u, ws := newPresetUnificationUI(t, workspace.PermissionPresetWorkspaceWrite, false)
		normalPrompt := ansi.Strip(u.textarea.View())
		ws.setErr = errors.New("permissions.set failed: service unavailable")

		_, cmd := u.Update(altYMsg())
		require.NotNil(t, cmd)
		msgs := runUICommand(u, cmd)

		require.Len(t, ws.presetSetCalls, 1)
		require.Equal(t, workspace.PermissionPresetDangerFullAccess, ws.presetSetCalls[0].presetID)
		require.Zero(t, ws.modeSetCalls)
		require.Equal(t, permission.PermissionModeNormal, u.permModeCached(),
			"a failed permissions.set must leave the previous presentation")
		require.False(t, u.yoloActive())
		require.Equal(t, normalPrompt, ansi.Strip(u.textarea.View()))
		var warned bool
		for _, msg := range msgs {
			if info, ok := msg.(util.InfoMsg); ok && info.Type == util.InfoTypeWarn &&
				strings.Contains(info.Msg, "Could not set permission preset") &&
				strings.Contains(info.Msg, "service unavailable") {
				warned = true
			}
		}
		require.True(t, warned, "failed toggle must warn: %#v", msgs)
		state, _ := ws.PermissionPresetState("s1")
		require.Equal(t, workspace.PermissionPresetWorkspaceWrite, state.Current)
	})

	t.Run("toggle off failure keeps danger", func(t *testing.T) {
		u, ws := newPresetUnificationUI(t, workspace.PermissionPresetDangerFullAccess, false)
		ws.setErr = errors.New("rejected")
		_, cmd := u.Update(altYMsg())
		require.NotNil(t, cmd)
		msgs := runUICommand(u, cmd)

		require.Len(t, ws.presetSetCalls, 1)
		require.Equal(t, workspace.PermissionPresetWorkspaceWrite, ws.presetSetCalls[0].presetID)
		require.Zero(t, ws.modeSetCalls)
		require.Equal(t, permission.PermissionModeYolo, u.permModeCached(),
			"a failed turn-off must keep YOLO presentation")
		require.True(t, u.yoloActive())
		var warned bool
		for _, msg := range msgs {
			if info, ok := msg.(util.InfoMsg); ok && info.Type == util.InfoTypeWarn &&
				strings.Contains(info.Msg, "rejected") {
				warned = true
			}
		}
		require.True(t, warned)
	})
}

func TestSidebandPresetsPaletteMergesSysadminAndPickerIsCanonical(t *testing.T) {
	t.Setenv("CRUSH_PERMISSIONS_PIPED", "")
	u, _ := newPresetUnificationUI(t, workspace.PermissionPresetWorkspaceWrite, false)
	require.Nil(t, u.openCommandsDialog())
	palette := u.dialog.Dialog(dialog.CommandsID)
	require.NotNil(t, palette)
	scr := uv.NewScreenBuffer(120, 60)
	// First draw records the window width; a width change otherwise resets
	// the palette filter before Draw.
	palette.Draw(scr, image.Rect(0, 0, 120, 60))
	for _, r := range "sysadmin" {
		u.handleDialogMsg(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	palette.Draw(scr, image.Rect(0, 0, 120, 60))
	rendered := screenBufferText(scr)
	require.NotContains(t, rendered, "Toggle Sysadmin Mode")
	require.NotContains(t, rendered, "Permission")

	u.openPermissionModeDialog()
	require.True(t, u.dialog.ContainsDialog(dialog.PermissionModeID))
	picker := u.dialog.Dialog(dialog.PermissionModeID)
	text := drawDialogText(t, picker)
	require.Contains(t, text, "Read only")
	require.Contains(t, text, "Workspace write")
	require.Contains(t, text, "Full access")
	require.NotContains(t, text, "Sysadmin")
	require.NotContains(t, text, "YOLO")
}

func TestLocalPermissionModesUnchangedWithoutSidebandPresets(t *testing.T) {
	t.Parallel()
	ws := &countingWorkspace{ready: true, permMode: permission.PermissionModeNormal}
	u := newBusyUI(ws)
	u.session = sessionForTest("s1")
	u.textarea.Focus()
	u.textarea.SetWidth(40)

	_, cmd := u.Update(altYMsg())
	require.NotNil(t, cmd)
	runUICommand(u, cmd)
	require.Equal(t, 1, ws.permSetCalls, "without presets alt+y uses the local PermissionSetMode")
	require.Equal(t, permission.PermissionModeYolo, u.permModeCached())
	require.True(t, u.yoloActive())

	// Palette still exposes the local Sysadmin action and Permission alias.
	require.Nil(t, u.openCommandsDialog())
	palette := u.dialog.Dialog(dialog.CommandsID)
	require.NotNil(t, palette)
	scr := uv.NewScreenBuffer(120, 60)
	palette.Draw(scr, image.Rect(0, 0, 120, 60))
	for _, r := range "sysadmin" {
		u.handleDialogMsg(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	palette.Draw(scr, image.Rect(0, 0, 120, 60))
	require.Contains(t, screenBufferText(scr), "Toggle Sysadmin Mode")
}
