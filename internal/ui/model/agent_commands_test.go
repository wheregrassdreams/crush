package model

import (
	"image"
	"testing"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

// commandHostWorkspace adds an agent-advertised command list to the minimal
// test workspace.
type commandHostWorkspace struct {
	testWorkspace
	commands []workspace.AgentCommand
}

func (w *commandHostWorkspace) Commands(string) []workspace.AgentCommand {
	return w.commands
}

// TestOpenCommandsDialogShowsAgentCommands proves that the slash/palette menu
// merges the commands the connected agent advertises, with their descriptions,
// into the existing command list.
func TestOpenCommandsDialogShowsAgentCommands(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	ws := &commandHostWorkspace{
		testWorkspace: testWorkspace{cfg: &config.Config{}},
		commands: []workspace.AgentCommand{
			{Name: "review", Description: "Review the current diff"},
			{Name: "test", Description: "Run the test suite"},
		},
	}
	u := &UI{
		com:    &common.Common{Workspace: ws, Styles: &sty},
		dialog: dialog.NewOverlay(),
	}

	require.Nil(t, u.openCommandsDialog(), "opening the palette is synchronous")
	d := u.dialog.Dialog(dialog.CommandsID)
	require.NotNil(t, d)

	scr := uv.NewScreenBuffer(120, 40)
	d.Draw(scr, image.Rect(0, 0, 120, 40))
	rendered := screenBufferText(scr)

	require.Contains(t, rendered, "/review")
	require.Contains(t, rendered, "Review the current diff")
	require.Contains(t, rendered, "/test")
	require.Contains(t, rendered, "Run the test suite")
}
