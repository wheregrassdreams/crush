package dialog

import (
	"image"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/sahilm/fuzzy"
)

const (
	// PermissionModeID is the identifier for the permission mode picker.
	PermissionModeID              = "permission_mode"
	permissionModeDialogMaxWidth  = 54
	permissionModeDialogMaxHeight = 12
)

// permissionModeOption describes one selectable permission mode or sideband
// permission preset.
type permissionModeOption struct {
	Mode        permission.PermissionMode
	PresetID    string
	Title       string
	Description string
	Available   bool
}

func (o permissionModeOption) selectable() bool {
	if o.PresetID == "" {
		return true
	}
	return o.Available
}

// allPermissionModeOptions lists the selectable permission modes in order.
var allPermissionModeOptions = []permissionModeOption{
	{
		Mode:        permission.PermissionModeNormal,
		Title:       "Normal",
		Description: "Ask before running non-safe tools",
	},
	{
		Mode:        permission.PermissionModeYolo,
		Title:       "YOLO",
		Description: "Never ask, but refuse dangerous commands",
	},
	{
		Mode:        permission.PermissionModeSysadmin,
		Title:       "Sysadmin",
		Description: "Never ask and never refuse",
	},
}

// PermissionMode is a picker for the session's permission mode or sideband
// permission presets.
type PermissionMode struct {
	com       *common.Common
	sessionID string
	help      help.Model
	list      *list.FilterableList
	input     textinput.Model
	// listArea is the list's screen rectangle, refreshed on every Draw so
	// pointer events can be mapped back to a row.
	listArea  image.Rectangle
	scrollbar ListRegion

	keyMap struct {
		Select   key.Binding
		Next     key.Binding
		Previous key.Binding
		UpDown   key.Binding
		Close    key.Binding
	}
}

// PermissionModeItem is one row in the permission mode picker.
type PermissionModeItem struct {
	*list.Versioned
	option  permissionModeOption
	current bool
	t       *styles.Styles
	m       fuzzy.Match
	cache   map[int]string
	focused bool
	hovered bool
}

var (
	_ Dialog   = (*PermissionMode)(nil)
	_ ListItem = (*PermissionModeItem)(nil)
)

// NewPermissionMode creates the permission mode picker, preselecting the
// workspace's current mode or sideband permission preset. When the workspace
// provides sideband permission presets, sessionID selects the current preset.
func NewPermissionMode(com *common.Common, sessionID ...string) *PermissionMode {
	p := &PermissionMode{com: com}
	if len(sessionID) > 0 {
		p.sessionID = sessionID[0]
	}

	h := help.New()
	h.Styles = com.Styles.DialogHelpStyles()
	p.help = h

	p.list = list.NewFilterableList()
	p.list.Focus()

	p.input = textinput.New()
	p.input.SetVirtualCursor(false)
	p.input.Placeholder = "Type to filter"
	p.input.SetStyles(com.Styles.TextInput)
	p.input.Focus()

	p.keyMap.Select = key.NewBinding(
		key.WithKeys("enter", "ctrl+y"),
		key.WithHelp("enter", "confirm"),
	)
	p.keyMap.Next = key.NewBinding(
		key.WithKeys("down", "ctrl+n"),
		key.WithHelp("↓", "next item"),
	)
	p.keyMap.Previous = key.NewBinding(
		key.WithKeys("up", "ctrl+p"),
		key.WithHelp("↑", "previous item"),
	)
	p.keyMap.UpDown = key.NewBinding(
		key.WithKeys("up", "down"),
		key.WithHelp("↑/↓", "choose"),
	)
	closeKey := CloseKey
	closeKey.SetHelp("esc", "cancel")
	p.keyMap.Close = closeKey

	p.setItems()
	return p
}

// ID implements Dialog.
func (p *PermissionMode) ID() string {
	return PermissionModeID
}

// HandleMsg implements [Dialog].
func (p *PermissionMode) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.MouseMotionMsg:
		p.scrollbar.HandleMotion(p.list.List, p.listArea, msg)
	case tea.MouseReleaseMsg:
		p.scrollbar.HandleRelease()
	case common.CoalescedWheelMsg:
		if image.Pt(msg.Mouse.X, msg.Mouse.Y).In(p.listArea) && msg.DeltaY != 0 {
			p.list.ScrollBy(common.WheelLines(msg.DeltaY))
		}
	case tea.MouseClickMsg:
		if p.scrollbar.HandleClick(p.list.List, p.listArea, msg) {
			return nil
		}
		return clickListItem(p.list.List, p.listArea, msg, func(int) Action {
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
		case key.Matches(msg, p.keyMap.Select):
			return p.activateSelected()
		default:
			prevValue := p.input.Value()
			var cmd tea.Cmd
			p.input, cmd = p.input.Update(msg)
			value := p.input.Value()
			if value != prevValue {
				p.list.SetFilter(value)
				p.list.ScrollToTop()
				p.list.SetSelected(0)
			}
			return ActionCmd{cmd}
		}
	}
	return nil
}

