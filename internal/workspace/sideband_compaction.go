package workspace

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"

	"github.com/charmbracelet/crush/internal/sideband"
)

const (
	sidebandCompactionFeature = "compaction"
	sidebandCompactionChannel = "compaction"

	sidebandCompactionUpdateMethod       = "compaction/update"
	sidebandCompactionSummaryChunkMethod = "compaction/summaryChunk"
	sidebandCompactionSummaryMethod      = "compaction.summary"
)

type sidebandCompactionUpdatePayload struct {
	SessionID    string             `json:"sessionId"`
	Type         string             `json:"type"`
	CompactionID string             `json:"compactionId"`
	Status       string             `json:"status"`
	Summary      *[]json.RawMessage `json:"summary"`
	Error        *string            `json:"error"`
	Seq          int64              `json:"seq"`
	Time         int64              `json:"time"`
}

type sidebandCompactionSummaryChunk struct {
	SessionID    string `json:"sessionId"`
	CompactionID string `json:"compactionId"`
	Index        int    `json:"index"`
	Text         string `json:"text"`
	Time         int64  `json:"time"`
}

type sidebandCompactionSummaryResult struct {
	SessionID    string             `json:"sessionId"`
	Active       bool               `json:"active"`
	CompactionID string             `json:"compactionId"`
	Status       string             `json:"status"`
	Summary      *[]json.RawMessage `json:"summary"`
	LastError    string             `json:"lastError"`
	Seq          int64              `json:"seq"`
}

// SidebandCompactionAvailable reports whether the active sideband connection
// negotiated the compaction feature and subscribed to its channel.
func (w *ACPWorkspace) SidebandCompactionAvailable() bool {
	return w.SidebandFeatureAvailable(sidebandCompactionFeature)
}

func (w *ACPWorkspace) sidebandCompactionClient() *sideband.Client {
	w.sideband.mu.Lock()
	client := w.sideband.client
	w.sideband.mu.Unlock()
	if client == nil || !sidebandClientFeatureAvailable(client, sidebandCompactionFeature) {
		return nil
	}
	return client
}

func compactionStatusFromSideband(status string) CompactionStatus {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case string(CompactionCompleted):
		return CompactionCompleted
	case string(CompactionFailed):
		return CompactionFailed
	case string(CompactionCancelled):
		return CompactionCancelled
	case string(CompactionInProgress), "started", "running":
		return CompactionInProgress
	default:
		return CompactionInProgress
	}
}

