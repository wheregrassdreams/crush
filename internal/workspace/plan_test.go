package workspace

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
)

func newPlanWorkspace() *ACPWorkspace {
	return &ACPWorkspace{
		sessions: map[string]session.Session{"sess": {ID: "sess"}},
		events:   make(chan tea.Msg, 16),
	}
}

func TestACPWorkspacePlanFold(t *testing.T) {
	t.Parallel()

	w := newPlanWorkspace()
	w.applyUpdate("sess", acpsdk.SessionUpdate{
		Plan: &acpsdk.SessionUpdatePlan{Entries: []acpsdk.PlanEntry{
			{Content: "map the parser", Status: acpsdk.PlanEntryStatusCompleted, Priority: acpsdk.PlanEntryPriorityHigh},
			{Content: "write the tests", Status: acpsdk.PlanEntryStatusInProgress, Priority: acpsdk.PlanEntryPriorityMedium},
			{Content: "run the suite", Status: acpsdk.PlanEntryStatusPending, Priority: acpsdk.PlanEntryPriorityLow},
		}},
	}, true)

	w.mu.Lock()
	todos := w.sessions["sess"].Todos
	w.mu.Unlock()
	require.Equal(t, []session.Todo{
		{Content: "map the parser", Status: session.TodoStatusCompleted, Priority: "high"},
		{Content: "write the tests", Status: session.TodoStatusInProgress, Priority: "medium"},
		{Content: "run the suite", Status: session.TodoStatusPending, Priority: "low"},
	}, todos)
	require.True(t, session.HasIncompleteTodos(todos))

	// The UI is told to re-read the session so the pills redraw.
	var updated pubsub.Event[session.Session]
	found := false
	for !found {
		select {
		case msg := <-w.events:
			updated, found = msg.(pubsub.Event[session.Session])
		default:
			t.Fatal("no session update was emitted for the plan")
		}
	}
	require.Equal(t, "sess", updated.Payload.ID)
	require.Len(t, updated.Payload.Todos, 3)

	// A plan update is the complete resulting plan: it replaces rather than
	// merges.
	w.applyUpdate("sess", acpsdk.SessionUpdate{
		Plan: &acpsdk.SessionUpdatePlan{Entries: []acpsdk.PlanEntry{
			{Content: "run the suite", Status: acpsdk.PlanEntryStatusCompleted},
		}},
	}, true)
	w.mu.Lock()
	todos = w.sessions["sess"].Todos
	w.mu.Unlock()
	require.Equal(t, []session.Todo{
		{Content: "run the suite", Status: session.TodoStatusCompleted},
	}, todos)
	require.False(t, session.HasIncompleteTodos(todos))

	// An empty plan clears the list.
	w.applyUpdate("sess", acpsdk.SessionUpdate{
		Plan: &acpsdk.SessionUpdatePlan{},
	}, true)
	w.mu.Lock()
	todos = w.sessions["sess"].Todos
	w.mu.Unlock()
	require.Empty(t, todos)
}

func TestACPWorkspacePlanReplayDoesNotEmit(t *testing.T) {
	t.Parallel()

	w := newPlanWorkspace()
	w.applyUpdate("sess", acpsdk.SessionUpdate{
		Plan: &acpsdk.SessionUpdatePlan{Entries: []acpsdk.PlanEntry{
			{Content: "replayed", Status: acpsdk.PlanEntryStatusPending},
		}},
	}, false)

	w.mu.Lock()
	todos := w.sessions["sess"].Todos
	w.mu.Unlock()
	require.Equal(t, []session.Todo{
		{Content: "replayed", Status: session.TodoStatusPending},
	}, todos)
	require.Empty(t, w.events, "a replayed plan must not re-announce the session")
}

func TestACPWorkspacePlanUnknownSession(t *testing.T) {
	t.Parallel()

	w := newPlanWorkspace()
	w.applyUpdate("missing", acpsdk.SessionUpdate{
		Plan: &acpsdk.SessionUpdatePlan{Entries: []acpsdk.PlanEntry{{Content: "x"}}},
	}, true)
	require.Empty(t, w.events, "an unknown session is ignored")
}
