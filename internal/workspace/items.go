package workspace

import (
	"encoding/json"
	"log/slog"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/turnitems"
)

// Item is one member of the per-session turn-item set. Its canonical
// definition lives in internal/turnitems so the session cache can persist and
// derive items without importing the workspace.
type Item = turnitems.Item

// ItemKind names one member of the turn-item taxonomy.
type ItemKind = turnitems.ItemKind

// Turn-item kinds exposed by the workspace.
const (
	ItemAssistantChunk = turnitems.AssistantChunk
	ItemThoughtChunk   = turnitems.ThoughtChunk
	ItemToolCall       = turnitems.ToolCall
	ItemPlan           = turnitems.Plan
	ItemCompaction     = turnitems.Compaction
	ItemSubagent       = turnitems.Subagent
	ItemUsage          = turnitems.Usage
	ItemConfigOption   = turnitems.ConfigOption
	ItemCommands       = turnitems.Commands
	ItemSessionInfo    = turnitems.SessionInfo
	ItemUnknown        = turnitems.Unknown
)

// ItemHost is the optional capability for workspaces that keep a normalized
// turn-item set. Unknown ACP updates are recorded as ItemUnknown items with
// their raw payload, so a frontend or diagnostic tool can read them without
// scraping logs.
type ItemHost interface {
	// Items returns a copy of the session's turn-item set in Seq order.
	Items(sessionID string) []Item
}

// Items implements [ItemHost]. The returned slice and payloads are copies, so
// callers cannot mutate the workspace's fold state.
func (w *ACPWorkspace) Items(sessionID string) []Item {
	return w.TurnItems(sessionID)
}

// TurnItems is an alias for [ACPWorkspace.Items] for callers that prefer the
// more explicit name.
func (w *ACPWorkspace) TurnItems(sessionID string) []Item {
	if sessionID == "" {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return turnitems.Clone(w.items[sessionID])
}

// markItemDirty records that the item set changed even when the message
// projection did not (usage, commands, unknown updates and the like). The
// cache snapshot persists items alongside messages, so those changes need a
// flush too.
func (w *ACPWorkspace) markItemDirty(sessionID string) {
	w.markTranscriptDirty(sessionID)
}

// nextItemSeqLocked allocates the next deterministic per-session append
// sequence. Callers must hold w.mu.
func (w *ACPWorkspace) nextItemSeqLocked(sessionID string) uint64 {
	if w.itemSeq == nil {
		w.itemSeq = make(map[string]uint64)
	}
	w.itemSeq[sessionID]++
	return w.itemSeq[sessionID]
}

// nextItemTurnIDLocked allocates the next deterministic TurnID. Callers must
// hold w.mu.
func (w *ACPWorkspace) nextItemTurnIDLocked(sessionID string) string {
	if w.turnSeq == nil {
		w.turnSeq = make(map[string]uint64)
	}
	w.turnSeq[sessionID]++
	return turnitems.MakeTurnID(sessionID, w.turnSeq[sessionID])
}

// currentItemTurnIDLocked returns the turn that incoming updates belong to.
// Live updates target the oldest active turn (native queueing can keep more
// than one in flight); replayed updates target the turn opened by the replayed
// user message. Callers must hold w.mu.
func (w *ACPWorkspace) currentItemTurnIDLocked(sessionID string) string {
	if active := w.activeTurns[sessionID]; len(active) > 0 && active[0] != nil {
		if active[0].id != "" {
			return active[0].id
		}
	}
	if w.replay[sessionID] {
		return w.replayTurnIDs[sessionID]
	}
	return ""
}

// appendTurnItem appends one immutable stream item (a content chunk or an
// unknown update) with a deterministic sequence-derived ID.
func (w *ACPWorkspace) appendTurnItem(sessionID string, kind ItemKind, key string, payload json.RawMessage) Item {
	now := time.Now().Unix()
	raw := cloneRawPayload(payload)
	w.mu.Lock()
	if w.items == nil {
		w.items = make(map[string][]Item)
	}
	seq := w.nextItemSeqLocked(sessionID)
	item := Item{
		ID:        turnitems.SequenceID(sessionID, kind, key, seq),
		SessionID: sessionID,
		TurnID:    w.currentItemTurnIDLocked(sessionID),
		Seq:       seq,
		Kind:      kind,
		Payload:   raw,
		CreatedAt: now,
		UpdatedAt: now,
	}
	w.items[sessionID] = append(w.items[sessionID], item)
	w.mu.Unlock()
	w.markItemDirty(sessionID)
	return item
}

// upsertTurnItem creates or patches one entity-shaped item. The ID comes from
// an ACP identifier plus kind when key is non-empty, or from the session ID
// plus kind for per-session aggregate items (usage, commands, config options,
// session info, and plain plans). Patching keeps the original ID and Seq.
func (w *ACPWorkspace) upsertTurnItem(sessionID string, kind ItemKind, key string, payload json.RawMessage) Item {
	now := time.Now().Unix()
	raw := cloneRawPayload(payload)
	id := turnitems.StableID(sessionID, kind, key)

	w.mu.Lock()
	if w.items == nil {
		w.items = make(map[string][]Item)
	}
	items := w.items[sessionID]
	for i := range items {
		if items[i].ID != id {
			continue
		}
		items[i].Payload = raw
		items[i].UpdatedAt = now
		item := items[i]
		items[i] = item
		w.items[sessionID] = items
		w.mu.Unlock()
		w.markItemDirty(sessionID)
		return item
	}
	seq := w.nextItemSeqLocked(sessionID)
	item := Item{
		ID:        id,
		SessionID: sessionID,
		TurnID:    w.currentItemTurnIDLocked(sessionID),
		Seq:       seq,
		Kind:      kind,
		Payload:   raw,
		CreatedAt: now,
		UpdatedAt: now,
	}
	w.items[sessionID] = append(items, item)
	w.mu.Unlock()
	w.markItemDirty(sessionID)
	return item
}

// cloneRawPayload copies raw JSON bytes so item payloads never alias an
// update's backing array.
func cloneRawPayload(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`{}`)
	}
	return append(json.RawMessage(nil), raw...)
}

