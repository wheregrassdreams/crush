package workspace

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/sideband"
)

func sidebandSessionSummaryMap(id, title string, updatedAtMs int64, cwd string) map[string]any {
	return map[string]any{
		"sessionId":      id,
		"title":          title,
		"createdAt":      updatedAtMs - 1000,
		"updatedAt":      updatedAtMs,
		"cwd":            cwd,
		"live":           true,
		"running":        false,
		"blank":          false,
		"agentAvailable": true,
		"archived":       false,
	}
}

func waitWorkspaceSessionEvent(t *testing.T, w *ACPWorkspace, sessionID string, eventType pubsub.EventType, pred func(session.Session) bool) session.Session {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case raw := <-w.events:
			event, ok := raw.(pubsub.Event[session.Session])
			if !ok || event.Type != eventType || event.Payload.ID != sessionID {
				continue
			}
			if pred != nil && !pred(event.Payload) {
				continue
			}
			return event.Payload
		case <-deadline:
			t.Fatalf("timed out waiting for %s session event for %q", eventType, sessionID)
			return session.Session{}
		}
	}
}

func TestWorkspaceSidebandSessionsListAndMetadata(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	w.cwd = "/work"
	w.mu.Lock()
	w.sessions["sess"] = session.Session{ID: "sess", Title: "old local", UpdatedAt: 10}
	w.order = []string{"sess"}
	w.mu.Unlock()

	srv.setSessionsList(func() ([]map[string]any, *wsFakeSidebandRPCError) {
		summary := sidebandSessionSummaryMap("sess", "Sideband title", 1_700_000_005_000, "/work")
		summary["running"] = true
		summary["blank"] = false
		summary["archived"] = true
		summary["parentSessionId"] = "root"
		summary["origin"] = "subagent-parent"
		newSummary := sidebandSessionSummaryMap("new-sess", "New Sideband", 1_700_000_006_000, "/work")
		newSummary["blank"] = true
		child := sidebandSessionSummaryMap("child", "Child", 1_700_000_007_000, "/work")
		child["origin"] = "subagent"
		other := sidebandSessionSummaryMap("other", "Other", 1_700_000_008_000, "/other")
		return []map[string]any{summary, newSummary, child, other}, nil
	})
	srv.setSessionsMetadata(func(ids []string) ([]map[string]any, *wsFakeSidebandRPCError) {
		return []map[string]any{sidebandSessionSummaryMap("sess", "Metadata title", 1_700_000_009_000, "/work")}, nil
	})

	conn := connectWorkspaceSideband(t, w, srv)
	require.Contains(t, conn.initRequestedFeatures(), sidebandSessionsFeature)
	require.Contains(t, conn.subscribeChannels(), sidebandSessionsChannel)
	require.True(t, w.SidebandSessionsAvailable())
	waitWorkspaceCondition(t, "attach sessions.list applied", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		_, ok := w.sessions["new-sess"]
		return ok
	})

	sessions, err := w.ListSessions(context.Background())
	require.NoError(t, err)
	byID := make(map[string]session.Session, len(sessions))
	for _, sess := range sessions {
		byID[sess.ID] = sess
	}
	got, ok := byID["sess"]
	require.True(t, ok)
	require.Equal(t, "Sideband title", got.Title)
	require.Equal(t, int64(1_700_000_004), got.CreatedAt)
	require.Equal(t, int64(1_700_000_005), got.UpdatedAt)
	require.Equal(t, "/work", got.Cwd)
	require.True(t, got.Running)
	require.False(t, got.Blank)
	require.True(t, got.Archived)
	require.Equal(t, "root", got.ParentSessionID)
	require.Equal(t, "subagent-parent", got.Origin)

	added, ok := byID["new-sess"]
	require.True(t, ok, "sessions.list adds workspace sessions unknown to ACP")
	require.Equal(t, "New Sideband", added.Title)
	require.True(t, added.Blank)
	require.NotContains(t, byID, "child", "subagent-origin sessions stay out of the top-level list")
	require.NotContains(t, byID, "other", "sessions from another cwd are filtered out")
	require.NotEmpty(t, srv.sessionsListRequestsSnapshot())

	// A local explicit rename override wins over sideband titles.
	w.mu.Lock()
	w.titleOverride["sess"] = "Local override"
	w.mu.Unlock()
	sessions, err = w.ListSessions(context.Background())
	require.NoError(t, err)
	for _, sess := range sessions {
		if sess.ID == "sess" {
			require.Equal(t, "Local override", sess.Title)
		}
	}
}

