package workspace

import (
	acpsdk "github.com/coder/acp-go-sdk"
)

// CompactionStatus is the lifecycle state of one agent-initiated context
// compaction.
type CompactionStatus string

const (
	// CompactionInProgress means the agent has started compacting but has
	// not finished.
	CompactionInProgress CompactionStatus = "in_progress"
	// CompactionCompleted means the agent finished compacting.
	CompactionCompleted CompactionStatus = "completed"
	// CompactionFailed means compaction ended unsuccessfully.
	CompactionFailed CompactionStatus = "failed"
	// CompactionCancelled means compaction was cancelled before it
	// finished.
	CompactionCancelled CompactionStatus = "cancelled"
)

// CompactionSummaryBlock is one displayable block of a compaction summary.
// ACP allows arbitrary content blocks; the frontend renders text, which is
// what summary chunks carry in practice.
type CompactionSummaryBlock struct {
	Text string
}

// Compaction is the accumulated state of one agent-initiated compaction,
// keyed by the agent-owned ID. The first update for an ID creates it and
// later updates patch it in place.
type Compaction struct {
	ID      string
	Status  CompactionStatus
	Summary []CompactionSummaryBlock
	Error   string
}

// CompactionUpdate announces that a session's compaction state changed. The
// UI re-reads it from the CompactionHost capability instead of carrying a
// second copy of the data.
type CompactionUpdate struct {
	SessionID string
}

// CompactionHost is the optional capability for workspaces that receive
// agent-initiated compaction updates. A frontend type-asserts for it and
// shows no compaction card when the workspace does not implement it.
type CompactionHost interface {
	// Compactions returns the compactions reported for one session, in
	// first-seen order. It is empty until the agent sends its first
	// compaction update.
	Compactions(sessionID string) []Compaction
}

// Compactions implements [CompactionHost].
func (w *ACPWorkspace) Compactions(sessionID string) []Compaction {
	w.mu.Lock()
	defer w.mu.Unlock()
	entries := w.compactions[sessionID]
	if len(entries) == 0 {
		return nil
	}
	out := make([]Compaction, len(entries))
	for i, entry := range entries {
		out[i] = entry
		out[i].Summary = append([]CompactionSummaryBlock(nil), entry.Summary...)
	}
	return out
}

// applyCompactionUpdate folds one compaction upsert into the session state.
// Status always advances; summary, error, and metadata use patch semantics.
// A set summary is a complete replacement for the chunks accumulated so far.
func (w *ACPWorkspace) applyCompactionUpdate(sessionID string, update *acpsdk.SessionCompactionUpdate, emit bool) {
	if update == nil {
		return
	}
	compactionID := string(update.CompactionId)
	status := compactionStatusFromACP(update.Status)
	summaryBlocks := []acpsdk.ContentBlock(nil)
	summarySet := false
	if summary, set := update.Summary.Value(); set {
		summaryBlocks = summary
		summarySet = true
	} else if update.Summary.IsNull() {
		summarySet = true
	}

	w.mu.Lock()
	markCompactionACPSourceLocked(w, sessionID, compactionID)
	if w.compactions == nil {
		w.compactions = make(map[string][]Compaction)
	}
	entries := w.compactions[sessionID]
	index := -1
	for i := range entries {
		if entries[i].ID == compactionID {
			index = i
			break
		}
	}
	if index == -1 {
		entries = append(entries, Compaction{
			ID:     compactionID,
			Status: status,
		})
		index = len(entries) - 1
	}
	entry := &entries[index]
	entry.Status = status
	if summarySet {
		entry.Summary = compactionSummaryBlocks(summaryBlocks)
	}
	if errText, set := update.Error.Value(); set {
		entry.Error = errText
	} else if update.Error.IsNull() {
		entry.Error = ""
	}
	w.compactions[sessionID] = entries
	w.mu.Unlock()

	if emit {
		w.emit(CompactionUpdate{SessionID: sessionID})
	}
}

// applyCompactionSummaryChunk appends one content block to a compaction's
// summary, in receive order. A first-seen ID creates an in-progress
// compaction, as the protocol requires.
func (w *ACPWorkspace) applyCompactionSummaryChunk(sessionID string, chunk *acpsdk.SessionUpdateCompactionSummaryChunk, emit bool) {
	if chunk == nil {
		return
	}
	compactionID := string(chunk.CompactionId)
	block := CompactionSummaryBlock{Text: contentText(chunk.Content)}

	w.mu.Lock()
	markCompactionACPSourceLocked(w, sessionID, compactionID)
	if w.compactions == nil {
		w.compactions = make(map[string][]Compaction)
	}
	entries := w.compactions[sessionID]
	index := -1
	for i := range entries {
		if entries[i].ID == compactionID {
			index = i
			break
		}
	}
	if index == -1 {
		entries = append(entries, Compaction{
			ID:     compactionID,
			Status: CompactionInProgress,
		})
		index = len(entries) - 1
	}
	entries[index].Summary = append(entries[index].Summary, block)
	w.compactions[sessionID] = entries
	w.mu.Unlock()

	if emit {
		w.emit(CompactionUpdate{SessionID: sessionID})
	}
}

// compactionStatusFromACP maps the protocol's status onto the frontend type.
// An unknown status is treated as in progress: the compaction exists but the
// frontend cannot claim it finished.
func compactionStatusFromACP(status acpsdk.CompactionStatus) CompactionStatus {
	switch status {
	case acpsdk.CompactionStatusCompleted:
		return CompactionCompleted
	case acpsdk.CompactionStatusFailed:
		return CompactionFailed
	case acpsdk.CompactionStatusCancelled:
		return CompactionCancelled
	default:
		return CompactionInProgress
	}
}

// compactionSummaryBlocks maps ACP content blocks to the display blocks the
// frontend stores. Text is the only block the transcript renders today;
// non-text blocks are dropped rather than shown as placeholders.
func compactionSummaryBlocks(blocks []acpsdk.ContentBlock) []CompactionSummaryBlock {
	if len(blocks) == 0 {
		return nil
	}
	out := make([]CompactionSummaryBlock, 0, len(blocks))
	for _, block := range blocks {
		text := contentText(block)
		if text == "" {
			continue
		}
		out = append(out, CompactionSummaryBlock{Text: text})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