// rawUpdatePayload marshals one ACP update into the raw payload stored on its
// item. The SDK union marshaller injects the sessionUpdate discriminator even
// for updates constructed directly in tests.
func rawUpdatePayload(u acpsdk.SessionUpdate) json.RawMessage {
	data, err := json.Marshal(u)
	if err != nil || len(data) == 0 || string(data) == "null" {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(data)
}

// recordUnknownUpdate stores an update variant the fold does not model as an
// ItemUnknown item with its raw payload. The first sighting of each variant
// per session is logged once with its kind so it is never silently dropped.
func (w *ACPWorkspace) recordUnknownUpdate(sessionID, variant string, u acpsdk.SessionUpdate) {
	raw := rawUpdatePayload(u)
	w.appendTurnItem(sessionID, turnitems.Unknown, "", raw)

	w.mu.Lock()
	if w.unknownLogged == nil {
		w.unknownLogged = make(map[string]bool)
	}
	key := sessionID + "\x00" + variant
	logOnce := !w.unknownLogged[key]
	w.unknownLogged[key] = true
	w.mu.Unlock()

	if logOnce {
		slog.Debug("ACP: unknown session update recorded as item",
			"sessionId", sessionID,
			"kind", string(turnitems.Unknown),
			"variant", variant,
			"payload", string(raw))
	}
}

// unknownUpdateVariant names an SDK-known update variant that this fold does
// not map to a taxonomy kind. An empty update reports "unknown".
func unknownUpdateVariant(u acpsdk.SessionUpdate) string {
	switch {
	case u.Notice != nil:
		return "notice"
	case u.PromptSuggestionsUpdate != nil:
		return "prompt_suggestions_update"
	case u.SessionMessage != nil:
		return "session_message"
	case u.SessionMessageChunk != nil:
		return "session_message_chunk"
	default:
		return "unknown"
	}
}

// resetItemStateLocked drops a session's item set and counters, for example
// before session/load replays the transcript from scratch. Callers must hold
// w.mu.
func (w *ACPWorkspace) resetItemStateLocked(sessionID string) {
	delete(w.items, sessionID)
	delete(w.itemSeq, sessionID)
	delete(w.turnSeq, sessionID)
	delete(w.replayTurnIDs, sessionID)
}

// setItemsLocked restores a cached item set and counters so later live updates
// continue the same deterministic sequence. Callers must hold w.mu.
func (w *ACPWorkspace) setItemsLocked(sessionID string, items []Item, msgs []message.Message) {
	delete(w.replayTurnIDs, sessionID)
	if len(items) == 0 {
		delete(w.items, sessionID)
	} else {
		if w.items == nil {
			w.items = make(map[string][]Item)
		}
		w.items[sessionID] = turnitems.Clone(items)
	}
	var maxSeq, maxTurn uint64
	for _, item := range items {
		if item.Seq > maxSeq {
			maxSeq = item.Seq
		}
		if ord, ok := turnitems.TurnOrdinal(item.TurnID); ok && ord > maxTurn {
			maxTurn = ord
		}
	}
	if maxSeq < uint64(len(items)) {
		maxSeq = uint64(len(items))
	}
	if w.itemSeq == nil {
		w.itemSeq = make(map[string]uint64)
	}
	if maxSeq == 0 {
		delete(w.itemSeq, sessionID)
	} else {
		w.itemSeq[sessionID] = maxSeq
	}
	var turns uint64
	for _, msg := range msgs {
		if msg.Role == message.User && msg.IsPrompt() {
			turns++
		}
	}
	if maxTurn < turns {
		maxTurn = turns
	}
	if w.turnSeq == nil {
		w.turnSeq = make(map[string]uint64)
	}
	if maxTurn == 0 {
		delete(w.turnSeq, sessionID)
	} else {
		w.turnSeq[sessionID] = maxTurn
	}
}
