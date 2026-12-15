package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/charmbracelet/crush/internal/sideband"
)

const (
	sidebandGoalsFeature = "goals"
	sidebandGoalsChannel = "goals"

	sidebandGoalsGetMethod        = "goals.get"
	sidebandGoalsControlMethod    = "goals.control"
	sidebandGoalsUpdateMethod     = "goals/update"
	sidebandGoalsActivationMethod = "goals/activation"
)

// GoalPhase is the lifecycle phase of a session goal reported through the
// sideband goals feature.
type GoalPhase string

const (
	// GoalPhaseActive means the goal is armed and advancing.
	GoalPhaseActive GoalPhase = "active"
	// GoalPhasePaused means the goal is temporarily paused.
	GoalPhasePaused GoalPhase = "paused"
	// GoalPhaseBlocked means the goal needs input or otherwise blocked.
	GoalPhaseBlocked GoalPhase = "blocked"
	// GoalPhaseComplete means the goal finished.
	GoalPhaseComplete GoalPhase = "complete"
	// GoalPhaseUnknown means the server reported a phase this frontend does
	// not model.
	GoalPhaseUnknown GoalPhase = "unknown"
)

// GoalActivation is the process-local activation state of a goal.
type GoalActivation string

const (
	// GoalActivationArmed means the goal driver is armed.
	GoalActivationArmed GoalActivation = "armed"
	// GoalActivationDisarmed means the goal driver is disarmed without
	// changing the goal's durable state.
	GoalActivationDisarmed GoalActivation = "disarmed"
	// GoalActivationUnknown means the server reported an activation this
	// frontend does not model.
	GoalActivationUnknown GoalActivation = "unknown"
)

// GoalAction is one goals.control operation.
type GoalAction string

const (
	// GoalActionCreate creates the session goal.
	GoalActionCreate GoalAction = "create"
	// GoalActionEdit edits the objective or max rounds.
	GoalActionEdit GoalAction = "edit"
	// GoalActionPause pauses the goal.
	GoalActionPause GoalAction = "pause"
	// GoalActionResume resumes a paused goal.
	GoalActionResume GoalAction = "resume"
	// GoalActionComplete marks the goal complete.
	GoalActionComplete GoalAction = "complete"
	// GoalActionBlock marks the goal blocked with a reason.
	GoalActionBlock GoalAction = "block"
	// GoalActionClear removes the current goal.
	GoalActionClear GoalAction = "clear"
	// GoalActionDisarm disarms the process-local goal driver.
	GoalActionDisarm GoalAction = "disarm"
)

// GoalBlockedReason is the DSH reason attached while a goal is blocked.
type GoalBlockedReason struct {
	Code    string
	Message string
}

// GoalRef is the DSH compare-and-set reference for a goal revision.
type GoalRef struct {
	ID       string
	Revision int
}

// Goal is the current sideband goal projection for one session. It is cached
// per session and never stored in session.Todos, which stays plan-owned.
type Goal struct {
	ID            string
	Revision      int
	Objective     string
	Phase         GoalPhase
	BlockedReason *GoalBlockedReason
	MaxGoalRounds int
	RoundsStarted int
	CreatedAt     time.Time
	UpdatedAt     time.Time
	Activation    GoalActivation
}

// PhaseLabel returns the display label for the goal phase.
func (g Goal) PhaseLabel() string {
	if g.Phase == "" || g.Phase == GoalPhaseUnknown {
		return string(GoalPhaseUnknown)
	}
	return string(g.Phase)
}

// ActivationLabel returns the display label for the goal activation.
func (g Goal) ActivationLabel() string {
	if g.Activation == "" || g.Activation == GoalActivationUnknown {
		return string(GoalActivationUnknown)
	}
	return string(g.Activation)
}

