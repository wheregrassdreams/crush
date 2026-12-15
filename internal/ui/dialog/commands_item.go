package dialog

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/sahilm/fuzzy"
)

// CommandItem wraps a uicmd.Command to implement the ListItem interface.
type CommandItem struct {
	*list.Versioned
	id          string
	title       string
	shortcut    string
	description string
	// badge is search-only metadata for the item's group, e.g. "skill".
	// It is never rendered in the info column so rows share one visual style.
	badge string
	// group is an optional heading rendered above this item. It is set on
	// the first item of each agent-command group only.
	group    string
	action   Action
	aliases  []string
	t        *styles.Styles
	m        fuzzy.Match
	cache    map[int]string
	focused  bool
	hovered  bool
	hideInfo bool
}

var _ ListItem = &CommandItem{Versioned: list.NewVersioned()}

// NewCommandItem creates a new CommandItem.
func NewCommandItem(t *styles.Styles, id, title, shortcut string, action Action) *CommandItem {
	return &CommandItem{
		Versioned: list.NewVersioned(),
		id:        id,
		t:         t,
		title:     title,
		shortcut:  shortcut,
		action:    action,
	}
}

// WithAliases returns the CommandItem with the given aliases for filtering.
func (c *CommandItem) WithAliases(aliases ...string) *CommandItem {
	c.aliases = aliases
	return c
}

// WithDescription returns the CommandItem with a description displayed below
// the title.
func (c *CommandItem) WithDescription(desc string) *CommandItem {
	c.description = desc
	return c
}

// WithBadge sets search-only metadata for the item's group, such as "skill".
// The badge participates in filtering but is never rendered in the row.
func (c *CommandItem) WithBadge(badge string) *CommandItem {
	c.badge = badge
	return c
}

// WithGroup sets a heading rendered above this item, grouping it with the
// rows that follow under the same label.
func (c *CommandItem) WithGroup(label string) *CommandItem {
	c.group = label
	return c
}

// Filter implements ListItem.
func (c *CommandItem) Filter() string {
	base := c.title
	if len(c.aliases) > 0 {
		base = c.title + " " + strings.Join(c.aliases, " ")
	}
	if c.badge != "" {
		base += " " + c.badge
	}
	if c.group != "" {
		base += " " + c.group
	}
	if c.description != "" {
		base = base + " " + c.description
	}
	return base
}

// ID implements ListItem.
func (c *CommandItem) ID() string {
	return c.id
}

// SetFocused implements ListItem.
func (c *CommandItem) SetFocused(focused bool) {
	if c.focused == focused {
		return
	}
	c.cache = nil
	c.focused = focused
	if c.Versioned != nil {
		c.Bump()
	}
}

// SetHovered implements [list.Hoverable].
func (c *CommandItem) SetHovered(hovered bool) {
	if c.hovered == hovered {
		return
	}
	c.cache = nil
	c.hovered = hovered
	if c.Versioned != nil {
		c.Bump()
	}
}

// SetMatch implements ListItem.
func (c *CommandItem) SetMatch(m fuzzy.Match) {
	if sameFuzzyMatch(c.m, m) {
		return
	}
	c.cache = nil
	c.m = m
	if c.Versioned != nil {
		c.Bump()
	}
}

// Action returns the action associated with the command item.
func (c *CommandItem) Action() Action {
	return c.action
}

// Shortcut returns the shortcut associated with the command item.
func (c *CommandItem) Shortcut() string {
	return c.shortcut
}

// matchesAlias reports whether query equals one of the item's aliases. The
// palette uses this to prefer an exact native alias over noisier fuzzy matches
// (for example "compact" selecting Compact Conversation rather than Compact
// Layout while both remain listed).
func (c *CommandItem) matchesAlias(query string) bool {
	for _, alias := range c.aliases {
		if strings.EqualFold(strings.TrimSpace(alias), query) ||
			strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(alias), "/"), strings.TrimPrefix(query, "/")) {
			return true
		}
	}
	return false
}

// InfoText implements infoColumnItem; the command shortcut is its only info,
// so agent and client rows share the same info column. Badges are never
// rendered.
func (c *CommandItem) InfoText() string {
	return c.shortcut
}

// SetHideInfo controls whether the shortcut hint column is shown. The
// dialog hides it uniformly when it would crowd the command names.
func (c *CommandItem) SetHideInfo(v bool) {
	if c.hideInfo == v {
		return
	}
	c.cache = nil
	c.hideInfo = v
	if c.Versioned != nil {
		c.Bump()
	}
}

// Render implements ListItem.
func (c *CommandItem) Render(width int) string {
	hovered := c.hovered && !c.focused
	styles := ListItemStyles{
		ItemBlurred:     c.t.Dialog.NormalItem,
		ItemFocused:     c.t.Dialog.SelectedItem,
		ItemHovered:     c.t.Dialog.HoveredItem,
		InfoTextBlurred: c.t.Dialog.ListItem.InfoBlurred,
		InfoTextFocused: c.t.Dialog.ListItem.InfoFocused,
	}
	shortcut := c.InfoText()
	if c.hideInfo {
		shortcut = ""
	}
	rendered := renderItem(styles, c.title, shortcut, c.focused, hovered, width, c.cache, &c.m)
	if c.description != "" {
		descStyle := c.t.Dialog.SecondaryText
		if c.focused {
			descStyle = c.t.Dialog.SelectedItem
		} else if hovered {
			descStyle = c.t.Dialog.HoveredItem
		}
		// Size the description to the row's content area (the item style's
		// padding included), so its rendered line is exactly width wide.
		// One extra column here overflows the scrollbar column the dialog
		// reserved and makes every body row wrap.
		contentWidth := max(0, width-descStyle.GetHorizontalFrameSize())
		description := ansi.Truncate(strings.TrimSpace(c.description), contentWidth, "...")
		descVisWidth := lipgloss.Width(description)
		gap := strings.Repeat(" ", max(0, contentWidth-descVisWidth))
		if description == "" {
			description = " "
		}
		rendered = lipgloss.JoinVertical(lipgloss.Left, rendered, descStyle.Render(description+gap))
	}
	if c.group != "" {
		heading := renderCommandSection(c.t, c.group, width)
		rendered = lipgloss.JoinVertical(lipgloss.Left, heading, rendered)
	}
	return rendered
}
