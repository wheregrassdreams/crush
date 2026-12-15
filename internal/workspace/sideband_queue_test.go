package workspace

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/sideband"
)

func queueFakeFeatures(available bool) map[string]any {
	features := defaultWSFakeFeatures()
	features["queue"] = map[string]any{
		"version":           1,
		"state":             "ready",
		"methods":           []string{"queue.list", "queue.submit", "queue.update", "queue.clear", "queue/updated"},
		"services":          []string{"agents", "attachments"},
		"servicesAvailable": available,
	}
	return features
}

func queueFakeItem(id, placement, text string, ordinal int) map[string]any {
	attachment := map[string]any{
		"id":        "att-1",
		"mediaType": "image/png",
		"name":      "shot.png",
	}
	_ = attachment
	source := map[string]any{"kind": "user"}
	internal := false
	if placement == QueuePlacementContext {
		source = map[string]any{"kind": "plugin-context"}
		internal = true
	}
	item := map[string]any{
		"id":        id,
		"placement": placement,
		"mode":      "queue",
		"rpcId":     "req-" + id,
		"source":    source,
		"internal":  internal,
		"ordinal":   ordinal,
		"createdAt": time.Now().Add(-time.Minute).UnixMilli(),
		"content": []map[string]any{
			{"type": "text", "text": text},
		},
		"summary": map[string]any{
			"text":        text,
			"attachments": []any{},
			"blockTypes":  []string{"text"},
		},
	}
	if placement == QueuePlacementSteering {
		item["mode"] = QueueModeSteer
	}
	if placement == QueuePlacementContext {
		item["mode"] = "context"
	}
	return item
}

func queueFakeInternalItem(id, kind, form, text string, ordinal int) map[string]any {
	item := queueFakeItem(id, QueuePlacementContext, text, ordinal)
	source := map[string]any{"kind": kind}
	if form != "" {
		source["form"] = form
	}
	item["source"] = source
	item["internal"] = true
	return item
}

func queueFakeSnapshot(sessionID string, running bool, items ...map[string]any) map[string]any {
	nextTurn := []any{}
	nextStep := []any{}
	all := make([]any, 0, len(items))
	for _, item := range items {
		all = append(all, item)
		if item["placement"] == QueuePlacementQueued {
			nextTurn = append(nextTurn, item)
		} else {
			nextStep = append(nextStep, item)
		}
	}
	return map[string]any{
		"sessionId": sessionID,
		"running":   running,
		"nextTurn":  nextTurn,
		"nextStep":  nextStep,
		"items":     all,
	}
}

func waitQueueUpdate(t *testing.T, w *ACPWorkspace, sessionID string) QueueUpdate {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case raw := <-w.events:
			update, ok := raw.(QueueUpdate)
			if !ok {
				continue
			}
			if update.SessionID == sessionID || update.SessionID == "" || sessionID == "" {
				return update
			}
		case <-deadline:
			t.Fatalf("timed out waiting for QueueUpdate for session %q", sessionID)
			return QueueUpdate{}
		}
	}
}

