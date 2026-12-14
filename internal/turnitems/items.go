// Package turnitems defines the single per-session turn-item taxonomy shared
// by the ACP workspace fold and the session transcript cache.
//
// An item is the normalized form of one ACP session/update (or a small piece
// of a persisted message when an old cache file has no items). The renderer
// still consumes message.Message: that is the persisted projection built by
// the workspace, while items give every update a stable identity and order so
// live turns and session/load replays fold into the same set.
package turnitems

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/charmbracelet/crush/internal/message"
)

// ItemKind names one member of the turn-item taxonomy. The string values are
// part of the on-disk cache schema and must stay stable.
type ItemKind string

const (
	AssistantChunk ItemKind = "assistant_chunk"
	ThoughtChunk   ItemKind = "thought_chunk"
	ToolCall       ItemKind = "tool_call"
	Plan           ItemKind = "plan"
	Compaction     ItemKind = "compaction"
	Subagent       ItemKind = "subagent"
	Usage          ItemKind = "usage"
	ConfigOption   ItemKind = "config_option"
	Commands       ItemKind = "commands"
	SessionInfo    ItemKind = "session_info"
	Unknown        ItemKind = "unknown"
)

// Item is one normalized update in a session's turn-item set.
type Item struct {
	// ID is stable across live turns and session/load replays. It is derived
	// from an ACP identifier (toolCallId, messageId, planId, sessionId) plus
	// the kind when one exists, otherwise from the deterministic per-session
	// sequence.
	ID string `json:"id"`
	// SessionID is the session the item belongs to.
	SessionID string `json:"session_id,omitempty"`
	// TurnID groups items of one prompt turn. It is empty for session-level
	// updates that arrive outside a turn.
	TurnID string `json:"turn_id,omitempty"`
	// Seq is the deterministic 1-based append order within the session.
	// Patching an item in place keeps its original Seq.
	Seq uint64 `json:"seq"`
	// Kind is the item taxonomy member.
	Kind ItemKind `json:"kind"`
	// Payload is the raw JSON of the ACP update (or, for items derived from a
	// legacy message snapshot, the raw JSON of the persisted part).
	Payload json.RawMessage `json:"payload,omitempty"`
	// CreatedAt and UpdatedAt are client wall-clock timestamps in Unix
	// seconds. They are presentation metadata, not part of identity.
	CreatedAt int64 `json:"created_at,omitempty"`
	UpdatedAt int64 `json:"updated_at,omitempty"`
}

const turnIDSeparator = ":turn:"

// MakeTurnID builds the deterministic TurnID for a session's ordinal-th turn.
func MakeTurnID(sessionID string, ordinal uint64) string {
	if sessionID == "" {
		return "turn:" + strconv.FormatUint(ordinal, 10)
	}
	return sessionID + turnIDSeparator + strconv.FormatUint(ordinal, 10)
}

