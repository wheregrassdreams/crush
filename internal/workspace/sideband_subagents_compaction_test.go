package workspace

import (
	"context"
	"sync"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/sideband"
)

func subagentCompactionFakeFeatures() map[string]any {
	features := defaultWSFakeFeatures()
	features["subagents"] = map[string]any{
		"version": 1,
		"state":   "ready",
		"methods": []string{
			"subagents.list", "subagents.transcript", "subagents.prompt",
			"subagents.interrupt", "subagents/update",
		},
		"services":          []string{"subagents", "sessionQuery", "sessions"},
		"servicesAvailable": true,
	}
	features["compaction"] = map[string]any{
		"version":           1,
		"state":             "ready",
		"methods":           []string{"compaction.summary", "compaction/update", "compaction/summaryChunk"},
		"services":          []string{"compaction", "sessionQuery"},
		"servicesAvailable": true,
	}
	return features
}

func waitSidebandSubagentsUpdate(t *testing.T, w *ACPWorkspace, sessionID string) SubagentsUpdate {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case raw := <-w.events:
			update, ok := raw.(SubagentsUpdate)
			if !ok {
				continue
			}
			if update.SessionID == "" || sessionID == "" || update.SessionID == sessionID {
				return update
			}
		case <-deadline:
			t.Fatalf("timed out waiting for SubagentsUpdate for session %q", sessionID)
			return SubagentsUpdate{}
		}
	}
}

func waitSidebandCompactionUpdate(t *testing.T, w *ACPWorkspace, sessionID string) CompactionUpdate {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case raw := <-w.events:
			update, ok := raw.(CompactionUpdate)
			if !ok {
				continue
			}
			if update.SessionID == "" || sessionID == "" || update.SessionID == sessionID {
				return update
			}
		case <-deadline:
			t.Fatalf("timed out waiting for CompactionUpdate for session %q", sessionID)
			return CompactionUpdate{}
		}
	}
}

func subagentEntry(id, parent, title, state string, transcript bool) map[string]any {
	return map[string]any{
		"kind":            "child",
		"id":              id,
		"sessionId":       id,
		"parentId":        parent,
		"parentSessionId": parent,
		"rootSessionId":   parent,
		"depth":           1,
		"title":           title,
		"label":           title,
		"description":     title,
		"state":           state,
		"cwd":             "/work",
		"capabilities": map[string]any{
			"prompt":     true,
			"interrupt":  true,
			"cancel":     true,
			"transcript": transcript,
		},
		"updatedAt": time.Now().UnixMilli(),
		"seq":       14,
	}
}

func subagentByID(entries []Subagent, id string) (Subagent, bool) {
	for _, entry := range entries {
		if entry.SessionID == id {
			return entry, true
		}
	}
	return Subagent{}, false
}

