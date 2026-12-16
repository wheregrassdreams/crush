package workspace

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/sessioncache"
	"github.com/charmbracelet/crush/internal/sideband"
)

func acpsdkMessageID(id string) *acpsdk.MessageId {
	mid := acpsdk.MessageId(id)
	return &mid
}

func acpsdkUserUpdate(id, text string, messageID *acpsdk.MessageId) acpsdk.SessionUpdate {
	return acpsdk.SessionUpdate{
		UserMessageChunk: &acpsdk.SessionUpdateUserMessageChunk{
			Content:   acpsdk.TextBlock(text),
			MessageId: messageID,
		},
	}
}

func sessionCutFakeFeatures(servicesAvailable bool) map[string]any {
	features := defaultWSFakeFeatures()
	features[sidebandSessionCutFeature] = map[string]any{
		"version":           1,
		"state":             "ready",
		"methods":           []string{"sessions.cut"},
		"services":          []string{"sessions", "agents", "sessionPersistence"},
		"servicesAvailable": servicesAvailable,
	}
	return features
}

func newSidebandCutWorkspace(t *testing.T) *ACPWorkspace {
	t.Helper()
	w := newSidebandStreamWorkspace(t)
	w.cwd = "/work"
	w.mu.Lock()
	w.sessions["parent"] = session.Session{ID: "parent", Title: "Parent work", Cwd: "/work", CreatedAt: 10, UpdatedAt: 10}
	w.messages["parent"] = []message.Message{
		{
			ID:        "parent-user",
			Role:      message.User,
			SessionID: "parent",
			Parts:     []message.ContentPart{message.TextContent{Text: "parent prompt"}},
		},
		{
			ID:        "parent-assistant",
			Role:      message.Assistant,
			SessionID: "parent",
			Parts:     []message.ContentPart{message.TextContent{Text: "parent answer"}},
		},
	}
	w.order = []string{"parent"}
	w.mu.Unlock()
	return w
}

func newSidebandCutHistoryWorkspace(t *testing.T) (*ACPWorkspace, *fakeSessionIO) {
	t.Helper()
	io := &fakeSessionIO{}
	w, _ := newHistoryTestWorkspace(t, Capabilities{ResumeSession: true}, io)
	w.cwd = "/work"
	t.Cleanup(func() {
		w.cancel()
		w.shutdownSideband()
	})
	return w, io
}

func TestWorkspaceSidebandSessionCutAvailability(t *testing.T) {
	t.Run("feature absent reports unsupported", func(t *testing.T) {
		srv := startWSFakeSideband(t)
		w := newSidebandCutWorkspace(t)
		conn := connectWorkspaceSideband(t, w, srv)
		require.Contains(t, conn.initRequestedFeatures(), sidebandSessionCutFeature,
			"session-cut is optionally requested")
		require.NotContains(t, conn.subscribeChannels(), "session-cut",
			"session-cut has no notification channel")
		require.False(t, w.SidebandSessionCutAvailable())
		require.False(t, w.CanCutSession())
		_, err := w.ForkSessionFrom(context.Background(), "parent", "dsh-user")
		require.ErrorIs(t, err, ErrACPUnsupported)
		require.ErrorIs(t, err, sideband.ErrFeatureUnavailable)
		_, _, err = w.RewindSessionTo(context.Background(), "parent", "dsh-user")
		require.ErrorIs(t, err, ErrACPUnsupported)
		require.Empty(t, srv.sessionsCutRequestsSnapshot(), "unavailable feature must not call sessions.cut")
	})

	t.Run("service unavailable hides feature", func(t *testing.T) {
		srv := startWSFakeSidebandWithFeatures(t, sessionCutFakeFeatures(false))
		w := newSidebandCutWorkspace(t)
		conn := connectWorkspaceSideband(t, w, srv)
		require.Contains(t, conn.initRequestedFeatures(), sidebandSessionCutFeature)
		require.False(t, w.CanCutSession())
		_, err := w.ForkSessionFrom(context.Background(), "parent", "dsh-user")
		require.ErrorIs(t, err, sideband.ErrFeatureUnavailable)
		require.Empty(t, srv.sessionsCutRequestsSnapshot())
	})

	t.Run("ready feature is available and disconnect disables it", func(t *testing.T) {
		srv := startWSFakeSidebandWithFeatures(t, sessionCutFakeFeatures(true))
		w := newSidebandCutWorkspace(t)
		conn := connectWorkspaceSideband(t, w, srv)
		require.True(t, w.SidebandSessionCutAvailable())
		require.True(t, w.CanCutSession())
		conn.close()
		waitWorkspaceCondition(t, "session-cut unavailable after disconnect", func() bool {
			return !w.SidebandActive() && !w.CanCutSession()
		})
		_, err := w.ForkSessionFrom(context.Background(), "parent", "dsh-user")
		require.ErrorIs(t, err, sideband.ErrFeatureUnavailable)
	})
}