func TestWorkspaceSidebandSessionsMetadataOnConnectAndACPPrecedence(t *testing.T) {
	t.Run("sessions.metadata refreshes current session on connect", func(t *testing.T) {
		srv := startWSFakeSideband(t)
		w := newSidebandStreamWorkspace(t)
		w.cwd = "/work"
		w.current = "sess"
		w.mu.Lock()
		w.sessions["sess"] = session.Session{ID: "sess", Title: "stale"}
		w.order = []string{"sess"}
		w.mu.Unlock()
		srv.setSessionsList(func() ([]map[string]any, *wsFakeSidebandRPCError) {
			return []map[string]any{}, nil
		})
		srv.setSessionsMetadata(func(ids []string) ([]map[string]any, *wsFakeSidebandRPCError) {
			require.Contains(t, ids, "sess")
			summary := sidebandSessionSummaryMap("sess", "Metadata title", 1_700_000_010_000, "/work")
			summary["running"] = true
			return []map[string]any{summary}, nil
		})
		_ = connectWorkspaceSideband(t, w, srv)
		waitWorkspaceCondition(t, "metadata title applied", func() bool {
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.sessions["sess"].Title == "Metadata title" && w.sessions["sess"].Running
		})
		requests := srv.sessionsMetadataRequestsSnapshot()
		require.NotEmpty(t, requests)
	})

	t.Run("ACP metadata wins over sideband fallback", func(t *testing.T) {
		srv := startWSFakeSideband(t)
		io := &fakeSessionIO{
			listResp: acpsdk.ListSessionsResponse{Sessions: []acpsdk.SessionInfo{{
				SessionId: "sess",
				Title:     ptrString("ACP title"),
				Cwd:       "/work",
				UpdatedAt: ptrString("2020-01-02T03:04:05Z"),
			}}},
		}
		w := newSidebandStreamWorkspace(t)
		w.cwd = "/work"
		w.caps.ListSessions = true
		w.sessionIO = io
		w.mu.Lock()
		w.sessions["sess"] = session.Session{ID: "sess"}
		w.order = []string{"sess"}
		w.mu.Unlock()
		srv.setSessionsList(func() ([]map[string]any, *wsFakeSidebandRPCError) {
			return []map[string]any{sidebandSessionSummaryMap("sess", "Sideband title", 1_700_000_005_000, "/work")}, nil
		})
		_ = connectWorkspaceSideband(t, w, srv)
		sessions, err := w.ListSessions(context.Background())
		require.NoError(t, err)
		require.Len(t, sessions, 1)
		require.Equal(t, "ACP title", sessions[0].Title)
		require.Equal(t, int64(1577934245), sessions[0].UpdatedAt)
	})
}

func ptrString(value string) *string { return &value }

