package workspace

import (
	"sort"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
)

// SubagentState is the foreground activity the agent last reported for a
// child session.
type SubagentState string

const (
	// SubagentWorking means the child is running a turn.
	SubagentWorking SubagentState = "working"
	// SubagentIdle means the child is ready for another prompt.
	SubagentIdle SubagentState = "idle"
	// SubagentNeedsAction means the child is blocked on a user decision.
	SubagentNeedsAction SubagentState = "needs_action"
	// SubagentUnknown means no confirmed activity is known, either because
	// the agent sent null or a state this frontend does not model.
	SubagentUnknown SubagentState = "unknown"
)

// Subagent is one child session an agent announced through
// session/update → subagent_update. The agent sends no timestamps, so the
// elapsed time a row shows is the client's own wall clock at fold time.
type Subagent struct {
	// SessionID is the child's session id, always present.
	SessionID string
	// Title is the parent's display title for the child.
	Title string
	// Description is the parent's description of the child's role.
	Description string
	// Cwd is the child's working directory, when reported.
	Cwd string
	// State is the last foreground activity reported.
	State SubagentState
	// CanCancel reports whether the agent lets the client cancel the child.
	CanCancel bool
	// CanPrompt reports whether the sideband allows sending a prompt to the
	// child. ACP subagents leave this false.
	CanPrompt bool
	// CanInterrupt reports whether the sideband lets the client interrupt
	// the child. ACP subagents leave this false.
	CanInterrupt bool
	// CanReadTranscript reports whether the child transcript can be read
	// through the sideband subagents.transcript method.
	CanReadTranscript bool
	// StateSince is when State last changed, in client wall-clock time.
	StateSince time.Time
	// UpdatedAt is when any field last changed.
	UpdatedAt time.Time
	// Seq is the order the child was first announced in. The sidebar sorts
	// by it so rows keep a stable position as updates arrive.
	Seq uint64
}

// SubagentHost is the optional capability a workspace implements when it can
// report the child sessions an agent announced. A frontend type-asserts for
// it and hides the section when the workspace cannot answer.
//
// The list is session-scoped and in memory: session/load replays no subagent
// history, so a resumed session honestly starts empty.
type SubagentHost interface {
	Subagents(sessionID string) []Subagent
}

// SubagentsUpdate announces that a session's subagent set or state changed.
// The UI refreshes the current session from the SubagentHost capability
// instead of carrying a second copy of the data.
type SubagentsUpdate struct {
	SessionID string
}

// applySubagentUpdate folds one subagent_update into the parent session's
// child map. Every field is an ACP Patch: unset leaves the stored value,
// null clears it, and a set value replaces it.
func (w *ACPWorkspace) applySubagentUpdate(sessionID string, update *acpsdk.SessionSubagentUpdate, emit bool) {
	if sessionID == "" || update == nil || update.SessionId == "" {
		return
	}
	childID := string(update.SessionId)
	now := time.Now()

	w.mu.Lock()
	if w.subagents == nil {
		w.subagents = make(map[string]map[string]Subagent)
	}
	track := w.subagents[sessionID]
	if track == nil {
		track = make(map[string]Subagent)
		w.subagents[sessionID] = track
	}
	entry, known := track[childID]
	if !known {
		seq := uint64(0)
		if rec := w.sidebandSubagents[childID]; rec != nil {
			seq = rec.subagent.Seq
		}
		if seq == 0 {
			w.subagentSeq++
			seq = w.subagentSeq
		}
		entry = Subagent{
			SessionID:  childID,
			State:      SubagentUnknown,
			StateSince: now,
			Seq:        seq,
		}
	}

	if value, set := update.Title.Value(); set {
		entry.Title = value
	} else if update.Title.IsNull() {
		entry.Title = ""
	}
	if value, set := update.Description.Value(); set {
		entry.Description = value
	} else if update.Description.IsNull() {
		entry.Description = ""
	}
	if value, set := update.Cwd.Value(); set {
		entry.Cwd = value
	} else if update.Cwd.IsNull() {
		entry.Cwd = ""
	}
	if value, set := update.Capabilities.Value(); set {
		entry.CanCancel = value.Cancel != nil
	} else if update.Capabilities.IsNull() {
		entry.CanCancel = false
	}
	// An unset state leaves the activity as it is; null clears it without
	// asserting idle.
	if !update.State.IsUnset() {
		if value, set := update.State.Value(); set {
			state := subagentStateFromACP(&value)
			if state != entry.State {
				entry.StateSince = now
			}
			entry.State = state
		} else {
			if entry.State != SubagentUnknown {
				entry.StateSince = now
			}
			entry.State = SubagentUnknown
		}
	}

	entry.UpdatedAt = now
	track[childID] = entry
	w.mu.Unlock()

	if emit {
		w.emit(SubagentsUpdate{SessionID: sessionID})
	}
}

