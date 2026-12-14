package dialog

import (
	"image"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/stretchr/testify/require"
)

// permissionModeWorkspace is the minimal workspace the picker needs: it
// reads the current mode and nothing else.
type permissionModeWorkspace struct {
	hoverTestWorkspace
	mode permission.PermissionMode
}

func (w *permissionModeWorkspace) PermissionMode() permission.PermissionMode {
	return w.mode
}

func (w *permissionModeWorkspace) PermissionSetMode(mode permission.PermissionMode) {
	w.mode = mode
}

func newPermissionModePicker(t *testing.T, mode permission.PermissionMode) *PermissionMode {
	t.Helper()
	com := newHoverCommon()
	com.Workspace = &permissionModeWorkspace{
		hoverTestWorkspace: hoverTestWorkspace{cfg: com.Workspace.Config()},
		mode:               mode,
	}
	p := NewPermissionMode(com)
	drawHoverDialog(p)
	return p
}

func permissionModeItems(p *PermissionMode) []*PermissionModeItem {
	items := make([]*PermissionModeItem, 0, len(p.list.Items()))
	for _, item := range p.list.Items() {
		items = append(items, item.(*PermissionModeItem))
	}
	return items
}

// TestPermissionModePickerListsModesAndCurrent proves all three modes are
// visible with their descriptions, exactly one is marked current, and the
// current one starts selected.
func TestPermissionModePickerListsModesAndCurrent(t *testing.T) {
	t.Parallel()

	p := newPermissionModePicker(t, permission.PermissionModeSysadmin)
	rendered := dialogText(p)

	require.Contains(t, rendered, "Permission Mode")
	require.Contains(t, rendered, "Normal")
	require.Contains(t, rendered, "YOLO")
	require.Contains(t, rendered, "Sysadmin")
	require.Contains(t, rendered, "Ask before running non-safe tools")
	require.Contains(t, rendered, "Never ask, but refuse dangerous commands")
	require.Contains(t, rendered, "Never ask and never refuse")
	require.Equal(t, 1, strings.Count(rendered, "current"), "exactly one mode is current")

	items := permissionModeItems(p)
	require.Len(t, items, 3)
	current := 0
	for i, item := range items {
		if item.current {
			current++
			require.Equal(t, permission.PermissionModeSysadmin, item.option.Mode)
			require.Equal(t, i, p.list.Selected(), "the current mode must be preselected")
		}
	}
	require.Equal(t, 1, current)
}

// TestPermissionModePickerEnterSelectsMode pins that Enter returns the mode
// under the cursor and that the current mode is what opens selected.
func TestPermissionModePickerEnterSelectsMode(t *testing.T) {
	t.Parallel()

	p := newPermissionModePicker(t, permission.PermissionModeNormal)
	action := p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	selected, ok := action.(ActionSetPermissionMode)
	require.True(t, ok, "enter must choose a permission mode, got %T", action)
	require.Equal(t, permission.PermissionModeNormal, selected.Mode)

	p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	action = p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	selected, ok = action.(ActionSetPermissionMode)
	require.True(t, ok)
	require.Equal(t, permission.PermissionModeYolo, selected.Mode)
}

// TestPermissionModePickerClickSelectsMode proves a click activates the row
// under the pointer, the same action Enter performs.
func TestPermissionModePickerClickSelectsMode(t *testing.T) {
	t.Parallel()

	p := newPermissionModePicker(t, permission.PermissionModeNormal)
	drawHoverDialog(p)

	point := listRowPoint(t, p.list.List, p.listArea, 2)
	action := clickAt(p, point.X, point.Y)
	selected, ok := action.(ActionSetPermissionMode)
	require.True(t, ok, "click must choose a permission mode, got %T", action)
	require.Equal(t, permission.PermissionModeSysadmin, selected.Mode)
	require.Equal(t, 2, p.list.Selected())

	require.Nil(t, clickAt(p, 0, 0))
	require.Equal(t, 2, p.list.Selected())
}

// TestPermissionModePickerHoverHighlightsRow covers the shared list-dialog
// hover contract.
func TestPermissionModePickerHoverHighlightsRow(t *testing.T) {
	t.Parallel()

	p := newPermissionModePicker(t, permission.PermissionModeNormal)
	assertRowHover(t, p, p.list.List, p.listArea, p.HandleMsg)
}

// TestPermissionModePickerWheelScrolls proves the wheel scrolls the list
// instead of moving the selection.
func TestPermissionModePickerWheelScrolls(t *testing.T) {
	t.Parallel()

	p := newPermissionModePicker(t, permission.PermissionModeNormal)
	p.list.SetSize(40, 1)
	p.listArea = image.Rect(0, 0, 40, 1)
	p.list.ScrollToTop()

	idxBefore, lineBefore := p.list.ScrollPosition()
	selected := p.list.Selected()

	p.HandleMsg(common.CoalescedWheelMsg{
		Mouse:  tea.Mouse{X: 1, Y: 0, Button: tea.MouseWheelDown},
		DeltaY: 1,
	})

	idxAfter, lineAfter := p.list.ScrollPosition()
	require.NotEqual(t, [2]int{idxBefore, lineBefore}, [2]int{idxAfter, lineAfter},
		"wheel must scroll the picker")
	require.Equal(t, selected, p.list.Selected(), "wheel must not move the selection")
}

// TestPermissionModePickerFilter proves typing narrows the picker to the
// matching mode and Enter still returns it.
func TestPermissionModePickerFilter(t *testing.T) {
	t.Parallel()

	p := newPermissionModePicker(t, permission.PermissionModeNormal)
	for _, r := range "sys" {
		p.HandleMsg(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	require.Equal(t, "sys", p.input.Value())

	items := p.list.FilteredItems()
	require.Len(t, items, 1)
	item, ok := items[0].(*PermissionModeItem)
	require.True(t, ok)
	require.Equal(t, permission.PermissionModeSysadmin, item.option.Mode)

	action := p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	selected, ok := action.(ActionSetPermissionMode)
	require.True(t, ok)
	require.Equal(t, permission.PermissionModeSysadmin, selected.Mode)
}
