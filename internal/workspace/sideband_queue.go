package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"

	"github.com/charmbracelet/crush/internal/sideband"
)

const (
	sidebandQueueFeature = "queue"
	sidebandQueueChannel = "queue"

	sidebandQueueListMethod    = "queue.list"
	sidebandQueueSubmitMethod  = "queue.submit"
	sidebandQueueUpdateMethod  = "queue.update"
	sidebandQueueClearMethod   = "queue.clear"
	sidebandQueueUpdatedMethod = "queue/updated"
)

type sidebandQueueContentPartView struct {
	Type       string `json:"type"`
	Text       string `json:"text,omitempty"`
	MediaType  string `json:"mediaType,omitempty"`
	Data       string `json:"data,omitempty"`
	Name       string `json:"name,omitempty"`
	Attachment *struct {
		ID        string `json:"id"`
		MediaType string `json:"mediaType"`
		Name      string `json:"name"`
	} `json:"attachment,omitempty"`
}

type sidebandQueueAttachmentView struct {
	Type         string `json:"type"`
	AttachmentID string `json:"attachmentId"`
	MediaType    string `json:"mediaType"`
	Name         string `json:"name"`
	Bytes        int64  `json:"bytes"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
}

type sidebandQueueSummaryView struct {
	Text        string                        `json:"text"`
	Attachments []sidebandQueueAttachmentView `json:"attachments"`
	BlockTypes  []string                      `json:"blockTypes"`
}

type sidebandQueueSourceView struct {
	Kind string `json:"kind"`
	Form string `json:"form"`
}

type sidebandQueueItemView struct {
	ID        string                         `json:"id"`
	Placement string                         `json:"placement"`
	Mode      string                         `json:"mode"`
	RPCID     string                         `json:"rpcId"`
	Source    *sidebandQueueSourceView       `json:"source"`
	Internal  bool                           `json:"internal"`
	Ordinal   *int                           `json:"ordinal"`
	CreatedAt int64                          `json:"createdAt"`
	Content   []sidebandQueueContentPartView `json:"content"`
	Summary   *sidebandQueueSummaryView      `json:"summary"`
}

type sidebandQueueSnapshotView struct {
	SessionID string                  `json:"sessionId"`
	Running   bool                    `json:"running"`
	NextTurn  []sidebandQueueItemView `json:"nextTurn"`
	NextStep  []sidebandQueueItemView `json:"nextStep"`
	Items     []sidebandQueueItemView `json:"items"`
	Seq       int64                   `json:"seq"`
}

type sidebandQueueSubmitParams struct {
	SessionID string                         `json:"sessionId"`
	Mode      string                         `json:"mode,omitempty"`
	Content   []sidebandQueueContentPartView `json:"content"`
}

type sidebandQueueSubmitResult struct {
	Accepted  bool                       `json:"accepted"`
	SessionID string                     `json:"sessionId"`
	RequestID string                     `json:"requestId"`
	ItemID    string                     `json:"itemId"`
	Mode      string                     `json:"mode"`
	Duplicate bool                       `json:"duplicate"`
	Queue     *sidebandQueueSnapshotView `json:"queue"`
}

type sidebandQueueUpdateResult struct {
	Accepted  bool                       `json:"accepted"`
	SessionID string                     `json:"sessionId"`
	ItemID    string                     `json:"itemId"`
	Action    string                     `json:"action"`
	Queue     *sidebandQueueSnapshotView `json:"queue"`
}

type sidebandQueueClearResult struct {
	Accepted  bool                       `json:"accepted"`
	SessionID string                     `json:"sessionId"`
	Cleared   int                        `json:"cleared"`
	Queue     *sidebandQueueSnapshotView `json:"queue"`
}

// SidebandQueueAvailable reports whether the active sideband connection
// negotiated the ready queue feature and subscribed to its channel.
func (w *ACPWorkspace) SidebandQueueAvailable() bool {
	return w.SidebandFeatureAvailable(sidebandQueueFeature)
}

// QueueAvailable reports whether the native sideband queue can currently be
// listed and controlled.
func (w *ACPWorkspace) QueueAvailable() bool {
	return w.SidebandQueueAvailable()
}

func (w *ACPWorkspace) sidebandQueueClient() *sideband.Client {
	w.sideband.mu.Lock()
	client := w.sideband.client
	w.sideband.mu.Unlock()
	if client == nil || !sidebandClientFeatureAvailable(client, sidebandQueueFeature) {
		return nil
	}
	return client
}

func (w *ACPWorkspace) sidebandQueueUnavailableErr() error {
	if !w.SidebandQueueAvailable() {
		return fmt.Errorf("%w: %s", sideband.ErrFeatureUnavailable, sidebandQueueFeature)
	}
	return sideband.ErrDisconnected
}

// QueueItems returns the cached user-facing native queue items for
// sessionID. It implements [QueueHost] and performs no IO.
func (w *ACPWorkspace) QueueItems(sessionID string) []QueueItem {
	if sessionID == "" || !w.SidebandQueueAvailable() {
		return nil
	}
	w.sidebandQueueMu.Lock()
	defer w.sidebandQueueMu.Unlock()
	snapshot, ok := w.sidebandQueues[sessionID]
	if !ok {
		return nil
	}
	return filterUserQueueItems(snapshot.Items)
}

// filterUserQueueItems clones only the user-facing items while preserving
// their delivery order.
func filterUserQueueItems(items []QueueItem) []QueueItem {
	if len(items) == 0 {
		return nil
	}
	out := make([]QueueItem, 0, len(items))
	for _, item := range items {
		if !item.UserFacing() {
			continue
		}
		out = append(out, cloneQueueItem(item))
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cloneQueueItems(items []QueueItem) []QueueItem {
	if len(items) == 0 {
		return nil
	}
	out := make([]QueueItem, len(items))
	for i, item := range items {
		out[i] = cloneQueueItem(item)
	}
	return out
}

func cloneQueueItem(item QueueItem) QueueItem {
	item.Content = append([]QueueContentPart(nil), item.Content...)
	item.Summary.Attachments = append([]QueueAttachmentSummary(nil), item.Summary.Attachments...)
	item.Summary.BlockTypes = append([]string(nil), item.Summary.BlockTypes...)
	return item
}

func cloneQueueSnapshot(snapshot QueueSnapshot) QueueSnapshot {
	snapshot.Items = cloneQueueItems(snapshot.Items)
	return snapshot
}

func queueSnapshotFromView(view sidebandQueueSnapshotView, fallbackSessionID string) QueueSnapshot {
	sessionID := strings.TrimSpace(view.SessionID)
	if sessionID == "" {
		sessionID = fallbackSessionID
	}
	rawItems := view.Items
	if rawItems == nil {
		rawItems = make([]sidebandQueueItemView, 0, len(view.NextTurn)+len(view.NextStep))
		rawItems = append(rawItems, view.NextTurn...)
		rawItems = append(rawItems, view.NextStep...)
	}
	snapshot := QueueSnapshot{
		SessionID: sessionID,
		Running:   view.Running,
		Seq:       view.Seq,
		Items:     make([]QueueItem, 0, len(rawItems)),
	}
	for index, raw := range rawItems {
		item := queueItemFromView(raw, sessionID, index)
		item.Seq = view.Seq
		snapshot.Items = append(snapshot.Items, item)
	}
	if len(snapshot.Items) == 0 {
		snapshot.Items = nil
	}
	return snapshot
}

func queueItemFromView(view sidebandQueueItemView, sessionID string, index int) QueueItem {
	ordinal := index
	if view.Ordinal != nil {
		ordinal = *view.Ordinal
	}
	placement := strings.TrimSpace(view.Placement)
	if placement == "" {
		placement = QueuePlacementQueued
	}
	mode := strings.TrimSpace(view.Mode)
	if mode == "" {
		switch placement {
		case QueuePlacementQueued:
			mode = QueueModeQueue
		case QueuePlacementSteering:
			mode = QueueModeSteer
		default:
			mode = placement
		}
	}
	item := QueueItem{
		ID:        view.ID,
		SessionID: sessionID,
		Placement: placement,
		Mode:      mode,
		RPCID:     view.RPCID,
		Internal:  view.Internal,
		Ordinal:   ordinal,
		CreatedAt: unixMillisTime(view.CreatedAt),
	}
	if view.Source != nil {
		item.SourceKind = strings.TrimSpace(view.Source.Kind)
		item.SourceForm = strings.TrimSpace(view.Source.Form)
	}
	item.Content = make([]QueueContentPart, 0, len(view.Content))
	for _, part := range view.Content {
		converted := QueueContentPart{
			Type:      part.Type,
			Text:      part.Text,
			MediaType: part.MediaType,
			Data:      part.Data,
			Name:      part.Name,
		}
		if part.Attachment != nil {
			converted.AttachmentID = part.Attachment.ID
			if converted.MediaType == "" {
				converted.MediaType = part.Attachment.MediaType
			}
			if converted.Name == "" {
				converted.Name = part.Attachment.Name
			}
		}
		item.Content = append(item.Content, converted)
	}
	if view.Summary != nil {
		item.Summary = QueueItemSummary{
			Text:       view.Summary.Text,
			BlockTypes: append([]string(nil), view.Summary.BlockTypes...),
		}
		for _, attachment := range view.Summary.Attachments {
			item.Summary.Attachments = append(item.Summary.Attachments, QueueAttachmentSummary{
				Type:         attachment.Type,
				AttachmentID: attachment.AttachmentID,
				MediaType:    attachment.MediaType,
				Name:         attachment.Name,
				Bytes:        attachment.Bytes,
				Width:        attachment.Width,
				Height:       attachment.Height,
			})
		}
	}
	// Fill in a missing summary from the content parts so the UI always has
	// a text preview and block-type list to render.
	if len(item.Content) > 0 {
		var text strings.Builder
		if len(item.Summary.BlockTypes) == 0 {
			item.Summary.BlockTypes = make([]string, 0, len(item.Content))
		}
		for _, part := range item.Content {
			if part.Type == "text" {
				if text.Len() > 0 {
					text.WriteString("\n")
				}
				text.WriteString(part.Text)
			}
			if (view.Summary == nil || len(view.Summary.BlockTypes) == 0) && part.Type != "" {
				item.Summary.BlockTypes = append(item.Summary.BlockTypes, part.Type)
			}
			if (view.Summary == nil || len(view.Summary.Attachments) == 0) && part.Type != "" && part.Type != "text" {
				item.Summary.Attachments = append(item.Summary.Attachments, QueueAttachmentSummary{
					Type:         part.Type,
					AttachmentID: part.AttachmentID,
					MediaType:    part.MediaType,
					Name:         part.Name,
				})
			}
		}
		if strings.TrimSpace(item.Summary.Text) == "" {
			item.Summary.Text = text.String()
		}
	}
	return item
}

func queueContentPartsToView(parts []QueueContentPart) []sidebandQueueContentPartView {
	out := make([]sidebandQueueContentPartView, 0, len(parts))
	for _, part := range parts {
		view := sidebandQueueContentPartView{
			Type:      part.Type,
			Text:      part.Text,
			MediaType: part.MediaType,
			Data:      part.Data,
			Name:      part.Name,
		}
		if view.Type == "" {
			view.Type = "text"
		}
		if part.AttachmentID != "" {
			view.Attachment = &struct {
				ID        string `json:"id"`
				MediaType string `json:"mediaType"`
				Name      string `json:"name"`
			}{ID: part.AttachmentID, MediaType: part.MediaType, Name: part.Name}
		}
		out = append(out, view)
	}
	return out
}

func (w *ACPWorkspace) trackSidebandQueueSession(sessionID string) {
	if sessionID == "" {
		return
	}
	w.sidebandQueueMu.Lock()
	if w.sidebandQueueTracked == nil {
		w.sidebandQueueTracked = make(map[string]bool)
	}
	w.sidebandQueueTracked[sessionID] = true
	w.sidebandQueueMu.Unlock()
}

func (w *ACPWorkspace) nextSidebandQueueGen(sessionID string) uint64 {
	w.sidebandQueueMu.Lock()
	defer w.sidebandQueueMu.Unlock()
	if w.sidebandQueueGen == nil {
		w.sidebandQueueGen = make(map[string]uint64)
	}
	w.sidebandQueueGen[sessionID]++
	return w.sidebandQueueGen[sessionID]
}

// applySidebandQueueSnapshot stores one snapshot and emits QueueUpdate when
// the cached state changed (or force is set). When checkGen is true a stale
// list response whose generation moved on is discarded.
func (w *ACPWorkspace) applySidebandQueueSnapshot(sessionID string, snapshot QueueSnapshot, force bool, expectedGen uint64, checkGen bool) bool {
	if sessionID == "" {
		return false
	}
	snapshot.SessionID = sessionID
	snapshot = cloneQueueSnapshot(snapshot)
	for i := range snapshot.Items {
		if snapshot.Items[i].SessionID == "" {
			snapshot.Items[i].SessionID = sessionID
		}
		snapshot.Items[i].Seq = snapshot.Seq
	}
	w.sidebandQueueMu.Lock()
	if checkGen && w.sidebandQueueGen[sessionID] != expectedGen {
		w.sidebandQueueMu.Unlock()
		return false
	}
	if w.sidebandQueues == nil {
		w.sidebandQueues = make(map[string]QueueSnapshot)
	}
	if w.sidebandQueueTracked == nil {
		w.sidebandQueueTracked = make(map[string]bool)
	}
	w.sidebandQueueTracked[sessionID] = true
	if w.sidebandQueueGen == nil {
		w.sidebandQueueGen = make(map[string]uint64)
	}
	w.sidebandQueueGen[sessionID]++
	previous, existed := w.sidebandQueues[sessionID]
	w.sidebandQueues[sessionID] = snapshot
	changed := !existed || !reflect.DeepEqual(previous, snapshot)
	w.sidebandQueueMu.Unlock()
	if changed || force {
		w.emit(QueueUpdate{SessionID: sessionID})
	}
	return true
}

// handleSidebandQueueUpdated processes one queue/updated replacement snapshot
// notification on the sideband read loop.
func (w *ACPWorkspace) handleSidebandQueueUpdated(params json.RawMessage) {
	var view sidebandQueueSnapshotView
	if err := json.Unmarshal(params, &view); err != nil {
		slog.Debug("Sideband: ignoring malformed queue/updated notification", "error", err)
		return
	}
	sessionID := strings.TrimSpace(view.SessionID)
	if sessionID == "" {
		return
	}
	w.applySidebandQueueSnapshot(sessionID, queueSnapshotFromView(view, sessionID), false, 0, false)
}

// RefreshQueue fetches the queue snapshot for sessionID through queue.list
// and updates the cache. It implements [QueueHost].
func (w *ACPWorkspace) RefreshQueue(ctx context.Context, sessionID string) error {
	if strings.TrimSpace(sessionID) == "" {
		return fmt.Errorf("sideband: queue session id is required")
	}
	w.trackSidebandQueueSession(sessionID)
	if ctx == nil {
		ctx = context.Background()
	}
	client := w.sidebandQueueClient()
	if client == nil {
		return w.sidebandQueueUnavailableErr()
	}
	gen := w.nextSidebandQueueGen(sessionID)
	var result sidebandQueueSnapshotView
	if err := client.Call(ctx, sidebandQueueListMethod, map[string]any{"sessionId": sessionID}, &result); err != nil {
		return err
	}
	w.sideband.mu.Lock()
	active := w.sideband.client == client
	w.sideband.mu.Unlock()
	if !active {
		return sideband.ErrDisconnected
	}
	w.applySidebandQueueSnapshot(sessionID, queueSnapshotFromView(result, sessionID), true, gen, true)
	return nil
}

// requestSidebandQueueRefresh refreshes one loaded session's queue off the
// caller goroutine when the sideband queue feature is available.
func (w *ACPWorkspace) requestSidebandQueueRefresh(sessionID string) {
	if sessionID == "" {
		return
	}
	w.mu.Lock()
	loaded := w.loaded[sessionID]
	w.mu.Unlock()
	if !loaded {
		return
	}
	w.trackSidebandQueueSession(sessionID)
	if w.sidebandQueueClient() == nil {
		return
	}
	go func() {
		ctx := w.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		if err := w.RefreshQueue(ctx, sessionID); err != nil &&
			!errors.Is(err, context.Canceled) &&
			!errors.Is(err, sideband.ErrFeatureUnavailable) &&
			!errors.Is(err, sideband.ErrDisconnected) &&
			!errors.Is(err, sideband.ErrClosed) {
			slog.Debug("Sideband queue.list failed", "sessionId", sessionID, "error", err)
		}
	}()
}

// refreshSidebandQueueOnAttach refreshes the sessions the UI asked about
// before, so a reconnect catches up without a fresh session switch.
func (w *ACPWorkspace) refreshSidebandQueueOnAttach() {
	if !w.SidebandQueueAvailable() || w.ctx == nil {
		return
	}
	w.mu.Lock()
	current := w.current
	w.mu.Unlock()
	w.sidebandQueueMu.Lock()
	if current != "" {
		if w.sidebandQueueTracked == nil {
			w.sidebandQueueTracked = make(map[string]bool)
		}
		w.sidebandQueueTracked[current] = true
	}
	sessions := make([]string, 0, len(w.sidebandQueueTracked))
	for sessionID := range w.sidebandQueueTracked {
		sessions = append(sessions, sessionID)
	}
	w.sidebandQueueMu.Unlock()
	if len(sessions) == 0 {
		return
	}
	ctx := w.ctx
	go func() {
		for _, sessionID := range sessions {
			if ctx.Err() != nil {
				return
			}
			if err := w.RefreshQueue(ctx, sessionID); err != nil {
				if errors.Is(err, context.Canceled) || errors.Is(err, sideband.ErrFeatureUnavailable) {
					return
				}
				if !errors.Is(err, sideband.ErrDisconnected) && !errors.Is(err, sideband.ErrClosed) {
					slog.Debug("Sideband: queue refresh on reconnect failed", "error", err, "sessionId", sessionID)
				}
			}
		}
	}()
}

// clearSidebandQueue drops the cached queue snapshots and announces the
// change so the UI hides stale items after a disconnect.
func (w *ACPWorkspace) clearSidebandQueue() {
	w.sidebandQueueMu.Lock()
	hadQueues := len(w.sidebandQueues) > 0
	w.sidebandQueues = nil
	w.sidebandQueueMu.Unlock()
	if hadQueues {
		w.emit(QueueUpdate{SessionID: ""})
	}
}

// forgetSidebandQueue cleans up cached state for a deleted session.
func (w *ACPWorkspace) forgetSidebandQueue(sessionID string) {
	if sessionID == "" {
		return
	}
	w.sidebandQueueMu.Lock()
	snapshot, existed := w.sidebandQueues[sessionID]
	delete(w.sidebandQueues, sessionID)
	delete(w.sidebandQueueTracked, sessionID)
	delete(w.sidebandQueueGen, sessionID)
	w.sidebandQueueMu.Unlock()
	if existed && len(snapshot.Items) > 0 {
		w.emit(QueueUpdate{SessionID: sessionID})
	}
}

// queueItemIsInternal reports whether itemID is cached as an internal item
// that must not be targeted by queue.update.
func (w *ACPWorkspace) queueItemIsInternal(sessionID, itemID string) bool {
	w.sidebandQueueMu.Lock()
	defer w.sidebandQueueMu.Unlock()
	snapshot, ok := w.sidebandQueues[sessionID]
	if !ok {
		return false
	}
	for _, item := range snapshot.Items {
		if item.ID == itemID {
			return !item.UserFacing()
		}
	}
	return false
}

// SubmitQueueItem enqueues or steers content through queue.submit. It
// implements [QueueHost].
func (w *ACPWorkspace) SubmitQueueItem(ctx context.Context, sessionID string, content []QueueContentPart, mode string) (QueueSubmitResult, error) {
	if strings.TrimSpace(sessionID) == "" {
		return QueueSubmitResult{}, fmt.Errorf("sideband: queue session id is required")
	}
	if mode == "" {
		mode = QueueModeQueue
	}
	if mode != QueueModeQueue && mode != QueueModeSteer {
		return QueueSubmitResult{}, fmt.Errorf("sideband: queue mode must be %q or %q", QueueModeQueue, QueueModeSteer)
	}
	if len(content) == 0 {
		return QueueSubmitResult{}, fmt.Errorf("sideband: queue content is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	client := w.sidebandQueueClient()
	if client == nil {
		return QueueSubmitResult{}, w.sidebandQueueUnavailableErr()
	}
	params := sidebandQueueSubmitParams{
		SessionID: sessionID,
		Mode:      mode,
		Content:   queueContentPartsToView(content),
	}
	var result sidebandQueueSubmitResult
	if err := client.Call(ctx, sidebandQueueSubmitMethod, params, &result); err != nil {
		return QueueSubmitResult{}, err
	}
	if !result.Accepted {
		return QueueSubmitResult{}, fmt.Errorf("sideband: queue.submit was not accepted")
	}
	if result.Queue != nil {
		w.applySidebandQueueSnapshot(sessionID, queueSnapshotFromView(*result.Queue, sessionID), false, 0, false)
	}
	return QueueSubmitResult{
		Accepted:  true,
		RequestID: result.RequestID,
		ItemID:    result.ItemID,
		Mode:      result.Mode,
		Duplicate: result.Duplicate,
	}, nil
}

// UpdateQueueItem edits, removes or steers one pending item through
// queue.update. It implements [QueueHost].
func (w *ACPWorkspace) UpdateQueueItem(ctx context.Context, sessionID, itemID, action string, content []QueueContentPart) error {
	if strings.TrimSpace(sessionID) == "" {
		return fmt.Errorf("sideband: queue session id is required")
	}
	if strings.TrimSpace(itemID) == "" {
		return fmt.Errorf("sideband: queue item id is required")
	}
	switch action {
	case QueueActionEdit:
		if len(content) == 0 {
			return fmt.Errorf("sideband: queue edit content is required")
		}
	case QueueActionRemove, QueueActionSteer:
		if len(content) > 0 {
			return fmt.Errorf("sideband: queue %s does not accept content", action)
		}
	default:
		return fmt.Errorf("sideband: queue action must be %q, %q or %q", QueueActionEdit, QueueActionRemove, QueueActionSteer)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if w.queueItemIsInternal(sessionID, itemID) {
		return fmt.Errorf("sideband: queue item %q is internal and cannot be modified", itemID)
	}
	client := w.sidebandQueueClient()
	if client == nil {
		return w.sidebandQueueUnavailableErr()
	}
	actionPayload := map[string]any{"kind": action}
	if action == QueueActionEdit {
		actionPayload["content"] = queueContentPartsToView(content)
	}
	params := map[string]any{
		"sessionId": sessionID,
		"itemId":    itemID,
		"action":    actionPayload,
	}
	var result sidebandQueueUpdateResult
	if err := client.Call(ctx, sidebandQueueUpdateMethod, params, &result); err != nil {
		return err
	}
	if !result.Accepted {
		return fmt.Errorf("sideband: queue.update was not accepted")
	}
	if result.Queue != nil {
		w.applySidebandQueueSnapshot(sessionID, queueSnapshotFromView(*result.Queue, sessionID), false, 0, false)
	}
	return nil
}

// ClearQueue clears pending user-facing prompts through queue.clear and
// returns the server-reported cleared count. It implements [QueueHost].
func (w *ACPWorkspace) ClearQueue(ctx context.Context, sessionID string) (int, error) {
	if strings.TrimSpace(sessionID) == "" {
		return 0, fmt.Errorf("sideband: queue session id is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	client := w.sidebandQueueClient()
	if client == nil {
		return 0, w.sidebandQueueUnavailableErr()
	}
	var result sidebandQueueClearResult
	if err := client.Call(ctx, sidebandQueueClearMethod, map[string]any{"sessionId": sessionID}, &result); err != nil {
		return 0, err
	}
	if !result.Accepted {
		return 0, fmt.Errorf("sideband: queue.clear was not accepted")
	}
	if result.Queue != nil {
		w.applySidebandQueueSnapshot(sessionID, queueSnapshotFromView(*result.Queue, sessionID), false, 0, false)
	} else {
		w.sidebandQueueMu.Lock()
		previous, existed := w.sidebandQueues[sessionID]
		w.sidebandQueueMu.Unlock()
		if existed {
			empty := QueueSnapshot{SessionID: sessionID, Running: previous.Running}
			w.applySidebandQueueSnapshot(sessionID, empty, false, 0, false)
		}
	}
	return result.Cleared, nil
}

// Ensure QueueHost is implemented by ACPWorkspace.
var _ QueueHost = (*ACPWorkspace)(nil)
