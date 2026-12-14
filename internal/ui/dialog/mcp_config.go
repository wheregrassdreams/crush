package dialog

import (
	"fmt"
	"image"
	"maps"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// MCPConfigID is the identifier for the MCP session-config editor.
const MCPConfigID = "mcp_config"

// mcpConfigDialogWidth is wide enough for a name, a transport and a
// command/url without wrapping the help line.
const mcpConfigDialogWidth = 78

// mcpFormLabelWidth is the fixed label column of an edit-form row.
const mcpFormLabelWidth = 11

// mcpFormValueOffset is the number of columns before a form row's value: the
// row's one-column padding, the selection marker and the label column.
const mcpFormValueOffset = 1 + 2 + mcpFormLabelWidth

// mcpConfigButtonGap separates the dialog's action buttons.
const mcpConfigButtonGap = "  "

// mcpConfigNote is the contract shown on every screen: this editor writes
// config, and the agent only reads it at session/new.
const mcpConfigNote = "Changes apply to new sessions. A running session keeps its servers."

// MCP transports as they appear in the config file.
const (
	mcpTransportStdio = "stdio"
	mcpTransportHTTP  = "http"
	mcpTransportSSE   = "sse"
)

// MCPConfigSupport reports which transports the connected agent accepts.
// Entries the agent cannot receive stay listed (they exist in the config)
// but are annotated instead of hidden.
type MCPConfigSupport struct {
	HTTP bool
	SSE  bool
}

// MCPConfigItem is one configured MCP server as the editor lists it.
type MCPConfigItem struct {
	Name      string
	Transport string // "stdio", "http" or "sse"
	Command   string
	Args      []string
	Env       map[string]string
	URL       string
	Headers   map[string]string
	Disabled  bool
	// Warning explains why the next session will not receive this entry.
	// It is empty for a healthy server.
	Warning string
}

// MCPConfigDraft is the editable form of one server. OriginalName is empty
// for a new entry; a different Name means the entry is renamed on save.
type MCPConfigDraft struct {
	OriginalName string
	Name         string
	Transport    string
	Command      string
	Args         []string
	Env          map[string]string
	URL          string
	Headers      map[string]string
	Disabled     bool
}

type mcpConfigMode int

const (
	mcpConfigList mcpConfigMode = iota
	mcpConfigForm
	mcpConfigInput
)

// mcpConfigField identifies one row of the edit form.
type mcpConfigField int

const (
	mcpFieldName mcpConfigField = iota
	mcpFieldTransport
	mcpFieldDisabled
	mcpFieldCommand
	mcpFieldArgs
	mcpFieldEnv
	mcpFieldURL
	mcpFieldHeaders
)

// mcpConfigButton identifies one clickable action button. Each button maps
// onto an existing key binding; the pointer never gets its own action.
type mcpConfigButton int

const (
	mcpButtonNone mcpConfigButton = iota
	mcpButtonAdd
	mcpButtonToggle
	mcpButtonDelete
	mcpButtonSave
	mcpButtonApply
	mcpButtonCancel
)

// mcpConfigButtonHit is a painted button's screen rectangle.
type mcpConfigButtonHit struct {
	kind mcpConfigButton
	rect image.Rectangle
}

// MCPConfig edits the MCP server list in the config store. It is a
// session-config editor, not a runtime manager: the connected agent keeps
// the servers it was handed at session/new, so a change only reaches the
// agent in a new session. The footer says so on every screen.
type MCPConfig struct {
	com     *common.Common
	width   int
	items   []MCPConfigItem
	support MCPConfigSupport
	help    help.Model

	mode   mcpConfigMode
	cursor int
	offset int
	// pendingDelete is the name a second "d" deletes; any other key
	// clears it.
	pendingDelete string

	draft      MCPConfigDraft
	field      mcpConfigField
	input      textinput.Model
	editingFor mcpConfigField
	err        string

	// Pointer geometry, refreshed on every Draw so hit-testing uses the
	// rows that were actually painted. rowsArea/rowRects cover the server
	// list, fieldRects the form rows and buttons the action buttons.
	rowsArea   image.Rectangle
	rowsFirst  int
	rowRects   []image.Rectangle
	fieldRects []image.Rectangle
	buttons    []mcpConfigButtonHit
	scrollbar  common.ScrollbarGeometry

	// hover state never moves the keyboard selection.
	hoverRow         int // item index, -1 when none
	hoverField       int // fields() index, -1 when none
	hoverButton      mcpConfigButton
	scrollbarHovered bool

	// Scrollbar drag state, mirroring [ListRegion].
	scrollDragging bool
	scrollGrab     int

	// Double-click detection for opening the edit form, like the sessions
	// and models pickers.
	lastClickName string
	lastClickTime time.Time

	keyMap struct {
		Up, Down, Edit, Add, Delete, Toggle, Save, Confirm, Back key.Binding
	}
}

var _ Dialog = (*MCPConfig)(nil)

// NewMCPConfig creates the session-config editor over the given servers.
func NewMCPConfig(com *common.Common, items []MCPConfigItem, support MCPConfigSupport) *MCPConfig {
	m := &MCPConfig{
		com:        com,
		items:      slices.Clone(items),
		support:    support,
		hoverRow:   -1,
		hoverField: -1,
	}
	m.help = help.New()
	m.help.Styles = com.Styles.DialogHelpStyles()

	m.input = textinput.New()
	m.input.SetVirtualCursor(false)
	m.input.SetStyles(com.Styles.TextInput)
	// The form renders the value inline after its label; the prompt is
	// never painted, so drop it to keep the real cursor over the text.
	m.input.Prompt = ""

	m.keyMap.Up = key.NewBinding(
		key.WithKeys("up", "k"),
		key.WithHelp("↑/k", "up"),
	)
	m.keyMap.Down = key.NewBinding(
		key.WithKeys("down", "j"),
		key.WithHelp("↓/j", "down"),
	)
	m.keyMap.Edit = key.NewBinding(
		key.WithKeys("enter", "e"),
		key.WithHelp("enter", "edit"),
	)
	m.keyMap.Add = key.NewBinding(
		key.WithKeys("a"),
		key.WithHelp("a", "add"),
	)
	m.keyMap.Delete = key.NewBinding(
		key.WithKeys("d"),
		key.WithHelp("d", "delete"),
	)
	m.keyMap.Toggle = key.NewBinding(
		key.WithKeys(" ", "space"),
		key.WithHelp("space", "disable"),
	)
	m.keyMap.Save = key.NewBinding(
		key.WithKeys("ctrl+s"),
		key.WithHelp("ctrl+s", "save"),
	)
	// Confirm is enter-only: accepting "e" would make the letter
	// untypeable in a text field.
	m.keyMap.Confirm = key.NewBinding(
		key.WithKeys("enter"),
		key.WithHelp("enter", "apply"),
	)
	m.keyMap.Back = key.NewBinding(
		key.WithKeys("esc", "alt+esc"),
		key.WithHelp("esc", "back"),
	)

	return m
}

// ID implements Dialog.
func (m *MCPConfig) ID() string { return MCPConfigID }

// SetItems replaces the listed servers after a config write, keeping the
// cursor clamped to the new list.
func (m *MCPConfig) SetItems(items []MCPConfigItem) {
	m.items = slices.Clone(items)
	m.cursor = min(m.cursor, max(0, len(m.items)-1))
	m.pendingDelete = ""
}

// SetSupport updates the transports the agent accepts without closing the
// dialog (e.g. after a reconnect).
func (m *MCPConfig) SetSupport(support MCPConfigSupport) { m.support = support }

// HandleMsg implements Dialog.
func (m *MCPConfig) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.MouseMotionMsg:
		m.handleMouseMotion(msg)
		return nil
	case tea.MouseReleaseMsg:
		m.handleMouseRelease()
		return nil
	case tea.MouseClickMsg:
		return m.handleMouseClick(msg)
	case common.CoalescedWheelMsg:
		return m.handleWheel(msg)
	}

	switch m.mode {
	case mcpConfigList:
		keyMsg, ok := msg.(tea.KeyPressMsg)
		if !ok {
			return nil
		}
		return m.handleList(keyMsg)
	case mcpConfigForm:
		keyMsg, ok := msg.(tea.KeyPressMsg)
		if !ok {
			return nil
		}
		return m.handleForm(keyMsg)
	case mcpConfigInput:
		return m.handleInput(msg)
	default:
		return nil
	}
}

