package dialog

import (
	"image"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

const (
	// GoalID is the identifier for the native goal dialog.
	GoalID = "goal"

	goalDialogMaxWidth      = 66
	goalObjectiveCharLimit  = 1000
	goalMaxRoundsCharLimit  = 6
	goalClearConfirmMessage = "Clear the current goal? This removes it from the session."
)

type goalDialogMode uint8

const (
	goalModeForm goalDialogMode = iota
	goalModeView
	goalModeConfirmClear
)

type goalDialogAction uint8

const (
	goalDialogEdit goalDialogAction = iota
	goalDialogPause
	goalDialogResume
	goalDialogComplete
	goalDialogClear
)

type goalActionChoice struct {
	Kind goalDialogAction
}

// Goal is the native view/create/edit/control dialog for a session goal. It
// is driven entirely by the optional workspace GoalHost and never invents an
// ACP method or writes into session.Todos.
type Goal struct {
	com       *common.Common
	sessionID string
	goal      *workspace.Goal
	mode      goalDialogMode
	editing   bool

	objective textinput.Model
	maxRounds textinput.Model
	focus     int
	err       string

	actions  *list.FilterableList
	listArea image.Rectangle

	confirmNo  bool
	hoverX     int
	hoverY     int
	compositor *lipgloss.Compositor

	help help.Model
	backdrop

	keyMap struct {
		Confirm,
		Next,
		Previous,
		Select,
		UpDown,
		LeftRight,
		EnterSpace,
		Yes,
		No,
		Tab,
		Close key.Binding
	}
}

var (
	_ Dialog         = (*Goal)(nil)
	_ HoverDialog    = (*Goal)(nil)
	_ BackdropCloser = (*Goal)(nil)
	_ help.KeyMap    = (*Goal)(nil)
)

// NewGoal creates the goal dialog for sessionID. When goal is nil the dialog
// opens ready to create one; otherwise it shows the current goal and its
// available controls.
func NewGoal(com *common.Common, sessionID string, goal *workspace.Goal) *Goal {
	g := &Goal{
		com:       com,
		sessionID: sessionID,
		goal:      goal,
		confirmNo: true,
	}

	h := help.New()
	h.Styles = com.Styles.DialogHelpStyles()
	g.help = h

	g.objective = textinput.New()
	g.objective.SetVirtualCursor(false)
	g.objective.Placeholder = "Goal objective"
	g.objective.CharLimit = goalObjectiveCharLimit
	g.objective.SetStyles(com.Styles.TextInput)

	g.maxRounds = textinput.New()
	g.maxRounds.SetVirtualCursor(false)
	g.maxRounds.Placeholder = "Max rounds (optional)"
	g.maxRounds.CharLimit = goalMaxRoundsCharLimit
	g.maxRounds.SetStyles(com.Styles.TextInput)

	g.keyMap.Confirm = key.NewBinding(
		key.WithKeys("enter", "ctrl+y"),
		key.WithHelp("enter", "save"),
	)
	g.keyMap.Next = key.NewBinding(
		key.WithKeys("tab", "down"),
		key.WithHelp("tab", "next"),
	)
	g.keyMap.Previous = key.NewBinding(
		key.WithKeys("shift+tab", "up"),
		key.WithHelp("shift+tab", "previous"),
	)
	g.keyMap.Select = key.NewBinding(
		key.WithKeys("enter", "ctrl+y"),
		key.WithHelp("enter", "select"),
	)
	g.keyMap.UpDown = key.NewBinding(
		key.WithKeys("up", "down"),
		key.WithHelp("↑/↓", "choose"),
	)
	g.keyMap.LeftRight = key.NewBinding(
		key.WithKeys("left", "right", "h", "l"),
		key.WithHelp("←/→", "switch"),
	)
	g.keyMap.EnterSpace = key.NewBinding(
		key.WithKeys("enter", " ", "space"),
		key.WithHelp("enter/space", "confirm"),
	)
	g.keyMap.Yes = key.NewBinding(
		key.WithKeys("y", "Y"),
		key.WithHelp("y", "clear"),
	)
	g.keyMap.No = key.NewBinding(
		key.WithKeys("n", "N"),
		key.WithHelp("n", "cancel"),
	)
	g.keyMap.Tab = key.NewBinding(
		key.WithKeys("tab"),
		key.WithHelp("tab", "switch"),
	)
	g.keyMap.Close = CloseKey

	if goal == nil {
		g.mode = goalModeForm
		g.editing = false
		g.objective.Focus()
	} else {
		g.mode = goalModeView
		g.setActions()
	}
	return g
}

// ID implements Dialog.
func (*Goal) ID() string { return GoalID }

func (g *Goal) setActions() {
	items := make([]list.FilterableItem, 0, 4)
	add := func(kind goalDialogAction, id, title string) {
		items = append(items, NewCommandItem(
			g.com.Styles,
			id,
			title,
			"",
			goalActionChoice{Kind: kind},
		))
	}
	add(goalDialogEdit, "goal_edit", "Edit objective")
	if g.goal != nil {
		switch g.goal.Phase {
		case workspace.GoalPhasePaused:
			add(goalDialogResume, "goal_resume", "Resume goal")
		case workspace.GoalPhaseActive, workspace.GoalPhaseUnknown, "":
			add(goalDialogPause, "goal_pause", "Pause goal")
		}
		if g.goal.Phase != workspace.GoalPhaseComplete {
			add(goalDialogComplete, "goal_complete", "Complete goal")
		}
	}
	add(goalDialogClear, "goal_clear", "Clear goal")

	g.actions = list.NewFilterableList()
	g.actions.Focus()
	g.actions.SetItems(items...)
	if len(items) > 0 {
		g.actions.SetSelected(0)
	}
	g.actions.ScrollToTop()
}

func (g *Goal) activateSelected() Action {
	item, ok := g.actions.SelectedItem().(*CommandItem)
	if !ok || item == nil {
		return nil
	}
	choice, ok := item.Action().(goalActionChoice)
	if !ok {
		return nil
	}
	switch choice.Kind {
	case goalDialogEdit:
		g.startEdit()
		return nil
	case goalDialogClear:
		g.mode = goalModeConfirmClear
		g.confirmNo = true
		g.hoverX, g.hoverY = -1, -1
		g.compositor = nil
		g.actions.ClearHover()
		return nil
	case goalDialogPause:
		return g.controlAction(workspace.GoalActionPause)
	case goalDialogResume:
		return g.controlAction(workspace.GoalActionResume)
	case goalDialogComplete:
		return g.controlAction(workspace.GoalActionComplete)
	default:
		return nil
	}
}

func (g *Goal) controlAction(action workspace.GoalAction) Action {
	if g.goal == nil {
		return nil
	}
	return ActionGoalControl{
		SessionID: g.sessionID,
		Action:    action,
		Ref:       g.goal.GoalRef(),
	}
}

func (g *Goal) startEdit() {
	if g.goal == nil {
		return
	}
	g.editing = true
	g.mode = goalModeForm
	g.focus = 0
	g.err = ""
	g.objective.SetValue(g.goal.Objective)
	g.objective.CursorEnd()
	if g.goal.MaxGoalRounds > 0 {
		g.maxRounds.SetValue(strconv.Itoa(g.goal.MaxGoalRounds))
	} else {
		g.maxRounds.Reset()
	}
	g.objective.Focus()
	g.maxRounds.Blur()
	g.compositor = nil
}

func (g *Goal) cancelForm() Action {
	if g.editing && g.goal != nil {
		g.mode = goalModeView
		g.editing = false
		g.err = ""
		g.objective.Blur()
		g.maxRounds.Blur()
		if g.actions == nil {
			g.setActions()
		} else {
			g.actions.Focus()
		}
		return nil
	}
	return ActionClose{}
}

func (g *Goal) submitForm() Action {
	objective := strings.TrimSpace(g.objective.Value())
	if objective == "" {
		g.err = "Goal objective cannot be empty."
		return nil
	}
	var maxRounds *int
	if raw := strings.TrimSpace(g.maxRounds.Value()); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			g.err = "Max rounds must be a positive integer."
			return nil
		}
		maxRounds = &n
	}
	action := workspace.GoalActionCreate
	var ref workspace.GoalRef
	if g.editing && g.goal != nil {
		action = workspace.GoalActionEdit
		ref = g.goal.GoalRef()
	}
	return ActionGoalControl{
		SessionID:     g.sessionID,
		Action:        action,
		Objective:     objective,
		MaxGoalRounds: maxRounds,
		Ref:           ref,
	}
}

