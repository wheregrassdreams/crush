package dialog

import (
	"image"
	"strings"
	"unicode/utf8"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// SideQuestionID is the identifier for the native side-question (BTW) panel.
const SideQuestionID = "btw"

const (
	sideQuestionDialogMaxWidth  = 84
	sideQuestionDialogMaxHeight = 26

	sideQuestionHistoryMaxPairs   = 4
	sideQuestionHistoryCharBudget = 24000
)

// SideQuestion is the native BTW overlay: a small side thread with its own
// input, history and answer actions. It never writes to the session
// transcript, queue, or steer path; the main task keeps running underneath.
type SideQuestion struct {
	com       *common.Common
	sessionID string
	turns     []workspace.SideQuestionTurn

	input   textinput.Model
	loading bool
	pending string
	errText string
	notice  string

	spinner    spinner.Model
	viewport   viewport.Model
	help       help.Model
	compositor *lipgloss.Compositor
	hoverX     int
	hoverY     int
	backdrop

	keyMap struct {
		Ask,
		Cancel,
		Close,
		Insert,
		Copy,
		NewTopic,
		Up,
		Down,
		PageUp,
		PageDown key.Binding
	}
}

var (
	_ Dialog         = (*SideQuestion)(nil)
	_ HoverDialog    = (*SideQuestion)(nil)
	_ BackdropCloser = (*SideQuestion)(nil)
	_ help.KeyMap    = (*SideQuestion)(nil)
)

// NewSideQuestion creates the BTW panel for sessionID, starting with any
// retained side-thread turns.
func NewSideQuestion(com *common.Common, sessionID string, turns []workspace.SideQuestionTurn) *SideQuestion {
	d := &SideQuestion{
		com:       com,
		sessionID: sessionID,
		turns:     append([]workspace.SideQuestionTurn(nil), turns...),
	}
	h := help.New()
	h.Styles = com.Styles.DialogHelpStyles()
	d.help = h

	d.spinner = spinner.New()
	d.spinner.Spinner = spinner.Dot
	d.spinner.Style = com.Styles.Dialog.Spinner
	d.viewport = viewport.New()

	d.input = textinput.New()
	d.input.SetVirtualCursor(false)
	d.input.Placeholder = "Ask a side question…"
	d.input.SetStyles(com.Styles.TextInput)
	d.input.Focus()

	d.keyMap.Ask = key.NewBinding(
		key.WithKeys("enter", "ctrl+y"),
		key.WithHelp("enter", "ask"),
	)
	d.keyMap.Cancel = key.NewBinding(
		key.WithKeys("esc", "ctrl+c"),
		key.WithHelp("esc", "cancel"),
	)
	d.keyMap.Close = key.NewBinding(
		key.WithKeys("esc"),
		key.WithHelp("esc", "close"),
	)
	d.keyMap.Insert = key.NewBinding(
		key.WithKeys("s", "ctrl+s"),
		key.WithHelp("s", "insert"),
	)
	d.keyMap.Copy = key.NewBinding(
		key.WithKeys("c"),
		key.WithHelp("c", "copy"),
	)
	d.keyMap.NewTopic = key.NewBinding(
		key.WithKeys("n", "ctrl+n"),
		key.WithHelp("n", "new topic"),
	)
	d.keyMap.Up = key.NewBinding(key.WithKeys("up", "k"))
	d.keyMap.Down = key.NewBinding(key.WithKeys("down", "j"))
	d.keyMap.PageUp = key.NewBinding(key.WithKeys("pgup"))
	d.keyMap.PageDown = key.NewBinding(key.WithKeys("pgdown"))
	return d
}

// ID implements [Dialog].
func (*SideQuestion) ID() string { return SideQuestionID }

// SessionID returns the session this panel belongs to.
func (d *SideQuestion) SessionID() string { return d.sessionID }

// Turns returns a copy of the completed side-thread pairs.
func (d *SideQuestion) Turns() []workspace.SideQuestionTurn {
	return append([]workspace.SideQuestionTurn(nil), d.turns...)
}

// Loading reports whether a side question is in flight.
func (d *SideQuestion) Loading() bool { return d.loading }

// PendingQuestion returns the question currently awaiting an answer.
func (d *SideQuestion) PendingQuestion() string { return d.pending }

// Error returns the inline error text, if any.
func (d *SideQuestion) Error() string { return d.errText }

// InputValue returns the current draft question.
func (d *SideQuestion) InputValue() string { return d.input.Value() }

// LatestAnswer returns the most recent completed answer, or "".
func (d *SideQuestion) LatestAnswer() string {
	if len(d.turns) == 0 {
		return ""
	}
	return d.turns[len(d.turns)-1].Answer
}

// StartSpinner returns the spinner tick command for an in-flight request.
func (d *SideQuestion) StartSpinner() tea.Cmd {
	return d.spinner.Tick
}

// SetPending marks question as in flight, clears the draft and returns the
// updated action. It is used when the UI starts a typed /btw question without
// going through the input's Enter key.
func (d *SideQuestion) SetPending(question string) {
	question = strings.TrimSpace(question)
	d.loading = true
	d.pending = question
	d.errText = ""
	d.notice = ""
	d.input.Reset()
	d.viewport.GotoBottom()
}

// SetAnswer completes the in-flight question and appends the pair to the
// side thread.
func (d *SideQuestion) SetAnswer(question, answer string) {
	question = strings.TrimSpace(question)
	if d.pending != "" {
		question = d.pending
	}
	d.loading = false
	d.pending = ""
	d.errText = ""
	d.notice = ""
	d.turns = append(d.turns, workspace.SideQuestionTurn{
		Question: question,
		Answer:   answer,
	})
	d.input.Reset()
	d.input.Focus()
	d.viewport.GotoBottom()
}

// SetError ends the in-flight question with an inline error and restores the
// failed question into the input so the user can retry it.
func (d *SideQuestion) SetError(errText string) {
	question := d.pending
	d.loading = false
	d.pending = ""
	d.errText = util.SanitizeText(strings.TrimSpace(errText))
	d.notice = ""
	if question != "" && strings.TrimSpace(d.input.Value()) == "" {
		d.input.SetValue(question)
		d.input.CursorEnd()
	}
	d.input.Focus()
}

// CancelPending clears the in-flight question and restores it into the input.
func (d *SideQuestion) CancelPending() {
	question := d.pending
	d.loading = false
	d.pending = ""
	d.errText = ""
	d.notice = "Side question canceled."
	if question != "" && strings.TrimSpace(d.input.Value()) == "" {
		d.input.SetValue(question)
		d.input.CursorEnd()
	}
	d.input.Focus()
}

// SetNotice updates the short secondary status line.
func (d *SideQuestion) SetNotice(notice string) {
	d.notice = util.SanitizeText(strings.TrimSpace(notice))
}

// ResetTopic clears the side-thread history and draft.
func (d *SideQuestion) ResetTopic() {
	d.turns = nil
	d.errText = ""
	d.notice = ""
	d.pending = ""
	d.loading = false
	d.input.Reset()
	d.input.Focus()
	d.viewport.GotoTop()
}

// SideQuestionHistory returns the subset of completed side-thread turns sent
// with a follow-up: at most the last 4 pairs and at most 24000 characters
// (counting question and answer text). Older pairs are dropped first; if the
// newest pair alone exceeds the budget it is truncated to fit.
func SideQuestionHistory(turns []workspace.SideQuestionTurn) []workspace.SideQuestionTurn {
	if len(turns) == 0 {
		return nil
	}
	start := max(0, len(turns)-sideQuestionHistoryMaxPairs)
	selected := append([]workspace.SideQuestionTurn(nil), turns[start:]...)
	cost := func(t workspace.SideQuestionTurn) int {
		return utf8.RuneCountInString(t.Question) + utf8.RuneCountInString(t.Answer)
	}
	total := 0
	for _, t := range selected {
		total += cost(t)
	}
	for len(selected) > 1 && total > sideQuestionHistoryCharBudget {
		total -= cost(selected[0])
		selected = selected[1:]
	}
	if len(selected) == 1 && total > sideQuestionHistoryCharBudget {
		t := selected[0]
		if utf8.RuneCountInString(t.Question) >= sideQuestionHistoryCharBudget {
			t.Question = truncateRunes(t.Question, sideQuestionHistoryCharBudget)
			t.Answer = ""
		} else {
			remaining := sideQuestionHistoryCharBudget - utf8.RuneCountInString(t.Question)
			t.Answer = truncateRunes(t.Answer, remaining)
		}
		selected[0] = t
	}
	return selected
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}

func (d *SideQuestion) canActOnLatest() bool {
	return !d.loading && len(d.turns) > 0 && strings.TrimSpace(d.LatestAnswer()) != ""
}

func (d *SideQuestion) actionButtons() []common.ButtonOpts {
	if d.loading {
		return []common.ButtonOpts{
			{Text: "Cancel", Padding: 1, UnderlineIndex: 0},
			{Text: "Close", Padding: 1, UnderlineIndex: 0},
		}
	}
	buttons := make([]common.ButtonOpts, 0, 4)
	if d.canActOnLatest() {
		buttons = append(buttons,
			common.ButtonOpts{Text: "Insert", Padding: 1, UnderlineIndex: 0},
			common.ButtonOpts{Text: "Copy", Padding: 1, UnderlineIndex: 0},
		)
	}
	buttons = append(buttons,
		common.ButtonOpts{Text: "New topic", Padding: 1, UnderlineIndex: 0},
		common.ButtonOpts{Text: "Close", Padding: 1, UnderlineIndex: 0},
	)
	return buttons
}

func (d *SideQuestion) buttonAction(index int) Action {
	buttons := d.actionButtons()
	if index < 0 || index >= len(buttons) {
		return nil
	}
	switch buttons[index].Text {
	case "Insert":
		return ActionSideQuestionInsert{Text: d.LatestAnswer()}
	case "Copy":
		return ActionSideQuestionCopy{Text: d.LatestAnswer()}
	case "New topic":
		d.ResetTopic()
		return ActionSideQuestionReset{}
	case "Cancel":
		return ActionSideQuestionCancel{}
	case "Close":
		return ActionClose{}
	}
	return nil
}

func (d *SideQuestion) submit() Action {
	question := strings.TrimSpace(d.input.Value())
	if question == "" {
		d.errText = "Question cannot be empty."
		return nil
	}
	history := SideQuestionHistory(d.turns)
	d.SetPending(question)
	return ActionSideQuestionAsk{
		SessionID: d.sessionID,
		Question:  question,
		History:   history,
	}
}

func (d *SideQuestion) inputEmpty() bool {
	return strings.TrimSpace(d.input.Value()) == ""
}

// HandleMsg implements [Dialog].
func (d *SideQuestion) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if d.loading {
			var cmd tea.Cmd
			d.spinner, cmd = d.spinner.Update(msg)
			return ActionCmd{Cmd: cmd}
		}
	case tea.MouseMotionMsg:
		d.hoverX, d.hoverY = msg.X, msg.Y
	case tea.MouseClickMsg:
		if d.backdrop.clickedOutside(msg) {
			return ActionClose{}
		}
		if msg.Button != tea.MouseLeft {
			return nil
		}
		if index := common.HitButtonIndex(d.compositor, msg.X, msg.Y); index >= 0 {
			return d.buttonAction(index)
		}
	case common.CoalescedWheelMsg:
		if msg.DeltaY == 0 {
			return nil
		}
		lines := common.WheelLines(msg.DeltaY)
		switch {
		case lines < 0:
			d.viewport.ScrollUp(-lines)
		case lines > 0:
			d.viewport.ScrollDown(lines)
		}
	case tea.PasteMsg:
		if d.loading {
			return nil
		}
		var cmd tea.Cmd
		d.input, cmd = d.input.Update(msg)
		d.errText = ""
		d.notice = ""
		return ActionCmd{Cmd: cmd}
	case tea.KeyPressMsg:
		return d.handleKey(msg)
	}
	return nil
}