// HandlesHover implements [HoverDialog]. Every mode paints rows or buttons
// that respond to the pointer, so the terminal must report all motion.
func (*MCPConfig) HandlesHover() bool { return true }

func (m *MCPConfig) handleList(msg tea.KeyPressMsg) Action {
	switch {
	case key.Matches(msg, m.keyMap.Back):
		return ActionClose{}
	case key.Matches(msg, m.keyMap.Up):
		m.pendingDelete = ""
		m.cursor = max(0, m.cursor-1)
		m.offset = toggleVisibleOffset(m.cursor, m.offset, len(m.items), maxVisibleToggleRows)
	case key.Matches(msg, m.keyMap.Down):
		m.pendingDelete = ""
		m.cursor = min(len(m.items)-1, m.cursor+1)
		m.offset = toggleVisibleOffset(m.cursor, m.offset, len(m.items), maxVisibleToggleRows)
	case key.Matches(msg, m.keyMap.Add):
		m.pendingDelete = ""
		m.beginAdd()
	case key.Matches(msg, m.keyMap.Edit):
		m.pendingDelete = ""
		if m.cursor >= 0 && m.cursor < len(m.items) {
			m.beginEdit(m.items[m.cursor])
		}
	case key.Matches(msg, m.keyMap.Delete):
		return m.deleteSelected()
	case key.Matches(msg, m.keyMap.Toggle):
		return m.toggleSelected()
	default:
		m.pendingDelete = ""
	}
	return nil
}

// toggleSelected flips the disabled flag of the entry under the cursor. The
// space key and the Toggle button share it, so the list reflects the toggle
// optimistically in both.
func (m *MCPConfig) toggleSelected() Action {
	if m.cursor < 0 || m.cursor >= len(m.items) {
		return nil
	}
	item := &m.items[m.cursor]
	item.Disabled = !item.Disabled
	return ActionMCPConfigToggle{Name: item.Name, Disabled: item.Disabled}
}

// deleteSelected implements the two-step delete: the first press arms the
// selected name, the second removes it. The Delete button reuses it so a
// click and the "d" key cannot drift apart.
func (m *MCPConfig) deleteSelected() Action {
	if m.cursor < 0 || m.cursor >= len(m.items) {
		return nil
	}
	name := m.items[m.cursor].Name
	if m.pendingDelete != name {
		m.pendingDelete = name
		return nil
	}
	m.pendingDelete = ""
	return ActionMCPConfigDelete{Name: name}
}

// resetHover clears the pointer affordances after a mode change so a stale
// highlight cannot linger over the new screen.
func (m *MCPConfig) resetHover() {
	m.hoverRow = -1
	m.hoverField = -1
	m.hoverButton = mcpButtonNone
	m.scrollbarHovered = false
	m.scrollDragging = false
	m.scrollGrab = 0
}

// resetMouseClick forgets the pending double-click.
func (m *MCPConfig) resetMouseClick() {
	m.lastClickName = ""
	m.lastClickTime = time.Time{}
}

