package dialog

import (
	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/charmbracelet/crush/internal/ui/common"
	uv "github.com/charmbracelet/ultraviolet"
)

// RewindConfirmID is the identifier for the rewind confirmation dialog.
const RewindConfirmID = "rewind-confirm"

const (
	rewindConfirmMaxWidth = 64
	rewindConfirmMessage  = "This drops the selected prompt's turn and every later turn from a new branch. The current session stays in the session list, and the selected prompt is put back in the composer for editing."
)

// RewindConfirm asks the user to confirm dropping a turn and everything
// after it before the UI replaces the active session with a rewound branch.
// The default choice is Cancel, and the dialog is modal: only an explicit
// choice confirms or dismisses it.
type RewindConfirm struct {
	com       *common.Common
	help      help.Model
	sessionID string
	messageID string
	prompt    string

	selectedNo bool
	hoverX     int
	hoverY     int
	compositor *lipgloss.Compositor

	keyMap struct {
		LeftRight,
		EnterSpace,
		Yes,
		No,
		Tab,
		Close key.Binding
	}
}

var (
	_ Dialog      = (*RewindConfirm)(nil)
	_ HoverDialog = (*RewindConfirm)(nil)
	_ help.KeyMap = (*RewindConfirm)(nil)
)

// NewRewindConfirm creates a confirmation dialog for rewinding sessionID to
// messageID. prompt is the selected user prompt snapshot used if the backend
// returns no restored text.
func NewRewindConfirm(com *common.Common, sessionID, messageID, prompt string) *RewindConfirm {
	d := &RewindConfirm{
		com:        com,
		sessionID:  sessionID,
		messageID:  messageID,
		prompt:     prompt,
		selectedNo: true,
	}
	h := help.New()
	h.Styles = com.Styles.DialogHelpStyles()
	d.help = h

	d.keyMap.LeftRight = key.NewBinding(
		key.WithKeys("left", "right", "h", "l"),
		key.WithHelp("←/→", "switch options"),
	)
	d.keyMap.EnterSpace = key.NewBinding(
		key.WithKeys("enter", " ", "space"),
		key.WithHelp("enter/space", "confirm"),
	)
	d.keyMap.Yes = key.NewBinding(
		key.WithKeys("y", "Y"),
		key.WithHelp("y", "rewind"),
	)
	d.keyMap.No = key.NewBinding(
		key.WithKeys("n", "N"),
		key.WithHelp("n", "cancel"),
	)
	d.keyMap.Tab = key.NewBinding(
		key.WithKeys("tab"),
		key.WithHelp("tab", "switch options"),
	)
	d.keyMap.Close = CloseKey
	return d
}

// ID implements [Dialog].
func (*RewindConfirm) ID() string { return RewindConfirmID }

// HandlesHover implements [HoverDialog]. The buttons highlight under the
// pointer.
func (*RewindConfirm) HandlesHover() bool { return true }

// HandleMsg implements [Dialog].
func (d *RewindConfirm) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.MouseMotionMsg:
		d.hoverX, d.hoverY = msg.X, msg.Y
	case tea.MouseClickMsg:
		return d.handleMouseClick(msg)
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, d.keyMap.Yes):
			return d.confirm()
		case key.Matches(msg, d.keyMap.No, d.keyMap.Close):
			return ActionClose{}
		case key.Matches(msg, d.keyMap.LeftRight, d.keyMap.Tab):
			d.selectedNo = !d.selectedNo
		case key.Matches(msg, d.keyMap.EnterSpace):
			if d.selectedNo {
				return ActionClose{}
			}
			return d.confirm()
		}
	}
	return nil
}

// handleMouseClick activates the clicked button. Clicking outside the
// buttons does nothing so a stray click cannot confirm a destructive action.
func (d *RewindConfirm) handleMouseClick(msg tea.MouseClickMsg) Action {
	if msg.Button != tea.MouseLeft {
		return nil
	}
	switch common.HitButtonIndex(d.compositor, msg.X, msg.Y) {
	case 0:
		d.selectedNo = false
		return d.confirm()
	case 1:
		d.selectedNo = true
		return ActionClose{}
	}
	return nil
}

// confirm returns the action carrying the snapshot captured at open time.
func (d *RewindConfirm) confirm() Action {
	return ActionConfirmRewind{
		SessionID: d.sessionID,
		MessageID: d.messageID,
		Prompt:    d.prompt,
	}
}

// Draw implements [Dialog].
func (d *RewindConfirm) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := d.com.Styles
	frame := t.Dialog.View
	buttonOpts := []common.ButtonOpts{
		{Text: "Rewind", Selected: !d.selectedNo, Padding: 3, UnderlineIndex: 0},
		{Text: "Cancel", Selected: d.selectedNo, Padding: 3, UnderlineIndex: 0},
	}
	if hovered := common.HitButtonIndex(d.compositor, d.hoverX, d.hoverY); hovered >= 0 {
		buttonOpts[hovered].Hovered = true
	}
	buttons := common.ButtonGroup(t, buttonOpts, " ")
	// The width leaves room for the buttons while still clamping to the
	// drawable area, so narrow terminals never wrap the button row.
	minWidth := lipgloss.Width(buttons) + frame.GetHorizontalFrameSize() + 1
	maxWidth := max(0, area.Dx()-frame.GetHorizontalFrameSize())
	width := max(0, min(max(rewindConfirmMaxWidth, minWidth), maxWidth))
	innerWidth := max(0, width-frame.GetHorizontalFrameSize())

	message := t.Dialog.PrimaryText.Width(innerWidth).Render(rewindConfirmMessage)
	buttonLine := " " + buttons

	rc := NewRenderContext(t, width)
	rc.Title = "Rewind here?"
	rc.Gap = 1
	rc.AddPart(message)
	rc.AddPart(buttonLine)
	rc.Help = renderDialogHelp(t, &d.help, d, innerWidth)

	view := rc.Render()
	center := dialogCenterRect(area, view)

	// Compute the button row's screen position from the same structure
	// RenderContext just rendered: View frame, title, one gap line, the
	// wrapped message block, and another gap line before the buttons.
	contentX := center.Min.X +
		frame.GetMarginLeft() + frame.GetBorderLeftSize() + frame.GetPaddingLeft()
	contentY := center.Min.Y +
		frame.GetMarginTop() + frame.GetBorderTopSize() + frame.GetPaddingTop()
	titleHeight := lipgloss.Height(t.Dialog.Title.Render(" "))
	buttonsX := contentX + 1
	buttonsY := contentY + titleHeight + rc.Gap + lipgloss.Height(message) + rc.Gap

	DrawCenterCursor(scr, area, view, nil)
	d.compositor = common.ButtonHitCompositor(t, buttonOpts, " ", buttonsX, buttonsY)
	return nil
}

// ShortHelp implements [help.KeyMap].
func (d *RewindConfirm) ShortHelp() []key.Binding {
	return []key.Binding{
		d.keyMap.LeftRight,
		d.keyMap.EnterSpace,
		d.keyMap.No,
	}
}

// FullHelp implements [help.KeyMap].
func (d *RewindConfirm) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{d.keyMap.LeftRight, d.keyMap.EnterSpace, d.keyMap.Yes, d.keyMap.No},
		{d.keyMap.Tab, d.keyMap.Close},
	}
}
