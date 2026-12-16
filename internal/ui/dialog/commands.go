package dialog

import (
	"image"
	"os"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/commands"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
)

// CommandsID is the identifier for the commands dialog.
const CommandsID = "commands"

// CommandType represents the type of commands being displayed.
type CommandType uint

// String returns the string representation of the CommandType.
func (c CommandType) String() string { return []string{"System", "User"}[c] }

const (
	sidebarCompactModeBreakpoint = 120
)

const (
	SystemCommands CommandType = iota
	UserCommands
)

// Commands represents a dialog that shows available commands.

type Commands struct {
	com    *common.Common
	keyMap struct {
		Select,
		UpDown,
		Next,
		Previous,
		Tab,
		ShiftTab,
		Close key.Binding
	}

	sessionID  string
	hasSession bool
	hasTodos   bool
	hasQueue   bool
	// transparent is whether the background color is off on screen,
	// which a host theme can make differ from the config.
	transparent bool
	selected    CommandType

	spinner spinner.Model
	loading bool

	help  help.Model
	input textinput.Model
	list  *list.FilterableList
	// listArea is the list's screen rectangle, refreshed on every Draw so
	// pointer motion can be mapped back to a row.
	listArea image.Rectangle
	// scrollbar is the interactive scrollbar painted beside the list.
	scrollbar ListRegion

	windowWidth int

	customCommands []commands.CustomCommand
	// agentCommands are the slash commands the connected agent advertises
	// for the session shown here.
	agentCommands []workspace.AgentCommand
	// skillPrefix is the flavor's command prefix for skills, empty when
	// the flavor has none. It only changes display; insertion always
	// uses the advertised name.
	skillPrefix string
}

var _ Dialog = (*Commands)(nil)

// NewCommands creates a new commands dialog. transparent is whether the
// background color is currently off on screen.
func NewCommands(com *common.Common, sessionID string, hasSession, hasTodos, hasQueue, transparent bool, customCommands []commands.CustomCommand) (*Commands, error) {
	var agentCommands []workspace.AgentCommand
	var skillPrefix string
	if host, ok := com.Workspace.(workspace.CommandHost); ok {
		agentCommands = host.Commands(sessionID)
	}
	if flavor, ok := com.Workspace.(workspace.AgentFlavorHost); ok {
		skillPrefix = flavor.AgentSkillPrefix()
	}
	c := &Commands{
		com:            com,
		selected:       SystemCommands,
		sessionID:      sessionID,
		hasSession:     hasSession,
		hasTodos:       hasTodos,
		hasQueue:       hasQueue,
		transparent:    transparent,
		customCommands: customCommands,
		agentCommands:  agentCommands,
		skillPrefix:    skillPrefix,
	}

	help := help.New()
	help.Styles = com.Styles.DialogHelpStyles()

	c.help = help

	c.list = list.NewFilterableList()
	c.list.Focus()
	c.list.SetSelected(0)

	c.input = textinput.New()
	c.input.SetVirtualCursor(false)
	c.input.Placeholder = "Type to filter"
	c.input.SetStyles(com.Styles.TextInput)
	c.input.Focus()

	c.keyMap.Select = key.NewBinding(
		key.WithKeys("enter", "ctrl+y"),
		key.WithHelp("enter", "confirm"),
	)
	c.keyMap.UpDown = key.NewBinding(
		key.WithKeys("up", "down"),
		key.WithHelp("↑/↓", "choose"),
	)
	c.keyMap.Next = key.NewBinding(
		key.WithKeys("down", "ctrl+n"),
		key.WithHelp("↓", "next item"),
	)
	c.keyMap.Previous = key.NewBinding(
		key.WithKeys("up", "ctrl+p"),
		key.WithHelp("↑", "previous item"),
	)
	c.keyMap.Tab = key.NewBinding(
		key.WithKeys("tab"),
		key.WithHelp("tab", "switch selection"),
	)
	c.keyMap.ShiftTab = key.NewBinding(
		key.WithKeys("shift+tab"),
		key.WithHelp("shift+tab", "switch selection prev"),
	)
	closeKey := CloseKey
	closeKey.SetHelp("esc", "cancel")
	c.keyMap.Close = closeKey

	// Set initial commands
	c.setCommandItems(c.selected)

	s := spinner.New()
	s.Spinner = spinner.Dot
	s.Style = com.Styles.Dialog.Spinner
	c.spinner = s

	return c, nil
}

