package mouse

import (
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"
)

func left(x, y int) tea.Mouse {
	return tea.Mouse{X: x, Y: y, Button: tea.MouseLeft}
}

func right(x, y int) tea.Mouse {
	return tea.Mouse{X: x, Y: y, Button: tea.MouseRight}
}

func TestPressUsesLocalCoordinates(t *testing.T) {
	t.Parallel()

	r := NewRouter()
	r.BeginFrame()
	var got Event
	r.Push(Region{
		ID:   "target",
		Rect: image.Rect(10, 5, 20, 10),
		Press: func(e Event) tea.Cmd {
			got = e
			return nil
		},
	})

	handled, cmd := r.Press(left(12, 7))
	require.True(t, handled)
	require.Nil(t, cmd)
	require.Equal(t, "target", got.ID)
	require.Equal(t, image.Pt(2, 2), got.Point)
	require.Equal(t, 12, got.Mouse.X)
}

func TestPressOutsideRegionIsNotHandled(t *testing.T) {
	t.Parallel()

	r := NewRouter()
	r.BeginFrame()
	r.Push(Region{ID: "target", Rect: image.Rect(0, 0, 5, 5), Opaque: true})

	handled, _ := r.Press(left(5, 0))
	require.False(t, handled, "a press outside every region falls through")
}

func TestZOrderLastPushedWins(t *testing.T) {
	t.Parallel()

	r := NewRouter()
	r.BeginFrame()
	var order []string
	r.Push(Region{
		ID:   "bottom",
		Rect: image.Rect(0, 0, 10, 10),
		Press: func(Event) tea.Cmd {
			order = append(order, "bottom")
			return nil
		},
	})
	r.Push(Region{
		ID:   "top",
		Rect: image.Rect(2, 2, 8, 8),
		Press: func(Event) tea.Cmd {
			order = append(order, "top")
			return nil
		},
	})

	handled, _ := r.Press(left(4, 4))
	require.True(t, handled)
	require.Equal(t, []string{"top"}, order, "the last pushed region wins")

	handled, _ = r.Press(left(1, 1))
	require.True(t, handled)
	require.Equal(t, []string{"top", "bottom"}, order, "outside the top region the lower one is hit")
}

func TestOpaqueRegionBlocksFallthrough(t *testing.T) {
	t.Parallel()

	t.Run("opaque without a callback swallows", func(t *testing.T) {
		t.Parallel()

		r := NewRouter()
		r.BeginFrame()
		called := false
		r.Push(Region{
			ID:   "base",
			Rect: image.Rect(0, 0, 20, 20),
			Press: func(Event) tea.Cmd {
				called = true
				return nil
			},
		})
		r.Push(Region{ID: "modal", Rect: image.Rect(0, 0, 20, 20), Opaque: true})

		handled, _ := r.Press(left(5, 5))
		require.True(t, handled)
		require.False(t, called, "opaque region must block the press below")
	})

	t.Run("non-opaque without a callback falls through", func(t *testing.T) {
		t.Parallel()

		r := NewRouter()
		r.BeginFrame()
		called := false
		r.Push(Region{
			ID:   "base",
			Rect: image.Rect(0, 0, 20, 20),
			Press: func(Event) tea.Cmd {
				called = true
				return nil
			},
		})
		r.Push(Region{ID: "overlay", Rect: image.Rect(0, 0, 20, 20)})

		handled, _ := r.Press(left(5, 5))
		require.True(t, handled)
		require.True(t, called, "a transparent region lets the press through")
	})
}

func TestButtonFiltering(t *testing.T) {
	t.Parallel()

	r := NewRouter()
	r.BeginFrame()
	var pressed []tea.MouseButton
	r.Push(Region{
		ID:   "left-only",
		Rect: image.Rect(0, 0, 10, 10),
		Press: func(e Event) tea.Cmd {
			pressed = append(pressed, e.Mouse.Button)
			return nil
		},
	})
	r.Push(Region{
		ID:      "right-only",
		Rect:    image.Rect(10, 0, 20, 10),
		Buttons: ButtonRight,
		Press: func(e Event) tea.Cmd {
			pressed = append(pressed, e.Mouse.Button)
			return nil
		},
	})

	handled, _ := r.Press(right(2, 2))
	require.False(t, handled, "left-only region must ignore a right click")

	handled, _ = r.Press(left(2, 2))
	require.True(t, handled)

	handled, _ = r.Press(left(12, 2))
	require.False(t, handled, "right-only region must ignore a left click")

	handled, _ = r.Press(right(12, 2))
	require.True(t, handled)
	require.Equal(t, []tea.MouseButton{tea.MouseLeft, tea.MouseRight}, pressed)
}

