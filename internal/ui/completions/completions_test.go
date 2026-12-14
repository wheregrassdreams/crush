package completions

import (
	"fmt"
	"io"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/sahilm/fuzzy"
	"github.com/stretchr/testify/require"
)

func TestFilterPrefersExactBasenameStem(t *testing.T) {
	t.Parallel()

	c := New(lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle())
	c.SetItems([]FileCompletionValue{
		{Path: "internal/ui/chat/search.go"},
		{Path: "internal/ui/chat/user.go"},
	})

	c.Filter("user")

	filtered := c.filtered
	require.NotEmpty(t, filtered)
	first, ok := filtered[0].(*CompletionItem)
	require.True(t, ok)
	require.Equal(t, "internal/ui/chat/user.go", first.Text())
	require.NotEmpty(t, first.match.MatchedIndexes)
}

func TestFilterPrefersBasenamePrefix(t *testing.T) {
	t.Parallel()

	c := New(lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle())
	c.SetItems([]FileCompletionValue{
		{Path: "internal/ui/chat/mcp.go"},
		{Path: "internal/ui/model/chat.go"},
	})

	c.Filter("chat.g")

	filtered := c.filtered
	require.NotEmpty(t, filtered)
	first, ok := filtered[0].(*CompletionItem)
	require.True(t, ok)
	require.Equal(t, "internal/ui/model/chat.go", first.Text())
	require.NotEmpty(t, first.match.MatchedIndexes)
}

func TestNamePriorityTier(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		path     string
		query    string
		wantTier int
	}{
		{
			name:     "exact stem",
			path:     "internal/ui/chat/user.go",
			query:    "user",
			wantTier: tierExactName,
		},
		{
			name:     "basename prefix",
			path:     "internal/ui/model/chat.go",
			query:    "chat.g",
			wantTier: tierPrefixName,
		},
		{
			name:     "path segment exact",
			path:     "internal/ui/chat/mcp.go",
			query:    "chat",
			wantTier: tierPathSegment,
		},
		{
			name:     "fallback",
			path:     "internal/ui/chat/search.go",
			query:    "user",
			wantTier: tierFallback,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := namePriorityTier(tt.path, tt.query)
			require.Equal(t, tt.wantTier, got)
		})
	}
}

func TestFilterPrefersPathSegmentExact(t *testing.T) {
	t.Parallel()

	c := New(lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle())
	c.SetItems([]FileCompletionValue{
		{Path: "internal/ui/model/xychat.go"},
		{Path: "internal/ui/chat/mcp.go"},
	})

	c.Filter("chat")

	filtered := c.filtered
	require.NotEmpty(t, filtered)
	first, ok := filtered[0].(*CompletionItem)
	require.True(t, ok)
	require.Equal(t, "internal/ui/chat/mcp.go", first.Text())
}

// forceTrueColor pins lipgloss's color profile so color assertions are
// deterministic regardless of the test environment. Not parallel: it
// mutates package state.
func forceTrueColor(t *testing.T) {
	t.Helper()
	old := lipgloss.Writer
	lipgloss.Writer = colorprofile.NewWriter(io.Discard, []string{"COLORTERM=truecolor"})
	t.Cleanup(func() { lipgloss.Writer = old })
}

func TestRenderItem_FocusedMatchUsesFocusedForeground(t *testing.T) {
	forceTrueColor(t)

	// Distinct colors for every role so the rendered SGR sequences are
	// unambiguous: focused fg "38;2;51;51;51", match fg "38;2;85;85;85".
	normal := lipgloss.NewStyle().Foreground(lipgloss.Color("#111111")).Background(lipgloss.Color("#222222"))
	focused := lipgloss.NewStyle().Foreground(lipgloss.Color("#333333")).Background(lipgloss.Color("#444444"))
	match := lipgloss.NewStyle().Foreground(lipgloss.Color("#555555")).Underline(true)

	item := NewCompletionItem("pricing_plans.go",
		FileCompletionValue{Path: "pricing_plans.go"}, normal, focused, focused, match)
	item.SetMatch(fuzzy.Match{Str: "pricing_plans.go", MatchedIndexes: []int{0, 1, 2}})

	// On the focused row the match highlight must not keep the match
	// foreground; themes where it equals the focused background (e.g. a
	// monochrome palette) would render matched text invisibly.
	item.SetFocused(true)
	focusedOut := item.Render(30)
	require.Contains(t, focusedOut, "38;2;51;51;51")
	require.NotContains(t, focusedOut, "38;2;85;85;85")

	// On a blurred row the match foreground applies as-is.
	item.SetFocused(false)
	blurredOut := item.Render(30)
	require.Contains(t, blurredOut, "38;2;85;85;85")
}

// TestOpenWithoutHostFiles covers the plain filesystem path: @ in the ACP
// frontend passes no host-file callback, so Open must not call a nil
// function.
func TestOpenWithoutHostFiles(t *testing.T) {
	t.Parallel()

	c := New(lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle())
	msg, ok := c.Open(1, 10, nil)().(CompletionItemsLoadedMsg)
	require.True(t, ok, "Open must still load filesystem completions")
	require.NotNil(t, msg)
}

