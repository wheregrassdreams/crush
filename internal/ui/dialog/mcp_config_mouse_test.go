package dialog

import (
	"fmt"
	"image"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

// drawMCPConfig paints the editor at the standard test size and returns the
// screen so tests can read painted cells.
func drawMCPConfig(m *MCPConfig) uv.ScreenBuffer {
	scr := uv.NewScreenBuffer(100, 40)
	m.Draw(scr, image.Rect(0, 0, 100, 40))
	return scr
}

// mcpRowPoint returns the first cell of a visible row.
func mcpRowPoint(t *testing.T, m *MCPConfig, row int) image.Point {
	t.Helper()
	require.Falsef(t, m.rowsArea.Empty(), "row %d must be laid out", row)
	require.Lessf(t, row, m.rowsArea.Dy(), "row %d must be visible", row)
	return image.Pt(m.rowsArea.Min.X+1, m.rowsArea.Min.Y+row)
}

// mcpButtonPoint returns the middle cell of the painted button.
func mcpButtonPoint(t *testing.T, m *MCPConfig, kind mcpConfigButton) image.Point {
	t.Helper()
	for _, hit := range m.buttons {
		if hit.kind == kind {
			return image.Pt(hit.rect.Min.X+hit.rect.Dx()/2, hit.rect.Min.Y)
		}
	}
	require.FailNowf(t, "button not painted", "kind %v", kind)
	return image.Point{}
}

func clickMCPConfig(m *MCPConfig, p image.Point) Action {
	return m.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: p.X, Y: p.Y, Button: tea.MouseLeft}))
}

func motionMCPConfig(m *MCPConfig, p image.Point) {
	m.HandleMsg(tea.MouseMotionMsg(tea.Mouse{X: p.X, Y: p.Y}))
}

func wheelMCPConfig(m *MCPConfig, p image.Point, deltaY float64) Action {
	return m.HandleMsg(common.CoalescedWheelMsg{
		Mouse:  tea.Mouse{X: p.X, Y: p.Y},
		DeltaY: deltaY,
	})
}

// mcpManyItems makes enough servers to overflow the twelve-row viewport.
func mcpManyItems(count int) []MCPConfigItem {
	items := make([]MCPConfigItem, count)
	for i := range items {
		items[i] = MCPConfigItem{
			Name:      fmt.Sprintf("srv%02d", i),
			Transport: "stdio",
			Command:   "/bin/cat",
		}
	}
	return items
}

func TestMCPConfigMouseHoverHighlightsRowWithoutSelecting(t *testing.T) {
	t.Parallel()

	m := newMCPConfigForTest([]MCPConfigItem{
		{Name: "alpha", Transport: "stdio", Command: "/bin/cat"},
		{Name: "beta", Transport: "stdio", Command: "/bin/cat"},
	})
	drawMCPConfig(m)
	require.True(t, m.HandlesHover(), "rows must request motion events")
	require.Equal(t, -1, m.hoverRow)

	motionMCPConfig(m, mcpRowPoint(t, m, 1))
	require.Equal(t, 1, m.hoverRow, "the row under the pointer is hovered")
	require.Equal(t, 0, m.cursor, "hover must not move the selection")

	motionMCPConfig(m, image.Pt(0, 0))
	require.Equal(t, -1, m.hoverRow, "moving away clears the highlight")
	require.Equal(t, 0, m.cursor)

	// The hovered row renders differently from the same row unhovered.
	item := m.items[1]
	plain := m.listRow(item, 60, false, false)
	hovered := m.listRow(item, 60, false, true)
	require.NotEqual(t, plain, hovered)
}

