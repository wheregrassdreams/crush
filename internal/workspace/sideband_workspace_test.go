package workspace

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/capability"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
)

// newSidebandStreamWorkspace builds a bare workspace with the state live
// sideband folding and ACP update folding need, plus an asynchronous cancel
// and sideband shutdown cleanup.
func newSidebandStreamWorkspace(t *testing.T) *ACPWorkspace {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	w := &ACPWorkspace{
		ctx:           ctx,
		cancel:        cancel,
		events:        make(chan tea.Msg, 512),
		messages:      make(map[string][]message.Message),
		replay:        make(map[string]bool),
		activeTurns:   make(map[string][]*activeTurn),
		options:       make(map[string][]acpsdk.SessionConfigOption),
		sessions:      make(map[string]session.Session),
		loaded:        make(map[string]bool),
		files:         make(map[string]map[string]modifiedFile),
		modes:         make(map[string]string),
		sessionIO:     &fakeSessionIO{},
		titleOverride: make(map[string]string),
	}
	t.Cleanup(func() {
		cancel()
		w.shutdownSideband()
	})
	return w
}

func seedSidebandSession(w *ACPWorkspace, sessionID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	msg := message.Message{
		ID:        "assistant-" + sessionID,
		Role:      message.Assistant,
		SessionID: sessionID,
	}
	w.messages[sessionID] = []message.Message{msg}
	if w.activeTurns == nil {
		w.activeTurns = make(map[string][]*activeTurn)
	}
	w.activeTurns[sessionID] = []*activeTurn{{assistantID: msg.ID}}
}

func useWSFakeSidebandDiscovery(t *testing.T, srv *wsFakeSideband) {
	t.Helper()
	t.Setenv("DSH_SIDEBAND_DISCOVERY", srv.discoveryPath)
	t.Setenv("DSH_SIDEBAND_SOCKET", "")
	t.Setenv("DSH_SIDEBAND_TOKEN", "")
	t.Setenv("DSH_SIDEBAND_TRANSPORT", "")
	t.Setenv("DSH_SIDEBAND_TCP_PORT", "")
}

func connectWorkspaceSideband(t *testing.T, w *ACPWorkspace, srv *wsFakeSideband) *wsFakeSidebandConn {
	t.Helper()
	useWSFakeSidebandDiscovery(t, srv)
	w.startSideband()
	conn := srv.waitConn(t)
	conn.waitSubscribed(t)
	waitWorkspaceCondition(t, "sideband active", func() bool { return w.SidebandActive() })
	return conn
}

func waitWorkspaceCondition(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func latestAssistantSnapshot(w *ACPWorkspace, sessionID string) *message.Message {
	msgs := snapshotMessages(w, sessionID)
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == message.Assistant {
			return &msgs[i]
		}
	}
	return &message.Message{}
}

func waitAssistantText(t *testing.T, w *ACPWorkspace, sessionID, want string) {
	t.Helper()
	waitWorkspaceCondition(t, "assistant text "+want, func() bool {
		return latestAssistantSnapshot(w, sessionID).Content().Text == want
	})
}

func waitAssistantReasoning(t *testing.T, w *ACPWorkspace, sessionID, want string) {
	t.Helper()
	waitWorkspaceCondition(t, "assistant reasoning "+want, func() bool {
		return latestAssistantSnapshot(w, sessionID).ReasoningContent().Thinking == want
	})
}

func drainWorkspaceMessageEvents(w *ACPWorkspace) []pubsub.Event[message.Message] {
	var out []pubsub.Event[message.Message]
	for {
		select {
		case raw := <-w.events:
			if ev, ok := raw.(pubsub.Event[message.Message]); ok {
				out = append(out, ev)
			}
		default:
			return out
		}
	}
}

