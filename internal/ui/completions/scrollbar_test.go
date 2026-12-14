package completions

import (
	"fmt"
	"image"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func newScrollbarCompletions(count int) *Completions {
	c := New(lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle())
	items := make([]FileCompletionValue, count)
	for i := range items {
		items[i] = FileCompletionValue{Path: fmt.Sprintf("file-%02d.go", i)}
	}
	c.SetItems(items)
	return c
}

// completionBarGlyphs returns the glyph painted in the bar column of each
// rendered row, top to bottom.
func completionBarGlyphs(t *testing.T, c *Completions) string {
	t.Helper()

	rendered := c.Render()
	lines := strings.Split(rendered, "\n")
	var glyphs strings.Builder
	for _, line := range lines {
		stripped := ansi.Strip(line)
		runes := []rune(stripped)
		require.NotEmpty(t, stripped, "rendered row must not be empty")
		glyphs.WriteRune(runes[len(runes)-1])
	}
	return glyphs.String()
}

func TestCompletionScrollbarHiddenWhenNotNeeded(t *testing.T) {
	t.Parallel()

	c := newScrollbarCompletions(maxHeight)
	w, h := c.Size()
	require.Equal(t, maxHeight, h)

	rendered := c.Render()
	lines := strings.Split(rendered, "\n")
	require.Len(t, lines, h)
	for _, line := range lines {
		require.Equal(t, w, ansi.StringWidth(line),
			"a non-overflowing popup keeps its layout width")
	}
	require.NotContains(t, ansi.Strip(rendered), styles.ScrollbarThumb)
	require.NotContains(t, ansi.Strip(rendered), styles.ScrollbarTrack)
	require.True(t, c.ScrollbarRect(image.Rect(0, 0, w, h)).Empty(),
		"no bar rectangle when the list fits")
}

func TestCompletionScrollbarVisibleReservesOneColumn(t *testing.T) {
	t.Parallel()

	short := newScrollbarCompletions(maxHeight)
	wide, _ := short.Size()

	long := newScrollbarCompletions(maxHeight + 1)
	w, h := long.Size()
	require.Equal(t, maxHeight, h)
	require.Equal(t, wide+1, w, "the bar adds one column only while it is visible")
	require.Equal(t, wide+1, ansi.StringWidth(strings.Split(long.Render(), "\n")[0]))

	bar := long.ScrollbarRect(image.Rect(0, 0, w, h))
	require.Equal(t, image.Rect(w-1, 0, w, h), bar)
	require.True(t, long.scrollbarGeometry().Visible())
}

func TestCompletionScrollbarHoverAndDrag(t *testing.T) {
	t.Parallel()

	c := newScrollbarCompletions(20)
	w, h := c.Size()
	listWidth := w - 1
	require.Equal(t, maxHeight, h)
	// height 10, content 20, viewport 10: thumb rows 0..4, track rows 5..9.
	require.Equal(t, 5, c.scrollbarGeometry().ThumbSize)

	// Pointer over the track raises the bar affordance without hovering a
	// completion row.
	require.True(t, c.HoverAt(listWidth, 7))
	require.True(t, c.scrollbarHovered)
	require.Nil(t, c.list.HoverItem(), "the bar is not a completion row")
	glyphs := completionBarGlyphs(t, c)
	require.Equal(t, strings.Repeat(styles.ScrollbarThumbHover, 5)+
		strings.Repeat(styles.ScrollbarTrack, 5), glyphs)

	// Moving back onto a row lowers the bar and hovers the row instead.
	require.True(t, c.HoverAt(1, 0))
	require.False(t, c.scrollbarHovered)
	require.NotNil(t, c.list.HoverItem())
	require.Equal(t, strings.Repeat(styles.ScrollbarThumb, 5)+
		strings.Repeat(styles.ScrollbarTrack, 5), completionBarGlyphs(t, c))

	// Track click below the thumb pages down by one viewport; selection
	// stays put.
	require.True(t, c.HandleScrollbarPress(listWidth, h-1))
	require.Equal(t, 10, c.Offset(), "below the thumb pages toward later content")
	require.Equal(t, 0, c.Selected(), "a scrollbar click must not select a row")
	require.False(t, c.scrollbarDragging)

	// After scrolling to the bottom the thumb sits on rows 5..9, so a click
	// at the top row is on the track and pages back up.
	require.Equal(t, strings.Repeat(styles.ScrollbarTrack, 5)+
		strings.Repeat(styles.ScrollbarThumbHover, 5), completionBarGlyphs(t, c),
		"the clicked bar keeps its hover affordance")
	require.True(t, c.HandleScrollbarPress(listWidth, 0))
	require.Zero(t, c.Offset(), "above the thumb pages toward earlier content")
	require.Equal(t, 0, c.Selected(), "paging must not move the selection")

	// Dragging the thumb maps the pointer proportionally through the list.
	require.True(t, c.HandleScrollbarPress(listWidth, 2))
	require.True(t, c.scrollbarDragging)
	require.True(t, c.HandleScrollbarDrag(0))
	require.Zero(t, c.Offset(), "dragging the thumb to the top scrolls to the start")
	require.True(t, c.HandleScrollbarDrag(h-1))
	require.Equal(t, 10, c.Offset(), "dragging the thumb to the bottom scrolls to the end")
	require.Equal(t, 0, c.Selected(), "dragging must not move the selection")
	require.True(t, c.HandleScrollbarRelease())
	require.False(t, c.scrollbarDragging)
	require.False(t, c.HandleScrollbarDrag(0), "no drag survives release")
}

func TestCompletionScrollbarPressDoesNotActivateRow(t *testing.T) {
	t.Parallel()

	c := newScrollbarCompletions(20)
	w, _ := c.Size()
	listWidth := w - 1

	// Scroll partway first so the row at the top of the popup is not the
	// selected first completion.
	c.ScrollBy(5)
	require.Equal(t, 5, c.Offset())
	require.Equal(t, 0, c.Selected())

	// Pressing the track claims the pointer and pages without selecting the
	// row at that screen position.
	require.True(t, c.HandleScrollbarPress(listWidth, 0))
	require.Equal(t, 0, c.Offset())
	require.Equal(t, 0, c.Selected())
	require.Nil(t, c.list.HoverItem())

	// A press inside the list still reaches SelectAt normally.
	require.False(t, c.HandleScrollbarPress(1, 9))
}

func TestCompletionScrollbarHidesWhenFilterShrinksList(t *testing.T) {
	t.Parallel()

	c := newScrollbarCompletions(20)
	w, _ := c.Size()
	require.True(t, c.scrollbarGeometry().Visible())

	c.Filter("file-00")
	wFiltered, _ := c.Size()
	require.False(t, c.scrollbarGeometry().Visible())
	require.Equal(t, w-1, wFiltered, "hidden bar must give the column back")
}