func TestWorkspaceSidebandQueueHostRoundTrip(t *testing.T) {
	srv := startWSFakeSidebandWithFeatures(t, queueFakeFeatures(true))
	w := newSidebandStreamWorkspace(t)
	w.agentName = "dsh"
	w.agentInfo.Name = "dsh"
	require.False(t, w.SidebandQueueAvailable(), "availability must not come from the agent name")
	require.False(t, w.QueueAvailable())
	require.Nil(t, w.QueueItems("sess"))

	var mu sync.Mutex
	items := []map[string]any{
		queueFakeItem("msg-1", QueuePlacementQueued, "first queued", 0),
		queueFakeItem("msg-2", QueuePlacementSteering, "steer this", 1),
		queueFakeItem("msg-3", QueuePlacementContext, "injected context", 2),
		queueFakeInternalItem("msg-plan", "plan-mode", "notice", "The user switched this session to plan mode.", 3),
	}
	listErr := false
	srv.setQueueHandlers(
		func(sessionID string) (any, *wsFakeSidebandRPCError) {
			mu.Lock()
			defer mu.Unlock()
			if listErr {
				return nil, &wsFakeSidebandRPCError{
					Code:    sideband.CodeNotFound,
					Message: "Session is not live",
					Data:    json.RawMessage(`{"code":"SESSION_NOT_LIVE","sessionId":"sess"}`),
				}
			}
			return queueFakeSnapshot(sessionID, true, items...), nil
		},
		func(params map[string]any) (any, *wsFakeSidebandRPCError) {
			sessionID, _ := params["sessionId"].(string)
			mode, _ := params["mode"].(string)
			mu.Lock()
			items = append(items, queueFakeItem("msg-new", QueuePlacementQueued, "submitted", len(items)))
			mu.Unlock()
			return map[string]any{
				"accepted":  true,
				"sessionId": sessionID,
				"requestId": "req-new",
				"itemId":    "msg-new",
				"mode":      mode,
				"queue":     queueFakeSnapshot(sessionID, true, items...),
			}, nil
		},
		func(params map[string]any) (any, *wsFakeSidebandRPCError) {
			sessionID, _ := params["sessionId"].(string)
			itemID, _ := params["itemId"].(string)
			action, _ := params["action"].(map[string]any)
			kind, _ := action["kind"].(string)
			mu.Lock()
			items = items[:0]
			for _, item := range []map[string]any{
				queueFakeItem("msg-1", QueuePlacementQueued, "edited text", 0),
			} {
				if kind == QueueActionRemove && itemID == "msg-1" {
					continue
				}
				items = append(items, item)
			}
			snapshot := queueFakeSnapshot(sessionID, true, items...)
			mu.Unlock()
			return map[string]any{
				"accepted":  true,
				"sessionId": sessionID,
				"itemId":    itemID,
				"action":    kind,
				"queue":     snapshot,
			}, nil
		},
		func(sessionID string) (any, *wsFakeSidebandRPCError) {
			mu.Lock()
			cleared := len(items)
			items = nil
			mu.Unlock()
			return map[string]any{
				"accepted":  true,
				"sessionId": sessionID,
				"cleared":   cleared,
				"queue":     queueFakeSnapshot(sessionID, true),
			}, nil
		},
	)

	conn := connectWorkspaceSideband(t, w, srv)
	require.True(t, w.SidebandQueueAvailable())
	require.True(t, w.QueueAvailable())
	require.True(t, w.SidebandFeatureAvailable("queue"))
	require.Contains(t, conn.initRequestedFeatures(), "queue")
	require.Contains(t, conn.subscribeChannels(), "queue")

	// Current-session changes refresh queue.list for loaded sessions only.
	require.NoError(t, w.SetCurrentSession(context.Background(), "sess"))
	time.Sleep(50 * time.Millisecond)
	require.Empty(t, srv.queueListRequests(), "unloaded sessions must not be listed")
	markSidebandSessionLoaded(w, "sess")
	require.NoError(t, w.SetCurrentSession(context.Background(), "sess"))
	waitQueueUpdate(t, w, "sess")
	require.Equal(t, []string{"sess"}, srv.queueListRequests())

	got := w.QueueItems("sess")
	require.Len(t, got, 2, "internal/context items must not be returned as user queue items")
	require.Equal(t, "msg-1", got[0].ID)
	require.Equal(t, QueuePlacementQueued, got[0].Placement)
	require.Equal(t, QueueModeQueue, got[0].Mode)
	require.Equal(t, "req-msg-1", got[0].RPCID)
	require.Equal(t, "user", got[0].SourceKind)
	require.Empty(t, got[0].SourceForm)
	require.False(t, got[0].Internal)
	require.Equal(t, 0, got[0].Ordinal)
	require.Equal(t, 1, got[1].Ordinal)
	require.False(t, got[0].CreatedAt.IsZero())
	require.Equal(t, "first queued", got[0].Summary.Text)
	require.Equal(t, []string{"text"}, got[0].Summary.BlockTypes)
	require.Equal(t, []QueueContentPart{{Type: "text", Text: "first queued"}}, got[0].Content)
	require.Equal(t, QueuePlacementSteering, got[1].Placement)
	require.Equal(t, QueueModeSteer, got[1].Mode)
	require.Equal(t, "user", got[1].SourceKind)

	// Internal cached items are rejected locally before any queue.update RPC.
	err := w.UpdateQueueItem(context.Background(), "sess", "msg-plan", QueueActionRemove, nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "internal")
	require.Empty(t, srv.queueUpdateRequests())

	// queue/updated replaces the session snapshot and emits QueueUpdate.
	require.NoError(t, conn.pushQueueUpdated(func() map[string]any {
		snap := queueFakeSnapshot("sess", true,
			queueFakeItem("msg-4", QueuePlacementQueued, "from notification", 0))
		snap["seq"] = 33
		return snap
	}()))
	waitQueueUpdate(t, w, "sess")
	got = w.QueueItems("sess")
	require.Len(t, got, 1)
	require.Equal(t, "msg-4", got[0].ID)
	require.Equal(t, int64(33), got[0].Seq)
	mu.Lock()
	items = []map[string]any{queueFakeItem("msg-4", QueuePlacementQueued, "from notification", 0)}
	mu.Unlock()

	// queue.submit sends content and mode, caches result snapshot.
	res, err := w.SubmitQueueItem(context.Background(), "sess",
		[]QueueContentPart{{Type: "text", Text: "submitted"}}, QueueModeQueue)
	require.NoError(t, err)
	require.True(t, res.Accepted)
	require.Equal(t, "msg-new", res.ItemID)
	require.Equal(t, QueueModeQueue, res.Mode)
	submits := srv.queueSubmitRequests()
	require.Len(t, submits, 1)
	require.Equal(t, "sess", submits[0]["sessionId"])
	require.Equal(t, QueueModeQueue, submits[0]["mode"])
	require.Equal(t, []any{map[string]any{"type": "text", "text": "submitted"}}, submits[0]["content"])
	require.Len(t, w.QueueItems("sess"), 2)

	// queue.update edit/remove/steer send the action union.
	require.NoError(t, w.UpdateQueueItem(context.Background(), "sess", "msg-1", QueueActionEdit,
		QueueTextContent("edited text")))
	updates := srv.queueUpdateRequests()
	require.Len(t, updates, 1)
	require.Equal(t, "msg-1", updates[0]["itemId"])
	editAction := updates[0]["action"].(map[string]any)
	require.Equal(t, QueueActionEdit, editAction["kind"])
	require.Equal(t, []any{map[string]any{"type": "text", "text": "edited text"}}, editAction["content"])

	require.NoError(t, w.UpdateQueueItem(context.Background(), "sess", "msg-2", QueueActionSteer, nil))
	require.NoError(t, w.UpdateQueueItem(context.Background(), "sess", "msg-2", QueueActionRemove, nil))
	updates = srv.queueUpdateRequests()
	require.Len(t, updates, 3)
	require.Equal(t, QueueActionSteer, updates[1]["action"].(map[string]any)["kind"])
	require.Equal(t, QueueActionRemove, updates[2]["action"].(map[string]any)["kind"])
	require.Nil(t, updates[1]["action"].(map[string]any)["content"])

	// queue.clear returns the cleared count and updates the cache.
	cleared, err := w.ClearQueue(context.Background(), "sess")
	require.NoError(t, err)
	require.Equal(t, 1, cleared)
	require.Equal(t, []string{"sess"}, srv.queueClearRequests())
	require.Empty(t, w.QueueItems("sess"))

	// RPC errors preserve code and data, and leave the cache unchanged.
	mu.Lock()
	listErr = true
	mu.Unlock()
	err = w.RefreshQueue(context.Background(), "sess")
	require.Error(t, err)
	var rpcErr *sideband.RPCError
	require.ErrorAs(t, err, &rpcErr)
	require.Equal(t, sideband.CodeNotFound, rpcErr.Code)
	require.Contains(t, string(rpcErr.Data), "SESSION_NOT_LIVE")

	// Disconnect clears cached state so the UI hides stale items.
	srv.close()
	conn.close()
	waitWorkspaceCondition(t, "sideband disconnected", func() bool { return !w.SidebandActive() })
	require.Nil(t, w.QueueItems("sess"))
}

