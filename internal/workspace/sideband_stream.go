package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/crush/internal/capability"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/sideband"
)

const (
	sidebandInitialBackoff = 100 * time.Millisecond
	sidebandMaxBackoff     = 2 * time.Second
)

// sidebandRuntime owns the optional sideband connection lifecycle. The
// connection runs in its own goroutine so a missing or slow sideband never
// blocks workspace startup or ACP update handling.
type sidebandRuntime struct {
	mu                 sync.Mutex
	client             *sideband.Client
	started            bool
	sessionsRefreshing bool
	wg                 sync.WaitGroup
}

type sidebandCategory string

const (
	sidebandText      sidebandCategory = "text"
	sidebandReasoning sidebandCategory = "reasoning"
)

// sidebandSessionState tracks live attempts and sideband drafts for one
// session. Drafts remain queued after a committed end frame until an ACP
// committed chunk reconciles them; abandoned/retried/disconnected drafts are
// removed from the rendered transcript so ACP committed data can fill it.
type sidebandSessionState struct {
	current  *sidebandAttempt
	attempts map[string]*sidebandAttempt
	pending  map[sidebandCategory][]*sidebandDraft
}

type sidebandAttempt struct {
	attemptID string
	revision  int
	turn      int
	step      int
	nextIndex int
	desynced  bool
	committed map[sidebandCategory]bool
	drafts    map[sidebandCategory]*sidebandDraft
}

// sidebandDraft is the text one sideband attempt contributed to a rendered
// assistant message. Its content is a contiguous suffix/last occurrence in
// the matching reasoning or text part of messageID.
type sidebandDraft struct {
	attemptID string
	category  sidebandCategory
	messageID string
	content   string
	consumed  bool
	attempt   *sidebandAttempt
}

// SidebandActive reports whether an authenticated sideband subscription is
// currently connected.
func (w *ACPWorkspace) SidebandActive() bool {
	w.sideband.mu.Lock()
	defer w.sideband.mu.Unlock()
	return w.sideband.client != nil
}

// startSideband starts the asynchronous optional sideband connection loop.
func (w *ACPWorkspace) startSideband() {
	if w.ctx == nil {
		return
	}
	w.sideband.mu.Lock()
	if w.sideband.started {
		w.sideband.mu.Unlock()
		return
	}
	w.sideband.started = true
	w.sideband.wg.Add(1)
	w.sideband.mu.Unlock()
	go w.runSideband()
}

// shutdownSideband stops the sideband loop and closes any live connection.
// Callers cancel w.ctx first so the loop exits promptly.
func (w *ACPWorkspace) shutdownSideband() {
	w.cancelAllSidebandQuestions("sideband closed")
	w.sideband.mu.Lock()
	c := w.sideband.client
	w.sideband.client = nil
	started := w.sideband.started
	w.sideband.mu.Unlock()
	w.clearSidebandJobs()
	w.clearSidebandQueue()
	w.clearSidebandGoals()
	w.clearSidebandSubagents()
	w.clearSidebandCompaction()
	w.clearSidebandPlan()
	if c != nil {
		_ = c.Close()
	}
	if started {
		w.sideband.wg.Wait()
	}
}

func (w *ACPWorkspace) runSideband() {
	defer w.sideband.wg.Done()
	ctx := w.ctx
	if ctx == nil {
		return
	}
	backoff := sidebandInitialBackoff
	missingLogged := false
	for {
		if ctx.Err() != nil {
			return
		}
		client, err := connectSidebandWithFallback(ctx, w)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, sideband.ErrNotConfigured) {
				if !missingLogged {
					// Sideband is optional: absence is a debug detail,
					// never a warning or user-facing error.
					slog.Debug("Sideband not available", "error", err)
					missingLogged = true
				}
			} else {
				slog.Debug("Sideband connection failed", "error", err)
			}
			if !sidebandSleep(ctx, backoff) {
				return
			}
			backoff = sidebandNextBackoff(backoff)
			continue
		}
		missingLogged = false
		backoff = sidebandInitialBackoff
		w.attachSideband(client)
		slog.Debug("Sideband connected",
			"transport", client.Endpoint().Network,
			"source", client.Endpoint().Source)

		select {
		case <-ctx.Done():
			w.detachSideband(client, "sideband closed")
			_ = client.Close()
			return
		case <-client.Done():
			reason := "sideband disconnected"
			if err := client.Err(); err != nil {
				reason += ": " + err.Error()
				slog.Debug("Sideband disconnected", "error", err)
			}
			w.detachSideband(client, reason)
			_ = client.Close()
			if !sidebandSleep(ctx, backoff) {
				return
			}
			backoff = sidebandNextBackoff(backoff)
		}
	}
}

