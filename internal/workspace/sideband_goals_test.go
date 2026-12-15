package workspace

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/sideband"
)

func goalsFakeFeatures(available bool) map[string]any {
	features := defaultWSFakeFeatures()
	features["goals"] = map[string]any{
		"version":           1,
		"state":             "ready",
		"methods":           []string{"goals.get", "goals.control", "goals/update", "goals/activation"},
		"services":          []string{"goals"},
		"servicesAvailable": available,
	}
	return features
}

func goalFakeView(id string, revision int, objective, phase, activation string, maxRounds, roundsStarted int) map[string]any {
	view := map[string]any{
		"id":            id,
		"revision":      revision,
		"objective":     objective,
		"phase":         phase,
		"roundsStarted": roundsStarted,
		"createdAt":     time.Now().Add(-time.Minute).UnixMilli(),
		"updatedAt":     time.Now().UnixMilli(),
		"activation":    activation,
	}
	if maxRounds > 0 {
		view["maxGoalRounds"] = maxRounds
	}
	return view
}

func waitGoalsUpdate(t *testing.T, w *ACPWorkspace, sessionID string) GoalsUpdate {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case raw := <-w.events:
			update, ok := raw.(GoalsUpdate)
			if !ok {
				continue
			}
			if update.SessionID == "" || sessionID == "" || update.SessionID == sessionID {
				return update
			}
		case <-deadline:
			t.Fatalf("timed out waiting for GoalsUpdate for session %q", sessionID)
			return GoalsUpdate{}
		}
	}
}

func TestWorkspaceSidebandGoalsHostRoundTrip(t *testing.T) {
	srv := startWSFakeSidebandWithFeatures(t, goalsFakeFeatures(true))
	w := newSidebandStreamWorkspace(t)
	w.agentName = "dsh"
	w.agentInfo.Name = "dsh"
	require.False(t, w.SidebandGoalsAvailable(), "availability must not come from the agent name")
	require.False(t, w.GoalsAvailable())
	_, ok := w.Goals("sess")
	require.False(t, ok)
	require.Nil(t, w.NativizedCommands())

	// Current-session changes made before connect are tracked and fetched on
	// attach.
	require.NoError(t, w.SetCurrentSession(context.Background(), "sess"))

	current := goalFakeView("goal-1", 1, "Ship P2 goals and queue", "active", "armed", 9, 1)
	srv.setGoalsHandlers(
		func(sessionID string) (any, *wsFakeSidebandRPCError) {
			if sessionID != "sess" {
				return map[string]any{"sessionId": sessionID, "goal": nil}, nil
			}
			return map[string]any{"sessionId": sessionID, "goal": current, "seq": 12}, nil
		},
		func(params map[string]any) (any, *wsFakeSidebandRPCError) {
			return map[string]any{"sessionId": params["sessionId"], "action": params["action"], "goal": current}, nil
		},
	)

	conn := connectWorkspaceSideband(t, w, srv)
	require.True(t, w.SidebandGoalsAvailable())
	require.True(t, w.GoalsAvailable())
	require.True(t, w.SidebandFeatureAvailable("goals"))
	require.Contains(t, conn.initRequestedFeatures(), "goals")
	require.Contains(t, conn.subscribeChannels(), "goals")
	require.Equal(t, []string{"goal"}, w.NativizedCommands())

	waitGoalsUpdate(t, w, "sess")
	goal, ok := w.Goals("sess")
	require.True(t, ok)
	require.Equal(t, "goal-1", goal.ID)
	require.Equal(t, 1, goal.Revision)
	require.Equal(t, "Ship P2 goals and queue", goal.Objective)
	require.Equal(t, GoalPhaseActive, goal.Phase)
	require.Equal(t, GoalActivationArmed, goal.Activation)
	require.Equal(t, 9, goal.MaxGoalRounds)
	require.Equal(t, 1, goal.RoundsStarted)
	require.Equal(t, "1/9", goal.RoundsLabel())
	require.False(t, goal.CreatedAt.IsZero())
	require.False(t, goal.UpdatedAt.IsZero())
	require.Nil(t, goal.BlockedReason)
	require.Contains(t, srv.goalGetRequests(), "sess")

	// goals/update replaces the cached projection and announces it.
	current = goalFakeView("goal-1", 2, "Ship P2 goals and queue (edited)", "paused", "disarmed", 9, 2)
	current["blockedReason"] = map[string]any{"code": "needs-input", "message": "Waiting on user"}
	require.NoError(t, conn.notify("goals/update", map[string]any{
		"sessionId": "sess",
		"goal":      current,
		"operation": "pause",
		"source":    "session/event",
	}))
	waitGoalsUpdate(t, w, "sess")
	goal, ok = w.Goals("sess")
	require.True(t, ok)
	require.Equal(t, 2, goal.Revision)
	require.Equal(t, "Ship P2 goals and queue (edited)", goal.Objective)
	require.Equal(t, GoalPhasePaused, goal.Phase)
	require.Equal(t, GoalActivationDisarmed, goal.Activation)
	require.Equal(t, 2, goal.RoundsStarted)
	require.NotNil(t, goal.BlockedReason)
	require.Equal(t, "needs-input", goal.BlockedReason.Code)
	require.Equal(t, "Waiting on user", goal.BlockedReason.Message)

	// goals/activation updates the matching cached goal without a new get.
	require.NoError(t, conn.notify("goals/activation", map[string]any{
		"sessionId": "sess",
		"goal": map[string]any{
			"id":         "goal-1",
			"revision":   2,
			"activation": "armed",
		},
	}))
	waitGoalsUpdate(t, w, "sess")
	goal, ok = w.Goals("sess")
	require.True(t, ok)
	require.Equal(t, GoalActivationArmed, goal.Activation)

	// A clear tombstone (goal null) removes the goal and announces it.
	require.NoError(t, conn.notify("goals/update", map[string]any{
		"sessionId": "sess",
		"goal":      nil,
		"operation": "clear",
		"source":    "session/event",
	}))
	waitGoalsUpdate(t, w, "sess")
	_, ok = w.Goals("sess")
	require.False(t, ok)

	// Disconnect clears the cache and hides the goal UI.
	conn.close()
	waitWorkspaceCondition(t, "sideband disconnected", func() bool { return !w.SidebandActive() })
	require.False(t, w.SidebandGoalsAvailable())
	require.Nil(t, w.NativizedCommands())
	_, ok = w.Goals("sess")
	require.False(t, ok)
}