func TestWorkspaceSidebandSessionCutForkRewindForkSession(t *testing.T) {
	srv := startWSFakeSidebandWithFeatures(t, sessionCutFakeFeatures(true))
	srv.setSessionsCut(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
		mode, _ := params["mode"].(string)
		switch mode {
		case "fork":
			return map[string]any{
				"sessionId":       "child-fork",
				"parentSessionId": "parent",
				"title":           "Parent work (fork)",
				"cwd":             "/work",
			}, nil
		case "rewind":
			return map[string]any{
				"sessionId":       "child-rewind",
				"parentSessionId": "parent",
				"title":           "Parent work (rewind)",
				"cwd":             "/work",
				"prompt":          "second prompt",
			}, nil
		case "fork-session":
			return map[string]any{
				"sessionId":       "child-session",
				"parentSessionId": "parent",
				"title":           "Fork: Parent work",
				"cwd":             "/work",
			}, nil
		default:
			return nil, &wsFakeSidebandRPCError{Code: sideband.CodeInvalidParams, Message: "bad mode"}
		}
	})
	w := newSidebandCutWorkspace(t)
	conn := connectWorkspaceSideband(t, w, srv)
	require.Contains(t, conn.subscribeChannels(), sidebandSessionsChannel,
		"the sessions channel remains for transcript replay")
	parentBefore := snapshotMessages(w, "parent")

	forked, err := w.ForkSessionFrom(context.Background(), "parent", "dsh-user-1")
	require.NoError(t, err)
	require.Equal(t, "child-fork", forked.ID)
	require.Equal(t, "Parent work (fork)", forked.Title)
	require.Equal(t, "/work", forked.Cwd)
	require.Equal(t, "parent", forked.ParentSessionID)

	rewound, prompt, err := w.RewindSessionTo(context.Background(), "parent", "dsh-user-2")
	require.NoError(t, err)
	require.Equal(t, "child-rewind", rewound.ID)
	require.Equal(t, "Parent work (rewind)", rewound.Title)
	require.Equal(t, "second prompt", prompt)

	whole, err := w.ForkSession(context.Background(), "parent")
	require.NoError(t, err)
	require.Equal(t, "child-session", whole.ID)
	require.Equal(t, "Fork: Parent work", whole.Title)
	require.True(t, w.CanForkSession(), "sideband fork-session makes whole-session fork available")

	requests := srv.sessionsCutRequestsSnapshot()
	require.Len(t, requests, 3)
	require.Equal(t, "parent", requests[0]["sessionId"])
	require.Equal(t, "dsh-user-1", requests[0]["messageId"])
	require.Equal(t, "fork", requests[0]["mode"])
	require.Equal(t, "parent", requests[1]["sessionId"])
	require.Equal(t, "dsh-user-2", requests[1]["messageId"])
	require.Equal(t, "rewind", requests[1]["mode"])
	require.Equal(t, "parent", requests[2]["sessionId"])
	require.Equal(t, "fork-session", requests[2]["mode"])
	_, hasMessageID := requests[2]["messageId"]
	require.False(t, hasMessageID, "fork-session must not send messageId")

	// Children are registered stubs in order and sessions, with no parent
	// transcript copied into them.
	w.mu.Lock()
	order := append([]string(nil), w.order...)
	require.Equal(t, []string{"parent", "child-fork", "child-rewind", "child-session"}, order)
	for _, id := range []string{"child-fork", "child-rewind", "child-session"} {
		sess, ok := w.sessions[id]
		require.True(t, ok)
		require.Equal(t, "parent", sess.ParentSessionID)
		require.Equal(t, "/work", sess.Cwd)
		require.Empty(t, w.messages[id], "cut child must not copy the parent transcript")
		require.False(t, w.loaded[id], "cut child canonical load happens through ACP resume")
	}
	parent := w.sessions["parent"]
	w.mu.Unlock()
	require.Equal(t, "Parent work", parent.Title, "source session stays untouched")
	require.Equal(t, parentBefore, snapshotMessages(w, "parent"), "source transcript stays untouched")

	sessions, err := w.ListSessions(context.Background())
	require.NoError(t, err)
	byID := make(map[string]session.Session, len(sessions))
	for _, sess := range sessions {
		byID[sess.ID] = sess
	}
	require.Contains(t, byID, "child-fork")
	require.Contains(t, byID, "child-rewind")
	require.Contains(t, byID, "child-session")
	require.Equal(t, "Parent work", byID["parent"].Title)
}

