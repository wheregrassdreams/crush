package common

import (
	"image"
	"strings"
	"testing"

	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func TestNewScrollbarGeometry_Invisible(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                          string
		height, content, viewportSize int
	}{
		{name: "zero content", height: 20, content: 0, viewportSize: 10},
		{name: "content shorter than viewport", height: 20, content: 5, viewportSize: 10},
		{name: "content equals viewport", height: 20, content: 10, viewportSize: 10},
		{name: "zero height", height: 0, content: 100, viewportSize: 10},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			g := NewScrollbarGeometry(tt.height, tt.content, tt.viewportSize, 0)
			require.False(t, g.Visible())
			require.True(t, g.Track().Empty())
			require.True(t, g.Thumb().Empty())
			sty := styles.CharmtonePantera()
			require.Equal(t, "", ScrollbarGeometryRows(&sty, g, ScrollbarIdle))
		})
	}
}

func TestNewScrollbarGeometry_ThumbPosition(t *testing.T) {
	t.Parallel()

	const (
		height   = 20
		content  = 100
		viewport = 10
	)
	// thumbSize = 20*10/100 = 2, trackSpace = 18, maxOffset = 90.
	tests := []struct {
		name      string
		offset    int
		thumbTop  int
		pageAbove int
	}{
		{name: "top", offset: 0, thumbTop: 0},
		{name: "middle", offset: 45, thumbTop: 9},
		{name: "bottom", offset: 90, thumbTop: 18},
		{name: "past bottom clamps", offset: 1000, thumbTop: 18},
		{name: "negative clamps", offset: -10, thumbTop: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			g := NewScrollbarGeometry(height, content, viewport, tt.offset)
			require.True(t, g.Visible())
			require.Equal(t, 2, g.ThumbSize)
			require.Equal(t, tt.thumbTop, g.ThumbTop)
			require.Equal(t, [4]int{0, tt.thumbTop, 1, tt.thumbTop + 2}, [4]int{
				g.Thumb().Min.X, g.Thumb().Min.Y, g.Thumb().Max.X, g.Thumb().Max.Y,
			})
			require.True(t, g.ThumbContains(tt.thumbTop))
			require.False(t, g.ThumbContains(tt.thumbTop-1))
			require.False(t, g.ThumbContains(tt.thumbTop+2))
		})
	}
}

func TestNewScrollbarGeometry_MinimumThumbHeight(t *testing.T) {
	t.Parallel()

	// A huge document in a five-row track still gets a one-row thumb so the
	// scrollbar remains grabbable.
	g := NewScrollbarGeometry(5, 1000, 10, 0)
	require.True(t, g.Visible())
	require.Equal(t, 1, g.ThumbSize)
	require.Equal(t, 0, g.ThumbTop)
	require.Equal(t, 1, g.Thumb().Dy())

	g = NewScrollbarGeometry(5, 1000, 10, 990)
	require.Equal(t, 4, g.ThumbTop, "thumb stops at the end of the track")
	require.Equal(t, 1, g.ThumbSize)
}

func TestScrollbarGeometry_OffsetForThumbTopInvertsPosition(t *testing.T) {
	t.Parallel()

	g := NewScrollbarGeometry(20, 100, 10, 45)
	require.Equal(t, 9, g.ThumbTop)

	for _, top := range []int{-5, 0, 9, 18, 100} {
		offset := g.OffsetForThumbTop(top)
		clamped := max(0, min(top, g.TrackSpace()))
		expected := clamped * (g.ContentSize - g.ViewportSize) / g.TrackSpace()
		require.Equal(t, expected, offset, "thumb top %d", top)

		back := NewScrollbarGeometry(20, 100, 10, offset)
		require.Equal(t, clamped, back.ThumbTop,
			"round-tripping offset %d must restore the thumb row", offset)
	}
}

func TestScrollbarGeometry_PageDirection(t *testing.T) {
	t.Parallel()

	g := NewScrollbarGeometry(20, 100, 10, 45) // thumb rows 9..10
	require.Equal(t, -1, g.PageDirection(0))
	require.Equal(t, -1, g.PageDirection(8))
	require.Equal(t, 0, g.PageDirection(9))
	require.Equal(t, 0, g.PageDirection(10))
	require.Equal(t, 1, g.PageDirection(11))
	require.Equal(t, 1, g.PageDirection(19))

	invisible := NewScrollbarGeometry(20, 5, 10, 0)
	require.Zero(t, invisible.PageDirection(0))
}

func TestScrollbarGeometry_RectAndThumbRect(t *testing.T) {
	t.Parallel()

	g := NewScrollbarGeometry(20, 100, 10, 45)
	origin := image.Pt(79, 4)
	require.Equal(t, image.Rect(79, 4, 80, 24), g.Rect(origin))
	require.Equal(t, image.Rect(79, 13, 80, 15), g.ThumbRect(origin))
	require.Equal(t, image.Rect(79, 13, 80, 15), g.Thumb().Add(origin))

	invisible := NewScrollbarGeometry(20, 5, 10, 0)
	require.True(t, invisible.Rect(origin).Empty())
	require.True(t, invisible.ThumbRect(origin).Empty())
}

