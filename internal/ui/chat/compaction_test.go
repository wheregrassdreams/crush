package chat

import (
	"testing"

	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func TestCompactionItemInProgress(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewCompactionItem(&sty, CompactionData{
		ID:     "cmp-1",
		Status: CompactionInProgress,
	})
	require.True(t, item.Spinning(), "an in-progress compaction animates")
	require.Equal(t, CompactionItemID("cmp-1"), item.ID())

	rendered := ansi.Strip(item.Render(80))
	require.Contains(t, rendered, "Compacting context")
	require.False(t, item.CanExpand())
}

func TestCompactionItemCompletedSummary(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewCompactionItem(&sty, CompactionData{
		ID:      "cmp-1",
		Status:  CompactionCompleted,
		Summary: "## Kept context\n\n- parser entry points\n- test layout",
	})
	require.False(t, item.Spinning())
	require.True(t, item.CanExpand())
	require.False(t, item.Expanded(), "the summary starts collapsed")

	collapsed := ansi.Strip(item.Render(80))
	require.Contains(t, collapsed, "Context compacted")
	require.Contains(t, collapsed, "click or space to expand")
	require.NotContains(t, collapsed, "parser entry points",
		"a collapsed summary does not render its body")

	require.True(t, item.ToggleExpanded())
	expanded := ansi.Strip(item.Render(80))
	require.Contains(t, expanded, "Kept context")
	require.Contains(t, expanded, "parser entry points")
	require.Contains(t, expanded, "click or space to collapse")
	require.Equal(t, "## Kept context\n\n- parser entry points\n- test layout", item.BlockText(),
		"copying the block yields the source summary, not the rendered markdown")
}

func TestCompactionItemFailedAndCancelled(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	failed := NewCompactionItem(&sty, CompactionData{
		ID:     "cmp-1",
		Status: CompactionFailed,
		Error:  "summarizer timed out",
	})
	rendered := ansi.Strip(failed.Render(80))
	require.Contains(t, rendered, "FAILED")
	require.Contains(t, rendered, "Context compaction failed")
	require.Contains(t, rendered, "summarizer timed out")
	require.Equal(t, "summarizer timed out", failed.BlockText())
	require.False(t, failed.CanExpand())

	cancelled := NewCompactionItem(&sty, CompactionData{
		ID:     "cmp-1",
		Status: CompactionCancelled,
		Error:  "cancelled by the user",
	})
	rendered = ansi.Strip(cancelled.Render(80))
	require.Contains(t, rendered, "CANCELLED")
	require.Contains(t, rendered, "Context compaction cancelled")
	require.Contains(t, rendered, "cancelled by the user")
}

// TestCompactionItemStatusPatchKeepsItemInPlace proves the same item can be
// patched from in progress to completed, which is how the transcript avoids
// reordering a live card.
func TestCompactionItemStatusPatchKeepsItemInPlace(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewCompactionItem(&sty, CompactionData{ID: "cmp-1", Status: CompactionInProgress})
	require.True(t, item.Spinning())

	require.True(t, item.Update(CompactionData{
		ID:      "cmp-1",
		Status:  CompactionCompleted,
		Summary: "final summary",
	}))
	require.False(t, item.Spinning())
	require.Contains(t, ansi.Strip(item.Render(80)), "Context compacted")
	require.False(t, item.Update(item.Data()), "an unchanged patch reports no change")
}

func TestCompactionItemSpinnerAnimates(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	const width = 80
	item := NewCompactionItem(&sty, CompactionData{
		ID:     "cmp-spin",
		Status: CompactionInProgress,
	})
	require.True(t, item.Spinning())

	frames := map[string]struct{}{
		ansi.Strip(item.Render(width)): {},
	}
	for i := range 32 {
		before := item.Version()
		require.True(t, item.Advance(), "advance %d must move the spinner", i)
		require.Greater(t, item.Version(), before, "advance %d must bump the list version", i)
		frames[ansi.Strip(item.Render(width))] = struct{}{}
	}
	require.GreaterOrEqual(t, len(frames), 2,
		"in-progress compaction must render multiple distinct frames")
}

func TestCompactionItemTerminalStatusReplacesSpinnerAndCaches(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	const width = 80
	const innerWidth = width - MessageLeftPaddingTotal
	tests := []struct {
		name string
		data CompactionData
		want []string
	}{
		{
			name: "completed",
			data: CompactionData{
				ID:      "cmp-1",
				Status:  CompactionCompleted,
				Summary: "final summary",
			},
			want: []string{"Context compacted", "Summary"},
		},
		{
			name: "failed",
			data: CompactionData{
				ID:     "cmp-1",
				Status: CompactionFailed,
				Error:  "summarizer timed out",
			},
			want: []string{"FAILED", "Context compaction failed", "summarizer timed out"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			item := NewCompactionItem(&sty, CompactionData{
				ID:     tt.data.ID,
				Status: CompactionInProgress,
			})
			_ = item.Render(width)
			for range 9 {
				require.True(t, item.Advance())
			}

			require.True(t, item.Update(tt.data))
			require.False(t, item.Spinning())

			rendered := item.Render(width)
			stripped := ansi.Strip(rendered)
			require.NotContains(t, stripped, "Compacting context",
				"terminal status must replace the spinner")
			for _, want := range tt.want {
				require.Contains(t, stripped, want)
			}

			cached, _, ok := item.getCachedRender(innerWidth)
			require.True(t, ok, "terminal compaction must populate the content cache")
			require.Equal(t, ansi.Strip(cached), ansi.Strip(item.render(innerWidth)),
				"cached frame must match the terminal render")

			before := item.Version()
			require.False(t, item.Advance(), "terminal compaction must not animate")
			require.Equal(t, before, item.Version(),
				"terminal compaction must not bump the list version on Advance")
			require.Equal(t, rendered, item.Render(width),
				"terminal compaction render must be cached and stable")

			cachedAgain, _, ok := item.getCachedRender(innerWidth)
			require.True(t, ok)
			require.Equal(t, cached, cachedAgain)
		})
	}
}
