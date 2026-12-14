package list

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// itemAtRow returns the item index and item line at a viewport row.
func reverseWindowItemAt(l *List, y int) (int, int) {
	return l.ItemIndexAtPosition(0, y)
}

// TestList_ReverseRenderedOrder_TopAndBottom pins the basic visual contract
// of a reverse list: the top row is the last rendered item and the bottom row
// is the first one. It also pins that blank rows below an underfilled reverse
// window are not items.
func TestList_ReverseRenderedOrder_TopAndBottom(t *testing.T) {
	t.Parallel()

	items := make([]Item, 5)
	for i := range items {
		items[i] = newMultiLineItem("i"+strconv.Itoa(i), 1)
	}
	l := NewList(items...)
	l.SetSize(20, 5)
	l.SetReverse(true)
	_ = l.Render()

	idx, line := reverseWindowItemAt(l, 0)
	require.Equal(t, 4, idx, "top row must show the last rendered item")
	require.Equal(t, 0, line)
	idx, line = reverseWindowItemAt(l, 4)
	require.Equal(t, 0, idx, "bottom row must show the first item")
	require.Equal(t, 0, line)
	idx, _ = reverseWindowItemAt(l, 2)
	require.Equal(t, 2, idx, "middle row follows the flipped order")

	// The pointer highlights the row under it, not its mirror.
	require.True(t, l.HoverAt(0, 0))
	require.Equal(t, items[4], l.HoverItem())
	require.True(t, l.HoverAt(0, 4))
	require.Equal(t, items[0], l.HoverItem())

	// Underfilled: Render reverses only the three lines it produced, so the
	// content occupies rows 0..2 and the rest of the viewport is blank.
	under := NewList(
		newMultiLineItem("a", 1),
		newMultiLineItem("b", 1),
		newMultiLineItem("c", 1),
	)
	under.SetSize(20, 10)
	under.SetReverse(true)
	_ = under.Render()

	idx, _ = reverseWindowItemAt(under, 0)
	require.Equal(t, 2, idx, "top row is the last produced line")
	idx, _ = reverseWindowItemAt(under, 1)
	require.Equal(t, 1, idx)
	idx, _ = reverseWindowItemAt(under, 2)
	require.Equal(t, 0, idx, "bottom produced row is the first item")
	for y := 3; y < 10; y++ {
		idx, line = reverseWindowItemAt(under, y)
		require.Equalf(t, -1, idx, "row %d is below the produced window", y)
		require.Equalf(t, -1, line, "row %d is below the produced window", y)
	}
}

