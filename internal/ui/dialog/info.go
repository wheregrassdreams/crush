package dialog

import (
	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	uv "github.com/charmbracelet/ultraviolet"
)

// InfoID is the identifier for the read-only information dialog.
const InfoID = "info"

const infoDialogMaxWidth = 84

// Info is a small read-only dialog for client-side facts such as session
// status or reported usage. It closes on enter, escape, q, or a click on
// the backdrop.
type Info struct {
	com   *common.Common
	title string
	body  string
	help  help.Model
	backdrop

	keyMap struct {
		Close key.Binding
	}
}

var (
	_ Dialog         = (*Info)(nil)
	_ BackdropCloser = (*Info)(nil)
)

// NewInfo creates a read-only dialog. body may contain newlines; it is
// wrapped to the dialog's content width.
func NewInfo(com *common.Common, title, body string) *Info {
	d := &Info{com: com, title: title, body: body}

	h := help.New()
	h.Styles = com.Styles.DialogHelpStyles()
	d.help = h

	d.keyMap.Close = CloseKey
	d.keyMap.Close.SetHelp("esc", "close")

	return d
}

// ID implements Dialog.
func (d *Info) ID() string { return InfoID }

// Title returns the dialog heading, for tests and callers that reuse it.
func (d *Info) Title() string { return d.title }

// Body returns the dialog body, for tests.
func (d *Info) Body() string { return d.body }

// HandleMsg implements [Dialog].
func (d *Info) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.MouseClickMsg:
		if d.backdrop.clickedOutside(msg) {
			return ActionClose{}
		}
	case tea.KeyPressMsg:
		if key.Matches(msg, d.keyMap.Close) || msg.String() == "q" || msg.String() == "enter" {
			return ActionClose{}
		}
	}
	return nil
}

// Draw implements [Dialog].
func (d *Info) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := d.com.Styles
	width := max(0, min(infoDialogMaxWidth, area.Dx()-t.Dialog.View.GetHorizontalBorderSize()))
	innerWidth := width - t.Dialog.View.GetHorizontalFrameSize()

	body := t.Dialog.PrimaryText.Width(innerWidth).Render(d.body)

	rc := NewRenderContext(t, width)
	rc.Title = d.title
	rc.AddPart(body)
	rc.Help = renderDialogHelp(t, &d.help, d, innerWidth)

	view := rc.Render()
	d.backdrop.setFrame(area, view)
	DrawCenterCursor(scr, area, view, nil)
	return nil
}

// ShortHelp implements [help.KeyMap].
func (d *Info) ShortHelp() []key.Binding {
	return []key.Binding{d.keyMap.Close}
}

// FullHelp implements [help.KeyMap].
func (d *Info) FullHelp() [][]key.Binding {
	return [][]key.Binding{{d.keyMap.Close}}
}

var _ help.KeyMap = (*Info)(nil)