func TestWorkspaceSidebandSessionCutTitleCwdFallback(t *testing.T) {
	srv := startWSFakeSidebandWithFeatures(t, sessionCutFakeFeatures(true))
	srv.setSessionsCut(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
		return map[string]any{"sessionId": "child-fallback"}, nil
	})
	w := newSidebandCutWorkspace(t)
	_ = connectWorkspaceSideband(t, w, srv)
	child, err := w.ForkSessionFrom(context.Background(), "parent", "dsh-user")
	require.NoError(t, err)
	require.Equal(t, "Parent work (fork)", child.Title)
	require.Equal(t, "/work", child.Cwd)
	require.Equal(t, "parent", child.ParentSessionID)
}

func TestWorkspaceSidebandSessionCutValidationAndErrors(t *testing.T) {
	srv := startWSFakeSidebandWithFeatures(t, sessionCutFakeFeatures(true))
	w := newSidebandCutWorkspace(t)
	_ = connectWorkspaceSideband(t, w, srv)
	parentBefore := snapshotMessages(w, "parent")

	assertSourceOnly := func(t *testing.T) {
		t.Helper()
		w.mu.Lock()
		require.Equal(t, []string{"parent"}, append([]string(nil), w.order...))
		require.Len(t, w.sessions, 1)
		w.mu.Unlock()
		require.Equal(t, parentBefore, snapshotMessages(w, "parent"))
	}

	t.Run("empty session id rejected", func(t *testing.T) {
		srv.setSessionsCut(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
			return map[string]any{"sessionId": "   "}, nil
		})
		_, err := w.ForkSessionFrom(context.Background(), "parent", "dsh-user")
		require.ErrorContains(t, err, "empty session ID")
		assertSourceOnly(t)
	})

	t.Run("source session id rejected", func(t *testing.T) {
		srv.setSessionsCut(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
			return map[string]any{"sessionId": "parent"}, nil
		})
		_, err := w.ForkSessionFrom(context.Background(), "parent", "dsh-user")
		require.ErrorContains(t, err, "source session ID")
		assertSourceOnly(t)
	})

	rpcErrors := []struct {
		name string
		code int
		data string
	}{
		{"INVALID_PARAMS", sideband.CodeInvalidParams, `{"code":"INVALID_PARAMS","field":"messageId"}`},
		{"FEATURE_UNAVAILABLE", sideband.CodeFeatureUnavailable, `{"code":"FEATURE_UNAVAILABLE","feature":"session-cut","services":["sessionPersistence"]}`},
		{"SESSION_NOT_FOUND", sideband.CodeNotFound, `{"code":"SESSION_NOT_FOUND"}`},
		{"SESSION_NOT_LIVE", sideband.CodeNotFound, `{"code":"SESSION_NOT_LIVE"}`},
		{"MESSAGE_NOT_FOUND", sideband.CodeNotFound, `{"code":"MESSAGE_NOT_FOUND"}`},
		{"SESSION_BUSY", sideband.CodeConflict, `{"code":"SESSION_BUSY"}`},
		{"REWIND_FIRST_TURN", sideband.CodeConflict, `{"code":"REWIND_FIRST_TURN"}`},
		{"OPEN_TURN", sideband.CodeConflict, `{"code":"OPEN_TURN"}`},
		{"CANCELLED", sideband.CodeCancelled, `{"code":"CANCELLED"}`},
		{"SESSION_CUT_FAILED", sideband.CodeInternalError, `{"code":"SESSION_CUT_FAILED"}`},
	}
	for _, tc := range rpcErrors {
		t.Run(tc.name, func(t *testing.T) {
			srv.setSessionsCut(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
				return nil, &wsFakeSidebandRPCError{
					Code:    tc.code,
					Message: tc.name,
					Data:    json.RawMessage(tc.data),
				}
			})
			_, err := w.ForkSessionFrom(context.Background(), "parent", "dsh-user")
			require.Error(t, err)
			var rpcErr *sideband.RPCError
			require.ErrorAs(t, err, &rpcErr)
			require.Equal(t, tc.code, rpcErr.Code)
			require.JSONEq(t, tc.data, string(rpcErr.Data))
			if tc.name == "FEATURE_UNAVAILABLE" {
				require.ErrorIs(t, err, sideband.ErrFeatureUnavailable)
			}
			assertSourceOnly(t)
		})
	}

	t.Run("missing local mapping surfaces MESSAGE_NOT_FOUND", func(t *testing.T) {
		srv.setSessionsCut(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
			require.Equal(t, "unmapped-local-id", params["messageId"])
			return nil, &wsFakeSidebandRPCError{
				Code:    sideband.CodeNotFound,
				Message: "message not found",
				Data:    json.RawMessage(`{"code":"MESSAGE_NOT_FOUND"}`),
			}
		})
		_, err := w.ForkSessionFrom(context.Background(), "parent", "unmapped-local-id")
		require.Error(t, err)
		var rpcErr *sideband.RPCError
		require.ErrorAs(t, err, &rpcErr)
		require.JSONEq(t, `{"code":"MESSAGE_NOT_FOUND"}`, string(rpcErr.Data))
		assertSourceOnly(t)
	})
}