func TestMCPConfigMouseClickSelectsRowAndDoubleClickEdits(t *testing.T) {
	t.Parallel()

	items := []MCPConfigItem{
		{Name: "alpha", Transport: "stdio", Command: "/bin/cat"},
		{Name: "beta", Transport: "stdio", Command: "/bin/ls", Args: []string{"-l"}},
	}
	m := newMCPConfigForTest(items)
	drawMCPConfig(m)

	point := mcpRowPoint(t, m, 1)
	require.Nil(t, clickMCPConfig(m, point), "a single click only selects")
	require.Equal(t, 1, m.cursor)
	require.Equal(t, mcpConfigList, m.mode, "one click must not open the form")

	require.Nil(t, clickMCPConfig(m, point))
	require.Equal(t, mcpConfigForm, m.mode, "a double click opens the edit form")
	require.Equal(t, "beta", m.draft.Name)
	require.Equal(t, "beta", m.draft.OriginalName)
	require.Equal(t, mcpFieldName, m.field)

	// The double click lands in exactly the state Enter produces.
	keys := newMCPConfigForTest(items)
	drawMCPConfig(keys)
	keys.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	keys.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, keys.mode, m.mode)
	require.Equal(t, keys.field, m.field)
	require.Equal(t, keys.draft, m.draft)
}

func TestMCPConfigMouseDoubleClickExpires(t *testing.T) {
	t.Parallel()

	m := newMCPConfigForTest([]MCPConfigItem{
		{Name: "alpha", Transport: "stdio", Command: "/bin/cat"},
		{Name: "beta", Transport: "stdio", Command: "/bin/cat"},
	})
	drawMCPConfig(m)

	point := mcpRowPoint(t, m, 1)
	require.Nil(t, clickMCPConfig(m, point))
	m.lastClickTime = time.Now().Add(-sessionDoubleClickThreshold - time.Millisecond)
	require.Nil(t, clickMCPConfig(m, point))
	require.Equal(t, mcpConfigList, m.mode, "a slow second click must not open the form")
	require.Equal(t, 1, m.cursor)
}

func TestMCPConfigMouseActionButtonsReuseKeyBindings(t *testing.T) {
	t.Parallel()

	items := []MCPConfigItem{
		{Name: "alpha", Transport: "stdio", Command: "/bin/cat"},
		{Name: "beta", Transport: "stdio", Command: "/bin/cat"},
	}

	m := newMCPConfigForTest(items)
	drawMCPConfig(m)

	// Buttons highlight under the pointer without changing selection.
	togglePoint := mcpButtonPoint(t, m, mcpButtonToggle)
	motionMCPConfig(m, togglePoint)
	require.Equal(t, mcpButtonToggle, m.hoverButton)
	require.Equal(t, -1, m.hoverRow)
	drawMCPConfig(m)

	// Toggle the selected row.
	action := clickMCPConfig(m, togglePoint)
	toggled, ok := action.(ActionMCPConfigToggle)
	require.True(t, ok, "toggle button must emit the space action, got %T", action)
	require.Equal(t, "alpha", toggled.Name)
	require.True(t, toggled.Disabled)
	require.True(t, m.items[0].Disabled)

	// Delete is two-step, exactly like the "d" key.
	drawMCPConfig(m)
	require.Nil(t, clickMCPConfig(m, mcpButtonPoint(t, m, mcpButtonDelete)))
	require.Equal(t, "alpha", m.pendingDelete)
	action = clickMCPConfig(m, mcpButtonPoint(t, m, mcpButtonDelete))
	deleted, ok := action.(ActionMCPConfigDelete)
	require.True(t, ok, "second delete click must emit the delete action, got %T", action)
	require.Equal(t, "alpha", deleted.Name)

	// Add opens the new-server form in the name field.
	m = newMCPConfigForTest(items)
	drawMCPConfig(m)
	require.Nil(t, clickMCPConfig(m, mcpButtonPoint(t, m, mcpButtonAdd)))
	require.Equal(t, mcpConfigInput, m.mode)
	require.Equal(t, mcpFieldName, m.editingFor)
	require.Equal(t, "stdio", m.draft.Transport)

	// Every button action matches the keyboard binding on a fresh editor.
	keys := newMCPConfigForTest(items)
	drawMCPConfig(keys)
	keyToggle := keys.HandleMsg(typeKey(' '))
	require.Equal(t, keyToggle, toggled)
	keyDelete := keys.HandleMsg(typeKey('d'))
	keyDelete2 := keys.HandleMsg(typeKey('d'))
	require.Equal(t, keyDelete2, deleted)
	require.Nil(t, keyDelete)
}

