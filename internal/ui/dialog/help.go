package dialog

import (
	"image"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/styles"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// HelpID is the identifier for the searchable context help dialog.
const HelpID = "help"

const (
	helpDialogMaxWidth   = 84
	helpDialogMaxHeight  = 22
	helpKeyColumnWidth   = 18
	helpEmptyState       = "No matching shortcuts or commands"
	helpInputPlaceholder = "Search shortcuts and commands"
)

// HelpEntry is one shortcut or command row in the help dialog. Keys is shown
// in the left column (for example "ctrl+g" or "/review"), Label is the main
// description, and Detail is optional explanatory text under the row. The
// group title, keys, label and detail are all searchable.
type HelpEntry struct {
	Keys   string
	Label  string
	Detail string
}

// HelpGroup is a titled group of related shortcuts or commands.
type HelpGroup struct {
	Title   string
	Entries []HelpEntry
}

// Help is a searchable, grouped help dialog. It is read-only: typing in the
// input filters the groups as you type, the arrow/page keys scroll the list,
// and escape, enter, or ctrl+g (the key that opens it) closes the dialog.
type Help struct {
	com  *common.Common
	help help.Model
	list *list.List

	input    textinput.Model
	groups   []HelpGroup
	filtered []HelpGroup

	listArea  image.Rectangle
	scrollbar ListRegion
	backdrop

	keyMap struct {
		Close,
		Up,
		Down,
		PageUp,
		PageDown,
		Scroll key.Binding
	}
}

var (
	_ Dialog         = (*Help)(nil)
	_ BackdropCloser = (*Help)(nil)
	_ help.KeyMap    = (*Help)(nil)
)

// NewHelp creates a searchable help dialog from groups. Empty groups are
// hidden; the dialog itself never invents entries.
func NewHelp(com *common.Common, groups []HelpGroup) *Help {
	d := &Help{
		com:    com,
		groups: append([]HelpGroup(nil), groups...),
	}

	h := help.New()
	h.Styles = com.Styles.DialogHelpStyles()
	d.help = h

	d.list = list.NewList()

	d.input = textinput.New()
	d.input.SetVirtualCursor(false)
	d.input.Placeholder = helpInputPlaceholder
	d.input.SetStyles(com.Styles.TextInput)
	d.input.Focus()

	d.keyMap.Close = key.NewBinding(
		key.WithKeys("esc", "ctrl+g", "enter"),
		key.WithHelp("esc", "close"),
	)
	d.keyMap.Up = key.NewBinding(
		key.WithKeys("up", "ctrl+p"),
		key.WithHelp("↑", "scroll up"),
	)
	d.keyMap.Down = key.NewBinding(
		key.WithKeys("down", "ctrl+n"),
		key.WithHelp("↓", "scroll down"),
	)
	d.keyMap.PageUp = key.NewBinding(
		key.WithKeys("pgup"),
		key.WithHelp("pgup", "page up"),
	)
	d.keyMap.PageDown = key.NewBinding(
		key.WithKeys("pgdown"),
		key.WithHelp("pgdn", "page down"),
	)
	d.keyMap.Scroll = key.NewBinding(
		key.WithKeys("up", "down", "pgup", "pgdown"),
		key.WithHelp("↑↓", "scroll"),
	)

	d.refreshItems()
	return d
}

// ID implements Dialog.
func (d *Help) ID() string { return HelpID }

// HandleMsg implements Dialog.
func (d *Help) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.MouseMotionMsg:
		if !d.listArea.Empty() {
			d.scrollbar.HandleMotion(d.list, d.listArea, msg)
		}
	case tea.MouseReleaseMsg:
		d.scrollbar.HandleRelease()
	case tea.MouseClickMsg:
		if d.backdrop.clickedOutside(msg) {
			return ActionClose{}
		}
		if d.scrollbar.HandleClick(d.list, d.listArea, msg) {
			return nil
		}
	case common.CoalescedWheelMsg:
		if msg.DeltaY != 0 && image.Pt(msg.Mouse.X, msg.Mouse.Y).In(d.listArea) {
			d.list.ScrollBy(common.WheelLines(msg.DeltaY))
		}
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, d.keyMap.Close):
			return ActionClose{}
		case key.Matches(msg, d.keyMap.Down):
			d.list.ScrollBy(1)
		case key.Matches(msg, d.keyMap.Up):
			d.list.ScrollBy(-1)
		case key.Matches(msg, d.keyMap.PageDown):
			d.list.ScrollByViewport(max(1, d.list.Height()))
		case key.Matches(msg, d.keyMap.PageUp):
			d.list.ScrollByViewport(-max(1, d.list.Height()))
		default:
			prev := d.input.Value()
			var cmd tea.Cmd
			d.input, cmd = d.input.Update(msg)
			if d.input.Value() != prev {
				d.refreshItems()
			}
			return ActionCmd{Cmd: cmd}
		}
	}
	return nil
}