func TestWorkspaceSidebandSessionsUpdatedNotifications(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	w.cwd = "/work"
	conn := connectWorkspaceSideband(t, w, srv)

	createdSummary := sidebandSessionSummaryMap("sess-new", "New Session", 1_700_000_001_000, "/work")
	createdSummary["blank"] = true
	require.NoError(t, conn.pushSessionUpdated(map[string]any{
		"kind":      "created",
		"sessionId": "sess-new",
		"session":   createdSummary,
	}))
	waitWorkspaceCondition(t, "created session row", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		sess, ok := w.sessions["sess-new"]
		return ok && sess.Title == "New Session" && sess.Blank && len(w.order) == 1
	})
	waitWorkspaceSessionEvent(t, w, "sess-new", pubsub.CreatedEvent, func(sess session.Session) bool {
		return sess.Title == "New Session"
	})

	statusSummary := sidebandSessionSummaryMap("sess-new", "New Session", 1_700_000_002_000, "/work")
	statusSummary["running"] = true
	require.NoError(t, conn.pushSessionUpdated(map[string]any{
		"kind":      "status",
		"sessionId": "sess-new",
		"running":   true,
		"liveAgent": true,
		"session":   statusSummary,
	}))
	waitWorkspaceCondition(t, "status running applied", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.sessions["sess-new"].Running
	})
	waitWorkspaceSessionEvent(t, w, "sess-new", pubsub.UpdatedEvent, func(sess session.Session) bool {
		return sess.Running && sess.UpdatedAt == 1_700_000_002
	})

	errorSummary := sidebandSessionSummaryMap("sess-new", "New Session", 1_700_000_003_000, "/work")
	errorSummary["running"] = false
	require.NoError(t, conn.pushSessionUpdated(map[string]any{
		"kind":      "error",
		"sessionId": "sess-new",
		"message":   "provider failure",
		"session":   errorSummary,
	}))
	waitWorkspaceSessionEvent(t, w, "sess-new", pubsub.UpdatedEvent, func(sess session.Session) bool {
		return !sess.Running && sess.UpdatedAt == 1_700_000_003
	})

	flushedSummary := sidebandSessionSummaryMap("sess-new", "New Session", 1_700_000_004_000, "/work")
	require.NoError(t, conn.pushSessionUpdated(map[string]any{
		"kind":      "flushed",
		"sessionId": "sess-new",
		"seq":       42,
		"session":   flushedSummary,
	}))
	waitWorkspaceSessionEvent(t, w, "sess-new", pubsub.UpdatedEvent, func(sess session.Session) bool {
		return sess.UpdatedAt == 1_700_000_004
	})

	titleSummary := sidebandSessionSummaryMap("sess-new", "Renamed Title", 1_700_000_005_000, "/work")
	require.NoError(t, conn.pushSessionUpdated(map[string]any{
		"kind":      "title",
		"sessionId": "sess-new",
		"title":     "Renamed Title",
		"seq":       7,
		"source":    map[string]any{"kind": "user"},
		"updatedAt": int64(1_700_000_005_000),
		"session":   titleSummary,
	}))
	waitWorkspaceCondition(t, "title notification applied", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.sessions["sess-new"].Title == "Renamed Title"
	})
	waitWorkspaceSessionEvent(t, w, "sess-new", pubsub.UpdatedEvent, func(sess session.Session) bool {
		return sess.Title == "Renamed Title" && sess.UpdatedAt == 1_700_000_005
	})

	// A local explicit rename override still wins over a sideband title
	// update while the updated timestamp still flows through applySessionInfo.
	w.mu.Lock()
	if w.titleOverride == nil {
		w.titleOverride = make(map[string]string)
	}
	w.titleOverride["sess-new"] = "Local Pin"
	w.mu.Unlock()
	require.NoError(t, conn.pushSessionUpdated(map[string]any{
		"kind":      "title",
		"sessionId": "sess-new",
		"title":     "Server Title",
		"updatedAt": int64(1_700_000_006_000),
		"session":   sidebandSessionSummaryMap("sess-new", "Server Title", 1_700_000_006_000, "/work"),
	}))
	waitWorkspaceSessionEvent(t, w, "sess-new", pubsub.UpdatedEvent, func(sess session.Session) bool {
		return sess.Title == "Local Pin" && sess.UpdatedAt == 1_700_000_006
	})

	require.NoError(t, conn.pushSessionUpdated(map[string]any{
		"kind":      "disposed",
		"sessionId": "sess-new",
	}))
	waitWorkspaceCondition(t, "disposed session removed", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		_, ok := w.sessions["sess-new"]
		return !ok && len(w.order) == 0
	})
	waitWorkspaceSessionEvent(t, w, "sess-new", pubsub.DeletedEvent, nil)
}

