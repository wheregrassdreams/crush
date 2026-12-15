package dialog

import (
	"image"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	uv "github.com/charmbracelet/ultraviolet"
)

// MessageActionsID is the identifier for the transcript block action menu.
const MessageActionsID = "message-actions"

// MessageActionKind identifies what a transcript block action does.
type MessageActionKind int

const (
	// MessageActionCopy copies the block's text to the clipboard.
	MessageActionCopy MessageActionKind = iota
	// MessageActionCopyToPrompt inserts the block's text into the composer.
	MessageActionCopyToPrompt
	// MessageActionMaximize opens the block's text in the scrollable
	// Maximize reading overlay.
	MessageActionMaximize
	// MessageActionToggleExpand expands or collapses the block.
	MessageActionToggleExpand
	// MessageActionPreviewImage opens the shared image preview for the
	// block's attached images, starting at the first image.
	MessageActionPreviewImage
	// MessageActionForkHere creates a new session containing history
	// through the selected user message inclusive.
	MessageActionForkHere
	// MessageActionRewindHere creates a new branch with history before the
	// selected user message, dropping its turn, after confirmation.
	MessageActionRewindHere
	// MessageActionClose dismisses the menu without doing anything.
	MessageActionClose
)

// MessageAction is one row of the transcript block action menu.
type MessageAction struct {
	Kind  MessageActionKind
	Label string
	// Text is the block text a copy or maximize action should use, and the
	// selected user prompt snapshot for Fork here and Rewind here. It is a
	// snapshot captured when the menu opened, not a live reference to a
	// streaming item, so the chosen action operates on what the user saw.
	// It is empty for actions that do not use text.
	Text string
}

// MessageActions is a small contextual menu anchored at a screen cell. It
// draws over the transcript like a dialog but positions itself at the anchor
// instead of the screen center.
type MessageActions struct {
	com     *common.Common
	itemID  string
	anchor  image.Point
	actions []MessageAction

	selected int
	hover    int

	// rect is the menu's screen rectangle from the last draw, and rowRects
	// the screen rectangle of each action row, both used for hit-testing.
	rect     image.Rectangle
	rowRects []image.Rectangle

	keyMap struct {
		Up, Down, Select, Close key.Binding
	}
}

var (
	_ Dialog      = (*MessageActions)(nil)
	_ HoverDialog = (*MessageActions)(nil)
)

// NewMessageActions creates a block action menu anchored at a screen point.
// anchor is the preferred top-left corner; Draw clamps it to the screen.
func NewMessageActions(
	com *common.Common,
	anchor image.Point,
	itemID string,
	actions []MessageAction,
) *MessageActions {
	m := &MessageActions{
		com:      com,
		itemID:   itemID,
		anchor:   anchor,
		actions:  actions,
		selected: 0,
		hover:    -1,
	}
	m.keyMap.Up = key.NewBinding(
		key.WithKeys("up", "k", "shift+tab"),
		key.WithHelp("↑/k", "up"),
	)
	m.keyMap.Down = key.NewBinding(
		key.WithKeys("down", "j", "tab"),
		key.WithHelp("↓/j", "down"),
	)
	m.keyMap.Select = key.NewBinding(
		key.WithKeys("enter", "space"),
		key.WithHelp("enter", "select"),
	)
	m.keyMap.Close = CloseKey
	return m
}

// ID implements [Dialog].
func (*MessageActions) ID() string {
	return MessageActionsID
}

// HandlesHover implements [HoverDialog]. Rows highlight under the pointer.
func (*MessageActions) HandlesHover() bool {
	return true
}

// HandleMsg implements [Dialog].
func (m *MessageActions) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.MouseMotionMsg:
		m.hover = m.actionAt(msg.X, msg.Y)
	case tea.MouseClickMsg:
		return m.handleClick(msg)
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, m.keyMap.Close):
			return ActionClose{}
		case key.Matches(msg, m.keyMap.Up):
			m.move(-1)
		case key.Matches(msg, m.keyMap.Down):
			m.move(1)
		case key.Matches(msg, m.keyMap.Select):
			return m.activate(m.selected)
		}
	}
	return nil
}

