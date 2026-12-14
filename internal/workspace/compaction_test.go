package workspace

import (
	"encoding/json"
	"testing"

	tea "charm.land/bubbletea/v2"
	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"
)

func newCompactionWorkspace() *ACPWorkspace {
	return &ACPWorkspace{
		compactions: map[string][]Compaction{},
		events:      make(chan tea.Msg, 64),
	}
}

func textSummary(parts ...string) acpsdk.Patch[[]acpsdk.ContentBlock] {
	blocks := make([]acpsdk.ContentBlock, 0, len(parts))
	for _, part := range parts {
		blocks = append(blocks, acpsdk.TextBlock(part))
	}
	return acpsdk.PatchSet(blocks)
}

func drainCompactionUpdate(t *testing.T, w *ACPWorkspace) CompactionUpdate {
	t.Helper()
	for {
		select {
		case msg := <-w.events:
			if update, ok := msg.(CompactionUpdate); ok {
				return update
			}
		default:
			t.Fatal("no compaction update was emitted")
		}
	}
}

func compactionUpdate(id string, status acpsdk.CompactionStatus) *acpsdk.SessionCompactionUpdate {
	return &acpsdk.SessionCompactionUpdate{
		CompactionId: acpsdk.CompactionId(id),
		Status:       status,
	}
}

// TestClientCapabilitiesAdvertisesCompaction proves initialize tells the
// agent this client can consume ID-addressed compaction updates. An omitted
// capability means a compliant agent sends none at all.
func TestClientCapabilitiesAdvertisesCompaction(t *testing.T) {
	t.Parallel()

	caps := clientCapabilities()
	require.NotNil(t, caps.Session, "initialize must carry session capabilities")
	require.NotNil(t, caps.Session.Compaction, "initialize must advertise compaction support")

	payload, err := json.Marshal(caps)
	require.NoError(t, err)
	require.Contains(t, string(payload), `"compaction":{}`,
		"the initialize payload must carry the complete compaction contract")
}

// TestACPWorkspaceCompactionChunksAndReplacement pins the aggregation rules:
// chunks append in order, a complete summary replaces what chunks built, and
// later chunks append to the replacement.
func TestACPWorkspaceCompactionChunksAndReplacement(t *testing.T) {
	t.Parallel()

	w := newCompactionWorkspace()
	host, ok := any(w).(CompactionHost)
	require.True(t, ok, "ACPWorkspace must advertise the compaction host capability")
	require.Empty(t, host.Compactions("s1"))

	chunk := func(id, text string) acpsdk.SessionUpdate {
		return acpsdk.SessionUpdate{
			CompactionSummaryChunk: &acpsdk.SessionUpdateCompactionSummaryChunk{
				CompactionId: acpsdk.CompactionId(id),
				Content:      acpsdk.TextBlock(text),
			},
		}
	}

	w.applyUpdate("s1", chunk("cmp-1", "first"), true)
	require.Equal(t, "s1", drainCompactionUpdate(t, w).SessionID)
	entries := host.Compactions("s1")
	require.Len(t, entries, 1)
	require.Equal(t, "cmp-1", entries[0].ID)
	require.Equal(t, CompactionInProgress, entries[0].Status,
		"a first-seen summary chunk creates an in-progress compaction")
	require.Equal(t, []CompactionSummaryBlock{{Text: "first"}}, entries[0].Summary)

	w.applyUpdate("s1", chunk("cmp-1", " second"), false)
	require.Equal(t, []CompactionSummaryBlock{{Text: "first"}, {Text: " second"}},
		host.Compactions("s1")[0].Summary, "chunks append in receive order")

	// A complete summary replaces the accumulated chunks.
	complete := compactionUpdate("cmp-1", acpsdk.CompactionStatusCompleted)
	complete.Summary = textSummary("replacement")
	w.applyUpdate("s1", acpsdk.SessionUpdate{CompactionUpdate: complete}, true)
	drainCompactionUpdate(t, w)
	entries = host.Compactions("s1")
	require.Equal(t, CompactionCompleted, entries[0].Status)
	require.Equal(t, []CompactionSummaryBlock{{Text: "replacement"}}, entries[0].Summary)

	// Chunks after the replacement append to it rather than resurrecting
	// the replaced text.
	w.applyUpdate("s1", chunk("cmp-1", " tail"), false)
	require.Equal(t, []CompactionSummaryBlock{{Text: "replacement"}, {Text: " tail"}},
		host.Compactions("s1")[0].Summary)
}

