package model

import (
	"image"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/charmbracelet/x/ansi"
)

// subagentWorkspace adds a fixed subagent list to the minimal test workspace.
type subagentWorkspace struct {
	testWorkspace
	subagents []workspace.Subagent
}

func (w *subagentWorkspace) Subagents(string) []workspace.Subagent {
	return w.subagents
}

func newSubagentUI(t *testing.T, subagents []workspace.Subagent) *UI {
	t.Helper()
	u := newTestUI()
	ws := &subagentWorkspace{testWorkspace: testWorkspace{cfg: &config.Config{}}, subagents: subagents}
	u.com.Workspace = ws
	u.session = &session.Session{ID: "s1", Title: "Demo"}
	return u
}

func TestLoadSessionSubagents(t *testing.T) {
	t.Parallel()

	entries := []workspace.Subagent{{SessionID: "c1", Title: "One", State: workspace.SubagentWorking}}
	u := newSubagentUI(t, entries)
	require.Equal(t, entries, u.loadSessionSubagents("s1"))

	// A workspace without the capability yields no section data.
	plain := newTestUI()
	plain.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	require.Nil(t, plain.loadSessionSubagents("s1"))
}

func TestSubagentsInfo(t *testing.T) {
	t.Parallel()

	u := newSubagentUI(t, nil)
	u.sessionSubagents = []workspace.Subagent{
		{SessionID: "c1", Title: "Explore parser", State: workspace.SubagentWorking},
		{SessionID: "c2", Title: "Write tests", State: workspace.SubagentIdle},
		{SessionID: "c3", Title: "Review diff", State: workspace.SubagentNeedsAction},
	}
	rendered := ansi.Strip(u.subagentsInfo(50, 6))
	require.Contains(t, rendered, "Agents")
	require.Contains(t, rendered, "Explore parser")
	require.Contains(t, rendered, "working")
	require.Contains(t, rendered, "Write tests")
	require.Contains(t, rendered, "idle")
	require.Contains(t, rendered, "Review diff")
	require.Contains(t, rendered, "needs action")
	for _, line := range strings.Split(rendered, "\n") {
		require.LessOrEqual(t, lipgloss.Width(line), 50, "row exceeds sidebar width: %q", line)
	}
}

func TestSubagentsInfoEmptyHidesSection(t *testing.T) {
	t.Parallel()

	u := newSubagentUI(t, nil)
	require.Empty(t, u.subagentsInfo(50, 6), "no subagents means no heading and no gap")

	u.sessionSubagents = []workspace.Subagent{{SessionID: "c1"}}
	rendered := ansi.Strip(u.subagentsInfo(50, 6))
	require.Contains(t, rendered, "Agents")
	require.Contains(t, rendered, "subagent ", "a child with no title falls back to its id")
}

// newSidebarTestUI lays out the sidebar with one modified file and the given
// subagent rows.
func newSidebarTestUI(t *testing.T, subs []workspace.Subagent) *UI {
	t.Helper()
	u := newTestUI()
	u.com.Workspace = &subagentWorkspace{
		testWorkspace: testWorkspace{cfg: &config.Config{}},
		subagents:     subs,
	}
	u.session = &session.Session{ID: "s1", Title: "Demo"}
	u.sessionFiles = []SessionFile{{Path: "/tmp/crush-test/a.go", Additions: 1}}
	u.sessionSubagents = subs
	u.layout.sidebar = image.Rect(0, 0, 40, 60)
	u.state = uiChat
	u.updateSidebarScrollState()
	return u
}

func TestSidebarAgentsSectionBeforeFiles(t *testing.T) {
	t.Parallel()

	subs := []workspace.Subagent{
		{SessionID: "c1", Title: "Explore parser", State: workspace.SubagentWorking},
		{SessionID: "c2", Title: "Write tests", State: workspace.SubagentIdle},
	}
	hidden := newSidebarTestUI(t, nil)
	shown := newSidebarTestUI(t, subs)

	require.NotContains(t, hidden.sidebarContent, "Agents")
	require.Contains(t, shown.sidebarContent, "Agents")
	require.Contains(t, shown.sidebarContent, "Explore parser")
	require.Contains(t, shown.sidebarContent, "Write tests")

	// The agents section sits before the files section, so every file hover
	// row still points at the file line the sidebar actually draws.
	require.Greater(t, shown.sidebarFileRows[0], hidden.sidebarFileRows[0])
	lines := strings.Split(shown.sidebarContent, "\n")
	require.Less(t, shown.sidebarFileRows[0], len(lines))
	require.Contains(t, lines[shown.sidebarFileRows[0]], "a.go",
		"the first file row must land on the first rendered file line")

	// Hiding the section keeps the file-row math identical to a session that
	// never had one.
	require.Equal(t, hidden.sidebarFileRows[0], fileLineIndex(hidden.sidebarContent, "a.go"))
}

func fileLineIndex(content, needle string) int {
	for i, line := range strings.Split(content, "\n") {
		if strings.Contains(line, needle) {
			return i
		}
	}
	return -1
}
