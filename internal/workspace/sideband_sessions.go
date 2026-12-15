package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/sideband"
)

const (
	sidebandSessionsFeature = "sessions"
	sidebandSessionsChannel = "session-meta"

	sidebandSessionsListMethod       = "sessions.list"
	sidebandSessionsMetadataMethod   = "sessions.metadata"
	sidebandSessionsRenameMethod     = "sessions.rename"
	sidebandSessionsTranscriptMethod = "sessions.transcript"
	sidebandSessionsUpdatedMethod    = "sessions/updated"

	sidebandSessionRefreshTimeout            = 2 * time.Second
	sidebandSessionsBackgroundRefreshTimeout = 15 * time.Second
	sidebandTranscriptRefreshTimeout         = 5 * time.Second
	sidebandTranscriptMaxPages               = 32
)

// SidebandSessionsAvailable reports whether the active sideband connection
// negotiated the ready sessions feature and subscribed to its notification
// channel. Availability is derived from the handshake only, never from the
// agent name.
func (w *ACPWorkspace) SidebandSessionsAvailable() bool {
	return w.SidebandFeatureAvailable(sidebandSessionsFeature)
}

func sidebandSessionsAvailableFor(client *sideband.Client) bool {
	return sidebandClientFeatureAvailable(client, sidebandSessionsFeature)
}

// sidebandSessionClient returns the active sideband client when the sessions
// feature and its session-meta channel are available.
func (w *ACPWorkspace) sidebandSessionClient() *sideband.Client {
	w.sideband.mu.Lock()
	client := w.sideband.client
	w.sideband.mu.Unlock()
	if !sidebandSessionsAvailableFor(client) {
		return nil
	}
	return client
}

func (w *ACPWorkspace) sidebandClientActive(client *sideband.Client) bool {
	if client == nil {
		return false
	}
	w.sideband.mu.Lock()
	active := w.sideband.client == client
	w.sideband.mu.Unlock()
	return active
}

// sidebandSessionSummary mirrors the SessionSummary shape of sessions.list,
// sessions.metadata, resync, and sessions/updated. Timestamps are epoch
// milliseconds on the wire; session.Session stores Unix seconds.
type sidebandSessionSummary struct {
	SessionID       string  `json:"sessionId"`
	Title           *string `json:"title"`
	CreatedAt       int64   `json:"createdAt"`
	UpdatedAt       int64   `json:"updatedAt"`
	Cwd             string  `json:"cwd"`
	ParentSessionID string  `json:"parentSessionId"`
	Origin          string  `json:"origin"`
	Running         *bool   `json:"running"`
	Blank           *bool   `json:"blank"`
	Archived        *bool   `json:"archived"`
	Seq             *int64  `json:"seq"`
}

type sidebandSessionUpdatedNotification struct {
	Kind      string                  `json:"kind"`
	SessionID string                  `json:"sessionId"`
	Title     *string                 `json:"title"`
	UpdatedAt int64                   `json:"updatedAt"`
	Running   *bool                   `json:"running"`
	Seq       *int64                  `json:"seq"`
	Message   string                  `json:"message"`
	Session   *sidebandSessionSummary `json:"session"`
}

type sidebandSessionRenameResult struct {
	SessionID string                  `json:"sessionId"`
	Title     string                  `json:"title"`
	Seq       int64                   `json:"seq"`
	Metadata  *sidebandSessionSummary `json:"metadata"`
}

type sidebandTranscriptEvent struct {
	Type            string          `json:"type"`
	Seq             int64           `json:"seq"`
	Time            int64           `json:"time"`
	Data            json.RawMessage `json:"data,omitempty"`
	SurfaceOp       json.RawMessage `json:"surfaceOp,omitempty"`
	SourceEventSeqs []int64         `json:"sourceEventSeqs,omitempty"`
	Ignorable       bool            `json:"ignorable,omitempty"`
}

type sidebandTranscriptResult struct {
	SessionID string                    `json:"sessionId"`
	Cursor    int64                     `json:"cursor"`
	Live      bool                      `json:"live"`
	Events    []sidebandTranscriptEvent `json:"events"`
	HasMore   bool                      `json:"hasMore"`
}

type sidebandTranscriptState struct {
	partial      bool
	cursor       int64
	messageCount int
}

// sidebandMillisToUnix converts sideband epoch milliseconds to the Unix
// seconds session.Session uses. Missing or zero timestamps stay zero.
func sidebandMillisToUnix(ms int64) int64 {
	if ms <= 0 {
		return 0
	}
	return ms / 1000
}

func sidebandSessionCallQuiet(err error) bool {
	return err == nil ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, sideband.ErrClosed) ||
		errors.Is(err, sideband.ErrDisconnected)
}

// sidebandSessionInWorkspace reports whether a sideband summary belongs to
// this project. A missing cwd is treated like ACP's session/list: the row may
// still belong to the workspace.
func (w *ACPWorkspace) sidebandSessionInWorkspace(summary sidebandSessionSummary) bool {
	if summary.Origin == "subagent" {
		return false
	}
	if summary.Cwd == "" || w.cwd == "" {
		return true
	}
	infoCwd, err := filepath.Abs(summary.Cwd)
	if err != nil {
		return true
	}
	ownCwd, err := filepath.Abs(w.cwd)
	if err != nil {
		return true
	}
	return infoCwd == ownCwd
}