func TestMCPConfigMouseWheelScrollsWithoutMovingSelection(t *testing.T) {
	t.Parallel()

	m := newMCPConfigForTest(mcpManyItems(20))
	drawMCPConfig(m)
	require.Zero(t, m.cursor)
	require.Zero(t, m.offset)
	require.Zero(t, m.rowsFirst)

	p := mcpRowPoint(t, m, 1)
	require.Nil(t, wheelMCPConfig(m, p, 3))
	require.Equal(t, 6, m.offset, "three wheel units must scroll six rows")
	require.Equal(t, 0, m.cursor, "the wheel must not move the selection")

	// Rendering preserves the scrolled window and re-anchors the rows.
	drawMCPConfig(m)
	require.Equal(t, 6, m.offset)
	require.Equal(t, 6, m.rowsFirst)
	require.Equal(t, 0, m.cursor)

	// Scrolling past either end clamps without wrapping the selection.
	wheelMCPConfig(m, p, 100)
	require.Equal(t, len(m.items)-maxVisibleToggleRows, m.offset)
	wheelMCPConfig(m, p, -100)
	require.Zero(t, m.offset)
	require.Zero(t, m.cursor)
}

func TestMCPConfigMouseScrollbarClickDoesNotSelectRow(t *testing.T) {
	t.Parallel()

	m := newMCPConfigForTest(mcpManyItems(20))
	drawMCPConfig(m)
	bar := m.scrollbarRect()
	require.False(t, bar.Empty(), "an overflowing list must paint a scrollbar")

	// Hovering the bar highlights it and suppresses the row highlight.
	motionMCPConfig(m, image.Pt(bar.Min.X, bar.Min.Y))
	require.True(t, m.scrollbarHovered)
	require.Equal(t, -1, m.hoverRow)
	drawMCPConfig(m)

	// A track click pages the list and leaves the selection alone, even
	// though the bar column sits inside the row's rectangle.
	track := image.Pt(bar.Min.X, bar.Max.Y-1)
	require.Nil(t, clickMCPConfig(m, track))
	require.Equal(t, 0, m.cursor, "a scrollbar click must not select a row")
	require.NotZero(t, m.offset, "the track click pages the list")

	// The thumb starts a drag and motion scrolls through the geometry.
	drag := newMCPConfigForTest(mcpManyItems(20))
	drawMCPConfig(drag)
	thumb := image.Pt(drag.scrollbarRect().Min.X, drag.scrollbarRect().Min.Y+drag.scrollbar.ThumbSize/2)
	require.Nil(t, clickMCPConfig(drag, thumb))
	require.True(t, drag.scrollDragging)
	motionMCPConfig(drag, image.Pt(thumb.X, drag.rowsArea.Max.Y-1))
	require.Greater(t, drag.offset, 0, "dragging the thumb scrolls down")
	require.Equal(t, 0, drag.cursor)
	drag.HandleMsg(tea.MouseReleaseMsg(tea.Mouse{X: thumb.X, Y: drag.rowsArea.Max.Y - 1}))
	require.False(t, drag.scrollDragging)
}