// activateSelected applies the selected permission mode, the same action
// Enter performs. Clicks reuse it after selecting the clicked row.
func (p *PermissionMode) activateSelected() Action {
	selectedItem := p.list.SelectedItem()
	if selectedItem == nil {
		return nil
	}
	item, ok := selectedItem.(*PermissionModeItem)
	if !ok || item == nil || !item.option.selectable() {
		return nil
	}
	if item.option.PresetID != "" {
		return ActionSetPermissionPreset{
			SessionID: p.sessionID,
			PresetID:  item.option.PresetID,
			Name:      item.option.Title,
		}
	}
	return ActionSetPermissionMode{Mode: item.option.Mode}
}

// Cursor returns the cursor position relative to the dialog.
func (p *PermissionMode) Cursor() *tea.Cursor {
	return InputCursor(p.com.Styles, p.input.Cursor())
}

// Draw implements [Dialog].
func (p *PermissionMode) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := p.com.Styles
	width := max(0, min(permissionModeDialogMaxWidth, area.Dx()-t.Dialog.View.GetHorizontalBorderSize()))
	height := max(0, min(permissionModeDialogMaxHeight, area.Dy()-t.Dialog.View.GetVerticalBorderSize()))
	innerWidth := width - t.Dialog.View.GetHorizontalFrameSize()

	p.input.SetWidth(dialogInputTextWidth(t, p.input, innerWidth))
	listHeight, listTotalHeight, _ := sizeDialogList(t, p.list, innerWidth, height)

	rc := NewRenderContext(t, width)
	rc.Title = "Permission Mode"
	rc.AddPart(t.Dialog.InputPrompt.Render(p.input.View()))

	if p.list.Height() >= len(p.list.FilteredItems()) {
		p.list.ScrollToTop()
	} else {
		p.list.ScrollToSelected()
	}

	listView := t.Dialog.List.Height(p.list.Height()).Render(p.list.Render())
	listView = p.scrollbar.JoinScrollbar(t, listView, listHeight, listTotalHeight, listHeight, p.list.Offset())
	rc.AddPart(listView)
	rc.Help = renderDialogHelp(t, &p.help, p, innerWidth)

	view := rc.Render()

	p.listArea = dialogListArea(area, view, listView, rc.Help, rc.ViewStyle, t.Dialog.List, innerWidth, p.list.Height())

	cur := p.Cursor()
	DrawCenterCursor(scr, area, view, cur)
	return cur
}

// HandlesHover implements [HoverDialog].
func (p *PermissionMode) HandlesHover() bool {
	return hasHoverableItem(p.list.List)
}

// ShortHelp implements [help.KeyMap].
func (p *PermissionMode) ShortHelp() []key.Binding {
	return []key.Binding{
		p.keyMap.UpDown,
		p.keyMap.Select,
		p.keyMap.Close,
	}
}

// FullHelp implements [help.KeyMap].
func (p *PermissionMode) FullHelp() [][]key.Binding {
	return [][]key.Binding{p.ShortHelp()}
}

// Refresh rebuilds the picker from the workspace, keeping any typed filter.
// It is used when sideband catalog or state notifications arrive.
func (p *PermissionMode) Refresh() {
	value := p.input.Value()
	p.setItems()
	if value != "" {
		p.list.SetFilter(value)
		p.list.SetSelected(0)
		p.list.ScrollToTop()
	}
}

// setItems rebuilds the picker rows and selects the current mode or preset.
func (p *PermissionMode) setItems() {
	if options, current, ok := p.sidebandOptions(); ok {
		p.setOptions(options, func(option permissionModeOption) bool {
			return option.PresetID == current
		})
		return
	}
	current := permission.PermissionModeNormal
	if p.com.Workspace != nil {
		current = p.com.Workspace.PermissionMode()
	}
	p.setOptions(allPermissionModeOptions, func(option permissionModeOption) bool {
		return option.Mode == current
	})
}