// mergeSidebandSessionSummaryLocked folds one sideband summary into a
// session. Precedence matches the ACP metadata rules:
//   - an explicit local user rename (titleOverride) always wins;
//   - a sideband title fills the title only when no local override exists and
//     applyTitle is true, so ACP-merged titles are preserved when sideband
//     metadata is treated as a fallback;
//   - sideband cwd, timestamps, running/blank, parent/origin, and archived
//     fields fill or refresh the row when present.
//
// Callers must hold w.mu.
func (w *ACPWorkspace) mergeSidebandSessionSummaryLocked(sess session.Session, summary sidebandSessionSummary, applyTitle bool) session.Session {
	id := summary.SessionID
	if sess.ID == "" {
		sess.ID = id
	}
	if applyTitle && summary.Title != nil {
		if title := strings.TrimSpace(*summary.Title); title != "" {
			sess.Title = title
		}
	}
	if summary.Cwd != "" {
		sess.Cwd = summary.Cwd
	}
	if summary.ParentSessionID != "" {
		sess.ParentSessionID = summary.ParentSessionID
	}
	if summary.Origin != "" {
		sess.Origin = summary.Origin
	}
	if summary.Running != nil {
		sess.Running = *summary.Running
	}
	if summary.Blank != nil {
		sess.Blank = *summary.Blank
	}
	if summary.Archived != nil {
		sess.Archived = *summary.Archived
	}
	if ts := sidebandMillisToUnix(summary.UpdatedAt); ts > 0 {
		sess.UpdatedAt = ts
	}
	if ts := sidebandMillisToUnix(summary.CreatedAt); ts > 0 && sess.CreatedAt == 0 {
		sess.CreatedAt = ts
	}
	if sess.CreatedAt == 0 && sess.UpdatedAt > 0 {
		sess.CreatedAt = sess.UpdatedAt
	}
	// A list/metadata refresh is a fallback source: fields ACP already
	// reported stay authoritative regardless of which response arrives first.
	if applyTitle {
		if fields, ok := w.acpSessionFields[id]; ok {
			if fields.hasTitle {
				sess.Title = fields.title
			}
			if fields.cwd != "" {
				sess.Cwd = fields.cwd
			}
			if fields.updatedAt > 0 {
				sess.UpdatedAt = fields.updatedAt
			}
			if fields.createdAt > 0 {
				sess.CreatedAt = fields.createdAt
			}
		}
	}
	if override := strings.TrimSpace(w.titleOverride[id]); override != "" {
		sess.Title = override
	}
	return sess
}

func sessionMetadataEqual(a, b session.Session) bool {
	return a.ID == b.ID &&
		a.ParentSessionID == b.ParentSessionID &&
		a.Title == b.Title &&
		a.Cwd == b.Cwd &&
		a.MessageCount == b.MessageCount &&
		a.PromptTokens == b.PromptTokens &&
		a.CompletionTokens == b.CompletionTokens &&
		a.EstimatedUsage == b.EstimatedUsage &&
		a.SummaryMessageID == b.SummaryMessageID &&
		a.Cost == b.Cost &&
		slices.Equal(a.Todos, b.Todos) &&
		a.Channel == b.Channel &&
		a.CreatedAt == b.CreatedAt &&
		a.UpdatedAt == b.UpdatedAt &&
		a.Running == b.Running &&
		a.Blank == b.Blank &&
		a.Origin == b.Origin &&
		a.Archived == b.Archived
}

// applySidebandSessionSummary merges one summary and optionally emits a
// session pubsub event. It returns the merged session, whether it was newly
// created, whether it changed, and whether the summary was applicable.
func (w *ACPWorkspace) applySidebandSessionSummary(summary sidebandSessionSummary, applyTitle, emit bool) (session.Session, bool, bool, bool) {
	id := strings.TrimSpace(summary.SessionID)
	if id == "" {
		return session.Session{}, false, false, false
	}
	summary.SessionID = id
	if !w.sidebandSessionInWorkspace(summary) {
		return session.Session{}, false, false, false
	}

	w.mu.Lock()
	if w.isHiddenLocked(id) {
		w.mu.Unlock()
		return session.Session{}, false, false, false
	}
	if w.sessions == nil {
		w.sessions = make(map[string]session.Session)
	}
	sess, known := w.sessions[id]
	created := !known
	if !known {
		sess = session.Session{ID: id}
	}
	before := sess
	sess = w.mergeSidebandSessionSummaryLocked(sess, summary, applyTitle)
	w.sessions[id] = sess
	w.addSessionOrderLocked(id)
	changed := !sessionMetadataEqual(before, sess)
	w.mu.Unlock()

	if emit && (created || changed) {
		eventType := pubsub.UpdatedEvent
		if created {
			eventType = pubsub.CreatedEvent
		}
		w.emit(pubsub.Event[session.Session]{Type: eventType, Payload: sess})
	}
	return sess, created, changed, true
}