func TestHoverEnterLeaveAndSameRegion(t *testing.T) {
	t.Parallel()

	r := NewRouter()
	r.BeginFrame()
	var events []HoverEvent
	r.Push(Region{
		ID:   "a",
		Rect: image.Rect(0, 0, 10, 10),
		Hover: func(e HoverEvent) bool {
			events = append(events, e)
			return true
		},
	})
	r.Push(Region{
		ID:   "b",
		Rect: image.Rect(10, 0, 20, 10),
		Hover: func(e HoverEvent) bool {
			events = append(events, e)
			return true
		},
	})
	require.True(t, r.WantsHover())

	handled, changed := r.Motion(tea.Mouse{X: 1, Y: 1})
	require.True(t, handled)
	require.True(t, changed)
	require.Equal(t, "a", r.Hovered())
	require.Len(t, events, 1)
	require.True(t, events[0].Enter)

	handled, _ = r.Motion(tea.Mouse{X: 2, Y: 2})
	require.True(t, handled)
	require.Len(t, events, 2, "motion within the same region still reaches it")
	require.False(t, events[1].Enter)
	require.False(t, events[1].Leave)
	require.Equal(t, image.Pt(2, 2), events[1].Point)

	_, _ = r.Motion(tea.Mouse{X: 11, Y: 1})
	require.Equal(t, "b", r.Hovered())
	require.Len(t, events, 4)
	require.True(t, events[2].Leave, "leaving a region reports leave")
	require.True(t, events[3].Enter, "entering the next region reports enter")

	handled, _ = r.Motion(tea.Mouse{X: 40, Y: 40})
	require.False(t, handled)
	require.Empty(t, r.Hovered())
	require.Len(t, events, 5)
	require.True(t, events[4].Leave)
}

func TestOpaqueRegionBlocksHover(t *testing.T) {
	t.Parallel()

	r := NewRouter()
	r.BeginFrame()
	called := false
	r.Push(Region{
		ID:    "chat",
		Rect:  image.Rect(0, 0, 20, 20),
		Hover: func(HoverEvent) bool { called = true; return true },
	})
	r.Push(Region{ID: "modal", Rect: image.Rect(0, 0, 20, 20), Opaque: true})

	handled, _ := r.Motion(tea.Mouse{X: 5, Y: 5})
	require.True(t, handled, "the opaque region claims the motion")
	require.False(t, called, "hover must not leak through the modal")
	require.True(t, r.WantsHover(), "the lower region still asks for motion events")
}