// RoundsLabel returns the rounds progress label, or an empty string when the
// sideband reported no rounds information.
func (g Goal) RoundsLabel() string {
	if g.RoundsStarted <= 0 && g.MaxGoalRounds <= 0 {
		return ""
	}
	if g.MaxGoalRounds > 0 {
		return fmt.Sprintf("%d/%d", g.RoundsStarted, g.MaxGoalRounds)
	}
	return fmt.Sprintf("%d", g.RoundsStarted)
}

// GoalRef returns the compare-and-set reference for this goal.
func (g Goal) GoalRef() GoalRef {
	return GoalRef{ID: g.ID, Revision: g.Revision}
}

// GoalControlParams carries the action-specific fields of a goals.control
// request. Objective is a pointer so an edit can omit it (or edit only max
// rounds); MaxGoalRounds is a pointer for the same reason.
type GoalControlParams struct {
	Objective     *string
	MaxGoalRounds *int
	Ref           GoalRef
	Reason        *GoalBlockedReason
}

// NativizedCommandsHost is optionally implemented by workspaces that map
// agent slash commands onto native TUI entries. The palette hides matching
// slash rows while typed slash execution stays available as an escape hatch.
type NativizedCommandsHost interface {
	NativizedCommands() []string
}

// GoalHost is the optional capability a workspace implements when session
// goals can be read and controlled through the sideband goals feature. A
// frontend type-asserts for it and hides goal UI while it is unavailable or
// reports no goal.
type GoalHost interface {
	// Goals returns the cached current goal for sessionID. It performs no IO.
	Goals(sessionID string) (Goal, bool)
	// ControlGoal performs action through goals.control and updates the
	// per-session cache. It returns the resulting goal, zero when no goal is
	// current after the operation.
	ControlGoal(ctx context.Context, sessionID string, action GoalAction, params GoalControlParams) (Goal, error)
}

// GoalAvailabilityHost is optionally implemented by a GoalHost to report
// whether goals are currently usable. The workspace derives this from the
// sideband handshake/subscription, never from the agent name. A GoalHost
// without this method is assumed available.
type GoalAvailabilityHost interface {
	GoalsAvailable() bool
}

// GoalHostAvailable reports whether ws exposes a usable GoalHost.
func GoalHostAvailable(ws Workspace) bool {
	host, ok := ws.(GoalHost)
	if !ok {
		return false
	}
	if availability, ok := ws.(GoalAvailabilityHost); ok {
		return availability.GoalsAvailable()
	}
	return host != nil
}

// GoalsUpdate announces that the cached goal state for a session changed. An
// empty SessionID means a global change (for example reconnect or disconnect)
// that can affect every session.
type GoalsUpdate struct {
	SessionID string
}

type sidebandGoalBlockedReason struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

type sidebandGoalView struct {
	ID            string                     `json:"id"`
	Revision      int                        `json:"revision"`
	Objective     string                     `json:"objective"`
	Phase         string                     `json:"phase"`
	BlockedReason *sidebandGoalBlockedReason `json:"blockedReason,omitempty"`
	MaxGoalRounds *int                       `json:"maxGoalRounds,omitempty"`
	RoundsStarted int                        `json:"roundsStarted"`
	CreatedAt     int64                      `json:"createdAt"`
	UpdatedAt     int64                      `json:"updatedAt"`
	Activation    string                     `json:"activation"`
}

type sidebandGoalRef struct {
	ID       string `json:"id"`
	Revision int    `json:"revision"`
}

type sidebandGoalGetResult struct {
	SessionID string            `json:"sessionId"`
	Goal      *sidebandGoalView `json:"goal"`
	Seq       int64             `json:"seq"`
}

type sidebandGoalControlResult struct {
	SessionID string            `json:"sessionId"`
	Action    string            `json:"action"`
	Goal      *sidebandGoalView `json:"goal"`
	Ref       *sidebandGoalRef  `json:"ref"`
	Seq       int64             `json:"seq"`
}

