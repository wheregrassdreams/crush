package dialog

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
)

// nativizedPaletteWorkspace exposes every capability the palette merge layer
// reads, so one fixture can exercise available and fallback paths.
type nativizedPaletteWorkspace struct {
	agentPaletteWorkspace
	catalog         workspace.PermissionPresetCatalog
	planAvailable   bool
	goalsAvailable  bool
	compactStrategy workspace.Strategy
	compactErr      error
	sideband        []workspace.AgentCommand
}

func (w *nativizedPaletteWorkspace) PermissionPresetCatalog() workspace.PermissionPresetCatalog {
	return w.catalog
}

func (w *nativizedPaletteWorkspace) PermissionPresetState(string) (workspace.PermissionState, bool) {
	return workspace.PermissionState{}, false
}

func (w *nativizedPaletteWorkspace) SetPermissionPreset(context.Context, string, string) error {
	return nil
}

func (w *nativizedPaletteWorkspace) PlanModeAvailable() bool { return w.planAvailable }

func (w *nativizedPaletteWorkspace) PlanModeState(string) (workspace.PlanModeState, bool) {
	return workspace.PlanModeState{}, false
}

func (w *nativizedPaletteWorkspace) SetPlanMode(context.Context, string, bool) (workspace.PlanModeState, error) {
	return workspace.PlanModeState{}, nil
}

func (w *nativizedPaletteWorkspace) GoalsAvailable() bool { return w.goalsAvailable }

func (w *nativizedPaletteWorkspace) Goals(string) (workspace.Goal, bool) {
	return workspace.Goal{}, false
}

func (w *nativizedPaletteWorkspace) ControlGoal(context.Context, string, workspace.GoalAction, workspace.GoalControlParams) (workspace.Goal, error) {
	return workspace.Goal{}, nil
}

func (w *nativizedPaletteWorkspace) Resolve(action workspace.Action) (workspace.Strategy, error) {
	return w.ResolveForSession(action, "")
}

func (w *nativizedPaletteWorkspace) ResolveForSession(action workspace.Action, _ string) (workspace.Strategy, error) {
	if action != workspace.ActionCompact {
		return workspace.Strategy{}, errors.New("unsupported action")
	}
	if w.compactErr != nil {
		return workspace.Strategy{}, w.compactErr
	}
	return w.compactStrategy, nil
}

func (w *nativizedPaletteWorkspace) SidebandCommands(string) []workspace.AgentCommand {
	return w.sideband
}

func dshNativizedCommands() []workspace.AgentCommand {
	return []workspace.AgentCommand{
		{
			Name:         "compact",
			Description:  "Compact older conversation history",
			DefinitionID: "@deepseek-ai/dsh-command-compact",
			Source:       "@deepseek-ai/dsh-command-compact",
		},
		{
			Name:         "feedback",
			Description:  "Record feedback about this session",
			Hint:         "<text>",
			DefinitionID: "@deepseek-ai/dsh-command-feedback",
			Source:       "@deepseek-ai/dsh-command-feedback",
		},
		{
			Name:         "goal",
			Description:  "Set or view the goal for a long-running task",
			Hint:         "[<objective>|clear|edit <objective>|pause|resume]",
			DefinitionID: "@deepseek-ai/dsh-command-goal",
			Source:       "@deepseek-ai/dsh-command-goal",
		},
		{
			Name:         "permission",
			Description:  "Switch the permission preset (sandbox mode + approval policy)",
			Hint:         "<preset>",
			DefinitionID: "@deepseek-ai/dsh-permission-presets",
			Source:       "@deepseek-ai/dsh-permission-presets",
		},
		{
			Name:         "plan",
			Description:  "Enter or leave plan mode",
			Hint:         "[off|message]",
			DefinitionID: "@deepseek-ai/dsh-plan-mode",
			Source:       "@deepseek-ai/dsh-plan-mode",
		},
		{
			Name:         "skill:review",
			Description:  "Review the current diff",
			DefinitionID: "@deepseek-ai/dsh-skill-review",
		},
	}
}