func TestWorkspaceSidebandSubagentsListUpdateTranscriptAndMerge(t *testing.T) {
	srv := startWSFakeSidebandWithFeatures(t, subagentCompactionFakeFeatures())

	srv.setSubagentHandlers(
		func(parentSessionID string) ([]any, *wsFakeSidebandRPCError) {
			if parentSessionID != "root" {
				return nil, nil
			}
			return []any{
				subagentEntry("child-a", "root", "Explore parser", "working", true),
				map[string]any{
					"kind":      "diagnostic",
					"id":        "broken-child",
					"sessionId": "broken-child",
					"parentId":  "child-a",
					"state":     "unknown",
					"reason":    "corrupt",
				},
			}, nil
		},
		func(params map[string]any) (any, *wsFakeSidebandRPCError) {
			return map[string]any{
				"sessionId": "child-a",
				"cursor":    int64(4),
				"live":      false,
				"events": []any{
					map[string]any{
						"type": "user/message", "seq": 1, "time": time.Now().UnixMilli(),
						"data": map[string]any{
							"source": map[string]any{"kind": "user"},
							"message": map[string]any{
								"content": []any{map[string]any{"type": "text", "text": "Find the parser"}},
							},
						},
					},
					map[string]any{
						"type": "assistant/message", "seq": 2, "time": time.Now().UnixMilli(),
						"data": map[string]any{"message": map[string]any{
							"content": []any{map[string]any{"type": "text", "text": "Looking at internal/parser.go"}},
						}},
					},
					map[string]any{
						"type": "tool/call", "seq": 3, "time": time.Now().UnixMilli(),
						"data": map[string]any{
							"callId":    "call-1",
							"name":      "grep",
							"arguments": map[string]any{"pattern": "parse"},
						},
					},
					map[string]any{
						"type": "tool/result", "seq": 4, "time": time.Now().UnixMilli(),
						"data": map[string]any{"message": map[string]any{
							"source":  map[string]any{"callId": "call-1"},
							"content": []any{map[string]any{"type": "text", "text": "parser.go:12"}},
						}},
					},
				},
			}, nil
		},
		nil,
		nil,
	)

	w := newSidebandStreamWorkspace(t)
	w.mu.Lock()
	w.loaded["root"] = true
	w.mu.Unlock()
	require.False(t, w.SidebandSubagentsAvailable(), "availability must come from the sideband handshake")
	require.Empty(t, w.Subagents("root"))

	conn := connectWorkspaceSideband(t, w, srv)
	require.True(t, w.SidebandSubagentsAvailable())
	require.Contains(t, conn.initRequestedFeatures(), "subagents")
	require.Contains(t, conn.subscribeChannels(), "subagents")
	waitWorkspaceCondition(t, "subagents.list seeded root", func() bool {
		return len(w.Subagents("root")) == 1 && len(srv.subagentLists()) >= 1
	})
	waitSidebandSubagentsUpdate(t, w, "root")

	entries := w.Subagents("root")
	require.Len(t, entries, 1, "diagnostic entries must not become child rows")
	child := entries[0]
	require.Equal(t, "child-a", child.SessionID)
	require.Equal(t, "Explore parser", child.Title)
	require.Equal(t, "Explore parser", child.Description)
	require.Equal(t, "/work", child.Cwd)
	require.Equal(t, SubagentWorking, child.State)
	require.True(t, child.CanPrompt)
	require.True(t, child.CanInterrupt)
	require.True(t, child.CanCancel)
	require.True(t, child.CanReadTranscript)
	require.NotZero(t, child.Seq)
	require.Contains(t, srv.subagentLists(), "root")
	require.Empty(t, w.Subagents("other"), "parent filtering must not expose another parent's children")

	// The transcript read maps durable events into messages and tool items.
	transcript, err := w.ReadSubagentTranscript(context.Background(), "root", "child-a", 0)
	require.NoError(t, err)
	require.Equal(t, "child-a", transcript.SessionID)
	require.Equal(t, int64(4), transcript.Cursor)
	require.Len(t, transcript.Items, 4)
	require.Equal(t, SubagentTranscriptUser, transcript.Items[0].Kind)
	require.Equal(t, "Find the parser", transcript.Items[0].Text)
	require.Equal(t, SubagentTranscriptAssistant, transcript.Items[1].Kind)
	require.Equal(t, "Looking at internal/parser.go", transcript.Items[1].Text)
	require.Equal(t, SubagentTranscriptToolCall, transcript.Items[2].Kind)
	require.Equal(t, "grep", transcript.Items[2].ToolName)
	require.Equal(t, "call-1", transcript.Items[2].CallID)
	require.Contains(t, transcript.Items[2].Arguments, "parse")
	require.Equal(t, SubagentTranscriptToolResult, transcript.Items[3].Kind)
	require.Equal(t, "grep", transcript.Items[3].ToolName)
	require.Equal(t, "parser.go:12", transcript.Items[3].Text)
	requests := srv.subagentTranscriptRequests()
	require.Len(t, requests, 1)
	require.Equal(t, "root", requests[0]["parentSessionId"])
	require.Equal(t, "child-a", requests[0]["childSessionId"])

	msgID, err := w.PromptSubagent(context.Background(), "child-a", "Keep going", "steer")
	require.NoError(t, err)
	require.Equal(t, "msg-fake", msgID)
	require.NoError(t, w.InterruptSubagent(context.Background(), "child-a"))
	prompts := srv.subagentPromptRequests()
	require.Len(t, prompts, 1)
	require.Equal(t, "child-a", prompts[0]["childSessionId"])
	require.Equal(t, "steer", prompts[0]["delivery"])
	require.Equal(t, "Keep going", prompts[0]["text"])
	require.Equal(t, []string{"child-a"}, srv.subagentInterruptRequests())

	// An update for an unrelated parent appears only on that parent.
	require.NoError(t, conn.pushSubagentUpdate(map[string]any{
		"kind":            "started",
		"sessionId":       "child-x",
		"childSessionId":  "child-x",
		"parentSessionId": "other",
		"rootSessionId":   "other",
		"title":           "Other child",
		"description":     "Other child",
		"state":           "working",
		"capabilities":    map[string]any{"transcript": true},
	}))
	waitWorkspaceCondition(t, "other parent update applied", func() bool {
		other := w.Subagents("other")
		_, ok := subagentByID(other, "child-x")
		return len(other) == 1 && ok
	})
	waitSidebandSubagentsUpdate(t, w, "other")
	require.Len(t, w.Subagents("root"), 1, "parent filtering keeps unrelated updates out of root")

	// State transitions and metadata patches keep the row's first-seen Seq.
	originalSeq := child.Seq
	originalSince := child.StateSince
	time.Sleep(2 * time.Millisecond)
	require.NoError(t, conn.pushSubagentUpdate(map[string]any{
		"kind":            "ended",
		"sessionId":       "child-a",
		"childSessionId":  "child-a",
		"parentSessionId": "root",
		"rootSessionId":   "root",
		"title":           "Explore parser (done)",
		"description":     "Explore parser (done)",
		"state":           "idle",
		"cwd":             "/work/sub",
		"stopReason":      "completed",
		"capabilities": map[string]any{
			"prompt": true, "interrupt": false, "cancel": false, "transcript": true,
		},
	}))
	waitWorkspaceCondition(t, "child-a idle transition", func() bool {
		entry, ok := subagentByID(w.Subagents("root"), "child-a")
		return ok && entry.State == SubagentIdle && entry.Title == "Explore parser (done)"
	})
	waitSidebandSubagentsUpdate(t, w, "root")
	updated, _ := subagentByID(w.Subagents("root"), "child-a")
	require.Equal(t, originalSeq, updated.Seq, "updates must keep first-seen order")
	require.Equal(t, "/work/sub", updated.Cwd)
	require.Equal(t, "Explore parser (done)", updated.Description)
	require.True(t, updated.StateSince.After(originalSince))
	require.False(t, updated.CanInterrupt)
	require.False(t, updated.CanCancel)
	require.True(t, updated.CanReadTranscript)

	require.NoError(t, conn.pushSubagentUpdate(map[string]any{
		"kind":            "status",
		"sessionId":       "child-a",
		"parentSessionId": "root",
		"state":           "needs_action",
		"capabilities":    map[string]any{"prompt": true, "interrupt": true, "cancel": true, "transcript": true},
	}))
	waitWorkspaceCondition(t, "child-a needs_action transition", func() bool {
		entry, ok := subagentByID(w.Subagents("root"), "child-a")
		return ok && entry.State == SubagentNeedsAction && entry.CanInterrupt
	})
	waitSidebandSubagentsUpdate(t, w, "root")

	// ACP and sideband updates for the same child merge into one row.
	w.applySubagentUpdate("root", &acpsdk.SessionSubagentUpdate{
		SessionId:   acpsdk.SessionId("shared"),
		Title:       acpsdk.PatchSet("ACP title"),
		Description: acpsdk.PatchSet("ACP description"),
		State:       runningState(),
		Capabilities: acpsdk.PatchSet(acpsdk.SubagentSessionCapabilities{
			Cancel: &acpsdk.SessionCancelCapabilities{},
		}),
	}, false)
	sharedBefore, ok := subagentByID(w.Subagents("root"), "shared")
	require.True(t, ok)
	require.Equal(t, SubagentWorking, sharedBefore.State)
	require.True(t, sharedBefore.CanCancel)
	require.False(t, sharedBefore.CanReadTranscript)
	require.NoError(t, conn.pushSubagentUpdate(map[string]any{
		"kind":            "status",
		"sessionId":       "shared",
		"childSessionId":  "shared",
		"parentSessionId": "root",
		"rootSessionId":   "root",
		"title":           "Sideband title",
		"description":     "Sideband description",
		"state":           "idle",
		"cwd":             "/sideband",
		"capabilities":    map[string]any{"prompt": true, "interrupt": true, "cancel": true, "transcript": true},
	}))
	waitWorkspaceCondition(t, "shared child merged", func() bool {
		entry, ok := subagentByID(w.Subagents("root"), "shared")
		return ok && entry.Title == "Sideband title" && entry.State == SubagentIdle
	})
	waitSidebandSubagentsUpdate(t, w, "root")
	rootEntries := w.Subagents("root")
	sharedCount := 0
	var shared Subagent
	for _, entry := range rootEntries {
		if entry.SessionID == "shared" {
			sharedCount++
			shared = entry
		}
	}
	require.Equal(t, 1, sharedCount, "merged sources must produce one row")
	require.Equal(t, sharedBefore.Seq, shared.Seq)
	require.Equal(t, "Sideband description", shared.Description)
	require.Equal(t, "/sideband", shared.Cwd)
	require.True(t, shared.CanReadTranscript)
	require.True(t, shared.CanPrompt)
	sharedEntry, _ := subagentByID(rootEntries, "child-a")
	require.Greater(t, sharedEntry.Seq, uint64(0))
	require.Equal(t, child.Seq, sharedEntry.Seq, "existing rows keep their order")

	// Disconnect clears sideband-only rows but leaves ACP state intact.
	conn.close()
	waitWorkspaceCondition(t, "sideband subagent rows cleared on disconnect", func() bool {
		entries := w.Subagents("root")
		_, hasChildA := subagentByID(entries, "child-a")
		sharedNow, hasShared := subagentByID(entries, "shared")
		return !hasChildA && hasShared && sharedNow.Title == "ACP title"
	})
	waitSidebandSubagentsUpdate(t, w, "root")

	// Reconnect re-seeds the list through subagents.list.
	conn2 := srv.waitConn(t)
	conn2.waitSubscribed(t)
	waitWorkspaceCondition(t, "subagents list re-seeded after reconnect", func() bool {
		entries := w.Subagents("root")
		_, hasChildA := subagentByID(entries, "child-a")
		return hasChildA && len(srv.subagentLists()) >= 2
	})
	waitSidebandSubagentsUpdate(t, w, "root")

	// Deleting the session removes sideband child state and emits an update.
	require.NoError(t, w.DeleteSession(context.Background(), "root"))
	waitWorkspaceCondition(t, "subagent rows cleared on session delete", func() bool {
		return len(w.Subagents("root")) == 0
	})
	waitSidebandSubagentsUpdate(t, w, "root")
	w.mu.Lock()
	require.Empty(t, w.sidebandSubagentParents["root"])
	w.mu.Unlock()
}