func TestWorkspaceSidebandQueueSourceMetadataAndFiltering(t *testing.T) {
	view := sidebandQueueSnapshotView{
		SessionID: "sess",
		Items: []sidebandQueueItemView{
			{
				ID:        "msg-user",
				Placement: QueuePlacementQueued,
				Mode:      QueueModeQueue,
				Source:    &sidebandQueueSourceView{Kind: "user"},
				Content:   []sidebandQueueContentPartView{{Type: "text", Text: "user queued"}},
			},
			{
				ID:        "msg-retry",
				Placement: QueuePlacementSteering,
				Mode:      QueueModeSteer,
				Source:    &sidebandQueueSourceView{Kind: "retry"},
				Content:   []sidebandQueueContentPartView{{Type: "text", Text: "retried prompt"}},
			},
			{
				ID:        "msg-plan",
				Placement: QueuePlacementContext,
				Mode:      "context",
				Source:    &sidebandQueueSourceView{Kind: "plan-mode", Form: "notice"},
				Internal:  true,
				Content:   []sidebandQueueContentPartView{{Type: "text", Text: "plan mode notice"}},
			},
			{
				ID:        "msg-legacy-context",
				Placement: QueuePlacementContext,
				Mode:      "context",
				Content:   []sidebandQueueContentPartView{{Type: "text", Text: "legacy context"}},
			},
		},
	}
	snapshot := queueSnapshotFromView(view, "sess")
	require.Len(t, snapshot.Items, 4)
	plan := snapshot.Items[2]
	require.Equal(t, "plan-mode", plan.SourceKind)
	require.Equal(t, "notice", plan.SourceForm)
	require.True(t, plan.Internal)
	require.False(t, plan.UserFacing())
	require.Equal(t, "msg-legacy-context", snapshot.Items[3].ID)
	require.False(t, snapshot.Items[3].UserFacing(), "legacy context placement stays hidden")

	visible := filterUserQueueItems(snapshot.Items)
	require.Len(t, visible, 2)
	require.Equal(t, "msg-user", visible[0].ID)
	require.Equal(t, "user", visible[0].SourceKind)
	require.True(t, visible[0].UserFacing())
	require.Equal(t, "msg-retry", visible[1].ID)
	require.Equal(t, "retry", visible[1].SourceKind)
	require.True(t, visible[1].UserFacing())
}