// subagentStateFromACP classifies the protocol's state union into the four
// row styles the sidebar has.
func subagentStateFromACP(state *acpsdk.StateUpdate) SubagentState {
	switch {
	case state == nil:
		return SubagentUnknown
	case state.Running != nil:
		return SubagentWorking
	case state.Idle != nil:
		return SubagentIdle
	case state.RequiresAction != nil:
		return SubagentNeedsAction
	default:
		// Unknown and Other carry no activity this frontend can render.
		return SubagentUnknown
	}
}

// Subagents returns the child sessions announced for a parent, in first-seen
// order, merging ACP subagent updates with sideband subagents.list/update
// state. It implements SubagentHost.
func (w *ACPWorkspace) Subagents(sessionID string) []Subagent {
	if sessionID == "" {
		return nil
	}
	w.mu.Lock()
	merged := make(map[string]Subagent, len(w.subagents[sessionID]))
	for id, entry := range w.subagents[sessionID] {
		merged[id] = entry
	}
	for childID := range w.sidebandSubagentParents[sessionID] {
		rec := w.sidebandSubagents[childID]
		if rec == nil {
			continue
		}
		sidebandEntry := rec.subagent
		if sidebandEntry.SessionID == "" {
			sidebandEntry.SessionID = childID
		}
		if existing, ok := merged[childID]; ok {
			merged[childID] = mergeSubagent(existing, sidebandEntry, rec.capabilitiesKnown)
		} else {
			merged[childID] = sidebandEntry
		}
	}
	out := make([]Subagent, 0, len(merged))
	for _, entry := range merged {
		out = append(out, entry)
	}
	w.mu.Unlock()

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Seq != out[j].Seq {
			return out[i].Seq < out[j].Seq
		}
		return out[i].SessionID < out[j].SessionID
	})
	return out
}

// mergeSubagent combines an ACP subagent record with sideband metadata.
// Sideband fields win when reported; the ACP first-seen Seq is kept so rows do
// not reorder when the two sources overlap.
func mergeSubagent(acpEntry, sidebandEntry Subagent, capabilitiesKnown bool) Subagent {
	out := acpEntry
	if sidebandEntry.Title != "" {
		out.Title = sidebandEntry.Title
	}
	if sidebandEntry.Description != "" {
		out.Description = sidebandEntry.Description
	}
	if sidebandEntry.Cwd != "" {
		out.Cwd = sidebandEntry.Cwd
	}
	if sidebandEntry.State != SubagentUnknown || acpEntry.State == SubagentUnknown {
		if sidebandEntry.State != out.State {
			out.StateSince = sidebandEntry.StateSince
		}
		out.State = sidebandEntry.State
	}
	if capabilitiesKnown {
		out.CanCancel = sidebandEntry.CanCancel
		out.CanPrompt = sidebandEntry.CanPrompt
		out.CanInterrupt = sidebandEntry.CanInterrupt
		out.CanReadTranscript = sidebandEntry.CanReadTranscript
	}
	if sidebandEntry.UpdatedAt.After(out.UpdatedAt) {
		out.UpdatedAt = sidebandEntry.UpdatedAt
	}
	if out.Seq == 0 {
		out.Seq = sidebandEntry.Seq
	}
	return out
}