// handleClick activates the row under a left click, closes the menu on a
// click outside it, and ignores clicks inside the frame but between rows.
func (m *MessageActions) handleClick(msg tea.MouseClickMsg) Action {
	if msg.Button != tea.MouseLeft {
		return nil
	}
	if !image.Pt(msg.X, msg.Y).In(m.rect) {
		return ActionClose{}
	}
	return m.activate(m.actionAt(msg.X, msg.Y))
}

// actionAt returns the action row at a screen cell, or -1.
func (m *MessageActions) actionAt(x, y int) int {
	for i, rect := range m.rowRects {
		if image.Pt(x, y).In(rect) {
			return i
		}
	}
	return -1
}

// move advances the keyboard selection, clamping at both ends.
func (m *MessageActions) move(delta int) {
	m.selected = max(0, min(m.selected+delta, len(m.actions)-1))
}

// activate returns the action for row i. The Close row reports a plain
// [ActionClose] so the overlay closes the menu like any other dialog.
func (m *MessageActions) activate(i int) Action {
	if i < 0 || i >= len(m.actions) {
		return nil
	}
	action := m.actions[i]
	if action.Kind == MessageActionClose {
		return ActionClose{}
	}
	return ActionMessageAction{
		ItemID: m.itemID,
		Kind:   action.Kind,
		Text:   action.Text,
	}
}

// rowWidth is the label area width shared by every row.
func (m *MessageActions) rowWidth() int {
	width := 0
	for _, action := range m.actions {
		width = max(width, lipgloss.Width(action.Label))
	}
	return width
}

// render builds the menu box. Every layer paints the same opaque background
// so the transcript underneath does not show through the popup.
func (m *MessageActions) render() string {
	background := m.com.Styles.Dialog.ContentPanelBg
	labelWidth := m.rowWidth()
	rowWidth := labelWidth + m.com.Styles.Dialog.NormalItem.GetHorizontalFrameSize()
	lines := make([]string, len(m.actions))
	for i, action := range m.actions {
		style := m.com.Styles.Dialog.NormalItem.Background(background)
		switch {
		case i == m.selected:
			style = m.com.Styles.Dialog.SelectedItem
		case i == m.hover:
			style = m.com.Styles.Dialog.HoveredItem
		}
		lines[i] = style.Width(rowWidth).Render(action.Label)
	}
	return m.com.Styles.Dialog.View.Background(background).Render(strings.Join(lines, "\n"))
}

// Draw implements [Dialog]. It records the screen rectangles used by the
// hover and click hit-tests for this frame.
func (m *MessageActions) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	view := m.render()
	width, height := lipgloss.Size(view)
	width = min(width, area.Dx())
	height = min(height, area.Dy())

	x := max(area.Min.X, min(m.anchor.X, area.Max.X-width))
	y := max(area.Min.Y, min(m.anchor.Y, area.Max.Y-height))
	m.rect = image.Rect(x, y, x+width, y+height)

	frame := m.com.Styles.Dialog.View
	contentX := m.rect.Min.X +
		frame.GetMarginLeft() + frame.GetBorderLeftSize() + frame.GetPaddingLeft()
	contentY := m.rect.Min.Y +
		frame.GetMarginTop() + frame.GetBorderTopSize() + frame.GetPaddingTop()
	rowWidth := m.rect.Dx() - frame.GetHorizontalFrameSize()
	m.rowRects = m.rowRects[:0]
	for i := range m.actions {
		top := contentY + i
		if top >= m.rect.Max.Y {
			break
		}
		m.rowRects = append(m.rowRects, image.Rect(contentX, top, contentX+rowWidth, top+1))
	}

	uv.NewStyledString(view).Draw(scr, m.rect)
	return nil
}