func TestWorkspaceSidebandSessionCutHonorsCallerDeadline(t *testing.T) {
	srv := startWSFakeSidebandWithFeatures(t, sessionCutFakeFeatures(true))
	started := make(chan struct{}, 1)
	srv.setSessionsCut(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
		select {
		case started <- struct{}{}:
		default:
		}
		time.Sleep(150 * time.Millisecond)
		return map[string]any{"sessionId": "too-late"}, nil
	})
	w := newSidebandCutWorkspace(t)
	_ = connectWorkspaceSideband(t, w, srv)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	_, err := w.ForkSessionFrom(ctx, "parent", "dsh-user")
	require.Error(t, err)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	w.mu.Lock()
	_, childExists := w.sessions["too-late"]
	w.mu.Unlock()
	require.False(t, childExists, "a timed-out cut must not register a child")
}

func TestWorkspaceSidebandSessionCutPreservesDisconnectedError(t *testing.T) {
	srv := startWSFakeSidebandWithFeatures(t, sessionCutFakeFeatures(true))
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	srv.setSessionsCut(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		return map[string]any{"sessionId": "never-registered"}, nil
	})
	w := newSidebandCutWorkspace(t)
	conn := connectWorkspaceSideband(t, w, srv)

	errCh := make(chan error, 1)
	go func() {
		_, err := w.ForkSessionFrom(context.Background(), "parent", "dsh-user")
		errCh <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("sessions.cut did not reach the fake server")
	}
	conn.close()
	select {
	case err := <-errCh:
		require.ErrorIs(t, err, sideband.ErrDisconnected)
	case <-time.After(2 * time.Second):
		t.Fatal("cut call did not return after disconnect")
	}
	w.mu.Lock()
	_, exists := w.sessions["never-registered"]
	w.mu.Unlock()
	require.False(t, exists)
}

