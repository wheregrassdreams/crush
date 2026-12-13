package agent

import (
	"testing"

	"github.com/charmbracelet/crush/internal/toolmeta"
	"github.com/stretchr/testify/require"
)

// Names cycle through one shuffle: each comes up once per lap, so no name
// repeats until every other one has been used.
func TestSubagentNamerCyclesThroughShuffle(t *testing.T) {
	t.Parallel()
	var n subagentNamer
	firstName := func() string {
		first, _, ok := toolmeta.SplitSubagentName(n.name("task"))
		require.True(t, ok)
		return first.Key
	}
	lap := make([]string, len(toolmeta.SubagentFirstNames))
	seen := map[string]bool{}
	for i := range lap {
		lap[i] = firstName()
		require.False(t, seen[lap[i]], "%s came up twice in one lap", lap[i])
		seen[lap[i]] = true
	}
	for i := range lap {
		require.Equal(t, lap[i], firstName(), "the second lap repeats the first")
	}
}

// A label that happens to start with a first name, like "jan-report", is
// still a label and gets a first name of its own.
func TestSubagentNameAlwaysAddsAFirstName(t *testing.T) {
	t.Parallel()
	var n subagentNamer
	first, label, ok := toolmeta.SplitSubagentName(n.name(" jan-report "))
	require.True(t, ok)
	require.Equal(t, "jan-report", label)
	require.NotEmpty(t, first.Key)
	require.Empty(t, n.name("  "))
}

func TestSubagentDisplayName(t *testing.T) {
	t.Parallel()
	first, label := toolmeta.SubagentDisplayName("bjorn-explore-subagents-code")
	require.Equal(t, "Björn", first)
	require.Equal(t, "explore-subagents-code", label)

	first, label = toolmeta.SubagentDisplayName("audit")
	require.Empty(t, first)
	require.Equal(t, "audit", label)
}