// refreshSidebandSessions fetches sessions.list and merges every summary into
// the local session map/order. Sideband metadata is additive: failures are
// surfaced to callers so best-effort paths can fall back to ACP/local state.
func (w *ACPWorkspace) refreshSidebandSessions(ctx context.Context, client *sideband.Client, emit bool) error {
	if client == nil {
		return sideband.ErrDisconnected
	}
	var result struct {
		Sessions []sidebandSessionSummary `json:"sessions"`
	}
	if err := client.Call(ctx, sidebandSessionsListMethod, map[string]any{}, &result); err != nil {
		return err
	}
	if !w.sidebandClientActive(client) {
		return sideband.ErrDisconnected
	}
	for _, summary := range result.Sessions {
		w.applySidebandSessionSummary(summary, true, emit)
	}
	return nil
}

// beginSidebandSessionsRefresh claims the single background sessions.list
// slot. Repeated ListSessions calls while a slow refresh is in flight coalesce
// instead of stacking RPCs.
func (w *ACPWorkspace) beginSidebandSessionsRefresh() bool {
	w.sideband.mu.Lock()
	defer w.sideband.mu.Unlock()
	if w.sideband.sessionsRefreshing {
		return false
	}
	w.sideband.sessionsRefreshing = true
	return true
}

func (w *ACPWorkspace) endSidebandSessionsRefresh() {
	w.sideband.mu.Lock()
	w.sideband.sessionsRefreshing = false
	w.sideband.mu.Unlock()
}

// requestSidebandSessionsRefresh starts one coalesced background
// sessions.list refresh. ListSessions never waits for it: the UI reads cached
// metadata immediately and receives pubsub events when the refresh lands.
func (w *ACPWorkspace) requestSidebandSessionsRefresh() {
	client := w.sidebandSessionClient()
	if client == nil || !w.beginSidebandSessionsRefresh() {
		return
	}
	ctx := w.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		defer w.endSidebandSessionsRefresh()
		reqCtx, cancel := context.WithTimeout(ctx, sidebandSessionsBackgroundRefreshTimeout)
		defer cancel()
		if err := w.refreshSidebandSessions(reqCtx, client, true); err != nil && !sidebandSessionCallQuiet(err) {
			slog.Debug("Sideband sessions.list background refresh failed", "error", err)
		}
	}()
}

// refreshSidebandSessionMetadata fetches sessions.metadata for explicit IDs
// and merges the returned summaries.
func (w *ACPWorkspace) refreshSidebandSessionMetadata(ctx context.Context, client *sideband.Client, sessionIDs []string, emit bool) error {
	if client == nil {
		return sideband.ErrDisconnected
	}
	ids := make([]string, 0, len(sessionIDs))
	seen := make(map[string]bool, len(sessionIDs))
	for _, id := range sessionIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
	}
	var result struct {
		Sessions []sidebandSessionSummary `json:"sessions"`
	}
	params := map[string]any{"sessionIds": ids}
	if err := client.Call(ctx, sidebandSessionsMetadataMethod, params, &result); err != nil {
		return err
	}
	if !w.sidebandClientActive(client) {
		return sideband.ErrDisconnected
	}
	for _, summary := range result.Sessions {
		w.applySidebandSessionSummary(summary, true, emit)
	}
	return nil
}

func (w *ACPWorkspace) refreshSidebandSessionMetadataBestEffort(ctx context.Context, client *sideband.Client, sessionID string) {
	if client == nil || sessionID == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, sidebandSessionRefreshTimeout)
	defer cancel()
	if err := w.refreshSidebandSessionMetadata(reqCtx, client, []string{sessionID}, false); err != nil && !sidebandSessionCallQuiet(err) {
		var rpcErr *sideband.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != sideband.CodeNotFound {
			slog.Debug("Sideband sessions.metadata failed", "sessionId", sessionID, "error", err)
		}
	}
}

// refreshSidebandSessionsOnAttach runs on connect/reconnect off the sideband
// read loop: refresh the list, refresh metadata for the current session when
// known, and attempt one transcript refresh if the current transcript is
// empty or was left partial by an earlier page window.
func (w *ACPWorkspace) refreshSidebandSessionsOnAttach(client *sideband.Client) {
	if !sidebandSessionsAvailableFor(client) || !w.sidebandClientActive(client) {
		return
	}
	ctx := w.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if w.beginSidebandSessionsRefresh() {
		reqCtx, cancel := context.WithTimeout(ctx, sidebandSessionsBackgroundRefreshTimeout)
		err := w.refreshSidebandSessions(reqCtx, client, true)
		cancel()
		w.endSidebandSessionsRefresh()
		if err != nil && !sidebandSessionCallQuiet(err) {
			slog.Debug("Sideband sessions.list failed on connect", "error", err)
		}
	}
	if !w.sidebandClientActive(client) {
		return
	}
	w.mu.Lock()
	current := w.current
	w.mu.Unlock()
	if current != "" {
		w.refreshSidebandSessionMetadataBestEffort(ctx, client, current)
	}
	w.refreshCurrentSidebandTranscriptOnAttach(client)
}

