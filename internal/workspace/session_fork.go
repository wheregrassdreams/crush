package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/turnitems"
)

// SessionForkHost is the optional capability for workspaces whose agent can
// fork a session. The command stays visible in the palette even when this is
// unavailable, so the user can discover why: ACP's session/fork method is
// unstable and most agents, DSH included, do not advertise it.
type SessionForkHost interface {
	// CanForkSession reports whether the connected agent advertised
	// sessionCapabilities.fork.
	CanForkSession() bool
	// ForkSession creates a new session from sourceSessionID's context.
	// The returned session is already registered locally.
	ForkSession(ctx context.Context, sessionID string) (session.Session, error)
}

// CanForkSession implements [SessionForkHost]. The sideband session-cut
// feature (mode fork-session) can fork a whole session even when the agent
// does not advertise ACP's unstable session/fork; otherwise the strategy
// table decides.
func (w *ACPWorkspace) CanForkSession() bool {
	if w.SidebandSessionCutAvailable() {
		return true
	}
	strategy, err := w.Resolve(ActionFork)
	return err == nil && strategy.Kind == StrategySessionFork
}

// forkSessionViaSideband forks the whole session through sideband
// sessions.cut mode fork-session. The returned child is only a registered
// stub: its transcript is loaded later through ACP resume and sideband replay,
// never copied from the parent.
func (w *ACPWorkspace) forkSessionViaSideband(ctx context.Context, sessionID string) (session.Session, error) {
	w.mu.Lock()
	_, ok := w.sessions[sessionID]
	w.mu.Unlock()
	if !ok {
		return session.Session{}, fmt.Errorf("fork session %s: session not found", sessionID)
	}
	result, err := w.cutSession(ctx, sessionID, "", sidebandSessionCutModeForkSession)
	if err != nil {
		return session.Session{}, fmt.Errorf("fork session: %w", err)
	}
	return w.registerCutChild(sessionID, result, sidebandSessionCutModeForkSession), nil
}

