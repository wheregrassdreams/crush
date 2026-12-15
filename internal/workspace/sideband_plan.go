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
	sidebandPlanFeature = "plan"
	sidebandPlanChannel = "plan"

	sidebandPlanGetMethod    = "plan.get"
	sidebandPlanSetMethod    = "plan.set"
	sidebandPlanUpdateMethod = "plan/update"

	sidebandPlanRefreshTimeout = 5 * time.Second
)

// ErrPlanModeUnavailable reports that the sideband connection does not provide
// the plan feature and channel.
var ErrPlanModeUnavailable = errors.New("plan mode is unavailable")

// PlanModeState is the sideband DSH plan state cached for one session. Active
// is the logged durable mode; Pending reports a mode change waiting for the
// next accepted step.
type PlanModeState struct {
	Active  bool
	Pending bool
	Seq     int64
	Outcome string
}

// PlanModeUpdate announces that a session's sideband DSH plan state changed.
// The UI re-reads the cached state from [PlanModeHost].
type PlanModeUpdate struct {
	SessionID string
	State     PlanModeState
}

// PlanModeHost is the optional capability for workspaces whose sideband
// connection provides DSH plan mode. A frontend type-asserts for it and falls
// back to its local plan mode when the sideband does not provide the feature.
type PlanModeHost interface {
	// PlanModeAvailable reports whether the active sideband connection
	// negotiated the ready plan feature and subscribed to its channel.
	PlanModeAvailable() bool
	// PlanModeState returns the cached plan state for sessionID, or ok=false
	// when no state has been fetched yet.
	PlanModeState(sessionID string) (PlanModeState, bool)
	// SetPlanMode selects whether plan mode should be active through
	// sideband plan.set and returns the resulting state.
	SetPlanMode(ctx context.Context, sessionID string, active bool) (PlanModeState, error)
}

// PlanModeAvailable implements [PlanModeHost]. Availability comes from the
// sideband handshake, never from the agent name or flavor.
func (w *ACPWorkspace) PlanModeAvailable() bool {
	return w.SidebandFeatureAvailable(sidebandPlanFeature)
}

// PlanModeState implements [PlanModeHost].
func (w *ACPWorkspace) PlanModeState(sessionID string) (PlanModeState, bool) {
	w.planMu.Lock()
	defer w.planMu.Unlock()
	state, ok := w.planStates[sessionID]
	return state, ok
}

// SetPlanMode implements [PlanModeHost] by calling sideband plan.set.
func (w *ACPWorkspace) SetPlanMode(ctx context.Context, sessionID string, active bool) (PlanModeState, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return PlanModeState{}, fmt.Errorf("%w: session id is required", ErrPlanModeUnavailable)
	}
	client, ok := w.sidebandPlanClient()
	if !ok {
		return PlanModeState{}, fmt.Errorf("%w: sideband plan feature is not active", ErrPlanModeUnavailable)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	result, err := client.PlanSet(ctx, sessionID, active)
	if err != nil {
		if errors.Is(err, sideband.ErrFeatureUnavailable) {
			return PlanModeState{}, fmt.Errorf("%w: %v", ErrPlanModeUnavailable, err)
		}
		return PlanModeState{}, fmt.Errorf("sideband plan.set: %w", err)
	}
	state := PlanModeState{
		Active:  result.Active,
		Pending: result.Pending,
		Seq:     result.Seq,
		Outcome: result.Outcome,
	}
	if result.SessionID != "" {
		sessionID = result.SessionID
	}
	w.storePlanModeState(sessionID, state, true)
	return state, nil
}

func (w *ACPWorkspace) sidebandPlanClient() (*sideband.Client, bool) {
	w.sideband.mu.Lock()
	client := w.sideband.client
	w.sideband.mu.Unlock()
	if !sidebandPlanAvailableFor(client) {
		return nil, false
	}
	return client, true
}

func sidebandPlanAvailableFor(client *sideband.Client) bool {
	return sidebandClientFeatureAvailable(client, sidebandPlanFeature)
}

// planStateEqual compares the user-visible plan state; Seq is advisory.
func planStateEqual(a, b PlanModeState) bool {
	return a.Active == b.Active && a.Pending == b.Pending
}

func (w *ACPWorkspace) storePlanModeState(sessionID string, state PlanModeState, emit bool) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	w.planMu.Lock()
	if w.planStates == nil {
		w.planStates = make(map[string]PlanModeState)
	}
	previous, existed := w.planStates[sessionID]
	w.planStates[sessionID] = state
	changed := !existed || !planStateEqual(previous, state)
	w.planMu.Unlock()
	if emit && changed {
		w.emit(PlanModeUpdate{SessionID: sessionID, State: state})
	}
}