// Cursor returns the cursor position relative to the dialog.
func (d *Help) Cursor() *tea.Cursor {
	return InputCursor(d.com.Styles, d.input.Cursor())
}

// Draw implements Dialog.
func (d *Help) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := d.com.Styles
	width := max(0, min(helpDialogMaxWidth, area.Dx()-t.Dialog.View.GetHorizontalBorderSize()))
	height := max(0, min(helpDialogMaxHeight, area.Dy()-t.Dialog.View.GetVerticalBorderSize()))
	innerWidth := width - t.Dialog.View.GetHorizontalFrameSize()

	d.input.SetWidth(dialogInputTextWidth(t, d.input, innerWidth))

	listHeight, listTotalHeight, listWidth := sizeDialogList(t, d.list, innerWidth, height)

	rc := NewRenderContext(t, width)
	rc.Title = "Help"
	rc.AddPart(t.Dialog.InputPrompt.Render(d.input.View()))

	var listView string
	if len(d.filtered) == 0 {
		empty := t.Dialog.SecondaryText.Width(listWidth).Render(helpEmptyState)
		listView = t.Dialog.List.Height(listHeight).Render(empty)
	} else {
		listView = t.Dialog.List.Height(d.list.Height()).Render(d.list.Render())
		listView = d.scrollbar.JoinScrollbar(t, listView, listHeight, listTotalHeight, listHeight, d.list.Offset())
	}
	rc.AddPart(listView)
	rc.Help = renderDialogHelp(t, &d.help, d, innerWidth)

	view := rc.Render()
	d.backdrop.setFrame(area, view)
	d.listArea = dialogListArea(area, view, listView, rc.Help, rc.ViewStyle, t.Dialog.List, innerWidth, listHeight)

	cur := d.Cursor()
	DrawCenterCursor(scr, area, view, cur)
	return cur
}

// RefreshStyles implements [StyleRefresher].
func (d *Help) RefreshStyles() {
	d.help.Styles = d.com.Styles.DialogHelpStyles()
	d.input.SetStyles(d.com.Styles.TextInput)
	d.refreshItems()
}

// Filter returns the groups visible for the current query, for tests and
// callers that want to inspect the filtered help model.
func (d *Help) FilteredGroups() []HelpGroup {
	return d.filtered
}

// InputValue returns the current filter query, for tests.
func (d *Help) InputValue() string { return d.input.Value() }

// refreshItems rebuilds the list from the filtered groups.
func (d *Help) refreshItems() {
	d.filtered = filterHelpGroups(d.groups, d.input.Value())
	items := make([]list.Item, 0, len(d.filtered)*4)
	for _, group := range d.filtered {
		items = append(items, newHelpSectionItem(d.com.Styles, group.Title))
		for _, entry := range group.Entries {
			items = append(items, newHelpEntryItem(d.com.Styles, entry))
		}
	}
	d.list.SetItems(items...)
	d.list.ScrollToTop()
}