// ID implements Dialog.
func (c *Commands) ID() string {
	return CommandsID
}

// HandleMsg implements [Dialog].
func (c *Commands) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if c.loading {
			var cmd tea.Cmd
			c.spinner, cmd = c.spinner.Update(msg)
			return ActionCmd{Cmd: cmd}
		}
	case tea.MouseMotionMsg:
		c.scrollbar.HandleMotion(c.list.List, c.listArea, msg)
	case tea.MouseReleaseMsg:
		c.scrollbar.HandleRelease()
	case common.CoalescedWheelMsg:
		// The palette can outgrow its viewport (agent commands plus the
		// client set), so the wheel scrolls the list instead of the
		// selection: a wheel tick should not move what Enter will run.
		// The input filter turns raw wheel samples into CoalescedWheelMsg,
		// so this is the message that arrives at runtime. The palette is
		// modal, so the wheel acts on it wherever the pointer is.
		if msg.DeltaY != 0 {
			c.list.ScrollBy(common.WheelLines(msg.DeltaY))
		}
	case tea.MouseClickMsg:
		if c.scrollbar.HandleClick(c.list.List, c.listArea, msg) {
			return nil
		}
		return clickListItem(c.list.List, c.listArea, msg, func(int) Action {
			return c.activateSelected()
		})
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, c.keyMap.Close):
			return ActionClose{}
		case key.Matches(msg, c.keyMap.Previous):
			c.moveSelection(-1)
		case key.Matches(msg, c.keyMap.Next):
			c.moveSelection(1)
		case key.Matches(msg, c.keyMap.Select):
			return c.activateSelected()
		case key.Matches(msg, c.keyMap.Tab):
			if len(c.customCommands) > 0 {
				c.selected = c.nextCommandType()
				c.setCommandItems(c.selected)
			}
		case key.Matches(msg, c.keyMap.ShiftTab):
			if len(c.customCommands) > 0 {
				c.selected = c.previousCommandType()
				c.setCommandItems(c.selected)
			}
		default:
			var cmd tea.Cmd
			for _, item := range c.list.FilteredItems() {
				if item, ok := item.(*CommandItem); ok && item != nil {
					if msg.String() == item.Shortcut() {
						return item.Action()
					}
				}
			}
			prevValue := c.input.Value()
			c.input, cmd = c.input.Update(msg)
			value := c.input.Value()
			if value != prevValue {
				c.list.SetFilter(value)
				c.list.ScrollToTop()
				c.selectFirstMatching(value)
			}
			return ActionCmd{cmd}
		}
	}
	return nil
}

// moveSelection moves the cursor by step rows, wrapping at the ends, and
// skips non-actionable rows such as section headings and hints.
func (c *Commands) moveSelection(step int) {
	items := c.list.FilteredItems()
	if len(items) == 0 {
		return
	}
	c.list.Focus()
	idx := c.list.Selected()
	for range len(items) {
		if step > 0 {
			if idx >= len(items)-1 {
				idx = 0
			} else {
				idx++
			}
		} else {
			if idx <= 0 {
				idx = len(items) - 1
			} else {
				idx--
			}
		}
		if _, ok := items[idx].(*CommandItem); ok {
			break
		}
	}
	c.list.SetSelected(idx)
	c.list.ScrollToSelected()
}