func TestWorkspaceSidebandSessionRename(t *testing.T) {
	t.Run("sideband rename applies returned metadata", func(t *testing.T) {
		srv := startWSFakeSideband(t)
		w := newSidebandStreamWorkspace(t)
		w.cwd = "/work"
		w.mu.Lock()
		w.sessions["sess"] = session.Session{ID: "sess", Title: "Old", Cwd: "/work", UpdatedAt: 100}
		w.order = []string{"sess"}
		w.mu.Unlock()
		srv.setSessionsRename(func(sessionID, title string) (map[string]any, *wsFakeSidebandRPCError) {
			metadata := sidebandSessionSummaryMap(sessionID, title, 1_700_000_005_000, "/work")
			metadata["running"] = true
			return map[string]any{
				"sessionId": sessionID,
				"title":     title,
				"seq":       7,
				"metadata":  metadata,
			}, nil
		})
		_ = connectWorkspaceSideband(t, w, srv)

		saved, err := w.SaveSession(context.Background(), session.Session{ID: "sess", Title: "New title", Cwd: "/work"})
		require.NoError(t, err)
		require.Equal(t, "New title", saved.Title)
		require.Equal(t, int64(1_700_000_005), saved.UpdatedAt)
		require.True(t, saved.Running)
		require.Equal(t, "/work", saved.Cwd)
		requests := srv.sessionsRenameRequestsSnapshot()
		require.Len(t, requests, 1)
		require.Equal(t, "sess", requests[0]["sessionId"])
		require.Equal(t, "New title", requests[0]["title"])
		w.mu.Lock()
		require.Equal(t, "New title", w.sessions["sess"].Title)
		require.Equal(t, "New title", w.titleOverride["sess"])
		w.mu.Unlock()
	})

	t.Run("sideband absent falls back to local persistence", func(t *testing.T) {
		w := newSidebandStreamWorkspace(t)
		w.mu.Lock()
		w.sessions["sess"] = session.Session{ID: "sess", Title: "Old", UpdatedAt: 100}
		w.mu.Unlock()
		saved, err := w.SaveSession(context.Background(), session.Session{ID: "sess", Title: "Local title"})
		require.NoError(t, err)
		require.Equal(t, "Local title", saved.Title)
		require.Greater(t, saved.UpdatedAt, int64(100))
		w.mu.Lock()
		require.Equal(t, "Local title", w.sessions["sess"].Title)
		require.Equal(t, "Local title", w.titleOverride["sess"])
		w.mu.Unlock()
	})

	t.Run("sessions feature absent falls back to local persistence", func(t *testing.T) {
		features := defaultWSFakeFeatures()
		delete(features, "sessions")
		srv := startWSFakeSidebandWithFeatures(t, features)
		w := newSidebandStreamWorkspace(t)
		w.mu.Lock()
		w.sessions["sess"] = session.Session{ID: "sess", Title: "Old", UpdatedAt: 100}
		w.mu.Unlock()
		_ = connectWorkspaceSideband(t, w, srv)
		require.False(t, w.SidebandSessionsAvailable())
		saved, err := w.SaveSession(context.Background(), session.Session{ID: "sess", Title: "Local fallback"})
		require.NoError(t, err)
		require.Equal(t, "Local fallback", saved.Title)
		require.Empty(t, srv.sessionsRenameRequestsSnapshot())
	})

	t.Run("sideband rename failure surfaces error and keeps local state", func(t *testing.T) {
		srv := startWSFakeSideband(t)
		w := newSidebandStreamWorkspace(t)
		w.mu.Lock()
		w.sessions["sess"] = session.Session{ID: "sess", Title: "Old", UpdatedAt: 100}
		w.order = []string{"sess"}
		w.mu.Unlock()
		srv.setSessionsRename(func(sessionID, title string) (map[string]any, *wsFakeSidebandRPCError) {
			return nil, &wsFakeSidebandRPCError{
				Code:    sideband.CodeNotFound,
				Message: "Session is not live",
				Data:    json.RawMessage(`{"code":"SESSION_NOT_LIVE"}`),
			}
		})
		_ = connectWorkspaceSideband(t, w, srv)
		_, err := w.SaveSession(context.Background(), session.Session{ID: "sess", Title: "Rejected title"})
		require.Error(t, err)
		require.Contains(t, err.Error(), "Session is not live")
		w.mu.Lock()
		require.Equal(t, "Old", w.sessions["sess"].Title)
		require.Equal(t, int64(100), w.sessions["sess"].UpdatedAt)
		require.Empty(t, w.titleOverride["sess"])
		w.mu.Unlock()
	})
}

func transcriptEventMap(eventType string, seq int64, data any) map[string]any {
	return map[string]any{
		"type":      eventType,
		"seq":       seq,
		"time":      time.Now().UnixMilli(),
		"surfaceOp": "append",
		"data":      data,
	}
}

func sampleTranscriptEvents() []map[string]any {
	return []map[string]any{
		transcriptEventMap("user/message", 0, map[string]any{
			"id":      "u1",
			"role":    "user",
			"source":  map[string]any{"kind": "user"},
			"content": []map[string]any{{"type": "text", "text": "Hello"}},
		}),
		transcriptEventMap("assistant/message", 1, map[string]any{
			"turn": 1,
			"step": 1,
			"message": map[string]any{
				"id":   "a1",
				"role": "assistant",
				"content": []map[string]any{
					{"type": "reasoning", "text": "think"},
					{"type": "text", "text": "Hi"},
				},
			},
			"stream": []any{},
		}),
		transcriptEventMap("tool/call", 2, map[string]any{
			"turn":      1,
			"step":      1,
			"callId":    "call-1",
			"name":      "bash",
			"arguments": `{"command":"ls"}`,
		}),
		transcriptEventMap("tool/result", 3, map[string]any{
			"turn": 1,
			"step": 1,
			"message": map[string]any{
				"id":         "r1",
				"role":       "tool",
				"toolCallId": "call-1",
				"content":    []map[string]any{{"type": "text", "text": "file"}},
				"source":     map[string]any{"kind": "tool", "callId": "call-1"},
			},
		}),
		transcriptEventMap("assistant/message", 4, map[string]any{
			"turn": 1,
			"step": 2,
			"message": map[string]any{
				"id":      "a2",
				"role":    "assistant",
				"content": []map[string]any{{"type": "text", "text": "Done"}},
			},
			"stream": []any{},
		}),
	}
}

func newSidebandHistoryWorkspace(t *testing.T, caps Capabilities, io *fakeSessionIO) (*ACPWorkspace, func() []message.Message) {
	t.Helper()
	w, cache := newHistoryTestWorkspace(t, caps, io)
	t.Cleanup(func() {
		w.cancel()
		w.shutdownSideband()
	})
	return w, func() []message.Message {
		msgs, err := cache.Load("sess")
		require.NoError(t, err)
		return msgs
	}
}