func TestWorkspaceSidebandUserMessageIDMapping(t *testing.T) {
	t.Run("local echo maps local message ID to DSH event ID for cuts", func(t *testing.T) {
		srv := startWSFakeSidebandWithFeatures(t, sessionCutFakeFeatures(true))
		srv.setSessionsCut(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
			mode, _ := params["mode"].(string)
			id := "child-" + mode
			return map[string]any{
				"sessionId":       id,
				"parentSessionId": "parent",
				"title":           "Parent work (" + mode + ")",
				"cwd":             "/work",
			}, nil
		})
		w := newSidebandCutWorkspace(t)
		_ = connectWorkspaceSideband(t, w, srv)

		w.beginTurn("parent", "local prompt", nil)
		msgs := snapshotMessages(w, "parent")
		var localID string
		for _, msg := range msgs {
			if msg.Role == message.User && msg.Content().Text == "local prompt" {
				localID = msg.ID
			}
		}
		require.NotEmpty(t, localID)
		drainWorkspaceMessageEvents(w)

		// The durable sideband user/message event arrives with the DSH ID;
		// it dedupes the local echo while recording the mapping.
		w.handleSidebandSessionEvent(sideband.SessionEventNotification{
			SessionID: "parent",
			Event: sideband.SessionEvent{
				Type: "user/message",
				Seq:  50,
				Data: json.RawMessage(`{"id":"dsh-local-prompt","role":"user","source":{"kind":"user"},"content":[{"type":"text","text":"local prompt"}]}`),
			},
		})
		require.Len(t, drainWorkspaceMessageEvents(w), 0, "the durable echo must not duplicate the prompt")
		msgs = snapshotMessages(w, "parent")
		count := 0
		for _, msg := range msgs {
			if msg.Role == message.User && msg.Content().Text == "local prompt" {
				count++
				require.Equal(t, localID, msg.ID, "the stored UI message ID stays stable")
			}
		}
		require.Equal(t, 1, count)
		require.Equal(t, "dsh-local-prompt", w.translateCutMessageID("parent", localID))

		_, err := w.ForkSessionFrom(context.Background(), "parent", localID)
		require.NoError(t, err)
		_, _, err = w.RewindSessionTo(context.Background(), "parent", localID)
		require.NoError(t, err)
		requests := srv.sessionsCutRequestsSnapshot()
		require.Len(t, requests, 2)
		require.Equal(t, "dsh-local-prompt", requests[0]["messageId"])
		require.Equal(t, "fork", requests[0]["mode"])
		require.Equal(t, "dsh-local-prompt", requests[1]["messageId"])
		require.Equal(t, "rewind", requests[1]["mode"])
	})

	t.Run("replay preserves DSH data id and falls back on collision or missing ID", func(t *testing.T) {
		w := newSidebandStreamWorkspace(t)
		w.mu.Lock()
		w.replay["sess"] = true
		w.setNativeUserMessageIDsLocked("sess", true)
		w.mu.Unlock()
		w.applyUpdate("sess", acpsdkUserUpdate("dsh-u1", "hello", acpsdkMessageID("dsh-u1")), false)
		msgs := snapshotMessages(w, "sess")
		require.Len(t, msgs, 2)
		require.Equal(t, "dsh-u1", msgs[0].ID, "sideband user message ID must be preserved")
		require.NotContains(t, msgs[0].ID, "msg-")
		w.mu.Lock()
		require.True(t, w.userMessageIDsNativeLocked("sess"))
		w.mu.Unlock()

		// A replayed chunk without a messageId allocates a local ID and
		// marks the session as non-native for cache invalidation.
		w2 := newSidebandStreamWorkspace(t)
		w2.mu.Lock()
		w2.replay["sess"] = true
		w2.setNativeUserMessageIDsLocked("sess", true)
		w2.mu.Unlock()
		w2.applyUpdate("sess", acpsdkUserUpdate("", "missing", nil), false)
		msgs = snapshotMessages(w2, "sess")
		require.Len(t, msgs, 2)
		require.Contains(t, msgs[0].ID, "msg-")
		w2.mu.Lock()
		require.False(t, w2.userMessageIDsNativeLocked("sess"))
		w2.mu.Unlock()

		// A preferred ID colliding with an existing tool call ID falls back
		// to a fresh local ID.
		w3 := newSidebandStreamWorkspace(t)
		w3.mu.Lock()
		w3.sessions["sess"] = session.Session{ID: "sess"}
		w3.messages["sess"] = []message.Message{{
			ID:        "assistant-tool",
			Role:      message.Assistant,
			SessionID: "sess",
			Parts:     []message.ContentPart{message.ToolCall{ID: "taken-tool"}},
		}}
		w3.replay["sess"] = true
		w3.setNativeUserMessageIDsLocked("sess", true)
		w3.mu.Unlock()
		w3.applyUpdate("sess", acpsdkUserUpdate("taken-tool", "collides", acpsdkMessageID("taken-tool")), false)
		msgs = snapshotMessages(w3, "sess")
		require.Len(t, msgs, 3)
		require.NotEqual(t, "taken-tool", msgs[1].ID)
		require.Contains(t, msgs[1].ID, "msg-")
		w3.mu.Lock()
		require.False(t, w3.userMessageIDsNativeLocked("sess"))
		w3.mu.Unlock()
	})
}

func TestWorkspaceSidebandTranscriptCarriesUserMessageIDs(t *testing.T) {
	events := []sidebandTranscriptEvent{
		{Type: "user/message", Seq: 0, Data: json.RawMessage(`{"id":"dsh-log-id","role":"user","source":{"kind":"user"},"content":[{"type":"text","text":"prompt"}]}`)},
		{Type: "assistant/message", Seq: 1, Data: json.RawMessage(`{"message":{"id":"a1","role":"assistant","content":[{"type":"text","text":"answer"}]}}`)},
	}
	updates := sidebandTranscriptUpdates(events)
	require.Len(t, updates, 2)
	require.Equal(t, "dsh-log-id", messageIDKey(updates[0].UserMessageChunk.MessageId))
	require.Equal(t, "a1", messageIDKey(updates[1].AgentMessageChunk.MessageId))
}