// selectFirstActionable selects the first row Enter can activate, skipping a
// section heading at the top of the list.
func (c *Commands) selectFirstActionable() {
	for idx, item := range c.list.FilteredItems() {
		if _, ok := item.(*CommandItem); ok {
			c.list.SetSelected(idx)
			return
		}
	}
	c.list.SetSelected(0)
}

// selectFirstMatching selects the first actionable row whose alias or title
// exactly matches the typed query, falling back to the first actionable row.
// Exact alias preference keeps native entries discoverable by their slash or
// plain name even when another fuzzy match ranks ahead.
func (c *Commands) selectFirstMatching(query string) {
	query = strings.ToLower(strings.TrimSpace(query))
	if query != "" {
		for idx, item := range c.list.FilteredItems() {
			item, ok := item.(*CommandItem)
			if !ok || item == nil {
				continue
			}
			title := strings.TrimSpace(item.title)
			if item.matchesAlias(query) ||
				strings.EqualFold(title, query) ||
				strings.EqualFold("/"+title, query) {
				c.list.SetSelected(idx)
				return
			}
		}
	}
	c.selectFirstActionable()
}

// activateSelected runs the action of the selected command, the same action
// Enter performs. Clicks reuse it after selecting the clicked row.
func (c *Commands) activateSelected() Action {
	selectedItem := c.list.SelectedItem()
	if selectedItem == nil {
		return nil
	}
	item, ok := selectedItem.(*CommandItem)
	if !ok || item == nil {
		return nil
	}
	return item.Action()
}

// InitialCmd implements the optional initial-command hook. The palette has
// nothing to warm up: every item is built from in-memory config.
func (c *Commands) InitialCmd() tea.Cmd { return nil }

// Cursor returns the cursor position relative to the dialog.
func (c *Commands) Cursor() *tea.Cursor {
	return InputCursor(c.com.Styles, c.input.Cursor())
}

// commandsRadioView generates the command type selector radio buttons.
func commandsRadioView(sty *styles.Styles, selected CommandType, hasUserCmds bool) string {
	if !hasUserCmds {
		return ""
	}

	selectedFn := func(t CommandType) string {
		if t == selected {
			return sty.Radio.On.Padding(0, 1).Render() + sty.Radio.Label.Render(t.String())
		}
		return sty.Radio.Off.Padding(0, 1).Render() + sty.Radio.Label.Render(t.String())
	}

	parts := []string{
		selectedFn(SystemCommands),
	}

	if hasUserCmds {
		parts = append(parts, selectedFn(UserCommands))
	}

	return strings.Join(parts, " ")
}

// Draw implements [Dialog].
func (c *Commands) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := c.com.Styles
	width := max(0, min(defaultDialogMaxWidth, area.Dx()-t.Dialog.View.GetHorizontalBorderSize()))
	height := max(0, min(defaultDialogHeight, area.Dy()-t.Dialog.View.GetVerticalBorderSize()))
	if area.Dx() != c.windowWidth && c.selected == SystemCommands {
		c.windowWidth = area.Dx()
		// since some items in the list depend on width (e.g. toggle sidebar command),
		// we need to reset the command items when width changes
		c.setCommandItems(c.selected)
	}

	innerWidth := width - c.com.Styles.Dialog.View.GetHorizontalFrameSize()

	c.input.SetWidth(dialogInputTextWidth(t, c.input, innerWidth))

	listHeight, listTotalHeight, listWidth := sizeDialogList(t, c.list, innerWidth, height)

	// Hide the shortcut hints uniformly when the widest would crowd names.
	applyInfoColumnVisibility(c.list.FilteredItems(), listWidth, commandInfoMaxPercent)

	rc := NewRenderContext(t, width)
	rc.Title = "Commands"
	rc.TitleInfo = commandsRadioView(t, c.selected, len(c.customCommands) > 0)
	inputView := t.Dialog.InputPrompt.Render(c.input.View())
	rc.AddPart(inputView)
	listView := t.Dialog.List.Height(c.list.Height()).Render(c.list.Render())
	listView = c.scrollbar.JoinScrollbar(t, listView, listHeight, listTotalHeight, listHeight, c.list.Offset())
	rc.AddPart(listView)
	rc.Help = renderDialogHelp(t, &c.help, c, innerWidth)

	if c.loading {
		rc.Help = t.Dialog.HelpView.Width(innerWidth).Render(c.spinner.View() + " Generating Prompt...")
	}

	view := rc.Render()

	c.listArea = dialogListArea(area, view, listView, rc.Help, rc.ViewStyle, t.Dialog.List, innerWidth, c.list.Height())

	cur := c.Cursor()
	DrawCenterCursor(scr, area, view, cur)
	return cur
}

