package model

import (
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"
)

// TestBackToBottomAppearsOnlyWhenScrolledAway checks the indicator is drawn
// off the bottom, hoverable, clickable, and gone once the transcript is back
// at the newest message.
func TestBackToBottomAppearsOnlyWhenScrolledAway(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.mouseHover = true
	u.chat.ScrollToTop()
	u.View()
	require.False(t, u.chat.AtBottom())
	require.False(t, u.backToBottomArea.Empty(), "scrolled-away transcript must show the pill")

	// Hover brightens the pill and clears any message hover underneath.
	mid := u.backToBottomArea.Min.Add(image.Pt(u.backToBottomArea.Dx()/2, 0))
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: mid.X, Y: mid.Y}))
	require.True(t, u.backToBottomHovered, "pointer over the pill must highlight it")

	// Clicking it returns to the bottom and hides the pill.
	u.Update(tea.MouseClickMsg(tea.Mouse{X: mid.X, Y: mid.Y, Button: tea.MouseLeft}))
	require.True(t, u.chat.AtBottom(), "clicking the pill must jump to the end")
	u.View()
	require.True(t, u.backToBottomArea.Empty(), "the pill hides at the bottom")
	require.False(t, u.backToBottomHovered)
}