func TestWorkspaceSidebandQueueAbsentOrUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name     string
		features map[string]any
	}{
		{name: "feature absent", features: defaultWSFakeFeatures()},
		{name: "service unavailable", features: queueFakeFeatures(false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := startWSFakeSidebandWithFeatures(t, tc.features)
			w := newSidebandStreamWorkspace(t)
			w.agentName = "dsh"
			w.agentInfo.Name = "dsh"
			markSidebandSessionLoaded(w, "sess")
			w.busy = map[string]bool{"sess": true}
			conn := connectWorkspaceSideband(t, w, srv)
			require.Contains(t, conn.initRequestedFeatures(), "queue", "queue is requested optionally")
			require.Contains(t, conn.subscribeChannels(), "queue")
			require.True(t, w.SidebandActive())
			require.False(t, w.SidebandQueueAvailable())
			require.False(t, w.QueueAvailable())
			require.Nil(t, w.QueueItems("sess"))

			require.ErrorIs(t, w.RefreshQueue(context.Background(), "sess"), sideband.ErrFeatureUnavailable)
			_, err := w.SubmitQueueItem(context.Background(), "sess", QueueTextContent("x"), QueueModeQueue)
			require.ErrorIs(t, err, sideband.ErrFeatureUnavailable)
			require.ErrorIs(t, w.UpdateQueueItem(context.Background(), "sess", "id", QueueActionRemove, nil), sideband.ErrFeatureUnavailable)
			_, err = w.ClearQueue(context.Background(), "sess")
			require.ErrorIs(t, err, sideband.ErrFeatureUnavailable)

			// ACP/client queue fallback is unchanged when the sideband
			// queue is absent.
			require.NoError(t, w.run(context.Background(), "sess", "second prompt", nil))
			require.Equal(t, 1, w.AgentQueuedPrompts("sess"))
			require.Equal(t, []string{"second prompt"}, w.AgentQueuedPromptsList("sess"))
			require.Empty(t, srv.queueSubmitRequests())
			require.Empty(t, srv.queueListRequests())
		})
	}
}

