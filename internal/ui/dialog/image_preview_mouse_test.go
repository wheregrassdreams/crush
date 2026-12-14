package dialog

import (
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

// drawPreview paints the preview at the standard test size.
func drawPreview(p *ImagePreview) {
	p.Draw(uv.NewScreenBuffer(120, 40), image.Rect(0, 0, 120, 40))
}

// arrowCenter returns the middle cell of a navigation arrow.
func arrowCenter(rect image.Rectangle) image.Point {
	return image.Pt(rect.Min.X+rect.Dx()/2, rect.Min.Y)
}

func clickPreview(p *ImagePreview, point image.Point) Action {
	return p.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))
}

func TestPreviewArrowClickNavigates(t *testing.T) {
	t.Parallel()

	p := newTestPreview(t, 3, false)
	p.index = 1
	drawPreview(p)
	require.False(t, p.prevArrow.Empty(), "the previous arrow must be painted")
	require.False(t, p.nextArrow.Empty(), "the next arrow must be painted")

	action := clickPreview(p, arrowCenter(p.nextArrow))
	require.IsType(t, ActionCmd{}, action)
	require.Equal(t, 2, p.index)

	action = clickPreview(p, arrowCenter(p.prevArrow))
	require.IsType(t, ActionCmd{}, action)
	require.Equal(t, 1, p.index)

	// The arrows clamp at the ends of the gallery.
	p.index = 0
	require.Nil(t, clickPreview(p, arrowCenter(p.prevArrow)))
	require.Equal(t, 0, p.index)
	p.index = 2
	require.Nil(t, clickPreview(p, arrowCenter(p.nextArrow)))
	require.Equal(t, 2, p.index)

	// A click inside the card but away from the arrows is swallowed.
	center := p.card.Min.Add(image.Pt(p.card.Dx()/2, p.card.Dy()/2))
	require.Nil(t, clickPreview(p, center))
}

func TestPreviewWheelNavigates(t *testing.T) {
	t.Parallel()

	p := newTestPreview(t, 3, false)
	drawPreview(p)

	action := p.HandleMsg(common.CoalescedWheelMsg{
		Mouse:  tea.Mouse{X: p.card.Min.X + 1, Y: p.card.Min.Y + 1},
		DeltaY: 1,
	})
	require.IsType(t, ActionCmd{}, action)
	require.Equal(t, 1, p.index)

	action = p.HandleMsg(common.CoalescedWheelMsg{DeltaY: -1})
	require.IsType(t, ActionCmd{}, action)
	require.Equal(t, 0, p.index)

	// Wheel up at the first image and down at the last are no-ops.
	require.Nil(t, p.HandleMsg(common.CoalescedWheelMsg{DeltaY: -1}))
	require.Equal(t, 0, p.index)
	p.index = 2
	require.Nil(t, p.HandleMsg(common.CoalescedWheelMsg{DeltaY: 1}))
	require.Equal(t, 2, p.index)
}

func TestPreviewClickOutsideStillCloses(t *testing.T) {
	t.Parallel()

	p := newTestPreview(t, 2, false)
	drawPreview(p)
	require.IsType(t, ActionClose{}, clickPreview(p, image.Pt(0, 0)))
}

func TestPreviewArrowHover(t *testing.T) {
	t.Parallel()

	p := newTestPreview(t, 3, false)
	drawPreview(p)
	require.True(t, p.HandlesHover(), "a multi-image gallery has hover affordances")

	p.HandleMsg(tea.MouseMotionMsg(tea.Mouse{X: arrowCenter(p.nextArrow).X, Y: arrowCenter(p.nextArrow).Y}))
	require.True(t, p.hoverNext)
	require.False(t, p.hoverPrev)

	// Hovering only changes colors: the hit box stays under the pointer.
	before := p.nextArrow
	drawPreview(p)
	require.Equal(t, before, p.nextArrow, "hover must not move the arrow")

	p.HandleMsg(tea.MouseMotionMsg(tea.Mouse{X: 0, Y: 0}))
	require.False(t, p.hoverNext)
	require.False(t, p.hoverPrev)
}

func TestPreviewSingleImageHasNoArrows(t *testing.T) {
	t.Parallel()

	p := newTestPreview(t, 1, false)
	drawPreview(p)
	require.True(t, p.prevArrow.Empty())
	require.True(t, p.nextArrow.Empty())
	require.False(t, p.HandlesHover())

	// A click inside the card does nothing, a click outside closes.
	center := p.card.Min.Add(image.Pt(p.card.Dx()/2, p.card.Dy()/2))
	require.Nil(t, clickPreview(p, center))
	require.IsType(t, ActionClose{}, clickPreview(p, image.Pt(0, 0)))
}

func TestPreviewNavigationBounds(t *testing.T) {
	t.Parallel()

	p := newTestPreview(t, 2, false)
	require.Nil(t, p.navigate(-1))
	require.Equal(t, 0, p.index)
	require.IsType(t, ActionCmd{}, p.navigate(1))
	require.Equal(t, 1, p.index)
	require.Nil(t, p.navigate(1))
	require.Equal(t, 1, p.index)

	// Keyboard navigation is unchanged by the pointer support.
	action := p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyLeft})
	require.IsType(t, ActionCmd{}, action)
	require.Equal(t, 0, p.index)
	require.IsType(t, ActionClose{}, p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEscape}))

	// A preview with no images cannot navigate anywhere.
	empty := newTestPreview(t, 0, false)
	require.Nil(t, empty.navigate(1))
	require.Equal(t, 0, empty.index)
}