// handleSidebandSessionsUpdated processes one sessions/updated notification
// on the sideband read loop. It must never issue a blocking RPC.
func (w *ACPWorkspace) handleSidebandSessionsUpdated(params json.RawMessage) {
	var notification sidebandSessionUpdatedNotification
	if err := json.Unmarshal(params, &notification); err != nil {
		slog.Debug("Sideband: ignoring malformed sessions/updated notification", "error", err)
		return
	}
	sessionID := strings.TrimSpace(notification.SessionID)
	if sessionID == "" {
		if notification.Session != nil {
			sessionID = strings.TrimSpace(notification.Session.SessionID)
		}
	}
	if sessionID == "" {
		return
	}
	notification.SessionID = sessionID
	if notification.Session != nil && strings.TrimSpace(notification.Session.SessionID) == "" {
		notification.Session.SessionID = sessionID
	}
	switch notification.Kind {
	case "created", "status", "error", "flushed":
		w.handleSidebandSessionSummaryUpdated(notification)
	case "title":
		w.handleSidebandSessionTitleUpdated(notification)
	case "disposed":
		w.handleSidebandSessionDisposed(sessionID)
	default:
		// Unknown kinds are ignored for forward compatibility.
	}
}

func (w *ACPWorkspace) handleSidebandSessionTitleUpdated(notification sidebandSessionUpdatedNotification) {
	sessionID := notification.SessionID
	created := false
	applied := false
	if notification.Session != nil {
		summary := *notification.Session
		summary.SessionID = sessionID
		_, created, _, applied = w.applySidebandSessionSummary(summary, false, false)
		if !applied {
			return
		}
	} else {
		stubCreated, ok := w.ensureSidebandSessionStub(sessionID)
		if !ok {
			return
		}
		created = stubCreated
		applied = true
	}
	title := notification.Title
	if title == nil && notification.Session != nil {
		title = notification.Session.Title
	}
	updatedAt := notification.UpdatedAt
	if updatedAt == 0 && notification.Session != nil {
		updatedAt = notification.Session.UpdatedAt
	}
	update := &acpsdk.SessionSessionInfoUpdate{}
	touched := false
	if title != nil {
		update.Title = acpsdk.PatchSet(*title)
		touched = true
	}
	if ts := sidebandMillisToUnix(updatedAt); ts > 0 {
		update.UpdatedAt = acpsdk.PatchSet(time.Unix(ts, 0).UTC().Format(time.RFC3339))
		touched = true
	}

	if created {
		if touched {
			// Route the title through the existing ACP session-info path so
			// local rename overrides keep winning.
			w.applySessionInfo(sessionID, update, false)
		}
		w.emitSidebandSessionEvent(sessionID, true)
		return
	}
	if touched {
		w.applySessionInfo(sessionID, update, true)
		return
	}
	w.emitSidebandSessionEvent(sessionID, false)
}

func (w *ACPWorkspace) handleSidebandSessionSummaryUpdated(notification sidebandSessionUpdatedNotification) {
	sessionID := notification.SessionID
	created := false
	applied := false
	if notification.Session != nil {
		summary := *notification.Session
		summary.SessionID = sessionID
		if notification.Running != nil {
			running := *notification.Running
			summary.Running = &running
		}
		_, created, _, applied = w.applySidebandSessionSummary(summary, false, false)
		if !applied {
			return
		}
		update := &acpsdk.SessionSessionInfoUpdate{}
		touched := false
		if summary.Title != nil {
			update.Title = acpsdk.PatchSet(*summary.Title)
			touched = true
		}
		if ts := sidebandMillisToUnix(summary.UpdatedAt); ts > 0 {
			update.UpdatedAt = acpsdk.PatchSet(time.Unix(ts, 0).UTC().Format(time.RFC3339))
			touched = true
		}
		if touched {
			w.applySessionInfo(sessionID, update, false)
		}
	} else {
		if notification.Running != nil {
			w.mu.Lock()
			sess, known := w.sessions[sessionID]
			if known {
				sess.Running = *notification.Running
				w.sessions[sessionID] = sess
				applied = true
			}
			w.mu.Unlock()
		} else {
			w.mu.Lock()
			_, known := w.sessions[sessionID]
			w.mu.Unlock()
			applied = known
		}
		if !applied {
			return
		}
	}
	if notification.Kind == "error" && strings.TrimSpace(notification.Message) != "" {
		slog.Debug("Sideband session error notification", "sessionId", sessionID, "message", notification.Message)
	}
	w.emitSidebandSessionEvent(sessionID, created)
}

