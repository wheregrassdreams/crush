package dialog

import (
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	uv "github.com/charmbracelet/ultraviolet"
)

// QueueEditID is the identifier for the queued prompt edit dialog.
const QueueEditID = "queue_edit"

const queueEditDialogMaxWidth = 72

// QueueEdit edits the text of one pending native queue item.
type QueueEdit struct {
	com    *common.Common
	help   help.Model
	input  textinput.Model
	itemID string
	err    string
	backdrop

	keyMap struct {
		Confirm key.Binding
		Close   key.Binding
	}
}

var (
	_ Dialog         = (*QueueEdit)(nil)
	_ BackdropCloser = (*QueueEdit)(nil)
)

// NewQueueEdit creates the queue item edit dialog prefilled with text.
func NewQueueEdit(com *common.Common, itemID, text string) *QueueEdit {
	d := &QueueEdit{com: com, itemID: itemID}

	h := help.New()
	h.Styles = com.Styles.DialogHelpStyles()
	d.help = h

	d.input = textinput.New()
	d.input.SetVirtualCursor(false)
	d.input.Placeholder = "Queued prompt"
	d.input.SetStyles(com.Styles.TextInput)
	d.input.SetValue(singleLineText(text))
	d.input.CursorEnd()
	d.input.Focus()

	d.keyMap.Confirm = key.NewBinding(
		key.WithKeys("enter", "ctrl+y"),
		key.WithHelp("enter", "save"),
	)
	d.keyMap.Close = CloseKey

	return d
}

func singleLineText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// ID implements Dialog.
func (d *QueueEdit) ID() string { return QueueEditID }

// HandleMsg implements [Dialog].
func (d *QueueEdit) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.MouseClickMsg:
		if d.backdrop.clickedOutside(msg) {
			return ActionClose{}
		}
	case tea.PasteMsg:
		var cmd tea.Cmd
		d.input, cmd = d.input.Update(msg)
		d.err = ""
		return ActionCmd{Cmd: cmd}
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, d.keyMap.Close):
			return ActionClose{}
		case key.Matches(msg, d.keyMap.Confirm):
			content := strings.TrimSpace(d.input.Value())
			if content == "" {
				d.err = "Queued prompt cannot be empty."
				return nil
			}
			return ActionQueueEdit{ItemID: d.itemID, Content: content}
		default:
			var cmd tea.Cmd
			d.input, cmd = d.input.Update(msg)
			d.err = ""
			return ActionCmd{Cmd: cmd}
		}
	}
	return nil
}

// Cursor returns the cursor position relative to the dialog.
func (d *QueueEdit) Cursor() *tea.Cursor {
	return InputCursor(d.com.Styles, d.input.Cursor())
}

// Draw implements [Dialog].
func (d *QueueEdit) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := d.com.Styles
	width := max(0, min(queueEditDialogMaxWidth, area.Dx()))
	innerWidth := width - t.Dialog.View.GetHorizontalFrameSize()

	d.input.SetWidth(innerWidth - t.Dialog.InputPrompt.GetHorizontalFrameSize() - 1)

	rc := NewRenderContext(t, width)
	rc.Title = "Edit Queued Prompt"
	rc.AddPart(t.Dialog.InputPrompt.Render(d.input.View()))
	errStyle := t.Dialog.TitleError.Margin(0, 1).MarginBottom(1).Width(innerWidth - 2)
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

// ShortHelp implements [help.KeyMap].
func (d *QueueEdit) ShortHelp() []key.Binding {
	return []key.Binding{d.keyMap.Confirm, d.keyMap.Close}
}

// FullHelp implements [help.KeyMap].
func (d *QueueEdit) FullHelp() [][]key.Binding {
	return [][]key.Binding{{d.keyMap.Confirm, d.keyMap.Close}}
}

var _ help.KeyMap = (*QueueEdit)(nil)
