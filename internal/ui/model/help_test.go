package model

import (
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func TestHelpKeyOpensSearchableDialogAndKeepsShortHelp(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.width, u.height = 160, 45
	u.focus = uiFocusEditor
	u.updateLayoutAndSize()
	u.View()

	shortHelp := u.ShortHelp()
	require.NotEmpty(t, shortHelp)
	require.False(t, u.status.ShowingAll())
	require.False(t, u.dialog.ContainsDialog(dialog.HelpID))

	u.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	require.True(t, u.dialog.ContainsDialog(dialog.HelpID), "ctrl+g must open the help dialog")
	require.False(t, u.status.ShowingAll(), "the status bar must keep showing the short help")
	require.Equal(t, shortHelp, u.ShortHelp())

	rendered := ansi.Strip(u.View().Content)
	require.Contains(t, rendered, "Help")
	require.Contains(t, rendered, "Global")
	require.Contains(t, rendered, "Composer")
	require.Contains(t, rendered, "Open searchable help")

	helpDialog, ok := u.dialog.Dialog(dialog.HelpID).(*dialog.Help)
	require.True(t, ok)
	require.Equal(t, []string{"Global", "Composer", "Chat", "Commands"}, helpGroupTitles(helpDialog.FilteredGroups()))

	// Typing filters the grouped entries live.
	for _, r := range "shell" {
		u.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	rendered = ansi.Strip(u.View().Content)
	require.Contains(t, rendered, "Run a local shell command")
	require.NotContains(t, rendered, "Global")
	require.NotContains(t, rendered, "Insert newline")
	require.False(t, u.status.ShowingAll())

	u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, u.dialog.ContainsDialog(dialog.HelpID), "escape must close the help dialog")
	require.False(t, u.status.ShowingAll())
}

func TestHelpPaletteShortcutOpensDialog(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.focus = uiFocusEditor
	u.updateLayoutAndSize()
	_ = u.openCommandsDialog()
	require.True(t, u.dialog.ContainsDialog(dialog.CommandsID))

	// The palette's shortcut handling matches the help row's ctrl+g and
	// routes through the same action as the global key.
	u.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	require.True(t, u.dialog.ContainsDialog(dialog.HelpID))
	require.False(t, u.dialog.ContainsDialog(dialog.CommandsID))
	require.False(t, u.status.ShowingAll())
}

func TestHelpGroupsCoverShortcutsAndCommands(t *testing.T) {
	t.Parallel()

	u := newPrismTestUI()
	groups := u.helpGroups()
	byTitle := make(map[string]dialog.HelpGroup, len(groups))
	for _, group := range groups {
		byTitle[group.Title] = group
		require.NotEmpty(t, group.Entries, "group %q must not be empty", group.Title)
	}
	for _, title := range []string{"Global", "Composer", "Chat", "Commands"} {
		require.Contains(t, byTitle, title)
	}

	entries := byTitle["Commands"].Entries
	var keys []string
	for _, entry := range entries {
		keys = append(keys, entry.Keys)
	}
	require.Contains(t, keys, "!")
	require.Contains(t, keys, "/")
	require.Contains(t, keys, "@")
	require.Contains(t, byTitle["Global"].Entries, dialog.HelpEntry{Keys: "ctrl+g", Label: "Open searchable help"})
}

type helpCommandWorkspace struct {
	*prismWorkspace
	commands []workspace.AgentCommand
}

func (w *helpCommandWorkspace) Commands(string) []workspace.AgentCommand {
	return w.commands
}

func TestHelpGroupsIncludeAgentCommands(t *testing.T) {
	t.Parallel()

	u := newPrismTestUI()
	u.session = &session.Session{ID: "s1"}
	u.com.Workspace = &helpCommandWorkspace{
		prismWorkspace: &prismWorkspace{},
		commands: []workspace.AgentCommand{
			{Name: "review", Description: "Review the current diff", Hint: "paths or refs"},
			{Name: "skill:test", Description: "Run tests"},
		},
	}

	groups := u.helpGroups()
	var agent dialog.HelpGroup
	for _, group := range groups {
		if group.Title == "Agent Commands" {
			agent = group
			break
		}
	}
	require.Len(t, agent.Entries, 2)
	require.Equal(t, "/review", agent.Entries[0].Keys)
	require.Equal(t, "Review the current diff", agent.Entries[0].Label)
	require.Contains(t, agent.Entries[0].Detail, "paths or refs")
	require.Equal(t, "/skill:test", agent.Entries[1].Keys)

	// The agent commands appear in the dialog and are searchable.
	d := dialog.NewHelp(u.com, groups)
	for _, r := range "review" {
		d.HandleMsg(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	filtered := d.FilteredGroups()
	require.Len(t, filtered, 1)
	require.Equal(t, "Agent Commands", filtered[0].Title)
	require.Equal(t, "/review", filtered[0].Entries[0].Keys)
	scr := uv.NewScreenBuffer(120, 40)
	d.Draw(scr, image.Rect(0, 0, 120, 40))
	rendered := ansi.Strip(scr.Render())
	require.Contains(t, rendered, "Agent Commands")
	require.Contains(t, rendered, "/review")
	require.Contains(t, rendered, "Review the current diff")
	require.NotContains(t, rendered, "Global")
}

func helpGroupTitles(groups []dialog.HelpGroup) []string {
	titles := make([]string, 0, len(groups))
	for _, group := range groups {
		titles = append(titles, group.Title)
	}
	return titles
}
