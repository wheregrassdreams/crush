package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/sideband"
)

func waitPlanModeUpdate(t *testing.T, w *ACPWorkspace, sessionID string, cond func(PlanModeState) bool) PlanModeUpdate {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case raw := <-w.events:
			update, ok := raw.(PlanModeUpdate)
			if !ok || update.SessionID != sessionID {
				continue
			}
			if cond(update.State) {
				return update
			}
		case <-deadline:
			t.Fatalf("timed out waiting for PlanModeUpdate for session %q", sessionID)
			return PlanModeUpdate{}
		}
	}
}

func TestWorkspaceSidebandPlanHostRoundTrip(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	markSidebandSessionLoaded(w, "sess")
	srv.setPlanState("sess", false, false)

	require.False(t, w.PlanModeAvailable(), "availability must not come from an agent name")
	_, ok := any(w).(PlanModeHost)
	require.True(t, ok, "ACPWorkspace must advertise the sideband plan host")
	require.False(t, w.SidebandFeatureAvailable(sidebandPlanFeature))
	_, ok = w.PlanModeState("sess")
	require.False(t, ok)
	_, err := w.SetPlanMode(context.Background(), "sess", true)
	require.ErrorIs(t, err, ErrPlanModeUnavailable)

	conn := connectWorkspaceSideband(t, w, srv)
	require.Contains(t, conn.initRequestedFeatures(), sidebandPlanFeature)
	require.Contains(t, conn.subscribeChannels(), sidebandPlanChannel)
	waitWorkspaceCondition(t, "sideband plan available", func() bool {
		return w.SidebandFeatureAvailable(sidebandPlanFeature) && w.PlanModeAvailable()
	})
	waitWorkspaceCondition(t, "initial plan state refreshed", func() bool {
		state, ok := w.PlanModeState("sess")
		return ok && !state.Active && !state.Pending
	})
	require.NotEmpty(t, srv.planGetRequests())
	require.Equal(t, "sess", srv.planGetRequests()[0]["sessionId"])

	// plan/update notifications refresh the cache and notify the UI.
	require.NoError(t, conn.pushPlanUpdate(map[string]any{
		"sessionId": "sess",
		"active":    false,
		"pending":   true,
		"seq":       5,
		"source":    "projection",
	}))
	waitWorkspaceCondition(t, "pending plan update applied", func() bool {
		state, ok := w.PlanModeState("sess")
		return ok && !state.Active && state.Pending && state.Seq == 5
	})
	update := waitPlanModeUpdate(t, w, "sess", func(state PlanModeState) bool {
		return !state.Active && state.Pending && state.Seq == 5
	})
	require.Equal(t, PlanModeState{Active: false, Pending: true, Seq: 5}, update.State)

	// SetPlanMode calls sideband plan.set, caches the result, and emits an
	// update; the command never routes through ACP session/set_mode.
	host, ok := any(w).(PlanModeHost)
	require.True(t, ok)
	state, err := host.SetPlanMode(context.Background(), "sess", true)
	require.NoError(t, err)
	require.Equal(t, PlanModeState{Active: true, Outcome: "committed"}, state)
	require.Eventually(t, func() bool {
		requests := srv.planSetRequests()
		return len(requests) == 1 && requests[0]["sessionId"] == "sess" && requests[0]["active"] == true
	}, 2*time.Second, 5*time.Millisecond)
	waitPlanModeUpdate(t, w, "sess", func(state PlanModeState) bool {
		return state.Active && !state.Pending
	})
	cached, ok := w.PlanModeState("sess")
	require.True(t, ok)
	require.True(t, cached.Active)
	require.False(t, cached.Pending)

	// A failed set returns an error and leaves the cached state untouched.
	srv.setPlanErrs(nil, &wsFakeSidebandRPCError{
		Code:    sideband.CodeFeatureUnavailable,
		Message: "Plan mode service unavailable",
		Data:    json.RawMessage(`{"code":"FEATURE_UNAVAILABLE","feature":"plan","services":["planMode"]}`),
	})
	_, err = host.SetPlanMode(context.Background(), "sess", false)
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrPlanModeUnavailable))
	require.Contains(t, err.Error(), "Plan mode service unavailable")
	cached, ok = w.PlanModeState("sess")
	require.True(t, ok)
	require.True(t, cached.Active, "a failed plan.set must not change the cached state")
	srv.setPlanErrs(nil, nil)

	// Disconnect clears every cached plan state and tells the UI.
	conn.close()
	waitWorkspaceCondition(t, "sideband plan cleared on disconnect", func() bool {
		_, ok := w.PlanModeState("sess")
		return !w.PlanModeAvailable() && !ok
	})
	waitPlanModeUpdate(t, w, "sess", func(state PlanModeState) bool {
		return !state.Active && !state.Pending
	})

	// Reconnect refreshes the state again for known sessions.
	srv.setPlanState("sess", true, false)
	conn2 := srv.waitConn(t)
	conn2.waitSubscribed(t)
	waitWorkspaceCondition(t, "sideband plan reconnected", func() bool {
		state, ok := w.PlanModeState("sess")
		return w.SidebandActive() && w.PlanModeAvailable() && ok && state.Active && !state.Pending
	})
	require.Contains(t, conn2.initRequestedFeatures(), sidebandPlanFeature)
	require.Contains(t, conn2.subscribeChannels(), sidebandPlanChannel)
}