// connectSidebandWithFallback connects with the optional feature channels and,
// when an older server rejects unknown channels, retries with the supported
// subset so core streaming and session events keep working.
func connectSidebandWithFallback(ctx context.Context, w *ACPWorkspace) (*sideband.Client, error) {
	channels := []string{
		"stream",
		"session",
		sidebandCommandsChannel,
		sidebandUserQuestionsChannel,
		sidebandPermissionsChannel,
		sidebandJobsChannel,
		sidebandGoalsChannel,
		sidebandSubagentsChannel,
		sidebandCompactionChannel,
		sidebandSessionsChannel,
		sidebandQueueChannel,
		sidebandPlanChannel,
	}
	for {
		opts := sideband.Options{
			ClientName:     "crush",
			ClientVersion:  "acp-frontend",
			RequestTimeout: w.sidebandRequestTimeout,
			RequestedFeatures: []string{
				"streaming",
				"session-events",
				sidebandCommandsFeature,
				sidebandUserQuestionsFeature,
				sidebandPermissionsFeature,
				sidebandJobsFeature,
				sidebandGoalsFeature,
				sidebandSubagentsFeature,
				sidebandCompactionFeature,
				sidebandSessionsFeature,
				sidebandQueueFeature,
				sidebandPlanFeature,
				sidebandRecapFeature,
				sidebandBtwFeature,
				sidebandSessionCutFeature,
			},
			RequiredFeatures:           []string{"streaming", "session-events"},
			Sessions:                   []string{"*"},
			Channels:                   channels,
			OnStream:                   w.handleSidebandStream,
			OnSessionEvent:             w.handleSidebandSessionEvent,
			OnNotification:             w.handleSidebandNotification,
			OnPermissionCatalogChanged: w.handleSidebandPermissionCatalogChanged,
			OnPermissionChanged:        w.handleSidebandPermissionChanged,
			OnApprovalRequest:          w.handleSidebandApprovalRequest,
			OnRequest:                  w.handleSidebandRequest,
		}
		client, err := sideband.Connect(ctx, opts)
		if err == nil {
			return client, nil
		}
		fallback, ok := sidebandFallbackChannels(err, channels)
		if !ok {
			return nil, err
		}
		slog.Debug("Sideband rejected optional channels; retrying with supported channels",
			"channels", fallback, "error", err)
		channels = fallback
	}
}

// sidebandFallbackChannels computes the supported channel subset after a
// subscribe validation error. Older servers reject channels they do not
// know with -32602 and may advertise the supported set in error data.
func sidebandFallbackChannels(err error, channels []string) ([]string, bool) {
	var rpcErr *sideband.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != sideband.CodeInvalidParams {
		return nil, false
	}
	var payload struct {
		Supported []string `json:"supported"`
	}
	_ = json.Unmarshal(rpcErr.Data, &payload)
	var next []string
	if len(payload.Supported) > 0 {
		supported := make(map[string]bool, len(payload.Supported))
		for _, channel := range payload.Supported {
			supported[channel] = true
		}
		for _, channel := range channels {
			if supported[channel] {
				next = append(next, channel)
			}
		}
	} else {
		for _, channel := range channels {
			if channel == "stream" || channel == "session" {
				next = append(next, channel)
			}
		}
	}
	if len(next) == 0 || len(next) >= len(channels) {
		return nil, false
	}
	return next, true
}

func sidebandNextBackoff(current time.Duration) time.Duration {
	next := current * 2
	if next > sidebandMaxBackoff {
		return sidebandMaxBackoff
	}
	return next
}

func sidebandSleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (w *ACPWorkspace) attachSideband(client *sideband.Client) {
	// Fetch cached permissions state before making the connection visible so
	// callers that wait for SidebandActive also observe the refreshed cache.
	w.refreshSidebandPermissions(client)
	w.sideband.mu.Lock()
	w.sideband.client = client
	w.sideband.mu.Unlock()
	info := client.InitializeResult()
	reason := "sideband handshake negotiated"
	if info.Server.Name != "" {
		reason = "sideband " + info.Server.Name + " negotiated"
	}
	if len(info.NegotiatedFeatures) > 0 {
		reason += " " + strings.Join(info.NegotiatedFeatures, ", ")
	}
	w.setRuntimeCapability(capability.LiveStreaming, capability.Observation{
		State:  capability.Advertised,
		Source: capability.SourceSideband,
		Scope:  w.capabilityScope(),
		Reason: reason,
	})
	if sidebandClientFeatureAvailable(client, sidebandCommandsFeature) {
		go w.refreshLoadedSidebandCommands()
	} else {
		w.clearSidebandCommands()
	}
	w.observeSidebandPermissions(client, "")
	w.refreshSidebandJobsOnAttach()
	if sidebandClientFeatureAvailable(client, sidebandQueueFeature) {
		w.refreshSidebandQueueOnAttach()
	} else {
		w.clearSidebandQueue()
	}
	if sidebandClientFeatureAvailable(client, sidebandGoalsFeature) {
		w.refreshSidebandGoalsOnAttach()
	} else {
		w.clearSidebandGoals()
	}
	if sidebandClientFeatureAvailable(client, sidebandSubagentsFeature) {
		go w.refreshLoadedSidebandSubagents()
	} else {
		w.clearSidebandSubagents()
	}
	if sidebandClientFeatureAvailable(client, sidebandCompactionFeature) {
		go w.refreshLoadedSidebandCompaction()
	} else {
		w.clearSidebandCompaction()
	}
	if sidebandPlanAvailableFor(client) {
		go w.refreshSidebandPlanOnAttach(client)
	} else {
		w.clearSidebandPlan()
	}
	if sidebandSessionsAvailableFor(client) {
		go w.refreshSidebandSessionsOnAttach(client)
	}
}

func (w *ACPWorkspace) detachSideband(client *sideband.Client, reason string) {
	w.sideband.mu.Lock()
	matched := w.sideband.client == client
	if matched {
		w.sideband.client = nil
	}
	w.sideband.mu.Unlock()
	w.setRuntimeCapability(capability.LiveStreaming, capability.Observation{
		State:  capability.Denied,
		Source: capability.SourceSideband,
		Scope:  w.capabilityScope(),
		Reason: reason,
	})
	if matched {
		w.setRuntimeCapability(capability.PermissionPresets, capability.Observation{
			State:  capability.Denied,
			Source: capability.SourceSideband,
			Scope:  w.capabilityScope(),
			Reason: reason,
		})
		w.clearSidebandPermissions()
		w.clearSidebandCommands()
		w.clearSidebandPlan()
	}
	w.cancelAllSidebandQuestions(reason)
	w.discardAllSidebandDrafts()
	w.clearSidebandJobs()
	w.clearSidebandQueue()
	w.clearSidebandGoals()
	w.clearSidebandSubagents()
	w.clearSidebandCompaction()
}

func (w *ACPWorkspace) handleSidebandSessionEvent(n sideband.SessionEventNotification) {
	// Durable assistant state remains folded from assistant/stream and
	// reconciled when ACP commits authoritative assistant chunks. Live
	// durable user/message events are forwarded so queued followups and
	// steered prompts echo in the transcript when they enter the turn,
	// including prompts from other clients.
	sessionID := strings.TrimSpace(n.SessionID)
	if sessionID == "" {
		return
	}
	if state, ok := w.sidebandTranscriptState(sessionID); ok && state.cursor > 0 && n.Event.Seq <= state.cursor {
		return
	}
	switch n.Event.Type {
	case "todo/write":
		if todos, ok := sidebandTodosFromEvent(n.Event.Data); ok {
			w.applySidebandTodos(sessionID, todos, true, true)
		}
		return
	case "turn/start":
		// DSH clears its standing todo projection when a new turn begins.
		w.clearSidebandTodos(sessionID, true)
		return
	case "user/message":
		// Durable assistant state remains folded from assistant/stream and
		// reconciled when ACP commits authoritative assistant chunks. Live
		// durable user/message events are forwarded so queued followups and
		// steered prompts echo in the transcript when they enter the turn,
		// including prompts from other clients.
	default:
		return
	}
	msg, ok := sidebandLiveUserMessage(sessionID, n.Event)
	if !ok {
		return
	}
	w.appendSidebandLiveUserMessage(sessionID, msg)
}