func TestWorkspaceSidebandTranscriptPopulatesAndCachesWhenACPHasNoReplay(t *testing.T) {
	srv := startWSFakeSideband(t)
	io := &fakeSessionIO{}
	w, loadCached := newSidebandHistoryWorkspace(t, Capabilities{ResumeSession: true}, io)
	w.cwd = "/work"
	srv.setSessionsTranscript(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
		return map[string]any{
			"sessionId": "sess",
			"live":      true,
			"cursor":    4,
			"events":    sampleTranscriptEvents(),
			"hasMore":   false,
		}, nil
	})
	_ = connectWorkspaceSideband(t, w, srv)

	msgs, err := w.ListMessages(context.Background(), "sess")
	require.NoError(t, err)
	require.Len(t, msgs, 3, "user, tool turn, conclusion")
	require.Equal(t, message.User, msgs[0].Role)
	require.Equal(t, "Hello", msgs[0].Content().Text)
	require.Equal(t, "think", msgs[1].ReasoningContent().Thinking)
	require.Equal(t, "Hi", msgs[1].Content().Text)
	require.Len(t, msgs[1].ToolCalls(), 1)
	require.Equal(t, "call-1", msgs[1].ToolCalls()[0].ID)
	require.Equal(t, "bash", msgs[1].ToolCalls()[0].Name)
	require.Equal(t, `{"command":"ls"}`, msgs[1].ToolCalls()[0].Input)
	require.Len(t, msgs[1].ToolResults(), 1)
	require.Equal(t, "file", msgs[1].ToolResults()[0].Content)
	require.True(t, msgs[1].ToolCalls()[0].Finished)
	require.Equal(t, "Done", msgs[2].Content().Text)
	require.NotEmpty(t, w.Items("sess"), "sideband replay must populate the item fold")

	requests := srv.sessionsTranscriptRequestsSnapshot()
	require.Len(t, requests, 1)
	require.Equal(t, "sess", requests[0]["sessionId"])
	require.Equal(t, "surface", requests[0]["view"])

	// The fetched transcript is marked dirty and persists through the normal
	// cache writer without going through any cache internals.
	w.flushTranscript("sess")
	cached := loadCached()
	require.Len(t, cached, 3)
	require.Equal(t, "Hello", cached[0].Content().Text)
	require.Equal(t, "Done", cached[2].Content().Text)

	// Reading again is a snapshot, not another fetch or a duplicate fold.
	again, err := w.ListMessages(context.Background(), "sess")
	require.NoError(t, err)
	require.Len(t, again, 3)
	require.Len(t, srv.sessionsTranscriptRequestsSnapshot(), 1)
}

func TestWorkspaceSidebandTranscriptDoesNotDuplicateCacheOrACPReplay(t *testing.T) {
	t.Run("cache present skips sideband transcript fetch", func(t *testing.T) {
		srv := startWSFakeSideband(t)
		w, _ := newHistoryTestWorkspace(t, Capabilities{ResumeSession: true}, &fakeSessionIO{})
		t.Cleanup(func() {
			w.cancel()
			w.shutdownSideband()
		})
		require.NoError(t, w.cache.Save("sess", []message.Message{{
			ID:        "cached-user",
			Role:      message.User,
			SessionID: "sess",
			Parts:     []message.ContentPart{message.TextContent{Text: "cached prompt"}},
		}}))
		srv.setSessionsTranscript(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
			return map[string]any{
				"sessionId": "sess",
				"cursor":    4,
				"events":    sampleTranscriptEvents(),
				"hasMore":   false,
			}, nil
		})
		_ = connectWorkspaceSideband(t, w, srv)
		msgs, err := w.ListMessages(context.Background(), "sess")
		require.NoError(t, err)
		require.Len(t, msgs, 1)
		require.Equal(t, "cached prompt", msgs[0].Content().Text)
		require.Empty(t, srv.sessionsTranscriptRequestsSnapshot(), "a cache hit must not fetch sideband transcript")
	})

	t.Run("ACP session load replay skips sideband transcript fetch", func(t *testing.T) {
		srv := startWSFakeSideband(t)
		io := &fakeSessionIO{loadUpdates: []acpsdk.SessionUpdate{
			{UserMessageChunk: &acpsdk.SessionUpdateUserMessageChunk{Content: acpsdk.TextBlock("from ACP")}},
			{AgentMessageChunk: &acpsdk.SessionUpdateAgentMessageChunk{Content: acpsdk.TextBlock("ACP answer")}},
		}}
		w, _ := newHistoryTestWorkspace(t, Capabilities{LoadSession: true}, io)
		t.Cleanup(func() {
			w.cancel()
			w.shutdownSideband()
		})
		srv.setSessionsTranscript(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
			return map[string]any{
				"sessionId": "sess",
				"cursor":    4,
				"events":    sampleTranscriptEvents(),
				"hasMore":   false,
			}, nil
		})
		_ = connectWorkspaceSideband(t, w, srv)
		msgs, err := w.ListMessages(context.Background(), "sess")
		require.NoError(t, err)
		require.Len(t, msgs, 2)
		require.Equal(t, "from ACP", msgs[0].Content().Text)
		require.Equal(t, "ACP answer", msgs[1].Content().Text)
		require.Empty(t, srv.sessionsTranscriptRequestsSnapshot(), "ACP replay is authoritative and must not be duplicated")
	})
}

