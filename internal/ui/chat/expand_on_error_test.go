package chat

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/message"
	tools "github.com/charmbracelet/crush/internal/toolmeta"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// errorItem builds a finished bash call and, when result is not nil, feeds
// the result through [ToolMessageItem.SetResult] the way the UI does.
func errorItem(t *testing.T, sty *styles.Styles, result *message.ToolResult) ToolMessageItem {
	t.Helper()
	item := NewToolMessageItem(sty, "m1",
		message.ToolCall{ID: "c1", Name: tools.BashToolName, Input: `{"command":"false"}`, Finished: true},
		nil, false, "/tmp",
	)
	if result != nil {
		item.SetResult(result)
	}
	return item
}

func expanded(t *testing.T, item ToolMessageItem) bool {
	t.Helper()
	state, ok := item.(BlockExpandState)
	require.True(t, ok, "tool items implement BlockExpandState")
	return state.Expanded()
}

// Failed calls open by policy; successful and in-flight calls do not, and
// reads stay collapsed because a miss there is routine.
func TestShouldAutoExpandTool(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		tool   string
		status ToolStatus
		want   bool
	}{
		{"failed bash", tools.BashToolName, ToolStatusError, true},
		{"failed write", tools.WriteToolName, ToolStatusError, true},
		{"failed mcp tool", "mcp_server_tool", ToolStatusError, true},
		{"failed view", tools.ViewToolName, ToolStatusError, false},
		{"failed glob", tools.GlobToolName, ToolStatusError, false},
		{"failed grep", tools.GrepToolName, ToolStatusError, false},
		{"failed ls", tools.LSToolName, ToolStatusError, false},
		{"failed sourcegraph", tools.SourcegraphToolName, ToolStatusError, false},
		{"successful bash", tools.BashToolName, ToolStatusSuccess, false},
		{"running bash", tools.BashToolName, ToolStatusRunning, false},
		{"bash awaiting permission", tools.BashToolName, ToolStatusAwaitingPermission, false},
		{"canceled bash", tools.BashToolName, ToolStatusCanceled, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, shouldAutoExpandTool(tt.tool, tt.status))
		})
	}
}

// A live failure opens the card and shows the whole failing output, not just
// the truncated ERROR line. Other terminal states leave it closed.
func TestErrorResultAutoExpands(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()

	t.Run("error", func(t *testing.T) {
		t.Parallel()

		item := errorItem(t, &sty, &message.ToolResult{
			ToolCallID: "c1",
			Name:       tools.BashToolName,
			Content:    "go build failed\nundefined: Widget\nmake: *** exit 1",
			IsError:    true,
		})

		require.True(t, expanded(t, item), "a failed call opens by default")
		out := ansi.Strip(item.Render(80))
		require.Contains(t, out, "ERROR")
		require.Contains(t, out, "undefined: Widget", "the failing output is visible")
		require.Contains(t, out, "make: *** exit 1", "every line of the failure is visible")
		require.NotContains(t, out, "lines hidden")
	})

	t.Run("success", func(t *testing.T) {
		t.Parallel()

		item := errorItem(t, &sty, &message.ToolResult{
			ToolCallID: "c1",
			Name:       tools.BashToolName,
			Content:    "all good",
		})
		require.False(t, expanded(t, item), "a successful call stays collapsed")
	})

	t.Run("non-fatal warning", func(t *testing.T) {
		t.Parallel()

		// A partial multiedit is a successful result with a note, not a
		// failure, so it must not expand on its own.
		item := NewMultiEditToolMessageItem(&sty,
			message.ToolCall{
				ID:       "c1",
				Name:     tools.MultiEditToolName,
				Input:    `{"file_path":"/tmp/x.go","edits":[{"old_string":"a","new_string":"b"}]}`,
				Finished: true,
			},
			&message.ToolResult{
				ToolCallID: "c1",
				Name:       tools.MultiEditToolName,
				Content:    "1 of 2 edits applied",
				Metadata:   `{"edits_applied":1,"edits_failed":[{"index":1,"error":"no match"}]}`,
			},
			false,
		)
		require.False(t, expanded(t, item), "a successful call with a note stays collapsed")
	})

	t.Run("running", func(t *testing.T) {
		t.Parallel()

		item := errorItem(t, &sty, nil)
		require.False(t, expanded(t, item), "a running call stays collapsed")
	})

	t.Run("canceled turn", func(t *testing.T) {
		t.Parallel()

		item := NewToolMessageItem(&sty, "m1",
			message.ToolCall{ID: "c1", Name: tools.BashToolName, Input: `{"command":"false"}`, Finished: true},
			&message.ToolResult{ToolCallID: "c1", Content: "context canceled", IsError: true},
			true, "/tmp",
		)
		require.False(t, expanded(t, item), "an interruption is not a tool failure")
	})
}

// A failure restored from history opens like a live one.
func TestRestoredErrorResultAutoExpands(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewToolMessageItem(&sty, "m1",
		message.ToolCall{ID: "c1", Name: tools.BashToolName, Input: `{"command":"false"}`, Finished: true},
		&message.ToolResult{ToolCallID: "c1", Content: "boom", IsError: true},
		false, "/tmp",
	)
	require.True(t, expanded(t, item))
}