func TestWorkspaceSidebandGoalsControlMappingAndErrors(t *testing.T) {
	srv := startWSFakeSidebandWithFeatures(t, goalsFakeFeatures(true))
	w := newSidebandStreamWorkspace(t)
	connectWorkspaceSideband(t, w, srv)

	var mu sync.Mutex
	revision := 1
	failErr := (*wsFakeSidebandRPCError)(nil)
	srv.setGoalsHandlers(
		func(sessionID string) (any, *wsFakeSidebandRPCError) {
			return map[string]any{"sessionId": sessionID, "goal": nil}, nil
		},
		func(params map[string]any) (any, *wsFakeSidebandRPCError) {
			mu.Lock()
			defer mu.Unlock()
			if failErr != nil {
				err := *failErr
				failErr = nil
				return nil, &err
			}
			action, _ := params["action"].(string)
			result := map[string]any{
				"sessionId": params["sessionId"],
				"action":    action,
				"ref":       map[string]any{"id": "goal-1", "revision": revision},
			}
			if action == "clear" {
				result["goal"] = nil
				return result, nil
			}
			revision++
			objective, _ := params["objective"].(string)
			if objective == "" {
				objective = "Goal"
			}
			result["goal"] = goalFakeView("goal-1", revision, objective, "active", "armed", 9, 1)
			result["ref"] = map[string]any{"id": "goal-1", "revision": revision}
			return result, nil
		},
	)

	objective := "Ship P2 goals and queue"
	params := GoalControlParams{Objective: &objective, MaxGoalRounds: intPtr(9)}
	goal, err := w.ControlGoal(context.Background(), "sess", GoalActionCreate, params)
	require.NoError(t, err)
	require.Equal(t, "goal-1", goal.ID)
	require.Equal(t, "Ship P2 goals and queue", goal.Objective)
	require.Equal(t, "goal-1", goal.GoalRef().ID)
	waitGoalsUpdate(t, w, "sess")
	cached, ok := w.Goals("sess")
	require.True(t, ok)
	require.Equal(t, goal, cached)
	requests := srv.goalControlRequests()
	require.Len(t, requests, 1)
	require.Equal(t, "sess", requests[0]["sessionId"])
	require.Equal(t, "create", requests[0]["action"])
	require.Equal(t, "Ship P2 goals and queue", requests[0]["objective"])
	require.Equal(t, float64(9), requests[0]["maxGoalRounds"])
	require.NotContains(t, requests[0], "ref")

	editedObjective := "Ship P2 goals and queue (edited)"
	ref := GoalRef{ID: "goal-1", Revision: 2}
	_, err = w.ControlGoal(context.Background(), "sess", GoalActionEdit, GoalControlParams{
		Objective:     &editedObjective,
		MaxGoalRounds: intPtr(12),
		Ref:           ref,
	})
	require.NoError(t, err)
	requests = srv.goalControlRequests()
	require.Equal(t, "edit", requests[1]["action"])
	require.Equal(t, map[string]any{"id": "goal-1", "revision": float64(2)}, requests[1]["ref"])
	require.Equal(t, "Ship P2 goals and queue (edited)", requests[1]["objective"])
	require.Equal(t, float64(12), requests[1]["maxGoalRounds"])

	for index, action := range []GoalAction{
		GoalActionPause,
		GoalActionResume,
		GoalActionComplete,
	} {
		_, err = w.ControlGoal(context.Background(), "sess", action, GoalControlParams{Ref: ref})
		require.NoError(t, err)
		requests = srv.goalControlRequests()
		require.Equal(t, string(action), requests[index+2]["action"])
		require.Equal(t, map[string]any{"id": "goal-1", "revision": float64(2)}, requests[index+2]["ref"])
		require.NotContains(t, requests[index+2], "objective")
		require.NotContains(t, requests[index+2], "maxGoalRounds")
	}

	_, err = w.ControlGoal(context.Background(), "sess", GoalActionBlock, GoalControlParams{
		Ref:    ref,
		Reason: &GoalBlockedReason{Code: "needs-input", Message: "Waiting on user"},
	})
	require.NoError(t, err)
	requests = srv.goalControlRequests()
	require.Equal(t, "block", requests[5]["action"])
	require.Equal(t, map[string]any{"code": "needs-input", "message": "Waiting on user"}, requests[5]["reason"])

	_, err = w.ControlGoal(context.Background(), "sess", GoalActionDisarm, GoalControlParams{})
	require.NoError(t, err)
	requests = srv.goalControlRequests()
	require.Equal(t, "disarm", requests[6]["action"])
	require.NotContains(t, requests[6], "ref")

	cleared, err := w.ControlGoal(context.Background(), "sess", GoalActionClear, GoalControlParams{Ref: ref})
	require.NoError(t, err)
	require.Equal(t, Goal{}, cleared)
	requests = srv.goalControlRequests()
	require.Equal(t, "clear", requests[7]["action"])
	require.Equal(t, map[string]any{"id": "goal-1", "revision": float64(2)}, requests[7]["ref"])
	_, ok = w.Goals("sess")
	require.False(t, ok)

	// A stale-revision RPC error stays typed and carries its data code.
	mu.Lock()
	failErr = &wsFakeSidebandRPCError{
		Code:    sideband.CodeStaleRevision,
		Message: "Goal revision is stale",
		Data:    json.RawMessage(`{"code":"GOAL_STALE_REVISION","ref":{"id":"goal-1","revision":2}}`),
	}
	mu.Unlock()
	_, err = w.ControlGoal(context.Background(), "sess", GoalActionPause, GoalControlParams{Ref: ref})
	require.Error(t, err)
	var rpcErr *sideband.RPCError
	require.ErrorAs(t, err, &rpcErr)
	require.Equal(t, sideband.CodeStaleRevision, rpcErr.Code)
	require.Contains(t, string(rpcErr.Data), "GOAL_STALE_REVISION")

	_, err = w.ControlGoal(context.Background(), "sess", GoalAction("bogus"), GoalControlParams{})
	require.Error(t, err)
}