// TestList_ReverseWindowGeometryMatrix is the table-driven geometry matrix:
// multiple item heights, gaps, offsetLine, a partially visible first item,
// underfilled viewports, and the non-reverse control. Every expectation is
// derived from the actual Render output, so the mapping and the drawing
// cannot drift apart.
func TestList_ReverseWindowGeometryMatrix(t *testing.T) {
	t.Parallel()

	type itemSpec struct {
		id     string
		height int
	}
	type testCase struct {
		name                  string
		items                 []itemSpec
		height                int
		gap                   int
		offsetIdx, offsetLine int
		reverse               bool
	}

	cases := []testCase{
		{
			name:    "single line items",
			items:   []itemSpec{{"a", 1}, {"b", 1}, {"c", 1}, {"d", 1}, {"e", 1}},
			height:  5,
			reverse: true,
		},
		{
			name:    "multiple item heights",
			items:   []itemSpec{{"a", 3}, {"b", 1}, {"c", 4}, {"d", 2}},
			height:  6,
			reverse: true,
		},
		{
			name:    "gap rows are not items",
			items:   []itemSpec{{"a", 2}, {"b", 2}},
			height:  7,
			gap:     2,
			reverse: true,
		},
		{
			name:       "partially visible first item",
			items:      []itemSpec{{"a", 5}, {"b", 3}, {"c", 4}},
			height:     6,
			offsetIdx:  0,
			offsetLine: 2,
			reverse:    true,
		},
		{
			name:       "offset starts inside a gap",
			items:      []itemSpec{{"a", 4}, {"b", 6}},
			height:     5,
			gap:        3,
			offsetIdx:  0,
			offsetLine: 6,
			reverse:    true,
		},
		{
			name:    "underfilled viewport",
			items:   []itemSpec{{"a", 1}, {"b", 1}, {"c", 1}},
			height:  10,
			reverse: true,
		},
		{
			name:    "underfilled viewport with trailing gap",
			items:   []itemSpec{{"a", 2}, {"b", 2}},
			height:  10,
			gap:     1,
			reverse: true,
		},
		{
			name:       "scrolled with gap",
			items:      []itemSpec{{"a", 3}, {"b", 2}, {"c", 4}},
			height:     5,
			gap:        1,
			offsetIdx:  1,
			offsetLine: 1,
			reverse:    true,
		},
		{
			name:    "item clipped by the window end",
			items:   []itemSpec{{"a", 3}, {"b", 7}, {"c", 2}},
			height:  5,
			reverse: true,
		},
		{
			name:    "non reverse control",
			items:   []itemSpec{{"a", 3}, {"b", 1}, {"c", 4}, {"d", 2}},
			height:  6,
			reverse: false,
		},
		{
			name:       "non reverse partially visible first item",
			items:      []itemSpec{{"a", 5}, {"b", 3}, {"c", 4}},
			height:     6,
			offsetIdx:  0,
			offsetLine: 2,
			reverse:    false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			items := make([]Item, len(tc.items))
			idToIndex := make(map[string]int, len(tc.items))
			for i, spec := range tc.items {
				items[i] = newMultiLineItem(spec.id, spec.height)
				idToIndex[spec.id] = i
			}

			l := NewList(items...)
			l.SetSize(40, tc.height)
			l.SetGap(tc.gap)
			l.SetReverse(tc.reverse)
			l.offsetIdx = tc.offsetIdx
			l.offsetLine = tc.offsetLine

			rendered := strings.Split(l.Render(), "\n")
			gotIdx, gotLine := l.ScrollPosition()
			require.Equal(t, tc.offsetIdx, gotIdx, "Render must not clamp the test offset")
			require.Equal(t, tc.offsetLine, gotLine, "Render must not clamp the test offset")

			// Every described line is tagged "id:line", so the rendered
			// output itself is the expected mapping.
			for y := 0; y < tc.height; y++ {
				wantIdx, wantLine := -1, -1
				renderedLine := ""
				if y < len(rendered) {
					renderedLine = rendered[y]
				}
				if renderedLine != "" {
					id, line, ok := strings.Cut(renderedLine, ":")
					require.True(t, ok, "unexpected rendered line %q", renderedLine)
					var err error
					wantLine, err = strconv.Atoi(line)
					require.NoError(t, err)
					wantIdx, ok = idToIndex[id]
					require.True(t, ok, "unknown item id %q", id)
				}
				idx, line := reverseWindowItemAt(l, y)
				require.Equalf(t, wantIdx, idx, "row %d item (rendered %q)", y, renderedLine)
				require.Equalf(t, wantLine, line, "row %d item line (rendered %q)", y, renderedLine)
			}

			// Rows outside the viewport never resolve.
			for _, y := range []int{-1, tc.height} {
				idx, line := reverseWindowItemAt(l, y)
				require.Equal(t, -1, idx, "row %d is outside the viewport", y)
				require.Equal(t, -1, line, "row %d is outside the viewport", y)
			}

			// ItemViewportBounds must describe the block the item draws.
			for i, spec := range tc.items {
				firstRendered, lastRendered := -1, -1
				for y, line := range rendered {
					if line == "" {
						continue
					}
					id, _, ok := strings.Cut(line, ":")
					require.True(t, ok)
					if idToIndex[id] != i {
						continue
					}
					if firstRendered == -1 {
						firstRendered = y
					}
					lastRendered = y
				}

				top, height, ok := l.ItemViewportBounds(i)
				if firstRendered == -1 {
					require.Falsef(t, ok, "item %d must not be visible", i)
					continue
				}
				require.Truef(t, ok, "item %d must be visible", i)
				require.Equal(t, spec.height, height, "item %d height", i)
				require.LessOrEqualf(t, top, firstRendered,
					"item %d top %d must cover its first rendered row %d", i, top, firstRendered)
				require.Greaterf(t, top+height, lastRendered,
					"item %d bounds [%d,%d) must cover its last rendered row %d",
					i, top, top+height, lastRendered)
				if top >= 0 {
					require.Equalf(t, firstRendered, top,
						"item %d top must be its first on-screen row", i)
				}
			}
		})
	}
}

// TestList_ScrollByViewportKeepsContentOrder pins the wheel-facing scroll
// contract. Reverse changes only the order the window's lines are drawn in, so
// positive lines still advance the window toward later content in either
// mode; the caller never applies a reverse sign of its own.
func TestList_ScrollByViewportKeepsContentOrder(t *testing.T) {
	t.Parallel()

	for _, reverse := range []bool{false, true} {
		items := make([]Item, 10)
		for i := range items {
			items[i] = newMultiLineItem("i"+strconv.Itoa(i), 1)
		}
		l := NewList(items...)
		l.SetSize(20, 3)
		l.SetReverse(reverse)
		l.SetSelected(2)

		l.ScrollByViewport(4)
		require.Equalf(t, 4, l.Offset(), "reverse=%v: wheel down advances content", reverse)
		require.Equalf(t, 2, l.Selected(), "reverse=%v: the wheel must not move the selection", reverse)

		l.ScrollByViewport(-1)
		require.Equalf(t, 3, l.Offset(), "reverse=%v: wheel up backs out content", reverse)

		idx, _ := l.ItemIndexAtPosition(0, 0)
		if reverse {
			require.Equal(t, 5, idx, "reverse top row is the last content line of the window")
		} else {
			require.Equal(t, 3, idx, "non-reverse top row is the first content line")
		}
	}
}