func TestWorkspaceSidebandTranscriptErrorFallsBackAndPages(t *testing.T) {
	t.Run("sideband transcript error opens empty", func(t *testing.T) {
		srv := startWSFakeSideband(t)
		w, _ := newSidebandHistoryWorkspace(t, Capabilities{ResumeSession: true}, &fakeSessionIO{})
		srv.setSessionsTranscript(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
			return nil, &wsFakeSidebandRPCError{
				Code:    sideband.CodeInternalError,
				Message: "transcript backend failed",
			}
		})
		_ = connectWorkspaceSideband(t, w, srv)
		msgs, err := w.ListMessages(context.Background(), "sess")
		require.NoError(t, err, "an optional sideband failure must not fail session loading")
		require.Empty(t, msgs)
		w.mu.Lock()
		require.True(t, w.loaded["sess"])
		w.mu.Unlock()
		require.Len(t, srv.sessionsTranscriptRequestsSnapshot(), 1)
	})

	t.Run("hasMore pages merge by seq without duplication", func(t *testing.T) {
		srv := startWSFakeSideband(t)
		w, _ := newSidebandHistoryWorkspace(t, Capabilities{ResumeSession: true}, &fakeSessionIO{})
		var mu sync.Mutex
		var requests []map[string]any
		srv.setSessionsTranscript(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
			mu.Lock()
			requests = append(requests, params)
			mu.Unlock()
			if _, hasBefore := params["beforeSeq"]; !hasBefore {
				return map[string]any{
					"sessionId": "sess",
					"cursor":    3,
					"hasMore":   true,
					"events": []map[string]any{
						transcriptEventMap("user/message", 2, map[string]any{
							"id": "u2", "role": "user",
							"source":  map[string]any{"kind": "user"},
							"content": []map[string]any{{"type": "text", "text": "Second"}},
						}),
						transcriptEventMap("assistant/message", 3, map[string]any{
							"turn": 2, "step": 1,
							"message": map[string]any{
								"id": "a3", "role": "assistant",
								"content": []map[string]any{{"type": "text", "text": "Answer 2"}},
							},
							"stream": []any{},
						}),
					},
				}, nil
			}
			return map[string]any{
				"sessionId": "sess",
				"cursor":    1,
				"hasMore":   false,
				"events": []map[string]any{
					transcriptEventMap("user/message", 0, map[string]any{
						"id": "u1", "role": "user",
						"source":  map[string]any{"kind": "user"},
						"content": []map[string]any{{"type": "text", "text": "First"}},
					}),
					transcriptEventMap("assistant/message", 1, map[string]any{
						"turn": 1, "step": 1,
						"message": map[string]any{
							"id": "a1", "role": "assistant",
							"content": []map[string]any{{"type": "text", "text": "Answer 1"}},
						},
						"stream": []any{},
					}),
				},
			}, nil
		})
		_ = connectWorkspaceSideband(t, w, srv)
		msgs, err := w.ListMessages(context.Background(), "sess")
		require.NoError(t, err)
		require.Len(t, msgs, 4)
		require.Equal(t, "First", msgs[0].Content().Text)
		require.Equal(t, "Answer 1", msgs[1].Content().Text)
		require.Equal(t, "Second", msgs[2].Content().Text)
		require.Equal(t, "Answer 2", msgs[3].Content().Text)
		require.Len(t, requests, 2)
		require.EqualValues(t, 2, requests[1]["beforeSeq"])
		state, ok := w.sidebandTranscriptState("sess")
		require.True(t, ok)
		require.False(t, state.partial, "all pages were fetched")
	})
}

