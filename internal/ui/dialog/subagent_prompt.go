package dialog

import (
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
)

// SubagentPromptID is the identifier for the subagent follow-up prompt
// dialog.
const SubagentPromptID = "subagent-prompt"

const (
	subagentPromptDialogMaxWidth = 72

	// SubagentPromptDeliveryQueue queues the follow-up for the child's next
	// turn, while SubagentPromptDeliverySteer steers its active turn.
	SubagentPromptDeliveryQueue = "queue"
	SubagentPromptDeliverySteer = "steer"
)

// SubagentPrompt collects one follow-up text prompt for a sideband child
// session. It sits on top of the transcript overlay; the model sends the
// prompt through the workspace's SubagentControlHost and reports failures
// back inline so the user's text is not lost.
type SubagentPrompt struct {
	com             *common.Common
	parentSessionID string
	subagent        workspace.Subagent
	delivery        string
	submitting      bool

	help  help.Model
	input textinput.Model
	err   string
	backdrop

	keyMap struct {
		Confirm,
		ToggleDelivery,
		Close key.Binding
	}
}

var (
	_ Dialog         = (*SubagentPrompt)(nil)
	_ BackdropCloser = (*SubagentPrompt)(nil)
	_ help.KeyMap    = (*SubagentPrompt)(nil)
)

// NewSubagentPrompt creates the follow-up prompt dialog for one child. The
// delivery defaults to queue; tab switches to steer.
func NewSubagentPrompt(com *common.Common, parentSessionID string, subagent workspace.Subagent) *SubagentPrompt {
	d := &SubagentPrompt{
		com:             com,
		parentSessionID: parentSessionID,
		subagent:        subagent,
		delivery:        SubagentPromptDeliveryQueue,
	}

	h := help.New()
	h.Styles = com.Styles.DialogHelpStyles()
	d.help = h

	d.input = textinput.New()
	d.input.SetVirtualCursor(false)
	d.input.Placeholder = "Follow-up prompt"
	d.input.SetStyles(com.Styles.TextInput)
	d.input.Focus()

	d.keyMap.Confirm = key.NewBinding(
		key.WithKeys("enter", "ctrl+y"),
		key.WithHelp("enter", "send"),
	)
	d.keyMap.ToggleDelivery = key.NewBinding(
		key.WithKeys("tab"),
		key.WithHelp("tab", "switch delivery"),
	)
	d.keyMap.Close = CloseKey
	d.keyMap.Close.SetHelp("esc", "cancel")

	return d
}

// ID implements Dialog.
func (*SubagentPrompt) ID() string { return SubagentPromptID }

// Subagent returns the child this prompt targets.
func (d *SubagentPrompt) Subagent() workspace.Subagent { return d.subagent }

// Delivery returns the selected delivery mode, "queue" or "steer".
func (d *SubagentPrompt) Delivery() string { return d.delivery }

// Text returns the trimmed prompt text currently entered.
func (d *SubagentPrompt) Text() string { return strings.TrimSpace(d.input.Value()) }

// ErrText returns the inline error, if any.
func (d *SubagentPrompt) ErrText() string { return d.err }

// Submitting reports whether a prompt request is in flight.
func (d *SubagentPrompt) Submitting() bool { return d.submitting }

// SetSubmitting marks a prompt request in flight and clears stale errors.
func (d *SubagentPrompt) SetSubmitting(submitting bool) {
	d.submitting = submitting
	if submitting {
		d.err = ""
	}
}

// SetError records an inline error from a failed request.
func (d *SubagentPrompt) SetError(errText string) {
	d.err = strings.TrimSpace(errText)
}

