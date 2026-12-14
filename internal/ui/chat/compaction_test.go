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