// handleMouseMotion updates hover targets and continues a captured scrollbar
// thumb drag. Hover never moves the selection.
func (m *MCPConfig) handleMouseMotion(msg tea.MouseMotionMsg) {
	if m.scrollDragging {
		first, _ := m.listWindow()
		target := m.scrollbar.OffsetForThumbTop(msg.Y - m.rowsArea.Min.Y - m.scrollGrab)
		if delta := target - first; delta != 0 {
			m.scrollBy(delta)
		}
		return
	}

	p := image.Pt(msg.X, msg.Y)
	m.hoverRow = -1
	m.hoverField = -1
	m.hoverButton = mcpButtonNone
	m.scrollbarHovered = false

	if kind := m.buttonAt(p); kind != mcpButtonNone {
		m.hoverButton = kind
		return
	}

	if m.mode == mcpConfigList {
		if bar := m.scrollbarRect(); !bar.Empty() && p.In(bar) {
			m.scrollbarHovered = true
			return
		}
		if row := m.rowAt(p); row >= 0 {
			m.hoverRow = m.rowsFirst + row
		}
		return
	}

	m.hoverField = m.fieldAt(p)
}

// handleMouseRelease ends a captured scrollbar thumb drag.
func (m *MCPConfig) handleMouseRelease() {
	m.scrollDragging = false
	m.scrollGrab = 0
}

// handleMouseClick dispatches a left click to the scrollbar, an action
// button, a server row or a form field, in that order. Anything else is
// swallowed: the dialog never closes on an outside click.
func (m *MCPConfig) handleMouseClick(msg tea.MouseClickMsg) Action {
	if msg.Button != tea.MouseLeft {
		m.resetMouseClick()
		return nil
	}
	p := image.Pt(msg.X, msg.Y)
	if m.mode == mcpConfigList && m.handleScrollbarClick(p) {
		m.resetMouseClick()
		return nil
	}
	if kind := m.buttonAt(p); kind != mcpButtonNone {
		m.resetMouseClick()
		return m.activateButton(kind)
	}
	switch m.mode {
	case mcpConfigList:
		return m.handleListClick(p)
	case mcpConfigForm, mcpConfigInput:
		return m.handleFormClick(p)
	default:
		return nil
	}
}

// handleListClick selects the row under the pointer; a second click on the
// same row opens the edit form, exactly like Enter on the selection.
func (m *MCPConfig) handleListClick(p image.Point) Action {
	row := m.rowAt(p)
	if row < 0 {
		m.resetMouseClick()
		return nil
	}
	index := m.rowsFirst + row
	if index < 0 || index >= len(m.items) {
		m.resetMouseClick()
		return nil
	}

	item := m.items[index]
	m.cursor = index
	m.pendingDelete = ""

	now := time.Now()
	if m.lastClickName == item.Name && now.Sub(m.lastClickTime) <= sessionDoubleClickThreshold {
		m.resetMouseClick()
		m.beginEdit(item)
		return nil
	}
	m.lastClickName = item.Name
	m.lastClickTime = now
	return nil
}

// handleFormClick focuses the clicked form row. A text row opens its input
// with the caret at the clicked column; the transport and disabled rows only
// take the keyboard selection, which Enter and the arrow keys already drive.
func (m *MCPConfig) handleFormClick(p image.Point) Action {
	index := m.fieldAt(p)
	if index < 0 {
		m.resetMouseClick()
		return nil
	}
	fields := m.fields()
	if index >= len(fields) {
		return nil
	}
	field := fields[index]

	// Clicking the row already being edited repositions the caret without
	// resetting the typed value.
	if m.mode == mcpConfigInput {
		if m.editingFor == field {
			m.setInputCursorAt(p.X)
			return nil
		}
		// Moving to another row commits the open input, exactly like
		// Enter. A validation failure keeps the field open so the error is
		// actionable instead of silently dropping the text.
		if err := m.applyInput(); err != nil {
			m.err = err.Error()
			return nil
		}
	}

	m.field = field
	m.err = ""
	if m.textField(field) {
		m.beginInput(field)
		m.setInputCursorAt(p.X)
		return nil
	}
	m.mode = mcpConfigForm
	m.hoverField = index
	return nil
}

// handleWheel scrolls the server list without moving the selection: what
// Enter edits must not change because the pointer scrolled past it. The
// dialog is modal, so the wheel acts like the other list dialogs.
func (m *MCPConfig) handleWheel(msg common.CoalescedWheelMsg) Action {
	if m.mode != mcpConfigList || msg.DeltaY == 0 {
		return nil
	}
	m.scrollBy(int(msg.DeltaY))
	return nil
}

// scrollBy moves the visible window by lines, clamped to the list bounds. It
// never touches the cursor.
func (m *MCPConfig) scrollBy(lines int) {
	if lines == 0 || len(m.items) == 0 {
		return
	}
	first, _ := m.listWindow()
	visible := min(maxVisibleToggleRows, len(m.items))
	next := max(0, min(first+lines, len(m.items)-visible))
	if next != first {
		m.offset = next
	}
}

// listWindow returns the visible item range [first, last). It is the one
// source of truth shared by painting and hit testing.
func (m *MCPConfig) listWindow() (first, last int) {
	if len(m.items) == 0 {
		return 0, 0
	}
	visible := min(maxVisibleToggleRows, len(m.items))
	first = max(0, min(m.offset, len(m.items)-visible))
	return first, first + visible
}

// scrollbarRect returns the painted scrollbar column, or the zero rectangle
// when the rows fit the viewport.
func (m *MCPConfig) scrollbarRect() image.Rectangle {
	if m.rowsArea.Empty() || !m.scrollbar.Visible() {
		return image.Rectangle{}
	}
	height := min(m.scrollbar.Height, m.rowsArea.Dy())
	return image.Rect(m.rowsArea.Max.X-1, m.rowsArea.Min.Y, m.rowsArea.Max.X, m.rowsArea.Min.Y+height)
}