func (w *ACPWorkspace) ensureSidebandSessionStub(sessionID string) (bool, bool) {
	if sessionID == "" {
		return false, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.isHiddenLocked(sessionID) {
		return false, false
	}
	if w.sessions == nil {
		w.sessions = make(map[string]session.Session)
	}
	if _, known := w.sessions[sessionID]; known {
		return false, true
	}
	w.sessions[sessionID] = session.Session{ID: sessionID}
	w.addSessionOrderLocked(sessionID)
	return true, true
}

func (w *ACPWorkspace) emitSidebandSessionEvent(sessionID string, created bool) {
	w.mu.Lock()
	sess, known := w.sessions[sessionID]
	w.mu.Unlock()
	if !known {
		return
	}
	eventType := pubsub.UpdatedEvent
	if created {
		eventType = pubsub.CreatedEvent
	}
	w.emit(pubsub.Event[session.Session]{Type: eventType, Payload: sess})
}

func (w *ACPWorkspace) handleSidebandSessionDisposed(sessionID string) {
	if sessionID == "" {
		return
	}
	w.mu.Lock()
	_, known := w.sessions[sessionID]
	if known {
		delete(w.sessions, sessionID)
		delete(w.acpSessionFields, sessionID)
	}
	w.removeSessionOrderLocked(sessionID)
	w.mu.Unlock()
	w.forgetSidebandSession(sessionID)
	if known {
		w.emit(pubsub.Event[session.Session]{Type: pubsub.DeletedEvent, Payload: session.Session{ID: sessionID}})
	}
}

// forgetSidebandSession drops per-session sideband transcript bookkeeping.
func (w *ACPWorkspace) forgetSidebandSession(sessionID string) {
	if sessionID == "" {
		return
	}
	w.sidebandSessionMu.Lock()
	delete(w.sidebandTranscripts, sessionID)
	w.sidebandSessionMu.Unlock()
}

// renameSessionViaSideband calls sessions.rename and applies the returned
// metadata. On failure no local session state is changed; callers surface the
// error to the user. A nil metadata field falls back to the returned title.
func (w *ACPWorkspace) renameSessionViaSideband(ctx context.Context, client *sideband.Client, sess session.Session, title string) (session.Session, error) {
	if client == nil {
		return session.Session{}, sideband.ErrDisconnected
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var result sidebandSessionRenameResult
	params := map[string]any{
		"sessionId": sess.ID,
		"title":     title,
	}
	if err := client.Call(ctx, sidebandSessionsRenameMethod, params, &result); err != nil {
		return session.Session{}, fmt.Errorf("sideband sessions.rename: %w", err)
	}
	if !w.sidebandClientActive(client) {
		return session.Session{}, fmt.Errorf("sideband sessions.rename: %w", sideband.ErrDisconnected)
	}
	w.mu.Lock()
	base, known := w.sessions[sess.ID]
	if !known {
		base = sess
		base.ID = sess.ID
	}
	if result.Metadata != nil {
		summary := *result.Metadata
		if summary.SessionID == "" {
			summary.SessionID = sess.ID
		}
		// The rename result's title is authoritative for this operation; apply
		// the rest of the summary metadata here and set the title below.
		base = w.mergeSidebandSessionSummaryLocked(base, summary, false)
	}
	renamedTitle := strings.TrimSpace(result.Title)
	if renamedTitle == "" {
		renamedTitle = strings.TrimSpace(title)
	}
	if renamedTitle != "" {
		base.Title = renamedTitle
		if w.titleOverride == nil {
			w.titleOverride = make(map[string]string)
		}
		w.titleOverride[sess.ID] = renamedTitle
	}
	if result.Metadata == nil || result.Metadata.UpdatedAt == 0 {
		base.UpdatedAt = time.Now().Unix()
	}
	w.sessions[sess.ID] = base
	w.addSessionOrderLocked(sess.ID)
	titles := w.sessionTitlesLocked()
	w.mu.Unlock()
	w.persistSessionTitles(titles)
	return base, nil
}

// --- Sideband transcript replay ---

// fetchSidebandTranscript reads a transcript snapshot. It prefers the
// "surface" view (current model-visible messages after compaction
// replacements) and falls back to the raw "log" view when sessionQuery is
// unavailable. If the server truncates a page (hasMore), it walks backward
// pages with beforeSeq and merges them by seq. The plugin's maxMessages is an
// event-count window, not message-aligned paging, so a server that keeps
// hasMore set or refuses to page can leave the result partial; callers mark
// that state and may try one refresh on reconnect. There is no full journal
// replay or gap detection.
func (w *ACPWorkspace) fetchSidebandTranscript(ctx context.Context, client *sideband.Client, sessionID string) ([]sidebandTranscriptEvent, bool, int64, error) {
	if client == nil || sessionID == "" {
		return nil, false, 0, sideband.ErrDisconnected
	}
	events, partial, cursor, err := w.fetchSidebandTranscriptView(ctx, client, sessionID, "surface")
	if err != nil {
		var rpcErr *sideband.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == sideband.CodeFeatureUnavailable {
			events, partial, cursor, err = w.fetchSidebandTranscriptView(ctx, client, sessionID, "log")
		}
	}
	return events, partial, cursor, err
}

func (w *ACPWorkspace) fetchSidebandTranscriptView(ctx context.Context, client *sideband.Client, sessionID, view string) ([]sidebandTranscriptEvent, bool, int64, error) {
	params := map[string]any{
		"sessionId": sessionID,
		"view":      view,
	}
	var all []sidebandTranscriptEvent
	seen := make(map[int64]bool)
	partial := false
	cursor := int64(0)
	for page := 0; ; page++ {
		var result sidebandTranscriptResult
		if err := client.Call(ctx, sidebandSessionsTranscriptMethod, params, &result); err != nil {
			return nil, false, 0, err
		}
		if page == 0 {
			cursor = result.Cursor
		}
		for _, event := range result.Events {
			if seen[event.Seq] {
				continue
			}
			seen[event.Seq] = true
			all = append(all, event)
		}
		if !result.HasMore {
			break
		}
		if page+1 >= sidebandTranscriptMaxPages {
			partial = true
			break
		}
		var minSeq int64
		found := false
		for _, event := range result.Events {
			if !found || event.Seq < minSeq {
				minSeq = event.Seq
				found = true
			}
		}
		if !found || minSeq <= 0 {
			partial = true
			break
		}
		params = map[string]any{
			"sessionId": sessionID,
			"view":      view,
			"beforeSeq": minSeq,
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Seq < all[j].Seq })
	return all, partial, cursor, nil
}

type sidebandTranscriptMessage struct {
	ID         string                 `json:"id"`
	Role       string                 `json:"role"`
	Content    []sidebandContentBlock `json:"content"`
	ToolCallID string                 `json:"toolCallId"`
	IsError    bool                   `json:"isError"`
	Source     struct {
		CallID string `json:"callId"`
		Kind   string `json:"kind"`
	} `json:"source"`
}

type sidebandContentBlock struct {
	Type       string          `json:"type"`
	Text       string          `json:"text"`
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Arguments  string          `json:"arguments"`
	MediaType  string          `json:"mediaType"`
	Attachment json.RawMessage `json:"attachment"`
	Offloaded  bool            `json:"offloaded"`
}

func sidebandMessageID(id string) *acpsdk.MessageId {
	if id == "" {
		return nil
	}
	mid := acpsdk.MessageId(id)
	return &mid
}

// sidebandTranscriptUpdates converts DSH durable log events into the same ACP
// session updates that the live bridge emits, so replay reuses the existing
// transcript fold and item taxonomy. Unsupported event/block types are
// ignored for forward compatibility.
func sidebandTranscriptUpdates(events []sidebandTranscriptEvent) []acpsdk.SessionUpdate {
	var updates []acpsdk.SessionUpdate
	for _, event := range events {
		switch event.Type {
		case "user/message":
			msg, text, ok := sidebandParseUserMessage(event.Data)
			if !ok {
				continue
			}
			updates = append(updates, acpsdk.SessionUpdate{
				UserMessageChunk: &acpsdk.SessionUpdateUserMessageChunk{
					Content:   acpsdk.TextBlock(text),
					MessageId: sidebandMessageID(msg.ID),
				},
			})
		case "assistant/message":
			var data struct {
				Message sidebandTranscriptMessage `json:"message"`
			}
			if err := json.Unmarshal(event.Data, &data); err != nil {
				continue
			}
			messageID := sidebandMessageID(data.Message.ID)
			for _, block := range data.Message.Content {
				switch block.Type {
				case "reasoning":
					if block.Text == "" {
						continue
					}
					updates = append(updates, acpsdk.SessionUpdate{
						AgentThoughtChunk: &acpsdk.SessionUpdateAgentThoughtChunk{
							Content:   acpsdk.TextBlock(block.Text),
							MessageId: messageID,
						},
					})
				case "text":
					if block.Text == "" {
						continue
					}
					updates = append(updates, acpsdk.SessionUpdate{
						AgentMessageChunk: &acpsdk.SessionUpdateAgentMessageChunk{
							Content:   acpsdk.TextBlock(block.Text),
							MessageId: messageID,
						},
					})
				}
			}
		case "tool/call":
			var data struct {
				CallID    string `json:"callId"`
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			}
			if err := json.Unmarshal(event.Data, &data); err != nil || data.CallID == "" {
				continue
			}
			name := data.Name
			var namePtr *string
			if name != "" {
				namePtr = &name
			}
			updates = append(updates, acpsdk.SessionUpdate{
				ToolCall: &acpsdk.SessionUpdateToolCall{
					ToolCallId: acpsdk.ToolCallId(data.CallID),
					Title:      name,
					Name:       namePtr,
					RawInput:   sidebandToolArguments(data.Arguments),
				},
			})
		case "tool/result":
			var data struct {
				Message sidebandTranscriptMessage `json:"message"`
			}
			if err := json.Unmarshal(event.Data, &data); err != nil {
				continue
			}
			msg := data.Message
			callID := msg.ToolCallID
			if callID == "" {
				callID = msg.Source.CallID
			}
			if callID == "" {
				continue
			}
			status := acpsdk.ToolCallStatusCompleted
			if msg.IsError {
				status = acpsdk.ToolCallStatusFailed
			}
			update := &acpsdk.SessionToolCallUpdate{
				ToolCallId: acpsdk.ToolCallId(callID),
				Status:     acpsdk.PatchSet(status),
			}
			if content := sidebandToolResultContent(msg.Content); len(content) > 0 {
				update.Content = acpsdk.PatchSet(content)
			}
			updates = append(updates, acpsdk.SessionUpdate{ToolCallUpdate: update})
		}
	}
	return updates
}

// sidebandParseUserMessage decodes a durable user/message payload into its
// message envelope and flattened text content. Only user-facing messages
// (source.kind "user" or "retry") are rendered; DSH also records injected
// runtime context and plan-mode notices as role=user messages addressed to
// the model, and those stay internal to the agent.
func sidebandParseUserMessage(data json.RawMessage) (sidebandTranscriptMessage, string, bool) {
	var msg sidebandTranscriptMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		return sidebandTranscriptMessage{}, "", false
	}
	if msg.Role != "" && msg.Role != "user" {
		return sidebandTranscriptMessage{}, "", false
	}
	if !sidebandUserSourceFacing(msg.Source.Kind) {
		return sidebandTranscriptMessage{}, "", false
	}
	text := sidebandUserMessageText(msg.Content)
	if strings.TrimSpace(text) == "" {
		return sidebandTranscriptMessage{}, "", false
	}
	return msg, text, true
}

// sidebandUserSourceFacing reports whether a durable user/message source kind
// represents a user-facing prompt. Every other kind, including injected
// runtime context, plan-mode notices, and unknown or missing sources, is
// internal to the agent and never rendered as a chat message.
func sidebandUserSourceFacing(kind string) bool {
	switch strings.TrimSpace(kind) {
	case "user", "retry":
		return true
	default:
		return false
	}
}

// sidebandLiveUserMessage converts a live durable user/message session event
// into an internal user message with the event's stable message ID.
func sidebandLiveUserMessage(sessionID string, event sideband.SessionEvent) (message.Message, bool) {
	if sessionID == "" || event.Type != "user/message" {
		return message.Message{}, false
	}
	parsed, text, ok := sidebandParseUserMessage(event.Data)
	if !ok {
		return message.Message{}, false
	}
	id := strings.TrimSpace(parsed.ID)
	if id == "" {
		return message.Message{}, false
	}
	createdAt := sidebandMillisToUnix(event.Time)
	if createdAt == 0 {
		createdAt = time.Now().Unix()
	}
	return message.Message{
		ID:        id,
		Role:      message.User,
		SessionID: sessionID,
		Parts:     []message.ContentPart{message.TextContent{Text: text}},
		CreatedAt: createdAt,
		UpdatedAt: createdAt,
	}, true
}

func sidebandUserMessageText(blocks []sidebandContentBlock) string {
	parts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		switch block.Type {
		case "text":
			if block.Text != "" {
				parts = append(parts, block.Text)
			}
		case "image":
			parts = append(parts, sidebandAttachmentMarker("Image", block, "image"))
		case "file":
			parts = append(parts, sidebandAttachmentMarker("File", block, "file"))
		}
	}
	return strings.Join(parts, "\n")
}