// pendingLocalUserPrompt ties the prompt text this client echoed locally to
// the local transcript message ID it allocated. When the durable user/message
// event arrives, the match both dedupes the echo and records the DSH event ID
// mapping used to translate session-cut anchors.
type pendingLocalUserPrompt struct {
	text      string
	messageID string
}

// appendSidebandLiveUserMessage stores one durable user message and emits
// CreatedEvent unless it duplicates an existing message, a replayed
// transcript entry, or a locally echoed prompt. A duplicate of a locally
// echoed prompt records the local-to-DSH message ID mapping instead of
// discarding it.
func (w *ACPWorkspace) appendSidebandLiveUserMessage(sessionID string, msg message.Message) bool {
	if sessionID == "" || msg.ID == "" {
		return false
	}
	text := msg.Content().Text
	w.mu.Lock()
	if w.isHiddenLocked(sessionID) || w.replay[sessionID] {
		w.mu.Unlock()
		return false
	}
	for _, existing := range w.messages[sessionID] {
		if existing.ID == msg.ID {
			w.consumePendingLocalUserPromptLocked(sessionID, text, msg.ID)
			w.mu.Unlock()
			return false
		}
	}
	if w.consumePendingLocalUserPromptLocked(sessionID, text, msg.ID) {
		w.mu.Unlock()
		return false
	}
	if w.messages == nil {
		w.messages = make(map[string][]message.Message)
	}
	w.messages[sessionID] = append(w.messages[sessionID], msg)
	w.recordTurnStartLocked(sessionID, msg.ID)
	w.mu.Unlock()
	w.markTranscriptDirty(sessionID)
	w.emit(pubsub.Event[message.Message]{Type: pubsub.CreatedEvent, Payload: msg})
	return true
}

// recordPendingLocalUserPromptLocked remembers a prompt and its local message
// ID echoed locally through ACP so its later durable user/message event does
// not emit a duplicate transcript message and can record the DSH ID mapping.
// Callers hold w.mu.
func (w *ACPWorkspace) recordPendingLocalUserPromptLocked(sessionID, prompt, localMessageID string) {
	prompt = strings.TrimSpace(prompt)
	if sessionID == "" || prompt == "" {
		return
	}
	if w.localUserPrompts == nil {
		w.localUserPrompts = make(map[string][]pendingLocalUserPrompt)
	}
	w.localUserPrompts[sessionID] = append(w.localUserPrompts[sessionID], pendingLocalUserPrompt{
		text:      prompt,
		messageID: localMessageID,
	})
}

// consumePendingLocalUserPromptLocked reports whether text matches one
// locally echoed prompt and retires that pending match. It records the
// mapping from the matched local message ID to nativeID. Callers hold w.mu.
func (w *ACPWorkspace) consumePendingLocalUserPromptLocked(sessionID, text, nativeID string) bool {
	prompts := w.localUserPrompts[sessionID]
	if len(prompts) == 0 {
		return false
	}
	text = strings.TrimSpace(text)
	for i, pending := range prompts {
		if pending.text == text || strings.HasPrefix(text, pending.text+"\n") {
			prompts = append(prompts[:i], prompts[i+1:]...)
			if len(prompts) == 0 {
				delete(w.localUserPrompts, sessionID)
			} else {
				w.localUserPrompts[sessionID] = prompts
			}
			w.recordUserMessageIDMappingLocked(sessionID, pending.messageID, nativeID)
			return true
		}
	}
	return false
}

// recordUserMessageIDMappingLocked records that localMessageID in sessionID
// is the local echo for DSH user/message event ID nativeMessageID. Callers
// hold w.mu.
func (w *ACPWorkspace) recordUserMessageIDMappingLocked(sessionID, localMessageID, nativeMessageID string) {
	if sessionID == "" || localMessageID == "" || nativeMessageID == "" || localMessageID == nativeMessageID {
		return
	}
	if w.userMessageIDMap == nil {
		w.userMessageIDMap = make(map[string]map[string]string)
	}
	mapping := w.userMessageIDMap[sessionID]
	if mapping == nil {
		mapping = make(map[string]string)
		w.userMessageIDMap[sessionID] = mapping
	}
	mapping[localMessageID] = nativeMessageID
}