func TestScrollbarGeometry_HitTest(t *testing.T) {
	t.Parallel()

	g := NewScrollbarGeometry(20, 100, 10, 45) // thumb rows 9..10
	require.Equal(t, ScrollbarHitNone, g.HitTest(-1, 0), "left of the track")
	require.Equal(t, ScrollbarHitNone, g.HitTest(0, -1), "above the track")
	require.Equal(t, ScrollbarHitNone, g.HitTest(0, g.Height), "below the track")
	require.Equal(t, ScrollbarHitNone, g.HitTest(1, 0), "right of the track")
	require.Equal(t, ScrollbarHitThumb, g.HitTest(0, 9))
	require.Equal(t, ScrollbarHitThumb, g.HitTest(0, 10))
	require.Equal(t, ScrollbarHitTrack, g.HitTest(0, 8))
	require.Equal(t, ScrollbarHitTrack, g.HitTest(0, 11))
	require.Equal(t, ScrollbarHitTrack, g.HitTest(0, g.Height-1))

	invisible := NewScrollbarGeometry(20, 5, 10, 0)
	for y := range 20 {
		require.Equal(t, ScrollbarHitNone, invisible.HitTest(0, y),
			"an invisible bar must not claim pointer hits")
	}
}

func TestScrollbarGeometry_DragAnchorMapsProportionally(t *testing.T) {
	t.Parallel()

	// height 20, content 100, viewport 10: thumbSize 2, trackSpace 18,
	// maxOffset 90. Grab the thumb at row 10 while its top is 9, so the
	// grab anchor is 1 row below the top.
	g := NewScrollbarGeometry(20, 100, 10, 45)
	require.Equal(t, 9, g.ThumbTop)
	const grab = 1

	cases := []struct {
		pointerY int
		want     int
	}{
		{pointerY: 0, want: 0}, // dragging above the top clamps to the start
		{pointerY: grab, want: 0},
		{pointerY: 10, want: 45},  // back to the original row restores the offset
		{pointerY: 19, want: 90},  // dragging to the last row reaches the end
		{pointerY: 100, want: 90}, // past the bottom clamps to the end
	}
	for _, tc := range cases {
		got := g.OffsetForThumbTop(tc.pointerY - grab)
		require.Equalf(t, tc.want, got, "pointer row %d", tc.pointerY)
		back := NewScrollbarGeometry(20, 100, 10, got)
		require.Equalf(t, min(max(tc.pointerY-grab, 0), g.TrackSpace()), back.ThumbTop,
			"pointer row %d must round-trip to the same thumb row", tc.pointerY)
	}
}

func TestScrollbar_StableRendering(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	const (
		height   = 10
		content  = 40
		viewport = 10
	)

	// At the top the thumb covers the first quarter of the track.
	rendered := Scrollbar(&sty, height, content, viewport, 0)
	lines := strings.Split(rendered, "\n")
	require.Len(t, lines, height)
	for i, line := range lines {
		if i < 2 {
			require.Equal(t, styles.ScrollbarThumb, ansi.Strip(line))
		} else {
			require.Equal(t, styles.ScrollbarTrack, ansi.Strip(line))
		}
	}

	// At the bottom the thumb moves to the end and the line count is stable.
	bottom := Scrollbar(&sty, height, content, viewport, 30)
	lines = strings.Split(bottom, "\n")
	require.Len(t, lines, height)
	require.Equal(t, styles.ScrollbarThumb, ansi.Strip(lines[height-1]))

	// Hover swaps only the thumb glyph. The row count and the track rows
	// stay byte-identical, so the bar's footprint cannot change.
	hovered := ScrollbarHovered(&sty, height, content, viewport, 0, true)
	hoveredLines := strings.Split(hovered, "\n")
	require.Len(t, hoveredLines, height)
	for i, line := range hoveredLines {
		if i < 2 {
			require.Equal(t, styles.ScrollbarThumbHover, ansi.Strip(line))
		} else {
			require.Equal(t, styles.ScrollbarTrack, ansi.Strip(line))
		}
	}
}

// TestScrollbarStateGlyphs pins the thumb glyphs: idle is the thin centre
// line, hover and drag share U+2588 FULL BLOCK, and every glyph occupies
// exactly one terminal cell.
func TestScrollbarStateGlyphs(t *testing.T) {
	t.Parallel()

	idle := ScrollbarIdle.glyph()
	hover := ScrollbarHover.glyph()
	drag := ScrollbarDrag.glyph()

	require.Equal(t, "┃", idle)
	require.Equal(t, "█", hover)
	require.Equal(t, styles.ScrollbarThumb, idle)
	require.Equal(t, styles.ScrollbarThumbHover, hover)
	require.NotEqual(t, idle, hover, "hover must thicken the thumb")
	require.Equal(t, hover, drag, "drag must keep the hover glyph")

	for _, glyph := range []string{idle, hover, drag} {
		require.Equal(t, 1, ansi.StringWidth(glyph),
			"scrollbar glyph %q must stay one column wide", glyph)
	}

	// U+2588 FULL BLOCK is a block element: its ink covers the whole
	// cell, top to bottom, by definition. Assert the code point directly
	// so a future glyph swap cannot silently reintroduce the vertical
	// padding that made U+25AE look dashed.
	require.Equal(t, []rune{'\u2588'}, []rune(hover))
}