// HandlesHover implements [HoverDialog].
func (c *Commands) HandlesHover() bool {
	return hasHoverableItem(c.list.List)
}

// ShortHelp implements [help.KeyMap].
func (c *Commands) ShortHelp() []key.Binding {
	return []key.Binding{
		c.keyMap.Tab,
		c.keyMap.UpDown,
		c.keyMap.Select,
		c.keyMap.Close,
	}
}

// FullHelp implements [help.KeyMap].
func (c *Commands) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{c.keyMap.Select, c.keyMap.Next, c.keyMap.Previous, c.keyMap.Tab},
		{c.keyMap.Close},
	}
}

// nextCommandType returns the next command type in the cycle.
func (c *Commands) nextCommandType() CommandType {
	if c.selected == SystemCommands && len(c.customCommands) > 0 {
		return UserCommands
	}
	return SystemCommands
}

// previousCommandType returns the previous command type in the cycle.
func (c *Commands) previousCommandType() CommandType {
	if c.selected == UserCommands {
		return SystemCommands
	}
	return SystemCommands
}

// setCommandItems sets the command items based on the specified command type.
func (c *Commands) setCommandItems(commandType CommandType) {
	c.selected = commandType

	commandItems := []list.FilterableItem{}
	switch c.selected {
	case SystemCommands:
		for _, cmd := range c.defaultCommands() {
			commandItems = append(commandItems, cmd)
		}
	case UserCommands:
		for _, cmd := range c.customCommands {
			action := ActionRunCustomCommand{
				Content:   cmd.Content,
				Arguments: cmd.Arguments,
			}
			commandItems = append(commandItems, NewCommandItem(c.com.Styles, "custom_"+cmd.ID, cmd.Name, "", action))
		}
	}

	c.list.SetItems(commandItems...)
	c.list.SetFilter("")
	c.list.ScrollToTop()
	c.selectFirstActionable()
	c.input.SetValue("")
}