func sidebandAttachmentMarker(kind string, block sidebandContentBlock, fallback string) string {
	var ref struct {
		MediaType string `json:"mediaType"`
		Name      string `json:"name"`
	}
	_ = json.Unmarshal(block.Attachment, &ref)
	name := strings.TrimSpace(block.Name)
	if name == "" {
		name = strings.TrimSpace(ref.Name)
	}
	media := strings.TrimSpace(block.MediaType)
	if media == "" {
		media = strings.TrimSpace(ref.MediaType)
	}
	switch {
	case name != "" && media != "":
		return "[" + kind + ": " + name + " (" + media + ")]"
	case name != "":
		return "[" + kind + ": " + name + "]"
	case media != "":
		return "[" + kind + ": " + media + "]"
	default:
		return "[" + kind + ": " + fallback + "]"
	}
}

func sidebandToolResultContent(blocks []sidebandContentBlock) []acpsdk.ToolCallContent {
	out := make([]acpsdk.ToolCallContent, 0, len(blocks))
	for _, block := range blocks {
		var text string
		switch block.Type {
		case "text":
			text = block.Text
		case "image":
			text = sidebandAttachmentMarker("Image", block, "image")
		case "file":
			text = sidebandAttachmentMarker("File", block, "file")
		default:
			continue
		}
		if text == "" {
			continue
		}
		out = append(out, acpsdk.ToolCallContent{
			Content: &acpsdk.ToolCallContentContent{
				Type:    "content",
				Content: acpsdk.TextBlock(text),
			},
		})
	}
	return out
}