// HandleMsg implements Dialog.
func (d *SubagentPrompt) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.MouseClickMsg:
		if d.backdrop.clickedOutside(msg) {
			return ActionClose{}
		}
	case tea.PasteMsg:
		if d.submitting {
			return nil
		}
		var cmd tea.Cmd
		d.input, cmd = d.input.Update(msg)
		d.err = ""
		return ActionCmd{Cmd: cmd}
	case tea.KeyPressMsg:
		if d.submitting {
			if key.Matches(msg, d.keyMap.Close) {
				return ActionClose{}
			}
			return nil
		}
		switch {
		case key.Matches(msg, d.keyMap.Close):
			return ActionClose{}
		case key.Matches(msg, d.keyMap.ToggleDelivery):
			if d.delivery == SubagentPromptDeliverySteer {
				d.delivery = SubagentPromptDeliveryQueue
			} else {
				d.delivery = SubagentPromptDeliverySteer
			}
			d.err = ""
			return nil
		case key.Matches(msg, d.keyMap.Confirm):
			text := d.Text()
			if text == "" {
				d.err = "Follow-up prompt cannot be empty."
				return nil
			}
			d.err = ""
			d.submitting = true
			return ActionSubagentPrompt{
				ParentSessionID: d.parentSessionID,
				ChildSessionID:  d.subagent.SessionID,
				ChildLabel:      subagentPromptLabel(d.subagent),
				Text:            text,
				Delivery:        d.delivery,
			}
		default:
			var cmd tea.Cmd
			d.input, cmd = d.input.Update(msg)
			d.err = ""
			return ActionCmd{Cmd: cmd}
		}
	}
	return nil
}

// Cursor returns the cursor position relative to the dialog. While a request
// is in flight the input is locked, so the caret is hidden.
func (d *SubagentPrompt) Cursor() *tea.Cursor {
	if d.submitting {
		return nil
	}
	return InputCursor(d.com.Styles, d.input.Cursor())
}

// Draw implements Dialog.
func (d *SubagentPrompt) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := d.com.Styles
	width := max(0, min(subagentPromptDialogMaxWidth, area.Dx()))
	innerWidth := width - t.Dialog.View.GetHorizontalFrameSize()

	d.input.SetWidth(dialogInputTextWidth(t, d.input, innerWidth))

	labelView := t.Dialog.SecondaryText.Width(innerWidth).Render(
		"Follow up with " + subagentPromptLabel(d.subagent),
	)
	delivery := "Delivery: " + d.delivery
	if d.submitting {
		delivery = "Sending…"
	} else if d.delivery == SubagentPromptDeliveryQueue {
		delivery += " (tab to switch to steer)"
	} else {
		delivery += " (tab to switch to queue)"
	}
	deliveryView := t.Dialog.SecondaryText.Width(innerWidth).Render(delivery)

	rc := NewRenderContext(t, width)
	rc.Title = "Prompt Subagent"
	rc.AddPart(labelView)
	rc.AddPart(t.Dialog.InputPrompt.Render(d.input.View()))
	rc.AddPart(deliveryView)
	// Reserve the error line so the dialog height does not jump when
	// validation or a failed request fills it.
	errStyle := t.Dialog.TitleError.Margin(0, 1).MarginBottom(1).Width(max(0, innerWidth-2))
	reservedErrHeight := lipgloss.Height(errStyle.Render(" "))
	if d.err != "" {
		rc.AddPart(errStyle.Height(reservedErrHeight).Render(d.err))
	} else {
		rc.AddPart(errStyle.Height(reservedErrHeight).Render(""))
	}
	rc.Help = renderDialogHelp(t, &d.help, d, innerWidth)

	view := rc.Render()
	d.backdrop.setFrame(area, view)
	cur := d.Cursor()
	DrawCenterCursor(scr, area, view, cur)
	return cur
}

func subagentPromptLabel(subagent workspace.Subagent) string {
	for _, candidate := range []string{subagent.Title, subagent.Description, subagent.SessionID} {
		if label := strings.TrimSpace(candidate); label != "" {
			return label
		}
	}
	return "subagent"
}

// ShortHelp implements help.KeyMap.
func (d *SubagentPrompt) ShortHelp() []key.Binding {
	if d.submitting {
		return []key.Binding{d.keyMap.Close}
	}
	return []key.Binding{d.keyMap.Confirm, d.keyMap.ToggleDelivery, d.keyMap.Close}
}

// FullHelp implements help.KeyMap.
func (d *SubagentPrompt) FullHelp() [][]key.Binding {
	if d.submitting {
		return [][]key.Binding{{d.keyMap.Close}}
	}
	return [][]key.Binding{{d.keyMap.Confirm, d.keyMap.ToggleDelivery}, {d.keyMap.Close}}
}
