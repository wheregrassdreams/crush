package dialog

import (
	"image"
	"strings"
	"testing"

	"github.com/charmbracelet/crush/internal/commands"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// agentPaletteWorkspace provides the agent capabilities the palette reads.
type agentPaletteWorkspace struct {
	workspace.Workspace
	cfg         *config.Config
	commands    []workspace.AgentCommand
	skillPrefix string
}

func (w *agentPaletteWorkspace) Config() *config.Config { return w.cfg }

func (w *agentPaletteWorkspace) Commands(string) []workspace.AgentCommand { return w.commands }

func (w *agentPaletteWorkspace) AgentIdentity() (string, string, string, string, bool) {
	return "dsh", "DeepSeek Harness", "1.0.0", "dsh", false
}

func (w *agentPaletteWorkspace) AgentExtensions() []string { return nil }

func (w *agentPaletteWorkspace) AgentSkillPrefix() string { return w.skillPrefix }

// agentPaletteItems returns the palette's agent rows in display order.
func agentPaletteItems(t *testing.T, c *Commands) []*CommandItem {
	t.Helper()
	var items []*CommandItem
	for _, raw := range c.list.Items() {
		if item, ok := raw.(*CommandItem); ok && strings.HasPrefix(item.id, "agent_") {
			items = append(items, item)
		}
	}
	return items
}

// TestAgentCommandsSkillPrefixDisplay proves a flavor's skill prefix is
// stripped for display and marked by the Skills eyebrow while insertion keeps
// the advertised name.
func TestAgentCommandsSkillPrefixDisplay(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	ws := &agentPaletteWorkspace{
		cfg: &config.Config{},
		commands: []workspace.AgentCommand{
			{Name: "skill:review", Description: "Review the current diff"},
			{Name: "test", Description: "Run the test suite"},
		},
		skillPrefix: "skill:",
	}
	c, err := NewCommands(&common.Common{Workspace: ws, Styles: &sty}, "", false, false, false, false, nil)
	require.NoError(t, err)

	items := agentPaletteItems(t, c)
	require.Len(t, items, 2)

	skill := items[0]
	require.Equal(t, "/review", skill.title, "the prefix is hidden for display")
	require.Equal(t, "skill", skill.badge, "the badge remains search-only metadata")
	require.Empty(t, skill.InfoText(), "the badge must not render in the info column")
	require.Equal(t, "Skills", skill.group, "skill rows open the Skills group")
	insert, ok := skill.action.(ActionInsertCommand)
	require.True(t, ok)
	require.Equal(t, "/skill:review ", insert.Text, "the composer gets the exact advertised name")

	plain := items[1]
	require.Equal(t, "/test", plain.title)
	require.Empty(t, plain.badge)
	require.Empty(t, plain.group, "plain agent commands get no inner heading")
	insert, ok = plain.action.(ActionInsertCommand)
	require.True(t, ok)
	require.Equal(t, "/test ", insert.Text)
}

// TestAgentCommandsWithoutSkillPrefix proves a flavor without a prefix shows
// the advertised names unchanged.
func TestAgentCommandsWithoutSkillPrefix(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	ws := &agentPaletteWorkspace{
		cfg:         &config.Config{},
		commands:    []workspace.AgentCommand{{Name: "skill:review"}},
		skillPrefix: "",
	}
	c, err := NewCommands(&common.Common{Workspace: ws, Styles: &sty}, "", false, false, false, false, nil)
	require.NoError(t, err)

	items := agentPaletteItems(t, c)
	require.Len(t, items, 1)
	require.Equal(t, "/skill:review", items[0].title)
	require.Empty(t, items[0].badge)
	require.Empty(t, items[0].group)
	insert := items[0].action.(ActionInsertCommand)
	require.Equal(t, "/skill:review ", insert.Text)
}

// TestAgentCommandGroupsRender checks the headings reach the screen without a
// duplicate Agent commands heading and without any skill badge text.
func TestAgentCommandGroupsRender(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	ws := &agentPaletteWorkspace{
		cfg: &config.Config{},
		commands: []workspace.AgentCommand{
			{Name: "skill:review"},
			{Name: "deploy"},
		},
		skillPrefix: "skill:",
	}
	c, err := NewCommands(&common.Common{Workspace: ws, Styles: &sty}, "", false, false, false, false, nil)
	require.NoError(t, err)

	scr := uv.NewScreenBuffer(120, 40)
	c.Draw(scr, image.Rect(0, 0, 120, 40))
	rendered := commandsScreenText(scr)
	require.Equal(t, 1, strings.Count(rendered, "Agent Commands"),
		"the top-level section eyebrow renders once")
	require.NotContains(t, rendered, "Agent commands",
		"plain agent rows must not add a duplicate inner heading")
	require.Equal(t, 1, strings.Count(rendered, "Skills"),
		"the Skills eyebrow marks the skill subgroup")
	require.Contains(t, rendered, "/review")
	require.Contains(t, rendered, "deploy")
	require.NotContains(t, rendered, " skill ",
		"skills are marked by the Skills eyebrow, not a badge")
}

// TestCommandRowsShareChrome proves agent slash rows and client rows render
// their title and description with identical row chrome and states, while
// client shortcuts stay in the info column and agent rows stay badge-free.
func TestCommandRowsShareChrome(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	ws := &agentPaletteWorkspace{
		cfg: &config.Config{},
		commands: []workspace.AgentCommand{
			{Name: "review", Description: "Review the current diff"},
			{Name: "skill:lint", Description: "Lint the workspace"},
		},
		skillPrefix: "skill:",
	}
	c, err := NewCommands(&common.Common{Workspace: ws, Styles: &sty}, "", false, false, false, false, nil)
	require.NoError(t, err)

	agent := commandByID(c, "agent_review")
	require.NotNil(t, agent)
	client := commandByID(c, "help")
	require.NotNil(t, client)
	require.NotEmpty(t, client.Shortcut(), "client shortcuts must still render")
	require.Empty(t, agent.InfoText(), "agent rows have no badge or shortcut info")
	skill := commandByID(c, "agent_skill:lint")
	require.NotNil(t, skill)
	require.Empty(t, skill.InfoText(), "skill rows have no badge info")

	width := 60
	prefixBefore := func(t *testing.T, line, text string) string {
		t.Helper()
		prefix, _, ok := strings.Cut(line, text)
		require.True(t, ok, "missing %q in %q", text, line)
		return prefix
	}

	states := []struct {
		name string
		set  func(*CommandItem)
	}{
		{"blurred", func(i *CommandItem) { i.SetFocused(false); i.SetHovered(false) }},
		{"focused", func(i *CommandItem) { i.SetFocused(true); i.SetHovered(false) }},
		{"hovered", func(i *CommandItem) { i.SetFocused(false); i.SetHovered(true) }},
	}
	for _, state := range states {
		state.set(agent)
		state.set(client)
		agentLines := strings.Split(agent.Render(width), "\n")
		clientLines := strings.Split(client.Render(width), "\n")
		require.Len(t, agentLines, 2, "%s: agent row keeps title and description lines", state.name)
		require.Len(t, clientLines, 2, "%s: client row keeps title and description lines", state.name)
		require.Equal(t,
			prefixBefore(t, agentLines[0], "/review"),
			prefixBefore(t, clientLines[0], "Help"),
			"%s: title chrome must match", state.name)
		require.Equal(t,
			prefixBefore(t, agentLines[1], "Review the current diff"),
			prefixBefore(t, clientLines[1], "Open searchable shortcuts and commands"),
			"%s: description chrome must match", state.name)
	}

	// Client shortcuts live in the info column; skills never render a badge.
	agent.SetFocused(false)
	agent.SetHovered(false)
	client.SetFocused(false)
	client.SetHovered(false)
	require.Contains(t, client.Render(width), "ctrl+g")
	require.NotContains(t, ansi.Strip(skill.Render(width)), "skill")
	require.Contains(t, ansi.Strip(skill.Render(width)), "Skills")
	require.Contains(t, ansi.Strip(agent.Render(width)), "Review the current diff")

	// Compact widths hide the info column uniformly, with no badge fallback.
	applyInfoColumnVisibility([]list.Item{agent, client, skill}, 20, commandInfoMaxPercent)
	require.NotContains(t, ansi.Strip(client.Render(width)), "ctrl+g",
		"the shortcut hides when the info column is too narrow")
	require.NotContains(t, ansi.Strip(skill.Render(width)), "skill",
		"hiding the info column must not reveal a skill badge")
}

func commandsScreenText(scr uv.ScreenBuffer) string {
	var out []byte
	bounds := scr.Bounds()
	for y := range bounds.Dy() {
		for x := range bounds.Dx() {
			if cell := scr.CellAt(x, y); cell != nil {
				out = append(out, cell.Content...)
			}
		}
		out = append(out, '\n')
	}
	return string(out)
}

// TestCustomCommandsUseUnifiedRowStyle proves the User commands tab renders
// its rows with the same chrome as client command rows.
func TestCustomCommandsUseUnifiedRowStyle(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	ws := &agentPaletteWorkspace{cfg: &config.Config{}}
	c, err := NewCommands(&common.Common{Workspace: ws, Styles: &sty}, "", false, false, false, false, []commands.CustomCommand{
		{ID: "1", Name: "deploy", Content: "Deploy the app"},
	})
	require.NoError(t, err)
	c.setCommandItems(UserCommands)

	custom := commandByID(c, "custom_1")
	require.NotNil(t, custom)
	require.Equal(t, "deploy", custom.title)
	for _, item := range c.list.Items() {
		_, ok := item.(*CommandItem)
		require.True(t, ok, "custom rows use the unified command item")
	}

	c.setCommandItems(SystemCommands)
	client := commandByID(c, "reasoning_effort")
	require.NotNil(t, client)

	prefixBefore := func(line, text string) string {
		prefix, _, ok := strings.Cut(line, text)
		require.True(t, ok, "missing %q in %q", text, line)
		return prefix
	}
	states := []struct {
		name string
		set  func(*CommandItem)
	}{
		{"blurred", func(i *CommandItem) { i.SetFocused(false); i.SetHovered(false) }},
		{"focused", func(i *CommandItem) { i.SetFocused(true); i.SetHovered(false) }},
		{"hovered", func(i *CommandItem) { i.SetFocused(false); i.SetHovered(true) }},
	}
	for _, state := range states {
		state.set(custom)
		state.set(client)
		require.Equal(t,
			prefixBefore(custom.Render(48), "deploy"),
			prefixBefore(client.Render(48), "Reasoning Effort"),
			"%s: custom and client row chrome must match", state.name)
	}
}