// handleScrollbarClick consumes a click on the scrollbar: pressing the thumb
// starts a drag, pressing the track pages toward the pointer. A scrollbar
// click never selects the row beside it.
func (m *MCPConfig) handleScrollbarClick(p image.Point) bool {
	bar := m.scrollbarRect()
	if bar.Empty() || !p.In(bar) {
		return false
	}
	row := p.Y - bar.Min.Y
	if m.scrollbar.ThumbContains(row) {
		m.scrollDragging = true
		m.scrollGrab = row - m.scrollbar.ThumbTop
		return true
	}
	m.scrollDragging = false
	if direction := m.scrollbar.PageDirection(row); direction != 0 {
		m.scrollBy(direction * max(1, m.scrollbar.ViewportSize))
	}
	return true
}

// buttonKinds returns the action buttons for the current mode. Each one maps
// onto an existing key binding.
func (m *MCPConfig) buttonKinds() []mcpConfigButton {
	switch m.mode {
	case mcpConfigList:
		return []mcpConfigButton{mcpButtonAdd, mcpButtonToggle, mcpButtonDelete}
	case mcpConfigForm:
		return []mcpConfigButton{mcpButtonSave, mcpButtonCancel}
	default:
		return []mcpConfigButton{mcpButtonApply, mcpButtonCancel}
	}
}

// buttonLabel is the visible caption for an action button.
func (m *MCPConfig) buttonLabel(kind mcpConfigButton) string {
	switch kind {
	case mcpButtonAdd:
		return "add"
	case mcpButtonToggle:
		return "toggle"
	case mcpButtonDelete:
		return "delete"
	case mcpButtonSave:
		return "save"
	case mcpButtonApply:
		return "apply"
	case mcpButtonCancel:
		return "cancel"
	default:
		return ""
	}
}

// buttonViews renders the action buttons in the current mode.
func (m *MCPConfig) buttonViews() ([]string, []mcpConfigButton) {
	kinds := m.buttonKinds()
	views := make([]string, len(kinds))
	for i, kind := range kinds {
		views[i] = common.Button(m.com.Styles, common.ButtonOpts{
			Text:    m.buttonLabel(kind),
			Padding: 1,
			Hovered: kind == m.hoverButton,
		})
	}
	return views, kinds
}

// buttonAt returns the action button under a screen point, or
// [mcpButtonNone].
func (m *MCPConfig) buttonAt(p image.Point) mcpConfigButton {
	for _, hit := range m.buttons {
		if p.In(hit.rect) {
			return hit.kind
		}
	}
	return mcpButtonNone
}

// activateButton runs the same action as the matching key binding.
func (m *MCPConfig) activateButton(kind mcpConfigButton) Action {
	m.hoverButton = mcpButtonNone
	switch kind {
	case mcpButtonAdd:
		m.pendingDelete = ""
		m.beginAdd()
	case mcpButtonToggle:
		return m.toggleSelected()
	case mcpButtonDelete:
		return m.deleteSelected()
	case mcpButtonSave:
		return m.save()
	case mcpButtonApply:
		if err := m.applyInput(); err != nil {
			m.err = err.Error()
			return nil
		}
		m.mode = mcpConfigForm
		m.err = ""
	case mcpButtonCancel:
		switch m.mode {
		case mcpConfigInput:
			m.mode = mcpConfigForm
		case mcpConfigForm:
			m.mode = mcpConfigList
		}
		m.err = ""
	}
	return nil
}

// rowAt returns the visible server row under a screen point, or -1. It hits
// the rectangles published by the last Draw rather than re-deriving them.
func (m *MCPConfig) rowAt(p image.Point) int {
	for i, rect := range m.rowRects {
		if p.In(rect) {
			return i
		}
	}
	return -1
}

// fieldAt returns the index of the form row under a screen point, or -1.
func (m *MCPConfig) fieldAt(p image.Point) int {
	for i, rect := range m.fieldRects {
		if p.In(rect) {
			return i
		}
	}
	return -1
}

// textField reports whether a form row is edited through the text input.
func (*MCPConfig) textField(field mcpConfigField) bool {
	switch field {
	case mcpFieldName, mcpFieldCommand, mcpFieldArgs, mcpFieldEnv, mcpFieldURL, mcpFieldHeaders:
		return true
	default:
		return false
	}
}

// setInputCursorAt moves the editing caret to the display column under a
// click inside the value area of the current form row.
func (m *MCPConfig) setInputCursorAt(x int) {
	index := m.fieldIndex(m.fields())
	if index < 0 || index >= len(m.fieldRects) {
		return
	}
	valueX := m.fieldRects[index].Min.X + mcpFormValueOffset
	m.input.SetCursor(m.inputIndexAt(max(0, x-valueX)))
}

// inputIndexAt maps a display column inside the visible input value to a
// byte index usable by textinput.SetCursor. A horizontally shifted input
// only paints a window of the value, so the window's start is recovered from
// the rendered view before mapping the column.
func (m *MCPConfig) inputIndexAt(column int) int {
	if column <= 0 {
		return 0
	}
	value := m.input.Value()
	view := strings.TrimRight(ansi.Strip(m.input.View()), " ")
	start := 0
	if view != "" {
		if index := strings.Index(value, view); index >= 0 {
			start = index
		}
	}
	return start + textIndexAtColumn(view, column)
}

// textIndexAtColumn returns the byte offset of the character covering the
// display column, clamped to the end of s.
func textIndexAtColumn(s string, column int) int {
	width := 0
	for index, r := range s {
		w := ansi.StringWidth(string(r))
		if column < width+w {
			return index
		}
		width += w
	}
	return len(s)
}