// defaultCommands returns the list of default system commands.
func (c *Commands) defaultCommands() []ListItem {
	// Agent-advertised commands lead the palette: typing "/" opens it, so the
	// commands the connected agent actually serves are the first thing on
	// screen. The headings only appear when there is an agent group to
	// separate: before the agent advertises anything, an empty "Agent
	// Commands" heading and an explanatory hint are just noise.
	commands := []ListItem{}
	resolved := c.resolveNativizedCommands()
	if agentItems := c.agentCommandItems(resolved); len(agentItems) > 0 {
		commands = append(commands, NewCommandSectionItem(c.com.Styles, "section_agent", "Agent Commands"))
		for _, item := range agentItems {
			commands = append(commands, item)
		}
		commands = append(commands, NewCommandSectionItem(c.com.Styles, "section_client", "Client Commands"))
	}

	// Plan mode is one canonical entry: when the sideband DSH plan feature is
	// available, the native entry covers it and the /plan Agent Commands row is
	// absorbed into it (typed /plan still executes through commands.execute).
	// Without the native capability the palette keeps the agent's /plan slash
	// row unchanged.
	if c.hasSession && c.nativePlanModeAvailable() {
		item := NewCommandItem(c.com.Styles, "plan_mode", "Plan Mode", "shift+tab", ActionTogglePlanMode{})
		commands = append(commands, c.applyNativizedMetadata(item, nativizedCapabilityPlan, resolved,
			[]string{"plan", "planning"}, "Enter or leave plan mode"))
	}
	// Recap and side question are generic native features: they appear only
	// when the active sideband connection negotiated the feature and a
	// session is open, never as agent slash rows.
	if c.hasSession && c.nativeRecapAvailable() {
		commands = append(commands, NewCommandItem(c.com.Styles, "recap_session", "Recap Session", "", ActionRecapSession{}).
			WithAliases("recap", "summary", "catch up").
			WithDescription("Summarize this session so far"))
	}
	if c.hasSession && c.nativeSideQuestionAvailable() {
		commands = append(commands, NewCommandItem(c.com.Styles, "side_question", "Side Question…", "", ActionSideQuestion{}).
			WithAliases("btw", "side question", "ask").
			WithDescription("Ask a side question (BTW) without interrupting the main task"))
	}

	commands = append(commands,
		NewCommandItem(c.com.Styles, "new_session", "New Session", "ctrl+shift+n", ActionNewSession{}).WithAliases("clear", "new", "reset"),
		NewCommandItem(c.com.Styles, "switch_session", "Sessions", "ctrl+s", ActionOpenDialog{SessionsID}),
		NewCommandItem(c.com.Styles, "switch_model", "Switch Model", "ctrl+l", ActionOpenDialog{ModelsID}),
		NewCommandItem(c.com.Styles, "reasoning_effort", "Reasoning Effort", "", ActionOpenReasoningEffort{}).WithAliases("effort", "thinking", "reasoning"),
	)
	permissionAliases := []string{"permission", "permissions", "mode", "yolo"}
	if !c.sidebandPermissionPresetsAvailable() {
		// Local mode picking still offers Sysadmin; with sideband presets the
		// picker is canonical and full access is one preset, not a second
		// local mode.
		permissionAliases = append(permissionAliases, "sysadmin")
	}
	commands = append(commands, c.applyNativizedMetadata(
		NewCommandItem(c.com.Styles, "permission", "Permission", "", ActionOpenDialog{DialogID: PermissionModeID}),
		nativizedCapabilityPermission, resolved, permissionAliases, "",
	))

	commands = append(commands,
		NewCommandItem(c.com.Styles, "mcp_config", "MCP Servers", "", ActionOpenDialog{DialogID: MCPConfigID}),
		// Client-side commands over the ACP session the agent owns.
		NewCommandItem(c.com.Styles, "copy_last_response", "Copy Last Response", "", ActionCopyLastResponse{}).WithAliases("copy"),
		NewCommandItem(c.com.Styles, "export_transcript", "Export Transcript", "", ActionExportTranscript{}).WithAliases("export"),
		NewCommandItem(c.com.Styles, "session_status", "Session Status", "", ActionShowSessionStatus{}).WithAliases("status"),
		NewCommandItem(c.com.Styles, "token_usage", "Token Usage", "", ActionShowUsage{}).WithAliases("usage", "cost", "tokens"),
		NewCommandItem(c.com.Styles, "attach_image", "Attach Image…", "", ActionAttachImage{}).WithAliases("image"),
		NewCommandItem(c.com.Styles, "rename_session", "Rename Session", "", ActionOpenRenameSession{}).WithAliases("rename"),
		// Forking is an ACP session capability. The entry stays visible even
		// when the connected agent does not advertise it, so activating it
		// can explain why the command is unavailable instead of hiding the
		// feature behind an unexplained absence.
		NewCommandItem(c.com.Styles, "fork_session", "Fork Session", "", ActionForkSession{}).
			WithAliases("fork", "branch", "duplicate").
			WithDescription("Copy this session's context into a new session"),
	)
	if c.hasSession {
		commands = append(commands,
			NewCommandItem(c.com.Styles, "steer_prompt", "Steer Prompt", "", ActionSteerPrompt{}).
				WithAliases("steer", "queue").
				WithDescription("Send the composer prompt as steer into the running turn"),
			NewCommandItem(c.com.Styles, "background_jobs", "Background Jobs", "", ActionOpenBackgroundJobs{}).
				WithAliases("jobs", "job", "background").
				WithDescription("View output or stop a running background job"),
			NewCommandItem(c.com.Styles, "agents", "Agents", "", ActionOpenAgents{}).
				WithAliases("subagent", "subagents", "children").
				WithDescription("Open a subagent transcript"),
		)
	}
	if c.hasQueue {
		commands = append(commands,
			NewCommandItem(c.com.Styles, "clear_queue", "Clear Queue", "", ActionClearQueue{}).
				WithAliases("clearqueue", "drop queue").
				WithDescription("Clear all queued prompts"),
		)
	}

	// The agent owns authentication, so the entry only appears when it
	// advertised at least one method.
	if auth, ok := c.com.Workspace.(workspace.AuthHost); ok && len(auth.AuthMethods()) > 0 {
		commands = append(commands, NewCommandItem(c.com.Styles, "authenticate", "Authenticate", "", ActionOpenDialog{DialogID: AuthID}))
	}

	// The identity entry only appears when the workspace captured an
	// initialize handshake to report. It is a local note: nothing is sent
	// to the agent.
	if _, ok := c.com.Workspace.(workspace.AgentFlavorHost); ok {
		commands = append(commands, NewCommandItem(c.com.Styles, "show_agent_identity", "Agent", "", ActionShowAgentIdentity{}))
	}

	cfg := c.com.Config()
	// Compact Layout is a client preference, not agent context compaction:
	// ACP has no client-requested compaction method. The separate Compact
	// Conversation entry asks the agent through a /compact command it
	// advertised; when there is none, activating it explains that instead
	// of sending a fake prompt.
	//
	// Compact Layout is the general entry and works on the landing screen
	// too. Toggle Sidebar stays for a wide terminal with an active session;
	// both drive the same action, so there is no second layout
	// implementation.
	if c.windowWidth >= sidebarCompactModeBreakpoint {
		commands = append(commands, NewCommandItem(c.com.Styles, "compact", "Compact Layout", "", ActionToggleCompactMode{}).
			WithAliases("layout", "sidebar").
			WithDescription("Toggle the compact chat layout"))
	}
	// Conversation compaction needs a session for the agent to compact. Its
	// slash alias/metadata are only merged when the native action can actually
	// execute or insert a compact command; otherwise the /compact slash row
	// stays visible as the fallback.
	if c.hasSession {
		item := NewCommandItem(c.com.Styles, "compact_conversation", "Compact Conversation", "", ActionCompactConversation{})
		commands = append(commands, c.applyNativizedMetadata(item, nativizedCapabilityCompact, resolved,
			[]string{"conversation", "context", "summarize"}, "Ask the agent to compact this conversation"))
		if workspace.GoalHostAvailable(c.com.Workspace) {
			goalItem := NewCommandItem(c.com.Styles, "goal", "Goal…", "", ActionOpenDialog{DialogID: GoalID})
			commands = append(commands, c.applyNativizedMetadata(goalItem, nativizedCapabilityGoal, resolved,
				[]string{"goal", "goals", "objective"}, "View, set, edit, pause, resume, complete, or clear this session's goal"))
		}
	}
	// Only show toggle compact mode command if window width is larger than compact breakpoint (120)
	if c.windowWidth >= sidebarCompactModeBreakpoint && c.hasSession {
		commands = append(commands, NewCommandItem(c.com.Styles, "toggle_sidebar", "Toggle Sidebar", "ctrl+b", ActionToggleCompactMode{}))
	}

	// Add external editor command if $EDITOR is available.
	//
	// TODO: Use [tea.EnvMsg] to get environment variable instead of os.Getenv;
	// because os.Getenv does IO is breaks the TEA paradigm and is generally an
	// antipattern.
	if os.Getenv("EDITOR") != "" {
		commands = append(commands, NewCommandItem(c.com.Styles, "open_external_editor", "Open External Editor", "ctrl+o", ActionExternalEditor{}))
	}

	if c.hasTodos || c.hasQueue {
		var label string
		switch {
		case c.hasTodos && c.hasQueue:
			label = "Toggle To-Dos/Queue"
		case c.hasQueue:
			label = "Toggle Queue"
		default:
			label = "Toggle To-Dos"
		}
		commands = append(commands, NewCommandItem(c.com.Styles, "toggle_pills", label, "ctrl+t", ActionTogglePills{}))
	}

	// Add a command for selecting notification style via picker dialog.
	notificationLabel := "Notification Style"
	commands = append(commands, NewCommandItem(c.com.Styles, "select_notifications", notificationLabel, "", ActionOpenDialog{DialogID: NotificationsID}))

	commands = append(commands, NewCommandItem(c.com.Styles, "toggle_yolo", "Toggle Yolo Mode", "alt+y", ActionToggleYoloMode{}))
	if !c.sidebandPermissionPresetsAvailable() {
		// Sysadmin's "never ask, refuse nothing" semantics duplicate the
		// sideband danger-full-access preset. When sideband presets own the
		// policy, merge it into the Permission picker instead of exposing a
		// second conflicting full-access action.
		commands = append(commands, NewCommandItem(c.com.Styles, "toggle_sysadmin", "Toggle Sysadmin Mode", "", ActionToggleSysadminMode{}))
	}
	commands = append(commands,
		NewCommandItem(c.com.Styles, "help", "Help", "ctrl+g", ActionToggleHelp{}).
			WithAliases("shortcuts", "keys", "keyboard").
			WithDescription("Open searchable shortcuts and commands"),
	)

	// Add transparent background toggle. The label follows what is on
	// screen, which the toggle flips.
	transparentLabel := "Disable Background Color"
	if c.transparent {
		transparentLabel = "Enable Background Color"
	}
	commands = append(commands, NewCommandItem(c.com.Styles, "toggle_transparent", transparentLabel, "", ActionToggleTransparentBackground{}))

	commands = append(commands, NewCommandItem(c.com.Styles, "switch_theme", "Themes", "", ActionOpenDialog{ThemeID}))

	// Add mouse support toggle.
	mouseLabel := "Disable Mouse"
	if cfg != nil && cfg.Options != nil && cfg.Options.TUI.Mouse != nil && !*cfg.Options.TUI.Mouse {
		mouseLabel = "Enable Mouse"
	}
	commands = append(commands, NewCommandItem(c.com.Styles, "toggle_mouse", mouseLabel, "", ActionToggleMouseSupport{}))

	commands = append(
		commands,
		NewCommandItem(c.com.Styles, "quit", "Quit", "ctrl+c", tea.QuitMsg{}).WithAliases("exit"),
	)

	return commands
}