// Reads never auto-expand on failure, but their error still says more is
// behind the tag and the user can open it by hand.
func TestReadToolErrorStaysCollapsed(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewToolMessageItem(&sty, "m1",
		message.ToolCall{ID: "c1", Name: tools.ViewToolName, Input: `{"file_path":"/tmp/missing.go"}`, Finished: true},
		&message.ToolResult{
			ToolCallID: "c1",
			Content: "open /tmp/missing.go: no such file or directory; the path was checked twice and the " +
				"whole lookup was retried after a directory change before failing for good\n" +
				"SECOND LINE ONLY VISIBLE WHEN EXPANDED",
			IsError: true,
		},
		false, "/tmp",
	)

	require.False(t, expanded(t, item), "a failed read stays collapsed")
	out := ansi.Strip(item.Render(80))
	require.Contains(t, out, "no such file or directory")
	require.Contains(t, out, "lines hidden", "the collapsed card hints that more is hidden")
	require.NotContains(t, out, "SECOND LINE ONLY VISIBLE WHEN EXPANDED")

	item.(Expandable).ToggleExpanded()
	require.True(t, expanded(t, item))
	require.Contains(t, ansi.Strip(item.Render(80)), "SECOND LINE ONLY VISIBLE WHEN EXPANDED")
}

// A user's collapse wins over the auto-expand policy, including for results
// that arrive after the toggle.
func TestUserCollapseSticksAfterAutoExpand(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := errorItem(t, &sty, &message.ToolResult{
		ToolCallID: "c1", Content: "first failure", IsError: true,
	})
	require.True(t, expanded(t, item), "the failure auto-expands first")

	require.False(t, item.(Expandable).ToggleExpanded(), "the user collapses it")
	require.False(t, expanded(t, item))

	// A later update re-delivers the result; the user's choice holds.
	item.SetResult(&message.ToolResult{
		ToolCallID: "c1", Content: "second failure", IsError: true,
	})
	require.False(t, expanded(t, item), "a later error must not re-open a collapsed card")

	// A status change does not re-open it either.
	item.SetStatus(ToolStatusCanceled)
	require.False(t, expanded(t, item))
}

// A running card with no output has nothing to expand, but once live
// output is long enough the user can open it. Expanding by hand before the
// result arrives disables the auto-expand policy: the card stays as the
// user left it.
func TestUserExpandBeforeResultIsNotOverridden(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := errorItem(t, &sty, nil)
	require.False(t, item.(Expandable).ToggleExpanded(),
		"a running card with no output has nothing to expand")

	item.(LiveOutputItem).SetLiveOutput(strings.Repeat("streaming line\n", 20))
	_ = item.Render(80)
	require.True(t, item.(Expandable).ToggleExpanded(),
		"the user opens the running card once it has output")

	item.SetResult(&message.ToolResult{ToolCallID: "c1", Content: "boom", IsError: true})
	require.True(t, expanded(t, item), "the user's expansion is kept")

	item.SetResult(&message.ToolResult{ToolCallID: "c1", Content: "ok"})
	require.True(t, expanded(t, item), "a success does not collapse a user-opened card")
}

// An auto-expanded failure has to stay inside the width it was given, however
// narrow the pane gets.
func TestAutoExpandedErrorFitsNarrowWidths(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	longErr := strings.Repeat("open /a/very/long/path/to/a/project/file.go: no such file or directory\n", 6)

	for _, width := range []int{20, 24, 30, 40, 60, 80} {
		item := errorItem(t, &sty, &message.ToolResult{
			ToolCallID: "c1", Content: longErr, IsError: true,
		})
		require.True(t, expanded(t, item))

		out := item.Render(width)
		lines := strings.Split(out, "\n")
		require.Greater(t, len(lines), 1)
		for i, line := range lines {
			require.LessOrEqual(t, lipgloss.Width(line), width,
				"line %d overruns the pane at width %d: %q", i, width, ansi.Strip(line))
		}
	}
}

// A failed read stays collapsed and its compact summary also fits a narrow
// pane.
func TestCollapsedReadErrorFitsNarrowWidths(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	longErr := strings.Repeat("no matching files for that pattern in this workspace\n", 4)

	for _, width := range []int{20, 24, 40, 80} {
		item := NewToolMessageItem(&sty, "m1",
			message.ToolCall{ID: "c1", Name: tools.GrepToolName, Input: `{"pattern":"Widget"}`, Finished: true},
			&message.ToolResult{ToolCallID: "c1", Content: longErr, IsError: true},
			false, "/tmp",
		)
		require.False(t, expanded(t, item))

		for i, line := range strings.Split(item.Render(width), "\n") {
			require.LessOrEqual(t, lipgloss.Width(line), width,
				"line %d overruns the pane at width %d: %q", i, width, ansi.Strip(line))
		}
	}
}