func TestWorkspaceSidebandAbsentFeaturesKeepACPSubagentCompactionBehavior(t *testing.T) {
	srv := startWSFakeSideband(t) // default manifest lacks subagents and compaction
	w := newSidebandStreamWorkspace(t)
	w.mu.Lock()
	w.loaded["root"] = true
	w.mu.Unlock()

	conn := connectWorkspaceSideband(t, w, srv)
	require.False(t, w.SidebandSubagentsAvailable())
	require.False(t, w.SidebandCompactionAvailable())
	require.Empty(t, srv.subagentLists(), "absent sideband feature must not call subagents.list")
	require.Empty(t, srv.compactionSummaries(), "absent sideband feature must not call compaction.summary")

	// ACP subagent updates keep working unchanged.
	w.applySubagentUpdate("root", &acpsdk.SessionSubagentUpdate{
		SessionId:   acpsdk.SessionId("acp-child"),
		Title:       acpsdk.PatchSet("ACP child"),
		Description: acpsdk.PatchSet("ACP child"),
		State:       runningState(),
	}, true)
	waitSidebandSubagentsUpdate(t, w, "root")
	entries := w.Subagents("root")
	require.Len(t, entries, 1)
	require.Equal(t, "acp-child", entries[0].SessionID)
	require.Equal(t, SubagentWorking, entries[0].State)
	require.False(t, entries[0].CanReadTranscript)

	// ACP compaction updates keep working unchanged.
	w.applyUpdate("root", acpsdk.SessionUpdate{
		CompactionUpdate: &acpsdk.SessionCompactionUpdate{
			CompactionId: acpsdk.CompactionId("acp-cmp"),
			Status:       acpsdk.CompactionStatusCompleted,
			Summary:      textSummary("ACP summary"),
		},
	}, true)
	waitSidebandCompactionUpdate(t, w, "root")
	compactions := w.Compactions("root")
	require.Len(t, compactions, 1)
	require.Equal(t, "acp-cmp", compactions[0].ID)
	require.Equal(t, CompactionCompleted, compactions[0].Status)
	require.Equal(t, []CompactionSummaryBlock{{Text: "ACP summary"}}, compactions[0].Summary)

	_, err := w.ReadSubagentTranscript(context.Background(), "root", "acp-child", 0)
	require.ErrorIs(t, err, sideband.ErrFeatureUnavailable)
	_, err = w.PromptSubagent(context.Background(), "acp-child", "hello", "queue")
	require.ErrorIs(t, err, sideband.ErrFeatureUnavailable)
	require.ErrorIs(t, w.InterruptSubagent(context.Background(), "acp-child"), sideband.ErrFeatureUnavailable)

	// ACP updates still flow while the sideband connection is healthy.
	w.applySubagentUpdate("root", &acpsdk.SessionSubagentUpdate{
		SessionId: acpsdk.SessionId("acp-child"),
		State:     idleState(),
	}, false)
	require.Equal(t, SubagentIdle, w.Subagents("root")[0].State)
	_ = conn
}

