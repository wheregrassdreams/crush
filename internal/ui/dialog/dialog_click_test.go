package dialog

import (
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

// listRowPoint returns the screen cell in the middle of a list row.
func listRowPoint(t *testing.T, l *list.List, area image.Rectangle, index int) image.Point {
	t.Helper()
	for y := 0; y < l.Height(); y++ {
		if got, _ := l.ItemIndexAtPosition(1, y); got == index {
			return image.Pt(area.Min.X+1, area.Min.Y+y)
		}
	}
	require.FailNowf(t, "row not visible", "index %d", index)
	return image.Point{}
}

// clickAt sends a left click at a screen point.
func clickAt(d Dialog, x, y int) Action {
	return d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: x, Y: y, Button: tea.MouseLeft}))
}

func TestCommandsClickActivatesRow(t *testing.T) {
	t.Parallel()

	commands := newGroupedCommands(t, []workspace.AgentCommand{
		{Name: "review", Description: "Review the current diff"},
	}, false, false)
	drawHoverDialog(commands)

	// Rows 0-2 are the two section headings and the agent command; the
	// first client command ("New Session") is row 3 and "Sessions" row 4.
	point := listRowPoint(t, commands.list.List, commands.listArea, 4)
	action := clickAt(commands, point.X, point.Y)
	open, ok := action.(ActionOpenDialog)
	require.True(t, ok, "click must run the command, got %T", action)
	require.Equal(t, SessionsID, open.DialogID)
	require.Equal(t, 4, commands.list.Selected(), "the clicked row becomes selected")

	// A click on a section heading selects nothing actionable.
	point = listRowPoint(t, commands.list.List, commands.listArea, 0)
	require.Nil(t, clickAt(commands, point.X, point.Y), "a section heading is not a command")

	// A click outside the list is a no-op and leaves the selection alone.
	selected := commands.list.Selected()
	require.Nil(t, clickAt(commands, 0, 0))
	require.Equal(t, selected, commands.list.Selected())
}

func TestAuthClickActivatesRow(t *testing.T) {
	t.Parallel()

	auth := NewAuth(newHoverCommon(), []workspace.AuthMethod{
		{ID: "one", Name: "First"},
		{ID: "two", Name: "Second"},
	})
	drawHoverDialog(auth)

	point := listRowPoint(t, auth.list.List, auth.listArea, 1)
	action := clickAt(auth, point.X, point.Y)
	authenticate, ok := action.(ActionAuthenticate)
	require.True(t, ok, "click must authenticate, got %T", action)
	require.Equal(t, "two", authenticate.MethodID)
	require.Equal(t, 1, auth.list.Selected())

	// A click inside the dialog frame but outside the list is a no-op.
	frame := auth.backdrop.frame.Min
	require.Nil(t, clickAt(auth, frame.X, frame.Y))
	require.Equal(t, 1, auth.list.Selected())
}

func TestNotificationsClickAppliesStyle(t *testing.T) {
	t.Parallel()

	notifications := NewNotifications(newHoverCommon())
	drawHoverDialog(notifications)

	point := listRowPoint(t, notifications.list.List, notifications.listArea, 1)
	item := notifications.list.ItemAt(1).(*NotificationItem)
	action := clickAt(notifications, point.X, point.Y)
	selected, ok := action.(ActionSelectNotificationStyle)
	require.True(t, ok, "click must apply the style, got %T", action)
	require.Equal(t, item.style.ID, selected.Style)
	require.Equal(t, 1, notifications.list.Selected())

	// A click inside the dialog frame but outside the list is a no-op.
	frame := notifications.backdrop.frame.Min
	require.Nil(t, clickAt(notifications, frame.X, frame.Y))
	require.Equal(t, 1, notifications.list.Selected())
}

func TestThemeClickSwitchesTheme(t *testing.T) {
	t.Parallel()

	theme := NewTheme(newHoverCommon())
	drawHoverDialog(theme)

	index, name := firstSelectableThemeRow(t, theme)
	point := listRowPoint(t, theme.list.List, theme.listArea, index)
	action := clickAt(theme, point.X, point.Y)
	switched, ok := action.(ActionSwitchTheme)
	require.True(t, ok, "click must switch the theme, got %T", action)
	require.Equal(t, name, switched.Theme)
	require.Equal(t, index, theme.list.Selected())

	// A click inside the dialog frame but outside the list is a no-op.
	frame := theme.backdrop.frame.Min
	require.Nil(t, clickAt(theme, frame.X, frame.Y))
	require.Equal(t, index, theme.list.Selected())
}