func TestWorkspaceSidebandStreamsBeforeACPCommitWithoutDuplication(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	seedSidebandSession(w, "sess")
	w.agentName = "dsh"
	conn := connectWorkspaceSideband(t, w, srv)

	// The capability is observed from the sideband handshake, not inferred
	// from the agent name, and carries the sideband provenance source.
	obs := w.CapabilitySet().Get(capability.LiveStreaming)
	require.Equal(t, capability.Advertised, obs.State)
	require.Equal(t, capability.SourceSideband, obs.Source)
	require.Contains(t, obs.Reason, "streaming")
	require.True(t, w.Capabilities().LiveStreaming)
	drainWorkspaceMessageEvents(w)

	require.NoError(t, conn.pushStart("sess", "sess:1", 1))
	require.NoError(t, conn.pushChunk("sess", "sess:1", 2, 0, "text-delta", "Hel"))
	waitAssistantText(t, w, "sess", "Hel")
	events := drainWorkspaceMessageEvents(w)
	require.NotEmpty(t, events)
	require.Equal(t, "Hel", events[len(events)-1].Payload.Content().Text)
	require.Equal(t, pubsub.UpdatedEvent, events[len(events)-1].Type)

	require.NoError(t, conn.pushChunk("sess", "sess:1", 3, 1, "text-delta", "lo"))
	waitAssistantText(t, w, "sess", "Hello")
	events = drainWorkspaceMessageEvents(w)
	require.NotEmpty(t, events)
	require.Equal(t, "Hello", events[len(events)-1].Payload.Content().Text)

	// The durable event is accepted and ignored (ACP is authoritative).
	require.NoError(t, conn.pushSessionEvent("sess", "assistant/message", 9))
	require.NoError(t, conn.pushEnd("sess", "sess:1", 4, 2, "committed"))

	// ACP commits the same whole message chunk: it reconciles with the live
	// draft rather than appending a duplicate.
	w.applyUpdate("sess", agentTextUpdate("Hello"), true)
	msgs := snapshotMessages(w, "sess")
	require.Len(t, msgs, 1)
	require.Equal(t, "Hello", msgs[0].Content().Text)
	require.Len(t, msgs[0].Parts, 1, "committed ACP text must not create a second text part")
}

func TestWorkspaceSidebandPartialAndAbandonedDraftsFallBackToACP(t *testing.T) {
	t.Run("partial committed draft is completed by ACP", func(t *testing.T) {
		srv := startWSFakeSideband(t)
		w := newSidebandStreamWorkspace(t)
		seedSidebandSession(w, "sess")
		conn := connectWorkspaceSideband(t, w, srv)

		require.NoError(t, conn.pushStart("sess", "a1", 1))
		require.NoError(t, conn.pushChunk("sess", "a1", 2, 0, "text-delta", "Hel"))
		waitAssistantText(t, w, "sess", "Hel")
		require.NoError(t, conn.pushEnd("sess", "a1", 3, 1, "committed"))

		w.applyUpdate("sess", agentTextUpdate("Hello world"), true)
		waitAssistantText(t, w, "sess", "Hello world")
		require.Equal(t, "Hello world", latestAssistantSnapshot(w, "sess").Content().Text)
	})

	t.Run("abandoned draft is discarded before ACP committed data", func(t *testing.T) {
		srv := startWSFakeSideband(t)
		w := newSidebandStreamWorkspace(t)
		seedSidebandSession(w, "sess")
		conn := connectWorkspaceSideband(t, w, srv)

		require.NoError(t, conn.pushStart("sess", "a1", 1))
		require.NoError(t, conn.pushChunk("sess", "a1", 2, 0, "text-delta", "partial draft"))
		waitAssistantText(t, w, "sess", "partial draft")
		require.NoError(t, conn.pushEnd("sess", "a1", 3, 1, "abandoned"))
		waitAssistantText(t, w, "sess", "")

		w.applyUpdate("sess", agentTextUpdate("Full committed answer"), true)
		waitAssistantText(t, w, "sess", "Full committed answer")
		require.Equal(t, "Full committed answer", latestAssistantSnapshot(w, "sess").Content().Text)
	})

	t.Run("sideband ended early and then disconnected falls back to ACP", func(t *testing.T) {
		srv := startWSFakeSideband(t)
		w := newSidebandStreamWorkspace(t)
		seedSidebandSession(w, "sess")
		conn := connectWorkspaceSideband(t, w, srv)

		require.NoError(t, conn.pushStart("sess", "a1", 1))
		require.NoError(t, conn.pushChunk("sess", "a1", 2, 0, "text-delta", "ear"))
		waitAssistantText(t, w, "sess", "ear")
		// Sideband drops before the end frame; cleanup discards the draft.
		conn.close()
		waitAssistantText(t, w, "sess", "")

		w.applyUpdate("sess", agentTextUpdate("early sideband answer"), true)
		waitAssistantText(t, w, "sess", "early sideband answer")
	})
}