func (g *Goal) clearAction() Action {
	if g.goal == nil {
		return nil
	}
	return ActionGoalControl{
		SessionID: g.sessionID,
		Action:    workspace.GoalActionClear,
		Ref:       g.goal.GoalRef(),
	}
}

func (g *Goal) cancelClear() {
	g.mode = goalModeView
	g.confirmNo = true
	g.compositor = nil
	if g.actions != nil {
		g.actions.Focus()
	}
}

// HandleMsg implements Dialog.
func (g *Goal) HandleMsg(msg tea.Msg) Action {
	switch g.mode {
	case goalModeForm:
		return g.handleFormMsg(msg)
	case goalModeView:
		return g.handleViewMsg(msg)
	case goalModeConfirmClear:
		return g.handleConfirmMsg(msg)
	default:
		return nil
	}
}

func (g *Goal) handleFormMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.MouseClickMsg:
		if g.backdrop.clickedOutside(msg) {
			return g.cancelForm()
		}
	case tea.PasteMsg:
		var cmd tea.Cmd
		if g.focus == 1 {
			g.maxRounds, cmd = g.maxRounds.Update(msg)
		} else {
			g.objective, cmd = g.objective.Update(msg)
		}
		g.err = ""
		return ActionCmd{Cmd: cmd}
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, g.keyMap.Close):
			return g.cancelForm()
		case key.Matches(msg, g.keyMap.Confirm):
			return g.submitForm()
		case key.Matches(msg, g.keyMap.Next):
			g.focus = 1
			g.objective.Blur()
			g.maxRounds.Focus()
			return nil
		case key.Matches(msg, g.keyMap.Previous):
			g.focus = 0
			g.maxRounds.Blur()
			g.objective.Focus()
			return nil
		default:
			var cmd tea.Cmd
			if g.focus == 1 {
				g.maxRounds, cmd = g.maxRounds.Update(msg)
			} else {
				g.objective, cmd = g.objective.Update(msg)
			}
			g.err = ""
			return ActionCmd{Cmd: cmd}
		}
	}
	return nil
}

