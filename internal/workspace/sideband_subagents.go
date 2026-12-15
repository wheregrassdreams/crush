package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/crush/internal/sideband"
)

const (
	sidebandSubagentsFeature = "subagents"
	sidebandSubagentsChannel = "subagents"

	sidebandSubagentsListMethod       = "subagents.list"
	sidebandSubagentsTranscriptMethod = "subagents.transcript"
	sidebandSubagentsPromptMethod     = "subagents.prompt"
	sidebandSubagentsInterruptMethod  = "subagents.interrupt"
	sidebandSubagentsUpdateMethod     = "subagents/update"
)

// Subagent transcript item kinds.
const (
	SubagentTranscriptUser       = "user"
	SubagentTranscriptAssistant  = "assistant"
	SubagentTranscriptToolCall   = "tool_call"
	SubagentTranscriptToolResult = "tool_result"
	SubagentTranscriptInfo       = "info"
)

// SubagentTranscriptItem is one displayable entry in a child transcript,
// folded from the durable DSH session events returned by
// subagents.transcript.
type SubagentTranscriptItem struct {
	Kind      string
	Seq       int64
	Time      time.Time
	Title     string
	ToolName  string
	CallID    string
	Text      string
	Arguments string
	IsError   bool
}

// SubagentTranscript is one paginated read of a child session transcript.
type SubagentTranscript struct {
	SessionID       string
	ParentSessionID string
	Cursor          int64
	HasMore         bool
	Live            bool
	HeaderCwd       string
	Items           []SubagentTranscriptItem
}

// SubagentTranscriptHost is the optional capability a workspace implements
// when child transcripts can be read through the sideband subagents feature.
// It is separate from [SubagentHost] so existing ACP-only hosts keep working.
type SubagentTranscriptHost interface {
	// ReadSubagentTranscript reads the child transcript through
	// subagents.transcript. afterSeq is an exclusive lower bound; pass 0 for
	// the full transcript.
	ReadSubagentTranscript(ctx context.Context, parentSessionID, childSessionID string, afterSeq int64) (SubagentTranscript, error)
}

// SubagentControlHost is the optional capability a workspace implements when
// sideband subagents accept prompts or interrupts.
type SubagentControlHost interface {
	// PromptSubagent queues or steers a text prompt into a child session.
	PromptSubagent(ctx context.Context, childSessionID, text, delivery string) (string, error)
	// InterruptSubagent requests interruption of a child's active turn.
	InterruptSubagent(ctx context.Context, childSessionID string) error
}

type sidebandSubagentCapabilities struct {
	Prompt     bool `json:"prompt"`
	Interrupt  bool `json:"interrupt"`
	Cancel     bool `json:"cancel"`
	Transcript bool `json:"transcript"`
}

type sidebandSubagentPayload struct {
	Kind            string                        `json:"kind"`
	ID              string                        `json:"id"`
	SessionID       string                        `json:"sessionId"`
	ChildSessionID  string                        `json:"childSessionId"`
	ParentID        string                        `json:"parentId"`
	ParentSessionID string                        `json:"parentSessionId"`
	RootSessionID   string                        `json:"rootSessionId"`
	Title           *string                       `json:"title"`
	Label           *string                       `json:"label"`
	Name            *string                       `json:"name"`
	Path            *string                       `json:"path"`
	Description     *string                       `json:"description"`
	State           string                        `json:"state"`
	Cwd             *string                       `json:"cwd"`
	Capabilities    *sidebandSubagentCapabilities `json:"capabilities"`
	StopReason      string                        `json:"stopReason"`
	Mode            string                        `json:"mode"`
	Provider        string                        `json:"provider"`
	UpdatedAt       int64                         `json:"updatedAt"`
	Seq             *int64                        `json:"seq"`
	Depth           int                           `json:"depth"`
}

func (p sidebandSubagentPayload) childID() string {
	for _, id := range []string{p.ChildSessionID, p.SessionID, p.ID} {
		if id != "" {
			return id
		}
	}
	return ""
}

func (p sidebandSubagentPayload) parentID() string {
	for _, id := range []string{p.ParentSessionID, p.ParentID, p.RootSessionID} {
		if id != "" {
			return id
		}
	}
	return ""
}

type sidebandSubagentRecord struct {
	subagent          Subagent
	parentSessionID   string
	rootSessionID     string
	capabilitiesKnown bool
}