// TestACPWorkspaceCompactionStatuses covers the terminal states, the error
// patch, and clearing patches.
func TestACPWorkspaceCompactionStatuses(t *testing.T) {
	t.Parallel()

	w := newCompactionWorkspace()
	host := any(w).(CompactionHost)
	sessionID := "s1"

	w.applyUpdate(sessionID, acpsdk.SessionUpdate{
		CompactionUpdate: compactionUpdate("cmp-1", acpsdk.CompactionStatusInProgress),
	}, false)
	require.Equal(t, CompactionInProgress, host.Compactions(sessionID)[0].Status)

	failed := compactionUpdate("cmp-1", acpsdk.CompactionStatusFailed)
	failed.Error = acpsdk.PatchSet("summarizer timed out")
	w.applyUpdate(sessionID, acpsdk.SessionUpdate{CompactionUpdate: failed}, true)
	require.Equal(t, sessionID, drainCompactionUpdate(t, w).SessionID)
	entry := host.Compactions(sessionID)[0]
	require.Equal(t, CompactionFailed, entry.Status)
	require.Equal(t, "summarizer timed out", entry.Error)

	cancelled := compactionUpdate("cmp-1", acpsdk.CompactionStatusCancelled)
	cancelled.Error = acpsdk.PatchNull[string]()
	w.applyUpdate(sessionID, acpsdk.SessionUpdate{CompactionUpdate: cancelled}, false)
	entry = host.Compactions(sessionID)[0]
	require.Equal(t, CompactionCancelled, entry.Status)
	require.Empty(t, entry.Error, "a null error clears the stored details")

	// A later status-only update leaves the summary and details alone, and
	// an empty summary patch clears the blocks.
	withSummary := compactionUpdate("cmp-2", acpsdk.CompactionStatusCompleted)
	withSummary.Summary = textSummary("kept summary")
	w.applyUpdate(sessionID, acpsdk.SessionUpdate{CompactionUpdate: withSummary}, false)
	withSummary.Summary = textSummary()
	w.applyUpdate(sessionID, acpsdk.SessionUpdate{CompactionUpdate: withSummary}, false)
	entries := host.Compactions(sessionID)
	require.Len(t, entries, 2, "each compaction ID keeps its own state")
	require.Empty(t, entries[1].Summary)
}

// TestACPWorkspaceCompactionReplayRetainsState proves a silently replayed
// update (the session/load path) fills the same host state without emitting
// events, and that a later live update patches it rather than resetting it.
func TestACPWorkspaceCompactionReplayRetainsState(t *testing.T) {
	t.Parallel()

	w := newCompactionWorkspace()
	host := any(w).(CompactionHost)

	replayed := compactionUpdate("cmp-1", acpsdk.CompactionStatusInProgress)
	replayed.Summary = textSummary("replayed summary")
	w.applyUpdate("s1", acpsdk.SessionUpdate{CompactionUpdate: replayed}, false)
	require.Empty(t, host.Compactions("s2"), "state stays per session")
	entries := host.Compactions("s1")
	require.Len(t, entries, 1)
	require.Equal(t, "replayed summary", entries[0].Summary[0].Text)

	select {
	case msg := <-w.events:
		t.Fatalf("a replayed update must not emit an event, got %T", msg)
	default:
	}

	live := compactionUpdate("cmp-1", acpsdk.CompactionStatusCompleted)
	w.applyUpdate("s1", acpsdk.SessionUpdate{CompactionUpdate: live}, true)
	drainCompactionUpdate(t, w)
	entries = host.Compactions("s1")
	require.Equal(t, CompactionCompleted, entries[0].Status)
	require.Equal(t, "replayed summary", entries[0].Summary[0].Text,
		"a status-only live update keeps the replayed summary")
}