func TestWorkspaceSidebandGoalsAbsentOrServiceUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name     string
		features map[string]any
	}{
		{name: "feature absent", features: defaultWSFakeFeatures()},
		{name: "service unavailable", features: goalsFakeFeatures(false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := startWSFakeSidebandWithFeatures(t, tc.features)
			w := newSidebandStreamWorkspace(t)
			w.agentName = "dsh"
			w.agentInfo.Name = "dsh"
			req := make(chan string, 8)
			srv.setGoalsHandlers(
				func(sessionID string) (any, *wsFakeSidebandRPCError) {
					req <- sessionID
					return map[string]any{"sessionId": sessionID, "goal": nil}, nil
				},
				nil,
			)
			conn := connectWorkspaceSideband(t, w, srv)
			require.Contains(t, conn.initRequestedFeatures(), "goals", "goals is requested optionally")
			require.Contains(t, conn.subscribeChannels(), "goals")
			require.True(t, w.SidebandActive())
			require.False(t, w.SidebandGoalsAvailable())
			require.False(t, w.GoalsAvailable())
			require.Nil(t, w.NativizedCommands())
			_, ok := w.Goals("sess")
			require.False(t, ok)
			goal, err := w.ControlGoal(context.Background(), "sess", GoalActionCreate, GoalControlParams{})
			require.ErrorIs(t, err, sideband.ErrFeatureUnavailable)
			require.Equal(t, Goal{}, goal)
			select {
			case got := <-req:
				t.Fatalf("unexpected goals.get for %q when goals are unavailable", got)
			default:
			}
		})
	}
}

