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

func TestWorkspaceSidebandRecapHostRoundTrip(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	markSidebandSessionLoaded(w, "sess")

	require.False(t, w.RecapAvailable(), "availability must not come from an agent name")
	host, ok := any(w).(RecapHost)
	require.True(t, ok, "ACPWorkspace must advertise the recap host")
	_, err := host.GenerateRecap(context.Background(), "sess", false)
	require.ErrorIs(t, err, sideband.ErrFeatureUnavailable)

	srv.setRecapHandler(func(params map[string]any) (any, *wsFakeSidebandRPCError) {
		return map[string]any{
			"summary": "We discussed the recap UI.",
			"title":   "Recap UI work",
		}, nil
	})

	conn := connectWorkspaceSideband(t, w, srv)
	require.Contains(t, conn.initRequestedFeatures(), sidebandRecapFeature)
	waitWorkspaceCondition(t, "sideband recap available", func() bool {
		return w.SidebandFeatureAvailable(sidebandRecapFeature) && host.RecapAvailable()
	})

	result, err := host.GenerateRecap(context.Background(), "sess", false)
	require.NoError(t, err)
	require.Equal(t, RecapResult{Summary: "We discussed the recap UI.", Title: "Recap UI work"}, result)
	requests := srv.recapRequests()
	require.Len(t, requests, 1)
	require.Equal(t, "sess", requests[0]["sessionId"])
	_, hasForce := requests[0]["force"]
	require.False(t, hasForce, "force=false is omitted")

	result, err = host.GenerateRecap(context.Background(), "sess", true)
	require.NoError(t, err)
	require.Equal(t, "We discussed the recap UI.", result.Summary)
	requests = srv.recapRequests()
	require.Len(t, requests, 2)
	require.Equal(t, true, requests[1]["force"])

	// Caller deadline is honored.
	deadline, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err = host.GenerateRecap(deadline, "sess", false)
	require.NoError(t, err)

	// Typed RPC errors (including RECAP_NO_ACTIVITY data) are preserved.
	srv.setRecapHandler(func(params map[string]any) (any, *wsFakeSidebandRPCError) {
		return nil, &wsFakeSidebandRPCError{
			Code:    sideband.CodeInternalError,
			Message: "No activity",
			Data:    json.RawMessage(`{"code":"RECAP_NO_ACTIVITY"}`),
		}
	})
	_, err = host.GenerateRecap(context.Background(), "sess", false)
	require.Error(t, err)
	var rpcErr *sideband.RPCError
	require.True(t, errors.As(err, &rpcErr))
	require.Equal(t, sideband.CodeInternalError, rpcErr.Code)
	require.JSONEq(t, `{"code":"RECAP_NO_ACTIVITY"}`, string(rpcErr.Data))

	// FEATURE_UNAVAILABLE keeps its RPC error and matches the sentinel.
	srv.setRecapHandler(func(params map[string]any) (any, *wsFakeSidebandRPCError) {
		return nil, &wsFakeSidebandRPCError{
			Code:    sideband.CodeFeatureUnavailable,
			Message: "Recap unavailable",
			Data:    json.RawMessage(`{"code":"FEATURE_UNAVAILABLE","feature":"recap","services":["recap"]}`),
		}
	})
	_, err = host.GenerateRecap(context.Background(), "sess", false)
	require.ErrorIs(t, err, sideband.ErrFeatureUnavailable)
	require.True(t, errors.As(err, &rpcErr))

	// Recap is auxiliary: no transcript or main turn was created.
	require.Empty(t, snapshotMessages(w, "sess"))
	require.False(t, w.AgentIsBusy())

	// Disconnect makes the feature unavailable and calls fail cleanly.
	conn.close()
	waitWorkspaceCondition(t, "recap unavailable after disconnect", func() bool {
		return !w.RecapAvailable() && !w.SidebandFeatureAvailable(sidebandRecapFeature)
	})
	_, err = host.GenerateRecap(context.Background(), "sess", false)
	require.ErrorIs(t, err, sideband.ErrFeatureUnavailable)
}

