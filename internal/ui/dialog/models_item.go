package dialog

import (
	"cmp"

	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/charmbracelet/x/ansi"
	"github.com/sahilm/fuzzy"
)

// ModelGroup represents a group of model items.
type ModelGroup struct {
	*list.Versioned
	Title string
	Items []*ModelItem
	t     *styles.Styles
}

// NewModelGroup creates a new ModelGroup.
func NewModelGroup(t *styles.Styles, title string, items ...*ModelItem) ModelGroup {
	return ModelGroup{
		Versioned: list.NewVersioned(),
		Title:     title,
		Items:     items,
		t:         t,
	}
}

// AppendItems appends [ModelItem]s to the group.
func (m *ModelGroup) AppendItems(items ...*ModelItem) {
	m.Items = append(m.Items, items...)
}

// SetHovered implements [list.Hoverable].
func (m *ModelItem) SetHovered(hovered bool) {
	if m.hovered == hovered {
		return
	}
	m.cache = nil
	m.hovered = hovered
	if m.Versioned != nil {
		m.Bump()
	}
}

// Render implements [list.Item].
func (m *ModelGroup) Render(width int) string {
	title := " " + m.Title + " "
	title = ansi.Truncate(title, max(0, width-1), "…")
	return common.Section(m.t, title, width, "")
}

// ModelItem represents one value of an agent-advertised configuration
// option.
type ModelItem struct {
	*list.Versioned

	optionID    string
	value       string
	label       string
	description string
	current     bool

	cache   map[int]string
	t       *styles.Styles
	m       fuzzy.Match
	focused bool
	hovered bool
}

// Value returns the option value this item stands for.
func (m *ModelItem) Value() string {
	return m.value
}

var _ ListItem = &ModelItem{}

// NewModelItem creates a new ModelItem.
func NewModelItem(t *styles.Styles, optionID string, value workspace.ConfigOptionValue, current bool) *ModelItem {
	return &ModelItem{
		Versioned:   list.NewVersioned(),
		optionID:    optionID,
		value:       value.Value,
		label:       cmp.Or(value.Label, value.Value),
		description: value.Description,
		current:     current,
		t:           t,
		cache:       make(map[int]string),
	}
}

// Filter implements ListItem.
func (m *ModelItem) Filter() string {
	return m.label
}

// ID implements ListItem.
func (m *ModelItem) ID() string {
	return optionKey(m.optionID, m.value)
}

// Render implements ListItem.
func (m *ModelItem) Render(width int) string {
	info := m.description
	if m.current {
		info = cmp.Or(info, "current")
		if info != "current" {
			info += " · current"
		}
	}
	hovered := m.hovered && !m.focused
	styles := ListItemStyles{
		ItemBlurred:     m.t.Dialog.NormalItem,
		ItemFocused:     m.t.Dialog.SelectedItem,
		ItemHovered:     m.t.Dialog.HoveredItem,
		InfoTextBlurred: m.t.Dialog.ListItem.InfoBlurred,
		InfoTextFocused: m.t.Dialog.ListItem.InfoFocused,
	}
	return renderItem(styles, m.label, info, m.focused, hovered, width, m.cache, &m.m)
}

// SetFocused implements ListItem.
func (m *ModelItem) SetFocused(focused bool) {
	if m.focused == focused {
		return
	}
	m.cache = nil
	m.focused = focused
	if m.Versioned != nil {
		m.Bump()
	}
}

// SetMatch implements ListItem.
func (m *ModelItem) SetMatch(fm fuzzy.Match) {
	if sameFuzzyMatch(m.m, fm) {
		return
	}
	m.cache = nil
	m.m = fm
	if m.Versioned != nil {
		m.Bump()
	}
}