// translateCutMessageID maps a stored local user message ID to its DSH
// user/message event ID when a mapping was recorded. Unknown IDs pass through
// unchanged, so native replay IDs and live sideband IDs are used as-is.
func (w *ACPWorkspace) translateCutMessageID(sessionID, messageID string) string {
	messageID = strings.TrimSpace(messageID)
	if sessionID == "" || messageID == "" {
		return messageID
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if mapping := w.userMessageIDMap[sessionID]; mapping != nil {
		if nativeID := strings.TrimSpace(mapping[messageID]); nativeID != "" {
			return nativeID
		}
	}
	return messageID
}

func (w *ACPWorkspace) handleSidebandStream(n sideband.StreamNotification) {
	frame := n.Frame
	sessionID := n.SessionID
	if sessionID == "" {
		sessionID = frame.SessionID
	}
	if sessionID == "" || frame.AttemptID == "" {
		return
	}
	switch frame.Type {
	case sideband.StreamFrameStart:
		w.handleSidebandStart(sessionID, frame)
	case sideband.StreamFrameChunk:
		w.handleSidebandChunk(sessionID, frame)
	case sideband.StreamFrameEnd:
		w.handleSidebandEnd(sessionID, frame)
	}
}

func (w *ACPWorkspace) sidebandSessionLocked(sessionID string) *sidebandSessionState {
	if w.sidebandSessions == nil {
		w.sidebandSessions = make(map[string]*sidebandSessionState)
	}
	st := w.sidebandSessions[sessionID]
	if st == nil {
		st = &sidebandSessionState{
			attempts: make(map[string]*sidebandAttempt),
			pending:  make(map[sidebandCategory][]*sidebandDraft),
		}
		w.sidebandSessions[sessionID] = st
	}
	if st.attempts == nil {
		st.attempts = make(map[string]*sidebandAttempt)
	}
	if st.pending == nil {
		st.pending = make(map[sidebandCategory][]*sidebandDraft)
	}
	return st
}

func newSidebandAttempt(frame sideband.StreamFrame) *sidebandAttempt {
	return &sidebandAttempt{
		attemptID: frame.AttemptID,
		revision:  frame.Revision,
		turn:      frame.Turn,
		step:      frame.Step,
		committed: make(map[sidebandCategory]bool),
		drafts:    make(map[sidebandCategory]*sidebandDraft),
	}
}

func (w *ACPWorkspace) handleSidebandStart(sessionID string, frame sideband.StreamFrame) {
	w.mu.Lock()
	st := w.sidebandSessionLocked(sessionID)
	var discard []*sidebandDraft

	if existing := st.attempts[frame.AttemptID]; existing != nil {
		if frame.Revision < existing.revision || frame.Revision == existing.revision {
			w.mu.Unlock()
			return
		}
		discard = append(discard, sidebandAttemptDrafts(existing)...)
		delete(st.attempts, frame.AttemptID)
		if st.current == existing {
			st.current = nil
		}
	}
	if cur := st.current; cur != nil {
		// A new attempt while the previous one never ended is a retry or
		// replacement: drop the old live draft.
		discard = append(discard, sidebandAttemptDrafts(cur)...)
		delete(st.attempts, cur.attemptID)
		st.current = nil
	}
	attempt := newSidebandAttempt(frame)
	st.attempts[frame.AttemptID] = attempt
	st.current = attempt
	snapshots := w.discardSidebandDraftsLocked(sessionID, st, discard)
	w.mu.Unlock()
	w.emitSidebandSnapshots(sessionID, snapshots)
}

func sidebandAttemptDrafts(attempt *sidebandAttempt) []*sidebandDraft {
	if attempt == nil {
		return nil
	}
	out := make([]*sidebandDraft, 0, len(attempt.drafts))
	for _, d := range attempt.drafts {
		if d != nil {
			out = append(out, d)
		}
	}
	return out
}

func sidebandDelta(delta *sideband.StreamDelta) (sidebandCategory, string, bool) {
	if delta == nil || delta.Text == "" {
		return "", "", false
	}
	switch delta.Kind {
	case sideband.DeltaText:
		return sidebandText, delta.Text, true
	case sideband.DeltaReasoning:
		return sidebandReasoning, delta.Text, true
	default:
		return "", "", false
	}
}

func (w *ACPWorkspace) handleSidebandChunk(sessionID string, frame sideband.StreamFrame) {
	w.mu.Lock()
	st := w.sidebandSessions[sessionID]
	if st == nil {
		w.mu.Unlock()
		return
	}
	attempt := st.attempts[frame.AttemptID]
	if attempt == nil {
		w.mu.Unlock()
		return
	}
	if frame.Revision < attempt.revision {
		w.mu.Unlock()
		return
	}
	if frame.Revision > attempt.revision {
		attempt.revision = frame.Revision
	}
	if attempt.desynced {
		w.mu.Unlock()
		return
	}
	if frame.Index != attempt.nextIndex {
		// A gap means the live draft can no longer be trusted. Drop it and
		// wait for ACP committed chunks to supply the full content.
		attempt.desynced = true
		snapshots := w.discardSidebandDraftsLocked(sessionID, st, sidebandAttemptDrafts(attempt))
		w.mu.Unlock()
		w.emitSidebandSnapshots(sessionID, snapshots)
		return
	}
	attempt.nextIndex++

	category, text, ok := sidebandDelta(frame.Delta)
	if !ok || attempt.committed[category] {
		w.mu.Unlock()
		return
	}
	msgID, snapshot, created, applied := w.appendSidebandTextLocked(sessionID, category == sidebandReasoning, text)
	if !applied {
		w.mu.Unlock()
		return
	}
	draft := attempt.drafts[category]
	if draft == nil || draft.consumed || draft.messageID != msgID {
		draft = &sidebandDraft{
			attemptID: attempt.attemptID,
			category:  category,
			messageID: msgID,
			attempt:   attempt,
		}
		attempt.drafts[category] = draft
		st.pending[category] = append(st.pending[category], draft)
	}
	draft.content += text
	w.mu.Unlock()
	if created || applied {
		if created {
			w.emitStreamedMessage(sessionID, snapshot, true, true)
		} else {
			w.emitStreamedMessage(sessionID, snapshot, false, true)
		}
	}
}

// appendSidebandTextLocked folds one live delta into the active assistant
// message using the same ordering rules as ACP committed chunks: text after
// tool activity splits into a new assistant message. Callers hold w.mu.
func (w *ACPWorkspace) appendSidebandTextLocked(sessionID string, reasoning bool, text string) (string, message.Message, bool, bool) {
	idx := w.lastAssistantLocked(sessionID)
	created := false
	if idx >= 0 && assistantHasToolActivity(&w.messages[sessionID][idx]) {
		idx = w.newAssistantLocked(sessionID)
		created = true
	}
	if idx < 0 && w.replay[sessionID] {
		idx = w.newAssistantLocked(sessionID)
		created = true
	}
	if idx < 0 {
		return "", message.Message{}, false, false
	}
	msg := &w.messages[sessionID][idx]
	if !reasoning {
		msg.FinishThinking()
	}
	appendTextToMessage(msg, text, reasoning)
	msg.UpdatedAt = time.Now().Unix()
	return msg.ID, *msg, created, true
}

func (w *ACPWorkspace) handleSidebandEnd(sessionID string, frame sideband.StreamFrame) {
	w.mu.Lock()
	st := w.sidebandSessions[sessionID]
	if st == nil {
		w.mu.Unlock()
		return
	}
	attempt := st.attempts[frame.AttemptID]
	if attempt == nil {
		w.mu.Unlock()
		return
	}
	if frame.Revision < attempt.revision {
		w.mu.Unlock()
		return
	}
	delete(st.attempts, frame.AttemptID)
	if st.current == attempt {
		st.current = nil
	}
	var snapshots []message.Message
	if frame.Outcome == nil || frame.Outcome.Kind != sideband.OutcomeCommitted {
		// Abandoned attempts have no durable message: remove the live draft.
		snapshots = w.discardSidebandDraftsLocked(sessionID, st, sidebandAttemptDrafts(attempt))
	}
	w.mu.Unlock()
	w.emitSidebandSnapshots(sessionID, snapshots)
}

// reconcileSidebandText reconciles an ACP committed assistant or thought
// chunk with a pending sideband draft. When a draft exists, the committed
// chunk replaces it in place (so a live full draft is not duplicated and a
// partial draft is completed by committed data). It returns false when no
// draft applies and the caller should append the committed chunk normally.
func (w *ACPWorkspace) reconcileSidebandText(sessionID string, reasoning bool, committed string, emit bool) bool {
	category := sidebandText
	if reasoning {
		category = sidebandReasoning
	}
	w.mu.Lock()
	st := w.sidebandSessions[sessionID]
	if st == nil {
		w.mu.Unlock()
		return false
	}
	queue := st.pending[category]
	var draft *sidebandDraft
	for len(queue) > 0 {
		candidate := queue[0]
		queue = queue[1:]
		if candidate == nil || candidate.consumed || candidate.content == "" {
			continue
		}
		draft = candidate
		break
	}
	if len(queue) == 0 {
		delete(st.pending, category)
	} else {
		st.pending[category] = queue
	}
	if draft == nil {
		w.mu.Unlock()
		return false
	}
	draft.consumed = true
	if draft.attempt != nil {
		if draft.attempt.drafts[category] == draft {
			delete(draft.attempt.drafts, category)
		}
		draft.attempt.committed[category] = true
	}

	idx, partIdx := w.findSidebandPartLocked(sessionID, draft.messageID, category, draft.content)
	if idx < 0 || partIdx < 0 {
		w.mu.Unlock()
		return false
	}
	msg := &w.messages[sessionID][idx]
	oldText := sidebandPartText(msg.Parts[partIdx], category)
	newText := replaceSidebandDraft(oldText, draft.content, committed)
	changed := newText != oldText
	if changed {
		msg.Parts[partIdx] = setSidebandPartText(msg.Parts[partIdx], category, newText)
	}
	if !reasoning && changed {
		msg.FinishThinking()
	}
	if changed {
		msg.UpdatedAt = time.Now().Unix()
		snapshot := *msg
		w.mu.Unlock()
		if emit {
			w.markTranscriptDirty(sessionID)
			w.emitStreamedMessage(sessionID, snapshot, false, true)
		}
		return true
	}
	w.mu.Unlock()
	return true
}

func sidebandPartText(part message.ContentPart, category sidebandCategory) string {
	switch p := part.(type) {
	case message.ReasoningContent:
		if category == sidebandReasoning {
			return p.Thinking
		}
	case message.TextContent:
		if category == sidebandText {
			return p.Text
		}
	}
	return ""
}

func setSidebandPartText(part message.ContentPart, category sidebandCategory, text string) message.ContentPart {
	switch p := part.(type) {
	case message.ReasoningContent:
		if category == sidebandReasoning {
			p.Thinking = text
			return p
		}
	case message.TextContent:
		if category == sidebandText {
			p.Text = text
			return p
		}
	}
	return part
}

func replaceSidebandDraft(partText, draft, committed string) string {
	if draft == "" {
		return partText + committed
	}
	if idx := strings.LastIndex(partText, draft); idx >= 0 {
		return partText[:idx] + committed + partText[idx+len(draft):]
	}
	return partText + committed
}

func removeSidebandDraft(partText, draft string) string {
	if draft == "" {
		return partText
	}
	if idx := strings.LastIndex(partText, draft); idx >= 0 {
		return partText[:idx] + partText[idx+len(draft):]
	}
	return partText
}

func (w *ACPWorkspace) findSidebandPartLocked(sessionID, messageID string, category sidebandCategory, content string) (int, int) {
	if content == "" {
		return -1, -1
	}
	msgs := w.messages[sessionID]
	find := func(msg *message.Message) int {
		for i, part := range msg.Parts {
			text := sidebandPartText(part, category)
			if text != "" && strings.Contains(text, content) {
				return i
			}
		}
		return -1
	}
	if messageID != "" {
		for i := range msgs {
			if msgs[i].Role == message.Assistant && msgs[i].ID == messageID {
				if partIdx := find(&msgs[i]); partIdx >= 0 {
					return i, partIdx
				}
			}
		}
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role != message.Assistant {
			continue
		}
		if partIdx := find(&msgs[i]); partIdx >= 0 {
			return i, partIdx
		}
	}
	return -1, -1
}

// discardSidebandDraftsLocked removes drafts from pending queues and from the
// rendered message parts, returning updated snapshots for emission. Callers
// hold w.mu.
func (w *ACPWorkspace) discardSidebandDraftsLocked(sessionID string, st *sidebandSessionState, drafts []*sidebandDraft) []message.Message {
	if len(drafts) == 0 {
		return nil
	}
	seen := make(map[*sidebandDraft]bool, len(drafts))
	changed := make(map[int]bool)
	for _, draft := range drafts {
		if draft == nil || seen[draft] || draft.consumed {
			continue
		}
		seen[draft] = true
		draft.consumed = true
		if draft.attempt != nil && draft.attempt.drafts[draft.category] == draft {
			delete(draft.attempt.drafts, draft.category)
		}
		if st != nil {
			queue := st.pending[draft.category]
			filtered := queue[:0]
			for _, entry := range queue {
				if entry != draft {
					filtered = append(filtered, entry)
				}
			}
			if len(filtered) == 0 {
				delete(st.pending, draft.category)
			} else {
				st.pending[draft.category] = filtered
			}
		}
		idx, partIdx := w.findSidebandPartLocked(sessionID, draft.messageID, draft.category, draft.content)
		if idx < 0 || partIdx < 0 {
			continue
		}
		msg := &w.messages[sessionID][idx]
		oldText := sidebandPartText(msg.Parts[partIdx], draft.category)
		newText := removeSidebandDraft(oldText, draft.content)
		if newText == "" {
			msg.Parts = append(msg.Parts[:partIdx], msg.Parts[partIdx+1:]...)
		} else {
			msg.Parts[partIdx] = setSidebandPartText(msg.Parts[partIdx], draft.category, newText)
		}
		msg.UpdatedAt = time.Now().Unix()
		changed[idx] = true
	}
	if len(changed) == 0 {
		return nil
	}
	indices := make([]int, 0, len(changed))
	for idx := range changed {
		indices = append(indices, idx)
	}
	sort.Ints(indices)
	out := make([]message.Message, 0, len(indices))
	for _, idx := range indices {
		out = append(out, w.messages[sessionID][idx])
	}
	return out
}

func (w *ACPWorkspace) emitSidebandSnapshots(sessionID string, snapshots []message.Message) {
	if len(snapshots) == 0 {
		return
	}
	w.markTranscriptDirty(sessionID)
	for _, snapshot := range snapshots {
		w.emitStreamedMessage(sessionID, snapshot, false, true)
	}
}

// discardAllSidebandDrafts drops every live or pending sideband draft after a
// disconnect or reconnect. ACP committed chunks remain authoritative and can
// rebuild the full message through the normal path.
func (w *ACPWorkspace) discardAllSidebandDrafts() {
	type sessionSnapshots struct {
		sessionID string
		snapshots []message.Message
	}
	var updates []sessionSnapshots
	w.mu.Lock()
	for sessionID, st := range w.sidebandSessions {
		seen := make(map[*sidebandDraft]bool)
		var drafts []*sidebandDraft
		for _, queue := range st.pending {
			for _, draft := range queue {
				if draft != nil && !seen[draft] {
					seen[draft] = true
					drafts = append(drafts, draft)
				}
			}
		}
		for _, attempt := range st.attempts {
			for _, draft := range attempt.drafts {
				if draft != nil && !seen[draft] {
					seen[draft] = true
					drafts = append(drafts, draft)
				}
			}
		}
		snaps := w.discardSidebandDraftsLocked(sessionID, st, drafts)
		if len(snaps) > 0 {
			updates = append(updates, sessionSnapshots{sessionID: sessionID, snapshots: snaps})
		}
		st.attempts = make(map[string]*sidebandAttempt)
		st.pending = make(map[sidebandCategory][]*sidebandDraft)
		st.current = nil
	}
	w.mu.Unlock()
	for _, update := range updates {
		w.emitSidebandSnapshots(update.sessionID, update.snapshots)
	}
}