func TestWorkspaceSidebandReasoningAndTextOrdering(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	seedSidebandSession(w, "sess")
	conn := connectWorkspaceSideband(t, w, srv)

	require.NoError(t, conn.pushStart("sess", "a1", 1))
	require.NoError(t, conn.pushChunk("sess", "a1", 2, 0, "reasoning-delta", "think "))
	waitAssistantReasoning(t, w, "sess", "think ")
	require.Zero(t, latestAssistantSnapshot(w, "sess").ReasoningContent().FinishedAt)

	require.NoError(t, conn.pushChunk("sess", "a1", 3, 1, "text-delta", "ans"))
	waitAssistantText(t, w, "sess", "ans")

	msg := latestAssistantSnapshot(w, "sess")
	require.Equal(t, "think ", msg.ReasoningContent().Thinking)
	require.NotZero(t, msg.ReasoningContent().FinishedAt, "answer text closes the thought block")
	reasoningIdx, textIdx := -1, -1
	for i, part := range msg.Parts {
		switch part.(type) {
		case message.ReasoningContent:
			reasoningIdx = i
		case message.TextContent:
			textIdx = i
		}
	}
	require.GreaterOrEqual(t, reasoningIdx, 0)
	require.Greater(t, textIdx, reasoningIdx, "reasoning must render before answer text")

	require.NoError(t, conn.pushEnd("sess", "a1", 4, 2, "committed"))

	// ACP commits whole thought and message chunks: neither duplicates.
	w.applyUpdate("sess", agentThoughtUpdate("think "), true)
	w.applyUpdate("sess", agentTextUpdate("answer"), true)
	msg = latestAssistantSnapshot(w, "sess")
	require.Equal(t, "think ", msg.ReasoningContent().Thinking)
	require.Equal(t, "answer", msg.Content().Text)
	require.Len(t, msg.Parts, 2, "one reasoning part and one text part after reconciliation")
}

func TestWorkspaceSidebandSplitsAfterToolActivityAndEmitsCreated(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	seedSidebandSession(w, "sess")
	conn := connectWorkspaceSideband(t, w, srv)

	require.NoError(t, conn.pushStart("sess", "a1", 1))
	require.NoError(t, conn.pushChunk("sess", "a1", 2, 0, "text-delta", "preamble"))
	waitAssistantText(t, w, "sess", "preamble")
	require.NoError(t, conn.pushEnd("sess", "a1", 3, 1, "committed"))
	w.applyUpdate("sess", agentTextUpdate("preamble"), true)

	// ACP reports a tool call, then the next sideband attempt streams the
	// conclusion. It must split into a new assistant message after the tool.
	w.applyUpdate("sess", toolCallStart("call-1"), true)
	drainWorkspaceMessageEvents(w)

	require.NoError(t, conn.pushStart("sess", "a2", 1))
	require.NoError(t, conn.pushChunk("sess", "a2", 2, 0, "text-delta", "conclusion"))
	waitWorkspaceCondition(t, "second assistant message", func() bool {
		return len(snapshotMessages(w, "sess")) == 2 &&
			latestAssistantSnapshot(w, "sess").Content().Text == "conclusion"
	})
	msgs := snapshotMessages(w, "sess")
	require.Len(t, msgs, 2)
	require.Equal(t, "preamble", msgs[0].Content().Text)
	require.Len(t, msgs[0].ToolCalls(), 1)
	require.Equal(t, "conclusion", msgs[1].Content().Text)
	require.Empty(t, msgs[1].ToolCalls())

	events := drainWorkspaceMessageEvents(w)
	createdForSecond := false
	for _, ev := range events {
		if ev.Type == pubsub.CreatedEvent && ev.Payload.ID == msgs[1].ID && ev.Payload.Content().Text == "conclusion" {
			createdForSecond = true
		}
	}
	require.True(t, createdForSecond, "the split assistant message must be announced with CreatedEvent")

	require.NoError(t, conn.pushEnd("sess", "a2", 3, 1, "committed"))
	w.applyUpdate("sess", agentTextUpdate("conclusion"), true)
	require.Len(t, snapshotMessages(w, "sess"), 2)
	require.Equal(t, "conclusion", latestAssistantSnapshot(w, "sess").Content().Text)
}

