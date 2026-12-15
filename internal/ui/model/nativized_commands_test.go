package model

import (
	"context"
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
)

// mergedNativizedSlashWorkspace exposes both the sideband command host and a
// sideband permission preset catalog, so compact and permission slash rows
// are absorbed into their native palette entries.
type mergedNativizedSlashWorkspace struct {
	*sidebandCommandWorkspace
	catalog workspace.PermissionPresetCatalog
}

func (w *mergedNativizedSlashWorkspace) PermissionPresetCatalog() workspace.PermissionPresetCatalog {
	return w.catalog
}

func (w *mergedNativizedSlashWorkspace) PermissionPresetState(string) (workspace.PermissionState, bool) {
	return workspace.PermissionState{}, false
}

func (w *mergedNativizedSlashWorkspace) SetPermissionPreset(context.Context, string, string) error {
	return nil
}

func TestNativizedPaletteMergesAndTypedSlashStillExecutes(t *testing.T) {
	t.Setenv("CRUSH_PERMISSIONS_PIPED", "")
	commands := []workspace.AgentCommand{
		{
			Name:         "compact",
			Description:  "Compact older conversation history",
			DefinitionID: "@deepseek-ai/dsh-command-compact",
			Source:       "@deepseek-ai/dsh-command-compact",
		},
		{
			Name:         "permission",
			Description:  "Switch the permission preset",
			Hint:         "<preset>",
			DefinitionID: "@deepseek-ai/dsh-permission-presets",
			Source:       "@deepseek-ai/dsh-permission-presets",
		},
	}
	ws := &mergedNativizedSlashWorkspace{
		sidebandCommandWorkspace: &sidebandCommandWorkspace{
			testWorkspace: testWorkspace{cfg: &config.Config{}, agentReady: true},
			merged:        commands,
			sideband:      commands,
			executeRes: workspace.CommandResult{
				Matched: true,
				Kind:    "success",
				Text:    "done",
			},
		},
		catalog: presetUnificationCatalog(),
	}
	u := newSidebandCommandUI(ws)

	// Entering "compact" in the palette runs the native Compact Conversation
	// action, which executes the sideband command.
	require.Nil(t, u.openCommandsDialog())
	palette := u.dialog.Dialog(dialog.CommandsID)
	require.NotNil(t, palette)
	scr := uv.NewScreenBuffer(120, 50)
	palette.Draw(scr, image.Rect(0, 0, 120, 50))
	for _, r := range "compact" {
		u.handleDialogMsg(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	cmd := u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.NotNil(t, cmd)
	require.False(t, u.dialog.ContainsDialog(dialog.CommandsID))
	runUICommand(u, cmd)
	require.Equal(t, []string{"/compact"}, ws.executeCalls)

	// Typed slash lines still execute through commands.execute even though
	// the palette slash rows were merged away.
	infos := submitSidebandCommand(t, u, "/compact")
	require.NotEmpty(t, infos)
	infos = submitSidebandCommand(t, u, "/permission read-only")
	require.NotEmpty(t, infos)
	require.Equal(t, []string{"/compact", "/compact", "/permission read-only"}, ws.executeCalls)
	require.Empty(t, ws.runPrompts)
	require.Equal(t, permission.PermissionModeNormal, ws.permMode,
		"a merged slash command must not route through ACP session/set_mode")
}
