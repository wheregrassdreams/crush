package workspace

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/capability"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/question"
)

func waitSidebandQuestionRequest(t *testing.T, w *ACPWorkspace) question.Request {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case raw := <-w.events:
			if ev, ok := raw.(pubsub.Event[question.Request]); ok {
				return ev.Payload
			}
		case <-deadline:
			t.Fatal("timed out waiting for sideband question request")
			return question.Request{}
		}
	}
}

func waitSidebandQuestionNotification(t *testing.T, w *ACPWorkspace) question.Notification {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case raw := <-w.events:
			if ev, ok := raw.(pubsub.Event[question.Notification]); ok {
				return ev.Payload
			}
		case <-deadline:
			t.Fatal("timed out waiting for sideband question notification")
			return question.Notification{}
		}
	}
}

func waitNoSidebandQuestionNotification(t *testing.T, w *ACPWorkspace, wait time.Duration) {
	t.Helper()
	deadline := time.After(wait)
	for {
		select {
		case raw := <-w.events:
			if ev, ok := raw.(pubsub.Event[question.Notification]); ok {
				t.Fatalf("unexpected duplicate question notification: %+v", ev.Payload)
			}
		case <-deadline:
			return
		}
	}
}

func sidebandPendingQuestionCount(w *ACPWorkspace) int {
	w.sidebandQuestionMu.Lock()
	defer w.sidebandQuestionMu.Unlock()
	return len(w.pendingSidebandQuestions)
}

func requireResponseID(t *testing.T, resp wsFakeSidebandResponse, want string) {
	t.Helper()
	var id string
	require.NoError(t, json.Unmarshal(resp.ID, &id))
	require.Equal(t, want, id)
	require.Nil(t, resp.Error)
}

func TestWorkspaceSidebandPlanReviewQuestionRoundTrip(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	w.agentName = "dsh"
	w.agentInfo.Name = "dsh"
	require.False(t, w.SidebandUserQuestionsAvailable(), "availability must not come from the agent name")
	conn := connectWorkspaceSideband(t, w, srv)
	require.True(t, w.SidebandUserQuestionsAvailable())
	require.True(t, w.SidebandFeatureAvailable("user-questions"))
	require.Contains(t, conn.initRequestedFeatures(), "user-questions")
	require.Contains(t, conn.subscribeChannels(), "user-questions")

	require.NoError(t, conn.sendRequest("uq-1", "userQuestions/request", map[string]any{
		"requestId": "uq-1",
		"sessionId": "sess",
		"callId":    "call_plan",
		"questions": []map[string]any{{
			"id":          "q1",
			"question":    "Approve this plan and leave plan mode?",
			"header":      "Plan review",
			"detail":      "# Plan\n\nDo the thing.",
			"multiSelect": false,
			"options": []map[string]any{
				{"label": "Approve", "description": "Leave plan mode"},
				{"label": "Keep planning", "description": "Stay in plan mode"},
			},
			"intent": map[string]any{
				"kind":    "plan-review",
				"approve": "Approve",
				"callId":  "call_plan",
			},
		}},
	}))

	batch := waitSidebandQuestionRequest(t, w)
	require.Equal(t, "uq-1", batch.ID)
	require.Equal(t, "sess", batch.SessionID)
	require.Equal(t, "call_plan", batch.ToolCallID)
	require.Equal(t, "Plan review", batch.Title)
	require.True(t, batch.AllowDecline)
	require.Len(t, batch.Questions, 1)
	q := batch.Questions[0]
	require.Equal(t, "q1", q.ID)
	require.Equal(t, "Approve this plan and leave plan mode?", q.Text)
	require.Equal(t, "Plan review", q.Label)
	require.Equal(t, question.TypeSingleChoice, q.Type)
	require.Equal(t, "# Plan\n\nDo the thing.", q.Description)
	require.Equal(t, []question.Choice{
		{ID: "Approve", Label: "Approve", Description: "Leave plan mode"},
		{ID: "Keep planning", Label: "Keep planning", Description: "Stay in plan mode"},
	}, q.Choices)

	require.True(t, w.QuestionAnswer(batch.ID, []question.Answer{{
		QuestionID:  "q1",
		SelectedIDs: []string{"Approve"},
	}}))
	require.False(t, w.QuestionAnswer(batch.ID, []question.Answer{{
		QuestionID:  "q1",
		SelectedIDs: []string{"Keep planning"},
	}}), "a resolved batch must not resolve twice")

	resp := conn.waitResponse(t)
	requireResponseID(t, resp, "uq-1")
	require.JSONEq(t, `{"answers":[{"id":"q1","selected":["Approve"]}]}`, string(resp.Result))
	notification := waitSidebandQuestionNotification(t, w)
	require.Equal(t, "uq-1", notification.BatchID)
	require.Equal(t, "sess", notification.SessionID)
	require.Zero(t, sidebandPendingQuestionCount(w))
}

