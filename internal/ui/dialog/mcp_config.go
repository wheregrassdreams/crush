package dialog

import (
	"fmt"
	"maps"
	"slices"
	"strings"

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

	keyMap struct {
		Up, Down, Edit, Add, Delete, Toggle, Save, Confirm, Back key.Binding
	}
}

var _ Dialog = (*MCPConfig)(nil)

// NewMCPConfig creates the session-config editor over the given servers.
func NewMCPConfig(com *common.Common, items []MCPConfigItem, support MCPConfigSupport) *MCPConfig {
	m := &MCPConfig{
		com:     com,
		items:   slices.Clone(items),
		support: support,
	}
	m.help = help.New()
	m.help.Styles = com.Styles.DialogHelpStyles()

	m.input = textinput.New()
	m.input.SetVirtualCursor(false)
	m.input.SetStyles(com.Styles.TextInput)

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
	case key.Matches(msg, m.keyMap.Toggle):
		if m.cursor < 0 || m.cursor >= len(m.items) {
			return nil
		}
		item := &m.items[m.cursor]
		item.Disabled = !item.Disabled
		return ActionMCPConfigToggle{Name: item.Name, Disabled: item.Disabled}
	default:
		m.pendingDelete = ""
	}
	return nil
}

func (m *MCPConfig) handleForm(msg tea.KeyPressMsg) Action {
	fields := m.fields()
	switch {
	case key.Matches(msg, m.keyMap.Back):
		m.mode = mcpConfigList
		m.err = ""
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
	labelWidth := 11
	rows := make([]string, 0, len(m.fields()))
	for _, field := range m.fields() {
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
		row := marker + lipgloss.NewStyle().Width(labelWidth).Render(label) + value
		row = ansi.Truncate(row, max(0, innerWidth-2), "…")
		row = lipgloss.NewStyle().Padding(0, 1).Render(row)
		if m.field == field && m.mode != mcpConfigInput {
			// Render selected rows as plain text: embedded styling would
			// reset the selection background mid-line.
			plain := ansi.Strip(row)
			row = t.Dialog.SelectedItem.Render(plain)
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

// listRows renders the server list. The warning for the selected entry is
// appended below the rows instead of widening the status column.
func (m *MCPConfig) listRows(innerWidth int) []string {
	if len(m.items) == 0 {
		return nil
	}
	visible := min(maxVisibleToggleRows, len(m.items))
	first := max(0, min(m.offset, len(m.items)-visible))
	last := min(len(m.items), first+visible)
	rowWidth := max(0, innerWidth-2)
	rows := make([]string, 0, visible)
	for i := first; i < last; i++ {
		rows = append(rows, m.listRow(m.items[i], rowWidth, i == m.cursor))
	}
	return rows
}

func (m *MCPConfig) listRow(item MCPConfigItem, width int, selected bool) string {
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
	row = ansi.Truncate(row, width, "…")
	row = lipgloss.NewStyle().Padding(0, 1).Render(row)
	if selected {
		return t.Dialog.SelectedItem.Render(ansi.Strip(row))
	}
	return row
}

// Draw implements Dialog.
func (m *MCPConfig) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := m.com.Styles
	border := t.Dialog.View.GetHorizontalBorderSize()
	m.width = max(0, min(mcpConfigDialogWidth, area.Dx()-border))
	innerWidth := m.width - t.Dialog.View.GetHorizontalFrameSize()

	// The form row prefixes every value with "› " + an 11-column label,
	// so the input must be narrower than a plain dialog input.
	m.input.SetWidth(max(0, innerWidth-1-2-11))

	rc := NewRenderContext(t, m.width)
	rc.Title = "MCP Servers"
	rc.AddPart(m.noteView(innerWidth))

	switch m.mode {
	case mcpConfigList:
		if len(m.items) == 0 {
			rc.AddPart(t.Dialog.SecondaryText.Width(innerWidth).Padding(0, 1).
				Render("No MCP servers configured."))
			break
		}
		rows := m.listRows(innerWidth)
		rc.AddPart(joinToggleRows(t, rows, len(m.items), min(maxVisibleToggleRows, len(m.items)), max(0, min(m.offset, max(0, len(m.items)-maxVisibleToggleRows)))))
		if item := m.selectedItem(); item != nil && item.Warning != "" {
			rc.AddPart(t.Dialog.SecondaryText.Width(innerWidth).Padding(0, 1).Render(item.Warning))
		}
		if m.pendingDelete != "" {
			rc.AddPart(t.Dialog.SecondaryText.Width(innerWidth).Padding(0, 1).
				Render(fmt.Sprintf("Press d again to delete %q.", m.pendingDelete)))
		}
	case mcpConfigForm, mcpConfigInput:
		rc.AddPart(lipgloss.JoinVertical(lipgloss.Left, m.formRows(innerWidth)...))
		if note := m.draftNote(); note != "" {
			rc.AddPart(t.Dialog.SecondaryText.Width(innerWidth).Padding(0, 1).Render(note))
		}
		if m.err != "" {
			rc.AddPart(t.Dialog.TitleError.Width(innerWidth).Padding(0, 1).Render(m.err))
		}
	}

	rc.Help = renderDialogHelp(t, &m.help, m, innerWidth)

	view := rc.Render()
	cur := m.Cursor()
	if cur != nil {
		DrawCenterCursor(scr, area, view, cur)
	} else {
		DrawCenter(scr, area, view)
	}
	return cur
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
		1 /* row padding */ + 2 /* marker */ + 11 /* label */ + lipgloss.Width(m.input.Prompt)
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
