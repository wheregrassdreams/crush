package workspace

import (
	"encoding/json"
	"strings"

	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
)

// sidebandTodoItem is one entry in DSH's whole-list todo/write event.
type sidebandTodoItem struct {
	Content string `json:"content"`
	Status  string `json:"status"`
}

type sidebandTodoWriteData struct {
	Todos []sidebandTodoItem `json:"todos"`
}

// sidebandTodosFromEvent parses DSH's todo/write event payload into the
// frontend's session todos. An empty list is valid and clears the todos.
func sidebandTodosFromEvent(data json.RawMessage) ([]session.Todo, bool) {
	var payload sidebandTodoWriteData
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, false
	}
	todos := make([]session.Todo, 0, len(payload.Todos))
	for _, item := range payload.Todos {
		content := strings.TrimSpace(item.Content)
		if content == "" {
			continue
		}
		status := session.TodoStatusPending
		switch strings.TrimSpace(item.Status) {
		case "in_progress":
			status = session.TodoStatusInProgress
		case "completed":
			status = session.TodoStatusCompleted
		}
		todos = append(todos, session.Todo{Content: content, Status: status})
	}
	if len(todos) == 0 {
		return nil, true
	}
	return todos, true
}

// sidebandTodosFromTranscript folds durable todo/write and turn/start events
// in transcript order using DSH's projection semantics: the latest write
// wins, and a new turn clears the standing plan. It reports whether the
// events contained any todo state to apply.
func sidebandTodosFromTranscript(events []sidebandTranscriptEvent) ([]session.Todo, bool) {
	var todos []session.Todo
	touched := false
	for _, event := range events {
		switch event.Type {
		case "todo/write":
			parsed, ok := sidebandTodosFromEvent(event.Data)
			if !ok {
				continue
			}
			todos = parsed
			touched = true
		case "turn/start":
			if touched {
				todos = nil
			}
		}
	}
	return todos, touched
}

// applySidebandTodos replaces a session's todos and emits an updated session
// for the UI. owned marks the session as currently driven by sideband todo
// events so a later turn/start only clears lists from that source.
func (w *ACPWorkspace) applySidebandTodos(sessionID string, todos []session.Todo, emit, owned bool) bool {
	if sessionID == "" {
		return false
	}
	w.mu.Lock()
	sess, ok := w.sessions[sessionID]
	if !ok {
		w.mu.Unlock()
		return false
	}
	if sess.Todos == nil && len(todos) == 0 && !owned {
		w.mu.Unlock()
		return false
	}
	changed := !todosEqual(sess.Todos, todos)
	sess.Todos = todos
	w.sessions[sessionID] = sess
	if owned {
		if w.sidebandTodoSessions == nil {
			w.sidebandTodoSessions = make(map[string]bool)
		}
		w.sidebandTodoSessions[sessionID] = true
	}
	w.mu.Unlock()
	if changed && emit {
		w.emit(pubsub.Event[session.Session]{Type: pubsub.UpdatedEvent, Payload: sess})
	}
	return changed
}

// clearSidebandTodos clears a sideband-owned todo list at the start of a new
// DSH turn, matching DSH's todos projection.
func (w *ACPWorkspace) clearSidebandTodos(sessionID string, emit bool) bool {
	if sessionID == "" {
		return false
	}
	w.mu.Lock()
	if !w.sidebandTodoSessions[sessionID] {
		w.mu.Unlock()
		return false
	}
	sess, ok := w.sessions[sessionID]
	if !ok || len(sess.Todos) == 0 {
		w.mu.Unlock()
		return false
	}
	sess.Todos = nil
	w.sessions[sessionID] = sess
	w.mu.Unlock()
	if emit {
		w.emit(pubsub.Event[session.Session]{Type: pubsub.UpdatedEvent, Payload: sess})
	}
	return true
}

// todosEqual compares two todo lists by content, status and priority.
func todosEqual(a, b []session.Todo) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