func (m *MCPConfig) handleForm(msg tea.KeyPressMsg) Action {
	fields := m.fields()
	switch {
	case key.Matches(msg, m.keyMap.Back):
		m.mode = mcpConfigList
		m.err = ""
		m.resetHover()
		return nil
	case key.Matches(msg, m.keyMap.Up):
		m.field = fields[max(0, m.fieldIndex(fields)-1)]
	case key.Matches(msg, m.keyMap.Down):
		m.field = fields[min(len(fields)-1, m.fieldIndex(fields)+1)]
	case key.Matches(msg, m.keyMap.Save):
		return m.save()
	case key.Matches(msg, m.keyMap.Toggle):
		if m.field == mcpFieldDisabled {
			m.draft.Disabled = !m.draft.Disabled
		}
	case key.Matches(msg, m.keyMap.Edit):
		switch m.field {
		case mcpFieldDisabled:
			m.draft.Disabled = !m.draft.Disabled
		case mcpFieldTransport:
			m.cycleTransport(1)
		default:
			m.beginInput(m.field)
		}
	case msg.String() == "left" || msg.String() == "h":
		if m.field == mcpFieldTransport {
			m.cycleTransport(-1)
		}
	case msg.String() == "right" || msg.String() == "l":
		if m.field == mcpFieldTransport {
			m.cycleTransport(1)
		}
	}
	return nil
}

func (m *MCPConfig) handleInput(msg tea.Msg) Action {
	if keyMsg, ok := msg.(tea.KeyPressMsg); ok {
		switch {
		case key.Matches(keyMsg, m.keyMap.Back):
			m.mode = mcpConfigForm
			m.err = ""
			m.resetHover()
			return nil
		case key.Matches(keyMsg, m.keyMap.Confirm):
			if err := m.applyInput(); err != nil {
				m.err = err.Error()
				return nil
			}
			m.mode = mcpConfigForm
			m.err = ""
			return nil
		}
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	m.err = ""
	return ActionCmd{Cmd: cmd}
}

// beginAdd opens the form for a new stdio server, with the cursor already
// in the name field.
func (m *MCPConfig) beginAdd() {
	m.draft = MCPConfigDraft{Transport: string(mcpTransportStdio)}
	m.field = mcpFieldName
	m.mode = mcpConfigForm
	m.err = ""
	m.resetHover()
	m.beginInput(mcpFieldName)
}

// beginEdit copies one item into the form.
func (m *MCPConfig) beginEdit(item MCPConfigItem) {
	transport := item.Transport
	if transport == "" {
		transport = string(mcpTransportStdio)
	}
	m.draft = MCPConfigDraft{
		OriginalName: item.Name,
		Name:         item.Name,
		Transport:    transport,
		Command:      item.Command,
		Args:         slices.Clone(item.Args),
		Env:          maps.Clone(item.Env),
		URL:          item.URL,
		Headers:      maps.Clone(item.Headers),
		Disabled:     item.Disabled,
	}
	m.field = mcpFieldName
	m.mode = mcpConfigForm
	m.err = ""
	m.resetHover()
}

// beginInput opens the text field for one form row.
func (m *MCPConfig) beginInput(field mcpConfigField) {
	m.editingFor = field
	m.input.SetValue(m.fieldText(field))
	m.input.Placeholder = m.fieldPlaceholder(field)
	m.input.CursorEnd()
	m.input.Focus()
	m.mode = mcpConfigInput
	m.err = ""
	m.hoverButton = mcpButtonNone
	m.hoverField = -1
}

// cycleTransport moves the draft through the transports the agent accepts
// plus the ones it does not, so an existing http entry is never hidden.
func (m *MCPConfig) cycleTransport(delta int) {
	order := []string{
		string(mcpTransportStdio),
		string(mcpTransportHTTP),
		string(mcpTransportSSE),
	}
	idx := slices.Index(order, m.draft.Transport)
	if idx < 0 {
		idx = 0
	}
	idx = (idx + delta + len(order)) % len(order)
	m.draft.Transport = order[idx]
	// The field set changes with the transport; keep the cursor on transport.
	m.field = mcpFieldTransport
}

// save validates the form and emits the store write. It stays on the form
// when validation fails so the dialog can explain what is wrong.
func (m *MCPConfig) save() Action {
	name := strings.TrimSpace(m.draft.Name)
	if name == "" {
		m.err = "A server name is required."
		return nil
	}
	if strings.ContainsAny(name, " \t") {
		m.err = "The server name cannot contain spaces."
		return nil
	}
	for _, item := range m.items {
		if item.Name == name && item.Name != m.draft.OriginalName {
			m.err = fmt.Sprintf("A server named %q already exists.", name)
			return nil
		}
	}
	m.draft.Name = name
	m.draft.Command = strings.TrimSpace(m.draft.Command)
	m.draft.URL = strings.TrimSpace(m.draft.URL)
	m.mode = mcpConfigList
	m.err = ""
	m.resetHover()
	m.resetMouseClick()
	return ActionMCPConfigSave{Draft: m.draft}
}

// applyInput commits the text field back into the draft.
func (m *MCPConfig) applyInput() error {
	value := m.input.Value()
	switch m.editingFor {
	case mcpFieldName:
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("A server name is required.")
		}
		m.draft.Name = strings.TrimSpace(value)
	case mcpFieldCommand:
		m.draft.Command = strings.TrimSpace(value)
	case mcpFieldURL:
		m.draft.URL = strings.TrimSpace(value)
	case mcpFieldArgs:
		args, err := splitMCPArgs(value)
		if err != nil {
			return err
		}
		m.draft.Args = args
	case mcpFieldEnv:
		env, err := parseMCPPairs(value)
		if err != nil {
			return err
		}
		m.draft.Env = env
	case mcpFieldHeaders:
		headers, err := parseMCPPairs(value)
		if err != nil {
			return err
		}
		m.draft.Headers = headers
	}
	return nil
}

// fields returns the form rows for the draft's transport, in display order.
func (m *MCPConfig) fields() []mcpConfigField {
	fields := []mcpConfigField{mcpFieldName, mcpFieldTransport, mcpFieldDisabled}
	if m.isStdio() {
		return append(fields, mcpFieldCommand, mcpFieldArgs, mcpFieldEnv)
	}
	return append(fields, mcpFieldURL, mcpFieldHeaders)
}

