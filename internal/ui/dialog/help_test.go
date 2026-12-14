package dialog

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"
)

func helpTestGroups() []HelpGroup {
	return []HelpGroup{
		{
			Title: "Global",
			Entries: []HelpEntry{
				{Keys: "ctrl+g", Label: "Open help"},
				{Keys: "ctrl+c", Label: "Quit"},
			},
		},
		{
			Title: "Composer",
			Entries: []HelpEntry{
				{Keys: "enter", Label: "Send message"},
				{Keys: "!", Label: "Run local shell", Detail: "Shows an advisory risk warning"},
			},
		},
		{
			Title: "Empty",
		},
	}
}

func typeHelpQuery(d *Help, query string) {
	for _, r := range query {
		d.HandleMsg(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func TestHelpDialogGroupsEntries(t *testing.T) {
	t.Parallel()

	d := NewHelp(newHoverCommon(), helpTestGroups())
	require.Equal(t, []string{"Global", "Composer"}, helpGroupTitles(d.FilteredGroups()),
		"empty groups must be hidden")

	rendered := dialogText(d)
	global := strings.Index(rendered, "Global")
	composer := strings.Index(rendered, "Composer")
	require.GreaterOrEqual(t, global, 0, "Global group heading must render")
	require.GreaterOrEqual(t, composer, 0, "Composer group heading must render")
	require.Less(t, global, composer, "groups must render in source order")
	require.Contains(t, rendered, "ctrl+g")
	require.Contains(t, rendered, "Open help")
	require.Contains(t, rendered, "enter")
	require.Contains(t, rendered, "Send message")
	require.Contains(t, rendered, "Run local shell")
	require.Contains(t, rendered, "Shows an advisory risk warning")
	require.NotContains(t, rendered, "Empty")
}

func TestHelpDialogFiltersAsYouType(t *testing.T) {
	t.Parallel()

	d := NewHelp(newHoverCommon(), helpTestGroups())
	typeHelpQuery(d, "send")

	require.Equal(t, "send", d.InputValue())
	require.Equal(t, []string{"Composer"}, helpGroupTitles(d.FilteredGroups()),
		"only the group with a matching entry stays visible")
	require.Len(t, d.FilteredGroups()[0].Entries, 1)
	require.Equal(t, "Send message", d.FilteredGroups()[0].Entries[0].Label)

	rendered := dialogText(d)
	require.Contains(t, rendered, "Composer")
	require.Contains(t, rendered, "Send message")
	require.NotContains(t, rendered, "Global", "groups with no matches must not render")
	require.NotContains(t, rendered, "Open help")
	require.NotContains(t, rendered, "Run local shell")

	// Multi-token queries match across the row and its detail.
	d = NewHelp(newHoverCommon(), helpTestGroups())
	typeHelpQuery(d, "run risk")
	require.Equal(t, []string{"Composer"}, helpGroupTitles(d.FilteredGroups()))
	require.Len(t, d.FilteredGroups()[0].Entries, 1)
	require.Equal(t, "Run local shell", d.FilteredGroups()[0].Entries[0].Label)

	// The group title is searchable too, and shortcut text matches keys.
	d = NewHelp(newHoverCommon(), helpTestGroups())
	typeHelpQuery(d, "ctrl+c")
	require.Equal(t, []string{"Global"}, helpGroupTitles(d.FilteredGroups()))
	require.Len(t, d.FilteredGroups()[0].Entries, 1)
	require.Equal(t, "Quit", d.FilteredGroups()[0].Entries[0].Label)

	d = NewHelp(newHoverCommon(), helpTestGroups())
	typeHelpQuery(d, "composer")
	require.Equal(t, []string{"Composer"}, helpGroupTitles(d.FilteredGroups()))
	require.Len(t, d.FilteredGroups()[0].Entries, 2)
}

func TestHelpDialogEmptyState(t *testing.T) {
	t.Parallel()

	d := NewHelp(newHoverCommon(), helpTestGroups())
	typeHelpQuery(d, "zzzz")

	require.Empty(t, d.FilteredGroups(), "no groups match an unknown query")
	rendered := dialogText(d)
	require.Contains(t, rendered, helpEmptyState)
	require.NotContains(t, rendered, "Global")
	require.NotContains(t, rendered, "Composer")
	require.NotContains(t, rendered, "Send message")

	// Clearing the query brings the groups back.
	for range len("zzzz") {
		d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
	require.Empty(t, d.InputValue())
	require.Equal(t, []string{"Global", "Composer"}, helpGroupTitles(d.FilteredGroups()))
	require.NotContains(t, dialogText(d), helpEmptyState)
}

func TestHelpDialogCloseKeysAndTypingQ(t *testing.T) {
	t.Parallel()

	d := NewHelp(newHoverCommon(), helpTestGroups())
	// q is part of a query, not a close shortcut.
	action := d.HandleMsg(tea.KeyPressMsg{Code: 'q', Text: "q"})
	_, closes := action.(ActionClose)
	require.False(t, closes, "typing q must filter, not close the dialog")
	require.Equal(t, "q", d.InputValue())

	for _, msg := range []tea.KeyPressMsg{
		{Code: tea.KeyEscape},
		{Code: 'g', Mod: tea.ModCtrl},
		{Code: tea.KeyEnter},
	} {
		action := d.HandleMsg(msg)
		_, ok := action.(ActionClose)
		require.True(t, ok, "%q must close the help dialog, got %T", msg.String(), action)
	}
}

func TestHelpDialogOutsideClickCloses(t *testing.T) {
	t.Parallel()

	d := NewHelp(newHoverCommon(), helpTestGroups())
	drawHoverDialog(d)
	action := d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: 0, Y: 0, Button: tea.MouseLeft}))
	_, ok := action.(ActionClose)
	require.True(t, ok, "clicking the backdrop must close help, got %T", action)
}

func helpGroupTitles(groups []HelpGroup) []string {
	titles := make([]string, 0, len(groups))
	for _, group := range groups {
		titles = append(titles, group.Title)
	}
	return titles
}