func TestWorkspaceSidebandQuestionAnswerShapes(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	conn := connectWorkspaceSideband(t, w, srv)

	require.NoError(t, conn.sendRequest("uq-shapes", "userQuestions/request", map[string]any{
		"requestId": "uq-shapes",
		"sessionId": "sess",
		"questions": []map[string]any{
			{
				"id":          "multi",
				"question":    "Pick several",
				"multiSelect": true,
				"options": []map[string]any{
					{"label": "A"},
					{"label": "B"},
					{"label": "C"},
				},
			},
			{
				"id":       "free",
				"question": "Explain",
			},
			{
				"id":       "yesno",
				"question": "Proceed?",
				"options": []map[string]any{
					{"label": "Yes", "description": "Go ahead"},
					{"label": "No", "description": "Stop"},
				},
			},
			{
				"id":       "custom-single",
				"question": "Color?",
				"options": []map[string]any{
					{"label": "Red"},
					{"label": "Blue"},
				},
			},
			{
				"id":       "yesno-no",
				"question": "Delete?",
				"options": []map[string]any{
					{"label": "Yes"},
					{"label": "No"},
				},
			},
		},
	}))

	batch := waitSidebandQuestionRequest(t, w)
	byID := make(map[string]question.Question, len(batch.Questions))
	for _, q := range batch.Questions {
		byID[q.ID] = q
	}
	require.Equal(t, question.TypeMultiChoice, byID["multi"].Type)
	require.False(t, byID["multi"].Strict)
	require.Equal(t, question.TypeFreeText, byID["free"].Type)
	yesno := byID["yesno"]
	require.Equal(t, question.TypeYesNo, yesno.Type)
	require.Contains(t, yesno.Description, "Go ahead")
	require.Contains(t, yesno.Description, "Stop")
	require.Equal(t, question.TypeSingleChoice, byID["custom-single"].Type)

	yes, no := true, false
	require.True(t, w.QuestionAnswer(batch.ID, []question.Answer{
		{QuestionID: "multi", SelectedIDs: []string{"A", "C"}, FillInText: "extra"},
		{QuestionID: "free", FillInText: "typed answer"},
		{QuestionID: "yesno", Yes: &yes},
		{QuestionID: "custom-single", SelectedIDs: []string{"Red"}, FillInText: "Green"},
		{QuestionID: "yesno-no", Yes: &no},
	}))
	resp := conn.waitResponse(t)
	requireResponseID(t, resp, "uq-shapes")
	require.JSONEq(t, `{"answers":[
		{"id":"multi","selected":["A","C"],"custom":"extra"},
		{"id":"free","selected":[],"custom":"typed answer"},
		{"id":"yesno","selected":["Yes"]},
		{"id":"custom-single","selected":[],"custom":"Green"},
		{"id":"yesno-no","selected":["No"]}
	]}`, string(resp.Result))
	_ = waitSidebandQuestionNotification(t, w)
}

func TestWorkspaceSidebandQuestionApprovalAndFreeTextMapping(t *testing.T) {
	approval, spec, err := mapSidebandUserQuestion(sidebandUserQuestion{
		ID:       "approve",
		Question: "Allow this command?",
		Header:   "Permission",
		Detail:   "Run rm -rf build",
		Options: []sidebandUserQuestionOption{
			{Label: "Allow once", Description: "Only this time"},
			{Label: "Allow always", Description: "Persist"},
			{Label: "Reject"},
		},
		Intent: &sidebandUserQuestionIntent{Kind: "approval", Approve: "Allow once", Reject: "Reject"},
	})
	require.NoError(t, err)
	require.Equal(t, question.TypeSingleChoice, approval.Type)
	require.True(t, approval.Strict)
	require.Equal(t, "Permission", approval.Label)
	require.Equal(t, "Run rm -rf build", approval.Description)
	require.Len(t, approval.Choices, 3)
	require.Equal(t, "approve", spec.id)
	require.Equal(t, "Allow once", spec.labels["Allow once"])

	free, spec, err := mapSidebandUserQuestion(sidebandUserQuestion{
		ID:       "free",
		Question: "What name?",
		Header:   "Name",
		Detail:   "Used for the release",
	})
	require.NoError(t, err)
	require.Equal(t, question.TypeFreeText, free.Type)
	require.Equal(t, "Name", free.Label)
	require.Equal(t, "Used for the release", free.Description)
	require.Equal(t, "free", spec.id)
	require.Empty(t, spec.labels)
}

