// Package mouse provides a small z-ordered hit-region router for pointer
// events.
//
// Surfaces register their screen rectangles once per painted frame, in paint
// order. Hit testing walks the regions from the last pushed (topmost) to the
// first, so later regions win. An opaque region stops an event that it does
// not handle from reaching the regions below it, which keeps a modal from
// leaking clicks and wheels to whatever it covers.
package mouse

import (
	"image"

	tea "charm.land/bubbletea/v2"
)

// Buttons is a bitmask of pointer buttons a region accepts.
type Buttons uint8

// Pointer button bits.
const (
	ButtonLeft Buttons = 1 << iota
	ButtonMiddle
	ButtonRight
)

// Accepts reports whether the mask includes button.
func (b Buttons) Accepts(button tea.MouseButton) bool {
	mask := buttonMask(button)
	return mask != 0 && b&mask != 0
}

// buttonMask maps a terminal button to its region bit.
func buttonMask(button tea.MouseButton) Buttons {
	switch button {
	case tea.MouseLeft:
		return ButtonLeft
	case tea.MouseMiddle:
		return ButtonMiddle
	case tea.MouseRight:
		return ButtonRight
	default:
		return 0
	}
}

// Event is a pointer event delivered to a region. Point is local to the
// region's rectangle; Mouse is the original event in screen coordinates.
type Event struct {
	ID             string
	Point          image.Point
	Mouse          tea.Mouse
	DeltaX, DeltaY float64
}

// HoverEvent is a motion event. Enter is set on the first event over a
// region and Leave on the last one; motion within the same region has both
// clear, so a list can track the row under the pointer without re-entering.
type HoverEvent struct {
	Event
	Enter bool
	Leave bool
}

// Region is a rectangular pointer target on screen.
//
// A zero Buttons mask means the left button only. Callbacks are optional: a
// region with no callback for an event still claims the event when Opaque.
type Region struct {
	ID      string
	Rect    image.Rectangle
	Buttons Buttons
	Opaque  bool

	// Hover reports whether the event changed anything that needs a repaint.
	Hover func(HoverEvent) bool
	// Press is called for an accepted button press inside the region. The
	// region captures the pointer until Release.
	Press func(Event) tea.Cmd
	// Drag is called for motion while the press is captured.
	Drag func(Event)
	// Release ends a captured press, even when the pointer has left the
	// region.
	Release func(Event) tea.Cmd
	// Wheel is called for scroll events inside the region.
	Wheel func(Event) tea.Cmd
}

// Router dispatches pointer events to the regions of the current frame.
//
// The zero value is not usable; call NewRouter. A Router is not safe for
// concurrent use, which is fine because the UI drives it from the update
// goroutine.
type Router struct {
	regions   []Region
	hoveredID string
	// hoverPoint is the last pointer cell seen while hovering, so a leave
	// event can still carry a local position.
	hoverPoint image.Point
	captureID  string
}

// NewRouter returns an empty Router.
func NewRouter() *Router {
	return &Router{}
}

// BeginFrame drops the previous frame's regions, keeping any active hover
// and capture. Call it before pushing the regions of the new frame.
func (r *Router) BeginFrame() {
	r.regions = r.regions[:0]
}

// Push adds a region on top of the regions pushed so far.
func (r *Router) Push(region Region) {
	if region.Buttons == 0 {
		region.Buttons = ButtonLeft
	}
	r.regions = append(r.regions, region)
}

// WantsHover reports whether any region in the current frame reacts to
// pointer motion, in which case the terminal must report all motion events.
func (r *Router) WantsHover() bool {
	for i := range r.regions {
		if r.regions[i].Hover != nil && !r.regions[i].Rect.Empty() {
			return true
		}
	}
	return false
}

// Hovered returns the ID of the region under the pointer, or "" when no
// region is hovered.
func (r *Router) Hovered() string {
	return r.hoveredID
}

// ClearHover leaves the hovered region, if any, and reports whether there
// was one.
func (r *Router) ClearHover() bool {
	if r.hoveredID == "" {
		return false
	}
	mouse := tea.Mouse{X: r.hoverPoint.X, Y: r.hoverPoint.Y}
	r.leaveHovered(mouse)
	return true
}