type sidebandSubagentListResult struct {
	SessionID       string                    `json:"sessionId"`
	ParentSessionID string                    `json:"parentSessionId"`
	Entries         []sidebandSubagentPayload `json:"entries"`
}

// SidebandSubagentsAvailable reports whether the active sideband connection
// negotiated the subagents feature and subscribed to its channel.
func (w *ACPWorkspace) SidebandSubagentsAvailable() bool {
	return w.SidebandFeatureAvailable(sidebandSubagentsFeature)
}

func (w *ACPWorkspace) sidebandSubagentClient() *sideband.Client {
	w.sideband.mu.Lock()
	client := w.sideband.client
	w.sideband.mu.Unlock()
	if client == nil || !sidebandClientFeatureAvailable(client, sidebandSubagentsFeature) {
		return nil
	}
	return client
}

func (w *ACPWorkspace) sidebandSubagentsUnavailableErr() error {
	if !w.SidebandSubagentsAvailable() {
		return fmt.Errorf("%w: %s", sideband.ErrFeatureUnavailable, sidebandSubagentsFeature)
	}
	return sideband.ErrDisconnected
}

func subagentStateFromSideband(state string) SubagentState {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case string(SubagentWorking):
		return SubagentWorking
	case string(SubagentIdle):
		return SubagentIdle
	case string(SubagentNeedsAction), "needs-action":
		return SubagentNeedsAction
	default:
		return SubagentUnknown
	}
}

func sidebandSubagentSeqForChildLocked(w *ACPWorkspace, childID string) uint64 {
	for _, track := range w.subagents {
		if entry, ok := track[childID]; ok && entry.Seq != 0 {
			return entry.Seq
		}
	}
	for _, rec := range w.sidebandSubagents {
		if rec.subagent.Seq > w.subagentSeq {
			w.subagentSeq = rec.subagent.Seq
		}
	}
	w.subagentSeq++
	return w.subagentSeq
}

func (w *ACPWorkspace) addSidebandSubagentMembershipLocked(parentID, childID string) {
	if parentID == "" || childID == "" {
		return
	}
	if w.sidebandSubagentParents == nil {
		w.sidebandSubagentParents = make(map[string]map[string]bool)
	}
	members := w.sidebandSubagentParents[parentID]
	if members == nil {
		members = make(map[string]bool)
		w.sidebandSubagentParents[parentID] = members
	}
	members[childID] = true
}

func (w *ACPWorkspace) sidebandSubagentReferencedLocked(childID string) bool {
	for _, members := range w.sidebandSubagentParents {
		if members[childID] {
			return true
		}
	}
	return false
}

func sidebandSubagentPayloadDescription(p sidebandSubagentPayload) string {
	if p.Description != nil {
		return *p.Description
	}
	for _, candidate := range []*string{p.Label, p.Title, p.Name} {
		if candidate != nil && strings.TrimSpace(*candidate) != "" {
			return *candidate
		}
	}
	return ""
}