func TestWheelFallthrough(t *testing.T) {
	t.Parallel()

	t.Run("non-opaque falls through", func(t *testing.T) {
		t.Parallel()

		r := NewRouter()
		r.BeginFrame()
		var got Event
		r.Push(Region{
			ID:   "chat",
			Rect: image.Rect(0, 0, 20, 20),
			Wheel: func(e Event) tea.Cmd {
				got = e
				return nil
			},
		})
		r.Push(Region{ID: "popup", Rect: image.Rect(2, 2, 8, 8)})

		handled, _ := r.Wheel(tea.Mouse{X: 4, Y: 4}, 0, 3)
		require.True(t, handled)
		require.Equal(t, 3.0, got.DeltaY)
		require.Equal(t, image.Pt(4, 4), got.Point)
	})

	t.Run("opaque swallows", func(t *testing.T) {
		t.Parallel()

		r := NewRouter()
		r.BeginFrame()
		called := false
		r.Push(Region{
			ID:   "chat",
			Rect: image.Rect(0, 0, 20, 20),
			Wheel: func(Event) tea.Cmd {
				called = true
				return nil
			},
		})
		r.Push(Region{ID: "modal", Rect: image.Rect(0, 0, 20, 20), Opaque: true})

		handled, _ := r.Wheel(tea.Mouse{X: 4, Y: 4}, 0, 1)
		require.True(t, handled)
		require.False(t, called)
	})

	t.Run("topmost wheel wins", func(t *testing.T) {
		t.Parallel()

		r := NewRouter()
		r.BeginFrame()
		var order []string
		r.Push(Region{
			ID:   "chat",
			Rect: image.Rect(0, 0, 20, 20),
			Wheel: func(Event) tea.Cmd {
				order = append(order, "chat")
				return nil
			},
		})
		r.Push(Region{
			ID:   "popup",
			Rect: image.Rect(2, 2, 8, 8),
			Wheel: func(Event) tea.Cmd {
				order = append(order, "popup")
				return nil
			},
		})

		_, _ = r.Wheel(tea.Mouse{X: 4, Y: 4}, 0, 1)
		require.Equal(t, []string{"popup"}, order)
	})
}

func TestDragCaptureByRegionID(t *testing.T) {
	t.Parallel()

	r := NewRouter()
	r.BeginFrame()
	var events []string
	r.Push(Region{
		ID:    "a",
		Rect:  image.Rect(0, 0, 10, 10),
		Press: func(Event) tea.Cmd { return nil },
		Drag:  func(Event) { events = append(events, "a-drag") },
		Release: func(Event) tea.Cmd {
			events = append(events, "a-release")
			return nil
		},
	})
	r.Push(Region{
		ID:    "b",
		Rect:  image.Rect(10, 0, 20, 10),
		Press: func(Event) tea.Cmd { return nil },
		Drag:  func(Event) { events = append(events, "b-drag") },
		Release: func(Event) tea.Cmd {
			events = append(events, "b-release")
			return nil
		},
	})

	require.False(t, r.Drag(left(12, 2)), "no capture yet")
	handled, _ := r.Press(left(2, 2))
	require.True(t, handled)

	require.True(t, r.Drag(left(12, 2)))
	require.Equal(t, []string{"a-drag"}, events, "drag stays with the captured region")

	// The regions change between frames; capture survives by ID.
	r.BeginFrame()
	r.Push(Region{
		ID:      "a",
		Rect:    image.Rect(0, 0, 10, 10),
		Release: func(Event) tea.Cmd { events = append(events, "a-release"); return nil },
	})
	handled, _ = r.Release(left(15, 5))
	require.True(t, handled)
	require.Equal(t, []string{"a-drag", "a-release"}, events)
	require.False(t, r.Drag(left(15, 5)), "release clears the capture")
}

func TestClearHover(t *testing.T) {
	t.Parallel()

	r := NewRouter()
	r.BeginFrame()
	var leftEvent *HoverEvent
	r.Push(Region{
		ID:   "target",
		Rect: image.Rect(0, 0, 10, 10),
		Hover: func(e HoverEvent) bool {
			if e.Leave {
				leftEvent = &e
			}
			return true
		},
	})

	require.False(t, r.ClearHover(), "nothing hovered yet")
	_, _ = r.Motion(tea.Mouse{X: 3, Y: 4})
	require.Equal(t, "target", r.Hovered())

	require.True(t, r.ClearHover())
	require.Empty(t, r.Hovered())
	require.NotNil(t, leftEvent)
	require.Equal(t, image.Pt(3, 4), leftEvent.Point)
}

func TestBeginFrameDropsRegions(t *testing.T) {
	t.Parallel()

	r := NewRouter()
	r.BeginFrame()
	r.Push(Region{ID: "old", Rect: image.Rect(0, 0, 10, 10), Opaque: true})
	r.BeginFrame()
	r.Push(Region{ID: "new", Rect: image.Rect(0, 0, 5, 5), Opaque: true})

	handled, _ := r.Press(left(7, 7))
	require.False(t, handled, "regions from the previous frame must not survive")
	handled, _ = r.Press(left(2, 2))
	require.True(t, handled)
}
