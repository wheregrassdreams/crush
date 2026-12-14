package common

import (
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
			require.Equal(t, "", ScrollbarGeometryRows(&sty, g, false))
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

	// Hover only changes styling, never the glyphs or the row count.
	hovered := ScrollbarHovered(&sty, height, content, viewport, 0, true)
	require.Equal(t, height, len(strings.Split(hovered, "\n")))
	require.Equal(t, ansi.Strip(rendered), ansi.Strip(hovered))
}