func TestWorkspaceSidebandTranscriptRefreshesOnReconnectWhenEmpty(t *testing.T) {
	srv := startWSFakeSideband(t)
	w, _ := newSidebandHistoryWorkspace(t, Capabilities{ResumeSession: true}, &fakeSessionIO{})
	var serve atomic.Bool
	srv.setSessionsTranscript(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
		if !serve.Load() {
			return map[string]any{
				"sessionId": "sess",
				"cursor":    -1,
				"events":    []any{},
				"hasMore":   false,
			}, nil
		}
		return map[string]any{
			"sessionId": "sess",
			"cursor":    1,
			"events": []map[string]any{
				transcriptEventMap("user/message", 0, map[string]any{
					"id": "u1", "role": "user",
					"source":  map[string]any{"kind": "user"},
					"content": []map[string]any{{"type": "text", "text": "Recovered"}},
				}),
				transcriptEventMap("assistant/message", 1, map[string]any{
					"turn": 1, "step": 1,
					"message": map[string]any{
						"id": "a1", "role": "assistant",
						"content": []map[string]any{{"type": "text", "text": "History"}},
					},
					"stream": []any{},
				}),
			},
			"hasMore": false,
		}, nil
	})
	conn1 := connectWorkspaceSideband(t, w, srv)
	require.NoError(t, w.SetCurrentSession(context.Background(), "sess"))
	msgs, err := w.ListMessages(context.Background(), "sess")
	require.NoError(t, err)
	require.Empty(t, msgs)

	serve.Store(true)
	conn1.close()
	conn2 := srv.waitConn(t)
	conn2.waitSubscribed(t)
	waitWorkspaceCondition(t, "reconnected transcript refresh", func() bool {
		return len(snapshotMessages(w, "sess")) == 2
	})
	refreshed := snapshotMessages(w, "sess")
	require.Equal(t, "Recovered", refreshed[0].Content().Text)
	require.Equal(t, "History", refreshed[1].Content().Text)
}

func TestWorkspaceListSessionsDoesNotWaitForSlowSidebandList(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	w.cwd = "/work"
	w.caps.ListSessions = true
	w.sessionIO = &fakeSessionIO{
		listResp: acpsdk.ListSessionsResponse{Sessions: []acpsdk.SessionInfo{{
			SessionId: "acp-sess",
			Title:     ptrString("ACP row"),
			Cwd:       "/work",
			UpdatedAt: ptrString("2020-01-02T03:04:05Z"),
		}}},
	}
	w.mu.Lock()
	w.sessions["local-sess"] = session.Session{ID: "local-sess", Title: "Local cached", Cwd: "/work", UpdatedAt: 10}
	w.addSessionOrderLocked("local-sess")
	w.mu.Unlock()

	srv.setSessionsList(func() ([]map[string]any, *wsFakeSidebandRPCError) {
		return []map[string]any{}, nil
	})
	_ = connectWorkspaceSideband(t, w, srv)
	waitWorkspaceCondition(t, "attach sessions.list settled", func() bool {
		w.sideband.mu.Lock()
		refreshing := w.sideband.sessionsRefreshing
		w.sideband.mu.Unlock()
		return !refreshing && len(srv.sessionsListRequestsSnapshot()) >= 1
	})

	started := make(chan struct{}, 1)
	releaseCh := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	t.Cleanup(release)
	srv.setSessionsList(func() ([]map[string]any, *wsFakeSidebandRPCError) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-releaseCh
		return []map[string]any{
			sidebandSessionSummaryMap("local-sess", "Enriched title", 1_700_000_010_000, "/work"),
			sidebandSessionSummaryMap("acp-sess", "Stale sideband title", 1_900_000_000_000, "/work"),
		}, nil
	})

	start := time.Now()
	sessions, err := w.ListSessions(context.Background())
	elapsed := time.Since(start)
	require.NoError(t, err)
	require.Less(t, elapsed, 300*time.Millisecond, "ListSessions must not wait for sideband sessions.list")
	require.Len(t, sessions, 2)
	byID := make(map[string]session.Session, len(sessions))
	for _, sess := range sessions {
		byID[sess.ID] = sess
	}
	require.Equal(t, "Local cached", byID["local-sess"].Title)
	require.Equal(t, "ACP row", byID["acp-sess"].Title)

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("background sideband sessions.list refresh did not start")
	}
	time.Sleep(150 * time.Millisecond)
	// While the background response is still in flight the cached row stays
	// visible with its previous metadata.
	w.mu.Lock()
	require.Equal(t, "Local cached", w.sessions["local-sess"].Title)
	w.mu.Unlock()

	release()
	waitWorkspaceCondition(t, "background sideband metadata enriched", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.sessions["local-sess"].Title == "Enriched title"
	})
	waitWorkspaceSessionEvent(t, w, "local-sess", pubsub.UpdatedEvent, func(sess session.Session) bool {
		return sess.Title == "Enriched title"
	})
	w.mu.Lock()
	require.Equal(t, "ACP row", w.sessions["acp-sess"].Title, "async sideband list must not override ACP metadata")
	require.Equal(t, int64(1577934245), w.sessions["acp-sess"].UpdatedAt)
	w.mu.Unlock()
}