func nativizedTestCatalog() workspace.PermissionPresetCatalog {
	return workspace.PermissionPresetCatalog{
		DefaultPreset: workspace.PermissionPresetWorkspaceWrite,
		Options: []workspace.PermissionPreset{
			{ID: workspace.PermissionPresetReadOnly, Name: "read-only", Label: "Read only", Available: true},
			{ID: workspace.PermissionPresetWorkspaceWrite, Name: "workspace-write", Label: "Workspace write", Available: true},
			{ID: workspace.PermissionPresetDangerFullAccess, Name: "danger-full-access", Label: "Full access", Available: true},
		},
	}
}

func newNativizedPalette(t *testing.T, ws *nativizedPaletteWorkspace) *Commands {
	t.Helper()
	sty := styles.CharmtonePantera()
	c, err := NewCommands(&common.Common{Workspace: ws, Styles: &sty}, "sess", true, false, false, false, nil)
	require.NoError(t, err)
	return c
}

func newAvailableNativizedWorkspace() *nativizedPaletteWorkspace {
	return &nativizedPaletteWorkspace{
		agentPaletteWorkspace: agentPaletteWorkspace{
			cfg:         &config.Config{},
			commands:    dshNativizedCommands(),
			skillPrefix: "skill:",
		},
		catalog:        nativizedTestCatalog(),
		planAvailable:  true,
		goalsAvailable: true,
		compactStrategy: workspace.Strategy{
			Kind:    workspace.StrategyCompactCommand,
			Command: "compact",
		},
	}
}

func TestCommandsPaletteMergesNativizedSlashCommands(t *testing.T) {
	t.Parallel()

	c := newNativizedPalette(t, newAvailableNativizedWorkspace())

	// Only the real external/special rows remain as Agent Commands slash rows.
	var remaining []string
	for _, item := range agentPaletteItems(t, c) {
		remaining = append(remaining, item.title)
	}
	require.ElementsMatch(t, []string{"/feedback", "/review"}, remaining,
		"nativized slash rows must be absorbed, while /feedback and skills stay")

	nativeChecks := []struct {
		id     string
		title  string
		action Action
		want   []string
	}{
		{
			id:     "compact_conversation",
			title:  "Compact Conversation",
			action: ActionCompactConversation{},
			want: []string{
				"compact", "/compact", "Compact older conversation history",
			},
		},
		{
			id:     "permission",
			title:  "Permission",
			action: ActionOpenDialog{DialogID: PermissionModeID},
			want: []string{
				"permission", "/permission", "permissions", "mode", "yolo",
				"Switch the permission preset (sandbox mode + approval policy)", "<preset>",
			},
		},
		{
			id:     "plan_mode",
			title:  "Plan Mode",
			action: ActionTogglePlanMode{},
			want: []string{
				"plan", "/plan", "planning", "Enter or leave plan mode", "[off|message]",
			},
		},
		{
			id:     "goal",
			title:  "Goal…",
			action: ActionOpenDialog{DialogID: GoalID},
			want: []string{
				"goal", "/goal", "goals", "objective",
				"Set or view the goal for a long-running task",
				"[<objective>|clear|edit <objective>|pause|resume]",
			},
		},
	}
	for _, check := range nativeChecks {
		item := commandByID(c, check.id)
		require.NotNilf(t, item, "native %s entry is missing", check.id)
		require.Equal(t, check.title, item.title)
		require.IsType(t, check.action, item.Action(), "%s must keep its native action", check.id)
		filter := strings.ToLower(item.Filter())
		for _, want := range check.want {
			require.Containsf(t, filter, strings.ToLower(want),
				"%s metadata %q must be merged into the native entry", check.id, want)
		}
		seen := make(map[string]bool, len(item.aliases))
		for _, alias := range item.aliases {
			key := strings.ToLower(strings.TrimSpace(alias))
			require.Falsef(t, seen[key], "%s has duplicate alias %q: %v", check.id, alias, item.aliases)
			seen[key] = true
		}
	}
	// Sysadmin is merged into the sideband Full access preset, not exposed as
	// a separate alias or palette action while presets are active.
	require.Nil(t, commandByID(c, "toggle_sysadmin"))
	require.NotContains(t, strings.ToLower(commandByID(c, "permission").Filter()), "sysadmin")

	// The remaining slash rows keep their sections; the Skills subgroup still
	// renders correctly alongside native entries.
	rendered := dialogText(c)
	require.Equal(t, 1, strings.Count(rendered, "Agent Commands"))
	require.Contains(t, rendered, "Skills")
	require.Contains(t, rendered, "/feedback")
	require.Contains(t, rendered, "/review")
	for _, hidden := range []string{"/compact", "/permission", "/plan", "/goal"} {
		// Slash aliases are searchable metadata, not rendered slash rows.
		require.NotContains(t, rendered, " "+hidden+" ")
	}
}