// applySidebandSubagentPayloadLocked folds one update or list entry into the
// sideband child record and returns the direct parent session ID. Callers
// hold w.mu.
func (w *ACPWorkspace) applySidebandSubagentPayloadLocked(payload sidebandSubagentPayload, fallbackParent string, now time.Time) string {
	childID := payload.childID()
	if childID == "" {
		return ""
	}
	if w.sidebandSubagents == nil {
		w.sidebandSubagents = make(map[string]*sidebandSubagentRecord)
	}
	rec := w.sidebandSubagents[childID]
	if rec == nil {
		seq := sidebandSubagentSeqForChildLocked(w, childID)
		rec = &sidebandSubagentRecord{
			subagent: Subagent{
				SessionID:  childID,
				State:      SubagentUnknown,
				StateSince: now,
				UpdatedAt:  now,
				Seq:        seq,
			},
		}
		w.sidebandSubagents[childID] = rec
	}

	parentID := payload.parentID()
	if parentID == "" {
		parentID = fallbackParent
	}
	if parentID == "" {
		parentID = rec.parentSessionID
	}
	if parentID != "" {
		rec.parentSessionID = parentID
		w.addSidebandSubagentMembershipLocked(parentID, childID)
	}
	if payload.RootSessionID != "" {
		rec.rootSessionID = payload.RootSessionID
	} else if rec.rootSessionID == "" {
		rec.rootSessionID = rec.parentSessionID
	}

	if payload.Title != nil {
		rec.subagent.Title = *payload.Title
	}
	if desc := sidebandSubagentPayloadDescription(payload); desc != "" {
		rec.subagent.Description = desc
	} else if payload.Description != nil {
		rec.subagent.Description = ""
	}
	if payload.Cwd != nil {
		rec.subagent.Cwd = *payload.Cwd
	}
	if payload.Capabilities != nil {
		rec.subagent.CanPrompt = payload.Capabilities.Prompt
		rec.subagent.CanInterrupt = payload.Capabilities.Interrupt
		rec.subagent.CanCancel = payload.Capabilities.Cancel
		rec.subagent.CanReadTranscript = payload.Capabilities.Transcript
		rec.capabilitiesKnown = true
	}
	state := SubagentUnknown
	switch {
	case strings.TrimSpace(payload.State) != "":
		state = subagentStateFromSideband(payload.State)
	case payload.Kind == "started":
		state = SubagentWorking
	case payload.Kind == "ended":
		if strings.EqualFold(payload.StopReason, "error") {
			state = SubagentNeedsAction
		} else {
			state = SubagentIdle
		}
	}
	if strings.TrimSpace(payload.State) != "" || payload.Kind == "started" || payload.Kind == "ended" {
		if state != rec.subagent.State {
			rec.subagent.StateSince = now
		}
		rec.subagent.State = state
	}
	rec.subagent.UpdatedAt = now
	return rec.parentSessionID
}

// handleSidebandSubagentUpdate processes one subagents/update notification on
// the sideband read loop.
func (w *ACPWorkspace) handleSidebandSubagentUpdate(params json.RawMessage) {
	var payload sidebandSubagentPayload
	if err := json.Unmarshal(params, &payload); err != nil {
		slog.Debug("Sideband: ignoring malformed subagents/update notification", "error", err)
		return
	}
	if payload.childID() == "" {
		return
	}
	now := time.Now()
	w.mu.Lock()
	parentID := w.applySidebandSubagentPayloadLocked(payload, "", now)
	w.mu.Unlock()
	if parentID != "" {
		w.emit(SubagentsUpdate{SessionID: parentID})
	}
}

