package workspace

import (
	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
)

// SessionUsage is the context-window and cost snapshot the agent reported
// through a usage_update. ACP sends totals, not a per-turn breakdown, so the
// frontend can show them but cannot attribute them to a single exchange.
type SessionUsage struct {
	// Used is how many tokens are currently in the context window.
	Used int64
	// Size is the context window size in tokens. Zero when the agent did not
	// report one.
	Size int64
	// Cost is the cumulative session cost, when the agent reports it.
	Cost float64
	// Currency is the ISO 4217 code (or another unit) that Cost is in.
	Currency string
}

// UsageHost is the optional capability for workspaces that can report token
// usage and cost. The second return value is false until the agent sends its
// first usage_update, so a frontend can say "not reported" instead of showing
// zeros as real data.
type UsageHost interface {
	Usage(sessionID string) (SessionUsage, bool)
}

// Usage returns the last usage snapshot the agent reported for a session.
func (w *ACPWorkspace) Usage(sessionID string) (SessionUsage, bool) {
	if sessionID == "" {
		return SessionUsage{}, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	usage, ok := w.usage[sessionID]
	return usage, ok
}

// applyUsage folds a usage_update into the session and the usage snapshot.
// ACP carries a total context size and a cumulative cost, so the values
// replace the previous ones rather than accumulating.
func (w *ACPWorkspace) applyUsage(sessionID string, update *acpsdk.SessionUsageUpdate, emit bool) {
	if update == nil {
		return
	}
	usage := SessionUsage{Used: update.Used, Size: update.Size}
	if update.Cost != nil {
		usage.Cost = update.Cost.Amount
		usage.Currency = update.Cost.Currency
	}

	w.mu.Lock()
	if w.usage == nil {
		w.usage = make(map[string]SessionUsage)
	}
	previous, known := w.usage[sessionID]
	if known && update.Cost == nil {
		// A cost omitted from an update leaves the last reported one in
		// place; the protocol documents it as optional, not as zero.
		usage.Cost = previous.Cost
		usage.Currency = previous.Currency
	}
	w.usage[sessionID] = usage
	sess, ok := w.sessions[sessionID]
	if ok {
		// The sidebar reads the session's context used and cost, so mirror
		// the snapshot there. Used is a context total, not a cumulative
		// prompt total, which is why it replaces PromptTokens.
		sess.PromptTokens = usage.Used
		sess.CompletionTokens = 0
		sess.EstimatedUsage = false
		if usage.Cost > 0 {
			sess.Cost = usage.Cost
		}
		w.sessions[sessionID] = sess
	}
	w.mu.Unlock()

	if emit && ok {
		w.emit(pubsub.Event[session.Session]{Type: pubsub.UpdatedEvent, Payload: sess})
	}
}