// ForkSession asks the agent to create a new session from an existing one.
//
// ACP's session/fork is unstable and capability-gated, so it is only called
// when the agent advertised sessionCapabilities.fork. The request carries the
// same working directory, MCP servers, and append-only system prompt that
// session/new uses, because the forked session is a first-class session the
// agent may run tools for.
//
// The fork response contains no transcript replay. This frontend copies the
// parent's local, already-rendered transcript so the UI does not show an
// empty conversation for a session that visibly inherits context. The agent
// remains the source of truth for future turns. The copy is marked dirty so
// the transcript cache persists it like any other rendered transcript.
func (w *ACPWorkspace) ForkSession(ctx context.Context, sessionID string) (session.Session, error) {
	if w.SidebandSessionCutAvailable() {
		return w.forkSessionViaSideband(ctx, sessionID)
	}
	strategy, err := w.Resolve(ActionFork)
	if err != nil {
		return session.Session{}, fmt.Errorf("fork session: %w: %w", ErrACPUnsupported, err)
	}
	if strategy.Kind != StrategySessionFork {
		// Portable fork is future work; never invent one here.
		return session.Session{}, fmt.Errorf("fork session: %w", ErrACPUnsupported)
	}

	w.mu.Lock()
	parent, ok := w.sessions[sessionID]
	parentMessages := append([]message.Message(nil), w.messages[sessionID]...)
	parentItems := turnitems.Clone(w.items[sessionID])
	w.mu.Unlock()
	if !ok {
		return session.Session{}, fmt.Errorf("fork session %s: session not found", sessionID)
	}
	if len(parentItems) == 0 && len(parentMessages) > 0 {
		parentItems = turnitems.FromMessages(sessionID, parentMessages)
	}

	servers, warnings, err := w.mcpServers()
	if err != nil {
		return session.Session{}, fmt.Errorf("mcp servers: %w", err)
	}
	w.logMCPWarnings(warnings)

	req := acpsdk.UnstableForkSessionRequest{
		SessionId:  acpsdk.SessionId(sessionID),
		Cwd:        w.cwd,
		McpServers: servers,
	}
	// Re-read context files, exactly like session/new: edits to AGENTS.md
	// and friends should reach a fork without restarting the frontend.
	req.SystemPrompt, _ = w.buildSystemPrompt(sessionID)
	io := w.sessionIOClient()
	if io == nil {
		return session.Session{}, errors.New("ACP client is not running")
	}
	resp, err := io.ForkSession(ctx, req)
	if err != nil {
		return session.Session{}, err
	}
	id := string(resp.SessionId)
	if id == "" {
		return session.Session{}, errors.New("fork session: agent returned an empty session ID")
	}
	if id == sessionID {
		// Never let a buggy agent overwrite the source session.
		return session.Session{}, fmt.Errorf("fork session: agent returned the source session ID %q", id)
	}

	w.unhideSession(id)
	now := time.Now().Unix()
	title := strings.TrimSpace(parent.Title)
	if title != "" {
		title += " (fork)"
	} else {
		title = "Forked session"
	}
	sess := session.Session{
		ID:        id,
		Title:     title,
		Cwd:       w.cwd,
		CreatedAt: now,
		UpdatedAt: now,
	}
	// The response carries no replay, so inherit the parent's local
	// transcript for display. Rewriting SessionID keeps the copied
	// messages consistent with the session they now belong to.
	transcript := transcriptForSession(parentMessages, id)
	forkItems := itemsForSession(parentItems, sessionID, id)

	w.mu.Lock()
	delete(w.acpSessionFields, id)
	w.sessions[id] = sess
	w.addSessionOrderLocked(id)
	w.messages[id] = transcript
	w.copyTurnStartsLocked(sessionID, id)
	w.setItemsLocked(id, forkItems, transcript)
	w.loaded[id] = true
	w.replay[id] = false
	w.mu.Unlock()

	// Take the transcript write lock before updates can arrive, then mark
	// the copied transcript dirty so the cache persists what the UI shows.
	w.ensureCacheWritable(id)
	if len(transcript) > 0 {
		w.markTranscriptDirty(id)
	}

	w.applyConfigOptions(id, resp.ConfigOptions)
	if resp.Modes != nil {
		w.mu.Lock()
		w.modes[id] = string(resp.Modes.CurrentModeId)
		w.mu.Unlock()
	}
	go w.pump(id)
	w.emit(pubsub.Event[session.Session]{Type: pubsub.CreatedEvent, Payload: sess})
	w.emitMCPWarnings(id, warnings)
	w.requestSidebandCommandsRefresh(id)
	w.requestSidebandGoalRefresh(id)
	w.requestSidebandSubagentsRefresh(id)
	w.requestSidebandCompactionRefresh(id)
	return sess, nil
}

// transcriptForSession copies a rendered transcript for a forked session and
// points every message at the new session ID.
func transcriptForSession(messages []message.Message, sessionID string) []message.Message {
	if len(messages) == 0 {
		return nil
	}
	out := make([]message.Message, len(messages))
	for i, msg := range messages {
		msg.SessionID = sessionID
		// Tool updates replace parts in place on the stored message, so
		// give the fork its own parts slice instead of sharing the
		// parent's backing array.
		msg.Parts = append([]message.ContentPart(nil), msg.Parts...)
		out[i] = msg
	}
	return out
}

// itemsForSession rewrites a copied item set for a forked session while
// preserving the ACP identifiers, sequence order and turn ordinals.
func itemsForSession(items []Item, from, to string) []Item {
	if len(items) == 0 {
		return nil
	}
	out := make([]Item, len(items))
	prefix := from + ":"
	for i, item := range items {
		copied := item
		copied.SessionID = to
		if prefix != ":" && strings.HasPrefix(copied.ID, prefix) {
			copied.ID = to + ":" + strings.TrimPrefix(copied.ID, prefix)
		}
		if ord, ok := turnitems.TurnOrdinal(copied.TurnID); ok {
			copied.TurnID = turnitems.MakeTurnID(to, ord)
		}
		if copied.Payload != nil {
			copied.Payload = append(json.RawMessage(nil), copied.Payload...)
		}
		out[i] = copied
	}
	return out
}