func TestWorkspaceSidebandQuestionCancelDeclineAndNotifications(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	conn := connectWorkspaceSideband(t, w, srv)

	pushSimple := func(requestID string) question.Request {
		t.Helper()
		require.NoError(t, conn.sendRequest(requestID, "userQuestions/request", map[string]any{
			"requestId": requestID,
			"sessionId": "sess",
			"questions": []map[string]any{{
				"id":       "q",
				"question": "Dismiss me?",
				"options": []map[string]any{
					{"label": "A"},
					{"label": "B"},
				},
			}},
		}))
		return waitSidebandQuestionRequest(t, w)
	}

	cancelBatch := pushSimple("uq-cancel")
	require.True(t, w.QuestionCancel(cancelBatch.ID))
	require.False(t, w.QuestionCancel(cancelBatch.ID))
	resp := conn.waitResponse(t)
	requireResponseID(t, resp, "uq-cancel")
	require.JSONEq(t, `{"cancelled":true}`, string(resp.Result))
	_ = waitSidebandQuestionNotification(t, w)

	declineBatch := pushSimple("uq-decline")
	require.True(t, w.QuestionDecline(declineBatch.ID))
	require.False(t, w.QuestionDecline(declineBatch.ID))
	resp = conn.waitResponse(t)
	requireResponseID(t, resp, "uq-decline")
	require.JSONEq(t, `{"cancelled":true}`, string(resp.Result))
	_ = waitSidebandQuestionNotification(t, w)

	// Server-side cancellation clears the pending batch and unblocks the
	// handler with a fail-closed cancelled result.
	notifiedBatch := pushSimple("uq-server-cancel")
	require.NoError(t, conn.notify("userQuestions/cancelled", map[string]any{
		"requestId": "uq-server-cancel",
		"sessionId": "sess",
		"reason":    "timeout",
	}))
	notification := waitSidebandQuestionNotification(t, w)
	require.Equal(t, "uq-server-cancel", notification.BatchID)
	require.False(t, w.QuestionAnswer(notifiedBatch.ID, []question.Answer{{QuestionID: "q", SelectedIDs: []string{"A"}}}))
	resp = conn.waitResponse(t)
	requireResponseID(t, resp, "uq-server-cancel")
	require.JSONEq(t, `{"cancelled":true}`, string(resp.Result))

	// A late resolved notification for an already answered batch is ignored
	// without emitting a second notification.
	answeredBatch := pushSimple("uq-answered")
	require.True(t, w.QuestionAnswer(answeredBatch.ID, []question.Answer{{QuestionID: "q", SelectedIDs: []string{"A"}}}))
	resp = conn.waitResponse(t)
	requireResponseID(t, resp, "uq-answered")
	_ = waitSidebandQuestionNotification(t, w)
	require.NoError(t, conn.notify("userQuestions/resolved", map[string]any{
		"requestId": "uq-answered",
		"sessionId": "sess",
		"reason":    "answered",
	}))
	waitNoSidebandQuestionNotification(t, w, 150*time.Millisecond)
	require.Zero(t, sidebandPendingQuestionCount(w))
}

func TestWorkspaceSidebandQuestionConcurrentRequests(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	conn := connectWorkspaceSideband(t, w, srv)

	for _, req := range []struct {
		id, session, text string
	}{
		{"uq-a", "sess-a", "First?"},
		{"uq-b", "sess-b", "Second?"},
	} {
		require.NoError(t, conn.sendRequest(req.id, "userQuestions/request", map[string]any{
			"requestId": req.id,
			"sessionId": req.session,
			"questions": []map[string]any{{
				"id":       "q",
				"question": req.text,
				"options": []map[string]any{
					{"label": "one"},
					{"label": "two"},
				},
			}},
		}))
	}
	batches := make(map[string]question.Request, 2)
	for len(batches) < 2 {
		batch := waitSidebandQuestionRequest(t, w)
		batches[batch.ID] = batch
	}
	require.Len(t, batches, 2)
	require.Equal(t, "sess-a", batches["uq-a"].SessionID)
	require.Equal(t, "sess-b", batches["uq-b"].SessionID)

	// Resolve out of order and concurrently to prove independent batch routing.
	var wg sync.WaitGroup
	results := make(chan bool, 2)
	for _, item := range []struct {
		batchID  string
		question string
		selected string
	}{
		{"uq-b", "Second?", "two"},
		{"uq-a", "First?", "one"},
	} {
		wg.Add(1)
		go func(batchID, questionID, selected string) {
			defer wg.Done()
			results <- w.QuestionAnswer(batchID, []question.Answer{{
				QuestionID:  questionID,
				SelectedIDs: []string{selected},
			}})
		}(item.batchID, "q", item.selected)
	}
	wg.Wait()
	close(results)
	for ok := range results {
		require.True(t, ok)
	}

	got := make(map[string]wsFakeSidebandResponse, 2)
	for range 2 {
		resp := conn.waitResponse(t)
		var id string
		require.NoError(t, json.Unmarshal(resp.ID, &id))
		require.Nil(t, resp.Error)
		got[id] = resp
	}
	require.JSONEq(t, `{"answers":[{"id":"q","selected":["one"]}]}`, string(got["uq-a"].Result))
	require.JSONEq(t, `{"answers":[{"id":"q","selected":["two"]}]}`, string(got["uq-b"].Result))
	for range 2 {
		_ = waitSidebandQuestionNotification(t, w)
	}
	require.Zero(t, sidebandPendingQuestionCount(w))
}

