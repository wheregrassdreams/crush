package model

import (
	"strings"

	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/workspace"
)

// compactionStates reads the current session's agent-initiated compaction
// state from the workspace capability. All presentation decisions stay in
// the chat item; the workspace only carries status, blocks, and error.
func (m *UI) compactionStates() []chat.CompactionData {
	host, ok := m.com.Workspace.(workspace.CompactionHost)
	if !ok {
		return nil
	}
	sessionID := m.currentSessionID()
	if sessionID == "" {
		return nil
	}
	entries := host.Compactions(sessionID)
	if len(entries) == 0 {
		return nil
	}
	states := make([]chat.CompactionData, 0, len(entries))
	for _, entry := range entries {
		states = append(states, chat.CompactionData{
			ID:      entry.ID,
			Status:  compactionStatus(entry.Status),
			Summary: compactionSummaryText(entry.Summary),
			Error:   entry.Error,
		})
	}
	return states
}

// syncCompactions mirrors a changed compaction state into the transcript.
func (m *UI) syncCompactions(sessionID string) {
	if sessionID == "" || sessionID != m.currentSessionID() {
		return
	}
	if !m.chat.SyncCompactions(m.compactionStates()) {
		return
	}
	if m.chat.Follow() {
		m.chat.ScrollToBottom()
	}
}

// compactionSummaryText joins the stored summary blocks. Chunks arrive in
// order, so a direct concatenation preserves what the agent streamed; the
// blocks themselves already carry any paragraph breaks.
func compactionSummaryText(blocks []workspace.CompactionSummaryBlock) string {
	if len(blocks) == 0 {
		return ""
	}
	var b strings.Builder
	for _, block := range blocks {
		b.WriteString(block.Text)
	}
	return b.String()
}

// compactionStatus maps the workspace lifecycle onto the card's lifecycle.
func compactionStatus(status workspace.CompactionStatus) chat.CompactionStatus {
	switch status {
	case workspace.CompactionCompleted:
		return chat.CompactionCompleted
	case workspace.CompactionFailed:
		return chat.CompactionFailed
	case workspace.CompactionCancelled:
		return chat.CompactionCancelled
	default:
		return chat.CompactionInProgress
	}
}