func TestWorkspaceSidebandPlanRefreshesOnSessionSwitch(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	srv.setPlanState("sess-a", false, false)
	srv.setPlanState("sess-b", true, false)
	markSidebandSessionLoaded(w, "sess-a")
	markSidebandSessionLoaded(w, "sess-b")
	conn := connectWorkspaceSideband(t, w, srv)
	waitWorkspaceCondition(t, "plan state refreshed for sessions", func() bool {
		a, okA := w.PlanModeState("sess-a")
		b, okB := w.PlanModeState("sess-b")
		return okA && okB && !a.Active && b.Active
	})
	_ = conn
	countPlanGets := func(sessionID string) int {
		n := 0
		for _, req := range srv.planGetRequests() {
			if req["sessionId"] == sessionID {
				n++
			}
		}
		return n
	}
	beforeB := countPlanGets("sess-b")
	require.NoError(t, w.SetCurrentSession(context.Background(), "sess-b"))
	waitWorkspaceCondition(t, "plan.get requested for current session", func() bool {
		return countPlanGets("sess-b") > beforeB
	})
	beforeA := countPlanGets("sess-a")
	require.NoError(t, w.SetCurrentSession(context.Background(), "sess-a"))
	waitWorkspaceCondition(t, "plan.get requested after switch back", func() bool {
		return countPlanGets("sess-a") > beforeA
	})

	// A session-scoped forget drops only that session and emits a clear.
	w.forgetSidebandPlan("sess-a")
	_, ok := w.PlanModeState("sess-a")
	require.False(t, ok)
	state, ok := w.PlanModeState("sess-b")
	require.True(t, ok)
	require.True(t, state.Active)
	waitPlanModeUpdate(t, w, "sess-a", func(state PlanModeState) bool {
		return !state.Active && !state.Pending
	})
}

func TestWorkspaceSidebandPlanAbsentFallsBack(t *testing.T) {
	features := map[string]any{
		"streaming":      map[string]any{"version": 1, "state": "ready", "methods": []string{"assistant/stream"}},
		"session-events": map[string]any{"version": 1, "state": "ready", "methods": []string{"session/event"}},
	}
	srv := startWSFakeSidebandWithFeatures(t, features)
	srv.strictChannels = true
	w := newSidebandStreamWorkspace(t)
	markSidebandSessionLoaded(w, "sess")
	useWSFakeSidebandDiscovery(t, srv)
	w.startSideband()
	conn1 := srv.waitConn(t)
	conn2 := srv.waitConn(t)
	_ = conn1
	conn2.waitSubscribed(t)
	waitWorkspaceCondition(t, "sideband active with fallback channels", func() bool {
		return w.SidebandActive()
	})

	require.Contains(t, conn2.initRequestedFeatures(), sidebandPlanFeature,
		"plan is requested optionally even when absent")
	require.ElementsMatch(t, []string{"stream", "session"}, conn2.subscribeChannels())
	require.False(t, w.PlanModeAvailable())
	_, ok := w.PlanModeState("sess")
	require.False(t, ok)
	_, err := w.SetPlanMode(context.Background(), "sess", true)
	require.ErrorIs(t, err, ErrPlanModeUnavailable)
	require.Empty(t, srv.planGetRequests())
	require.Empty(t, srv.planSetRequests())
}

func TestWorkspaceSidebandPlanServiceUnavailableFeature(t *testing.T) {
	features := defaultWSFakeFeatures()
	features["plan"] = map[string]any{
		"version":           1,
		"state":             "ready",
		"methods":           []string{"plan.get", "plan.set", "plan/update"},
		"services":          []string{"planMode"},
		"servicesAvailable": false,
	}
	srv := startWSFakeSidebandWithFeatures(t, features)
	w := newSidebandStreamWorkspace(t)
	conn := connectWorkspaceSideband(t, w, srv)
	require.Contains(t, conn.initRequestedFeatures(), sidebandPlanFeature)
	require.False(t, w.SidebandFeatureAvailable(sidebandPlanFeature),
		"a ready plan feature whose planMode service is absent must not be reported available")
	require.False(t, w.PlanModeAvailable())
	_, err := w.SetPlanMode(context.Background(), "sess", true)
	require.ErrorIs(t, err, ErrPlanModeUnavailable)
}

func TestWorkspaceSidebandPlanUsesProjectionPending(t *testing.T) {
	srv := startWSFakeSideband(t)
	srv.setPlanState("sess", false, true)
	w := newSidebandStreamWorkspace(t)
	markSidebandSessionLoaded(w, "sess")
	_ = connectWorkspaceSideband(t, w, srv)
	waitWorkspaceCondition(t, "projected pending state cached", func() bool {
		state, ok := w.PlanModeState("sess")
		return ok && !state.Active && state.Pending
	})
}

func TestMergeCommandsPreservesDescriptorIdentity(t *testing.T) {
	merged := mergeCommands(
		[]AgentCommand{{Name: "plan", Description: "ACP plan"}},
		[]AgentCommand{{
			Name:         "plan",
			Description:  "Enter or leave plan mode",
			Hint:         "[off|message]",
			DefinitionID: "@deepseek-ai/dsh-plan-mode",
			Source:       "@deepseek-ai/dsh-plan-mode",
		}},
	)
	require.Len(t, merged, 1)
	require.Equal(t, AgentCommand{
		Name:         "plan",
		Description:  "Enter or leave plan mode",
		Hint:         "[off|message]",
		DefinitionID: "@deepseek-ai/dsh-plan-mode",
		Source:       "@deepseek-ai/dsh-plan-mode",
	}, merged[0])
}