func TestWorkspaceSidebandCutChildLoadsViaACPResumeAndTranscriptReplay(t *testing.T) {
	srv := startWSFakeSidebandWithFeatures(t, sessionCutFakeFeatures(true))
	srv.setSessionsCut(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
		mode, _ := params["mode"].(string)
		id := map[string]string{
			"fork":         "child-fork",
			"rewind":       "child-rewind",
			"fork-session": "child-session",
		}[mode]
		result := map[string]any{
			"sessionId":       id,
			"parentSessionId": "parent",
			"title":           "Parent work (" + mode + ")",
			"cwd":             "/work",
		}
		if mode == "rewind" {
			result["prompt"] = "second prompt"
		}
		return result, nil
	})
	srv.setSessionsTranscript(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
		sessionID, _ := params["sessionId"].(string)
		return map[string]any{
			"sessionId": sessionID,
			"cursor":    1,
			"hasMore":   false,
			"events": []map[string]any{
				transcriptEventMap("user/message", 0, map[string]any{
					"id":      "dsh-" + sessionID,
					"role":    "user",
					"source":  map[string]any{"kind": "user"},
					"content": []map[string]any{{"type": "text", "text": "child prompt " + sessionID}},
				}),
				transcriptEventMap("assistant/message", 1, map[string]any{
					"turn": 1,
					"step": 1,
					"message": map[string]any{
						"id":   "assistant-" + sessionID,
						"role": "assistant",
						"content": []map[string]any{
							{"type": "text", "text": "child answer " + sessionID},
						},
					},
					"stream": []any{},
				}),
			},
		}, nil
	})
	w, io := newSidebandCutHistoryWorkspace(t)
	seedCutParent := func() {
		w.mu.Lock()
		w.sessions["parent"] = session.Session{ID: "parent", Title: "Parent work", Cwd: "/work"}
		w.messages["parent"] = []message.Message{{
			ID:        "parent-local-user",
			Role:      message.User,
			SessionID: "parent",
			Parts:     []message.ContentPart{message.TextContent{Text: "parent prompt"}},
		}}
		w.order = []string{"parent"}
		w.mu.Unlock()
	}
	seedCutParent()
	_ = connectWorkspaceSideband(t, w, srv)
	parentBefore := snapshotMessages(w, "parent")

	forked, err := w.ForkSessionFrom(context.Background(), "parent", "dsh-parent-user")
	require.NoError(t, err)
	require.Equal(t, "child-fork", forked.ID)
	require.Empty(t, snapshotMessages(w, "child-fork"), "cut child must not copy the parent transcript")

	rewound, prompt, err := w.RewindSessionTo(context.Background(), "parent", "dsh-parent-user")
	require.NoError(t, err)
	require.Equal(t, "child-rewind", rewound.ID)
	require.Equal(t, "second prompt", prompt)
	require.Empty(t, snapshotMessages(w, "child-rewind"))

	whole, err := w.ForkSession(context.Background(), "parent")
	require.NoError(t, err)
	require.Equal(t, "child-session", whole.ID)
	require.Empty(t, snapshotMessages(w, "child-session"))

	for _, tc := range []struct {
		id     string
		title  string
		prompt string
	}{
		{"child-fork", "Parent work (fork)", "child prompt child-fork"},
		{"child-rewind", "Parent work (rewind)", "child prompt child-rewind"},
		{"child-session", "Parent work (fork-session)", "child prompt child-session"},
	} {
		msgs, err := w.ListMessages(context.Background(), tc.id)
		require.NoError(t, err)
		require.Len(t, msgs, 2, "child transcript comes from sideband replay")
		require.Equal(t, "dsh-"+tc.id, msgs[0].ID, "replayed DSH user message ID is preserved")
		require.Equal(t, tc.prompt, msgs[0].Content().Text)
		require.Equal(t, "child answer "+tc.id, msgs[1].Content().Text)
		require.NotEqual(t, "parent prompt", msgs[0].Content().Text, "no parent transcript copy")
		sess, err := w.GetSession(context.Background(), tc.id)
		require.NoError(t, err)
		require.Equal(t, tc.title, sess.Title)
		require.Equal(t, "/work", sess.Cwd)
		require.Equal(t, "parent", sess.ParentSessionID)
	}
	require.Equal(t, 3, io.resumeCalls, "each cut child loads through ACP session/resume")
	transcriptRequests := srv.sessionsTranscriptRequestsSnapshot()
	require.Len(t, transcriptRequests, 3)
	require.Equal(t, parentBefore, snapshotMessages(w, "parent"), "source session transcript stays untouched")

	sessions, err := w.ListSessions(context.Background())
	require.NoError(t, err)
	byID := make(map[string]session.Session, len(sessions))
	for _, sess := range sessions {
		byID[sess.ID] = sess
	}
	for _, id := range []string{"parent", "child-fork", "child-rewind", "child-session"} {
		require.Contains(t, byID, id)
	}
}