// filterHelpGroups keeps groups that have at least one entry matching every
// whitespace-separated token in query. Matching is case-insensitive over the
// group title, keys, label and detail, so "chat", "ctrl+g" and "force" all
// find useful rows. Empty groups are omitted.
func filterHelpGroups(groups []HelpGroup, query string) []HelpGroup {
	tokens := strings.Fields(strings.ToLower(query))
	var out []HelpGroup
	for _, group := range groups {
		if len(group.Entries) == 0 {
			continue
		}
		if len(tokens) == 0 {
			out = append(out, group)
			continue
		}
		matched := make([]HelpEntry, 0, len(group.Entries))
		for _, entry := range group.Entries {
			haystack := strings.ToLower(group.Title + " " + entry.Keys + " " + entry.Label + " " + entry.Detail)
			if containsAllTokens(haystack, tokens) {
				matched = append(matched, entry)
			}
		}
		if len(matched) > 0 {
			out = append(out, HelpGroup{Title: group.Title, Entries: matched})
		}
	}
	return out
}

func containsAllTokens(haystack string, tokens []string) bool {
	for _, token := range tokens {
		if !strings.Contains(haystack, token) {
			return false
		}
	}
	return true
}

// ShortHelp implements [help.KeyMap].
func (d *Help) ShortHelp() []key.Binding {
	return []key.Binding{d.keyMap.Scroll, d.keyMap.Close}
}

// FullHelp implements [help.KeyMap].
func (d *Help) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{d.keyMap.Scroll, d.keyMap.PageUp, d.keyMap.PageDown, d.keyMap.Close},
	}
}

// helpSectionItem is a non-selectable group heading row.
type helpSectionItem struct {
	*list.Versioned
	title string
	t     *styles.Styles
}

var _ list.Item = (*helpSectionItem)(nil)

func newHelpSectionItem(t *styles.Styles, title string) *helpSectionItem {
	return &helpSectionItem{
		Versioned: list.NewVersioned(),
		title:     title,
		t:         t,
	}
}

// Render implements [list.Item].
func (h *helpSectionItem) Render(width int) string {
	return h.t.Dialog.SecondaryText.Bold(true).Width(width).Render(h.title)
}

// helpEntryItem renders one shortcut/command row: keys in the left column and
// the description to the right, with optional secondary detail below.
type helpEntryItem struct {
	*list.Versioned
	entry HelpEntry
	t     *styles.Styles
}

var _ list.Item = (*helpEntryItem)(nil)

func newHelpEntryItem(t *styles.Styles, entry HelpEntry) *helpEntryItem {
	return &helpEntryItem{
		Versioned: list.NewVersioned(),
		entry:     entry,
		t:         t,
	}
}

// Render implements [list.Item].
func (h *helpEntryItem) Render(width int) string {
	style := h.t.Dialog.NormalItem
	lineWidth := max(0, width-style.GetHorizontalFrameSize())

	keyCol := min(helpKeyColumnWidth, max(0, lineWidth/3))
	key := ansi.Truncate(h.entry.Keys, keyCol, "…")
	labelWidth := max(0, lineWidth-keyCol-2)
	label := ansi.Truncate(h.entry.Label, labelWidth, "…")

	line := key + strings.Repeat(" ", max(0, keyCol-lipgloss.Width(key))) + "  " + label
	if pad := lineWidth - lipgloss.Width(line); pad > 0 {
		line += strings.Repeat(" ", pad)
	}
	rendered := style.Render(line)

	if h.entry.Detail != "" {
		descStyle := h.t.Dialog.SecondaryText
		descWidth := max(0, width-descStyle.GetHorizontalFrameSize())
		detail := ansi.Truncate(strings.TrimSpace(h.entry.Detail), descWidth, "…")
		if pad := descWidth - lipgloss.Width(detail); pad > 0 {
			detail += strings.Repeat(" ", pad)
		}
		rendered = lipgloss.JoinVertical(lipgloss.Left, rendered, descStyle.Render(detail))
	}
	return rendered
}