func (g *Goal) handleViewMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.MouseMotionMsg:
		hoverListItem(g.actions.List, g.listArea, msg)
	case tea.MouseClickMsg:
		if g.backdrop.clickedOutside(msg) {
			return ActionClose{}
		}
		return clickListItem(g.actions.List, g.listArea, msg, func(int) Action {
			return g.activateSelected()
		})
	case common.CoalescedWheelMsg:
		if msg.DeltaY != 0 && image.Pt(msg.Mouse.X, msg.Mouse.Y).In(g.listArea) {
			g.actions.ScrollBy(common.WheelLines(msg.DeltaY))
		}
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, g.keyMap.Close):
			return ActionClose{}
		case key.Matches(msg, g.keyMap.Previous):
			g.actions.Focus()
			if g.actions.IsSelectedFirst() {
				g.actions.SelectLast()
				g.actions.ScrollToBottom()
				break
			}
			g.actions.SelectPrev()
			g.actions.ScrollToSelected()
		case key.Matches(msg, g.keyMap.Next):
			g.actions.Focus()
			if g.actions.IsSelectedLast() {
				g.actions.SelectFirst()
				g.actions.ScrollToTop()
				break
			}
			g.actions.SelectNext()
			g.actions.ScrollToSelected()
		case key.Matches(msg, g.keyMap.Select):
			return g.activateSelected()
		}
	}
	return nil
}

func (g *Goal) handleConfirmMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.MouseMotionMsg:
		g.hoverX, g.hoverY = msg.X, msg.Y
	case tea.MouseClickMsg:
		if msg.Button != tea.MouseLeft {
			return nil
		}
		switch common.HitButtonIndex(g.compositor, msg.X, msg.Y) {
		case 0:
			return g.clearAction()
		case 1:
			g.cancelClear()
		}
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, g.keyMap.Yes):
			return g.clearAction()
		case key.Matches(msg, g.keyMap.No, g.keyMap.Close):
			g.cancelClear()
		case key.Matches(msg, g.keyMap.LeftRight, g.keyMap.Tab):
			g.confirmNo = !g.confirmNo
		case key.Matches(msg, g.keyMap.EnterSpace):
			if g.confirmNo {
				g.cancelClear()
				break
			}
			return g.clearAction()
		}
	}
	return nil
}

// HandlesHover implements HoverDialog.
func (g *Goal) HandlesHover() bool {
	switch g.mode {
	case goalModeView:
		return g.actions != nil && hasHoverableItem(g.actions.List)
	case goalModeConfirmClear:
		return true
	default:
		return false
	}
}

// ShortHelp implements help.KeyMap.
func (g *Goal) ShortHelp() []key.Binding {
	switch g.mode {
	case goalModeForm:
		return []key.Binding{g.keyMap.Confirm, g.keyMap.Next, g.keyMap.Close}
	case goalModeView:
		return []key.Binding{g.keyMap.UpDown, g.keyMap.Select, g.keyMap.Close}
	default:
		return []key.Binding{g.keyMap.LeftRight, g.keyMap.EnterSpace, g.keyMap.No}
	}
}