// TurnOrdinal extracts the turn ordinal from a TurnID built by [MakeTurnID].
// It reports false when the ID does not carry an ordinal.
func TurnOrdinal(turnID string) (uint64, bool) {
	idx := strings.LastIndex(turnID, turnIDSeparator)
	if idx < 0 {
		return 0, false
	}
	n, err := strconv.ParseUint(turnID[idx+len(turnIDSeparator):], 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// StableID builds an identifier for an entity-shaped item (one that is
// appended once and patched in place afterwards). key is the ACP identifier
// such as toolCallId, planId, compactionId or child sessionId; an empty key
// means there is one aggregate item of that kind per session.
func StableID(sessionID string, kind ItemKind, key string) string {
	if key == "" {
		return sessionID + ":" + string(kind)
	}
	return sessionID + ":" + string(kind) + ":" + key
}

// SequenceID builds an identifier for a stream item where each update is a new
// item. key is an optional ACP identifier (for example a messageId); seq is
// the deterministic per-session append sequence.
func SequenceID(sessionID string, kind ItemKind, key string, seq uint64) string {
	n := strconv.FormatUint(seq, 10)
	if key == "" {
		return sessionID + ":" + string(kind) + ":" + n
	}
	return sessionID + ":" + string(kind) + ":" + key + ":" + n
}

// Clone copies a slice of items, including each Payload slice, so callers can
// read or persist a snapshot without sharing mutable backing arrays.
func Clone(items []Item) []Item {
	if len(items) == 0 {
		return nil
	}
	out := make([]Item, len(items))
	for i, item := range items {
		out[i] = item
		if item.Payload != nil {
			out[i].Payload = append(json.RawMessage(nil), item.Payload...)
		}
	}
	return out
}

// KeepItemsAfterTurns drops items that belong to the first droppedTurns turns,
// mirroring the cache's turn-boundary trim of the message snapshot. Items with
// no turn ordinal (session-level updates) are always kept.
func KeepItemsAfterTurns(items []Item, droppedTurns int) []Item {
	if len(items) == 0 {
		return nil
	}
	if droppedTurns <= 0 {
		return Clone(items)
	}
	limit := uint64(droppedTurns)
	out := make([]Item, 0, len(items))
	for _, item := range items {
		ord, ok := TurnOrdinal(item.TurnID)
		if ok && ord != 0 && ord <= limit {
			continue
		}
		out = append(out, item)
		if item.Payload != nil {
			out[len(out)-1].Payload = append(json.RawMessage(nil), item.Payload...)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// FromMessages derives a deterministic turn-item set from a persisted message
// transcript. It is the backward-compatibility path for cache snapshots
// written before items were stored: the messages are the truth, so the derived
// items carry the same kinds, append order and stable IDs every time they are
// derived from the same transcript.
func FromMessages(sessionID string, msgs []message.Message) []Item {
	var (
		out       []Item
		seq       uint64
		turn      uint64
		toolIdx   = make(map[string]int)
		toolState = make(map[int]*derivedTool)
	)
	nextSeq := func() uint64 {
		seq++
		return seq
	}
	appendChunk := func(kind ItemKind, msgID string, payload any) {
		raw, err := json.Marshal(payload)
		if err != nil || len(raw) == 0 {
			raw = json.RawMessage(`{}`)
		}
		n := nextSeq()
		item := Item{
			ID:        SequenceID(sessionID, kind, msgID, n),
			SessionID: sessionID,
			Seq:       n,
			Kind:      kind,
			Payload:   raw,
		}
		if turn > 0 {
			item.TurnID = MakeTurnID(sessionID, turn)
		}
		out = append(out, item)
	}
	appendTool := func(key string) int {
		if key != "" {
			if idx, ok := toolIdx[key]; ok {
				return idx
			}
		}
		n := nextSeq()
		id := StableID(sessionID, ToolCall, key)
		if key == "" {
			id = SequenceID(sessionID, ToolCall, "", n)
		}
		item := Item{
			ID:        id,
			SessionID: sessionID,
			Seq:       n,
			Kind:      ToolCall,
		}
		if turn > 0 {
			item.TurnID = MakeTurnID(sessionID, turn)
		}
		out = append(out, item)
		idx := len(out) - 1
		if key != "" {
			toolIdx[key] = idx
		}
		toolState[idx] = &derivedTool{}
		return idx
	}
	attachTool := func(idx int) {
		st := toolState[idx]
		if st == nil {
			st = &derivedTool{}
			toolState[idx] = st
		}
		payload, err := json.Marshal(struct {
			Call   *message.ToolCall   `json:"call,omitempty"`
			Result *message.ToolResult `json:"result,omitempty"`
		}{Call: st.Call, Result: st.Result})
		if err != nil || len(payload) == 0 {
			payload = json.RawMessage(`{}`)
		}
		out[idx].Payload = payload
	}

	for _, msg := range msgs {
		if msg.Role == message.User && msg.IsPrompt() {
			turn++
		}
		for _, part := range msg.Parts {
			switch p := part.(type) {
			case message.ReasoningContent:
				if p.Thinking == "" {
					continue
				}
				appendChunk(ThoughtChunk, msg.ID, p)
			case message.TextContent:
				if p.Text == "" || msg.Role != message.Assistant {
					// User/system/tool text has no item kind; the projection
					// still carries it in the cached messages.
					continue
				}
				appendChunk(AssistantChunk, msg.ID, p)
			case message.BinaryContent:
				if msg.Role != message.Assistant {
					continue
				}
				appendChunk(AssistantChunk, msg.ID, p)
			case message.ImageURLContent:
				if msg.Role != message.Assistant {
					continue
				}
				appendChunk(AssistantChunk, msg.ID, p)
			case message.ToolCall:
				idx := appendTool(p.ID)
				call := p
				toolState[idx].Call = &call
				attachTool(idx)
			case message.ToolResult:
				idx := appendTool(p.ToolCallID)
				result := p
				toolState[idx].Result = &result
				attachTool(idx)
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// derivedTool accumulates a persisted tool call and result into one tool_call
// item so legacy derivation keeps the call/result pair together.
type derivedTool struct {
	Call   *message.ToolCall
	Result *message.ToolResult
}

// Describe returns a compact debug string for an item's kind and ID.
func Describe(item Item) string {
	return fmt.Sprintf("%s:%s", item.Kind, item.ID)
}