// TestScrollbarThumbFillHasNoVerticalGaps pins why the hover thumb is
// continuous by construction: every thumb row paints the same full-block
// cell, so rows join edge to edge with no blank space or vertical padding
// inside a row. A glyph like U+25AE would leave gaps even though the row
// count stayed correct.
func TestScrollbarThumbFillHasNoVerticalGaps(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	g := NewScrollbarGeometry(10, 40, 10, 0) // Thumb rows 0 and 1.
	require.Greater(t, g.ThumbSize, 1, "need a multi-row thumb to test continuity")

	lines := strings.Split(ScrollbarGeometryRows(&sty, g, ScrollbarHover), "\n")
	require.Len(t, lines, g.Height)

	thumbRows := lines[g.ThumbTop : g.ThumbTop+g.ThumbSize]
	require.Len(t, thumbRows, g.ThumbSize)
	for i, line := range thumbRows {
		require.Equal(t, styles.ScrollbarThumbHover, ansi.Strip(line),
			"thumb row %d must be inked by the full block", i)
		require.Equal(t, thumbRows[0], line,
			"thumb row %d must render identically to its neighbour so the rows join", i)
	}
}

// TestScrollbarThumbStyleColours pins the style contract: hover and drag use
// the idle thumb colour, so a state change only swaps the glyph.
func TestScrollbarThumbStyleColours(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	require.Equal(t, sty.Dialog.ScrollbarThumb.GetForeground(),
		sty.Dialog.ScrollbarThumbHover.GetForeground(),
		"the hover thumb colour must match the idle thumb colour")
	require.Equal(t, sty.Dialog.ScrollbarThumb.GetBackground(),
		sty.Dialog.ScrollbarThumbHover.GetBackground())
}

// thumbSGRPrefix returns the escape sequence that styles a thumb row, i.e.
// everything before its glyph. Comparing prefixes checks the colour without
// depending on the glyph.
func thumbSGRPrefix(t *testing.T, line, glyph string) string {
	t.Helper()

	prefix, _, found := strings.Cut(line, glyph)
	require.True(t, found, "line %q must contain thumb glyph %q", line, glyph)
	return prefix
}

// TestScrollbarGeometryRows_StateKeepsShape checks that state only swaps the
// thumb glyph: height, column width, colour, and track glyphs are identical.
func TestScrollbarGeometryRows_StateKeepsShape(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	g := NewScrollbarGeometry(10, 40, 10, 0)
	rendered := make(map[ScrollbarState][]string, 3)
	for _, state := range []ScrollbarState{ScrollbarIdle, ScrollbarHover, ScrollbarDrag} {
		lines := strings.Split(ScrollbarGeometryRows(&sty, g, state), "\n")
		require.Len(t, lines, g.Height, "state %d must not change the bar height", state)
		for _, line := range lines {
			require.Equal(t, 1, ansi.StringWidth(line), "state %d must stay one column wide", state)
		}
		rendered[state] = lines
	}

	for row := range g.Height {
		switch {
		case g.ThumbContains(row):
			require.Equal(t, styles.ScrollbarThumb, ansi.Strip(rendered[ScrollbarIdle][row]))
			require.Equal(t, styles.ScrollbarThumbHover, ansi.Strip(rendered[ScrollbarHover][row]))
			require.Equal(t, styles.ScrollbarThumbHover, ansi.Strip(rendered[ScrollbarDrag][row]),
				"drag must keep the hover glyph")

			idlePrefix := thumbSGRPrefix(t, rendered[ScrollbarIdle][row], styles.ScrollbarThumb)
			hoverPrefix := thumbSGRPrefix(t, rendered[ScrollbarHover][row], styles.ScrollbarThumbHover)
			dragPrefix := thumbSGRPrefix(t, rendered[ScrollbarDrag][row], styles.ScrollbarThumbHover)
			require.Equal(t, idlePrefix, hoverPrefix,
				"hover must keep the idle thumb colour")
			require.Equal(t, hoverPrefix, dragPrefix,
				"drag must keep the hover thumb colour")
			require.Equal(t, rendered[ScrollbarHover], rendered[ScrollbarDrag],
				"hover and drag must render identically")
		default:
			for _, state := range []ScrollbarState{ScrollbarIdle, ScrollbarHover, ScrollbarDrag} {
				require.Equal(t, styles.ScrollbarTrack, ansi.Strip(rendered[state][row]),
					"track row %d must be unchanged in state %d", row, state)
			}
		}
	}
}

func TestScrollbarStateFor_DragWinsOverHover(t *testing.T) {
	t.Parallel()

	require.Equal(t, ScrollbarIdle, ScrollbarStateFor(false, false))
	require.Equal(t, ScrollbarHover, ScrollbarStateFor(true, false))
	require.Equal(t, ScrollbarDrag, ScrollbarStateFor(false, true))
	require.Equal(t, ScrollbarDrag, ScrollbarStateFor(true, true))
}