// refreshSidebandSubagents fetches subagents.list for one parent and folds
// the resulting entries into the sideband subagent cache.
func (w *ACPWorkspace) refreshSidebandSubagents(sessionID string) {
	if sessionID == "" {
		return
	}
	client := w.sidebandSubagentClient()
	if client == nil {
		return
	}
	w.mu.Lock()
	if w.sidebandSubagentGen == nil {
		w.sidebandSubagentGen = make(map[string]uint64)
	}
	w.sidebandSubagentGen[sessionID]++
	gen := w.sidebandSubagentGen[sessionID]
	w.mu.Unlock()

	ctx := w.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	var res sidebandSubagentListResult
	if err := client.Call(ctx, sidebandSubagentsListMethod, map[string]any{"parentSessionId": sessionID}, &res); err != nil {
		if !isSidebandBenignError(err) {
			slog.Debug("Sideband subagents.list failed", "sessionId", sessionID, "error", err)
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
	current := w.sidebandSubagentGen[sessionID]
	w.mu.Unlock()
	if current != gen {
		return
	}
	w.applySidebandSubagentList(sessionID, res)
}

func (w *ACPWorkspace) applySidebandSubagentList(sessionID string, res sidebandSubagentListResult) {
	now := time.Now()
	w.mu.Lock()
	for _, entry := range res.Entries {
		if strings.EqualFold(entry.Kind, "diagnostic") {
			continue
		}
		childID := entry.childID()
		if childID == "" {
			continue
		}
		w.applySidebandSubagentPayloadLocked(entry, sessionID, now)
		w.addSidebandSubagentMembershipLocked(sessionID, childID)
	}
	w.mu.Unlock()
	if sessionID != "" {
		w.emit(SubagentsUpdate{SessionID: sessionID})
	}
}

// requestSidebandSubagentsRefresh refreshes one loaded session's child list
// off the caller goroutine when sideband subagents are available.
func (w *ACPWorkspace) requestSidebandSubagentsRefresh(sessionID string) {
	if sessionID == "" {
		return
	}
	w.mu.Lock()
	loaded := w.loaded[sessionID]
	w.mu.Unlock()
	if !loaded || w.sidebandSubagentClient() == nil {
		return
	}
	go w.refreshSidebandSubagents(sessionID)
}

// refreshLoadedSidebandSubagents refreshes every loaded session on connect
// and reconnect so the sidebar catches up without a fresh session switch.
func (w *ACPWorkspace) refreshLoadedSidebandSubagents() {
	if w.sidebandSubagentClient() == nil {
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
		w.refreshSidebandSubagents(id)
	}
}

// clearSidebandSubagents drops sideband child rows and announces the change
// so the UI hides stale rows after a disconnect.
func (w *ACPWorkspace) clearSidebandSubagents() {
	w.mu.Lock()
	had := len(w.sidebandSubagents) > 0 || len(w.sidebandSubagentParents) > 0
	affected := make(map[string]bool)
	for parentID := range w.sidebandSubagentParents {
		affected[parentID] = true
	}
	for _, rec := range w.sidebandSubagents {
		if rec.parentSessionID != "" {
			affected[rec.parentSessionID] = true
		}
	}
	for id := range w.sidebandSubagentGen {
		w.sidebandSubagentGen[id]++
	}
	w.sidebandSubagents = nil
	w.sidebandSubagentParents = nil
	w.mu.Unlock()
	if !had {
		return
	}
	for id := range affected {
		if id != "" {
			w.emit(SubagentsUpdate{SessionID: id})
		}
	}
}

// forgetSidebandSubagents cleans up sideband child state for a deleted
// session, whether it was a parent or a child.
func (w *ACPWorkspace) forgetSidebandSubagents(sessionID string) {
	if sessionID == "" {
		return
	}
	w.mu.Lock()
	if w.sidebandSubagentGen == nil {
		w.sidebandSubagentGen = make(map[string]uint64)
	}
	w.sidebandSubagentGen[sessionID]++
	affected := map[string]bool{sessionID: true}
	delete(w.sidebandSubagentParents, sessionID)
	for parentID, members := range w.sidebandSubagentParents {
		if members[sessionID] {
			delete(members, sessionID)
			affected[parentID] = true
		}
	}
	for childID, rec := range w.sidebandSubagents {
		if childID == sessionID {
			delete(w.sidebandSubagents, childID)
			continue
		}
		if !w.sidebandSubagentReferencedLocked(childID) {
			delete(w.sidebandSubagents, childID)
			if rec.parentSessionID != "" {
				affected[rec.parentSessionID] = true
			}
		}
	}
	w.mu.Unlock()
	for id := range affected {
		if id != "" {
			w.emit(SubagentsUpdate{SessionID: id})
		}
	}
}

type sidebandSubagentTranscriptResult struct {
	SessionID string                    `json:"sessionId"`
	Header    *sidebandTranscriptHeader `json:"header"`
	Cursor    int64                     `json:"cursor"`
	Events    []sideband.SessionEvent   `json:"events"`
	HasMore   bool                      `json:"hasMore"`
	Live      bool                      `json:"live"`
}

type sidebandTranscriptHeader struct {
	ID  string `json:"id"`
	Cwd string `json:"cwd"`
}

// ReadSubagentTranscript reads a child transcript through
// subagents.transcript. It implements [SubagentTranscriptHost].
func (w *ACPWorkspace) ReadSubagentTranscript(ctx context.Context, parentSessionID, childSessionID string, afterSeq int64) (SubagentTranscript, error) {
	if strings.TrimSpace(childSessionID) == "" {
		return SubagentTranscript{}, fmt.Errorf("sideband: child session id is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	client := w.sidebandSubagentClient()
	if client == nil {
		return SubagentTranscript{}, w.sidebandSubagentsUnavailableErr()
	}
	params := map[string]any{
		"childSessionId": childSessionID,
		"view":           "log",
	}
	if parentSessionID != "" {
		params["parentSessionId"] = parentSessionID
	}
	if afterSeq > 0 {
		params["afterSeq"] = afterSeq
	}
	var result sidebandSubagentTranscriptResult
	if err := client.Call(ctx, sidebandSubagentsTranscriptMethod, params, &result); err != nil {
		return SubagentTranscript{}, err
	}
	transcript := SubagentTranscript{
		SessionID:       childSessionID,
		ParentSessionID: parentSessionID,
		Cursor:          result.Cursor,
		HasMore:         result.HasMore,
		Live:            result.Live,
	}
	if result.SessionID != "" {
		transcript.SessionID = result.SessionID
	}
	if result.Header != nil {
		transcript.HeaderCwd = result.Header.Cwd
	}
	transcript.Items = sidebandTranscriptItems(result.Events)
	return transcript, nil
}

// PromptSubagent sends a text prompt to a child session through
// subagents.prompt. It implements [SubagentControlHost].
func (w *ACPWorkspace) PromptSubagent(ctx context.Context, childSessionID, text, delivery string) (string, error) {
	if strings.TrimSpace(childSessionID) == "" {
		return "", fmt.Errorf("sideband: child session id is required")
	}
	if strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("sideband: prompt text is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(delivery) == "" {
		delivery = "queue"
	}
	client := w.sidebandSubagentClient()
	if client == nil {
		return "", w.sidebandSubagentsUnavailableErr()
	}
	params := map[string]any{
		"childSessionId": childSessionID,
		"delivery":       delivery,
		"content": []map[string]any{
			{"type": "text", "text": text},
		},
	}
	var result struct {
		MessageID string `json:"messageId"`
	}
	if err := client.Call(ctx, sidebandSubagentsPromptMethod, params, &result); err != nil {
		return "", err
	}
	return result.MessageID, nil
}

// InterruptSubagent requests interruption of a child's active turn through
// subagents.interrupt. It implements [SubagentControlHost].
func (w *ACPWorkspace) InterruptSubagent(ctx context.Context, childSessionID string) error {
	if strings.TrimSpace(childSessionID) == "" {
		return fmt.Errorf("sideband: child session id is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	client := w.sidebandSubagentClient()
	if client == nil {
		return w.sidebandSubagentsUnavailableErr()
	}
	var result struct {
		Accepted bool `json:"accepted"`
	}
	if err := client.Call(ctx, sidebandSubagentsInterruptMethod, map[string]any{"childSessionId": childSessionID}, &result); err != nil {
		return err
	}
	if !result.Accepted {
		return fmt.Errorf("sideband: subagents.interrupt was not accepted")
	}
	return nil
}

func sidebandTranscriptItems(events []sideband.SessionEvent) []SubagentTranscriptItem {
	sorted := append([]sideband.SessionEvent(nil), events...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Seq < sorted[j].Seq })
	toolNames := make(map[string]string)
	var items []SubagentTranscriptItem
	for _, event := range sorted {
		at := time.Time{}
		if event.Time > 0 {
			at = time.UnixMilli(event.Time)
		}
		switch event.Type {
		case "user/message":
			if !sidebandSubagentUserMessageFacing(event.Data) {
				continue
			}
			text := sidebandTranscriptMessageText(event.Data)
			if strings.TrimSpace(text) == "" {
				continue
			}
			items = append(items, SubagentTranscriptItem{
				Kind:  SubagentTranscriptUser,
				Seq:   event.Seq,
				Time:  at,
				Title: "User",
				Text:  text,
			})
		case "assistant/message":
			text := sidebandTranscriptMessageText(event.Data)
			if strings.TrimSpace(text) == "" {
				continue
			}
			items = append(items, SubagentTranscriptItem{
				Kind:  SubagentTranscriptAssistant,
				Seq:   event.Seq,
				Time:  at,
				Title: "Subagent",
				Text:  text,
			})
		case "tool/call":
			var data struct {
				CallID    string          `json:"callId"`
				ID        string          `json:"id"`
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
				Args      json.RawMessage `json:"args"`
			}
			if err := json.Unmarshal(event.Data, &data); err != nil {
				continue
			}
			callID := firstNonEmpty(data.CallID, data.ID)
			args := data.Arguments
			if len(args) == 0 {
				args = data.Args
			}
			argText := sidebandCompactJSON(args)
			if callID != "" && data.Name != "" {
				toolNames[callID] = data.Name
			}
			title := "Tool call"
			if data.Name != "" {
				title += ": " + data.Name
			}
			items = append(items, SubagentTranscriptItem{
				Kind:      SubagentTranscriptToolCall,
				Seq:       event.Seq,
				Time:      at,
				Title:     title,
				ToolName:  data.Name,
				CallID:    callID,
				Arguments: argText,
				Text:      argText,
			})
		case "tool/result":
			text, callID, name, isError := sidebandTranscriptToolResult(event.Data)
			if callID == "" {
				name = ""
			}
			if name == "" && callID != "" {
				name = toolNames[callID]
			}
			title := "Tool result"
			if name != "" {
				title += ": " + name
			}
			if isError {
				title += " (error)"
			}
			items = append(items, SubagentTranscriptItem{
				Kind:     SubagentTranscriptToolResult,
				Seq:      event.Seq,
				Time:     at,
				Title:    title,
				ToolName: name,
				CallID:   callID,
				Text:     text,
				IsError:  isError,
			})
		case "compaction/summary":
			var data struct {
				Summary json.RawMessage `json:"summary"`
			}
			if err := json.Unmarshal(event.Data, &data); err != nil {
				continue
			}
			text := sidebandTranscriptContentText(data.Summary)
			if strings.TrimSpace(text) == "" {
				continue
			}
			items = append(items, SubagentTranscriptItem{
				Kind:  SubagentTranscriptInfo,
				Seq:   event.Seq,
				Time:  at,
				Title: "Compaction summary",
				Text:  text,
			})
		}
	}
	return items
}

// sidebandSubagentUserMessageFacing reports whether a child transcript
// user/message event is user-facing. DSH stores injected runtime context and
// notices as role=user messages too; they must stay hidden from the viewer.
func sidebandSubagentUserMessageFacing(raw json.RawMessage) bool {
	var data struct {
		Source *struct {
			Kind string `json:"kind"`
		} `json:"source"`
		Message *struct {
			Source *struct {
				Kind string `json:"kind"`
			} `json:"source"`
		} `json:"message"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return false
	}
	if data.Message != nil && data.Message.Source != nil {
		return sidebandUserSourceFacing(data.Message.Source.Kind)
	}
	if data.Source != nil {
		return sidebandUserSourceFacing(data.Source.Kind)
	}
	return false
}

func sidebandTranscriptMessageText(raw json.RawMessage) string {
	var data struct {
		Message *struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return ""
	}
	content := data.Content
	if data.Message != nil && len(data.Message.Content) > 0 {
		content = data.Message.Content
	}
	return sidebandTranscriptContentText(content)
}

func sidebandTranscriptToolResult(raw json.RawMessage) (text, callID, name string, isError bool) {
	var data struct {
		CallID  string          `json:"callId"`
		ID      string          `json:"id"`
		Name    string          `json:"name"`
		Error   string          `json:"error"`
		Content json.RawMessage `json:"content"`
		Message *struct {
			Content json.RawMessage `json:"content"`
			IsError bool            `json:"isError"`
			Source  *struct {
				CallID string `json:"callId"`
			} `json:"source"`
		} `json:"message"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", "", "", false
	}
	content := data.Content
	callID = firstNonEmpty(data.CallID, data.ID)
	name = data.Name
	if data.Message != nil {
		if len(data.Message.Content) > 0 {
			content = data.Message.Content
		}
		if data.Message.Source != nil {
			callID = firstNonEmpty(data.Message.Source.CallID, callID)
		}
		isError = data.Message.IsError
	}
	text = sidebandTranscriptContentText(content)
	if data.Error != "" {
		isError = true
		if text == "" {
			text = data.Error
		} else {
			text += "\n" + data.Error
		}
	}
	return text, callID, name, isError
}

func sidebandTranscriptContentText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	var blocks []json.RawMessage
	if err := json.Unmarshal(raw, &blocks); err != nil {
		var single struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &single) == nil {
			return single.Text
		}
		return ""
	}
	var parts []string
	for _, rawBlock := range blocks {
		var block struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(rawBlock, &block); err != nil {
			continue
		}
		switch strings.ToLower(block.Type) {
		case "text", "reasoning", "thinking":
			if block.Text != "" {
				parts = append(parts, block.Text)
			}
		case "image", "image_url", "attachment":
			parts = append(parts, "[image]")
		}
	}
	return strings.Join(parts, "\n")
}

func sidebandCompactJSON(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err == nil {
		if s, ok := v.(string); ok {
			return s
		}
		if b, err := json.Marshal(v); err == nil {
			return string(b)
		}
	}
	return strings.TrimSpace(string(raw))
}

func isSidebandBenignError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, sideband.ErrClosed) ||
		errors.Is(err, sideband.ErrDisconnected) || errors.Is(err, sideband.ErrFeatureUnavailable)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