func (d *SideQuestion) handleKey(msg tea.KeyPressMsg) Action {
	if d.loading {
		switch {
		case key.Matches(msg, d.keyMap.Cancel):
			return ActionSideQuestionCancel{}
		case key.Matches(msg, d.keyMap.PageUp):
			d.viewport.PageUp()
		case key.Matches(msg, d.keyMap.PageDown):
			d.viewport.PageDown()
		case key.Matches(msg, d.keyMap.Up):
			d.viewport.ScrollUp(1)
		case key.Matches(msg, d.keyMap.Down):
			d.viewport.ScrollDown(1)
		}
		return nil
	}
	// Action letters only act when the input is empty so typing a normal
	// question never triggers them; ctrl+s and ctrl+n always work. When a
	// letter has no applicable action (no completed answer yet) it falls
	// through to the input as ordinary text.
	empty := d.inputEmpty()
	ctrlShortcut := msg.Mod.Contains(tea.ModCtrl) || msg.Mod.Contains(tea.ModAlt)
	shortcutMode := empty || ctrlShortcut
	switch {
	case key.Matches(msg, d.keyMap.Close), key.Matches(msg, d.keyMap.Cancel):
		return ActionClose{}
	case key.Matches(msg, d.keyMap.Ask):
		return d.submit()
	case key.Matches(msg, d.keyMap.PageUp):
		d.viewport.PageUp()
		return nil
	case key.Matches(msg, d.keyMap.PageDown):
		d.viewport.PageDown()
		return nil
	case key.Matches(msg, d.keyMap.Up):
		d.viewport.ScrollUp(1)
		return nil
	case key.Matches(msg, d.keyMap.Down):
		d.viewport.ScrollDown(1)
		return nil
	case shortcutMode && key.Matches(msg, d.keyMap.Insert):
		if d.canActOnLatest() {
			return ActionSideQuestionInsert{Text: d.LatestAnswer()}
		}
		if ctrlShortcut {
			return nil
		}
	case shortcutMode && key.Matches(msg, d.keyMap.Copy):
		if d.canActOnLatest() {
			return ActionSideQuestionCopy{Text: d.LatestAnswer()}
		}
		if ctrlShortcut {
			return nil
		}
	case shortcutMode && key.Matches(msg, d.keyMap.NewTopic):
		if len(d.turns) > 0 {
			d.ResetTopic()
			return ActionSideQuestionReset{}
		}
		if ctrlShortcut {
			return nil
		}
	}
	var cmd tea.Cmd
	d.input, cmd = d.input.Update(msg)
	d.errText = ""
	d.notice = ""
	return ActionCmd{Cmd: cmd}
}