func TestWorkspaceSidebandMultipleSessions(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	seedSidebandSession(w, "sess-a")
	seedSidebandSession(w, "sess-b")
	conn := connectWorkspaceSideband(t, w, srv)

	require.NoError(t, conn.pushStart("sess-a", "a1", 1))
	require.NoError(t, conn.pushChunk("sess-a", "a1", 2, 0, "text-delta", "alpha"))
	require.NoError(t, conn.pushStart("sess-b", "b1", 1))
	require.NoError(t, conn.pushChunk("sess-b", "b1", 2, 0, "text-delta", "beta"))
	// A frame for a session with no active message is ignored.
	require.NoError(t, conn.pushChunk("sess-unknown", "u1", 2, 0, "text-delta", "ignored"))

	waitAssistantText(t, w, "sess-a", "alpha")
	waitAssistantText(t, w, "sess-b", "beta")
	require.Equal(t, "alpha", latestAssistantSnapshot(w, "sess-a").Content().Text)
	require.Equal(t, "beta", latestAssistantSnapshot(w, "sess-b").Content().Text)

	require.NoError(t, conn.pushEnd("sess-a", "a1", 3, 1, "committed"))
	require.NoError(t, conn.pushEnd("sess-b", "b1", 3, 1, "committed"))
	w.applyUpdate("sess-a", agentTextUpdate("alpha"), true)
	w.applyUpdate("sess-b", agentTextUpdate("beta"), true)
	require.Equal(t, "alpha", latestAssistantSnapshot(w, "sess-a").Content().Text)
	require.Equal(t, "beta", latestAssistantSnapshot(w, "sess-b").Content().Text)
}

func TestWorkspaceSidebandRevisionsRetriesAndGaps(t *testing.T) {
	t.Run("new attempt without end discards retried draft", func(t *testing.T) {
		srv := startWSFakeSideband(t)
		w := newSidebandStreamWorkspace(t)
		seedSidebandSession(w, "sess")
		conn := connectWorkspaceSideband(t, w, srv)

		require.NoError(t, conn.pushStart("sess", "a1", 1))
		require.NoError(t, conn.pushChunk("sess", "a1", 2, 0, "text-delta", "bad"))
		waitAssistantText(t, w, "sess", "bad")
		require.NoError(t, conn.pushStart("sess", "a2", 1))
		waitAssistantText(t, w, "sess", "")
		require.NoError(t, conn.pushChunk("sess", "a2", 2, 0, "text-delta", "good"))
		waitAssistantText(t, w, "sess", "good")
	})

	t.Run("stale revision ignored and index gap drops draft", func(t *testing.T) {
		srv := startWSFakeSideband(t)
		w := newSidebandStreamWorkspace(t)
		seedSidebandSession(w, "sess")
		conn := connectWorkspaceSideband(t, w, srv)

		require.NoError(t, conn.pushStart("sess", "a1", 1))
		require.NoError(t, conn.pushChunk("sess", "a1", 2, 0, "text-delta", "ok"))
		waitAssistantText(t, w, "sess", "ok")
		// Stale revision frame is ignored.
		require.NoError(t, conn.pushChunk("sess", "a1", 1, 1, "text-delta", "stale"))
		// A wrong dense index marks the attempt desynced and drops its draft.
		require.NoError(t, conn.pushChunk("sess", "a1", 3, 5, "text-delta", "gap"))
		waitAssistantText(t, w, "sess", "")
		require.NoError(t, conn.pushChunk("sess", "a1", 4, 6, "text-delta", "ignored"))
		require.Equal(t, "", latestAssistantSnapshot(w, "sess").Content().Text)

		// ACP committed data still yields the full message.
		require.NoError(t, conn.pushEnd("sess", "a1", 5, 7, "abandoned"))
		w.applyUpdate("sess", agentTextUpdate("recovered"), true)
		waitAssistantText(t, w, "sess", "recovered")
	})
}

