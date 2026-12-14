package list

import (
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestList_ReverseWindowGeometryOracle is a randomized sweep over item
// heights, gaps, viewport sizes, offsets, and reverse. It derives the expected
// item for every row from Render's own output, including the lines Render
// clamps away and the blank rows of an underfilled window.
func TestList_ReverseWindowGeometryOracle(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewSource(1))
	for caseNum := range 800 {
		itemCount := 1 + rng.Intn(6)
		heights := make([]int, itemCount)
		items := make([]Item, itemCount)
		idToIndex := make(map[string]int, itemCount)
		for i := range itemCount {
			heights[i] = 1 + rng.Intn(5)
			id := "i" + strconv.Itoa(i)
			items[i] = newMultiLineItem(id, heights[i])
			idToIndex[id] = i
		}
		gap := rng.Intn(3)
		viewport := 1 + rng.Intn(9)
		offsetIdx := rng.Intn(itemCount)
		offsetLine := rng.Intn(heights[offsetIdx] + gap + 1)
		reverse := rng.Intn(2) == 0

		l := NewList(items...)
		l.SetSize(40, viewport)
		l.SetGap(gap)
		l.SetReverse(reverse)
		l.offsetIdx = offsetIdx
		l.offsetLine = offsetLine

		// Render may clamp an offset past the end; the mapping then has to
		// describe the clamped window, which is what the next Render sees.
		out := l.Render()
		clampedIdx, clampedLine := l.ScrollPosition()
		if clampedIdx != offsetIdx || clampedLine != offsetLine {
			out = l.Render()
		}
		rendered := strings.Split(out, "\n")

		desc := fmt.Sprintf("case %d heights=%v gap=%d viewport=%d offset=(%d,%d) reverse=%v",
			caseNum, heights, gap, viewport, offsetIdx, offsetLine, reverse)

		for y := 0; y < viewport; y++ {
			wantIdx, wantLine := -1, -1
			line := ""
			if y < len(rendered) {
				line = rendered[y]
			}
			if line != "" {
				id, rest, ok := strings.Cut(line, ":")
				require.Truef(t, ok, "%s: bad line %q", desc, line)
				n, err := strconv.Atoi(rest)
				require.NoErrorf(t, err, "%s: bad line %q", desc, line)
				wantIdx = idToIndex[id]
				wantLine = n
			}
			gotIdx, gotLine := l.ItemIndexAtPosition(0, y)
			require.Equalf(t, wantIdx, gotIdx, "%s row %d", desc, y)
			require.Equalf(t, wantLine, gotLine, "%s row %d", desc, y)
		}

		for i := range items {
			firstRendered, lastRendered := -1, -1
			for y, line := range rendered {
				if line == "" {
					continue
				}
				id, _, _ := strings.Cut(line, ":")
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
				require.Falsef(t, ok, "%s item %d must not be visible", desc, i)
				continue
			}
			require.Truef(t, ok, "%s item %d must be visible", desc, i)
			require.Equalf(t, heights[i], height, "%s item %d height", desc, i)
			require.LessOrEqualf(t, top, firstRendered, "%s item %d top", desc, i)
			require.Greaterf(t, top+height, lastRendered, "%s item %d bottom", desc, i)
			if top >= 0 {
				require.Equalf(t, firstRendered, top, "%s item %d top row", desc, i)
			}
		}
	}
}
