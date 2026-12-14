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

// RenameSessionID is the identifier for the session rename dialog.
const RenameSessionID = "rename_session"

const renameSessionDialogMaxWidth = 60

// RenameSession prompts for a new session title. The title is stored by the
// workspace as a local override, exactly like the sessions dialog's rename.
type RenameSession struct {
	com   *common.Common
	help  help.Model
	input textinput.Model
	err   string
	backdrop

	keyMap struct {
		Confirm key.Binding
		Close   key.Binding
	}
}

var (
	_ Dialog         = (*RenameSession)(nil)
	_ BackdropCloser = (*RenameSession)(nil)
)

// NewRenameSession creates the rename dialog, prefilled with the current
// title.
func NewRenameSession(com *common.Common, title string) *RenameSession {
	d := &RenameSession{com: com}

	h := help.New()
	h.Styles = com.Styles.DialogHelpStyles()
	d.help = h

	d.input = textinput.New()
	d.input.SetVirtualCursor(false)
	d.input.Placeholder = "Session title"
	d.input.SetStyles(com.Styles.TextInput)
	d.input.SetValue(title)
	d.input.CursorEnd()
	d.input.Focus()

	d.keyMap.Confirm = key.NewBinding(
		key.WithKeys("enter", "ctrl+y"),
		key.WithHelp("enter", "rename"),
	)
	d.keyMap.Close = CloseKey

	return d
}

// ID implements Dialog.
func (d *RenameSession) ID() string { return RenameSessionID }

// HandleMsg implements [Dialog].
func (d *RenameSession) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.MouseClickMsg:
		if d.backdrop.clickedOutside(msg) {
			return ActionClose{}
		}
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, d.keyMap.Close):
			return ActionClose{}
		case key.Matches(msg, d.keyMap.Confirm):
			title := strings.TrimSpace(d.input.Value())
			if title == "" {
				d.err = "Session title cannot be empty."
				return nil
			}
			return ActionRenameSession{Title: title}
		default:
			var cmd tea.Cmd
			d.input, cmd = d.input.Update(msg)
			d.err = ""
			return ActionCmd{cmd}
		}
	}
	return nil
}

// Cursor returns the cursor position relative to the dialog.
func (d *RenameSession) Cursor() *tea.Cursor {
	return InputCursor(d.com.Styles, d.input.Cursor())
}

// Draw implements [Dialog].
func (d *RenameSession) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := d.com.Styles
	width := max(0, min(renameSessionDialogMaxWidth, area.Dx()))
	innerWidth := width - t.Dialog.View.GetHorizontalFrameSize()

	d.input.SetWidth(innerWidth - t.Dialog.InputPrompt.GetHorizontalFrameSize() - 1)

	rc := NewRenderContext(t, width)
	rc.Title = "Rename Session"
	rc.AddPart(t.Dialog.InputPrompt.Render(d.input.View()))
	// Reserve the error line so the dialog height does not jump when the
	// empty-title validation fires.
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
func (d *RenameSession) ShortHelp() []key.Binding {
	return []key.Binding{d.keyMap.Confirm, d.keyMap.Close}
}

// FullHelp implements [help.KeyMap].
func (d *RenameSession) FullHelp() [][]key.Binding {
	return [][]key.Binding{{d.keyMap.Confirm, d.keyMap.Close}}
}

var _ help.KeyMap = (*RenameSession)(nil)