func TestWorkspaceSidebandQuestionCleanupOnDisconnectSessionCloseAndShutdown(t *testing.T) {
	t.Run("disconnect", func(t *testing.T) {
		srv := startWSFakeSideband(t)
		w := newSidebandStreamWorkspace(t)
		conn := connectWorkspaceSideband(t, w, srv)
		require.NoError(t, conn.sendRequest("uq-drop", "userQuestions/request", map[string]any{
			"requestId": "uq-drop",
			"sessionId": "sess",
			"questions": []map[string]any{{"id": "q", "question": "Waiting?"}},
		}))
		batch := waitSidebandQuestionRequest(t, w)
		conn.close()
		notification := waitSidebandQuestionNotification(t, w)
		require.Equal(t, batch.ID, notification.BatchID)
		waitWorkspaceCondition(t, "pending sideband question cleared", func() bool {
			return sidebandPendingQuestionCount(w) == 0
		})
		require.False(t, w.QuestionAnswer(batch.ID, []question.Answer{{QuestionID: "q", FillInText: "late"}}))
	})

	t.Run("session close", func(t *testing.T) {
		srv := startWSFakeSideband(t)
		w := newSidebandStreamWorkspace(t)
		seedSidebandSession(w, "sess-del")
		conn := connectWorkspaceSideband(t, w, srv)
		require.NoError(t, conn.sendRequest("uq-session", "userQuestions/request", map[string]any{
			"requestId": "uq-session",
			"sessionId": "sess-del",
			"questions": []map[string]any{{"id": "q", "question": "Waiting?"}},
		}))
		batch := waitSidebandQuestionRequest(t, w)
		require.NoError(t, w.DeleteSession(context.Background(), "sess-del"))
		notification := waitSidebandQuestionNotification(t, w)
		require.Equal(t, batch.ID, notification.BatchID)
		require.Equal(t, "sess-del", notification.SessionID)
		require.Zero(t, sidebandPendingQuestionCount(w))
	})

	t.Run("shutdown", func(t *testing.T) {
		srv := startWSFakeSideband(t)
		w := newSidebandStreamWorkspace(t)
		conn := connectWorkspaceSideband(t, w, srv)
		require.NoError(t, conn.sendRequest("uq-shutdown", "userQuestions/request", map[string]any{
			"requestId": "uq-shutdown",
			"sessionId": "sess",
			"questions": []map[string]any{{"id": "q", "question": "Waiting?"}},
		}))
		batch := waitSidebandQuestionRequest(t, w)
		w.cancel()
		w.shutdownSideband()
		notification := waitSidebandQuestionNotification(t, w)
		require.Equal(t, batch.ID, notification.BatchID)
		require.Zero(t, sidebandPendingQuestionCount(w))
		require.False(t, w.QuestionAnswer(batch.ID, []question.Answer{{QuestionID: "q", FillInText: "late"}}))
	})
}

func TestWorkspaceSidebandWithoutUserQuestionsFeatureStillConnects(t *testing.T) {
	features := map[string]any{
		"streaming":      map[string]any{"version": 1, "state": "ready", "methods": []string{"assistant/stream"}},
		"session-events": map[string]any{"version": 1, "state": "ready", "methods": []string{"session/event"}},
	}
	srv := startWSFakeSidebandWithFeatures(t, features)
	w := newSidebandStreamWorkspace(t)
	seedSidebandSession(w, "sess")
	w.agentName = "dsh"
	w.agentInfo.Name = "dsh"
	conn := connectWorkspaceSideband(t, w, srv)

	require.Contains(t, conn.initRequestedFeatures(), "user-questions")
	require.Contains(t, conn.subscribeChannels(), "user-questions")
	require.False(t, w.SidebandUserQuestionsAvailable())
	require.True(t, w.SidebandFeatureAvailable("streaming"))
	obs := w.CapabilitySet().Get(capability.LiveStreaming)
	require.Equal(t, capability.Advertised, obs.State)
	require.Equal(t, capability.SourceSideband, obs.Source)

	// Streaming still works normally when only user-questions is unavailable.
	require.NoError(t, conn.pushStart("sess", "a1", 1))
	require.NoError(t, conn.pushChunk("sess", "a1", 2, 0, "text-delta", "still streams"))
	waitAssistantText(t, w, "sess", "still streams")
}