type sidebandGoalUpdate struct {
	SessionID string            `json:"sessionId"`
	Goal      *sidebandGoalView `json:"goal"`
	Operation string            `json:"operation,omitempty"`
	Ref       *sidebandGoalRef  `json:"ref,omitempty"`
	Seq       int64             `json:"seq,omitempty"`
	Source    string            `json:"source,omitempty"`
}

type sidebandGoalActivationGoal struct {
	ID         string `json:"id"`
	Revision   int    `json:"revision"`
	Activation string `json:"activation"`
}

type sidebandGoalActivation struct {
	SessionID string                      `json:"sessionId"`
	Goal      *sidebandGoalActivationGoal `json:"goal"`
}

// SidebandGoalsAvailable reports whether the active sideband connection
// negotiated the ready goals feature and subscribed to its notification
// channel.
func (w *ACPWorkspace) SidebandGoalsAvailable() bool {
	return w.SidebandFeatureAvailable(sidebandGoalsFeature)
}

// GoalsAvailable reports whether session goals can currently be read and
// controlled through the sideband.
func (w *ACPWorkspace) GoalsAvailable() bool {
	return w.SidebandGoalsAvailable()
}

// NativizedCommands reports agent slash commands whose capability has a
// native entry in this frontend, so the palette can hide the duplicate slash
// row while typed slash lines remain an escape hatch.
func (w *ACPWorkspace) NativizedCommands() []string {
	if w.GoalsAvailable() {
		return []string{"goal"}
	}
	return nil
}

func (w *ACPWorkspace) sidebandGoalClient() *sideband.Client {
	w.sideband.mu.Lock()
	client := w.sideband.client
	w.sideband.mu.Unlock()
	if client == nil || !sidebandClientFeatureAvailable(client, sidebandGoalsFeature) {
		return nil
	}
	return client
}

// Goals returns the cached current goal for sessionID. It implements
// GoalHost.
func (w *ACPWorkspace) Goals(sessionID string) (Goal, bool) {
	if sessionID == "" || !w.GoalsAvailable() {
		return Goal{}, false
	}
	w.goalsMu.Lock()
	defer w.goalsMu.Unlock()
	goal, ok := w.goals[sessionID]
	if !ok {
		return Goal{}, false
	}
	return cloneGoal(goal), true
}

func cloneGoal(goal Goal) Goal {
	if goal.BlockedReason != nil {
		reason := *goal.BlockedReason
		goal.BlockedReason = &reason
	}
	return goal
}

func goalsEqual(a, b Goal) bool {
	if a.ID != b.ID ||
		a.Revision != b.Revision ||
		a.Objective != b.Objective ||
		a.Phase != b.Phase ||
		a.MaxGoalRounds != b.MaxGoalRounds ||
		a.RoundsStarted != b.RoundsStarted ||
		!a.CreatedAt.Equal(b.CreatedAt) ||
		!a.UpdatedAt.Equal(b.UpdatedAt) ||
		a.Activation != b.Activation {
		return false
	}
	if (a.BlockedReason == nil) != (b.BlockedReason == nil) {
		return false
	}
	if a.BlockedReason != nil && *a.BlockedReason != *b.BlockedReason {
		return false
	}
	return true
}

func goalFromView(view sidebandGoalView) Goal {
	goal := Goal{
		ID:            view.ID,
		Revision:      view.Revision,
		Objective:     view.Objective,
		Phase:         goalPhaseFromSideband(view.Phase),
		RoundsStarted: view.RoundsStarted,
		CreatedAt:     unixMillisTime(view.CreatedAt),
		UpdatedAt:     unixMillisTime(view.UpdatedAt),
		Activation:    goalActivationFromSideband(view.Activation),
	}
	if view.MaxGoalRounds != nil && *view.MaxGoalRounds > 0 {
		goal.MaxGoalRounds = *view.MaxGoalRounds
	}
	if view.BlockedReason != nil {
		reason := &GoalBlockedReason{
			Code:    view.BlockedReason.Code,
			Message: view.BlockedReason.Message,
		}
		if reason.Code != "" || reason.Message != "" {
			goal.BlockedReason = reason
		}
	}
	return goal
}

