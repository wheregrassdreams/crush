package dialog

import (
	"image"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// RecapID is the identifier for the native recap dialog.
const RecapID = "recap"

const (
	recapDialogMaxWidth  = 84
	recapDialogMaxHeight = 24
)

// Recap shows a session recap with loading, error and result states. It is
// populated by the UI event loop: opening starts a request, and the result or
// error is applied through SetResult or SetError.
type Recap struct {
	com *common.Common

	loading bool
	summary string
	title   string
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
		ApplyTitle,
		Copy,
		Retry,
		Close,
		Up,
		Down,
		PageUp,
		PageDown key.Binding
	}
}

var (
	_ Dialog         = (*Recap)(nil)
	_ HoverDialog    = (*Recap)(nil)
	_ BackdropCloser = (*Recap)(nil)
	_ help.KeyMap    = (*Recap)(nil)
)

// NewRecap creates a recap dialog in the loading state.
func NewRecap(com *common.Common) *Recap {
	d := &Recap{com: com, loading: true}
	h := help.New()
	h.Styles = com.Styles.DialogHelpStyles()
	d.help = h

	d.spinner = spinner.New()
	d.spinner.Spinner = spinner.Dot
	d.spinner.Style = com.Styles.Dialog.Spinner
	d.viewport = viewport.New()

	d.keyMap.ApplyTitle = key.NewBinding(
		key.WithKeys("a"),
		key.WithHelp("a", "apply title"),
	)
	d.keyMap.Copy = key.NewBinding(
		key.WithKeys("c"),
		key.WithHelp("c", "copy"),
	)
	d.keyMap.Retry = key.NewBinding(
		key.WithKeys("r"),
		key.WithHelp("r", "retry"),
	)
	d.keyMap.Close = CloseKey
	d.keyMap.Close.SetHelp("esc", "close")
	d.keyMap.Up = key.NewBinding(key.WithKeys("up", "k"))
	d.keyMap.Down = key.NewBinding(key.WithKeys("down", "j"))
	d.keyMap.PageUp = key.NewBinding(key.WithKeys("pgup"))
	d.keyMap.PageDown = key.NewBinding(key.WithKeys("pgdown"))
	return d
}

// ID implements [Dialog].
func (*Recap) ID() string { return RecapID }

// Loading reports whether a recap request is in flight.
func (d *Recap) Loading() bool { return d.loading }

// Summary returns the displayed summary.
func (d *Recap) Summary() string { return d.summary }

// SuggestedTitle returns the suggested session title, if any.
func (d *Recap) SuggestedTitle() string { return d.title }

// Error returns the inline error text, if any.
func (d *Recap) Error() string { return d.errText }

// StartLoading enters the loading state, clearing any previous result or
// error, and returns the spinner tick command.
func (d *Recap) StartLoading() tea.Cmd {
	d.loading = true
	d.summary = ""
	d.title = ""
	d.errText = ""
	d.notice = ""
	d.backdrop.frame = image.Rectangle{}
	d.viewport.GotoTop()
	return d.spinner.Tick
}

// SetResult shows a completed recap.
func (d *Recap) SetResult(result workspace.RecapResult) {
	d.loading = false
	d.errText = ""
	d.summary = util.SanitizeText(strings.TrimSpace(result.Summary))
	d.title = strings.TrimSpace(result.Title)
	d.viewport.GotoTop()
}

// SetError shows an inline error while keeping the dialog open for retry or
// close.
func (d *Recap) SetError(errText string) {
	d.loading = false
	d.summary = ""
	d.title = ""
	d.errText = util.SanitizeText(strings.TrimSpace(errText))
}

// SetNotice shows a short secondary note, such as a copied or renamed status.
func (d *Recap) SetNotice(notice string) {
	d.notice = util.SanitizeText(strings.TrimSpace(notice))
}

// HasResult reports whether a completed recap is displayed.
func (d *Recap) HasResult() bool {
	return !d.loading && d.summary != ""
}

