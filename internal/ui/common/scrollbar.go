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

// Rect returns the screen rectangle of the track for a bar whose top-left
// cell is origin. The rectangle is one column wide, exactly Height rows
// tall, and empty when the bar is not visible.
func (g ScrollbarGeometry) Rect(origin image.Point) image.Rectangle {
	return g.Track().Add(origin)
}

// Thumb returns the thumb rectangle in local coordinates (one column wide,
// positioned on the track).
func (g ScrollbarGeometry) Thumb() image.Rectangle {
	if !g.Visible() {
		return image.Rectangle{}
	}
	return image.Rect(0, g.ThumbTop, 1, g.ThumbTop+g.ThumbSize)
}

// ThumbRect returns the screen rectangle of the thumb for a bar whose
// top-left cell is origin.
func (g ScrollbarGeometry) ThumbRect(origin image.Point) image.Rectangle {
	return g.Thumb().Add(origin)
}

// ScrollbarHit classifies what part of a scrollbar a pointer cell hits.
type ScrollbarHit uint8

const (
	// ScrollbarHitNone is a cell outside the painted track.
	ScrollbarHitNone ScrollbarHit = iota
	// ScrollbarHitTrack is a cell on the track outside the thumb.
	ScrollbarHitTrack
	// ScrollbarHitThumb is a cell covered by the thumb.
	ScrollbarHitThumb
)

// HitTest classifies the pointer cell (x, y) in the bar's local coordinate
// space, where (0, 0) is the track's top-left cell. It reports
// [ScrollbarHitThumb] on the thumb, [ScrollbarHitTrack] on the rest of the
// track, and [ScrollbarHitNone] outside an invisible or one-column bar.
func (g ScrollbarGeometry) HitTest(x, y int) ScrollbarHit {
	if !g.Visible() || x != 0 || y < 0 || y >= g.Height {
		return ScrollbarHitNone
	}
	if g.ThumbContains(y) {
		return ScrollbarHitThumb
	}
	return ScrollbarHitTrack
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

// ScrollbarState is the pointer interaction state of a scrollbar thumb.
// Every state paints a glyph that is exactly one cell wide, so switching
// state never changes the bar's width or reflows the layout.
type ScrollbarState int

const (
	// ScrollbarIdle is the resting thumb.
	ScrollbarIdle ScrollbarState = iota
	// ScrollbarHover is the thumb with the pointer over it, not dragging.
	ScrollbarHover
	// ScrollbarDrag is the thumb captured by an active drag.
	ScrollbarDrag
)

// ScrollbarStateFor maps pointer flags to a scrollbar state. Dragging wins
// over hover: a captured thumb keeps its drag affordance even while the
// pointer is outside the bar.
func ScrollbarStateFor(hovered, dragging bool) ScrollbarState {
	if dragging {
		return ScrollbarDrag
	}
	if hovered {
		return ScrollbarHover
	}
	return ScrollbarIdle
}

// glyph returns the block element that fills the thumb cell for this state.
// Idle draws a thin centre line; hover and drag share U+2588 FULL BLOCK,
// which inks the whole cell. Block elements span the full cell height, so a
// multi-row thumb has no vertical padding and its rows join into one
// continuous bar.
func (st ScrollbarState) glyph() string {
	if st == ScrollbarIdle {
		return styles.ScrollbarThumb
	}
	return styles.ScrollbarThumbHover
}

// Scrollbar renders a vertical scrollbar based on content and viewport size.
// Returns an empty string if content fits within viewport (no scrolling needed).
func Scrollbar(s *styles.Styles, height, contentSize, viewportSize, offset int) string {
	return ScrollbarGeometryRows(s, NewScrollbarGeometry(height, contentSize, viewportSize, offset), ScrollbarIdle)
}

// ScrollbarHovered renders a scrollbar like [Scrollbar], using the hovered
// thumb style when hovered is true so the pointer affordance is visible.
func ScrollbarHovered(s *styles.Styles, height, contentSize, viewportSize, offset int, hovered bool) string {
	return ScrollbarGeometryRows(s, NewScrollbarGeometry(height, contentSize, viewportSize, offset), ScrollbarStateFor(hovered, false))
}

// ScrollbarGeometryRows renders a scrollbar from precomputed geometry, so a
// caller that also hit-tests the same frame paints and tests identical rows.
// The state only swaps the thumb glyph: the thumb colour, the number of rows,
// and the column width are identical in every state.
func ScrollbarGeometryRows(s *styles.Styles, g ScrollbarGeometry, state ScrollbarState) string {
	if !g.Visible() {
		return ""
	}

	thumbStyle := s.Dialog.ScrollbarThumb
	if state != ScrollbarIdle {
		thumbStyle = s.Dialog.ScrollbarThumbHover
	}
	thumb := state.glyph()

	var sb strings.Builder
	for i := range g.Height {
		if i > 0 {
			sb.WriteString("\n")
		}
		if g.ThumbContains(i) {
			sb.WriteString(thumbStyle.Render(thumb))
		} else {
			sb.WriteString(s.Dialog.ScrollbarTrack.Render(styles.ScrollbarTrack))
		}
	}

	return sb.String()
}