func (m *MCPConfig) isStdio() bool {
	return m.draft.Transport == "" || m.draft.Transport == string(mcpTransportStdio)
}

func (m *MCPConfig) fieldIndex(fields []mcpConfigField) int {
	if idx := slices.Index(fields, m.field); idx >= 0 {
		return idx
	}
	return 0
}

func (m *MCPConfig) fieldText(field mcpConfigField) string {
	switch field {
	case mcpFieldName:
		return m.draft.Name
	case mcpFieldTransport:
		return m.draft.Transport
	case mcpFieldCommand:
		return m.draft.Command
	case mcpFieldArgs:
		return formatMCPArgs(m.draft.Args)
	case mcpFieldEnv:
		return formatMCPPairs(m.draft.Env)
	case mcpFieldURL:
		return m.draft.URL
	case mcpFieldHeaders:
		return formatMCPPairs(m.draft.Headers)
	default:
		return ""
	}
}

func (m *MCPConfig) fieldPlaceholder(field mcpConfigField) string {
	switch field {
	case mcpFieldName:
		return "server-name"
	case mcpFieldCommand:
		return "npx -y @modelcontextprotocol/server-name"
	case mcpFieldArgs:
		return `--flag "value with spaces"`
	case mcpFieldEnv:
		return "TOKEN=$TOKEN, DEBUG=1"
	case mcpFieldURL:
		return "https://example.com/mcp"
	case mcpFieldHeaders:
		return "Authorization=Bearer $TOKEN"
	default:
		return ""
	}
}

// formRows renders the edit form. While a text field is being edited the
// input replaces that row's value, so the rest of the form stays visible.
func (m *MCPConfig) formRows(innerWidth int) []string {
	t := m.com.Styles
	fields := m.fields()
	rows := make([]string, 0, len(fields))
	for index, field := range fields {
		label := field.String()
		value := m.fieldText(field)
		if m.mode == mcpConfigInput && m.editingFor == field {
			value = m.input.View()
		}
		if field == mcpFieldDisabled {
			value = "no"
			if m.draft.Disabled {
				value = "yes"
			}
		}
		marker := "  "
		if m.field == field && m.mode != mcpConfigInput {
			marker = "› "
		}
		row := marker + lipgloss.NewStyle().Width(mcpFormLabelWidth).Render(label) + value
		rowWidth := max(0, innerWidth-2)
		row = ansi.Truncate(row, rowWidth, "…")
		row = lipgloss.NewStyle().Width(rowWidth).Render(row)
		row = lipgloss.NewStyle().Padding(0, 1).Render(row)
		selected := m.field == field && m.mode != mcpConfigInput
		hovered := m.hoverField == index && m.mode != mcpConfigInput
		switch {
		case selected:
			// Render selected rows as plain text: embedded styling would
			// reset the selection background mid-line. The row already
			// carries its padding, so the style must not add its own.
			row = t.Dialog.SelectedItem.Padding(0).Render(ansi.Strip(row))
		case hovered:
			row = t.Dialog.HoveredItem.Padding(0).Render(ansi.Strip(row))
		}
		rows = append(rows, row)
	}
	return rows
}

// String returns the row label for a field.
func (f mcpConfigField) String() string {
	switch f {
	case mcpFieldName:
		return "Name"
	case mcpFieldTransport:
		return "Transport"
	case mcpFieldDisabled:
		return "Disabled"
	case mcpFieldCommand:
		return "Command"
	case mcpFieldArgs:
		return "Args"
	case mcpFieldEnv:
		return "Env"
	case mcpFieldURL:
		return "URL"
	case mcpFieldHeaders:
		return "Headers"
	default:
		return ""
	}
}

// listRows renders the server list. width is the final rendered row width:
// the caller subtracts the scrollbar column when one is painted. The warning
// for the selected entry is appended below the rows instead of widening the
// status column.
func (m *MCPConfig) listRows(width int) []string {
	if len(m.items) == 0 {
		return nil
	}
	first, last := m.listWindow()
	rowWidth := max(0, width-2)
	rows := make([]string, 0, last-first)
	for i := first; i < last; i++ {
		rows = append(rows, m.listRow(m.items[i], rowWidth, i == m.cursor, i == m.hoverRow))
	}
	return rows
}

func (m *MCPConfig) listRow(item MCPConfigItem, width int, selected, hovered bool) string {
	t := m.com.Styles
	marker := "  "
	if selected {
		marker = "› "
	}
	status := ""
	switch {
	case item.Disabled:
		status = "disabled"
	case item.Warning != "":
		status = "not sent"
	}

	target := item.Command
	if item.Transport == string(mcpTransportHTTP) || item.Transport == string(mcpTransportSSE) {
		target = item.URL
	}
	if target == "" {
		target = "—"
	}

	nameWidth := min(22, max(10, width/3))
	transportWidth := 6
	statusWidth := lipgloss.Width(status)
	name := ansi.Truncate(item.Name, nameWidth, "…")
	transport := ansi.Truncate(item.Transport, transportWidth, "…")
	valueWidth := max(1, width-2-nameWidth-transportWidth-statusWidth-3)
	target = ansi.Truncate(target, valueWidth, "…")

	row := fmt.Sprintf("%s%-*s %-*s %-*s", marker, nameWidth, name, transportWidth, transport, valueWidth, target)
	if status != "" {
		row += " " + status
	}
	// Pad the row to its full width before adding the padding: the
	// scrollbar must land on the last column the row block reserved.
	row = ansi.Truncate(row, width, "…")
	row = lipgloss.NewStyle().Width(width).Render(row)
	row = lipgloss.NewStyle().Padding(0, 1).Render(row)
	switch {
	case selected:
		// The row already carries its padding, so the style must not add
		// its own and push the row past the dialog frame.
		return t.Dialog.SelectedItem.Padding(0).Render(ansi.Strip(row))
	case hovered:
		return t.Dialog.HoveredItem.Padding(0).Render(ansi.Strip(row))
	default:
		return row
	}
}