// HandlesHover implements [HoverDialog].
func (*SideQuestion) HandlesHover() bool { return true }

// ShortHelp implements [help.KeyMap].
func (d *SideQuestion) ShortHelp() []key.Binding {
	if d.loading {
		return []key.Binding{d.keyMap.Cancel, d.keyMap.Close}
	}
	if d.inputEmpty() && d.canActOnLatest() {
		return []key.Binding{d.keyMap.Ask, d.keyMap.Insert, d.keyMap.Copy, d.keyMap.NewTopic, d.keyMap.Close}
	}
	return []key.Binding{d.keyMap.Ask, d.keyMap.Close}
}

// FullHelp implements [help.KeyMap].
func (d *SideQuestion) FullHelp() [][]key.Binding {
	return [][]key.Binding{d.ShortHelp()}
}

func (d *SideQuestion) renderThread(width int) string {
	t := d.com.Styles
	var parts []string
	for _, turn := range d.turns {
		q := util.SanitizeText(turn.Question)
		a := strings.TrimSpace(util.SanitizeText(turn.Answer))
		parts = append(parts,
			t.Dialog.SecondaryText.Width(width).Render("You: "+q),
			t.Dialog.PrimaryText.Width(width).Render(a),
		)
	}
	if d.loading {
		parts = append(parts,
			t.Dialog.SecondaryText.Width(width).Render("You: "+d.pending),
			t.Dialog.PrimaryText.Render(d.spinner.View()+" Asking…"),
		)
	}
	if len(parts) == 0 {
		parts = append(parts, t.Dialog.SecondaryText.Width(width).Render(
			"Ask a quick side question. The main task keeps running and is not interrupted."))
	}
	return strings.Join(parts, "\n\n")
}