func (d *Recap) actionButtons() []common.ButtonOpts {
	if d.loading {
		return []common.ButtonOpts{{Text: "Close", Padding: 2, UnderlineIndex: 0}}
	}
	if d.errText != "" {
		return []common.ButtonOpts{
			{Text: "Retry", Padding: 2, UnderlineIndex: 0},
			{Text: "Close", Padding: 2, UnderlineIndex: 0},
		}
	}
	var buttons []common.ButtonOpts
	if d.title != "" {
		buttons = append(buttons, common.ButtonOpts{Text: "Apply title", Padding: 2, UnderlineIndex: 0})
	}
	buttons = append(buttons,
		common.ButtonOpts{Text: "Copy summary", Padding: 2, UnderlineIndex: 0},
		common.ButtonOpts{Text: "Retry", Padding: 2, UnderlineIndex: 0},
		common.ButtonOpts{Text: "Close", Padding: 2, UnderlineIndex: 0},
	)
	return buttons
}

// buttonAction maps a button index from the current state to an Action.
func (d *Recap) buttonAction(index int) Action {
	buttons := d.actionButtons()
	if index < 0 || index >= len(buttons) {
		return nil
	}
	label := buttons[index].Text
	switch label {
	case "Apply title":
		return ActionRecapApplyTitle{Title: d.title}
	case "Copy summary":
		return ActionRecapCopy{Text: d.summary}
	case "Retry":
		return ActionRecapRetry{}
	case "Close":
		return ActionClose{}
	}
	return nil
}

// HandleMsg implements [Dialog].
func (d *Recap) HandleMsg(msg tea.Msg) Action {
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
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, d.keyMap.Close):
			return ActionClose{}
		case key.Matches(msg, d.keyMap.PageUp):
			if !d.loading {
				d.viewport.PageUp()
			}
		case key.Matches(msg, d.keyMap.PageDown):
			if !d.loading {
				d.viewport.PageDown()
			}
		case key.Matches(msg, d.keyMap.Up):
			if !d.loading {
				d.viewport.ScrollUp(1)
			}
		case key.Matches(msg, d.keyMap.Down):
			if !d.loading {
				d.viewport.ScrollDown(1)
			}
		case key.Matches(msg, d.keyMap.Retry):
			if !d.loading {
				return ActionRecapRetry{}
			}
		case key.Matches(msg, d.keyMap.ApplyTitle):
			if !d.loading && d.errText == "" && d.title != "" {
				return ActionRecapApplyTitle{Title: d.title}
			}
		case key.Matches(msg, d.keyMap.Copy):
			if !d.loading && d.errText == "" && d.summary != "" {
				return ActionRecapCopy{Text: d.summary}
			}
		}
	}
	return nil
}

// HandlesHover implements [HoverDialog].
func (*Recap) HandlesHover() bool { return true }

// ShortHelp implements [help.KeyMap].
func (d *Recap) ShortHelp() []key.Binding {
	if d.loading {
		return []key.Binding{d.keyMap.Close}
	}
	if d.errText != "" {
		return []key.Binding{d.keyMap.Retry, d.keyMap.Close}
	}
	binds := []key.Binding{}
	if d.title != "" {
		binds = append(binds, d.keyMap.ApplyTitle)
	}
	binds = append(binds, d.keyMap.Copy, d.keyMap.Retry, d.keyMap.Close)
	return binds
}

// FullHelp implements [help.KeyMap].
func (d *Recap) FullHelp() [][]key.Binding {
	return [][]key.Binding{d.ShortHelp()}
}

func (d *Recap) renderSummaryMarkdown(width int) string {
	if d.summary == "" {
		return ""
	}
	r := common.MarkdownRenderer(d.com.Styles, width)
	mu := common.LockMarkdownRenderer(r)
	mu.Lock()
	out, err := r.Render(d.summary)
	mu.Unlock()
	if err != nil {
		return d.com.Styles.Dialog.PrimaryText.Width(width).Render(d.summary)
	}
	return strings.TrimSpace(out)
}