func TestMCPConfigMouseFormFieldClickFocusesAndPlacesCaret(t *testing.T) {
	t.Parallel()

	items := []MCPConfigItem{
		{Name: "alpha", Transport: "stdio", Command: "/bin/cat"},
	}
	m := newMCPConfigForTest(items)
	drawMCPConfig(m)
	// Open the edit form with the pointer, then lay the form out.
	point := mcpRowPoint(t, m, 0)
	clickMCPConfig(m, point)
	clickMCPConfig(m, point)
	require.Equal(t, mcpConfigForm, m.mode)
	drawMCPConfig(m)

	require.Len(t, m.fieldRects, len(m.fields()))
	commandRow := m.fieldRects[3]
	require.Less(t, 3, len(m.fields()))
	require.Equal(t, mcpFieldCommand, m.fields()[3])

	valueX := commandRow.Min.X + mcpFormValueOffset
	clickX := valueX + 2
	require.Nil(t, clickMCPConfig(m, image.Pt(clickX, commandRow.Min.Y)))
	require.Equal(t, mcpConfigInput, m.mode)
	require.Equal(t, mcpFieldCommand, m.editingFor)
	require.Equal(t, mcpFieldCommand, m.field)
	require.Equal(t, 2, m.input.Position(), "the caret lands on the clicked column")

	// The painted cursor is exactly under the click.
	cur := m.Draw(uv.NewScreenBuffer(100, 40), image.Rect(0, 0, 100, 40))
	require.NotNil(t, cur)
	require.Equal(t, clickX, cur.X)
	require.Equal(t, commandRow.Min.Y, cur.Y)

	// Clicking the same row repositions the caret without dropping text.
	require.Nil(t, clickMCPConfig(m, image.Pt(valueX, commandRow.Min.Y)))
	require.Equal(t, 0, m.input.Position())
	require.Equal(t, "/bin/cat", m.input.Value())

	// A non-text row only takes the keyboard selection; Enter still cycles
	// the transport exactly as before.
	transportRow := m.fieldRects[1]
	require.Nil(t, clickMCPConfig(m, image.Pt(transportRow.Min.X+1, transportRow.Min.Y)))
	require.Equal(t, mcpConfigForm, m.mode)
	require.Equal(t, mcpFieldTransport, m.field)
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, "http", m.draft.Transport)
}

func TestMCPConfigMouseFieldSwitchCommitsInput(t *testing.T) {
	t.Parallel()

	m := newMCPConfigForTest(nil)
	m.HandleMsg(typeKey('a'))
	for _, r := range "demo" {
		m.HandleMsg(typeKey(r))
	}
	drawMCPConfig(m)

	// Clicking another row applies the open name input like Enter would.
	require.Nil(t, clickMCPConfig(m, image.Pt(m.fieldRects[1].Min.X+1, m.fieldRects[1].Min.Y)))
	require.Equal(t, mcpConfigForm, m.mode)
	require.Equal(t, mcpFieldTransport, m.field)
	require.Equal(t, "demo", m.draft.Name)

	// An invalid value keeps the input open with an actionable error.
	invalid := newMCPConfigForTest(nil)
	invalid.HandleMsg(typeKey('a'))
	drawMCPConfig(invalid)
	require.Nil(t, clickMCPConfig(invalid, image.Pt(invalid.fieldRects[1].Min.X+1, invalid.fieldRects[1].Min.Y)))
	require.Equal(t, mcpConfigInput, invalid.mode, "an empty name cannot be committed")
	require.NotEmpty(t, invalid.err)
	require.Equal(t, mcpFieldName, invalid.editingFor)
}

func TestMCPConfigMouseHoverTracksFormField(t *testing.T) {
	t.Parallel()

	m := newMCPConfigForTest(nil)
	m.HandleMsg(typeKey('a')) // new server: form with the name input open
	drawMCPConfig(m)
	require.Equal(t, mcpConfigInput, m.mode)
	require.Equal(t, -1, m.hoverField)

	motionMCPConfig(m, image.Pt(m.fieldRects[1].Min.X+1, m.fieldRects[1].Min.Y))
	require.Equal(t, 1, m.hoverField)

	motionMCPConfig(m, image.Pt(0, 0))
	require.Equal(t, -1, m.hoverField)
}