func TestWorkspaceSidebandTranscriptCacheInvalidationForUserIDs(t *testing.T) {
	t.Run("old cache without message ID version refetches native IDs over sideband", func(t *testing.T) {
		srv := startWSFakeSidebandWithFeatures(t, sessionCutFakeFeatures(true))
		srv.setSessionsTranscript(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
			return map[string]any{
				"sessionId": "sess",
				"cursor":    2,
				"hasMore":   false,
				"events": []map[string]any{
					transcriptEventMap("user/message", 0, map[string]any{
						"id":      "dsh-user-native",
						"role":    "user",
						"source":  map[string]any{"kind": "user"},
						"content": []map[string]any{{"type": "text", "text": "Old prompt"}},
					}),
					transcriptEventMap("assistant/message", 1, map[string]any{
						"turn": 1,
						"step": 1,
						"message": map[string]any{
							"id":      "assistant-1",
							"role":    "assistant",
							"content": []map[string]any{{"type": "text", "text": "Fresh answer"}},
						},
						"stream": []any{},
					}),
				},
			}, nil
		})
		w, cache := newHistoryTestWorkspace(t, Capabilities{ResumeSession: true}, &fakeSessionIO{})
		w.cwd = "/work"
		t.Cleanup(func() {
			w.cancel()
			w.shutdownSideband()
		})
		old := []message.Message{
			{
				ID:        "msg-old-local-user",
				Role:      message.User,
				SessionID: "sess",
				CreatedAt: 10,
				Parts:     []message.ContentPart{message.TextContent{Text: "Old prompt"}},
			},
			{
				ID:        "msg-old-assistant",
				Role:      message.Assistant,
				SessionID: "sess",
				CreatedAt: 11,
				Parts:     []message.ContentPart{message.TextContent{Text: "Old answer"}},
			},
		}
		require.NoError(t, cache.SaveWithTurnsItemsAndMessageIDVersion("sess", old, nil, nil, 0))
		_ = connectWorkspaceSideband(t, w, srv)

		msgs, err := w.ListMessages(context.Background(), "sess")
		require.NoError(t, err)
		require.Len(t, msgs, 2)
		require.Equal(t, "dsh-user-native", msgs[0].ID, "old cached local IDs are replaced by sideband IDs")
		require.Equal(t, "Fresh answer", msgs[1].Content().Text)
		require.Len(t, srv.sessionsTranscriptRequestsSnapshot(), 1)

		w.flushTranscript("sess")
		_, meta, err := cache.LoadWithMeta("sess")
		require.NoError(t, err)
		require.Equal(t, sessioncache.CurrentMessageIDVersion, meta.MessageIDVersion)

		// A second workspace without a live sideband trusts the upgraded
		// cache and sees the native ID.
		second := newHistoryTestWorkspaceWithCache(t, Capabilities{ResumeSession: true}, &fakeSessionIO{}, cache)
		reloaded, err := second.ListMessages(context.Background(), "sess")
		require.NoError(t, err)
		require.Len(t, reloaded, 2)
		require.Equal(t, "dsh-user-native", reloaded[0].ID)
	})

	t.Run("old cache remains usable when sideband refetch fails", func(t *testing.T) {
		srv := startWSFakeSidebandWithFeatures(t, sessionCutFakeFeatures(true))
		srv.setSessionsTranscript(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
			return nil, &wsFakeSidebandRPCError{Code: sideband.CodeInternalError, Message: "transcript failed"}
		})
		w, cache := newHistoryTestWorkspace(t, Capabilities{ResumeSession: true}, &fakeSessionIO{})
		w.cwd = "/work"
		t.Cleanup(func() {
			w.cancel()
			w.shutdownSideband()
		})
		old := []message.Message{{
			ID:        "msg-old-local-user",
			Role:      message.User,
			SessionID: "sess",
			Parts:     []message.ContentPart{message.TextContent{Text: "Cached prompt"}},
		}}
		require.NoError(t, cache.SaveWithTurnsItemsAndMessageIDVersion("sess", old, nil, nil, 0))
		_ = connectWorkspaceSideband(t, w, srv)

		msgs, err := w.ListMessages(context.Background(), "sess")
		require.NoError(t, err)
		require.Len(t, msgs, 1)
		require.Equal(t, "msg-old-local-user", msgs[0].ID)
		require.Equal(t, "Cached prompt", msgs[0].Content().Text)
		require.Len(t, srv.sessionsTranscriptRequestsSnapshot(), 1)
	})

	t.Run("old cache with no sideband session client loads unchanged", func(t *testing.T) {
		w, cache := newHistoryTestWorkspace(t, Capabilities{ResumeSession: true}, &fakeSessionIO{})
		old := []message.Message{{
			ID:        "msg-old-local-user",
			Role:      message.User,
			SessionID: "sess",
			Parts:     []message.ContentPart{message.TextContent{Text: "Cached prompt"}},
		}}
		require.NoError(t, cache.SaveWithTurnsItemsAndMessageIDVersion("sess", old, nil, nil, 0))
		msgs, err := w.ListMessages(context.Background(), "sess")
		require.NoError(t, err)
		require.Len(t, msgs, 1)
		require.Equal(t, "msg-old-local-user", msgs[0].ID)
	})
}