// Draw implements Dialog.
func (m *MCPConfig) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := m.com.Styles
	border := t.Dialog.View.GetHorizontalBorderSize()
	m.width = max(0, min(mcpConfigDialogWidth, area.Dx()-border))
	innerWidth := m.width - t.Dialog.View.GetHorizontalFrameSize()

	// The form row prefixes every value with "› " and a fixed label
	// column, so the input must be narrower than a plain dialog input.
	m.input.SetWidth(max(0, innerWidth-1-2-mcpFormLabelWidth))

	rc := NewRenderContext(t, m.width)
	rc.Title = "MCP Servers"
	rc.AddPart(m.noteView(innerWidth))

	// body is the section above the action buttons. Its painted height
	// anchors the pointer geometry, so rows and fields are hit-tested where
	// they were drawn instead of through a second layout.
	var bodyView string
	rowCount := 0
	switch m.mode {
	case mcpConfigList:
		if len(m.items) == 0 {
			bodyView = t.Dialog.SecondaryText.Width(innerWidth).Padding(0, 1).
				Render("No MCP servers configured.")
			m.rowsArea = image.Rectangle{}
			m.rowRects = m.rowRects[:0]
			m.scrollbar = common.ScrollbarGeometry{}
			m.scrollbarHovered = false
			break
		}
		first, last := m.listWindow()
		rowCount = last - first
		// Height and viewport both span the visible rows; the offset is the
		// first item so thumb geometry maps back to the same rows.
		m.scrollbar = common.NewScrollbarGeometry(rowCount, len(m.items), rowCount, first)
		m.rowsFirst = first
		rowWidth := innerWidth
		if m.scrollbar.Visible() {
			rowWidth = max(0, innerWidth-scrollbarColumnWidth)
		}
		rows := m.listRows(rowWidth)
		parts := []string{joinToggleRows(t, rows, m.scrollbar, m.scrollbarHovered)}
		if item := m.selectedItem(); item != nil && item.Warning != "" {
			parts = append(parts, t.Dialog.SecondaryText.Width(innerWidth).Padding(0, 1).Render(item.Warning))
		}
		if m.pendingDelete != "" {
			parts = append(parts, t.Dialog.SecondaryText.Width(innerWidth).Padding(0, 1).
				Render(fmt.Sprintf("Press d again to delete %q.", m.pendingDelete)))
		}
		bodyView = strings.Join(parts, "\n")
	case mcpConfigForm, mcpConfigInput:
		m.rowsArea = image.Rectangle{}
		m.rowRects = m.rowRects[:0]
		m.scrollbar = common.ScrollbarGeometry{}
		m.scrollbarHovered = false
		parts := []string{lipgloss.JoinVertical(lipgloss.Left, m.formRows(innerWidth)...)}
		if note := m.draftNote(); note != "" {
			parts = append(parts, t.Dialog.SecondaryText.Width(innerWidth).Padding(0, 1).Render(note))
		}
		if m.err != "" {
			parts = append(parts, t.Dialog.TitleError.Width(innerWidth).Padding(0, 1).Render(m.err))
		}
		bodyView = strings.Join(parts, "\n")
	}
	rc.AddPart(bodyView)

	buttonViews, buttonKinds := m.buttonViews()
	buttonView := strings.Join(buttonViews, mcpConfigButtonGap)
	rc.AddPart(buttonView)

	rc.Help = renderDialogHelp(t, &m.help, m, innerWidth)

	view := rc.Render()

	// The buttons sit directly above the help line, so the shared
	// bottom-anchored helper gives their painted rectangle. Everything
	// above them is placed from that anchor and the body height.
	buttonsArea := dialogListArea(area, view, buttonView, rc.Help, rc.ViewStyle,
		lipgloss.NewStyle(), innerWidth, lipgloss.Height(buttonView))
	m.layoutButtons(buttonViews, buttonKinds, buttonsArea)
	m.layoutBody(area, buttonsArea, bodyView, rowCount, innerWidth)

	cur := m.Cursor()
	if cur != nil {
		DrawCenterCursor(scr, area, view, cur)
	} else {
		DrawCenter(scr, area, view)
	}
	return cur
}

// layoutButtons records each painted button's screen rectangle.
func (m *MCPConfig) layoutButtons(views []string, kinds []mcpConfigButton, area image.Rectangle) {
	m.buttons = m.buttons[:0]
	if area.Empty() {
		return
	}
	x, y := area.Min.X+1, area.Min.Y
	for i, view := range views {
		width := lipgloss.Width(view)
		m.buttons = append(m.buttons, mcpConfigButtonHit{
			kind: kinds[i],
			rect: image.Rect(x, y, x+width, y+1),
		})
		x += width + lipgloss.Width(mcpConfigButtonGap)
	}
}

// layoutBody records the screen rectangles of the list rows or form fields
// from the painted body block directly above the buttons.
func (m *MCPConfig) layoutBody(area, buttonsArea image.Rectangle, bodyView string, rowCount, innerWidth int) {
	if buttonsArea.Empty() || bodyView == "" {
		m.rowsArea = image.Rectangle{}
		m.rowRects = m.rowRects[:0]
		m.fieldRects = m.fieldRects[:0]
		return
	}
	bodyTop := buttonsArea.Min.Y - lipgloss.Height(bodyView)
	x := buttonsArea.Min.X

	switch m.mode {
	case mcpConfigList:
		if rowCount == 0 {
			m.rowsArea = image.Rectangle{}
			m.rowRects = m.rowRects[:0]
			return
		}
		// joinToggleRows paints one blank spacer line above the rows.
		top := bodyTop + 1
		m.rowRects = m.rowRects[:0]
		for i := 0; i < rowCount; i++ {
			y := top + i
			m.rowRects = append(m.rowRects, image.Rect(x, y, x+innerWidth, y+1))
		}
		m.rowsArea = image.Rect(x, top, x+innerWidth, top+rowCount).Intersect(area)
	case mcpConfigForm, mcpConfigInput:
		fields := m.fields()
		m.fieldRects = m.fieldRects[:0]
		for i := range fields {
			y := bodyTop + i
			if y < area.Min.Y || y >= area.Max.Y {
				// Keep the slice aligned with fields(), but make the
				// off-screen row unhittable.
				m.fieldRects = append(m.fieldRects, image.Rectangle{})
				continue
			}
			m.fieldRects = append(m.fieldRects, image.Rect(x, y, x+innerWidth, y+1))
		}
	}
}