// nativePlanModeAvailable reports whether the connected workspace has the
// sideband DSH plan feature available.
func (c *Commands) nativePlanModeAvailable() bool {
	if c.com == nil || c.com.Workspace == nil {
		return false
	}
	host, ok := c.com.Workspace.(workspace.PlanModeHost)
	return ok && host.PlanModeAvailable()
}

// nativeRecapAvailable reports whether the connected workspace negotiated the
// sideband recap feature.
func (c *Commands) nativeRecapAvailable() bool {
	if c.com == nil || c.com.Workspace == nil {
		return false
	}
	host, ok := c.com.Workspace.(workspace.RecapHost)
	return ok && host.RecapAvailable()
}

// nativeSideQuestionAvailable reports whether the connected workspace
// negotiated the sideband btw feature.
func (c *Commands) nativeSideQuestionAvailable() bool {
	if c.com == nil || c.com.Workspace == nil {
		return false
	}
	host, ok := c.com.Workspace.(workspace.SideQuestionHost)
	return ok && host.SideQuestionAvailable()
}

// nativeAliasAgentCommandHidden hides an agent slash row whose name collides
// with an available native alias (/recap or /btw). Generic features are
// native-first, not slash rows.
func (c *Commands) nativeAliasAgentCommandHidden(name string) bool {
	if !c.hasSession {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "recap":
		return c.nativeRecapAvailable()
	case "btw":
		return c.nativeSideQuestionAvailable()
	default:
		return false
	}
}