// Draw implements [Dialog].
func (d *SideQuestion) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	if area.Empty() {
		return nil
	}
	t := d.com.Styles
	frame := t.Dialog.View
	width := max(0, min(sideQuestionDialogMaxWidth, area.Dx()-frame.GetHorizontalBorderSize()))
	innerWidth := width - frame.GetHorizontalFrameSize()
	if innerWidth <= 0 {
		return nil
	}
	maxHeight := min(sideQuestionDialogMaxHeight, area.Dy())
	if area.Dy() >= 6 {
		maxHeight = min(sideQuestionDialogMaxHeight, area.Dy()-2)
	}

	rc := NewRenderContext(t, width)
	rc.Title = "Side Question (BTW)"

	subtitle := t.Dialog.SecondaryText.Width(innerWidth).Render(
		"Side thread · does not interrupt the main task")

	// Reserve the inline error line so the dialog height stays stable when
	// validation or a request error appears.
	errStyle := t.Dialog.TitleError.Width(innerWidth)
	reservedErr := " "
	errView := errStyle.Render(reservedErr)
	if d.errText != "" {
		errView = errStyle.Render(d.errText)
	}

	helpView := renderDialogHelp(t, &d.help, d, innerWidth)

	// Input (or locked waiting line) and buttons are rendered after the
	// scrollable thread, so compute their heights before sizing the viewport.
	var inputView string
	inputHeight := 1
	if d.loading {
		inputView = t.Dialog.SecondaryText.Width(innerWidth).Render(
			"Waiting for answer… (esc to cancel)")
	} else {
		d.input.SetWidth(dialogInputTextWidth(t, d.input, innerWidth))
		inputView = t.Dialog.InputPrompt.Render(d.input.View())
		inputHeight = lipgloss.Height(inputView)
	}
	buttons := d.actionButtons()
	if hovered := common.HitButtonIndex(d.compositor, d.hoverX, d.hoverY); hovered >= 0 && hovered < len(buttons) {
		buttons[hovered].Hovered = true
	}
	buttonLine := " " + common.ButtonGroup(t, buttons, " ")
	buttonLine = ansi.Truncate(buttonLine, innerWidth, "…")
	buttonHeight := 1

	titleHeight := lipgloss.Height(t.Dialog.Title.Render(" "))
	chrome := frame.GetVerticalFrameSize() + titleHeight +
		lipgloss.Height(subtitle) +
		lipgloss.Height(errView) +
		inputHeight + buttonHeight
	if helpView != "" {
		chrome += lipgloss.Height(helpView)
	}
	if d.notice != "" {
		chrome++
	}
	maxBodyHeight := max(1, maxHeight-chrome)

	thread := d.renderThread(max(1, innerWidth))
	contentHeight := max(1, lipgloss.Height(thread))
	bodyWidth := innerWidth
	if contentHeight > maxBodyHeight && innerWidth > 1 {
		bodyWidth = innerWidth - 1
		thread = d.renderThread(bodyWidth)
		contentHeight = max(1, lipgloss.Height(thread))
	}
	viewportHeight := max(1, min(contentHeight, maxBodyHeight))
	d.viewport.SetWidth(bodyWidth)
	d.viewport.SetHeight(viewportHeight)
	d.viewport.SetContent(thread)
	body := d.viewport.View()
	body = joinScrollbar(t, body, viewportHeight, d.viewport.TotalLineCount(), viewportHeight, d.viewport.YOffset())

	parts := []string{subtitle, body, errView}
	if d.notice != "" {
		parts = append(parts, t.Dialog.SecondaryText.Width(innerWidth).Render(d.notice))
	}
	parts = append(parts, inputView, buttonLine)
	partsBeforeInput := []string{subtitle, body, errView}
	if d.notice != "" {
		partsBeforeInput = append(partsBeforeInput, t.Dialog.SecondaryText.Width(innerWidth).Render(d.notice))
	}

	for _, p := range parts {
		rc.AddPart(p)
	}
	rc.Help = helpView

	view := rc.Render()
	center := dialogCenterRect(area, view)
	d.backdrop.setFrame(area, view)

	// Input position for the cursor and the button row origin for hits.
	contentX := center.Min.X +
		frame.GetMarginLeft() + frame.GetBorderLeftSize() + frame.GetPaddingLeft()
	contentY := center.Min.Y +
		frame.GetMarginTop() + frame.GetBorderTopSize() + frame.GetPaddingTop()
	partsHeight := 0
	for _, p := range partsBeforeInput {
		partsHeight += lipgloss.Height(p)
	}
	inputTop := contentY + titleHeight + partsHeight
	buttonY := inputTop + inputHeight
	d.compositor = nil
	buttonsRect := image.Rect(contentX+1, buttonY, contentX+1+lipgloss.Width(buttonLine), buttonY+1)
	if buttonsRect.In(center) {
		d.compositor = common.ButtonHitCompositor(t, buttons, " ", contentX+1, buttonY)
	}

	var cursor *tea.Cursor
	if !d.loading {
		cursor = d.input.Cursor()
		if cursor != nil {
			cursor.X += contentX +
				t.Dialog.InputPrompt.GetMarginLeft() +
				t.Dialog.InputPrompt.GetBorderLeftSize() +
				t.Dialog.InputPrompt.GetPaddingLeft()
			cursor.Y += inputTop +
				t.Dialog.InputPrompt.GetMarginTop() +
				t.Dialog.InputPrompt.GetBorderTopSize() +
				t.Dialog.InputPrompt.GetPaddingTop()
		}
	}
	uv.NewStyledString(view).Draw(scr, center)
	return cursor
}