// selectedItem returns the entry under the cursor, or nil when the list is
// empty.
func (m *MCPConfig) selectedItem() *MCPConfigItem {
	if m.cursor < 0 || m.cursor >= len(m.items) {
		return nil
	}
	return &m.items[m.cursor]
}

// draftNote explains anything about the current draft the agent will not
// accept, so the form never implies a server will be sent when it will not.
func (m *MCPConfig) draftNote() string {
	switch m.draft.Transport {
	case string(mcpTransportHTTP):
		if !m.support.HTTP {
			return "The agent does not support http transport; this server will not be sent."
		}
	case string(mcpTransportSSE):
		if !m.support.SSE {
			return "The agent does not support sse transport; this server will not be sent."
		}
	}
	return ""
}

// Cursor returns the text cursor while a form field is being edited. The
// input sits inside a labelled form row rather than the usual
// input-under-title layout, so the offset is computed from the actual row
// position instead of InputCursor's fixed layout.
func (m *MCPConfig) Cursor() *tea.Cursor {
	if m.mode != mcpConfigInput {
		return nil
	}
	cur := m.input.Cursor()
	if cur == nil {
		return nil
	}
	t := m.com.Styles
	view := t.Dialog.View
	cur.X += view.GetBorderLeftSize() + view.GetPaddingLeft() + view.GetMarginLeft() +
		mcpFormValueOffset + lipgloss.Width(m.input.Prompt)
	innerWidth := m.width - view.GetHorizontalFrameSize()
	cur.Y += view.GetBorderTopSize() + view.GetPaddingTop() + view.GetMarginTop() +
		t.Dialog.Title.GetVerticalFrameSize() + 1 /* title */ +
		lipgloss.Height(m.noteView(innerWidth)) +
		m.fieldIndex(m.fields())
	return cur
}

// noteView renders the always-visible "new sessions" notice.
func (m *MCPConfig) noteView(innerWidth int) string {
	return m.com.Styles.Dialog.SecondaryText.Width(innerWidth).Padding(0, 1).Render(mcpConfigNote)
}

// ShortHelp implements help.KeyMap.
func (m *MCPConfig) ShortHelp() []key.Binding {
	switch m.mode {
	case mcpConfigList:
		return []key.Binding{m.keyMap.Up, m.keyMap.Down, m.keyMap.Edit, m.keyMap.Add, m.keyMap.Toggle, m.keyMap.Delete, CloseKey}
	case mcpConfigForm:
		return []key.Binding{m.keyMap.Up, m.keyMap.Down, m.keyMap.Edit, m.keyMap.Save, m.keyMap.Back}
	default:
		return []key.Binding{m.keyMap.Confirm, m.keyMap.Back}
	}
}

// FullHelp implements help.KeyMap.
func (m *MCPConfig) FullHelp() [][]key.Binding { return [][]key.Binding{m.ShortHelp()} }

// splitMCPArgs splits a command-line argument string. Single and double
// quotes group words, and a backslash escapes the next character, so
// arguments containing spaces survive the round trip.
func splitMCPArgs(value string) ([]string, error) {
	var args []string
	var current strings.Builder
	var quote rune
	escaped := false
	inWord := false
	for _, r := range value {
		switch {
		case escaped:
			current.WriteRune(r)
			escaped = false
			inWord = true
		case r == '\\':
			escaped = true
			inWord = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				current.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
			inWord = true
		case r == ' ' || r == '\t' || r == '\n':
			if inWord {
				args = append(args, current.String())
				current.Reset()
				inWord = false
			}
		default:
			current.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("Unclosed quote in args.")
	}
	if escaped {
		return nil, fmt.Errorf("Trailing backslash in args.")
	}
	if inWord {
		args = append(args, current.String())
	}
	return args, nil
}

// formatMCPArgs renders args so splitMCPArgs reads them back unchanged.
func formatMCPArgs(args []string) string {
	parts := make([]string, 0, len(args))
	for _, arg := range args {
		if arg == "" || strings.ContainsAny(arg, " \t\n\"'\\") {
			arg = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(arg) + `"`
		}
		parts = append(parts, arg)
	}
	return strings.Join(parts, " ")
}

// parseMCPPairs parses "KEY=value, KEY2=value2" into a map. Values may
// contain '=' (only the first one separates); commas always separate pairs.
func parseMCPPairs(value string) (map[string]string, error) {
	out := make(map[string]string)
	for _, pair := range strings.Split(value, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		name, val, ok := strings.Cut(pair, "=")
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			return nil, fmt.Errorf("Want KEY=value pairs, got %q.", pair)
		}
		if strings.ContainsAny(name, " \t") {
			return nil, fmt.Errorf("Invalid key %q.", name)
		}
		out[name] = strings.TrimSpace(val)
	}
	return out, nil
}

// formatMCPPairs renders pairs sorted by key so the form is deterministic.
func formatMCPPairs(pairs map[string]string) string {
	if len(pairs) == 0 {
		return ""
	}
	keys := make([]string, 0, len(pairs))
	for k := range pairs {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+pairs[k])
	}
	return strings.Join(parts, ", ")
}
