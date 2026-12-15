package dialog

import (
	"image"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/styles"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/sahilm/fuzzy"
)

const (
	// PickerID is the identifier for the session item picker dialog.
	PickerID = "picker"

	pickerDialogMaxWidth  = 68
	pickerDialogMaxHeight = 16
)

// PickerEntry is one selectable row in a [Picker] dialog. Action is returned
// unchanged when the row is activated, so the owner decides what opening it
// means.
type PickerEntry struct {
	ID     string
	Title  string
	Detail string
	Action Action
}

// Picker is a compact keyboard- and mouse-navigable list dialog used by the
// command palette to reach session items such as background jobs and
// subagents without narrowing the sidebar.
type Picker struct {
	com   *common.Common
	title string
	list  *list.List
	help  help.Model

	listArea  image.Rectangle
	scrollbar ListRegion
	backdrop

	keyMap struct {
		Select,
		Next,
		Previous,
		UpDown,
		PageUp,
		PageDown,
		Home,
		End,
		Close key.Binding
	}
}

var (
	_ Dialog         = (*Picker)(nil)
	_ HoverDialog    = (*Picker)(nil)
	_ BackdropCloser = (*Picker)(nil)
	_ help.KeyMap    = (*Picker)(nil)
)

// pickerRow adapts a [PickerEntry] to the shared list widget.
type pickerRow struct {
	*list.Versioned
	entry   PickerEntry
	t       *styles.Styles
	focused bool
	hovered bool
	m       fuzzy.Match
	cache   map[int]string
}

var _ ListItem = (*pickerRow)(nil)

// NewPicker creates a picker dialog listing entries in order. Callers only
// open it when at least one entry is available; an empty list still renders
// an explicit notice instead of a blank dialog.
func NewPicker(com *common.Common, title string, entries []PickerEntry) *Picker {
	p := &Picker{com: com, title: title}

	h := help.New()
	h.Styles = com.Styles.DialogHelpStyles()
	p.help = h

	p.keyMap.Select = key.NewBinding(
		key.WithKeys("enter", "ctrl+y"),
		key.WithHelp("enter", "open"),
	)
	p.keyMap.Next = key.NewBinding(
		key.WithKeys("down", "ctrl+n", "j"),
		key.WithHelp("↓", "next item"),
	)
	p.keyMap.Previous = key.NewBinding(
		key.WithKeys("up", "ctrl+p", "k"),
		key.WithHelp("↑", "previous item"),
	)
	p.keyMap.UpDown = key.NewBinding(
		key.WithKeys("up", "down"),
		key.WithHelp("↑/↓", "choose"),
	)
	p.keyMap.PageUp = key.NewBinding(
		key.WithKeys("pgup"),
		key.WithHelp("pgup", "page up"),
	)
	p.keyMap.PageDown = key.NewBinding(
		key.WithKeys("pgdown"),
		key.WithHelp("pgdown", "page down"),
	)
	p.keyMap.Home = key.NewBinding(
		key.WithKeys("home"),
		key.WithHelp("home", "first"),
	)
	p.keyMap.End = key.NewBinding(
		key.WithKeys("end"),
		key.WithHelp("end", "last"),
	)
	p.keyMap.Close = CloseKey
	p.keyMap.Close.SetHelp("esc", "cancel")

	p.list = list.NewList()
	p.list.Focus()
	items := make([]list.Item, 0, len(entries))
	for _, entry := range entries {
		items = append(items, &pickerRow{
			Versioned: list.NewVersioned(),
			entry:     entry,
			t:         com.Styles,
		})
	}
	p.list.SetItems(items...)
	if len(items) > 0 {
		p.list.SetSelected(0)
	}
	return p
}

// ID implements Dialog.
func (*Picker) ID() string { return PickerID }

// Len returns the number of entries in the picker.
func (p *Picker) Len() int { return p.list.Len() }

// Selected returns the selected entry, if any.
func (p *Picker) Selected() (PickerEntry, bool) {
	item, ok := p.list.SelectedItem().(*pickerRow)
	if !ok || item == nil {
		return PickerEntry{}, false
	}
	return item.entry, true
}

// HandleMsg implements Dialog.
func (p *Picker) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.MouseMotionMsg:
		p.scrollbar.HandleMotion(p.list, p.listArea, msg)
	case tea.MouseReleaseMsg:
		p.scrollbar.HandleRelease()
	case common.CoalescedWheelMsg:
		if image.Pt(msg.Mouse.X, msg.Mouse.Y).In(p.listArea) && msg.DeltaY != 0 {
			p.list.ScrollBy(common.WheelLines(msg.DeltaY))
		}
	case tea.MouseClickMsg:
		if p.backdrop.clickedOutside(msg) {
			return ActionClose{}
		}
		if p.scrollbar.HandleClick(p.list, p.listArea, msg) {
			return nil
		}
		return clickListItem(p.list, p.listArea, msg, func(int) Action {
			return p.activateSelected()
		})
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, p.keyMap.Close):
			return ActionClose{}
		case key.Matches(msg, p.keyMap.Previous):
			p.list.Focus()
			if p.list.IsSelectedFirst() {
				p.list.SelectLast()
				p.list.ScrollToBottom()
				break
			}
			p.list.SelectPrev()
			p.list.ScrollToSelected()
		case key.Matches(msg, p.keyMap.Next):
			p.list.Focus()
			if p.list.IsSelectedLast() {
				p.list.SelectFirst()
				p.list.ScrollToTop()
				break
			}
			p.list.SelectNext()
			p.list.ScrollToSelected()
		case key.Matches(msg, p.keyMap.PageUp):
			p.list.ScrollByViewport(-max(1, p.list.Height()))
			p.list.SelectFirstInView()
		case key.Matches(msg, p.keyMap.PageDown):
			p.list.ScrollByViewport(max(1, p.list.Height()))
			p.list.SelectLastInView()
		case key.Matches(msg, p.keyMap.Home):
			p.list.SelectFirst()
			p.list.ScrollToTop()
		case key.Matches(msg, p.keyMap.End):
			p.list.SelectLast()
			p.list.ScrollToBottom()
		case key.Matches(msg, p.keyMap.Select):
			return p.activateSelected()
		}
	}
	return nil
}