func sidebandToolArguments(arguments string) json.RawMessage {
	if strings.TrimSpace(arguments) == "" {
		return nil
	}
	if json.Valid([]byte(arguments)) {
		return json.RawMessage(arguments)
	}
	encoded, err := json.Marshal(arguments)
	if err != nil {
		return nil
	}
	return json.RawMessage(encoded)
}

func sidebandTranscriptRenderable(events []sidebandTranscriptEvent) bool {
	for _, event := range events {
		switch event.Type {
		case "user/message", "assistant/message", "tool/call", "tool/result":
			return true
		}
	}
	return false
}

func (w *ACPWorkspace) setSidebandTranscriptState(sessionID string, partial bool, cursor int64, messageCount int) {
	if sessionID == "" {
		return
	}
	w.sidebandSessionMu.Lock()
	if w.sidebandTranscripts == nil {
		w.sidebandTranscripts = make(map[string]sidebandTranscriptState)
	}
	w.sidebandTranscripts[sessionID] = sidebandTranscriptState{
		partial:      partial,
		cursor:       cursor,
		messageCount: messageCount,
	}
	w.sidebandSessionMu.Unlock()
}

func (w *ACPWorkspace) sidebandTranscriptState(sessionID string) (sidebandTranscriptState, bool) {
	w.sidebandSessionMu.Lock()
	defer w.sidebandSessionMu.Unlock()
	state, ok := w.sidebandTranscripts[sessionID]
	return state, ok
}

