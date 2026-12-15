package workspace

import (
	"encoding/json"
	"testing"

	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/sideband"
	"github.com/stretchr/testify/require"
)

func TestWorkspaceSidebandTodoWriteUpdatesSessionAndTurnStartClears(t *testing.T) {
	w := newSidebandStreamWorkspace(t)
	seedSidebandSession(w, "sess")
	w.mu.Lock()
	w.sessions["sess"] = session.Session{ID: "sess"}
	w.mu.Unlock()

	w.handleSidebandSessionEvent(sideband.SessionEventNotification{
		SessionID: "sess",
		Event: sideband.SessionEvent{
			Type: "todo/write",
			Seq:  1,
			Data: json.RawMessage(`{"todos":[{"content":"读取需求并确认目标","status":"in_progress"},{"content":"实现功能","status":"pending"},{"content":"验证","status":"completed"}]}`),
		},
	})
	ev := waitWorkspaceEvent[pubsub.Event[session.Session]](t, w)
	require.Equal(t, pubsub.UpdatedEvent, ev.Type)
	require.Len(t, ev.Payload.Todos, 3)
	require.Equal(t, session.TodoStatusInProgress, ev.Payload.Todos[0].Status)
	require.Equal(t, session.TodoStatusCompleted, ev.Payload.Todos[2].Status)

	w.mu.Lock()
	require.Len(t, w.sessions["sess"].Todos, 3)
	require.True(t, w.sidebandTodoSessions["sess"])
	w.mu.Unlock()

	// A new DSH turn clears the standing list, matching the todos projection.
	w.handleSidebandSessionEvent(sideband.SessionEventNotification{
		SessionID: "sess",
		Event:     sideband.SessionEvent{Type: "turn/start", Seq: 2, Data: json.RawMessage(`{"turn":2}`)},
	})
	ev = waitWorkspaceEvent[pubsub.Event[session.Session]](t, w)
	require.Equal(t, pubsub.UpdatedEvent, ev.Type)
	require.Empty(t, ev.Payload.Todos)
	w.mu.Lock()
	require.Empty(t, w.sessions["sess"].Todos)
	w.mu.Unlock()
}

func TestWorkspaceSidebandTodoWriteMalformedAndEmpty(t *testing.T) {
	w := newSidebandStreamWorkspace(t)
	seedSidebandSession(w, "sess")
	w.mu.Lock()
	w.sessions["sess"] = session.Session{ID: "sess"}
	w.mu.Unlock()

	// Malformed payloads are ignored without emitting or changing state.
	w.handleSidebandSessionEvent(sideband.SessionEventNotification{
		SessionID: "sess",
		Event:     sideband.SessionEvent{Type: "todo/write", Seq: 1, Data: json.RawMessage(`not-json`)},
	})
	select {
	case raw := <-w.events:
		_, isSession := raw.(pubsub.Event[session.Session])
		require.False(t, isSession, "malformed todo/write must not emit: %#v", raw)
	default:
	}

	// A valid write followed by an empty write clears the list.
	w.handleSidebandSessionEvent(sideband.SessionEventNotification{
		SessionID: "sess",
		Event:     sideband.SessionEvent{Type: "todo/write", Seq: 2, Data: json.RawMessage(`{"todos":[{"content":"one","status":"pending"}]}`)},
	})
	_ = waitWorkspaceEvent[pubsub.Event[session.Session]](t, w)
	w.handleSidebandSessionEvent(sideband.SessionEventNotification{
		SessionID: "sess",
		Event:     sideband.SessionEvent{Type: "todo/write", Seq: 3, Data: json.RawMessage(`{"todos":[]}`)},
	})
	ev := waitWorkspaceEvent[pubsub.Event[session.Session]](t, w)
	require.Empty(t, ev.Payload.Todos)
}

func TestSidebandTodosFromTranscriptFoldsProjection(t *testing.T) {
	events := []sidebandTranscriptEvent{
		{Type: "todo/write", Data: json.RawMessage(`{"todos":[{"content":"old","status":"completed"}]}`)},
		{Type: "turn/start", Data: json.RawMessage(`{"turn":2}`)},
		{Type: "todo/write", Data: json.RawMessage(`{"todos":[{"content":"new","status":"in_progress"}]}`)},
	}
	todos, touched := sidebandTodosFromTranscript(events)
	require.True(t, touched)
	require.Len(t, todos, 1)
	require.Equal(t, "new", todos[0].Content)
	require.Equal(t, session.TodoStatusInProgress, todos[0].Status)

	cleared, touched := sidebandTodosFromTranscript([]sidebandTranscriptEvent{
		{Type: "todo/write", Data: json.RawMessage(`{"todos":[{"content":"old","status":"pending"}]}`)},
		{Type: "turn/start", Data: json.RawMessage(`{"turn":2}`)},
	})
	require.True(t, touched)
	require.Empty(t, cleared)

	_, touched = sidebandTodosFromTranscript([]sidebandTranscriptEvent{{Type: "turn/start"}})
	require.False(t, touched)
}