func sidebandCompactionBlocks(raw []json.RawMessage) []CompactionSummaryBlock {
	if len(raw) == 0 {
		return nil
	}
	out := make([]CompactionSummaryBlock, 0, len(raw))
	for _, item := range raw {
		text := sidebandTranscriptContentText(item)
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

func compactionSourceMapsLocked(w *ACPWorkspace) {
	if w.compactionACP == nil {
		w.compactionACP = make(map[string]map[string]bool)
	}
	if w.compactionSideband == nil {
		w.compactionSideband = make(map[string]map[string]bool)
	}
}

func markCompactionACPSourceLocked(w *ACPWorkspace, sessionID, compactionID string) {
	if sessionID == "" || compactionID == "" {
		return
	}
	compactionSourceMapsLocked(w)
	if w.compactionACP[sessionID] == nil {
		w.compactionACP[sessionID] = make(map[string]bool)
	}
	w.compactionACP[sessionID][compactionID] = true
	if marks := w.compactionSideband[sessionID]; marks != nil {
		delete(marks, compactionID)
		if len(marks) == 0 {
			delete(w.compactionSideband, sessionID)
		}
	}
}

func markCompactionSidebandSourceLocked(w *ACPWorkspace, sessionID, compactionID string) {
	if sessionID == "" || compactionID == "" {
		return
	}
	compactionSourceMapsLocked(w)
	if w.compactionACP[sessionID][compactionID] {
		return
	}
	if w.compactionSideband[sessionID] == nil {
		w.compactionSideband[sessionID] = make(map[string]bool)
	}
	w.compactionSideband[sessionID][compactionID] = true
}

func compactionACPAuthoritativeLocked(w *ACPWorkspace, sessionID, compactionID string) bool {
	marks := w.compactionACP[sessionID]
	return marks != nil && marks[compactionID]
}

// resetCompactionSourcesLocked clears source tracking for one session when
// its transcript is replaced by an ACP replay. Callers hold w.mu.
func resetCompactionSourcesLocked(w *ACPWorkspace, sessionID string) {
	delete(w.compactionACP, sessionID)
	delete(w.compactionSideband, sessionID)
}

func (w *ACPWorkspace) findOrCreateCompactionLocked(sessionID, compactionID string, status CompactionStatus) *Compaction {
	if w.compactions == nil {
		w.compactions = make(map[string][]Compaction)
	}
	entries := w.compactions[sessionID]
	for i := range entries {
		if entries[i].ID == compactionID {
			return &entries[i]
		}
	}
	entries = append(entries, Compaction{ID: compactionID, Status: status})
	w.compactions[sessionID] = entries
	return &w.compactions[sessionID][len(entries)-1]
}

// handleSidebandCompactionUpdate processes one compaction/update notification
// on the sideband read loop.
func (w *ACPWorkspace) handleSidebandCompactionUpdate(params json.RawMessage) {
	var payload sidebandCompactionUpdatePayload
	if err := json.Unmarshal(params, &payload); err != nil {
		slog.Debug("Sideband: ignoring malformed compaction/update notification", "error", err)
		return
	}
	sessionID := payload.SessionID
	compactionID := payload.CompactionID
	if sessionID == "" || compactionID == "" {
		// Prune events have no compactionId; they do not map to a card.
		return
	}
	status := compactionStatusFromSideband(payload.Status)
	if payload.Type == "start" || payload.Type == "summary" {
		status = CompactionInProgress
	} else if payload.Type == "end" && strings.TrimSpace(payload.Status) == "" {
		status = CompactionCompleted
	}
	summarySet := payload.Summary != nil
	var summaryBlocks []CompactionSummaryBlock
	if summarySet {
		summaryBlocks = sidebandCompactionBlocks(*payload.Summary)
	}

	w.mu.Lock()
	if compactionACPAuthoritativeLocked(w, sessionID, compactionID) {
		w.mu.Unlock()
		return
	}
	entry := w.findOrCreateCompactionLocked(sessionID, compactionID, status)
	entry.Status = status
	if summarySet {
		entry.Summary = summaryBlocks
	}
	if payload.Error != nil {
		entry.Error = *payload.Error
	} else if payload.Type == "end" && status == CompactionCompleted {
		entry.Error = ""
	}
	markCompactionSidebandSourceLocked(w, sessionID, compactionID)
	w.mu.Unlock()
	w.emit(CompactionUpdate{SessionID: sessionID})
}

// handleSidebandCompactionSummaryChunk processes one compaction/summaryChunk
// notification on the sideband read loop.
func (w *ACPWorkspace) handleSidebandCompactionSummaryChunk(params json.RawMessage) {
	var chunk sidebandCompactionSummaryChunk
	if err := json.Unmarshal(params, &chunk); err != nil {
		slog.Debug("Sideband: ignoring malformed compaction/summaryChunk notification", "error", err)
		return
	}
	if chunk.SessionID == "" || chunk.CompactionID == "" || chunk.Text == "" {
		return
	}
	w.mu.Lock()
	if compactionACPAuthoritativeLocked(w, chunk.SessionID, chunk.CompactionID) {
		w.mu.Unlock()
		return
	}
	entry := w.findOrCreateCompactionLocked(chunk.SessionID, chunk.CompactionID, CompactionInProgress)
	if entry.Status == "" {
		entry.Status = CompactionInProgress
	}
	entry.Summary = append(entry.Summary, CompactionSummaryBlock{Text: chunk.Text})
	markCompactionSidebandSourceLocked(w, chunk.SessionID, chunk.CompactionID)
	w.mu.Unlock()
	w.emit(CompactionUpdate{SessionID: chunk.SessionID})
}

// refreshSidebandCompaction seeds or refreshes the latest compaction for one
// session through compaction.summary.
func (w *ACPWorkspace) refreshSidebandCompaction(sessionID string) {
	if sessionID == "" {
		return
	}
	client := w.sidebandCompactionClient()
	if client == nil {
		return
	}
	w.mu.Lock()
	if w.compactionGen == nil {
		w.compactionGen = make(map[string]uint64)
	}
	w.compactionGen[sessionID]++
	gen := w.compactionGen[sessionID]
	w.mu.Unlock()

	ctx := w.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	var result sidebandCompactionSummaryResult
	if err := client.Call(ctx, sidebandCompactionSummaryMethod, map[string]any{"sessionId": sessionID}, &result); err != nil {
		if !isSidebandBenignError(err) {
			slog.Debug("Sideband compaction.summary failed", "sessionId", sessionID, "error", err)
		}
		return
	}
	w.sideband.mu.Lock()
	active := w.sideband.client == client
	w.sideband.mu.Unlock()
	if !active {
		return
	}
	w.mu.Lock()
	current := w.compactionGen[sessionID]
	w.mu.Unlock()
	if current != gen {
		return
	}
	w.applySidebandCompactionSummary(sessionID, result)
}

func (w *ACPWorkspace) applySidebandCompactionSummary(sessionID string, result sidebandCompactionSummaryResult) {
	if sessionID == "" || result.CompactionID == "" {
		return
	}
	compactionID := result.CompactionID
	status := compactionStatusFromSideband(result.Status)
	if result.Active {
		status = CompactionInProgress
	}
	summarySet := result.Summary != nil
	var summaryBlocks []CompactionSummaryBlock
	if summarySet {
		summaryBlocks = sidebandCompactionBlocks(*result.Summary)
	}

	w.mu.Lock()
	if compactionACPAuthoritativeLocked(w, sessionID, compactionID) {
		w.mu.Unlock()
		return
	}
	entry := w.findOrCreateCompactionLocked(sessionID, compactionID, status)
	entry.Status = status
	if summarySet && (len(summaryBlocks) > 0 || len(entry.Summary) == 0) {
		entry.Summary = summaryBlocks
	}
	if result.LastError != "" {
		entry.Error = result.LastError
	} else if status == CompactionCompleted {
		entry.Error = ""
	}
	markCompactionSidebandSourceLocked(w, sessionID, compactionID)
	w.mu.Unlock()
	w.emit(CompactionUpdate{SessionID: sessionID})
}

func (w *ACPWorkspace) requestSidebandCompactionRefresh(sessionID string) {
	if sessionID == "" {
		return
	}
	w.mu.Lock()
	loaded := w.loaded[sessionID]
	w.mu.Unlock()
	if !loaded || w.sidebandCompactionClient() == nil {
		return
	}
	go w.refreshSidebandCompaction(sessionID)
}

func (w *ACPWorkspace) refreshLoadedSidebandCompaction() {
	if w.sidebandCompactionClient() == nil {
		return
	}
	w.mu.Lock()
	sessions := make([]string, 0, len(w.loaded)+1)
	seen := make(map[string]bool, len(w.loaded)+1)
	for id, loaded := range w.loaded {
		if loaded && !seen[id] {
			seen[id] = true
			sessions = append(sessions, id)
		}
	}
	if w.current != "" && !seen[w.current] {
		sessions = append(sessions, w.current)
	}
	w.mu.Unlock()
	for _, id := range sessions {
		if w.ctx != nil && w.ctx.Err() != nil {
			return
		}
		w.refreshSidebandCompaction(id)
	}
}

func (w *ACPWorkspace) clearSidebandCompaction() {
	affected := make(map[string]bool)
	w.mu.Lock()
	for id := range w.compactionGen {
		w.compactionGen[id]++
	}
	for sessionID, marks := range w.compactionSideband {
		if len(marks) == 0 {
			continue
		}
		entries := w.compactions[sessionID]
		kept := entries[:0]
		removed := false
		for _, entry := range entries {
			if marks[entry.ID] && !compactionACPAuthoritativeLocked(w, sessionID, entry.ID) {
				removed = true
				continue
			}
			kept = append(kept, entry)
		}
		if removed {
			if len(kept) == 0 {
				delete(w.compactions, sessionID)
			} else {
				w.compactions[sessionID] = kept
			}
			affected[sessionID] = true
		}
	}
	for sessionID := range w.compactionSideband {
		delete(w.compactionSideband, sessionID)
	}
	w.mu.Unlock()
	for sessionID := range affected {
		w.emit(CompactionUpdate{SessionID: sessionID})
	}
}

func (w *ACPWorkspace) forgetSidebandCompaction(sessionID string) {
	if sessionID == "" {
		return
	}
	w.mu.Lock()
	if w.compactionGen == nil {
		w.compactionGen = make(map[string]uint64)
	}
	w.compactionGen[sessionID]++
	delete(w.compactionACP, sessionID)
	delete(w.compactionSideband, sessionID)
	w.mu.Unlock()
}