func goalPhaseFromSideband(phase string) GoalPhase {
	switch GoalPhase(strings.ToLower(strings.TrimSpace(phase))) {
	case GoalPhaseActive:
		return GoalPhaseActive
	case GoalPhasePaused:
		return GoalPhasePaused
	case GoalPhaseBlocked:
		return GoalPhaseBlocked
	case GoalPhaseComplete:
		return GoalPhaseComplete
	default:
		return GoalPhaseUnknown
	}
}

func goalActivationFromSideband(activation string) GoalActivation {
	switch GoalActivation(strings.ToLower(strings.TrimSpace(activation))) {
	case GoalActivationArmed:
		return GoalActivationArmed
	case GoalActivationDisarmed:
		return GoalActivationDisarmed
	default:
		return GoalActivationUnknown
	}
}

// requestSidebandGoalRefresh records that sessionID should be refreshed on
// the next attach and, when goals are available, fetches goals.get off the
// caller goroutine.
func (w *ACPWorkspace) requestSidebandGoalRefresh(sessionID string) {
	if sessionID == "" {
		return
	}
	w.goalsMu.Lock()
	if w.goalTracked == nil {
		w.goalTracked = make(map[string]bool)
	}
	w.goalTracked[sessionID] = true
	w.goalsMu.Unlock()
	if w.sidebandGoalClient() == nil {
		return
	}
	go w.refreshSidebandGoal(sessionID)
}

// refreshSidebandGoal fetches goals.get for one session and replaces its
// cached current goal. Results from a stale generation or inactive connection
// are discarded.
func (w *ACPWorkspace) refreshSidebandGoal(sessionID string) {
	if sessionID == "" {
		return
	}
	client := w.sidebandGoalClient()
	if client == nil {
		return
	}
	w.goalsMu.Lock()
	if w.goalsGen == nil {
		w.goalsGen = make(map[string]uint64)
	}
	w.goalsGen[sessionID]++
	gen := w.goalsGen[sessionID]
	w.goalsMu.Unlock()

	ctx := w.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	var res sidebandGoalGetResult
	if err := client.Call(ctx, sidebandGoalsGetMethod, map[string]any{"sessionId": sessionID}, &res); err != nil {
		if !errors.Is(err, context.Canceled) &&
			!errors.Is(err, sideband.ErrClosed) &&
			!errors.Is(err, sideband.ErrDisconnected) &&
			!errors.Is(err, sideband.ErrFeatureUnavailable) {
			slog.Debug("Sideband goals.get failed", "sessionId", sessionID, "error", err)
		}
		return
	}

	w.sideband.mu.Lock()
	active := w.sideband.client == client
	w.sideband.mu.Unlock()
	if !active {
		return
	}

	w.goalsMu.Lock()
	if w.goalsGen[sessionID] != gen {
		w.goalsMu.Unlock()
		return
	}
	if w.goals == nil {
		w.goals = make(map[string]Goal)
	}
	if w.goalObserved == nil {
		w.goalObserved = make(map[string]bool)
	}
	if res.Goal != nil {
		w.goals[sessionID] = cloneGoal(goalFromView(*res.Goal))
	} else {
		delete(w.goals, sessionID)
	}
	w.goalObserved[sessionID] = true
	w.goalsMu.Unlock()
	w.emit(GoalsUpdate{SessionID: sessionID})
}