func TestWorkspaceSidebandDisconnectReconnectAndSessionCleanup(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	seedSidebandSession(w, "sess")
	conn1 := connectWorkspaceSideband(t, w, srv)

	require.NoError(t, conn1.pushStart("sess", "a1", 1))
	require.NoError(t, conn1.pushChunk("sess", "a1", 2, 0, "text-delta", "partial"))
	waitAssistantText(t, w, "sess", "partial")

	// Dropping the connection discards live drafts and lets ACP fill the
	// authoritative message while the client reconnects in the background.
	conn1.close()
	waitAssistantText(t, w, "sess", "")
	w.applyUpdate("sess", agentTextUpdate("full after disconnect"), true)
	waitAssistantText(t, w, "sess", "full after disconnect")

	conn2 := srv.waitConn(t)
	conn2.waitSubscribed(t)
	waitWorkspaceCondition(t, "sideband reconnected", func() bool { return w.SidebandActive() })
	obs := w.CapabilitySet().Get(capability.LiveStreaming)
	require.Equal(t, capability.Advertised, obs.State)
	require.Equal(t, capability.SourceSideband, obs.Source)

	seedSidebandSession(w, "sess-2")
	require.NoError(t, conn2.pushStart("sess-2", "b1", 1))
	require.NoError(t, conn2.pushChunk("sess-2", "b1", 2, 0, "text-delta", "fresh"))
	waitAssistantText(t, w, "sess-2", "fresh")
	require.Equal(t, "full after disconnect", latestAssistantSnapshot(w, "sess").Content().Text)

	// Deleting a session clears its sideband attempt state.
	require.NoError(t, w.DeleteSession(context.Background(), "sess-2"))
	w.mu.Lock()
	_, stillThere := w.sidebandSessions["sess-2"]
	w.mu.Unlock()
	require.False(t, stillThere, "session close/delete must clean up sideband state")

	// Shutdown closes the live sideband connection.
	w.cancel()
	w.shutdownSideband()
	select {
	case <-conn2.closedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("sideband connection was not closed on workspace shutdown")
	}
	require.False(t, w.SidebandActive())
}

func TestWorkspaceSidebandNoConfigKeepsACPFallback(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("DSH_SIDEBAND_DISCOVERY", "")
	t.Setenv("DSH_SIDEBAND_SOCKET", "")
	t.Setenv("DSH_SIDEBAND_TOKEN", "")
	t.Setenv("DSH_SIDEBAND_TRANSPORT", "")
	t.Setenv("DSH_SIDEBAND_TCP_PORT", "")

	srv := startWSFakeSideband(t)
	_ = srv // a valid discovery file exists only inside this server's temp dir
	w := newSidebandStreamWorkspace(t)
	seedSidebandSession(w, "sess")
	w.agentName = "dsh"
	w.agentInfo.Name = "dsh"
	// Agent identity alone must not advertise live streaming.
	w.capSet = capabilitySetFromInitialize(AgentInfo{Name: "dsh", Version: "0.2.2-rc.5"}, acpsdk.AgentCapabilities{}, nil)
	w.caps = capabilitiesFromSet(w.capSet)
	require.False(t, w.CapabilitySet().Has(capability.LiveStreaming),
		"initialize must not infer sideband streaming from the agent name")

	w.startSideband()
	time.Sleep(150 * time.Millisecond)
	require.False(t, w.SidebandActive())
	require.False(t, w.Capabilities().LiveStreaming)

	// ACP committed chunks behave exactly as before: streamed thought then
	// whole message, with no warnings or errors from the absent sideband.
	w.applyUpdate("sess", agentThoughtUpdate("think"), true)
	w.applyUpdate("sess", agentTextUpdate("answer"), true)
	msg := latestAssistantSnapshot(w, "sess")
	require.Equal(t, "think", msg.ReasoningContent().Thinking)
	require.Equal(t, "answer", msg.Content().Text)
	require.NotEmpty(t, strings.TrimSpace(msg.Content().Text))

	for {
		select {
		case raw := <-w.events:
			_, isWarning := raw.(SessionWarning)
			require.False(t, isWarning, "absent sideband must not emit warnings")
		default:
			return
		}
	}
}