func TestMCPConfigMouseSaveCancelButtons(t *testing.T) {
	t.Parallel()

	items := []MCPConfigItem{
		{Name: "alpha", Transport: "stdio", Command: "/bin/cat"},
	}
	m := newMCPConfigForTest(items)
	drawMCPConfig(m)
	point := mcpRowPoint(t, m, 0)
	clickMCPConfig(m, point)
	clickMCPConfig(m, point)
	require.Equal(t, mcpConfigForm, m.mode)
	drawMCPConfig(m)

	action := clickMCPConfig(m, mcpButtonPoint(t, m, mcpButtonSave))
	saved, ok := action.(ActionMCPConfigSave)
	require.True(t, ok, "save button must emit the ctrl+s action, got %T", action)
	require.Equal(t, "alpha", saved.Draft.Name)
	require.Equal(t, "alpha", saved.Draft.OriginalName)

	// The save action is identical to the keyboard binding.
	keys := newMCPConfigForTest(items)
	drawMCPConfig(keys)
	clickMCPConfig(keys, mcpRowPoint(t, keys, 0))
	clickMCPConfig(keys, mcpRowPoint(t, keys, 0))
	require.Equal(t, keys.HandleMsg(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl}), saved)

	// Cancel returns to the list like Esc, without closing the dialog.
	m = newMCPConfigForTest(items)
	drawMCPConfig(m)
	clickMCPConfig(m, mcpRowPoint(t, m, 0))
	clickMCPConfig(m, mcpRowPoint(t, m, 0))
	drawMCPConfig(m)
	require.Nil(t, clickMCPConfig(m, mcpButtonPoint(t, m, mcpButtonCancel)))
	require.Equal(t, mcpConfigList, m.mode, "cancel is the Esc binding, not a close")
	require.Equal(t, 0, m.cursor)
}

func TestMCPConfigMouseInputApplyButton(t *testing.T) {
	t.Parallel()

	m := newMCPConfigForTest(nil)
	m.HandleMsg(typeKey('a'))
	for _, r := range "demo" {
		m.HandleMsg(typeKey(r))
	}
	drawMCPConfig(m)
	require.Equal(t, mcpConfigInput, m.mode)

	// Apply is Enter: commit the value and return to the form.
	require.Nil(t, clickMCPConfig(m, mcpButtonPoint(t, m, mcpButtonApply)))
	require.Equal(t, mcpConfigForm, m.mode)
	require.Equal(t, "demo", m.draft.Name)

	// Cancel is Esc: drop the uncommitted value and return to the form.
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}) // reopen the name input
	require.Equal(t, mcpConfigInput, m.mode)
	for _, r := range "lost" {
		m.HandleMsg(typeKey(r))
	}
	drawMCPConfig(m)
	require.Nil(t, clickMCPConfig(m, mcpButtonPoint(t, m, mcpButtonCancel)))
	require.Equal(t, mcpConfigForm, m.mode)
	require.Equal(t, "demo", m.draft.Name, "cancel discards the uncommitted value")
}

func TestMCPConfigMouseClickOutsideLeavesDialogOpen(t *testing.T) {
	t.Parallel()

	m := newMCPConfigForTest([]MCPConfigItem{
		{Name: "alpha", Transport: "stdio", Command: "/bin/cat"},
	})
	drawMCPConfig(m)
	require.Nil(t, clickMCPConfig(m, image.Pt(0, 0)))
	require.Equal(t, mcpConfigList, m.mode, "an outside click must not close or change the dialog")
	require.Equal(t, 0, m.cursor)
}

func TestMCPConfigKeyboardSemanticsUnchanged(t *testing.T) {
	t.Parallel()

	items := []MCPConfigItem{
		{Name: "alpha", Transport: "stdio", Command: "/bin/cat"},
		{Name: "beta", Transport: "http", URL: "https://example.invalid/mcp"},
	}
	m := newMCPConfigForTest(items)

	// Down/up clamp at the ends exactly like before.
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyUp})
	require.Equal(t, 0, m.cursor)
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	require.Equal(t, 1, m.cursor)

	// Enter edits the selected beta entry.
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, mcpConfigForm, m.mode)
	require.Equal(t, "beta", m.draft.Name)
	require.Equal(t, "http", m.draft.Transport)

	// Esc returns to the list; saving is still ctrl+s.
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEsc})
	require.Equal(t, mcpConfigList, m.mode)
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	require.Equal(t, 1, m.cursor)
	action := m.HandleMsg(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	require.Nil(t, action, "ctrl+s on the list does nothing")

	// Esc on the list still closes.
	require.IsType(t, ActionClose{}, m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEsc}))
}