// sidebandOptions maps the workspace's sideband permission presets into picker
// rows. It reports ok=false when the workspace does not provide presets, so
// the picker falls back to the built-in modes.
func (p *PermissionMode) sidebandOptions() ([]permissionModeOption, string, bool) {
	if p.com == nil || p.com.Workspace == nil {
		return nil, "", false
	}
	host, ok := p.com.Workspace.(workspace.PermissionPresetHost)
	if !ok {
		return nil, "", false
	}
	catalog := host.PermissionPresetCatalog()
	presets := catalog.Options
	if len(presets) == 0 {
		presets = catalog.DefaultOptions
	}
	if len(presets) == 0 {
		return nil, "", false
	}
	current := strings.TrimSpace(catalog.Current)
	if state, ok := host.PermissionPresetState(p.sessionID); ok && strings.TrimSpace(state.Current) != "" {
		current = strings.TrimSpace(state.Current)
	}
	options := make([]permissionModeOption, 0, len(presets))
	seen := make(map[string]bool, len(presets))
	for _, preset := range presets {
		id := strings.TrimSpace(preset.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		title := preset.DisplayName()
		if title == "" {
			title = id
		}
		options = append(options, permissionModeOption{
			PresetID:    id,
			Title:       title,
			Description: strings.TrimSpace(preset.Description),
			Available:   preset.Available,
		})
	}
	if len(options) == 0 {
		return nil, "", false
	}
	return options, current, true
}

// setOptions replaces the picker rows and selects the current option.
func (p *PermissionMode) setOptions(options []permissionModeOption, isCurrent func(permissionModeOption) bool) {
	items := make([]list.FilterableItem, 0, len(options))
	selectedIndex := -1
	firstAvailable := 0
	foundAvailable := false
	for _, option := range options {
		if option.selectable() && !foundAvailable {
			firstAvailable = len(items)
			foundAvailable = true
		}
		current := isCurrent(option)
		if current {
			selectedIndex = len(items)
		}
		items = append(items, &PermissionModeItem{
			Versioned: list.NewVersioned(),
			option:    option,
			current:   current,
			t:         p.com.Styles,
		})
	}
	if selectedIndex < 0 {
		selectedIndex = firstAvailable
	}
	p.list.SetItems(items...)
	p.list.SetSelected(selectedIndex)
	p.list.ScrollToSelected()
}

// Filter implements ListItem.
func (p *PermissionModeItem) Filter() string {
	return p.option.Title + " " + p.option.Description + " " + p.option.PresetID
}

// ID implements ListItem.
func (p *PermissionModeItem) ID() string {
	if p.option.PresetID != "" {
		return "permission_preset_" + p.option.PresetID
	}
	return permissionModeItemID(p.option.Mode)
}

// SetFocused implements ListItem.
func (p *PermissionModeItem) SetFocused(focused bool) {
	if p.focused == focused {
		return
	}
	p.cache = nil
	p.focused = focused
	if p.Versioned != nil {
		p.Bump()
	}
}

// SetHovered implements [list.Hoverable].
func (p *PermissionModeItem) SetHovered(hovered bool) {
	if p.hovered == hovered {
		return
	}
	p.cache = nil
	p.hovered = hovered
	if p.Versioned != nil {
		p.Bump()
	}
}

// SetMatch implements ListItem.
func (p *PermissionModeItem) SetMatch(m fuzzy.Match) {
	if sameFuzzyMatch(p.m, m) {
		return
	}
	p.cache = nil
	p.m = m
	if p.Versioned != nil {
		p.Bump()
	}
}

// Render implements ListItem.
func (p *PermissionModeItem) Render(width int) string {
	info := ""
	if p.current {
		info = "current"
	}
	if !p.option.selectable() {
		if info != "" {
			info += " · unavailable"
		} else {
			info = "unavailable"
		}
	}
	hovered := p.hovered && !p.focused
	st := ListItemStyles{
		ItemBlurred:     p.t.Dialog.NormalItem,
		ItemFocused:     p.t.Dialog.SelectedItem,
		ItemHovered:     p.t.Dialog.HoveredItem,
		InfoTextBlurred: p.t.Dialog.ListItem.InfoBlurred,
		InfoTextFocused: p.t.Dialog.ListItem.InfoFocused,
	}
	rendered := renderItem(st, p.option.Title, info, p.focused, hovered, width, p.cache, &p.m)
	if p.option.Description == "" {
		return rendered
	}

	descStyle := p.t.Dialog.SecondaryText
	if p.focused {
		descStyle = p.t.Dialog.SelectedItem
	} else if hovered {
		descStyle = p.t.Dialog.HoveredItem
	}
	contentWidth := max(0, width-descStyle.GetHorizontalFrameSize()+1)
	description := ansi.Truncate(strings.TrimSpace(p.option.Description), contentWidth, "...")
	gap := strings.Repeat(" ", max(0, contentWidth-lipgloss.Width(description)))
	return lipgloss.JoinVertical(lipgloss.Left, rendered, descStyle.Render(description+gap))
}

// permissionModeItemID returns the stable list ID for a mode.
func permissionModeItemID(mode permission.PermissionMode) string {
	switch mode {
	case permission.PermissionModeYolo:
		return "permission_yolo"
	case permission.PermissionModeSysadmin:
		return "permission_sysadmin"
	default:
		return "permission_normal"
	}
}