// firstSelectableThemeRow returns the first non-sentinel ThemeItem row.
func firstSelectableThemeRow(t *testing.T, theme *Theme) (int, string) {
	t.Helper()
	for i := 0; i < theme.list.Len(); i++ {
		item, ok := theme.list.ItemAt(i).(*ThemeItem)
		if ok && item.name != newThemeItemName {
			return i, item.name
		}
	}
	require.FailNow(t, "no selectable theme row")
	return 0, ""
}

func TestThemeEditorClickSelectsSlot(t *testing.T) {
	t.Parallel()

	editor := NewThemeEditor(newHoverCommon(), "")
	drawHoverDialog(editor)
	require.Greater(t, len(editor.slots), 1, "need at least two palette slots")

	point := image.Pt(editor.listArea.Min.X+2, editor.listArea.Min.Y+1)
	action := clickAt(editor, point.X, point.Y)
	preview, ok := action.(ActionPreviewThemePalette)
	require.True(t, ok, "click must preview the selected slot, got %T", action)
	require.Equal(t, 1, editor.index)
	require.Equal(t, editor.base, preview.Base)

	// A click inside the dialog but outside the row list selects nothing.
	titlePoint := image.Pt(editor.backdrop.frame.Min.X+1, editor.backdrop.frame.Min.Y)
	require.Nil(t, clickAt(editor, titlePoint.X, titlePoint.Y))
	require.Equal(t, 1, editor.index)
}

func TestPermissionsButtonHoverAndClick(t *testing.T) {
	t.Parallel()

	com := newHoverCommon()
	perm := permission.PermissionRequest{ID: "perm-1", ToolName: "bash", Description: "Run tests"}
	p := NewPermissions(com, perm)
	scr := uv.NewScreenBuffer(100, 40)
	p.Draw(scr, image.Rect(0, 0, 100, 40))
	require.Len(t, p.buttonRects, len(permissionOptions), "all buttons need hit regions")

	selected := p.selectedOption

	// Hover the middle button: it highlights without moving the keyboard
	// cursor.
	middle := p.buttonRects[1]
	p.HandleMsg(tea.MouseMotionMsg(tea.Mouse{
		X: middle.Min.X + middle.Dx()/2,
		Y: middle.Min.Y,
	}))
	require.Equal(t, 1, p.hoverButton)
	require.Equal(t, selected, p.selectedOption, "hover must not change the keyboard choice")
	require.True(t, p.buttonOpts()[1].Hovered)

	// Clicking Deny responds with Deny and leaves the keyboard cursor alone.
	deny := p.buttonRects[2]
	action := p.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X:      deny.Min.X + deny.Dx()/2,
		Y:      deny.Min.Y,
		Button: tea.MouseLeft,
	}))
	response, ok := action.(ActionPermissionResponse)
	require.True(t, ok, "click must answer the request, got %T", action)
	require.Equal(t, PermissionDeny, response.Action)
	require.Equal(t, selected, p.selectedOption)

	// Leaving the buttons clears the hover.
	p.HandleMsg(tea.MouseMotionMsg(tea.Mouse{X: 0, Y: 0}))
	require.Equal(t, -1, p.hoverButton)
}

// TestPermissionsStackedButtonClicks forces a narrow dialog so the buttons
// stack and checks every recorded hit region answers with its own action.
func TestPermissionsStackedButtonClicks(t *testing.T) {
	t.Parallel()

	p := NewPermissions(newHoverCommon(), permission.PermissionRequest{
		ID: "perm-2", ToolName: "bash", Description: "Run tests",
	})
	// Narrow enough that the button labels cannot share one row.
	area := image.Rect(0, 0, 44, 30)
	scr := uv.NewScreenBuffer(area.Dx(), area.Dy())
	p.Draw(scr, area)
	require.Len(t, p.buttonRects, len(permissionOptions))
	require.Greater(t, p.buttonRects[1].Min.Y, p.buttonRects[0].Min.Y,
		"buttons must be stacked at this width")

	for i, rect := range p.buttonRects {
		action := p.HandleMsg(tea.MouseClickMsg(tea.Mouse{
			X:      rect.Min.X + rect.Dx()/2,
			Y:      rect.Min.Y,
			Button: tea.MouseLeft,
		}))
		response, ok := action.(ActionPermissionResponse)
		require.True(t, ok, "button %d must respond, got %T", i, action)
		require.Equal(t, permissionOptions[i].action, response.Action)
	}
}
