package dialog

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
)

type planPaletteWorkspace struct {
	workspace.Workspace
	cfg       *config.Config
	commands  []workspace.AgentCommand
	available bool
}

func (w *planPaletteWorkspace) Config() *config.Config { return w.cfg }

func (w *planPaletteWorkspace) Commands(string) []workspace.AgentCommand { return w.commands }

func (w *planPaletteWorkspace) PlanModeAvailable() bool { return w.available }

func (w *planPaletteWorkspace) PlanModeState(string) (workspace.PlanModeState, bool) {
	return workspace.PlanModeState{}, false
}

func (w *planPaletteWorkspace) SetPlanMode(context.Context, string, bool) (workspace.PlanModeState, error) {
	return workspace.PlanModeState{}, nil
}

func newPlanPaletteCommands(t *testing.T, available bool, cmds []workspace.AgentCommand) *Commands {
	t.Helper()
	sty := styles.CharmtonePantera()
	ws := &planPaletteWorkspace{
		cfg:       &config.Config{},
		commands:  cmds,
		available: available,
	}
	c, err := NewCommands(&common.Common{Workspace: ws, Styles: &sty}, "sess", true, false, false, false, nil)
	require.NoError(t, err)
	return c
}

func dshPlanAgentCommand() workspace.AgentCommand {
	return workspace.AgentCommand{
		Name:         "plan",
		Description:  "Enter or leave plan mode",
		Hint:         "[off|message]",
		DefinitionID: "@deepseek-ai/dsh-plan-mode",
		Source:       "@deepseek-ai/dsh-plan-mode",
	}
}

func TestCommandsPaletteHidesPlanWhenNativePlanAvailable(t *testing.T) {
	t.Parallel()

	c := newPlanPaletteCommands(t, true, []workspace.AgentCommand{
		dshPlanAgentCommand(),
		{Name: "review", Description: "Review the current diff"},
	})
	items := agentPaletteItems(t, c)
	require.Len(t, items, 1, "the /plan agent row must be hidden behind the native entry")
	require.Equal(t, "/review", items[0].title)
	require.Nil(t, commandByID(c, "agent_plan"))

	native := commandByID(c, "plan_mode")
	require.NotNil(t, native, "one native Plan Mode palette entry must exist")
	require.Equal(t, "Plan Mode", native.title)
	_, ok := native.Action().(ActionTogglePlanMode)
	require.True(t, ok, "Plan Mode must dispatch ActionTogglePlanMode, got %T", native.Action())
	for _, alias := range []string{"plan", "planning"} {
		require.Contains(t, native.Filter(), alias)
	}

	titles := commandTitles(c)
	planEntries := 0
	for _, title := range titles {
		if strings.EqualFold(title, "/plan") || strings.EqualFold(title, "Plan Mode") {
			planEntries++
		}
	}
	require.Equal(t, 1, planEntries, "there must be exactly one visible plan entry")
	rendered := dialogText(c)
	require.NotContains(t, rendered, "/plan")
	require.Contains(t, rendered, "Plan Mode")
}

func TestCommandsPaletteKeepsSlashPlanWhenNativeUnavailable(t *testing.T) {
	t.Parallel()

	c := newPlanPaletteCommands(t, false, []workspace.AgentCommand{dshPlanAgentCommand()})
	items := agentPaletteItems(t, c)
	require.Len(t, items, 1)
	require.Equal(t, "/plan", items[0].title)
	require.Nil(t, commandByID(c, "plan_mode"))
	rendered := dialogText(c)
	require.Contains(t, rendered, "/plan")
	require.NotContains(t, rendered, "Plan Mode")
}

func TestCommandsPaletteHidingUsesDescriptorIdentity(t *testing.T) {
	t.Parallel()

	// A command merely named "plan" from another source is not the DSH plan
	// capability and stays visible.
	c := newPlanPaletteCommands(t, true, []workspace.AgentCommand{
		{Name: "plan", Description: "Custom teammate plan", Source: "my-plugin"},
	})
	items := agentPaletteItems(t, c)
	require.Len(t, items, 1)
	require.Equal(t, "/plan", items[0].title)
	require.NotNil(t, commandByID(c, "plan_mode"))
}