// TestNavigationKeysDoNotInsertCompletion guards the ctrl+n/p contract: they
// move the selection and leave the popup open. Only Enter/Tab inserts.
func TestNavigationKeysDoNotInsertCompletion(t *testing.T) {
	t.Parallel()

	c := New(lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle())
	c.SetItems([]FileCompletionValue{{Path: "a.go"}, {Path: "b.go"}})

	msg, handled := c.Update(tea.KeyPressMsg{Code: 'n', Mod: tea.ModCtrl})
	require.True(t, handled)
	require.Nil(t, msg, "ctrl+n must not insert a completion")
	require.True(t, c.IsOpen())
	require.Equal(t, 1, c.list.Selected())

	msg, handled = c.Update(tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
	require.True(t, handled)
	require.Nil(t, msg, "ctrl+p must not insert a completion")
	require.True(t, c.IsOpen())
	require.Equal(t, 0, c.list.Selected())

	msg, handled = c.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, handled)
	selection, ok := msg.(SelectionMsg[FileCompletionValue])
	require.True(t, ok, "Enter must select the hovered item")
	require.Equal(t, "a.go", selection.Value.Path)
	require.False(t, c.IsOpen())
}

// TestCompletionMouseHoverScrollAndClick covers the popup's pointer surface:
// hover tints a row, the wheel scrolls the window, and a click moves the
// selection without inserting.
func TestCompletionMouseHoverScrollAndClick(t *testing.T) {
	t.Parallel()

	c := New(lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle())
	items := make([]FileCompletionValue, 20)
	for i := range items {
		items[i] = FileCompletionValue{Path: fmt.Sprintf("file-%02d.go", i)}
	}
	c.SetItems(items)

	require.True(t, c.HoverAt(1, 0), "hover must land on a row")
	require.NotNil(t, c.list.HoverItem())
	require.True(t, c.ClearHover())

	before := c.list.Offset()
	c.ScrollBy(3)
	require.Equal(t, before+3, c.list.Offset(), "the wheel scrolls without moving the selection")

	selected := c.list.Selected()
	require.True(t, c.SelectAt(1, 2), "a click selects the row under the pointer")
	require.NotEqual(t, selected, c.list.Selected())
	require.True(t, c.IsOpen(), "a click only selects; Enter inserts")
}

// completionTextAtRow returns the completion text shown at a viewport row.
func reversedPopupTextAtRow(t *testing.T, c *Completions, y int) string {
	t.Helper()
	idx, _ := c.list.ItemIndexAtPosition(1, y)
	require.GreaterOrEqual(t, idx, 0, "row %d has no completion", y)
	return c.filtered[idx].(*CompletionItem).Text()
}

// hoveredCompletionText returns the text of the list's hover target.
func reversedPopupHoverText(t *testing.T, c *Completions) string {
	t.Helper()
	item, ok := c.list.HoverItem().(*CompletionItem)
	require.True(t, ok, "a completion must be hovered")
	return item.Text()
}

// TestCompletionReversedPopupPointerRows covers the @ popup's reversed drawing:
// the first completion is drawn at the bottom row and the last visible one at
// the top, so pointer hit testing must follow the rendered order rather than
// content order.
func TestCompletionReversedPopupPointerRows(t *testing.T) {
	t.Parallel()

	c := New(lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle())
	items := make([]FileCompletionValue, 20)
	for i := range items {
		items[i] = FileCompletionValue{Path: fmt.Sprintf("file-%02d.go", i)}
	}
	c.SetItems(items)

	require.Equal(t, 10, c.height, "the popup shows ten rows")
	require.Equal(t, "file-09.go", reversedPopupTextAtRow(t, c, 0),
		"the top row shows the last item of the window")
	require.Equal(t, "file-09.go", reversedPopupTextAtRow(t, c, 0))
	require.Equal(t, "file-00.go", reversedPopupTextAtRow(t, c, 9),
		"the bottom row shows the first item")
	require.Equal(t, "file-05.go", reversedPopupTextAtRow(t, c, 4))

	// Hover follows the rendered row, not its mirror.
	require.True(t, c.HoverAt(1, 0))
	require.Equal(t, "file-09.go", reversedPopupHoverText(t, c))
	require.True(t, c.HoverAt(1, 9))
	require.Equal(t, "file-00.go", reversedPopupHoverText(t, c))

	// Clicking the top row selects the item drawn there.
	require.True(t, c.SelectAt(1, 0))
	require.Equal(t, 9, c.list.Selected(), "clicking the top row selects the top item")
	require.True(t, c.SelectAt(1, 9))
	require.Equal(t, 0, c.list.Selected(), "clicking the bottom row selects the first item")
	require.True(t, c.IsOpen(), "a click only selects; Enter inserts")
}

// TestCompletionReversedPopupWheel pins the wheel contract: wheel down
// moves the visible window toward later content, wheel up toward earlier
// content, without moving the selection or needing a reverse compensation.
func TestCompletionReversedPopupWheel(t *testing.T) {
	t.Parallel()

	c := New(lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle())
	items := make([]FileCompletionValue, 20)
	for i := range items {
		items[i] = FileCompletionValue{Path: fmt.Sprintf("file-%02d.go", i)}
	}
	c.SetItems(items)

	require.Equal(t, 0, c.list.Offset())
	require.Equal(t, 0, c.list.Selected())

	c.ScrollBy(3) // wheel down
	require.Equal(t, 3, c.list.Offset(), "wheel down advances toward later content")
	require.Equal(t, 0, c.list.Selected(), "the wheel must not move the selection")
	require.Equal(t, "file-12.go", reversedPopupTextAtRow(t, c, 0))
	require.Equal(t, "file-03.go", reversedPopupTextAtRow(t, c, 9))

	c.ScrollBy(-3) // wheel up
	require.Equal(t, 0, c.list.Offset(), "wheel up returns toward earlier content")
}