// FullHelp implements help.KeyMap.
func (g *Goal) FullHelp() [][]key.Binding {
	switch g.mode {
	case goalModeForm:
		return [][]key.Binding{{g.keyMap.Confirm, g.keyMap.Next, g.keyMap.Previous}, {g.keyMap.Close}}
	case goalModeView:
		return [][]key.Binding{{g.keyMap.UpDown, g.keyMap.Select}, {g.keyMap.Close}}
	default:
		return [][]key.Binding{
			{g.keyMap.LeftRight, g.keyMap.EnterSpace, g.keyMap.Yes, g.keyMap.No},
			{g.keyMap.Close},
		}
	}
}

// Draw implements Dialog.
func (g *Goal) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	switch g.mode {
	case goalModeForm:
		return g.drawForm(scr, area)
	case goalModeView:
		return g.drawView(scr, area)
	default:
		return g.drawConfirmClear(scr, area)
	}
}

func (g *Goal) dialogWidth(area uv.Rectangle) (width, innerWidth int) {
	t := g.com.Styles
	frame := t.Dialog.View
	width = max(0, min(goalDialogMaxWidth, area.Dx()-frame.GetHorizontalBorderSize()))
	innerWidth = max(0, width-frame.GetHorizontalFrameSize())
	return width, innerWidth
}

func (g *Goal) drawForm(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := g.com.Styles
	frame := t.Dialog.View
	width, innerWidth := g.dialogWidth(area)

	inputWidth := max(0, innerWidth-t.Dialog.InputPrompt.GetHorizontalFrameSize()-1)
	g.objective.SetWidth(inputWidth)
	g.maxRounds.SetWidth(inputWidth)

	title := "New Goal"
	if g.editing {
		title = "Edit Goal"
	}

	objView := t.Dialog.InputPrompt.Render(g.objective.View())
	maxView := t.Dialog.InputPrompt.Render(g.maxRounds.View())

	rc := NewRenderContext(t, width)
	rc.Title = title
	rc.AddPart(objView)
	rc.AddPart(maxView)
	errStyle := t.Dialog.TitleError.Margin(0, 1).MarginBottom(1).Width(max(1, innerWidth-2))
	reservedErrHeight := lipgloss.Height(errStyle.Render(" "))
	if g.err != "" {
		rc.AddPart(errStyle.Height(reservedErrHeight).Render(g.err))
	} else {
		rc.AddPart(errStyle.Height(reservedErrHeight).Render(""))
	}
	rc.Help = renderDialogHelp(t, &g.help, g, innerWidth)

	view := rc.Render()
	center := dialogCenterRect(area, view)
	g.backdrop.setFrame(area, view)
	uv.NewStyledString(view).Draw(scr, center)

	contentX := center.Min.X +
		frame.GetMarginLeft() + frame.GetBorderLeftSize() + frame.GetPaddingLeft()
	contentY := center.Min.Y +
		frame.GetMarginTop() + frame.GetBorderTopSize() + frame.GetPaddingTop()
	titleHeight := lipgloss.Height(t.Dialog.Title.Render(" "))
	partTop := contentY + titleHeight
	if g.focus == 1 {
		partTop += lipgloss.Height(objView)
	}
	inputTop := partTop +
		t.Dialog.InputPrompt.GetMarginTop() +
		t.Dialog.InputPrompt.GetBorderTopSize() +
		t.Dialog.InputPrompt.GetPaddingTop()

	var cursor *tea.Cursor
	if g.focus == 1 {
		cursor = g.maxRounds.Cursor()
	} else {
		cursor = g.objective.Cursor()
	}
	if cursor == nil {
		return nil
	}
	cursor.X += contentX +
		t.Dialog.InputPrompt.GetMarginLeft() +
		t.Dialog.InputPrompt.GetBorderLeftSize() +
		t.Dialog.InputPrompt.GetPaddingLeft()
	cursor.Y += inputTop
	return cursor
}