func TestWorkspaceSidebandQueueNoDoubleQueueAndSteer(t *testing.T) {
	srv := startWSFakeSidebandWithFeatures(t, queueFakeFeatures(true))
	w := newSidebandStreamWorkspace(t)
	markSidebandSessionLoaded(w, "sess")
	w.busy = map[string]bool{"sess": true}
	w.messages["sess"] = nil
	w.loaded["sess"] = true
	srv.setQueueHandlers(
		func(sessionID string) (any, *wsFakeSidebandRPCError) {
			return queueFakeSnapshot(sessionID, true), nil
		},
		func(params map[string]any) (any, *wsFakeSidebandRPCError) {
			sessionID, _ := params["sessionId"].(string)
			mode, _ := params["mode"].(string)
			return map[string]any{
				"accepted":  true,
				"sessionId": sessionID,
				"requestId": "req-1",
				"itemId":    "msg-1",
				"mode":      mode,
				"queue": queueFakeSnapshot(sessionID, true,
					queueFakeItem("msg-1", QueuePlacementQueued, "second prompt", 0)),
			}, nil
		},
		nil,
		nil,
	)
	_ = connectWorkspaceSideband(t, w, srv)
	require.True(t, w.SidebandQueueAvailable())

	// Busy prompt goes to queue.submit, not the local client queue and not a
	// concurrent ACP session/prompt.
	require.NoError(t, w.run(context.Background(), "sess", "second prompt", nil))
	require.Zero(t, w.AgentQueuedPrompts("sess"), "native queue must not double-queue client-side")
	require.Empty(t, w.AgentQueuedPromptsList("sess"))
	w.mu.Lock()
	require.Empty(t, w.activeTurns["sess"])
	require.Empty(t, w.messages["sess"])
	w.mu.Unlock()
	submits := srv.queueSubmitRequests()
	require.Len(t, submits, 1)
	require.Equal(t, QueueModeQueue, submits[0]["mode"])
	require.Equal(t, []any{map[string]any{"type": "text", "text": "second prompt"}}, submits[0]["content"])
	require.Len(t, w.QueueItems("sess"), 1)

	// Hidden continuations stay out of the native queue and use the client
	// fallback instead.
	hiddenCtx := hiddenUserMessageContext()
	require.NoError(t, w.run(hiddenCtx, "sess", "hidden continuation", nil))
	require.Equal(t, 1, w.AgentQueuedPrompts("sess"))
	require.Len(t, srv.queueSubmitRequests(), 1)

	// AgentSteer routes through queue.submit mode steer when the native
	// queue is ready.
	require.NoError(t, w.AgentSteer(context.Background(), "sess", "steer now"))
	submits = srv.queueSubmitRequests()
	require.Len(t, submits, 2)
	require.Equal(t, QueueModeSteer, submits[1]["mode"])
	require.Equal(t, []any{map[string]any{"type": "text", "text": "steer now"}}, submits[1]["content"])
}

func hiddenUserMessageContext() context.Context {
	return message.WithHiddenUserMessage(context.Background())
}