func TestWorkspaceSidebandCreatedBeforeCreateSessionDoesNotDuplicateRow(t *testing.T) {
	srv := startWSFakeSideband(t)
	w, _, _ := newHiddenTestWorkspace(t, Capabilities{}, &fakeSessionIO{})
	t.Cleanup(func() {
		w.cancel()
		w.shutdownSideband()
	})
	w.configIO = &fakeConfigIO{
		base:    modelConfigOptions("model-a", "model-a"),
		session: make(map[acpsdk.SessionId][]acpsdk.SessionConfigOption),
	}
	srv.setSessionsList(func() ([]map[string]any, *wsFakeSidebandRPCError) {
		return []map[string]any{}, nil
	})
	conn := connectWorkspaceSideband(t, w, srv)

	summary := sidebandSessionSummaryMap("session-1", "Sideband ready", time.Now().UnixMilli(), w.cwd)
	summary["blank"] = true
	require.NoError(t, conn.pushSessionUpdated(map[string]any{
		"kind":      "created",
		"sessionId": "session-1",
		"session":   summary,
	}))
	waitWorkspaceCondition(t, "sideband-created session cached", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		_, ok := w.sessions["session-1"]
		return ok && len(w.order) == 1 && w.order[0] == "session-1"
	})

	created, err := w.CreateSession(context.Background(), "fresh")
	require.NoError(t, err)
	require.Equal(t, "session-1", created.ID)

	w.mu.Lock()
	order := append([]string(nil), w.order...)
	w.mu.Unlock()
	require.Equal(t, []string{"session-1"}, order, "CreateSession must not duplicate an order entry added by the sideband event")

	sessions, err := w.ListSessions(context.Background())
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	require.Equal(t, "session-1", sessions[0].ID)
}

func TestWorkspaceSidebandCreatedBeforeForkDoesNotDuplicateRow(t *testing.T) {
	srv := startWSFakeSideband(t)
	io := &fakeSessionIO{forkResp: acpsdk.UnstableForkSessionResponse{SessionId: "child"}}
	w := forkTestWorkspace(t, Capabilities{Fork: true}, io)
	t.Cleanup(func() {
		w.cancel()
		w.shutdownSideband()
	})
	srv.setSessionsList(func() ([]map[string]any, *wsFakeSidebandRPCError) {
		return []map[string]any{}, nil
	})
	conn := connectWorkspaceSideband(t, w, srv)

	summary := sidebandSessionSummaryMap("child", "Sideband child", time.Now().UnixMilli(), w.cwd)
	require.NoError(t, conn.pushSessionUpdated(map[string]any{
		"kind":      "created",
		"sessionId": "child",
		"session":   summary,
	}))
	waitWorkspaceCondition(t, "sideband fork session cached", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		_, ok := w.sessions["child"]
		return ok
	})

	forked, err := w.ForkSession(context.Background(), "parent")
	require.NoError(t, err)
	require.Equal(t, "child", forked.ID)
	w.mu.Lock()
	childCount := 0
	for _, id := range w.order {
		if id == "child" {
			childCount++
		}
	}
	w.mu.Unlock()
	require.Equal(t, 1, childCount, "ForkSession must not duplicate a sideband-created order entry")

	sessions, err := w.ListSessions(context.Background())
	require.NoError(t, err)
	require.Len(t, sessions, 2)
}

func TestWorkspaceListSessionsDefensivelyDedupesOrderAndDeleteClearsIt(t *testing.T) {
	w := newSidebandStreamWorkspace(t)
	w.cwd = "/work"
	w.mu.Lock()
	w.sessions["a"] = session.Session{ID: "a", Title: "A", UpdatedAt: 20}
	w.sessions["b"] = session.Session{ID: "b", Title: "B", UpdatedAt: 10}
	w.order = []string{"a", "a", "b", "a"}
	w.mu.Unlock()

	sessions, err := w.ListSessions(context.Background())
	require.NoError(t, err)
	require.Len(t, sessions, 2)
	require.Equal(t, "a", sessions[0].ID)
	require.Equal(t, "b", sessions[1].ID)

	require.NoError(t, w.DeleteSession(context.Background(), "a"))
	w.mu.Lock()
	order := append([]string(nil), w.order...)
	w.mu.Unlock()
	require.Equal(t, []string{"b"}, order, "delete must remove every duplicate order entry")
}