func TestWorkspaceSidebandRecapAbsentAndServiceUnavailable(t *testing.T) {
	features := map[string]any{
		"streaming":      map[string]any{"version": 1, "state": "ready", "methods": []string{"assistant/stream"}},
		"session-events": map[string]any{"version": 1, "state": "ready", "methods": []string{"session/event"}},
		"recap": map[string]any{
			"version":           1,
			"state":             "ready",
			"methods":           []string{"recap.generate"},
			"services":          []string{"recap"},
			"servicesAvailable": false,
		},
		"btw": map[string]any{
			"version":           1,
			"state":             "ready",
			"methods":           []string{"btw.ask", "btw.cancel"},
			"services":          []string{"btw"},
			"servicesAvailable": false,
		},
	}
	srv := startWSFakeSidebandWithFeatures(t, features)
	srv.strictChannels = true
	w := newSidebandStreamWorkspace(t)
	markSidebandSessionLoaded(w, "sess")
	useWSFakeSidebandDiscovery(t, srv)
	w.startSideband()
	_ = srv.waitConn(t) // first attempt rejected optional channels
	conn := srv.waitConn(t)
	conn.waitSubscribed(t)
	waitWorkspaceCondition(t, "sideband active", func() bool { return w.SidebandActive() })
	require.Contains(t, conn.initRequestedFeatures(), sidebandRecapFeature)
	require.Contains(t, conn.initRequestedFeatures(), sidebandBtwFeature)
	require.False(t, w.RecapAvailable(), "servicesAvailable=false must hide the feature")
	require.False(t, w.SideQuestionAvailable(), "servicesAvailable=false must hide the feature")
	// No channels were requested for recap/btw.
	require.NotContains(t, conn.subscribeChannels(), "recap")
	require.NotContains(t, conn.subscribeChannels(), "btw")
}

