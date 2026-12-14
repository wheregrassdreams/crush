package model

import (
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/stretchr/testify/require"
)

// wheelMsg builds the coalesced message a filter emits for deltaY raw wheel
// units at point.
func wheelMsg(point image.Point, deltaY float64) common.CoalescedWheelMsg {
	button := tea.MouseWheelDown
	if deltaY < 0 {
		button = tea.MouseWheelUp
	}
	return common.CoalescedWheelMsg{
		Mouse:  tea.Mouse{X: point.X, Y: point.Y, Button: button},
		DeltaY: deltaY,
	}
}

func TestWheelStep_ChatScrollsTwoLinesPerUnit(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.focus = uiFocusMain
	u.chat.ScrollToTop()
	u.View()
	point := u.layout.main.Min.Add(image.Pt(1, 1))
	require.Zero(t, u.chat.Offset())

	u.Update(wheelMsg(point, 1))
	require.Equal(t, 2, u.chat.Offset(), "one wheel unit must scroll two lines")

	u.Update(wheelMsg(point, 2))
	require.Equal(t, 6, u.chat.Offset(), "two coalesced units must scroll four more lines")

	u.Update(wheelMsg(point, -1))
	require.Equal(t, 4, u.chat.Offset(), "wheel up must be symmetric")

	u.Update(wheelMsg(point, -2))
	require.Zero(t, u.chat.Offset(), "two coalesced up units must scroll four lines")
	u.Update(wheelMsg(point, -1))
	require.Zero(t, u.chat.Offset(), "wheel up at the top must not scroll")

	u.Update(wheelMsg(point, 2))
	require.Equal(t, 4, u.chat.Offset(), "two coalesced units from the top must scroll four lines")
}

func TestWheelStep_ChatClampsAtBottom(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.focus = uiFocusMain
	u.chat.ScrollToBottom()
	u.View()
	point := u.layout.main.Min.Add(image.Pt(1, 1))
	bottom := u.chat.Offset()

	u.Update(wheelMsg(point, 1))
	require.Equal(t, bottom, u.chat.Offset(), "wheel down at the bottom must not scroll")

	u.Update(wheelMsg(point, 1000))
	require.Equal(t, bottom, u.chat.Offset(), "a large coalesced delta must clamp at the bottom")
}

func TestWheelStep_SidebarScrollsTwoLinesPerUnit(t *testing.T) {
	t.Parallel()

	u := newSidebarScrollTestUI(t)
	require.Greater(t, u.sidebarMaxOffsetVal, 10, "the sidebar must overflow for this test")
	point := u.layout.sidebar.Min.Add(image.Pt(1, 1))
	require.Zero(t, u.sidebarOffset)

	u.Update(wheelMsg(point, 1))
	require.Equal(t, 2, u.sidebarOffset, "one wheel unit must scroll two lines")

	u.Update(wheelMsg(point, 2))
	require.Equal(t, 6, u.sidebarOffset, "two coalesced units must scroll four more lines")

	u.Update(wheelMsg(point, -1))
	require.Equal(t, 4, u.sidebarOffset, "wheel up must be symmetric")

	u.Update(wheelMsg(point, -2))
	require.Zero(t, u.sidebarOffset, "two coalesced up units must scroll four lines")
	u.Update(wheelMsg(point, -1))
	require.Zero(t, u.sidebarOffset, "wheel up at the top must not scroll")

	u.Update(wheelMsg(point, 2))
	require.Equal(t, 4, u.sidebarOffset, "two coalesced units from the top must scroll four lines")
}

func TestWheelStep_SidebarClampsAtBottom(t *testing.T) {
	t.Parallel()

	u := newSidebarScrollTestUI(t)
	require.Greater(t, u.sidebarMaxOffsetVal, 10, "the sidebar must overflow for this test")
	point := u.layout.sidebar.Min.Add(image.Pt(1, 1))
	u.setSidebarScrollOffset(u.sidebarMaxOffsetVal)
	require.Equal(t, u.sidebarMaxOffsetVal, u.sidebarOffset)

	u.Update(wheelMsg(point, 1))
	require.Equal(t, u.sidebarMaxOffsetVal, u.sidebarOffset,
		"wheel down at the bottom must not scroll")

	u.Update(wheelMsg(point, 1000))
	require.Equal(t, u.sidebarMaxOffsetVal, u.sidebarOffset,
		"a large coalesced delta must clamp at the bottom")
}