// requestSidebandPlanRefresh refreshes one session's plan state off the
// caller goroutine when sideband plan mode is available.
func (w *ACPWorkspace) requestSidebandPlanRefresh(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	client, ok := w.sidebandPlanClient()
	if !ok {
		return
	}
	w.planMu.Lock()
	if w.planGen == nil {
		w.planGen = make(map[string]uint64)
	}
	w.planGen[sessionID]++
	gen := w.planGen[sessionID]
	w.planMu.Unlock()
	go w.refreshSidebandPlan(sessionID, client, gen)
}

// refreshSidebandPlan fetches plan.get for one session. Results from a stale
// generation or a connection that is no longer active are discarded.
func (w *ACPWorkspace) refreshSidebandPlan(sessionID string, client *sideband.Client, gen uint64) {
	ctx := w.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, sidebandPlanRefreshTimeout)
	defer cancel()
	result, err := client.PlanGet(reqCtx, sessionID)
	if err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, sideband.ErrClosed) && !errors.Is(err, sideband.ErrDisconnected) {
			slog.Debug("Sideband plan.get failed", "sessionId", sessionID, "error", err)
		}
		return
	}
	if !w.sidebandClientActive(client) {
		return
	}
	w.planMu.Lock()
	current := w.planGen[sessionID] == gen
	w.planMu.Unlock()
	if !current {
		return
	}
	if result.SessionID != "" {
		sessionID = result.SessionID
	}
	w.storePlanModeState(sessionID, PlanModeState{
		Active:  result.Active,
		Pending: result.Pending,
		Seq:     result.Seq,
	}, true)
}

// planKnownSessions returns the sessions whose plan state should be refreshed
// on connect/reconnect.
func (w *ACPWorkspace) planKnownSessions() []string {
	w.mu.Lock()
	seen := make(map[string]bool)
	if w.current != "" {
		seen[w.current] = true
	}
	for id := range w.loaded {
		if id != "" {
			seen[id] = true
		}
	}
	for id := range w.sessions {
		if id != "" {
			seen[id] = true
		}
	}
	w.mu.Unlock()
	w.planMu.Lock()
	for id := range w.planStates {
		if id != "" {
			seen[id] = true
		}
	}
	w.planMu.Unlock()
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// refreshSidebandPlanOnAttach fetches plan state for known sessions after
// connect/reconnect.
func (w *ACPWorkspace) refreshSidebandPlanOnAttach(client *sideband.Client) {
	if !sidebandPlanAvailableFor(client) {
		return
	}
	for _, sessionID := range w.planKnownSessions() {
		if !w.sidebandClientActive(client) {
			return
		}
		w.planMu.Lock()
		if w.planGen == nil {
			w.planGen = make(map[string]uint64)
		}
		w.planGen[sessionID]++
		gen := w.planGen[sessionID]
		w.planMu.Unlock()
		w.refreshSidebandPlan(sessionID, client, gen)
	}
}

// handleSidebandPlanUpdate processes one plan/update notification on the
// sideband read loop.
func (w *ACPWorkspace) handleSidebandPlanUpdate(params json.RawMessage) {
	var notification sideband.PlanUpdateNotification
	if err := json.Unmarshal(params, &notification); err != nil {
		slog.Debug("Sideband: ignoring malformed plan/update notification", "error", err)
		return
	}
	sessionID := strings.TrimSpace(notification.SessionID)
	if sessionID == "" {
		return
	}
	w.storePlanModeState(sessionID, PlanModeState{
		Active:  notification.Active,
		Pending: notification.Pending,
		Seq:     notification.Seq,
	}, true)
}

// clearSidebandPlan drops every cached plan state and tells the UI to
// re-read. It is used on disconnect and when a reconnected server does not
// negotiate plan mode.
func (w *ACPWorkspace) clearSidebandPlan() {
	w.planMu.Lock()
	sessions := make([]string, 0, len(w.planStates))
	for id := range w.planStates {
		sessions = append(sessions, id)
	}
	w.planStates = make(map[string]PlanModeState)
	for id := range w.planGen {
		w.planGen[id]++
	}
	w.planMu.Unlock()
	sort.Strings(sessions)
	for _, id := range sessions {
		w.emit(PlanModeUpdate{SessionID: id, State: PlanModeState{}})
	}
}

// forgetSidebandPlan removes one session's cached plan state and invalidates
// any in-flight refresh for it.
func (w *ACPWorkspace) forgetSidebandPlan(sessionID string) {
	w.planMu.Lock()
	_, existed := w.planStates[sessionID]
	delete(w.planStates, sessionID)
	if w.planGen == nil {
		w.planGen = make(map[string]uint64)
	}
	w.planGen[sessionID]++
	w.planMu.Unlock()
	if existed {
		w.emit(PlanModeUpdate{SessionID: sessionID, State: PlanModeState{}})
	}
}
