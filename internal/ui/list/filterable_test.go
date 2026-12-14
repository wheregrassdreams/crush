package list

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sahilm/fuzzy"
	"github.com/stretchr/testify/require"
)

// filterableTestItem is a multi-line item used to pin the interaction
// between filtering and scroll geometry. Every item renders the same
// number of lines so expected viewport contents are easy to derive.
type filterableTestItem struct {
	*Versioned
	label string
	lines int
}

func newFilterableTestItem(label string, lines int) *filterableTestItem {
	return &filterableTestItem{
		Versioned: NewVersioned(),
		label:     label,
		lines:     lines,
	}
}

func (i *filterableTestItem) Render(int) string {
	rows := make([]string, i.lines)
	for row := range rows {
		rows[row] = fmt.Sprintf("%s:%d", i.label, row)
	}
	return strings.Join(rows, "\n")
}

func (i *filterableTestItem) Filter() string { return i.label }

// SetMatch implements [MatchSettable] so FilteredItems exercises the same
// path the dialogs do, without changing the rendered output.
func (i *filterableTestItem) SetMatch(fuzzy.Match) {}

func filterableTestItems(labels ...string) []FilterableItem {
	items := make([]FilterableItem, 0, len(labels))
	for _, label := range labels {
		items = append(items, newFilterableTestItem(label, 2))
	}
	return items
}

func filterableScrollPosition(f *FilterableList) [2]int {
	idx, line := f.ScrollPosition()
	return [2]int{idx, line}
}

// TestFilterableList_RenderKeepsBottomPosition pins the invariant that a
// render does not move the scroll window. The list's bottom position often
// needs a partial line offset (offsetLine > 0), and resetting it on every
// frame leaves the last row below the viewport, so repeated wheel-down can
// never reveal it.
func TestFilterableList_RenderKeepsBottomPosition(t *testing.T) {
	t.Parallel()

	f := NewFilterableList(filterableTestItems(
		"item00", "item01", "item02", "item03", "item04", "item05",
		"item06", "item07", "item08", "item09", "item10", "item11",
	)...)
	f.SetSize(20, 5)
	f.ScrollToBottom()

	bottom := filterableScrollPosition(f)
	require.True(t, f.AtBottom())

	first := f.Render()
	for range 3 {
		require.Equal(t, bottom, filterableScrollPosition(f),
			"rendering must not shift the scroll window")
		require.Equal(t, first, f.Render(), "repeat renders must be stable")
	}

	require.True(t, f.AtBottom(), "bottom must stay the bottom across renders")
	lines := strings.Split(first, "\n")
	require.Len(t, lines, 5)
	require.Equal(t, "item11:1", lines[len(lines)-1],
		"the final row must stay visible at the bottom")
}

// TestFilterableList_RenderReappliesChangedFilter protects the resync role
// of Render: items set behind an active filter (a refresh path) must still
// be filtered before they are painted.
func TestFilterableList_RenderReappliesChangedFilter(t *testing.T) {
	t.Parallel()

	items := filterableTestItems("alpha", "bravo", "charlie")
	f := NewFilterableList(items...)
	f.SetSize(20, 10)
	f.SetFilter("bravo")
	require.Equal(t, 1, f.Len())
	require.Equal(t, "bravo:0\nbravo:1", f.Render())

	// A caller that replaces the underlying items while the query is
	// active must see the filter reapplied on the next render.
	listItems := make([]Item, len(items))
	for i, item := range items {
		listItems[i] = item
	}
	f.List.SetItems(listItems...)
	require.Equal(t, 3, f.Len())
	require.Equal(t, "bravo:0\nbravo:1", f.Render())
	require.Equal(t, 1, f.Len())
}
