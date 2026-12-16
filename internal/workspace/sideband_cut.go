package workspace

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/sideband"
)

const (
	sidebandSessionCutFeature = "session-cut"
	sidebandSessionCutMethod  = "sessions.cut"

	sidebandSessionCutModeFork        = "fork"
	sidebandSessionCutModeRewind      = "rewind"
	sidebandSessionCutModeForkSession = "fork-session"
)

type sidebandSessionCutParams struct {
	SessionID string `json:"sessionId"`
	MessageID string `json:"messageId,omitempty"`
	Mode      string `json:"mode"`
}

type sidebandSessionCutResult struct {
	SessionID       string `json:"sessionId"`
	ParentSessionID string `json:"parentSessionId"`
	Title           string `json:"title"`
	Cwd             string `json:"cwd"`
	Prompt          string `json:"prompt"`
}

// SidebandSessionCutAvailable reports whether the active sideband connection
// negotiated the ready session-cut feature with usable services.
func (w *ACPWorkspace) SidebandSessionCutAvailable() bool {
	return w.SidebandFeatureAvailable(sidebandSessionCutFeature)
}

// sidebandSessionCutClient returns the active client when the session-cut
// feature is negotiated and its services are available. A missing client or
// feature reports both the honest ACP-unsupported error and the sideband
// feature-unavailable sentinel so callers can classify either way.
func (w *ACPWorkspace) sidebandSessionCutClient() (*sideband.Client, error) {
	w.sideband.mu.Lock()
	client := w.sideband.client
	w.sideband.mu.Unlock()
	if client == nil {
		return nil, fmt.Errorf("session cut unavailable: %w: %w: sideband client is not connected",
			ErrACPUnsupported, sideband.ErrFeatureUnavailable)
	}
	if !sidebandClientFeatureAvailable(client, sidebandSessionCutFeature) {
		return nil, fmt.Errorf("session cut unavailable: %w: %w: sideband %s feature is not available",
			ErrACPUnsupported, sideband.ErrFeatureUnavailable, sidebandSessionCutFeature)
	}
	return client, nil
}

