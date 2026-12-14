package model

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// priorityTodo returns a two-entry todo list whose in-progress task carries
// the given priority.
func priorityTodo(priority string) []session.Todo {
	return []session.Todo{
		{Content: "map the parser", Status: session.TodoStatusCompleted},
		{Content: "Fix the bug", Status: session.TodoStatusInProgress, Priority: priority},
	}
}

func TestTodoPillRendersDistinctPriorityBadges(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	sty := u.com.Styles

	tests := []struct {
		priority string
		label    string
		want     lipgloss.Style
	}{
		{"high", "H", sty.Pills.TodoPriorityHigh},
		{"medium", "M", sty.Pills.TodoPriorityMedium},
		{"low", "L", sty.Pills.TodoPriorityLow},
	}
	seen := map[string]bool{}
	for _, tt := range tests {
		badge := chat.TodoPriorityBadge(sty, tt.priority)
		require.Equal(t, tt.want.Render(tt.label), badge, tt.priority)

		pill := todoPill(priorityTodo(tt.priority), "⠋", false, sty, 120)
		require.Contains(t, pill, badge)
		require.Contains(t, ansi.Strip(pill), "⠋ To-Do 1/2 "+tt.label+"  Fix the bug")
		seen[badge] = true
	}
	require.Len(t, seen, 3, "each priority renders a distinct badge")

	// Semantic tokens: the three badges must not collapse to one hue.
	hi := sty.Pills.TodoPriorityHigh.GetForeground()
	med := sty.Pills.TodoPriorityMedium.GetForeground()
	lo := sty.Pills.TodoPriorityLow.GetForeground()
	require.NotEqual(t, hi, med)
	require.NotEqual(t, med, lo)
	require.NotEqual(t, hi, lo)
}

func TestTodoPillPriorityLevelsHaveStableWidth(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	sty := u.com.Styles

	for _, width := range []int{40, 80, 120} {
		high := todoPill(priorityTodo("high"), "⠋", false, sty, width)
		med := todoPill(priorityTodo("medium"), "⠋", false, sty, width)
		low := todoPill(priorityTodo("low"), "⠋", false, sty, width)
		require.Equal(t, lipgloss.Width(high), lipgloss.Width(med), "width %d", width)
		require.Equal(t, lipgloss.Width(med), lipgloss.Width(low), "width %d", width)
		require.Equal(t, pillHeightWithBorder, strings.Count(high, "\n")+1, "pill height stays fixed")
	}
}

func TestTodoPillEmptyOrUnknownPriorityAddsNoText(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	sty := u.com.Styles

	baseline := todoPill(priorityTodo(""), "⠋", false, sty, 120)
	for _, priority := range []string{"", "  ", "urgent", "critical"} {
		require.Empty(t, chat.TodoPriorityBadge(sty, priority), priority)
		got := todoPill(priorityTodo(priority), "⠋", false, sty, 120)
		require.Equal(t, baseline, got, priority)
	}
	require.NotContains(t, ansi.Strip(baseline), " H ")
	require.NotContains(t, ansi.Strip(baseline), " M ")
	require.NotContains(t, ansi.Strip(baseline), " L ")
}

func TestTodoPillNarrowWidthTruncatesWithoutOverflow(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	sty := u.com.Styles
	todos := []session.Todo{{
		Content:  strings.Repeat("a very long task name ", 8),
		Status:   session.TodoStatusInProgress,
		Priority: "high",
	}}

	for _, width := range []int{5, 10, 12, 20, 24, 30, 60} {
		pill := todoPill(todos, "⠋", false, sty, width)
		lines := strings.Split(pill, "\n")
		require.Len(t, lines, pillHeightWithBorder, "width %d", width)
		for _, line := range lines {
			require.LessOrEqual(t, lipgloss.Width(line), width, "width %d", width)
		}
		require.Contains(t, ansi.Strip(pill), "…")
	}
}

func TestTodoListNarrowWidthTruncatesPriorityRowsWithoutOverflow(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	sty := u.com.Styles
	todos := []session.Todo{
		{Content: strings.Repeat("high task ", 10), Status: session.TodoStatusPending, Priority: "high"},
		{Content: strings.Repeat("low task ", 10), Status: session.TodoStatusPending, Priority: "low"},
	}

	for _, width := range []int{16, 24, 40} {
		list := chat.FormatTodosList(sty, todos, "⠋", width)
		lines := strings.Split(list, "\n")
		require.Len(t, lines, 2)
		for _, line := range lines {
			require.LessOrEqual(t, ansi.StringWidth(line), width, "width %d", width)
		}
		require.Contains(t, ansi.Strip(list), "H")
		require.Contains(t, ansi.Strip(list), "L")
	}
}
