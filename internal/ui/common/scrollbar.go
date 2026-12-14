package common

import (
	"image"
	"strings"

	"github.com/charmbracelet/crush/internal/ui/styles"
)

// ScrollbarGeometry describes the vertical geometry of a one-column
// scrollbar: where the track is, where the thumb sits on it, and how a
// pointer row maps back to a content offset.
//
// The zero value is not visible. Call [NewScrollbarGeometry] to derive the
// geometry from the same inputs used to render the bar, so paint and hit
// testing share one source of truth.
type ScrollbarGeometry struct {
	// Height is the number of rows in the track.
	Height int
	// ContentSize is the total content height in rows.
	ContentSize int
	// ViewportSize is the visible content height in rows.
	ViewportSize int
	// Offset is the scroll position in rows from the top of the content.
	Offset int
	// ThumbTop is the first track row covered by the thumb.
	ThumbTop int
	// ThumbSize is the number of track rows covered by the thumb.
	ThumbSize int
}

// NewScrollbarGeometry computes the track and thumb geometry for a vertical
// scrollbar. It returns the zero value when the height is non-positive or
// the content fits the viewport, which is exactly when [Scrollbar] renders
// nothing.
func NewScrollbarGeometry(height, contentSize, viewportSize, offset int) ScrollbarGeometry {
	if height <= 0 || contentSize <= viewportSize {
		return ScrollbarGeometry{}
	}

	maxOffset := contentSize - viewportSize
	if maxOffset <= 0 {
		return ScrollbarGeometry{}
	}

	thumbSize := max(1, height*viewportSize/contentSize)
	trackSpace := height - thumbSize
	thumbPos := 0
	if trackSpace > 0 {
		offset = max(0, min(offset, maxOffset))
		thumbPos = min(trackSpace, offset*trackSpace/maxOffset)
	}

	return ScrollbarGeometry{
		Height:       height,
		ContentSize:  contentSize,
		ViewportSize: viewportSize,
		Offset:       offset,
		ThumbTop:     thumbPos,
		ThumbSize:    thumbSize,
	}
}

// Visible reports whether the scrollbar should be rendered.
func (g ScrollbarGeometry) Visible() bool {
	return g.Height > 0 && g.ContentSize > g.ViewportSize
}

// TrackSpace is the number of rows the thumb can travel: the track height
// minus the thumb height.
func (g ScrollbarGeometry) TrackSpace() int {
	return max(0, g.Height-g.ThumbSize)
}

// Track returns the track rectangle in local coordinates (one column wide,
// starting at the origin).
func (g ScrollbarGeometry) Track() image.Rectangle {
	if !g.Visible() {
		return image.Rectangle{}
	}
	return image.Rect(0, 0, 1, g.Height)
}

// Thumb returns the thumb rectangle in local coordinates (one column wide,
// positioned on the track).
func (g ScrollbarGeometry) Thumb() image.Rectangle {
	if !g.Visible() {
		return image.Rectangle{}
	}
	return image.Rect(0, g.ThumbTop, 1, g.ThumbTop+g.ThumbSize)
}

// ThumbContains reports whether track row y is covered by the thumb.
func (g ScrollbarGeometry) ThumbContains(y int) bool {
	return g.Visible() && y >= g.ThumbTop && y < g.ThumbTop+g.ThumbSize
}

// OffsetForThumbTop maps a desired thumb top row to a content offset,
// clamped to the scrollable range. Dragging a thumb should use
// ThumbTop at press time as the grab anchor and feed the pointer row minus
// that anchor here.
func (g ScrollbarGeometry) OffsetForThumbTop(thumbTop int) int {
	if !g.Visible() {
		return 0
	}
	trackSpace := g.TrackSpace()
	if trackSpace <= 0 {
		return 0
	}
	thumbTop = max(0, min(thumbTop, trackSpace))
	maxOffset := g.ContentSize - g.ViewportSize
	return min(maxOffset, thumbTop*maxOffset/trackSpace)
}

// PageDirection reports which way a track click at track row y should page:
// -1 for above the thumb, 1 for below it, and 0 when y is on the thumb.
func (g ScrollbarGeometry) PageDirection(y int) int {
	switch {
	case !g.Visible() || g.ThumbContains(y):
		return 0
	case y < g.ThumbTop:
		return -1
	default:
		return 1
	}
}

// Scrollbar renders a vertical scrollbar based on content and viewport size.
// Returns an empty string if content fits within viewport (no scrolling needed).
func Scrollbar(s *styles.Styles, height, contentSize, viewportSize, offset int) string {
	return ScrollbarHovered(s, height, contentSize, viewportSize, offset, false)
}

// ScrollbarHovered renders a scrollbar like [Scrollbar], using the hovered
// thumb style when hovered is true so the pointer affordance is visible.
func ScrollbarHovered(s *styles.Styles, height, contentSize, viewportSize, offset int, hovered bool) string {
	return ScrollbarGeometryRows(s, NewScrollbarGeometry(height, contentSize, viewportSize, offset), hovered)
}

// ScrollbarGeometryRows renders a scrollbar from precomputed geometry, so a
// caller that also hit-tests the same frame paints and tests identical rows.
func ScrollbarGeometryRows(s *styles.Styles, g ScrollbarGeometry, hovered bool) string {
	if !g.Visible() {
		return ""
	}

	thumbStyle := s.Dialog.ScrollbarThumb
	if hovered {
		thumbStyle = s.Dialog.ScrollbarThumbHover
	}

	var sb strings.Builder
	for i := range g.Height {
		if i > 0 {
			sb.WriteString("\n")
		}
		if g.ThumbContains(i) {
			sb.WriteString(thumbStyle.Render(styles.ScrollbarThumb))
		} else {
			sb.WriteString(s.Dialog.ScrollbarTrack.Render(styles.ScrollbarTrack))
		}
	}

	return sb.String()
}