// refreshSidebandGoalsOnAttach refreshes sessions the UI has asked about or
// is currently viewing so a connect or reconnect catches up without a fresh
// session switch.
func (w *ACPWorkspace) refreshSidebandGoalsOnAttach() {
	if !w.GoalsAvailable() || w.ctx == nil {
		return
	}
	w.goalsMu.Lock()
	sessions := make([]string, 0, len(w.goalTracked)+1)
	seen := make(map[string]bool, len(w.goalTracked)+1)
	for sessionID := range w.goalTracked {
		if sessionID != "" && !seen[sessionID] {
			seen[sessionID] = true
			sessions = append(sessions, sessionID)
		}
	}
	w.goalsMu.Unlock()
	w.mu.Lock()
	current := w.current
	w.mu.Unlock()
	if current != "" && !seen[current] {
		sessions = append(sessions, current)
	}
	if len(sessions) == 0 {
		return
	}
	ctx := w.ctx
	go func() {
		for _, sessionID := range sessions {
			if ctx.Err() != nil {
				return
			}
			w.refreshSidebandGoal(sessionID)
		}
	}()
}

// applySidebandGoal caches goal (or clears it when hasGoal is false) and
// invalidates in-flight goals.get refreshes for the session.
func (w *ACPWorkspace) applySidebandGoal(sessionID string, goal Goal, hasGoal bool) bool {
	if sessionID == "" {
		return false
	}
	w.goalsMu.Lock()
	if w.goals == nil {
		w.goals = make(map[string]Goal)
	}
	if w.goalObserved == nil {
		w.goalObserved = make(map[string]bool)
	}
	if w.goalsGen == nil {
		w.goalsGen = make(map[string]uint64)
	}
	w.goalsGen[sessionID]++
	previous, hadPrevious := w.goals[sessionID]
	if hasGoal {
		w.goals[sessionID] = cloneGoal(goal)
	} else {
		delete(w.goals, sessionID)
	}
	w.goalObserved[sessionID] = true
	changed := hadPrevious != hasGoal || (hasGoal && !goalsEqual(previous, goal))
	w.goalsMu.Unlock()
	if changed {
		w.emit(GoalsUpdate{SessionID: sessionID})
	}
	return changed
}

// handleSidebandGoalUpdate processes one goals/update notification on the
// sideband read loop. It never issues a blocking RPC.
func (w *ACPWorkspace) handleSidebandGoalUpdate(params json.RawMessage) {
	var payload sidebandGoalUpdate
	if err := json.Unmarshal(params, &payload); err != nil {
		slog.Debug("Sideband: ignoring malformed goals/update notification", "error", err)
		return
	}
	if payload.SessionID == "" {
		return
	}
	if payload.Goal == nil {
		w.applySidebandGoal(payload.SessionID, Goal{}, false)
		return
	}
	w.applySidebandGoal(payload.SessionID, goalFromView(*payload.Goal), true)
}

// handleSidebandGoalActivation processes one goals/activation notification on
// the sideband read loop. When the cached goal matches, the activation is
// applied locally; otherwise a goals.get refresh is scheduled.
func (w *ACPWorkspace) handleSidebandGoalActivation(params json.RawMessage) {
	var payload sidebandGoalActivation
	if err := json.Unmarshal(params, &payload); err != nil {
		slog.Debug("Sideband: ignoring malformed goals/activation notification", "error", err)
		return
	}
	if payload.SessionID == "" || payload.Goal == nil {
		return
	}
	activation := goalActivationFromSideband(payload.Goal.Activation)
	if activation == GoalActivationUnknown {
		return
	}
	w.goalsMu.Lock()
	goal, ok := w.goals[payload.SessionID]
	matched := ok && goal.ID == payload.Goal.ID && goal.Revision == payload.Goal.Revision
	if matched && goal.Activation != activation {
		goal.Activation = activation
		w.goals[payload.SessionID] = goal
		w.goalsGen[payload.SessionID]++
		w.goalsMu.Unlock()
		w.emit(GoalsUpdate{SessionID: payload.SessionID})
		return
	}
	w.goalsMu.Unlock()
	if !matched && w.GoalsAvailable() {
		go w.refreshSidebandGoal(payload.SessionID)
	}
}

