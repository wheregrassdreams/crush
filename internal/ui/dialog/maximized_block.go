package dialog

import (
	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	uv "github.com/charmbracelet/ultraviolet"
)

// MaximizedBlockID is the identifier of the transcript block reading
// overlay opened by the menu's Maximize action.
const MaximizedBlockID = "maximized-block"

// maximizedBlockMaxWidth caps the reading overlay so long lines stay
// readable on wide terminals.
const maximizedBlockMaxWidth = 100

// MaximizedBlock shows one transcript block's text in a centered, scrollable
// overlay. Esc and a click on the backdrop close it; the wheel and the
// scroll keys move through content taller than the viewport.
type MaximizedBlock struct {
	com   *common.Common
	title string
	text  string

	viewport viewport.Model
	help     help.Model
	backdrop

	keyMap struct {
		Scroll,
		Up,
		Down,
		PageUp,
		PageDown,
		Home,
		End,
		Close key.Binding
	}
}

var (
	_ Dialog         = (*MaximizedBlock)(nil)
	_ BackdropCloser = (*MaximizedBlock)(nil)
	_ help.KeyMap    = (*MaximizedBlock)(nil)
)

// NewMaximizedBlock creates a scrollable overlay showing text. An empty
// title falls back to "Maximized Block".
func NewMaximizedBlock(com *common.Common, title, text string) *MaximizedBlock {
	if title == "" {
		title = "Maximized Block"
	}
	d := &MaximizedBlock{
		com:      com,
		title:    title,
		text:     text,
		viewport: viewport.New(),
	}
	h := help.New()
	h.Styles = com.Styles.DialogHelpStyles()
	d.help = h

	d.keyMap.Scroll = key.NewBinding(
		key.WithKeys("up", "down", "j", "k", "pgup", "pgdown", "home", "end"),
		key.WithHelp("↑↓/pgup pgdn", "scroll"),
	)
	d.keyMap.Up = key.NewBinding(key.WithKeys("up", "k"))
	d.keyMap.Down = key.NewBinding(key.WithKeys("down", "j"))
	d.keyMap.PageUp = key.NewBinding(key.WithKeys("pgup", "b"))
	d.keyMap.PageDown = key.NewBinding(key.WithKeys("pgdown", "space", "f"))
	d.keyMap.Home = key.NewBinding(key.WithKeys("home", "g"))
	d.keyMap.End = key.NewBinding(key.WithKeys("end", "G"))
	d.keyMap.Close = CloseKey
	return d
}

// ID implements [Dialog].
func (*MaximizedBlock) ID() string { return MaximizedBlockID }

// Title returns the overlay heading, for tests and callers.
func (d *MaximizedBlock) Title() string { return d.title }

// Text returns the captured block text shown by the overlay.
func (d *MaximizedBlock) Text() string { return d.text }

// HandleMsg implements [Dialog].
func (d *MaximizedBlock) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.MouseClickMsg:
		if d.backdrop.clickedOutside(msg) {
			return ActionClose{}
		}
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, d.keyMap.Close):
			return ActionClose{}
		case key.Matches(msg, d.keyMap.PageUp):
			d.viewport.PageUp()
		case key.Matches(msg, d.keyMap.PageDown):
			d.viewport.PageDown()
		case key.Matches(msg, d.keyMap.Home):
			d.viewport.GotoTop()
		case key.Matches(msg, d.keyMap.End):
			d.viewport.GotoBottom()
		case key.Matches(msg, d.keyMap.Up):
			d.viewport.ScrollUp(1)
		case key.Matches(msg, d.keyMap.Down):
			d.viewport.ScrollDown(1)
		}
	case common.CoalescedWheelMsg:
		// The overlay is modal, so any wheel event scrolls its body
		// rather than the transcript behind it.
		lines := common.WheelLines(msg.DeltaY)
		switch {
		case lines < 0:
			d.viewport.ScrollUp(-lines)
		case lines > 0:
			d.viewport.ScrollDown(lines)
		}
	}
	return nil
}

// ShortHelp implements [help.KeyMap].
func (d *MaximizedBlock) ShortHelp() []key.Binding {
	return []key.Binding{d.keyMap.Scroll, d.keyMap.Close}
}

// FullHelp implements [help.KeyMap].
func (d *MaximizedBlock) FullHelp() [][]key.Binding {
	return [][]key.Binding{{d.keyMap.Scroll, d.keyMap.Close}}
}

// Draw implements [Dialog]. It sizes the wrapped body to the terminal,
// reserves a scrollbar column when the content overflows, and records the
// painted frame so an outside click can dismiss it.
func (d *MaximizedBlock) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	if area.Empty() {
		return nil
	}
	t := d.com.Styles
	frameH := t.Dialog.View.GetHorizontalFrameSize()
	frameV := t.Dialog.View.GetVerticalFrameSize()

	width := min(maximizedBlockMaxWidth, area.Dx())
	innerWidth := width - frameH
	if innerWidth <= 0 {
		width = min(area.Dx(), frameH+1)
		innerWidth = max(0, width-frameH)
	}
	if innerWidth <= 0 {
		return nil
	}

	helpView := renderDialogHelp(t, &d.help, d, innerWidth)
	titleHeight := t.Dialog.Title.GetVerticalFrameSize() + titleContentHeight
	chrome := frameV + titleHeight + helpHeight(helpView)

	maxTotalHeight := area.Dy()
	if area.Dy() >= 6 {
		maxTotalHeight = area.Dy() - 2 // Leave a breathing row top and bottom.
	}
	maxBodyHeight := max(1, maxTotalHeight-chrome)

	bodyWidth := innerWidth
	wrapped := t.Dialog.PrimaryText.Width(bodyWidth).Render(d.text)
	contentHeight := max(1, linesHeight(wrapped))
	if contentHeight > maxBodyHeight && innerWidth > 1 {
		// Reserve one column for the scrollbar we are about to paint.
		bodyWidth = innerWidth - 1
		wrapped = t.Dialog.PrimaryText.Width(bodyWidth).Render(d.text)
		contentHeight = max(1, linesHeight(wrapped))
	}

	viewportHeight := max(1, min(contentHeight, maxBodyHeight))
	d.viewport.SetWidth(bodyWidth)
	d.viewport.SetHeight(viewportHeight)
	d.viewport.SetContent(wrapped)
	d.viewport.SetYOffset(d.viewport.YOffset())

	bodyView := d.viewport.View()
	bodyView = joinScrollbar(
		t,
		bodyView,
		viewportHeight,
		d.viewport.TotalLineCount(),
		viewportHeight,
		d.viewport.YOffset(),
	)

	rc := NewRenderContext(t, width)
	rc.Title = d.title
	rc.AddPart(bodyView)
	rc.Help = helpView
	view := rc.Render()

	d.backdrop.setFrame(area, view)
	DrawCenter(scr, area, view)
	return nil
}

// helpHeight returns the rendered height of a help footer line.
func helpHeight(view string) int {
	if view == "" {
		return 0
	}
	return 1
}

// linesHeight returns the number of lines in s, counting an empty string as
// one line so a block always has a body row.
func linesHeight(s string) int {
	if s == "" {
		return 1
	}
	n := 1
	for i := range len(s) {
		if s[i] == '\n' {
			n++
		}
	}
	return n
}
