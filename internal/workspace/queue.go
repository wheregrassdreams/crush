package workspace

import "github.com/charmbracelet/crush/internal/message"

// queuedPrompt is one prompt submitted while the session was busy. ACP has no
// queue of its own: the client holds the prompt and starts the next turn when
// the running session/prompt returns. The agent never sees a queued prompt
// until its turn begins.
type queuedPrompt struct {
	text        string
	attachments []message.Attachment
}

// enqueuePromptLocked appends a prompt behind the running turn. The caller
// holds w.mu.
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
// running turn.
func (w *ACPWorkspace) AgentQueuedPrompts(sessionID string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.queued[sessionID])
}

// AgentQueuedPromptsList returns the queued prompt texts in submit order. The
// queue pill shows them until each one starts its turn.
func (w *ACPWorkspace) AgentQueuedPromptsList(sessionID string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	pending := w.queued[sessionID]
	if len(pending) == 0 {
		return nil
	}
	out := make([]string, len(pending))
	for i, entry := range pending {
		out[i] = entry.text
	}
	return out
}

// AgentClearQueue drops every queued prompt for a session. The running turn
// is untouched: only the work behind it is discarded.
func (w *ACPWorkspace) AgentClearQueue(sessionID string) {
	w.mu.Lock()
	delete(w.queued, sessionID)
	w.mu.Unlock()
}