// ControlGoal calls goals.control for action, updates the cached goal for
// sessionID, and returns the resulting projection. It implements GoalHost.
func (w *ACPWorkspace) ControlGoal(ctx context.Context, sessionID string, action GoalAction, params GoalControlParams) (Goal, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !w.GoalsAvailable() {
		return Goal{}, fmt.Errorf("%w: %s", sideband.ErrFeatureUnavailable, sidebandGoalsFeature)
	}
	client := w.sidebandGoalClient()
	if client == nil {
		return Goal{}, sideband.ErrDisconnected
	}
	payload := map[string]any{
		"sessionId": sessionID,
		"action":    string(action),
	}
	switch action {
	case GoalActionCreate:
		if params.Objective != nil {
			payload["objective"] = *params.Objective
		}
		if params.MaxGoalRounds != nil {
			payload["maxGoalRounds"] = *params.MaxGoalRounds
		}
	case GoalActionEdit:
		payload["ref"] = map[string]any{"id": params.Ref.ID, "revision": params.Ref.Revision}
		if params.Objective != nil {
			payload["objective"] = *params.Objective
		}
		if params.MaxGoalRounds != nil {
			payload["maxGoalRounds"] = *params.MaxGoalRounds
		}
	case GoalActionPause, GoalActionResume, GoalActionComplete, GoalActionClear:
		payload["ref"] = map[string]any{"id": params.Ref.ID, "revision": params.Ref.Revision}
	case GoalActionBlock:
		payload["ref"] = map[string]any{"id": params.Ref.ID, "revision": params.Ref.Revision}
		reason := map[string]any{"code": "", "message": ""}
		if params.Reason != nil {
			reason["code"] = params.Reason.Code
			reason["message"] = params.Reason.Message
		}
		payload["reason"] = reason
	case GoalActionDisarm:
	default:
		return Goal{}, fmt.Errorf("sideband goals.control: unknown action %q", action)
	}

	var result sidebandGoalControlResult
	if err := client.Call(ctx, sidebandGoalsControlMethod, payload, &result); err != nil {
		return Goal{}, fmt.Errorf("sideband goals.control: %w", err)
	}
	if result.Goal == nil {
		w.applySidebandGoal(sessionID, Goal{}, false)
		return Goal{}, nil
	}
	goal := cloneGoal(goalFromView(*result.Goal))
	w.applySidebandGoal(sessionID, goal, true)
	return goal, nil
}

// clearSidebandGoals drops every cached goal and announces the change so the
// UI hides stale goal state after a disconnect.
func (w *ACPWorkspace) clearSidebandGoals() {
	w.goalsMu.Lock()
	sessions := make(map[string]bool)
	for id := range w.goals {
		sessions[id] = true
	}
	for id := range w.goalObserved {
		sessions[id] = true
	}
	w.goals = make(map[string]Goal)
	w.goalObserved = make(map[string]bool)
	for id := range w.goalsGen {
		w.goalsGen[id]++
	}
	w.goalsMu.Unlock()
	for id := range sessions {
		w.emit(GoalsUpdate{SessionID: id})
	}
}

// forgetSidebandGoals cleans up cached goal state for a deleted session.
func (w *ACPWorkspace) forgetSidebandGoals(sessionID string) {
	if sessionID == "" {
		return
	}
	w.goalsMu.Lock()
	_, had := w.goals[sessionID]
	observed := w.goalObserved[sessionID]
	delete(w.goals, sessionID)
	delete(w.goalObserved, sessionID)
	delete(w.goalTracked, sessionID)
	if w.goalsGen == nil {
		w.goalsGen = make(map[string]uint64)
	}
	w.goalsGen[sessionID]++
	w.goalsMu.Unlock()
	if had || observed {
		w.emit(GoalsUpdate{SessionID: sessionID})
	}
}
