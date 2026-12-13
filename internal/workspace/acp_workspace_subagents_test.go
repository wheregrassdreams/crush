package workspace

import (
	"context"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"
)

func newSubagentWorkspace() *ACPWorkspace {
	return &ACPWorkspace{
		subagents: map[string]map[string]Subagent{},
		events:    make(chan tea.Msg, 32),
	}
}

func runningState() acpsdk.Patch[acpsdk.StateUpdate] {
	return acpsdk.PatchSet(acpsdk.StateUpdate{Running: &acpsdk.StateUpdateRunning{State: "running"}})
}

func idleState() acpsdk.Patch[acpsdk.StateUpdate] {
	return acpsdk.PatchSet(acpsdk.StateUpdate{Idle: &acpsdk.StateUpdateIdle{
		EndTurn: &acpsdk.StateUpdateIdleEndTurn{},
	}})
}

func requiresActionState() acpsdk.Patch[acpsdk.StateUpdate] {
	return acpsdk.PatchSet(acpsdk.StateUpdate{
		RequiresAction: &acpsdk.StateUpdateRequiresAction{State: "requires_action"},
	})
}

func drainSubagentsUpdate(t *testing.T, w *ACPWorkspace) SubagentsUpdate {
	t.Helper()
	for {
		select {
		case msg := <-w.events:
			if update, ok := msg.(SubagentsUpdate); ok {
				return update
			}
		default:
			t.Fatal("no subagents update was emitted")
		}
	}
}

func TestACPWorkspaceSubagentFirstSight(t *testing.T) {
	t.Parallel()

	w := newSubagentWorkspace()
	host, ok := any(w).(SubagentHost)
	require.True(t, ok, "ACPWorkspace must advertise the subagent host capability")
	require.Empty(t, host.Subagents("parent"))
	require.Empty(t, host.Subagents(""))

	w.applySubagentUpdate("parent", &acpsdk.SessionSubagentUpdate{
		SessionId:   "child-1",
		Title:       acpsdk.PatchSet("Explore parser"),
		Description: acpsdk.PatchSet("map parser entry points"),
		Cwd:         acpsdk.PatchSet("/tmp/project"),
		Capabilities: acpsdk.PatchSet(acpsdk.SubagentSessionCapabilities{
			Cancel: &acpsdk.SessionCancelCapabilities{},
		}),
		State: runningState(),
	}, true)

	require.Equal(t, "parent", drainSubagentsUpdate(t, w).SessionID)
	entries := host.Subagents("parent")
	require.Len(t, entries, 1)
	entry := entries[0]
	require.Equal(t, "child-1", entry.SessionID)
	require.Equal(t, "Explore parser", entry.Title)
	require.Equal(t, "map parser entry points", entry.Description)
	require.Equal(t, "/tmp/project", entry.Cwd)
	require.Equal(t, SubagentWorking, entry.State)
	require.True(t, entry.CanCancel)
	require.Equal(t, uint64(1), entry.Seq)
	require.False(t, entry.StateSince.IsZero())
	require.False(t, entry.UpdatedAt.IsZero())
}

func TestACPWorkspaceSubagentPatchMerge(t *testing.T) {
	t.Parallel()

	w := newSubagentWorkspace()
	w.applySubagentUpdate("parent", &acpsdk.SessionSubagentUpdate{
		SessionId:   "child-1",
		Title:       acpsdk.PatchSet("Explore parser"),
		Description: acpsdk.PatchSet("map parser entry points"),
		Cwd:         acpsdk.PatchSet("/tmp/project"),
		Capabilities: acpsdk.PatchSet(acpsdk.SubagentSessionCapabilities{
			Cancel: &acpsdk.SessionCancelCapabilities{},
		}),
		State: runningState(),
	}, false)
	before := w.Subagents("parent")[0]

	// A state-only patch keeps every other field.
	time.Sleep(2 * time.Millisecond)
	w.applySubagentUpdate("parent", &acpsdk.SessionSubagentUpdate{
		SessionId: "child-1",
		State:     requiresActionState(),
	}, false)
	after := w.Subagents("parent")[0]
	require.Equal(t, before.Title, after.Title)
	require.Equal(t, before.Description, after.Description)
	require.Equal(t, before.Cwd, after.Cwd)
	require.True(t, after.CanCancel)
	require.Equal(t, before.Seq, after.Seq)
	require.Equal(t, SubagentNeedsAction, after.State)
	require.True(t, after.StateSince.After(before.StateSince))
	require.True(t, after.UpdatedAt.After(before.UpdatedAt))

	// Null clears a field; an unset patch leaves it.
	w.applySubagentUpdate("parent", &acpsdk.SessionSubagentUpdate{
		SessionId: "child-1",
		Title:     acpsdk.PatchNull[string](),
	}, false)
	after = w.Subagents("parent")[0]
	require.Empty(t, after.Title)
	require.Equal(t, "map parser entry points", after.Description)

	w.applySubagentUpdate("parent", &acpsdk.SessionSubagentUpdate{
		SessionId: "child-1",
		State:     acpsdk.PatchNull[acpsdk.StateUpdate](),
	}, false)
	after = w.Subagents("parent")[0]
	require.Equal(t, SubagentUnknown, after.State, "null clears activity instead of asserting idle")

	w.applySubagentUpdate("parent", &acpsdk.SessionSubagentUpdate{
		SessionId:    "child-1",
		Capabilities: acpsdk.PatchNull[acpsdk.SubagentSessionCapabilities](),
	}, false)
	after = w.Subagents("parent")[0]
	require.False(t, after.CanCancel)
}