func TestWorkspaceSidebandQueueRefreshOnReconnectAndSessionDelete(t *testing.T) {
	srv := startWSFakeSidebandWithFeatures(t, queueFakeFeatures(true))
	w := newSidebandStreamWorkspace(t)
	markSidebandSessionLoaded(w, "sess")

	var mu sync.Mutex
	calls := 0
	srv.setQueueHandlers(
		func(sessionID string) (any, *wsFakeSidebandRPCError) {
			mu.Lock()
			calls++
			n := calls
			mu.Unlock()
			label := "first"
			if n > 1 {
				label = "second"
			}
			return queueFakeSnapshot(sessionID, true,
				queueFakeItem("msg-1", QueuePlacementQueued, label, 0)), nil
		},
		nil, nil, nil,
	)
	conn1 := connectWorkspaceSideband(t, w, srv)
	require.NoError(t, w.RefreshQueue(context.Background(), "sess"))
	require.Equal(t, "first", w.QueueItems("sess")[0].Summary.Text)

	// Drop the transport; the sideband loop reconnects and refreshes the
	// tracked session automatically.
	conn1.close()
	conn2 := srv.waitConn(t)
	conn2.waitSubscribed(t)
	waitWorkspaceCondition(t, "queue refreshed after reconnect", func() bool {
		items := w.QueueItems("sess")
		return len(items) == 1 && items[0].Summary.Text == "second"
	})
	mu.Lock()
	require.GreaterOrEqual(t, calls, 2)
	mu.Unlock()

	// Deleting a session forgets its cached queue.
	require.NoError(t, w.DeleteSession(context.Background(), "sess"))
	require.Nil(t, w.QueueItems("sess"))
}

func TestWorkspaceSidebandQueueSubmitRPCError(t *testing.T) {
	srv := startWSFakeSidebandWithFeatures(t, queueFakeFeatures(true))
	w := newSidebandStreamWorkspace(t)
	srv.setQueueHandlers(nil,
		func(params map[string]any) (any, *wsFakeSidebandRPCError) {
			return nil, &wsFakeSidebandRPCError{
				Code:    sideband.CodeNotFound,
				Message: "Session is not live",
				Data:    json.RawMessage(`{"code":"SESSION_NOT_LIVE"}`),
			}
		},
		func(params map[string]any) (any, *wsFakeSidebandRPCError) {
			return nil, &wsFakeSidebandRPCError{
				Code:    sideband.CodeNotFound,
				Message: "Queue item is no longer pending",
				Data:    json.RawMessage(`{"code":"QUEUE_ITEM_NOT_FOUND"}`),
			}
		},
		func(sessionID string) (any, *wsFakeSidebandRPCError) {
			return nil, &wsFakeSidebandRPCError{
				Code:    sideband.CodeConflict,
				Message: "subagent owned",
				Data:    json.RawMessage(`{"code":"SUBAGENT_OWNED"}`),
			}
		},
	)
	connectWorkspaceSideband(t, w, srv)
	_, err := w.SubmitQueueItem(context.Background(), "sess", QueueTextContent("x"), QueueModeQueue)
	require.Error(t, err)
	var rpcErr *sideband.RPCError
	require.ErrorAs(t, err, &rpcErr)
	require.Equal(t, sideband.CodeNotFound, rpcErr.Code)
	require.Contains(t, string(rpcErr.Data), "SESSION_NOT_LIVE")
	err = w.UpdateQueueItem(context.Background(), "sess", "missing", QueueActionRemove, nil)
	require.Error(t, err)
	require.ErrorAs(t, err, &rpcErr)
	require.Contains(t, string(rpcErr.Data), "QUEUE_ITEM_NOT_FOUND")
	_, err = w.ClearQueue(context.Background(), "sess")
	require.Error(t, err)
	require.ErrorAs(t, err, &rpcErr)
	require.Contains(t, string(rpcErr.Data), "SUBAGENT_OWNED")
}

// Compile-time assertion that the ACP workspace satisfies the native queue
// host.
var _ QueueHost = (*ACPWorkspace)(nil)