func compactionByID(entries []Compaction, id string) (Compaction, int) {
	count := 0
	var found Compaction
	for _, entry := range entries {
		if entry.ID == id {
			count++
			found = entry
		}
	}
	return found, count
}

func TestWorkspaceSidebandCompactionUpdatesChunksSeedAndACPDedupe(t *testing.T) {
	srv := startWSFakeSidebandWithFeatures(t, subagentCompactionFakeFeatures())

	var summaryMu sync.Mutex
	seedAvailable := true
	srv.setCompactionSummary(func(sessionID string) (any, *wsFakeSidebandRPCError) {
		summaryMu.Lock()
		available := seedAvailable
		summaryMu.Unlock()
		if !available || sessionID != "root" {
			return map[string]any{"sessionId": sessionID, "active": false, "compactionId": nil}, nil
		}
		return map[string]any{
			"sessionId":    sessionID,
			"active":       false,
			"compactionId": "cmp-seed",
			"status":       "completed",
			"summary":      []any{map[string]any{"type": "text", "text": "seed summary"}},
			"seq":          10,
		}, nil
	})

	w := newSidebandStreamWorkspace(t)
	w.mu.Lock()
	w.loaded["root"] = true
	w.mu.Unlock()

	conn := connectWorkspaceSideband(t, w, srv)
	require.True(t, w.SidebandCompactionAvailable())
	require.Contains(t, conn.initRequestedFeatures(), "compaction")
	require.Contains(t, conn.subscribeChannels(), "compaction")
	waitWorkspaceCondition(t, "compaction.summary seeded", func() bool {
		entries := w.Compactions("root")
		entry, count := compactionByID(entries, "cmp-seed")
		return count == 1 && entry.Status == CompactionCompleted && len(srv.compactionSummaries()) >= 1
	})
	waitSidebandCompactionUpdate(t, w, "root")
	seed, _ := compactionByID(w.Compactions("root"), "cmp-seed")
	require.Equal(t, []CompactionSummaryBlock{{Text: "seed summary"}}, seed.Summary)

	// Live start, summary chunks, replacement summary, and end updates fold
	// into one card per compaction ID.
	require.NoError(t, conn.pushCompactionUpdate(map[string]any{
		"sessionId": "root", "type": "start", "compactionId": "cmp-1",
		"status": "in_progress", "seq": 20, "time": time.Now().UnixMilli(),
	}))
	waitWorkspaceCondition(t, "cmp-1 started", func() bool {
		entry, count := compactionByID(w.Compactions("root"), "cmp-1")
		return count == 1 && entry.Status == CompactionInProgress
	})
	waitSidebandCompactionUpdate(t, w, "root")

	require.NoError(t, conn.pushCompactionSummaryChunk("root", "cmp-1", 0, "Sum"))
	require.NoError(t, conn.pushCompactionSummaryChunk("root", "cmp-1", 1, "mary"))
	waitWorkspaceCondition(t, "cmp-1 chunks accumulated", func() bool {
		entry, _ := compactionByID(w.Compactions("root"), "cmp-1")
		return len(entry.Summary) == 2 && entry.Summary[0].Text == "Sum" && entry.Summary[1].Text == "mary"
	})
	waitSidebandCompactionUpdate(t, w, "root")

	require.NoError(t, conn.pushCompactionUpdate(map[string]any{
		"sessionId": "root", "type": "summary", "compactionId": "cmp-1",
		"status":  "in_progress",
		"summary": []any{map[string]any{"type": "text", "text": "Final summary"}},
	}))
	waitWorkspaceCondition(t, "cmp-1 summary replaced", func() bool {
		entry, _ := compactionByID(w.Compactions("root"), "cmp-1")
		return len(entry.Summary) == 1 && entry.Summary[0].Text == "Final summary"
	})

	require.NoError(t, conn.pushCompactionUpdate(map[string]any{
		"sessionId": "root", "type": "end", "compactionId": "cmp-1",
		"status": "completed", "seq": 22,
	}))
	waitWorkspaceCondition(t, "cmp-1 completed", func() bool {
		entry, count := compactionByID(w.Compactions("root"), "cmp-1")
		return count == 1 && entry.Status == CompactionCompleted &&
			len(entry.Summary) == 1 && entry.Summary[0].Text == "Final summary"
	})

	require.NoError(t, conn.pushCompactionUpdate(map[string]any{
		"sessionId": "root", "type": "end", "compactionId": "cmp-fail",
		"status": "failed", "error": "summarizer failed",
	}))
	waitWorkspaceCondition(t, "cmp-fail recorded", func() bool {
		entry, count := compactionByID(w.Compactions("root"), "cmp-fail")
		return count == 1 && entry.Status == CompactionFailed && entry.Error == "summarizer failed"
	})

	// Sideband reports a compaction first, then ACP reports the same ID:
	// ACP wins and later sideband updates for that ID are ignored.
	require.NoError(t, conn.pushCompactionUpdate(map[string]any{
		"sessionId": "root", "type": "start", "compactionId": "cmp-2", "status": "in_progress",
	}))
	require.NoError(t, conn.pushCompactionSummaryChunk("root", "cmp-2", 0, "sideband draft"))
	waitWorkspaceCondition(t, "cmp-2 sideband started", func() bool {
		entry, count := compactionByID(w.Compactions("root"), "cmp-2")
		return count == 1 && len(entry.Summary) == 1 && entry.Summary[0].Text == "sideband draft"
	})
	acpUpdate := &acpsdk.SessionCompactionUpdate{
		CompactionId: acpsdk.CompactionId("cmp-2"),
		Status:       acpsdk.CompactionStatusCompleted,
		Summary:      textSummary("ACP summary"),
	}
	w.applyUpdate("root", acpsdk.SessionUpdate{CompactionUpdate: acpUpdate}, false)
	require.NoError(t, conn.pushCompactionUpdate(map[string]any{
		"sessionId": "root", "type": "end", "compactionId": "cmp-2",
		"status": "failed", "error": "late sideband failure",
	}))
	// A marker update makes sure the read loop processed the ignored event.
	require.NoError(t, conn.pushCompactionUpdate(map[string]any{
		"sessionId": "root", "type": "start", "compactionId": "cmp-marker", "status": "in_progress",
	}))
	waitWorkspaceCondition(t, "marker applied after ignored sideband cmp-2", func() bool {
		_, count := compactionByID(w.Compactions("root"), "cmp-marker")
		return count == 1
	})
	entry, count := compactionByID(w.Compactions("root"), "cmp-2")
	require.Equal(t, 1, count, "ACP and sideband must share one card by compactionId")
	require.Equal(t, CompactionCompleted, entry.Status)
	require.Equal(t, []CompactionSummaryBlock{{Text: "ACP summary"}}, entry.Summary)
	require.Empty(t, entry.Error)

	// ACP reports a compaction first, then sideband chunks/updates for the
	// same ID are ignored.
	acpOnly := &acpsdk.SessionCompactionUpdate{
		CompactionId: acpsdk.CompactionId("cmp-3"),
		Status:       acpsdk.CompactionStatusInProgress,
		Summary:      textSummary("ACP only"),
	}
	w.applyUpdate("root", acpsdk.SessionUpdate{CompactionUpdate: acpOnly}, false)
	require.NoError(t, conn.pushCompactionSummaryChunk("root", "cmp-3", 0, "sideband chunk"))
	require.NoError(t, conn.pushCompactionUpdate(map[string]any{
		"sessionId": "root", "type": "end", "compactionId": "cmp-3", "status": "completed",
	}))
	require.NoError(t, conn.pushCompactionUpdate(map[string]any{
		"sessionId": "root", "type": "start", "compactionId": "cmp-marker-2", "status": "in_progress",
	}))
	waitWorkspaceCondition(t, "marker applied after ignored sideband cmp-3", func() bool {
		_, count := compactionByID(w.Compactions("root"), "cmp-marker-2")
		return count == 1
	})
	entry, count = compactionByID(w.Compactions("root"), "cmp-3")
	require.Equal(t, 1, count)
	require.Equal(t, CompactionInProgress, entry.Status)
	require.Equal(t, []CompactionSummaryBlock{{Text: "ACP only"}}, entry.Summary)

	// Disconnect drops sideband-origin compactions but keeps ACP-authoritative
	// ones, and reconnect re-seeds through compaction.summary.
	conn.close()
	waitWorkspaceCondition(t, "sideband-only compactions cleared on disconnect", func() bool {
		entries := w.Compactions("root")
		_, seedCount := compactionByID(entries, "cmp-seed")
		_, markerCount := compactionByID(entries, "cmp-marker")
		_, acp2Count := compactionByID(entries, "cmp-2")
		_, acp3Count := compactionByID(entries, "cmp-3")
		return seedCount == 0 && markerCount == 0 && acp2Count == 1 && acp3Count == 1
	})
	waitSidebandCompactionUpdate(t, w, "root")

	conn2 := srv.waitConn(t)
	conn2.waitSubscribed(t)
	waitWorkspaceCondition(t, "compaction summary re-seeded after reconnect", func() bool {
		entries := w.Compactions("root")
		_, seedCount := compactionByID(entries, "cmp-seed")
		return seedCount == 1 && len(srv.compactionSummaries()) >= 2
	})
	waitSidebandCompactionUpdate(t, w, "root")

	require.NoError(t, w.DeleteSession(context.Background(), "root"))
	require.Empty(t, w.Compactions("root"))
	w.mu.Lock()
	require.Nil(t, w.compactionACP["root"])
	require.Nil(t, w.compactionSideband["root"])
	w.mu.Unlock()
}