func TestACPWorkspaceSubagentOrderAndNoOps(t *testing.T) {
	t.Parallel()

	w := newSubagentWorkspace()
	w.applySubagentUpdate("parent", &acpsdk.SessionSubagentUpdate{
		SessionId: "second", Title: acpsdk.PatchSet("Two"), State: idleState(),
	}, false)
	w.applySubagentUpdate("parent", &acpsdk.SessionSubagentUpdate{
		SessionId: "first", Title: acpsdk.PatchSet("One"), State: idleState(),
	}, false)
	entries := w.Subagents("parent")
	require.Len(t, entries, 2)
	require.Equal(t, "second", entries[0].SessionID, "rows keep first-seen order")
	require.Equal(t, "first", entries[1].SessionID)

	// An empty child id is not a session and changes nothing.
	w.applySubagentUpdate("parent", &acpsdk.SessionSubagentUpdate{Title: acpsdk.PatchSet("ignored")}, false)
	require.Len(t, w.Subagents("parent"), 2)

	// An empty parent id is ignored too.
	w.applySubagentUpdate("", &acpsdk.SessionSubagentUpdate{SessionId: "child"}, false)
	require.Empty(t, w.Subagents(""))
}

// TestACPWorkspaceSubagentsFromAgent proves the mock's two announcements and
// its state-only patch reach the capability through the real socket.
func TestACPWorkspaceSubagentsFromAgent(t *testing.T) {
	t.Setenv("ACP_MOCK_SUBAGENTS", "1")
	w := newConfigTestWorkspace(t)
	ctx := context.Background()

	host, ok := any(w).(SubagentHost)
	require.True(t, ok)
	sess, err := w.CreateSession(ctx, "subagent test")
	require.NoError(t, err)

	deadline := time.After(10 * time.Second)
	for len(host.Subagents(sess.ID)) < 2 {
		select {
		case <-deadline:
			t.Fatalf("the agent's subagent announcements never arrived (%d seen)", len(host.Subagents(sess.ID)))
		case <-time.After(10 * time.Millisecond):
		}
	}

	entries := host.Subagents(sess.ID)
	require.Equal(t, "mock-child-1", entries[0].SessionID)
	require.Equal(t, "Explore parser", entries[0].Title)
	require.Equal(t, "map parser entry points", entries[0].Description)
	require.Equal(t, "mock-child-2", entries[1].SessionID)
	require.Equal(t, "Write tests", entries[1].Title)
	require.True(t, entries[0].CanCancel)
	require.Contains(t, []SubagentState{SubagentWorking, SubagentNeedsAction}, entries[0].State)
	require.Equal(t, SubagentIdle, entries[1].State)

	// The delayed patch changes only the first child's state; its title must
	// survive.
	deadline = time.After(10 * time.Second)
	for {
		entries = host.Subagents(sess.ID)
		if entries[0].State == SubagentNeedsAction {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("the state-only patch never arrived (state %q)", entries[0].State)
		case <-time.After(10 * time.Millisecond):
		}
	}
	require.Equal(t, "Explore parser", entries[0].Title)
	require.Equal(t, "map parser entry points", entries[0].Description)
	require.Equal(t, "/tmp/project", entries[0].Cwd)
	require.True(t, entries[0].CanCancel)
	require.Equal(t, "Write tests", entries[1].Title)
}

// TestClientCapabilitiesAdvertisesSubagents proves initialize tells the agent
// this client can render child sessions; an omitted capability means a
// compliant agent never sends subagent_update.
func TestClientCapabilitiesAdvertisesSubagents(t *testing.T) {
	t.Parallel()

	caps := clientCapabilities()
	require.NotNil(t, caps.Subagents, "initialize must advertise subagent support")
	require.NotNil(t, caps.Session)
}