func TestCommandsPaletteNativizedEntriesAreSearchableAndRunNatively(t *testing.T) {
	t.Parallel()

	cases := []struct {
		query  string
		id     string
		action Action
	}{
		{"compact", "compact_conversation", ActionCompactConversation{}},
		{"/compact", "compact_conversation", ActionCompactConversation{}},
		{"permission", "permission", ActionOpenDialog{DialogID: PermissionModeID}},
		{"/permission", "permission", ActionOpenDialog{DialogID: PermissionModeID}},
		{"plan", "plan_mode", ActionTogglePlanMode{}},
		{"/plan", "plan_mode", ActionTogglePlanMode{}},
		{"goal", "goal", ActionOpenDialog{DialogID: GoalID}},
		{"/goal", "goal", ActionOpenDialog{DialogID: GoalID}},
	}
	for _, tc := range cases {
		t.Run(tc.query, func(t *testing.T) {
			t.Parallel()
			c := newNativizedPalette(t, newAvailableNativizedWorkspace())
			// Wide palettes also show Compact Layout; the exact native alias
			// must still select Compact Conversation for "compact".
			c.windowWidth = 120
			c.setCommandItems(SystemCommands)
			for _, r := range tc.query {
				c.HandleMsg(tea.KeyPressMsg{Code: r, Text: string(r)})
			}
			selected, ok := c.list.SelectedItem().(*CommandItem)
			require.True(t, ok, "the filtered selection must be an actionable command")
			require.Equal(t, tc.id, selected.ID(),
				"typing %q must select the native %s entry", tc.query, tc.id)
			action := c.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
			require.IsType(t, tc.action, action,
				"Enter on the merged native entry must dispatch its native action")
		})
	}
}

func TestCommandsPaletteKeepsSlashRowsWhenNativeCapabilitiesUnavailable(t *testing.T) {
	t.Parallel()

	ws := &nativizedPaletteWorkspace{
		agentPaletteWorkspace: agentPaletteWorkspace{
			cfg:         &config.Config{},
			commands:    dshNativizedCommands(),
			skillPrefix: "skill:",
		},
		catalog:    workspace.PermissionPresetCatalog{},
		compactErr: errors.New("no compaction command"),
	}
	// Keep only the four nativized descriptors plus feedback.
	ws.commands = ws.commands[:5]
	c := newNativizedPalette(t, ws)

	var remaining []string
	for _, item := range agentPaletteItems(t, c) {
		remaining = append(remaining, item.title)
	}
	require.ElementsMatch(t, []string{"/compact", "/permission", "/plan", "/goal", "/feedback"}, remaining,
		"every nativized slash row must stay visible when its native capability is unavailable")
	require.Nil(t, commandByID(c, "plan_mode"))
	require.Nil(t, commandByID(c, "goal"))
	require.NotNil(t, commandByID(c, "compact_conversation"))
	require.NotNil(t, commandByID(c, "permission"))
	require.NotContains(t, strings.ToLower(commandByID(c, "permission").Filter()), "/permission",
		"an unavailable native picker must not claim the slash alias")
}