func TestWorkspaceSidebandCutChildDisposedGuard(t *testing.T) {
	srv := startWSFakeSidebandWithFeatures(t, sessionCutFakeFeatures(true))
	srv.setSessionsCut(func(params map[string]any) (map[string]any, *wsFakeSidebandRPCError) {
		return map[string]any{
			"sessionId":       "cut-child",
			"parentSessionId": "parent",
			"title":           "Parent work (fork)",
			"cwd":             "/work",
		}, nil
	})
	w, _ := newSidebandCutHistoryWorkspace(t)
	w.mu.Lock()
	w.sessions["parent"] = session.Session{ID: "parent", Title: "Parent work", Cwd: "/work"}
	w.sessions["ordinary"] = session.Session{ID: "ordinary", Title: "Ordinary", Cwd: "/work"}
	w.order = []string{"parent", "ordinary"}
	w.mu.Unlock()
	conn := connectWorkspaceSideband(t, w, srv)

	child, err := w.ForkSessionFrom(context.Background(), "parent", "dsh-parent-user")
	require.NoError(t, err)
	require.Equal(t, "cut-child", child.ID)
	// Drain the CreatedEvent from registering the child.
	waitWorkspaceSessionEvent(t, w, "cut-child", pubsub.CreatedEvent, nil)

	require.NoError(t, conn.pushSessionUpdated(map[string]any{
		"kind":      "disposed",
		"sessionId": "cut-child",
	}))
	require.NoError(t, conn.pushSessionUpdated(map[string]any{
		"kind":      "disposed",
		"sessionId": "ordinary",
	}))

	var deleted []string
	deadline := time.After(3 * time.Second)
	for {
		select {
		case raw := <-w.events:
			ev, ok := raw.(pubsub.Event[session.Session])
			if !ok || ev.Type != pubsub.DeletedEvent {
				continue
			}
			deleted = append(deleted, ev.Payload.ID)
			if ev.Payload.ID == "ordinary" {
				goto checked
			}
		case <-deadline:
			t.Fatal("timed out waiting for ordinary disposed event")
		}
	}
checked:
	require.Contains(t, deleted, "ordinary")
	require.NotContains(t, deleted, "cut-child", "a stray disposed for a freshly cut child must be ignored")
	w.mu.Lock()
	_, childStillListed := w.sessions["cut-child"]
	_, ordinaryStillListed := w.sessions["ordinary"]
	order := append([]string(nil), w.order...)
	w.mu.Unlock()
	require.True(t, childStillListed, "cut child row survives the stray disposed notification")
	require.False(t, ordinaryStillListed, "ordinary disposed deletion is unchanged")
	require.Contains(t, order, "cut-child")
	require.NotContains(t, order, "ordinary")

	// Once the child has loaded successfully, ordinary disposal applies.
	_, err = w.ListMessages(context.Background(), "cut-child")
	require.NoError(t, err)
	require.NoError(t, conn.pushSessionUpdated(map[string]any{
		"kind":      "disposed",
		"sessionId": "cut-child",
	}))
	waitWorkspaceSessionEvent(t, w, "cut-child", pubsub.DeletedEvent, nil)
	w.mu.Lock()
	_, stillListed := w.sessions["cut-child"]
	w.mu.Unlock()
	require.False(t, stillListed)
}