// Draw implements [Dialog].
func (d *Recap) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	if area.Empty() {
		return nil
	}
	t := d.com.Styles
	frame := t.Dialog.View

	width := max(0, min(recapDialogMaxWidth, area.Dx()-frame.GetHorizontalBorderSize()))
	innerWidth := width - frame.GetHorizontalFrameSize()
	if innerWidth <= 0 {
		return nil
	}

	maxHeight := min(recapDialogMaxHeight, area.Dy())
	if area.Dy() >= 6 {
		maxHeight = min(recapDialogMaxHeight, area.Dy()-2)
	}

	rc := NewRenderContext(t, width)
	rc.Title = "Recap"

	titleView := ""
	if !d.loading && d.errText == "" && d.title != "" {
		titleView = t.Dialog.SecondaryText.Width(innerWidth).Render("Suggested title: " + d.title)
	}

	helpView := renderDialogHelp(t, &d.help, d, innerWidth)
	titleHeight := lipgloss.Height(t.Dialog.Title.Render(" "))
	chrome := frame.GetVerticalFrameSize() + titleHeight + 1 // +1 button row
	if titleView != "" {
		chrome += lipgloss.Height(titleView)
	}
	if d.notice != "" {
		chrome++
	}
	if helpView != "" {
		chrome += lipgloss.Height(helpView)
	}
	maxBodyHeight := max(1, maxHeight-chrome)

	var body string
	switch {
	case d.loading:
		body = t.Dialog.PrimaryText.Render(d.spinner.View() + " Generating recap…")
	case d.errText != "":
		body = t.Dialog.TitleError.Width(innerWidth).Render(d.errText)
	default:
		markdownWidth := max(1, innerWidth)
		content := d.renderSummaryMarkdown(markdownWidth)
		if content == "" {
			content = t.Dialog.SecondaryText.Render("(empty recap)")
		}
		contentHeight := max(1, lipgloss.Height(content))
		if contentHeight > maxBodyHeight && innerWidth > 1 {
			markdownWidth = innerWidth - 1
			content = d.renderSummaryMarkdown(markdownWidth)
			content = t.Dialog.PrimaryText.Width(markdownWidth).Render(content)
			contentHeight = max(1, lipgloss.Height(content))
		}
		viewportHeight := max(1, min(contentHeight, maxBodyHeight))
		d.viewport.SetWidth(markdownWidth)
		d.viewport.SetHeight(viewportHeight)
		d.viewport.SetContent(content)
		d.viewport.SetYOffset(d.viewport.YOffset())
		body = d.viewport.View()
		body = joinScrollbar(t, body, viewportHeight, d.viewport.TotalLineCount(), viewportHeight, d.viewport.YOffset())
	}

	parts := []string{}
	partsBeforeButton := []string{}
	if titleView != "" {
		parts = append(parts, titleView)
		partsBeforeButton = append(partsBeforeButton, titleView)
	}
	parts = append(parts, body)
	partsBeforeButton = append(partsBeforeButton, body)
	if d.notice != "" {
		noticeView := t.Dialog.SecondaryText.Width(innerWidth).Render(d.notice)
		parts = append(parts, noticeView)
		partsBeforeButton = append(partsBeforeButton, noticeView)
	}

	buttons := d.actionButtons()
	if hovered := common.HitButtonIndex(d.compositor, d.hoverX, d.hoverY); hovered >= 0 && hovered < len(buttons) {
		buttons[hovered].Hovered = true
	}
	buttonLine := " " + common.ButtonGroup(t, buttons, " ")
	buttonLine = ansi.Truncate(buttonLine, innerWidth, "…")
	parts = append(parts, buttonLine)
	for _, p := range parts {
		rc.AddPart(p)
	}
	rc.Help = helpView

	view := rc.Render()
	center := dialogCenterRect(area, view)
	d.backdrop.setFrame(area, view)

	contentX := center.Min.X +
		frame.GetMarginLeft() + frame.GetBorderLeftSize() + frame.GetPaddingLeft()
	contentY := center.Min.Y +
		frame.GetMarginTop() + frame.GetBorderTopSize() + frame.GetPaddingTop()
	partsHeight := 0
	for _, p := range partsBeforeButton {
		partsHeight += lipgloss.Height(p)
	}
	buttonY := contentY + titleHeight + partsHeight
	d.compositor = nil
	buttonsRect := image.Rect(contentX+1, buttonY, contentX+1+lipgloss.Width(buttonLine), buttonY+1)
	if buttonsRect.In(center) {
		d.compositor = common.ButtonHitCompositor(t, buttons, " ", contentX+1, buttonY)
	}

	DrawCenter(scr, area, view)
	return nil
}