func TestWorkspaceSidebandBtwHostRoundTrip(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	markSidebandSessionLoaded(w, "sess")

	require.False(t, w.SideQuestionAvailable(), "availability must not come from an agent name")
	host, ok := any(w).(SideQuestionHost)
	require.True(t, ok, "ACPWorkspace must advertise the side question host")
	_, err := host.AskSideQuestion(context.Background(), "sess", "What changed?", nil, "req-1")
	require.ErrorIs(t, err, sideband.ErrFeatureUnavailable)
	_, err = host.CancelSideQuestion(context.Background(), "sess", "req-1")
	require.ErrorIs(t, err, sideband.ErrFeatureUnavailable)

	var gotCancel map[string]any
	srv.setBtwHandlers(
		func(params map[string]any) (any, *wsFakeSidebandRPCError) {
			return map[string]any{"answer": "The parser was updated."}, nil
		},
		func(params map[string]any) (any, *wsFakeSidebandRPCError) {
			gotCancel = params
			return map[string]any{"cancelled": true, "count": 1}, nil
		},
	)

	conn := connectWorkspaceSideband(t, w, srv)
	require.Contains(t, conn.initRequestedFeatures(), sidebandBtwFeature)
	waitWorkspaceCondition(t, "sideband btw available", func() bool {
		return w.SidebandFeatureAvailable(sidebandBtwFeature) && host.SideQuestionAvailable()
	})

	history := []SideQuestionTurn{
		{Question: "First?", Answer: "One."},
		{Question: "Second?", Answer: "Two."},
	}
	answer, err := host.AskSideQuestion(context.Background(), "sess", "What changed?", history, "req-1")
	require.NoError(t, err)
	require.Equal(t, "The parser was updated.", answer)
	asks := srv.btwAskRequests()
	require.Len(t, asks, 1)
	require.Equal(t, "sess", asks[0]["sessionId"])
	require.Equal(t, "What changed?", asks[0]["question"])
	require.Equal(t, "req-1", asks[0]["requestId"])
	rawHistory, ok := asks[0]["history"].([]any)
	require.True(t, ok)
	require.Len(t, rawHistory, 2)
	first, ok := rawHistory[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "First?", first["question"])
	require.Equal(t, "One.", first["answer"])

	// A request without history or requestId omits both fields.
	_, err = host.AskSideQuestion(context.Background(), "sess", "Plain?", nil, "")
	require.NoError(t, err)
	asks = srv.btwAskRequests()
	require.Len(t, asks, 2)
	_, hasHistory := asks[1]["history"]
	_, hasRequestID := asks[1]["requestId"]
	require.False(t, hasHistory)
	require.False(t, hasRequestID)

	cancelled, err := host.CancelSideQuestion(context.Background(), "sess", "req-1")
	require.NoError(t, err)
	require.True(t, cancelled)
	require.Equal(t, "sess", gotCancel["sessionId"])
	require.Equal(t, "req-1", gotCancel["requestId"])
	require.Len(t, srv.btwCancelRequests(), 1)

	// Typed errors are preserved: INVALID_PARAMS, CANCELLED, FEATURE_UNAVAILABLE.
	srv.setBtwHandlers(
		func(params map[string]any) (any, *wsFakeSidebandRPCError) {
			return nil, &wsFakeSidebandRPCError{
				Code:    sideband.CodeInvalidParams,
				Message: "question required",
				Data:    json.RawMessage(`{"code":"INVALID_PARAMS"}`),
			}
		},
		nil,
	)
	_, err = host.AskSideQuestion(context.Background(), "sess", "", nil, "req-2")
	require.Error(t, err)
	var rpcErr *sideband.RPCError
	require.True(t, errors.As(err, &rpcErr))
	require.Equal(t, sideband.CodeInvalidParams, rpcErr.Code)
	require.JSONEq(t, `{"code":"INVALID_PARAMS"}`, string(rpcErr.Data))

	srv.setBtwHandlers(
		nil,
		func(params map[string]any) (any, *wsFakeSidebandRPCError) {
			return nil, &wsFakeSidebandRPCError{
				Code:    sideband.CodeCancelled,
				Message: "cancelled",
				Data:    json.RawMessage(`{"code":"CANCELLED"}`),
			}
		},
	)
	_, err = host.CancelSideQuestion(context.Background(), "sess", "req-2")
	require.Error(t, err)
	require.True(t, errors.As(err, &rpcErr))
	require.Equal(t, sideband.CodeCancelled, rpcErr.Code)

	srv.setBtwHandlers(
		func(params map[string]any) (any, *wsFakeSidebandRPCError) {
			return nil, &wsFakeSidebandRPCError{
				Code:    sideband.CodeFeatureUnavailable,
				Message: "BTW unavailable",
				Data:    json.RawMessage(`{"code":"FEATURE_UNAVAILABLE","feature":"btw","services":["btw"]}`),
			}
		},
		nil,
	)
	_, err = host.AskSideQuestion(context.Background(), "sess", "Hi?", nil, "req-3")
	require.ErrorIs(t, err, sideband.ErrFeatureUnavailable)
	require.True(t, errors.As(err, &rpcErr))

	// Side questions never become transcript messages.
	require.Empty(t, snapshotMessages(w, "sess"))
	require.False(t, w.AgentIsBusy())

	conn.close()
	waitWorkspaceCondition(t, "btw unavailable after disconnect", func() bool {
		return !w.SideQuestionAvailable() && !w.SidebandFeatureAvailable(sidebandBtwFeature)
	})
	_, err = host.AskSideQuestion(context.Background(), "sess", "After disconnect", nil, "req-4")
	require.ErrorIs(t, err, sideband.ErrFeatureUnavailable)
	_, err = host.CancelSideQuestion(context.Background(), "sess", "req-4")
	require.ErrorIs(t, err, sideband.ErrFeatureUnavailable)
}