// Motion updates the hovered region. It reports whether a region (or an
// opaque barrier) claimed the motion, and whether a callback changed state.
// Callers should not apply their own hover handling when handled is true.
func (r *Router) Motion(mouse tea.Mouse) (handled, changed bool) {
	p := image.Pt(mouse.X, mouse.Y)
	target, barrier := r.hoverTargetAt(p)
	if target == nil {
		return barrier, r.ClearHover()
	}

	if r.hoveredID != target.ID {
		if r.ClearHover() {
			changed = true
		}
		r.hoveredID = target.ID
		r.hoverPoint = p
		if target.Hover != nil && target.Hover(HoverEvent{
			Event: eventFor(target, mouse),
			Enter: true,
		}) {
			changed = true
		}
		return true, changed
	}

	r.hoverPoint = p
	if target.Hover != nil && target.Hover(HoverEvent{Event: eventFor(target, mouse)}) {
		changed = true
	}
	return true, changed
}

// Press dispatches a button press to the topmost region accepting it and
// captures that region for the following drag and release. It reports
// whether the event was claimed, which includes an opaque region with no
// press callback.
func (r *Router) Press(mouse tea.Mouse) (handled bool, cmd tea.Cmd) {
	mask := buttonMask(mouse.Button)
	if mask == 0 {
		return false, nil
	}
	p := image.Pt(mouse.X, mouse.Y)
	for i := len(r.regions) - 1; i >= 0; i-- {
		region := &r.regions[i]
		if !p.In(region.Rect) || region.Buttons&mask == 0 {
			continue
		}
		if region.Press != nil {
			r.captureID = region.ID
			return true, region.Press(eventFor(region, mouse))
		}
		if region.Opaque {
			return true, nil
		}
	}
	return false, nil
}

// Drag dispatches motion to the region that captured the press. It reports
// whether a press is captured, so callers can skip their legacy drag path
// even when the captured region has no drag callback.
func (r *Router) Drag(mouse tea.Mouse) bool {
	if r.captureID == "" {
		return false
	}
	region := r.regionByID(r.captureID)
	if region == nil || region.Drag == nil {
		return true
	}
	region.Drag(eventFor(region, mouse))
	return true
}

// Release ends the captured press and dispatches it to the capturing
// region, even if the pointer has left the region.
func (r *Router) Release(mouse tea.Mouse) (handled bool, cmd tea.Cmd) {
	if r.captureID == "" {
		return false, nil
	}
	id := r.captureID
	r.captureID = ""
	region := r.regionByID(id)
	if region == nil || region.Release == nil {
		return true, nil
	}
	return true, region.Release(eventFor(region, mouse))
}

// Wheel dispatches a scroll event to the topmost region with a wheel
// callback. An opaque region without one consumes the event so the surface
// below does not move.
func (r *Router) Wheel(mouse tea.Mouse, deltaX, deltaY float64) (handled bool, cmd tea.Cmd) {
	p := image.Pt(mouse.X, mouse.Y)
	for i := len(r.regions) - 1; i >= 0; i-- {
		region := &r.regions[i]
		if !p.In(region.Rect) {
			continue
		}
		if region.Wheel != nil {
			event := eventFor(region, mouse)
			event.DeltaX, event.DeltaY = deltaX, deltaY
			return true, region.Wheel(event)
		}
		if region.Opaque {
			return true, nil
		}
	}
	return false, nil
}

// hoverTargetAt returns the topmost region with a hover callback under p,
// stopping at an opaque region that has none.
func (r *Router) hoverTargetAt(p image.Point) (target *Region, barrier bool) {
	for i := len(r.regions) - 1; i >= 0; i-- {
		region := &r.regions[i]
		if !p.In(region.Rect) {
			continue
		}
		if region.Hover != nil {
			return region, false
		}
		if region.Opaque {
			return nil, true
		}
	}
	return nil, false
}

// leaveHovered clears the hovered region and sends it a leave event.
func (r *Router) leaveHovered(mouse tea.Mouse) {
	id := r.hoveredID
	r.hoveredID = ""
	if id == "" {
		return
	}
	region := r.regionByID(id)
	if region == nil || region.Hover == nil {
		return
	}
	region.Hover(HoverEvent{Event: eventFor(region, mouse), Leave: true})
}

// regionByID returns the most recently pushed region with id, or nil.
func (r *Router) regionByID(id string) *Region {
	for i := len(r.regions) - 1; i >= 0; i-- {
		if r.regions[i].ID == id {
			return &r.regions[i]
		}
	}
	return nil
}

// eventFor builds an event with coordinates local to region's rectangle.
func eventFor(region *Region, mouse tea.Mouse) Event {
	return Event{
		ID:    region.ID,
		Point: image.Pt(mouse.X, mouse.Y).Sub(region.Rect.Min),
		Mouse: mouse,
	}
}
