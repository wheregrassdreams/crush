package list

// Hoverable is implemented by items that can show a pointer hover state.
// Items that do not implement it are simply never hover targets.
type Hoverable interface {
	// SetHovered sets the hovered state. Implementations must bump their
	// version when the state changes so the list cache re-renders them.
	SetHovered(hovered bool)
}

// HoverRenderCallback returns a render callback that keeps every item's
// hovered state in sync with the list's current hover target. The hover
// target is tracked by item rather than index, so scrolling moves the
// highlight with the row instead of leaving it at a screen position.
//
// Lists that never set a hover target are unaffected: the callback only
// clears an already-clear state.
func HoverRenderCallback(l *List) RenderCallback {
	return func(_, _ int, item Item) Item {
		if hoverable, ok := item.(Hoverable); ok {
			hoverable.SetHovered(item == l.hoverItem)
			return hoverable.(Item)
		}
		return item
	}
}

// HoverItem returns the item currently under the pointer, or nil.
func (l *List) HoverItem() Item {
	return l.hoverItem
}

// SetHoverItem sets the hovered item, reporting whether it changed.
func (l *List) SetHoverItem(item Item) bool {
	if l.hoverItem == item {
		return false
	}
	l.hoverItem = item
	return true
}

// ClearHover removes the hover highlight, reporting whether anything was
// hovered.
func (l *List) ClearHover() bool {
	return l.SetHoverItem(nil)
}

// HoverAt resolves a viewport-relative cell to the item under it and makes
// that item the hover target. Cells in the gap between items or outside the
// viewport clear the highlight.
func (l *List) HoverAt(x, y int) bool {
	idx, _ := l.ItemIndexAtPosition(x, y)
	if idx < 0 {
		return l.ClearHover()
	}
	return l.SetHoverItem(l.items[idx])
}

// pruneHover clears the hover target when it is no longer part of the list,
// e.g. after filtering removed it.
func (l *List) pruneHover(items []Item) {
	if l.hoverItem == nil {
		return
	}
	for _, item := range items {
		if item == l.hoverItem {
			return
		}
	}
	l.hoverItem = nil
}
