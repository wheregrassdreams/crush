package workspace

import (
	"context"

	"github.com/charmbracelet/crush/internal/message"
)

// queueStrategy is how a prompt submitted while a turn is already running is
// handled.
type queueStrategy int

const (
	// queueClient holds the prompt in this process until the running
	// session/prompt returns. It is the fallback when the agent did not
	// negotiate the queue extension.
	queueClient queueStrategy = iota
	// queueNative hands the prompt directly to the agent through a
	// concurrent session/prompt. It is used only when the client declared
	// and the agent echoed _meta.crush.extensions "queue".
	queueNative
)

// queueStrategy resolves the busy-prompt strategy from the strategy table.
// Unknown and Denied both select the client-queue fallback; never treat an
// unobserved queue capability as native.
func (w *ACPWorkspace) queueStrategy() queueStrategy {
	strategy, err := w.Resolve(ActionQueue)
	if err == nil && strategy.Kind == StrategyNativeQueue {
		return queueNative
	}
	return queueClient
}

// nativeQueueEnabled reports whether busy prompts are submitted to the
// agent's negotiated queue instead of being held client-side.
func (w *ACPWorkspace) nativeQueueEnabled() bool {
	return w.queueStrategy() == queueNative
}

// queuedPrompt is one prompt submitted while the session was busy and the
// agent did not negotiate a native queue. The client holds the prompt and
// starts the next turn when the running session/prompt returns. The agent
// never sees a queued prompt until its turn begins.
type queuedPrompt struct {
	text        string
	attachments []message.Attachment
}

// enqueuePromptLocked appends a prompt behind the running turn. The caller
// holds w.mu. It is the fallback path for agents that did not negotiate the
// queue capability; [ACPWorkspace.run] chooses the native path first.
func (w *ACPWorkspace) enqueuePromptLocked(sessionID, prompt string, attachments []message.Attachment) {
	if w.queued == nil {
		w.queued = make(map[string][]queuedPrompt)
	}
	// Copy the attachment slice: the caller may reuse its backing array once
	// AgentRun returns the prompt as accepted.
	atts := append([]message.Attachment(nil), attachments...)
	w.queued[sessionID] = append(w.queued[sessionID], queuedPrompt{
		text:        prompt,
		attachments: atts,
	})
}

// nextQueuedPromptLocked removes and returns the next queued prompt for a
// session. The caller holds w.mu.
func (w *ACPWorkspace) nextQueuedPromptLocked(sessionID string) (queuedPrompt, bool) {
	pending := w.queued[sessionID]
	if len(pending) == 0 {
		return queuedPrompt{}, false
	}
	next := pending[0]
	if len(pending) == 1 {
		delete(w.queued, sessionID)
	} else {
		w.queued[sessionID] = pending[1:]
	}
	return next, true
}

// AgentQueuedPrompts returns how many prompts wait behind the session's
// running turn: client-held prompts plus native-queued turns behind the
// active head turn.
func (w *ACPWorkspace) AgentQueuedPrompts(sessionID string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	count := len(w.queued[sessionID])
	if turns := w.activeTurns[sessionID]; len(turns) > 1 {
		for _, turn := range turns[1:] {
			if !turn.cleared {
				count++
			}
		}
	}
	return count
}

// AgentQueuedPromptsList returns the queued prompt texts in submit order,
// including native-queued prompts the workspace has already submitted to an
// agent that owns its own queue. The queue pill shows them until each one
// starts its turn.
func (w *ACPWorkspace) AgentQueuedPromptsList(sessionID string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	pending := w.queued[sessionID]
	var native []string
	if turns := w.activeTurns[sessionID]; len(turns) > 1 {
		for _, turn := range turns[1:] {
			if !turn.cleared {
				native = append(native, turn.prompt)
			}
		}
	}
	if len(pending) == 0 && len(native) == 0 {
		return nil
	}
	out := make([]string, 0, len(pending)+len(native))
	for _, entry := range pending {
		out = append(out, entry.text)
	}
	out = append(out, native...)
	return out
}

// AgentClearQueue drops every queued prompt for a session. The running turn
// is untouched: only the work behind it is discarded. For native-queue
// agents the workspace can only stop showing the queued prompts; the agent
// already owns their execution.
func (w *ACPWorkspace) AgentClearQueue(sessionID string) {
	w.mu.Lock()
	delete(w.queued, sessionID)
	if turns := w.activeTurns[sessionID]; len(turns) > 1 {
		for _, turn := range turns[1:] {
			turn.cleared = true
		}
	}
	w.mu.Unlock()
}

// SteerHost is the optional capability for workspaces whose agent negotiated
// the steering extension. A frontend type-asserts for it; an unavailable
// steer is never emulated with a client-queued prompt.
type SteerHost interface {
	// AgentSteer injects a message into the session's running turn. It
	// returns a capability.UnavailableError with provenance when the agent
	// did not negotiate "steer", and does not enqueue or emulate a prompt.
	AgentSteer(ctx context.Context, sessionID, prompt string, attachments ...message.Attachment) error
}
