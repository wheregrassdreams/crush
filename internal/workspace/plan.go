package workspace

import (
	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
)

// applyPlan folds a session/update plan into the session's todo list. The
// update carries the complete plan every time, so it replaces the previous
// one rather than merging; an empty entry list clears it.
//
// ACP has no priority-independent status beyond pending / in_progress /
// completed, which map one-to-one onto the frontend's todo statuses.
func (w *ACPWorkspace) applyPlan(sessionID string, entries []acpsdk.PlanEntry, emit bool) {
	w.mu.Lock()
	sess, ok := w.sessions[sessionID]
	if !ok {
		w.mu.Unlock()
		return
	}
	sess.Todos = todosFromPlan(entries)
	w.sessions[sessionID] = sess
	// ACP plan state now owns the todo list; a later sideband turn/start
	// must not clear it.
	delete(w.sidebandTodoSessions, sessionID)
	w.mu.Unlock()
	if emit {
		w.emit(pubsub.Event[session.Session]{Type: pubsub.UpdatedEvent, Payload: sess})
	}
}

// todosFromPlan maps ACP plan entries onto the frontend's todos. The
// priority is kept even though today's pills render only content and status,
// so a later renderer does not have to re-derive it from the protocol.
func todosFromPlan(entries []acpsdk.PlanEntry) []session.Todo {
	if len(entries) == 0 {
		return nil
	}
	todos := make([]session.Todo, 0, len(entries))
	for _, entry := range entries {
		todos = append(todos, session.Todo{
			Content:  entry.Content,
			Status:   todoStatusFromPlan(entry.Status),
			Priority: string(entry.Priority),
		})
	}
	return todos
}

// todoStatusFromPlan maps an ACP plan status to a todo status. An unknown
// status stays pending: the entry is still work the agent listed.
func todoStatusFromPlan(status acpsdk.PlanEntryStatus) session.TodoStatus {
	switch status {
	case acpsdk.PlanEntryStatusInProgress:
		return session.TodoStatusInProgress
	case acpsdk.PlanEntryStatusCompleted:
		return session.TodoStatusCompleted
	default:
		return session.TodoStatusPending
	}
}

// planUpdatePlanID extracts the ACP planId from an unstable plan_update.
func planUpdatePlanID(update *acpsdk.SessionPlanUpdate) string {
	if update == nil {
		return ""
	}
	if update.Plan.Items != nil {
		return string(update.Plan.Items.PlanId)
	}
	if update.Plan.Markdown != nil {
		return string(update.Plan.Markdown.PlanId)
	}
	return ""
}

// applyPlanUpdate folds the structured entries of an unstable plan_update
// into the session's todo list, matching the complete-replacement semantics
// of the stable plan update. Markdown-only plan updates stay item-visible
// without inventing todo entries.
func (w *ACPWorkspace) applyPlanUpdate(sessionID string, update *acpsdk.SessionPlanUpdate, emit bool) {
	if update == nil || update.Plan.Items == nil {
		return
	}
	w.applyPlan(sessionID, update.Plan.Items.Entries, emit)
}