func TestWorkspaceSidebandGoalsReconnectSwitchAndDelete(t *testing.T) {
	srv := startWSFakeSidebandWithFeatures(t, goalsFakeFeatures(true))
	w := newSidebandStreamWorkspace(t)

	var mu sync.Mutex
	getCounts := make(map[string]int)
	srv.setGoalsHandlers(
		func(sessionID string) (any, *wsFakeSidebandRPCError) {
			mu.Lock()
			getCounts[sessionID]++
			count := getCounts[sessionID]
			mu.Unlock()
			if sessionID == "sess" {
				label := "first"
				if count > 1 {
					label = "second"
				}
				return map[string]any{
					"sessionId": sessionID,
					"goal":      goalFakeView("goal-1", count, label, "active", "armed", 5, 1),
				}, nil
			}
			return map[string]any{
				"sessionId": sessionID,
				"goal":      goalFakeView("goal-other", 1, "other objective", "paused", "armed", 0, 0),
			}, nil
		},
		func(params map[string]any) (any, *wsFakeSidebandRPCError) {
			return map[string]any{"sessionId": params["sessionId"], "action": params["action"], "goal": nil}, nil
		},
	)

	require.NoError(t, w.SetCurrentSession(context.Background(), "sess"))
	conn1 := connectWorkspaceSideband(t, w, srv)
	waitWorkspaceCondition(t, "initial goal loaded", func() bool {
		goal, ok := w.Goals("sess")
		return ok && goal.Objective == "first"
	})
	waitGoalsUpdate(t, w, "sess")

	// Drop the transport; the sideband loop reconnects and refreshes the
	// tracked session.
	conn1.close()
	waitWorkspaceCondition(t, "disconnected state cleared", func() bool {
		_, ok := w.Goals("sess")
		return !w.SidebandActive() && !ok
	})
	conn2 := srv.waitConn(t)
	conn2.waitSubscribed(t)
	waitWorkspaceCondition(t, "goal refreshed after reconnect", func() bool {
		goal, ok := w.Goals("sess")
		return ok && goal.Objective == "second"
	})
	mu.Lock()
	require.GreaterOrEqual(t, getCounts["sess"], 2)
	mu.Unlock()

	// Current-session changes fetch the new session and keep the old cache.
	require.NoError(t, w.SetCurrentSession(context.Background(), "other"))
	waitWorkspaceCondition(t, "other session goal loaded", func() bool {
		goal, ok := w.Goals("other")
		return ok && goal.Objective == "other objective"
	})
	waitGoalsUpdate(t, w, "other")
	goal, ok := w.Goals("sess")
	require.True(t, ok)
	require.Equal(t, "second", goal.Objective)

	// Deleting a session forgets only its cached goal.
	require.NoError(t, w.DeleteSession(context.Background(), "sess"))
	_, ok = w.Goals("sess")
	require.False(t, ok)
	waitGoalsUpdate(t, w, "sess")
	_, ok = w.Goals("other")
	require.True(t, ok)
	require.NoError(t, w.DeleteSession(context.Background(), "other"))
	_, ok = w.Goals("other")
	require.False(t, ok)
	waitGoalsUpdate(t, w, "other")

}

func intPtr(value int) *int {
	return &value
}