// cutSession calls sideband sessions.cut with the negotiated mode and message
// anchor, then registers the returned child stub without copying the parent
// transcript. The source session is never modified; the child's canonical
// transcript is loaded later through ACP session/resume plus sideband replay.
func (w *ACPWorkspace) cutSession(ctx context.Context, sessionID, messageID, mode string) (sidebandSessionCutResult, error) {
	client, err := w.sidebandSessionCutClient()
	if err != nil {
		return sidebandSessionCutResult{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sessionID = strings.TrimSpace(sessionID)
	messageID = strings.TrimSpace(messageID)
	if mode == sidebandSessionCutModeFork || mode == sidebandSessionCutModeRewind {
		messageID = w.translateCutMessageID(sessionID, messageID)
	} else {
		messageID = ""
	}
	params := sidebandSessionCutParams{
		SessionID: sessionID,
		MessageID: messageID,
		Mode:      mode,
	}
	var result sidebandSessionCutResult
	if err := client.Call(ctx, sidebandSessionCutMethod, params, &result); err != nil {
		return sidebandSessionCutResult{}, fmt.Errorf("sideband %s (%s): %w", sidebandSessionCutMethod, mode, err)
	}
	result.SessionID = strings.TrimSpace(result.SessionID)
	if result.SessionID == "" {
		return sidebandSessionCutResult{}, fmt.Errorf("sideband %s (%s): agent returned an empty session ID",
			sidebandSessionCutMethod, mode)
	}
	if result.SessionID == sessionID {
		return sidebandSessionCutResult{}, fmt.Errorf("sideband %s (%s): agent returned the source session ID %q",
			sidebandSessionCutMethod, mode, result.SessionID)
	}
	if result.ParentSessionID == "" {
		result.ParentSessionID = sessionID
	}
	return result, nil
}

// registerCutChild adds or updates the returned child session stub in the
// local session map and order. It deliberately does not copy parent messages
// or turn items: the child is persisted by the server and loaded through ACP
// resume plus sideband transcript replay.
func (w *ACPWorkspace) registerCutChild(parentSessionID string, result sidebandSessionCutResult, mode string) session.Session {
	id := result.SessionID
	now := time.Now().Unix()

	w.mu.Lock()
	parent, parentKnown := w.sessions[parentSessionID]
	child, known := w.sessions[id]
	if !known || child.ID == "" {
		child = session.Session{ID: id}
	}
	if child.CreatedAt == 0 {
		child.CreatedAt = now
	}
	child.UpdatedAt = now
	title := strings.TrimSpace(result.Title)
	if title == "" {
		title = cutChildFallbackTitle(parent, parentKnown, mode, id)
	}
	if title != "" {
		child.Title = title
	}
	if cwd := strings.TrimSpace(result.Cwd); cwd != "" {
		child.Cwd = cwd
	} else if child.Cwd == "" && parentKnown && strings.TrimSpace(parent.Cwd) != "" {
		child.Cwd = parent.Cwd
	}
	if parentID := strings.TrimSpace(result.ParentSessionID); parentID != "" {
		child.ParentSessionID = parentID
	} else if child.ParentSessionID == "" {
		child.ParentSessionID = parentSessionID
	}
	if w.sessions == nil {
		w.sessions = make(map[string]session.Session)
	}
	w.sessions[id] = child
	w.addSessionOrderLocked(id)
	if w.messages == nil {
		w.messages = make(map[string][]message.Message)
	}
	if _, ok := w.messages[id]; !ok {
		w.messages[id] = nil
	}
	if w.loaded == nil {
		w.loaded = make(map[string]bool)
	}
	if w.replay == nil {
		w.replay = make(map[string]bool)
	}
	w.loaded[id] = false
	w.replay[id] = false
	if w.cutChildren == nil {
		w.cutChildren = make(map[string]bool)
	}
	w.cutChildren[id] = true
	w.mu.Unlock()

	eventType := pubsub.CreatedEvent
	if known {
		eventType = pubsub.UpdatedEvent
	}
	w.emit(pubsub.Event[session.Session]{Type: eventType, Payload: child})
	return child
}

// cutChildFallbackTitle derives a stable placeholder title when the server
// did not supply one, mirroring the plugin's naming conventions.
func cutChildFallbackTitle(parent session.Session, parentKnown bool, mode, childID string) string {
	parentTitle := strings.TrimSpace(parent.Title)
	if parentKnown {
		switch mode {
		case sidebandSessionCutModeFork:
			if parentTitle != "" {
				return parentTitle + " (fork)"
			}
			return "Fork: " + childID
		case sidebandSessionCutModeRewind:
			if parentTitle != "" {
				return parentTitle + " (rewind)"
			}
			return "Rewind: " + childID
		case sidebandSessionCutModeForkSession:
			if parentTitle != "" {
				return "Fork: " + parentTitle
			}
			return "Fork: " + childID
		}
	}
	if mode == sidebandSessionCutModeForkSession {
		if parentTitle != "" {
			return "Fork: " + parentTitle
		}
		return "Forked session"
	}
	if parentTitle != "" {
		if mode == sidebandSessionCutModeRewind {
			return parentTitle + " (rewind)"
		}
		return parentTitle + " (fork)"
	}
	return "Forked session"
}

// confirmCutChild retires the defensive disposed guard for a cut child once
// the child has been loaded successfully.
func (w *ACPWorkspace) confirmCutChild(sessionID string) {
	if sessionID == "" {
		return
	}
	w.mu.Lock()
	delete(w.cutChildren, sessionID)
	w.mu.Unlock()
}

// handleSidebandSessionDisposed removes a disposed session from the local
// list. A freshly returned cut child is protected from a stray disposed
// notification until it has been loaded once.
func (w *ACPWorkspace) handleSidebandSessionDisposed(sessionID string) {
	if sessionID == "" {
		return
	}
	w.mu.Lock()
	if w.cutChildren[sessionID] {
		w.mu.Unlock()
		return
	}
	_, known := w.sessions[sessionID]
	if known {
		delete(w.sessions, sessionID)
		delete(w.acpSessionFields, sessionID)
	}
	w.removeSessionOrderLocked(sessionID)
	delete(w.localUserPrompts, sessionID)
	delete(w.userMessageIDMap, sessionID)
	delete(w.nativeUserMessageIDs, sessionID)
	w.mu.Unlock()
	w.forgetSidebandSession(sessionID)
	if known {
		w.emit(pubsub.Event[session.Session]{Type: pubsub.DeletedEvent, Payload: session.Session{ID: sessionID}})
	}
}