func (g *Goal) drawView(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := g.com.Styles
	frame := t.Dialog.View
	width, innerWidth := g.dialogWidth(area)

	statusPart := g.statusPart(innerWidth)
	listWidth := max(0, innerWidth-t.Dialog.List.GetHorizontalFrameSize())
	actionsHeight := g.actions.Len()
	g.actions.SetSize(listWidth, actionsHeight)
	listView := t.Dialog.List.Render(g.actions.Render())

	rc := NewRenderContext(t, width)
	rc.Title = "Goal"
	rc.AddPart(statusPart)
	rc.AddPart(listView)
	rc.Help = renderDialogHelp(t, &g.help, g, innerWidth)

	view := rc.Render()
	center := dialogCenterRect(area, view)
	g.backdrop.setFrame(area, view)

	contentX := center.Min.X +
		frame.GetMarginLeft() + frame.GetBorderLeftSize() + frame.GetPaddingLeft()
	contentY := center.Min.Y +
		frame.GetMarginTop() + frame.GetBorderTopSize() + frame.GetPaddingTop()
	titleHeight := lipgloss.Height(t.Dialog.Title.Render(" "))
	listX := contentX +
		t.Dialog.List.GetMarginLeft() + t.Dialog.List.GetBorderLeftSize() + t.Dialog.List.GetPaddingLeft()
	listY := contentY + titleHeight + lipgloss.Height(statusPart) +
		t.Dialog.List.GetMarginTop() +
		t.Dialog.List.GetBorderTopSize() +
		t.Dialog.List.GetPaddingTop()
	g.listArea = image.Rect(listX, listY, listX+listWidth, listY+actionsHeight)

	DrawCenterCursor(scr, area, view, nil)
	return nil
}

func (g *Goal) drawConfirmClear(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := g.com.Styles
	frame := t.Dialog.View
	buttonOpts := []common.ButtonOpts{
		{Text: "Clear", Selected: !g.confirmNo, Padding: 3, UnderlineIndex: 0},
		{Text: "Cancel", Selected: g.confirmNo, Padding: 3, UnderlineIndex: 0},
	}
	if hovered := common.HitButtonIndex(g.compositor, g.hoverX, g.hoverY); hovered >= 0 {
		buttonOpts[hovered].Hovered = true
	}
	buttons := common.ButtonGroup(t, buttonOpts, " ")
	minWidth := lipgloss.Width(buttons) + frame.GetHorizontalFrameSize() + 1
	maxWidth := max(0, area.Dx()-frame.GetHorizontalFrameSize())
	width := max(0, min(max(goalDialogMaxWidth, minWidth), maxWidth))
	innerWidth := max(0, width-frame.GetHorizontalFrameSize())

	message := t.Dialog.PrimaryText.Width(innerWidth).Render(goalClearConfirmMessage)
	buttonLine := " " + buttons

	rc := NewRenderContext(t, width)
	rc.Title = "Clear Goal?"
	rc.Gap = 1
	rc.AddPart(message)
	rc.AddPart(buttonLine)
	rc.Help = renderDialogHelp(t, &g.help, g, innerWidth)

	view := rc.Render()
	center := dialogCenterRect(area, view)
	g.backdrop.setFrame(area, view)

	contentX := center.Min.X +
		frame.GetMarginLeft() + frame.GetBorderLeftSize() + frame.GetPaddingLeft()
	contentY := center.Min.Y +
		frame.GetMarginTop() + frame.GetBorderTopSize() + frame.GetPaddingTop()
	titleHeight := lipgloss.Height(t.Dialog.Title.Render(" "))
	buttonsX := contentX + 1
	buttonsY := contentY + titleHeight + rc.Gap + lipgloss.Height(message) + rc.Gap

	DrawCenterCursor(scr, area, view, nil)
	g.compositor = common.ButtonHitCompositor(t, buttonOpts, " ", buttonsX, buttonsY)
	return nil
}

func (g *Goal) statusPart(innerWidth int) string {
	t := g.com.Styles
	objective := ""
	if g.goal != nil {
		objective = strings.TrimSpace(g.goal.Objective)
	}
	if objective == "" {
		objective = "(no objective)"
	}
	wrapped := ansi.Wrap(objective, max(1, innerWidth-2), "")
	lines := []string{t.Dialog.PrimaryText.Width(innerWidth).Render(wrapped)}

	if g.goal == nil {
		return lines[0]
	}
	detail := "phase " + g.goal.PhaseLabel() + " · " + g.goal.ActivationLabel()
	if rounds := g.goal.RoundsLabel(); rounds != "" {
		detail += " · rounds " + rounds
	}
	lines = append(lines, "", t.Dialog.SecondaryText.Width(innerWidth).Render(detail))
	if blocked := goalBlockedStatus(g.goal); blocked != "" {
		lines = append(lines, t.Dialog.SecondaryText.Width(innerWidth).Render(blocked))
	}
	return strings.Join(lines, "\n")
}

func goalBlockedStatus(goal *workspace.Goal) string {
	if goal == nil || goal.BlockedReason == nil {
		return ""
	}
	code := strings.TrimSpace(goal.BlockedReason.Code)
	message := strings.TrimSpace(goal.BlockedReason.Message)
	switch {
	case code != "" && message != "":
		return "blocked (" + code + "): " + message
	case message != "":
		return "blocked: " + message
	case code != "":
		return "blocked: " + code
	default:
		return ""
	}
}
