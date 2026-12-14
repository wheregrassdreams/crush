package completions

import (
	"fmt"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func newTestCompletions(files []FileCompletionValue) *Completions {
	c := New(lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle())
	c.SetItems(files)
	return c
}

func selectedCompletionPath(t *testing.T, c *Completions) string {
	t.Helper()
	idx := c.list.Selected()
	require.GreaterOrEqual(t, idx, 0)
	require.Less(t, idx, len(c.filtered))
	item, ok := c.filtered[idx].(*CompletionItem)
	require.True(t, ok)
	value, ok := item.Value().(FileCompletionValue)
	require.True(t, ok)
	return value.Path
}

func pressTab(t *testing.T, c *Completions) {
	t.Helper()
	msg, handled := c.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	require.True(t, handled, "Tab must be consumed by the popup")
	require.Nil(t, msg, "Tab must swap views without selecting")
}

func TestTreeViewTabPreservesQuerySelectionAndEnter(t *testing.T) {
	t.Parallel()

	files := []FileCompletionValue{
		{Path: "internal/ui/model/ui.go"},
		{Path: "internal/ui/completions/completions.go"},
		{Path: "internal/ui/completions/tree.go"},
		{Path: "main.go"},
	}
	c := newTestCompletions(files)
	c.Filter("tree.go")
	require.Equal(t, "tree.go", c.Query())
	require.Equal(t, "internal/ui/completions/tree.go", selectedCompletionPath(t, c))

	pressTab(t, c)
	require.Equal(t, viewTree, c.view)
	require.Equal(t, "tree.go", c.Query(), "the typed query must survive the swap")
	require.Equal(t, "internal/ui/completions/tree.go", selectedCompletionPath(t, c),
		"the selected entry must survive the swap")

	out := ansi.Strip(c.Render())
	require.Contains(t, out, "internal/")
	require.Contains(t, out, "completions/")
	require.Contains(t, out, "tree.go")

	// Enter inserts the same mention from the tree view.
	msg, handled := c.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, handled)
	selection, ok := msg.(SelectionMsg[FileCompletionValue])
	require.True(t, ok, "Enter on a tree file must select its mention")
	require.Equal(t, "internal/ui/completions/tree.go", selection.Value.Path)
	require.False(t, c.IsOpen())
}

func TestTreeViewTabBackRestoresFuzzySelection(t *testing.T) {
	t.Parallel()

	files := []FileCompletionValue{
		{Path: "a/one.go"},
		{Path: "b/two.go"},
		{Path: "c/three.go"},
	}
	c := newTestCompletions(files)
	c.Filter(".")
	require.Equal(t, ".", c.Query())
	require.Len(t, c.filtered, 3)
	c.list.SetSelected(1)
	c.list.ScrollToSelected()
	require.Equal(t, "b/two.go", selectedCompletionPath(t, c))

	pressTab(t, c)
	require.Equal(t, viewTree, c.view)
	require.Equal(t, ".", c.Query())
	require.Equal(t, "b/two.go", selectedCompletionPath(t, c))

	pressTab(t, c)
	require.Equal(t, viewFuzzy, c.view)
	require.Equal(t, ".", c.Query())
	require.Equal(t, "b/two.go", selectedCompletionPath(t, c))
	require.Len(t, c.filtered, 3)
}

func TestTreeViewFilterAndEsc(t *testing.T) {
	t.Parallel()

	c := newTestCompletions([]FileCompletionValue{
		{Path: "internal/ui/model/ui.go"},
		{Path: "internal/ui/completions/completions.go"},
		{Path: "main.go"},
	})
	pressTab(t, c)
	require.Equal(t, viewTree, c.view)

	c.Filter("main.go")
	require.Equal(t, "main.go", c.Query())
	require.Equal(t, "main.go", selectedCompletionPath(t, c))
	out := ansi.Strip(c.Render())
	require.Contains(t, out, "main.go")
	require.NotContains(t, out, "completions.go", "non-matching files stay out of the tree")

	msg, handled := c.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.True(t, handled)
	require.IsType(t, ClosedMsg{}, msg)
	require.False(t, c.IsOpen())
}

func TestTreeViewMouseHoverClickScrollbar(t *testing.T) {
	t.Parallel()

	files := make([]FileCompletionValue, 20)
	for i := range files {
		files[i] = FileCompletionValue{Path: fmt.Sprintf("dir/file-%02d.go", i)}
	}
	c := newTestCompletions(files)
	pressTab(t, c)
	require.Equal(t, viewTree, c.view)
	require.Equal(t, 21, len(c.filtered), "directory row plus twenty files")
	require.True(t, c.scrollbarGeometry().Visible())

	// The top visible row is directory row 0; the next row is file-00.
	idx, _ := c.list.ItemIndexAtPosition(1, 1)
	require.Equal(t, 1, idx)
	item, ok := c.list.ItemAt(idx).(*CompletionItem)
	require.True(t, ok)

	require.True(t, c.HoverAt(1, 1))
	require.Same(t, item, c.list.HoverItem(), "hover must follow the rendered tree row")
	require.True(t, c.ClearHover())

	require.True(t, c.SelectAt(1, 1))
	require.Equal(t, 1, c.Selected())
	require.Equal(t, "dir/file-00.go", selectedCompletionPath(t, c))
	require.True(t, c.IsOpen(), "a click only selects; Enter inserts")

	before := c.Offset()
	c.ScrollBy(3)
	require.Equal(t, before+3, c.Offset(), "the wheel scrolls tree rows")
	require.Equal(t, 1, c.Selected(), "scrolling must not change the tree selection")

	// Scrollbar hit testing and paging use the tree rows' geometry.
	w, h := c.Size()
	listWidth := w - 1
	require.True(t, c.HandleScrollbarPress(listWidth, h-1))
	require.Equal(t, 1, c.Selected(), "a scrollbar press must not select a row")
	require.Greater(t, c.Offset(), before+3)
	require.False(t, c.HandleScrollbarPress(1, 1))

	// Swapping back to the fuzzy list keeps the reverse hit-testing contract:
	// the top rendered row is the last visible item in content order.
	c.Filter("file-")
	pressTab(t, c)
	require.Equal(t, viewFuzzy, c.view)
	require.Equal(t, 10, c.height)
	topIdx, _ := c.list.ItemIndexAtPosition(1, 0)
	require.Greater(t, topIdx, 0)
	require.True(t, c.HoverAt(1, 0))
	require.Same(t, c.list.ItemAt(topIdx), c.list.HoverItem())
}

func TestTreeViewDirectoryRowsAndEnter(t *testing.T) {
	t.Parallel()

	c := newTestCompletions([]FileCompletionValue{
		{Path: "dir/a.go"},
		{Path: "dir/b.go"},
		{Path: "root.go"},
	})
	pressTab(t, c)
	out := ansi.Strip(c.Render())
	require.Contains(t, out, "dir/")
	require.Contains(t, out, "a.go")
	require.Contains(t, out, "b.go")
	require.Contains(t, out, "root.go")
	require.Contains(t, out, "  a.go", "children must be indented under their directory")

	// A directory row is selectable and Enter returns its path like the flat
	// list does, rather than inventing a different activation rule.
	require.True(t, c.SelectAt(1, 0))
	require.Equal(t, "dir", selectedCompletionPath(t, c))
	msg, handled := c.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, handled)
	selection, ok := msg.(SelectionMsg[FileCompletionValue])
	require.True(t, ok)
	require.Equal(t, "dir", selection.Value.Path)
	require.False(t, c.IsOpen())
}
