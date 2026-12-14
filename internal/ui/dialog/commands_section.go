package dialog

import (
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/sahilm/fuzzy"
)

// CommandSectionItem is a non-actionable row that groups commands in the
// palette. Enter on it does nothing (the palette skips section rows when
// moving the selection), and it never runs an action on a click.
type CommandSectionItem struct {
	*list.Versioned
	id    string
	title string
	t     *styles.Styles
}

var _ ListItem = (*CommandSectionItem)(nil)

// NewCommandSectionItem creates a section header row.
func NewCommandSectionItem(t *styles.Styles, id, title string) *CommandSectionItem {
	return &CommandSectionItem{
		Versioned: list.NewVersioned(),
		id:        id,
		title:     title,
		t:         t,
	}
}

// Filter implements [list.FilterableItem]. The heading is searchable so
// typing "agent" keeps the group visible.
func (c *CommandSectionItem) Filter() string { return c.title }

// ID implements ListItem.
func (c *CommandSectionItem) ID() string { return c.id }

// SetFocused implements ListItem. A heading never takes the focused style.
func (c *CommandSectionItem) SetFocused(bool) {}

// SetMatch implements ListItem. A heading does not highlight matches.
func (c *CommandSectionItem) SetMatch(fuzzy.Match) {}

// Render implements [list.Item].
func (c *CommandSectionItem) Render(width int) string {
	return c.t.Dialog.SecondaryText.Width(width).Render(c.title)
}