// Refresh rebuilds the visible palette items from the current workspace
// capabilities and cached metadata.
func (c *Commands) Refresh() {
	c.setCommandItems(c.selected)
}

// agentCommandItems builds the palette rows for the remaining agent-advertised
// commands. Agent commands absorbed by an available native binding are
// skipped; their metadata was merged into the native entry instead. Plain
// agent commands share the unified row style with the rest of the palette, so
// they carry no inner heading; skills (a flavor-declared prefix) are the only
// agent subgroup, marked by a Skills heading. Only the display name loses the
// prefix; the inserted text keeps the exact advertised name, because the agent
// executes it.
func (c *Commands) agentCommandItems(resolved *nativizedCommandResolution) []*CommandItem {
	items := make([]*CommandItem, 0, len(c.agentCommands))
	group := ""
	for _, cmd := range c.agentCommands {
		if cmd.Name == "" {
			continue
		}
		if resolved != nil && resolved.consumed[cmd] {
			continue
		}
		if c.nativeAliasAgentCommandHidden(cmd.Name) {
			continue
		}
		display := cmd.Name
		label := ""
		badge := ""
		if prefix := c.skillPrefix; prefix != "" && strings.HasPrefix(cmd.Name, prefix) {
			if stripped := strings.TrimPrefix(cmd.Name, prefix); stripped != "" {
				display = stripped
				label = "Skills"
				// Kept for filtering only; the Skills eyebrow marks the group
				// and the row never renders an info-column badge.
				badge = "skill"
			}
		}

		item := NewCommandItem(c.com.Styles, "agent_"+cmd.Name, "/"+display, "", ActionInsertCommand{
			// The agent must receive exactly what it advertised.
			Text: "/" + cmd.Name + " ",
		})
		if badge != "" {
			item = item.WithBadge(badge)
		}
		// The agent's argument hint is the only guidance the frontend has
		// for what belongs after the command, so show it next to the
		// description rather than hiding it in the protocol.
		desc := cmd.Description
		if cmd.Hint != "" {
			if desc != "" {
				desc += " · " + cmd.Hint
			} else {
				desc = cmd.Hint
			}
		}
		if desc != "" {
			item = item.WithDescription(desc)
		}
		// Only an actual subgroup opens with a heading; a heading opens each
		// contiguous Skills run, keeping the list flat.
		if label != group {
			if label != "" {
				item = item.WithGroup(label)
			}
			group = label
		}
		items = append(items, item)
	}
	return items
}

// SetCustomCommands sets the custom commands and refreshes the view if user commands are currently displayed.
func (c *Commands) SetCustomCommands(customCommands []commands.CustomCommand) {
	c.customCommands = customCommands
	if c.selected == UserCommands {
		c.setCommandItems(c.selected)
	}
}

// SetAgentCommands replaces the agent-advertised commands and refreshes the
// view when the system commands are currently displayed.
func (c *Commands) SetAgentCommands(agentCommands []workspace.AgentCommand) {
	c.agentCommands = agentCommands
	if c.selected == SystemCommands {
		c.setCommandItems(c.selected)
	}
}

// StartLoading implements [LoadingDialog].
func (c *Commands) StartLoading() tea.Cmd {
	if c.loading {
		return nil
	}
	c.loading = true
	return c.spinner.Tick
}

// StopLoading implements [LoadingDialog].
func (c *Commands) StopLoading() {
	c.loading = false
}
