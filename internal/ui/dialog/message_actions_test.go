package dialog

import (
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

// newTestMessageActions builds the four-row menu a transcript block opens.
func newTestMessageActions(anchor image.Point) *MessageActions {
	return NewMessageActions(newHoverCommon(), anchor, "item-1", []MessageAction{
		{Kind: MessageActionCopy, Label: "Copy", Text: "hello"},
		{Kind: MessageActionCopyToPrompt, Label: "Copy to prompt", Text: "hello"},
		{Kind: MessageActionToggleExpand, Label: "Expand"},
		{Kind: MessageActionClose, Label: "Close"},
	})
}

// drawMessageActions draws the menu into a 100x40 screen and returns it.
func drawMessageActions(t *testing.T, m *MessageActions) uv.ScreenBuffer {
	t.Helper()
	scr := uv.NewScreenBuffer(100, 40)
	m.Draw(scr, image.Rect(0, 0, 100, 40))
	return scr
}

func TestMessageActionsDrawsAnchoredRows(t *testing.T) {
	t.Parallel()

	anchor := image.Pt(10, 5)
	m := newTestMessageActions(anchor)
	scr := drawMessageActions(t, m)

	require.Equal(t, anchor.X, m.rect.Min.X, "the menu starts at the anchor")
	require.Equal(t, anchor.Y, m.rect.Min.Y)
	require.Len(t, m.rowRects, 4, "every row needs a hit region")

	text := screenText(scr)
	for _, label := range []string{"Copy", "Copy to prompt", "Expand", "Close"} {
		require.Contains(t, text, label, "the menu must render %q", label)
	}

	// Rows sit inside the frame, one line each, in order.
	for i := 1; i < len(m.rowRects); i++ {
		require.Equal(t, m.rowRects[i-1].Min.Y+1, m.rowRects[i].Min.Y)
		require.Equal(t, m.rowRects[i-1].Max.X, m.rowRects[i].Max.X)
	}
	require.True(t, m.rowRects[0].In(m.rect))
}

func TestMessageActionsClickActivatesRow(t *testing.T) {
	t.Parallel()

	m := newTestMessageActions(image.Pt(10, 5))
	drawMessageActions(t, m)

	tests := []struct {
		index int
		want  Action
	}{
		{0, ActionMessageAction{ItemID: "item-1", Kind: MessageActionCopy, Text: "hello"}},
		{1, ActionMessageAction{ItemID: "item-1", Kind: MessageActionCopyToPrompt, Text: "hello"}},
		{2, ActionMessageAction{ItemID: "item-1", Kind: MessageActionToggleExpand}},
		{3, ActionClose{}},
	}
	for _, tt := range tests {
		rect := m.rowRects[tt.index]
		action := m.HandleMsg(tea.MouseClickMsg(tea.Mouse{
			X:      rect.Min.X + 1,
			Y:      rect.Min.Y,
			Button: tea.MouseLeft,
		}))
		require.Equal(t, tt.want, action, "row %d", tt.index)
	}

	// A right click is not a menu activation.
	rect := m.rowRects[0]
	require.Nil(t, m.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X:      rect.Min.X + 1,
		Y:      rect.Min.Y,
		Button: tea.MouseRight,
	})))
}

func TestMessageActionsClickOutsideCloses(t *testing.T) {
	t.Parallel()

	m := newTestMessageActions(image.Pt(10, 5))
	drawMessageActions(t, m)

	require.Equal(t, ActionClose{}, m.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X:      0,
		Y:      0,
		Button: tea.MouseLeft,
	})))

	// A click on the frame but not on a row does nothing.
	require.Nil(t, m.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X:      m.rect.Min.X,
		Y:      m.rect.Min.Y,
		Button: tea.MouseLeft,
	})))
}

func TestMessageActionsHoverHighlightsRow(t *testing.T) {
	t.Parallel()

	m := newTestMessageActions(image.Pt(10, 5))
	drawMessageActions(t, m)
	selected := m.selected
	before := m.render()

	row := m.rowRects[2]
	require.Nil(t, m.HandleMsg(tea.MouseMotionMsg(tea.Mouse{
		X: row.Min.X + 1,
		Y: row.Min.Y,
	})))
	require.Equal(t, 2, m.hover)
	require.Equal(t, selected, m.selected, "hover must not move the keyboard choice")
	require.NotEqual(t, before, m.render(), "the hovered row must render differently")

	// Moving off the menu clears the hover.
	require.Nil(t, m.HandleMsg(tea.MouseMotionMsg(tea.Mouse{X: 0, Y: 0})))
	require.Equal(t, -1, m.hover)
	require.Equal(t, before, m.render())
}

func TestMessageActionsKeyboardNavigation(t *testing.T) {
	t.Parallel()

	m := newTestMessageActions(image.Pt(10, 5))
	drawMessageActions(t, m)

	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	require.Equal(t, 2, m.selected)

	// Up clamps at the first row instead of wrapping.
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyUp})
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyUp})
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyUp})
	require.Equal(t, 0, m.selected)

	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	action := m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, ActionMessageAction{
		ItemID: "item-1",
		Kind:   MessageActionCopyToPrompt,
		Text:   "hello",
	}, action)

	require.Equal(t, ActionClose{}, m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEsc}))
}

func TestMessageActionsClampInsideScreen(t *testing.T) {
	t.Parallel()

	m := newTestMessageActions(image.Pt(500, 500))
	scr := uv.NewScreenBuffer(40, 20)
	area := image.Rect(0, 0, 40, 20)
	m.Draw(scr, area)

	require.True(t, m.rect.In(area), "a menu anchored past the edge must be clamped on screen")
	require.Greater(t, m.rect.Min.X, 0)
	require.Greater(t, m.rect.Min.Y, 0)
	for _, row := range m.rowRects {
		require.True(t, row.In(m.rect), "row hit regions must stay inside the drawn menu")
	}

	// Hit-testing still maps the clamped rows correctly.
	row := m.rowRects[0]
	action := m.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X:      row.Min.X,
		Y:      row.Min.Y,
		Button: tea.MouseLeft,
	}))
	require.IsType(t, ActionMessageAction{}, action)
}

func TestMessageActionsClipsRowsToShortScreen(t *testing.T) {
	t.Parallel()

	m := newTestMessageActions(image.Pt(0, 0))
	scr := uv.NewScreenBuffer(20, 4)
	area := image.Rect(0, 0, 20, 4)
	m.Draw(scr, area)

	require.True(t, m.rect.In(area))
	require.Len(t, m.actions, 4)
	require.Less(t, len(m.rowRects), len(m.actions),
		"a four-line screen cannot fit every menu row")
}