// activateSelected returns the selected entry's action.
func (p *Picker) activateSelected() Action {
	entry, ok := p.Selected()
	if !ok {
		return nil
	}
	return entry.Action
}

// HandlesHover implements HoverDialog.
func (p *Picker) HandlesHover() bool {
	return p.list.Len() > 0
}

// Draw implements Dialog.
func (p *Picker) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := p.com.Styles
	width := max(0, min(pickerDialogMaxWidth, area.Dx()-t.Dialog.View.GetHorizontalBorderSize()))
	height := max(0, min(pickerDialogMaxHeight, area.Dy()-t.Dialog.View.GetVerticalBorderSize()))
	innerWidth := max(0, width-t.Dialog.View.GetHorizontalFrameSize())

	listHeight, listTotalHeight, _ := sizeDialogList(t, p.list, innerWidth, height)
	if p.list.Len() == 0 {
		rc := NewRenderContext(t, width)
		rc.Title = p.title
		rc.AddPart(t.Dialog.SecondaryText.Width(innerWidth).Render("Nothing to choose from."))
		rc.Help = renderDialogHelp(t, &p.help, p, innerWidth)
		view := rc.Render()
		p.backdrop.setFrame(area, view)
		DrawCenterCursor(scr, area, view, nil)
		return nil
	}

	listView := t.Dialog.List.Height(p.list.Height()).Render(p.list.Render())
	listView = p.scrollbar.JoinScrollbar(t, listView, listHeight, listTotalHeight, listHeight, p.list.Offset())

	rc := NewRenderContext(t, width)
	rc.Title = p.title
	rc.AddPart(listView)
	rc.Help = renderDialogHelp(t, &p.help, p, innerWidth)
	view := rc.Render()

	p.listArea = dialogListArea(area, view, listView, rc.Help, rc.ViewStyle, t.Dialog.List, innerWidth, p.list.Height())
	p.backdrop.setFrame(area, view)
	DrawCenterCursor(scr, area, view, nil)
	return nil
}

// ShortHelp implements help.KeyMap.
func (p *Picker) ShortHelp() []key.Binding {
	return []key.Binding{p.keyMap.UpDown, p.keyMap.Select, p.keyMap.Close}
}

// FullHelp implements help.KeyMap.
func (p *Picker) FullHelp() [][]key.Binding {
	return [][]key.Binding{{p.keyMap.UpDown, p.keyMap.PageUp, p.keyMap.PageDown, p.keyMap.Home, p.keyMap.End, p.keyMap.Select}, {p.keyMap.Close}}
}

// Filter implements ListItem.
func (r *pickerRow) Filter() string { return r.entry.Title + " " + r.entry.Detail }

// ID implements ListItem.
func (r *pickerRow) ID() string { return r.entry.ID }

// SetFocused implements ListItem.
func (r *pickerRow) SetFocused(focused bool) {
	if r.focused == focused {
		return
	}
	r.cache = nil
	r.focused = focused
	if r.Versioned != nil {
		r.Bump()
	}
}

// SetHovered implements [list.Hoverable].
func (r *pickerRow) SetHovered(hovered bool) {
	if r.hovered == hovered {
		return
	}
	r.cache = nil
	r.hovered = hovered
	if r.Versioned != nil {
		r.Bump()
	}
}

// SetMatch implements ListItem.
func (r *pickerRow) SetMatch(m fuzzy.Match) {
	if sameFuzzyMatch(r.m, m) {
		return
	}
	r.cache = nil
	r.m = m
	if r.Versioned != nil {
		r.Bump()
	}
}

// Render implements ListItem.
func (r *pickerRow) Render(width int) string {
	hovered := r.hovered && !r.focused
	st := ListItemStyles{
		ItemBlurred:     r.t.Dialog.NormalItem,
		ItemFocused:     r.t.Dialog.SelectedItem,
		ItemHovered:     r.t.Dialog.HoveredItem,
		InfoTextBlurred: r.t.Dialog.ListItem.InfoBlurred,
		InfoTextFocused: r.t.Dialog.ListItem.InfoFocused,
	}
	rendered := renderItem(st, r.entry.Title, "", r.focused, hovered, width, r.cache, &r.m)
	if strings.TrimSpace(r.entry.Detail) == "" {
		return rendered
	}
	descStyle := r.t.Dialog.SecondaryText
	if r.focused {
		descStyle = r.t.Dialog.SelectedItem
	} else if hovered {
		descStyle = r.t.Dialog.HoveredItem
	}
	contentWidth := max(0, width-descStyle.GetHorizontalFrameSize()+1)
	detail := ansi.Truncate(strings.TrimSpace(r.entry.Detail), contentWidth, "…")
	gap := strings.Repeat(" ", max(0, contentWidth-lipgloss.Width(detail)))
	return lipgloss.JoinVertical(lipgloss.Left, rendered, descStyle.Render(detail+gap))
}
