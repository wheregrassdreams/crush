package dialog

import (
	"image"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// groupedCommandWorkspace adds an agent-advertised command list to the
// minimal dialog workspace.
type groupedCommandWorkspace struct {
	hoverTestWorkspace
	commands []workspace.AgentCommand
}

func (w *groupedCommandWorkspace) Commands(string) []workspace.AgentCommand {
	return w.commands
}

func dialogText(d Dialog) string {
	scr := uv.NewScreenBuffer(120, 40)
	d.Draw(scr, image.Rect(0, 0, 120, 40))
	bounds := scr.Bounds()
	rows := make([]string, bounds.Dy())
	for y := range bounds.Dy() {
		var b strings.Builder
		for x := range bounds.Dx() {
			if cell := scr.CellAt(x, y); cell != nil {
				b.WriteString(cell.Content)
			}
		}
		rows[y] = b.String()
	}
	return strings.Join(rows, "\n")
}

// commandTitles returns every command label in the palette, including rows
// the dialog viewport does not show.
func commandTitles(d *Commands) []string {
	var titles []string
	for _, item := range d.list.Items() {
		if cmd, ok := item.(*CommandItem); ok {
			titles = append(titles, cmd.title)
		}
	}
	return titles
}

func newGroupedCommands(t *testing.T, cmds []workspace.AgentCommand, hasSession, hasTodos bool) *Commands {
	t.Helper()
	com := newHoverCommon()
	com.Workspace = &groupedCommandWorkspace{
		hoverTestWorkspace: hoverTestWorkspace{cfg: com.Workspace.Config()},
		commands:           cmds,
	}
	d, err := NewCommands(com, "sess", hasSession, hasTodos, false, false, nil)
	require.NoError(t, err)
	return d
}

// TestCommandsPaletteGroupsAgentCommands proves the agent's slash commands
// get their own headed section, above the client commands, and that the
// client section still carries the To-Dos toggle while the dead project
// initializer is gone.
func TestCommandsPaletteGroupsAgentCommands(t *testing.T) {
	t.Parallel()

	d := newGroupedCommands(t, []workspace.AgentCommand{
		{Name: "review", Description: "Review the current diff", Hint: "paths or refs"},
		{Name: "test", Description: "Run the test suite"},
	}, true, true)

	rendered := dialogText(d)
	require.Contains(t, rendered, "Agent Commands")
	require.Contains(t, rendered, "Client Commands")
	require.NotContains(t, rendered, "Agent commands",
		"plain agent rows must not repeat the section as an inner heading")
	require.Equal(t, 1, strings.Count(rendered, "Agent Commands"),
		"the Agent Commands eyebrow renders once")
	require.Contains(t, rendered, "/review")
	require.Contains(t, rendered, "Review the current diff · paths or refs")
	require.Contains(t, rendered, "/test")

	// The long client list runs past the dialog viewport, so assert the
	// To-Dos toggle and the removed initializer on the item set itself.
	titles := commandTitles(d)
	require.Contains(t, titles, "Toggle To-Dos")
	require.NotContains(t, titles, "Initialize Project")

	// The first actionable row is the first agent command, not the heading.
	selected, ok := d.list.SelectedItem().(*CommandItem)
	require.True(t, ok, "opening the palette must select a command, not a heading")
	require.Equal(t, "agent_review", selected.ID())

	// Every stop of a full keyboard cycle lands on a command; headings and
	// hints are skipped.
	for range d.list.Len() {
		d.moveSelection(1)
		_, ok := d.list.SelectedItem().(*CommandItem)
		require.True(t, ok, "arrow keys must skip non-actionable rows")
	}
	d.moveSelection(-1)
	_, ok = d.list.SelectedItem().(*CommandItem)
	require.True(t, ok, "reverse navigation must skip non-actionable rows too")
}

// TestCommandsPaletteEyebrowHeadings proves both palette heading kinds render
// with the same eyebrow section style as the Models dialog groups.
func TestCommandsPaletteEyebrowHeadings(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	width := 48

	section := NewCommandSectionItem(&sty, "section_agent", "Agent Commands")
	group := NewModelGroup(&sty, "Agent Commands")
	require.Equal(t, group.Render(width), section.Render(width),
		"command section must match the Models group eyebrow")
	require.Equal(t, common.Section(&sty, " Agent Commands ", width, ""), section.Render(width))

	visible := ansi.Strip(section.Render(width))
	require.Contains(t, visible, " Agent Commands ")
	require.Contains(t, visible, strings.Repeat(styles.SectionSeparator, 10))
	require.Equal(t, width, ansi.StringWidth(visible))
	require.NotEqual(t, sty.Dialog.SecondaryText.Width(width).Render("Agent Commands"), section.Render(width),
		"the heading must not fall back to plain secondary text")

	item := NewCommandItem(&sty, "agent_review", "/review", "", ActionInsertCommand{Text: "/review "}).
		WithGroup("Skills")
	rendered := item.Render(width)
	heading, _, _ := strings.Cut(rendered, "\n")
	skillsGroup := NewModelGroup(&sty, "Skills")
	require.Equal(t, skillsGroup.Render(width), heading,
		"the item group heading must match the Models group eyebrow")
	require.Equal(t, width, ansi.StringWidth(ansi.Strip(heading)))
	require.Equal(t, 2, strings.Count(rendered, "\n")+1,
		"a group heading must not add wrapped lines")
}

// TestCommandsPaletteHeadingsStayBounded proves headings never wrap or exceed
// the row width, including when the title must truncate.
func TestCommandsPaletteHeadingsStayBounded(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	for width := 1; width <= 80; width++ {
		section := NewCommandSectionItem(&sty, "section_agent", "Agent Commands")
		rendered := section.Render(width)
		require.NotContains(t, rendered, "\n", "heading wrapped at width %d", width)
		for _, line := range strings.Split(rendered, "\n") {
			require.LessOrEqual(t, ansi.StringWidth(ansi.Strip(line)), width,
				"heading overflowed width %d", width)
		}

		// The item row has a two-column minimum (its style's padding), so
		// widths below that are not meaningful for the combined row.
		item := NewCommandItem(&sty, "agent_review", "/review", "", ActionInsertCommand{Text: "/review "}).
			WithGroup("Skills")
		if width < 2 {
			continue
		}
		itemRendered := item.Render(width)
		for _, line := range strings.Split(itemRendered, "\n") {
			require.LessOrEqual(t, ansi.StringWidth(ansi.Strip(line)), width,
				"grouped row overflowed width %d", width)
		}
	}
}

// TestCommandsPaletteSlashSurfacesAgentCommands proves pressing "/" in the
// composer (which opens this palette) filters straight to the agent's
// commands, because only their "/name" titles match the query.
func TestCommandsPaletteSlashSurfacesAgentCommands(t *testing.T) {
	t.Parallel()

	d := newGroupedCommands(t, []workspace.AgentCommand{
		{Name: "review", Description: "Review the current diff"},
		{Name: "test", Description: "Run the test suite"},
	}, true, false)

	d.HandleMsg(tea.KeyPressMsg{Code: '/', Text: "/"})
	require.Equal(t, "/", d.input.Value())

	items := d.list.FilteredItems()
	require.Len(t, items, 2)
	names := make([]string, 0, len(items))
	for _, item := range items {
		cmd, ok := item.(*CommandItem)
		require.True(t, ok, "only agent commands may match a slash query")
		require.True(t, strings.HasPrefix(cmd.title, "/"))
		names = append(names, cmd.ID())
	}
	require.ElementsMatch(t, []string{"agent_review", "agent_test"}, names)
}

// TestCommandsPaletteEmptyAgentSectionHidden proves an agent that advertises
// no commands does not leave an empty section heading and an explanatory hint
// at the top of the palette.
func TestCommandsPaletteEmptyAgentSectionHidden(t *testing.T) {
	t.Parallel()

	d := newGroupedCommands(t, nil, false, false)
	rendered := dialogText(d)
	require.NotContains(t, rendered, "Agent Commands")
	require.NotContains(t, rendered, "Agent commands")
	require.NotContains(t, rendered, "Agent commands appear after the first message.")
	require.NotContains(t, rendered, "Client Commands")
	require.Contains(t, rendered, "New Session")

	// The first actionable row is still the first real command.
	selected, ok := d.list.SelectedItem().(*CommandItem)
	require.True(t, ok, "the palette must select a command, not a heading")
	require.Equal(t, "new_session", selected.ID())
}

// TestCommandsPaletteClearAlias proves "/clear" resolves to New Session.
func TestCommandsPaletteClearAlias(t *testing.T) {
	t.Parallel()

	d := newGroupedCommands(t, nil, true, false)
	for _, r := range "clear" {
		d.HandleMsg(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	action := d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	_, ok := action.(ActionNewSession)
	require.True(t, ok, "typing clear and pressing enter must start a new session, got %T", action)
}

// TestCommandsPaletteNoToggleQueue proves the queue toggle is not offered
// before any prompt is queued.
func TestCommandsPaletteNoToggleQueue(t *testing.T) {
	t.Parallel()

	d := newGroupedCommands(t, nil, true, true)
	require.NotContains(t, commandTitles(d), "Toggle Queue")
}

// TestCommandsPaletteListsPermissionAndEffort proves the common controls are
// reachable by name from the palette, not only through their key bindings.
// Permission is one first-level entry that opens a picker; it must not be
// flattened into one sibling per mode.
func TestCommandsPaletteListsPermissionAndEffort(t *testing.T) {
	t.Parallel()

	d := newGroupedCommands(t, nil, true, false)
	titles := commandTitles(d)

	permissionCount := 0
	var permission *CommandItem
	for _, item := range d.list.Items() {
		cmd, ok := item.(*CommandItem)
		if !ok {
			continue
		}
		if cmd.title == "Permission" {
			permissionCount++
			permission = cmd
		}
	}
	require.Equal(t, 1, permissionCount, "Permission must be exactly one first-level item")
	require.NotNil(t, permission)
	for _, old := range []string{
		"Permission: Normal",
		"Permission: YOLO",
		"Permission: Sysadmin",
	} {
		require.NotContains(t, titles, old, "the mode siblings must not remain in the palette")
	}
	require.Contains(t, titles, "Reasoning Effort")

	open, ok := permission.Action().(ActionOpenDialog)
	require.True(t, ok, "Permission must open the picker, got %T", permission.Action())
	require.Equal(t, PermissionModeID, open.DialogID)
	for _, alias := range []string{"permission", "permissions", "mode", "yolo", "sysadmin"} {
		require.Contains(t, permission.Filter(), alias, "Permission must remain searchable as %q", alias)
	}
}
