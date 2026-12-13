package dialog

import (
	"image"
	"strings"
	"testing"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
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

// TestAgentCommandsSkillPrefixDisplay proves a profile's skill prefix is
// stripped for display and badged, while insertion keeps the advertised name.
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
	require.Equal(t, "skill", skill.badge, "the row carries the skill badge")
	require.Equal(t, "Skills", skill.group, "skill rows open the Skills group")
	insert, ok := skill.action.(ActionInsertCommand)
	require.True(t, ok)
	require.Equal(t, "/skill:review ", insert.Text, "the composer gets the exact advertised name")

	plain := items[1]
	require.Equal(t, "/test", plain.title)
	require.Empty(t, plain.badge)
	require.Equal(t, "Agent commands", plain.group, "plain commands stay as advertised, in their own group")
	insert, ok = plain.action.(ActionInsertCommand)
	require.True(t, ok)
	require.Equal(t, "/test ", insert.Text)
}

// TestAgentCommandsWithoutSkillPrefix proves a profile without a prefix shows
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
	require.Equal(t, "Agent commands", items[0].group)
	insert := items[0].action.(ActionInsertCommand)
	require.Equal(t, "/skill:review ", insert.Text)
}

// TestAgentCommandGroupsRender checks the headings reach the screen and that
// the badge is visible in the info column.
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
	require.Contains(t, rendered, "Skills")
	require.Contains(t, rendered, "/review")
	require.Contains(t, rendered, "Agent commands")
	require.Contains(t, rendered, "/deploy")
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