// loadSidebandTranscript folds converted updates through the existing replay
// path, replaces the session transcript, marks the cache dirty, and (when
// notify is true) emits Deleted/Created message events for the UI. It returns
// the number of rendered messages and whether a usable transcript was loaded.
func (w *ACPWorkspace) loadSidebandTranscript(sessionID string, events []sidebandTranscriptEvent, notify bool) (int, bool) {
	updates := sidebandTranscriptUpdates(events)
	if len(updates) == 0 {
		return 0, false
	}
	w.mu.Lock()
	oldMessages := append([]message.Message(nil), w.messages[sessionID]...)
	oldItems := append([]Item(nil), w.items[sessionID]...)
	oldItemSeq, hadItemSeq := w.itemSeq[sessionID]
	oldTurnSeq, hadTurnSeq := w.turnSeq[sessionID]
	oldReplay := w.replay[sessionID]
	oldLoaded := w.loaded[sessionID]
	oldTurnStarts := w.turnStartIDs[sessionID]
	oldReplayTurnID := w.replayTurnIDs[sessionID]
	w.messages[sessionID] = nil
	delete(w.turnStartIDs, sessionID)
	w.resetItemStateLocked(sessionID)
	delete(w.files, sessionID)
	w.replay[sessionID] = true
	w.mu.Unlock()

	for _, update := range updates {
		w.applyUpdate(sessionID, update, false)
	}

	w.mu.Lock()
	w.replay[sessionID] = false
	delete(w.replayTurnIDs, sessionID)
	newMessages := append([]message.Message(nil), w.messages[sessionID]...)
	if len(newMessages) == 0 {
		// Nothing renderable was produced: restore the previous transcript
		// instead of wiping a cache or partial sideband snapshot.
		w.messages[sessionID] = oldMessages
		if oldItems != nil {
			w.items[sessionID] = oldItems
		} else {
			delete(w.items, sessionID)
		}
		if hadItemSeq {
			w.itemSeq[sessionID] = oldItemSeq
		} else {
			delete(w.itemSeq, sessionID)
		}
		if hadTurnSeq {
			w.turnSeq[sessionID] = oldTurnSeq
		} else {
			delete(w.turnSeq, sessionID)
		}
		if oldTurnStarts != nil {
			w.turnStartIDs[sessionID] = oldTurnStarts
		}
		if oldReplayTurnID != "" {
			w.replayTurnIDs[sessionID] = oldReplayTurnID
		}
		w.replay[sessionID] = oldReplay
		w.loaded[sessionID] = oldLoaded
		w.mu.Unlock()
		return 0, false
	}
	w.loaded[sessionID] = true
	w.mu.Unlock()

	if todos, touched := sidebandTodosFromTranscript(events); touched {
		w.applySidebandTodos(sessionID, todos, notify, true)
	}
	w.markTranscriptDirty(sessionID)
	if notify {
		for _, old := range oldMessages {
			w.emit(pubsub.Event[message.Message]{
				Type:    pubsub.DeletedEvent,
				Payload: message.Message{ID: old.ID, SessionID: sessionID},
			})
		}
		for _, msg := range newMessages {
			w.emit(pubsub.Event[message.Message]{
				Type:    pubsub.CreatedEvent,
				Payload: msg,
			})
		}
	}
	return len(newMessages), true
}

// refreshCurrentSidebandTranscriptOnAttach attempts one snapshot refresh for
// the current session after reconnect when its transcript is empty or was
// loaded partially. It leaves a transcript that changed in the meantime
// alone, and it does not replay a full journal (snapshot-only semantics).
func (w *ACPWorkspace) refreshCurrentSidebandTranscriptOnAttach(client *sideband.Client) {
	if client == nil || !sidebandSessionsAvailableFor(client) || !w.sidebandClientActive(client) {
		return
	}
	w.mu.Lock()
	sessionID := w.current
	loaded := sessionID != "" && w.loaded[sessionID]
	messageCount := len(w.messages[sessionID])
	w.mu.Unlock()
	if sessionID == "" || !loaded {
		return
	}
	state, hasState := w.sidebandTranscriptState(sessionID)
	needsRefresh := messageCount == 0 || (hasState && state.partial && messageCount == state.messageCount)
	if !needsRefresh {
		return
	}
	ctx := w.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, sidebandTranscriptRefreshTimeout)
	events, partial, cursor, err := w.fetchSidebandTranscript(reqCtx, client, sessionID)
	cancel()
	if err != nil {
		if !sidebandSessionCallQuiet(err) {
			slog.Debug("Sideband transcript refresh failed", "sessionId", sessionID, "error", err)
		}
		return
	}
	if !w.sidebandClientActive(client) {
		return
	}
	w.mu.Lock()
	if w.current != sessionID || !w.loaded[sessionID] || len(w.messages[sessionID]) != messageCount {
		w.mu.Unlock()
		return
	}
	w.mu.Unlock()
	if !sidebandTranscriptRenderable(events) {
		return
	}
	count, ok := w.loadSidebandTranscript(sessionID, events, true)
	if !ok {
		return
	}
	w.setSidebandTranscriptState(sessionID, partial, cursor, count)
}
