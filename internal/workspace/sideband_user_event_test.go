package workspace

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/sideband"
	"github.com/stretchr/testify/require"
)

func liveUserMessageEvent(id, text string, seq int64) map[string]any {
	return map[string]any{
		"type": "user/message",
		"seq":  seq,
		"time": time.Now().UnixMilli(),
		"data": map[string]any{
			"id":     id,
			"role":   "user",
			"source": map[string]any{"kind": "user"},
			"content": []map[string]any{
				{"type": "text", "text": text},
			},
		},
	}
}

func TestWorkspaceSidebandLiveUserMessageBecomesCreatedEvent(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	seedSidebandSession(w, "sess")
	conn := connectWorkspaceSideband(t, w, srv)
	drainWorkspaceMessageEvents(w)

	require.NoError(t, conn.notify("session/event", map[string]any{
		"sessionId": "sess",
		"event":     liveUserMessageEvent("msg-live", "queued followup", 7),
	}))
	ev := waitWorkspaceEvent[pubsub.Event[message.Message]](t, w)
	require.Equal(t, pubsub.CreatedEvent, ev.Type)
	require.Equal(t, "msg-live", ev.Payload.ID)
	require.Equal(t, "sess", ev.Payload.SessionID)
	require.Equal(t, message.User, ev.Payload.Role)
	require.Equal(t, "queued followup", ev.Payload.Content().Text)
	require.NotZero(t, ev.Payload.CreatedAt)

	msgs := snapshotMessages(w, "sess")
	var found int
	for _, msg := range msgs {
		if msg.ID == "msg-live" {
			found++
			require.Equal(t, "queued followup", msg.Content().Text)
		}
	}
	require.Equal(t, 1, found, "the live user message is stored once")

	// Replaying the same durable event by ID does not emit another message.
	w.handleSidebandSessionEvent(sideband.SessionEventNotification{
		SessionID: "sess",
		Event: sideband.SessionEvent{
			Type: "user/message",
			Seq:  8,
			Data: json.RawMessage(`{"id":"msg-live","role":"user","source":{"kind":"user"},"content":[{"type":"text","text":"queued followup"}]}`),
		},
	})
	select {
	case raw := <-w.events:
		_, isMessage := raw.(pubsub.Event[message.Message])
		require.False(t, isMessage, "duplicate event must not emit a message: %#v", raw)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestWorkspaceSidebandLiveUserMessageIgnoresNonUserUnknownAndMalformed(t *testing.T) {
	w := newSidebandStreamWorkspace(t)
	w.messages["sess"] = nil
	drainWorkspaceMessageEvents(w)

	events := []sideband.SessionEventNotification{
		{SessionID: "", Event: sideband.SessionEvent{Type: "user/message", Data: json.RawMessage(`{"id":"m1","role":"user","source":{"kind":"user"},"content":[{"type":"text","text":"missing session"}]}`)}},
		{SessionID: "sess", Event: sideband.SessionEvent{Type: "assistant/message", Data: json.RawMessage(`{"id":"a1","role":"assistant","content":[{"type":"text","text":"nope"}]}`)}},
		{SessionID: "sess", Event: sideband.SessionEvent{Type: "turn/start", Data: json.RawMessage(`{"seq":1}`)}},
		{SessionID: "sess", Event: sideband.SessionEvent{Type: "network/unknown", Data: json.RawMessage(`{"id":"u1"}`)}},
		{SessionID: "sess", Event: sideband.SessionEvent{Type: "user/message", Data: json.RawMessage(`not-json`)}},
		{SessionID: "sess", Event: sideband.SessionEvent{Type: "user/message", Data: json.RawMessage(`{"id":"m2","role":"assistant","content":[{"type":"text","text":"wrong role"}]}`)}},
		{SessionID: "sess", Event: sideband.SessionEvent{Type: "user/message", Data: json.RawMessage(`{"id":"m3","role":"user","source":{"kind":"user"},"content":[{"type":"text","text":"   "}]}`)}},
		{SessionID: "sess", Event: sideband.SessionEvent{Type: "user/message", Data: json.RawMessage(`{"id":"","role":"user","source":{"kind":"user"},"content":[{"type":"text","text":"missing id"}]}`)}},
	}
	for _, event := range events {
		w.handleSidebandSessionEvent(event)
	}
	select {
	case raw := <-w.events:
		_, isMessage := raw.(pubsub.Event[message.Message])
		require.False(t, isMessage, "unexpected message event: %#v", raw)
	case <-time.After(50 * time.Millisecond):
	}
	require.Empty(t, snapshotMessages(w, "sess"))
}

func TestWorkspaceSidebandLiveUserMessageDedupesLocalAndReplay(t *testing.T) {
	t.Run("local prompt echo dedupes once", func(t *testing.T) {
		w := newSidebandStreamWorkspace(t)
		w.messages["sess"] = nil
		drainWorkspaceMessageEvents(w)
		w.mu.Lock()
		w.messages["sess"] = append(w.messages["sess"], message.Message{
			ID:        "local-1",
			Role:      message.User,
			SessionID: "sess",
			Parts:     []message.ContentPart{message.TextContent{Text: "own prompt"}},
		})
		w.recordPendingLocalUserPromptLocked("sess", "own prompt", "local-1")
		w.mu.Unlock()

		w.handleSidebandSessionEvent(sideband.SessionEventNotification{
			SessionID: "sess",
			Event: sideband.SessionEvent{
				Type: "user/message",
				Seq:  1,
				Data: json.RawMessage(`{"id":"dsh-own","role":"user","source":{"kind":"user"},"content":[{"type":"text","text":"own prompt"}]}`),
			},
		})
		select {
		case raw := <-w.events:
			_, isMessage := raw.(pubsub.Event[message.Message])
			require.False(t, isMessage, "locally echoed prompt must not duplicate: %#v", raw)
		case <-time.After(50 * time.Millisecond):
		}

		// A later distinct prompt with the same text is not swallowed.
		w.handleSidebandSessionEvent(sideband.SessionEventNotification{
			SessionID: "sess",
			Event: sideband.SessionEvent{
				Type: "user/message",
				Seq:  2,
				Data: json.RawMessage(`{"id":"dsh-queued","role":"user","source":{"kind":"user"},"content":[{"type":"text","text":"own prompt"}]}`),
			},
		})
		ev := waitWorkspaceEvent[pubsub.Event[message.Message]](t, w)
		require.Equal(t, "dsh-queued", ev.Payload.ID)
	})

	t.Run("replayed transcript cursor suppresses old seq", func(t *testing.T) {
		w := newSidebandStreamWorkspace(t)
		w.messages["sess"] = nil
		drainWorkspaceMessageEvents(w)
		w.setSidebandTranscriptState("sess", false, 10, 3)

		w.handleSidebandSessionEvent(sideband.SessionEventNotification{
			SessionID: "sess",
			Event: sideband.SessionEvent{
				Type: "user/message",
				Seq:  4,
				Data: json.RawMessage(`{"id":"old","role":"user","source":{"kind":"user"},"content":[{"type":"text","text":"already replayed"}]}`),
			},
		})
		select {
		case raw := <-w.events:
			_, isMessage := raw.(pubsub.Event[message.Message])
			require.False(t, isMessage, "replayed event must not re-emit: %#v", raw)
		case <-time.After(50 * time.Millisecond):
		}
		require.Empty(t, snapshotMessages(w, "sess"))

		// A newer event after the cursor still flows through.
		w.handleSidebandSessionEvent(sideband.SessionEventNotification{
			SessionID: "sess",
			Event: sideband.SessionEvent{
				Type: "user/message",
				Seq:  11,
				Data: json.RawMessage(`{"id":"new","role":"user","source":{"kind":"user"},"content":[{"type":"text","text":"fresh"}]}`),
			},
		})
		ev := waitWorkspaceEvent[pubsub.Event[message.Message]](t, w)
		require.Equal(t, "new", ev.Payload.ID)
		require.Equal(t, "fresh", ev.Payload.Content().Text)
	})

	t.Run("existing transcript id dedupes", func(t *testing.T) {
		w := newSidebandStreamWorkspace(t)
		w.messages["sess"] = []message.Message{{
			ID:        "msg-existing",
			Role:      message.User,
			SessionID: "sess",
			Parts:     []message.ContentPart{message.TextContent{Text: "already here"}},
		}}
		drainWorkspaceMessageEvents(w)
		w.handleSidebandSessionEvent(sideband.SessionEventNotification{
			SessionID: "sess",
			Event: sideband.SessionEvent{
				Type: "user/message",
				Seq:  1,
				Data: json.RawMessage(`{"id":"msg-existing","role":"user","source":{"kind":"user"},"content":[{"type":"text","text":"already here"}]}`),
			},
		})
		select {
		case raw := <-w.events:
			_, isMessage := raw.(pubsub.Event[message.Message])
			require.False(t, isMessage, "existing ID must not re-emit: %#v", raw)
		case <-time.After(50 * time.Millisecond):
		}
	})
}

func TestWorkspaceSidebandIgnoresInternalUserMessageSources(t *testing.T) {
	w := newSidebandStreamWorkspace(t)
	w.messages["sess"] = nil
	drainWorkspaceMessageEvents(w)

	internal := []sideband.SessionEventNotification{
		{SessionID: "sess", Event: sideband.SessionEvent{Type: "user/message", Seq: 9, Data: json.RawMessage(`{"id":"ctx-1","role":"user","source":{"kind":"runtime-context","form":"snapshot"},"content":[{"type":"text","text":"<system-reminder>session info</system-reminder>"}]}`)}},
		{SessionID: "sess", Event: sideband.SessionEvent{Type: "user/message", Seq: 10, Data: json.RawMessage(`{"id":"plan-1","role":"user","source":{"kind":"plan-mode","form":"notice"},"content":[{"type":"text","text":"plan notice"}]}`)}},
		{SessionID: "sess", Event: sideband.SessionEvent{Type: "user/message", Seq: 11, Data: json.RawMessage(`{"id":"unknown-1","role":"user","source":{"kind":"some-future-kind"},"content":[{"type":"text","text":"future internal"}]}`)}},
		{SessionID: "sess", Event: sideband.SessionEvent{Type: "user/message", Seq: 12, Data: json.RawMessage(`{"id":"missing-1","role":"user","content":[{"type":"text","text":"no source"}]}`)}},
	}
	for _, event := range internal {
		w.handleSidebandSessionEvent(event)
	}
	select {
	case raw := <-w.events:
		_, isMessage := raw.(pubsub.Event[message.Message])
		require.False(t, isMessage, "internal user messages must not emit chat messages: %#v", raw)
	case <-time.After(50 * time.Millisecond):
	}
	require.Empty(t, snapshotMessages(w, "sess"))

	// A real user prompt with the same event shape still flows through.
	w.handleSidebandSessionEvent(sideband.SessionEventNotification{
		SessionID: "sess",
		Event: sideband.SessionEvent{
			Type: "user/message",
			Seq:  13,
			Data: json.RawMessage(`{"id":"user-1","role":"user","source":{"kind":"user"},"content":[{"type":"text","text":"real prompt"}]}`),
		},
	})
	ev := waitWorkspaceEvent[pubsub.Event[message.Message]](t, w)
	require.Equal(t, "user-1", ev.Payload.ID)
	require.Equal(t, "real prompt", ev.Payload.Content().Text)
}

func TestSidebandTranscriptUpdatesSkipInternalSources(t *testing.T) {
	events := []sidebandTranscriptEvent{
		{Type: "user/message", Seq: 0, Data: json.RawMessage(`{"id":"u1","role":"user","source":{"kind":"user"},"content":[{"type":"text","text":"real prompt"}]}`)},
		{Type: "user/message", Seq: 1, Data: json.RawMessage(`{"id":"ctx","role":"user","source":{"kind":"runtime-context"},"content":[{"type":"text","text":"injected context"}]}`)},
		{Type: "user/message", Seq: 2, Data: json.RawMessage(`{"id":"retry-1","role":"user","source":{"kind":"retry"},"content":[{"type":"text","text":"retried prompt"}]}`)},
		{Type: "user/message", Seq: 3, Data: json.RawMessage(`{"id":"notice","role":"user","source":{"kind":"plan-mode","form":"notice"},"content":[{"type":"text","text":"plan notice"}]}`)},
		{Type: "user/message", Seq: 4, Data: json.RawMessage(`{"id":"missing","role":"user","content":[{"type":"text","text":"no source"}]}`)},
		{Type: "assistant/message", Seq: 5, Data: json.RawMessage(`{"message":{"id":"a1","role":"assistant","content":[{"type":"text","text":"ready"}]}}`)},
	}
	updates := sidebandTranscriptUpdates(events)
	require.Len(t, updates, 3, "only user/retry prompts and the assistant message are rendered")
	var texts []string
	for _, update := range updates {
		switch {
		case update.UserMessageChunk != nil:
			require.NotNil(t, update.UserMessageChunk.Content.Text)
			texts = append(texts, "user:"+update.UserMessageChunk.Content.Text.Text)
		case update.AgentMessageChunk != nil:
			require.NotNil(t, update.AgentMessageChunk.Content.Text)
			texts = append(texts, "assistant:"+update.AgentMessageChunk.Content.Text.Text)
		}
	}
	require.Equal(t, []string{"user:real prompt", "user:retried prompt", "assistant:ready"}, texts)
}

func TestSidebandTranscriptItemsSkipInternalUserMessages(t *testing.T) {
	events := []sideband.SessionEvent{
		{Type: "user/message", Seq: 1, Data: json.RawMessage(`{"message":{"source":{"kind":"runtime-context"},"content":[{"type":"text","text":"injected context"}]}}`)},
		{Type: "user/message", Seq: 2, Data: json.RawMessage(`{"source":{"kind":"user"},"content":[{"type":"text","text":"Find the parser"}]}`)},
		{Type: "user/message", Seq: 3, Data: json.RawMessage(`{"message":{"source":{"kind":"plan-mode","form":"notice"},"content":[{"type":"text","text":"plan notice"}]}}`)},
	}
	items := sidebandTranscriptItems(events)
	require.Len(t, items, 1)
	require.Equal(t, SubagentTranscriptUser, items[0].Kind)
	require.Equal(t, "Find the parser", items[0].Text)
}
