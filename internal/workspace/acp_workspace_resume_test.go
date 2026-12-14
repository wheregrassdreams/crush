package workspace

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
)

// startACPWorkspace starts an ACP workspace against the agent named by
// ACP_ECHO_AGENT and skips the test when none is configured.
func startACPWorkspace(t *testing.T) (*ACPWorkspace, context.Context) {
	t.Helper()
	agent := os.Getenv("ACP_ECHO_AGENT")
	if agent == "" {
		t.Skip("set ACP_ECHO_AGENT to an ACP agent binary to run this test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	t.Cleanup(cancel)
	w, err := NewACPWorkspace(ctx, agent, nil, nil)
	require.NoError(t, err)
	t.Cleanup(w.Shutdown)
	return w, ctx
}

// countMessages counts the messages whose text contains want.
func countMessages(msgs []message.Message, role message.MessageRole, want string) int {
	count := 0
	for _, msg := range msgs {
		if msg.Role != role {
			continue
		}
		for _, part := range msg.Parts {
			text, ok := part.(message.TextContent)
			if !ok || text.Text == "" {
				continue
			}
			if want == "" || strings.Contains(strings.ToLower(text.Text), strings.ToLower(want)) {
				count++
				break
			}
		}
	}
	return count
}

// TestACPWorkspaceResume verifies that session/load rebuilds the transcript
// exactly once after the local cache is dropped, and that a live
// user_message_chunk echo afterwards does not duplicate the prompt.
func TestACPWorkspaceResume(t *testing.T) {
	w, ctx := startACPWorkspace(t)

	sess, err := w.CreateSession(ctx, "")
	require.NoError(t, err)
	require.NoError(t, w.SetCurrentSession(ctx, sess.ID))

	require.NoError(t, w.AgentRun(ctx, sess.ID, "say one"))
	waitIdle(t, w, sess.ID)

	before, err := w.ListMessages(ctx, sess.ID)
	require.NoError(t, err)
	require.Equal(t, 1, countMessages(before, message.User, "say one"))
	require.Equal(t, 1, countMessages(before, message.Assistant, ""))

	// Simulate a fresh process opening the session: forget the local
	// transcript and let ensureLoaded rebuild it from the agent.
	w.mu.Lock()
	w.loaded[sess.ID] = false
	w.messages[sess.ID] = nil
	w.replay[sess.ID] = false
	w.mu.Unlock()

	replayed, err := w.ListMessages(ctx, sess.ID)
	require.NoError(t, err)
	require.Len(t, replayed, 2, "replay must rebuild one user and one assistant message")
	require.Equal(t, 1, countMessages(replayed, message.User, "say one"))
	require.Equal(t, 1, countMessages(replayed, message.Assistant, ""))

	w.mu.Lock()
	require.True(t, w.loaded[sess.ID], "a successful load marks the session loaded")
	require.False(t, w.replay[sess.ID], "replay must be switched off after applying it")
	w.mu.Unlock()

	// Reading again is a snapshot, not a second replay.
	again, err := w.ListMessages(ctx, sess.ID)
	require.NoError(t, err)
	require.Len(t, again, 2)

	// A live echo of the prompt is not a replay: the prompt is already
	// rendered locally, so appending it again would duplicate it.
	w.applyUpdate(sess.ID, acpsdk.SessionUpdate{
		UserMessageChunk: &acpsdk.SessionUpdateUserMessageChunk{
			Content: acpsdk.TextBlock("say one"),
		},
	}, true)
	afterEcho, err := w.ListMessages(ctx, sess.ID)
	require.NoError(t, err)
	require.Len(t, afterEcho, 2, "a live user_message_chunk must not duplicate the prompt")
}

// TestACPWorkspaceResumeOnlyAgent verifies the path DSH uses: the agent
// advertises session/resume but not session/load, so reopening a session
// reattaches without replaying a transcript.
func TestACPWorkspaceResumeOnlyAgent(t *testing.T) {
	t.Setenv("ACP_MOCK_RESUME_ONLY", "1")
	t.Setenv("ACP_MOCK_META", "1")
	w, ctx := startACPWorkspace(t)
	require.False(t, w.caps.LoadSession, "the agent must not advertise session/load")
	require.True(t, w.caps.ResumeSession, "the agent must advertise session/resume")

	sess, err := w.CreateSession(ctx, "")
	require.NoError(t, err)
	require.NoError(t, w.SetCurrentSession(ctx, sess.ID))

	require.NoError(t, w.AgentRun(ctx, sess.ID, "say one"))
	waitIdle(t, w, sess.ID)
	before, err := w.ListMessages(ctx, sess.ID)
	require.NoError(t, err)
	require.Equal(t, 1, countMessages(before, message.User, "say one"))

	// Simulate a fresh process opening the session: drop the local cache.
	// The agent can reattach but cannot replay, so the transcript starts
	// empty instead of being rebuilt.
	w.mu.Lock()
	w.loaded[sess.ID] = false
	w.messages[sess.ID] = nil
	w.mu.Unlock()

	reopened, err := w.ListMessages(ctx, sess.ID)
	require.NoError(t, err)
	require.Empty(t, reopened, "session/resume must not invent a transcript")

	// A prompt after the resume works and proves the agent was reattached:
	// the mock echoes [resumed=1] once session/resume reached it.
	require.NoError(t, w.AgentRun(ctx, sess.ID, "say two"))
	waitIdle(t, w, sess.ID)
	after, err := w.ListMessages(ctx, sess.ID)
	require.NoError(t, err)
	require.Equal(t, 1, countMessages(after, message.User, "say two"))
	require.Equal(t, 1, countMessages(after, message.Assistant, "[resumed=1]"))
}

// TestACPWorkspaceSessionMetadata verifies that the agent's titles and
// timestamps reach known sessions, in Unix seconds, newest first.
func TestACPWorkspaceSessionMetadata(t *testing.T) {
	w, ctx := startACPWorkspace(t)

	first, err := w.CreateSession(ctx, "")
	require.NoError(t, err)
	second, err := w.CreateSession(ctx, "")
	require.NoError(t, err)

	// Move past the current second so UpdatedAt ordering is unambiguous.
	time.Sleep(1100 * time.Millisecond)

	require.NoError(t, w.AgentRun(ctx, first.ID, "first prompt"))
	waitIdle(t, w, first.ID)

	sessions, err := w.ListSessions(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, sessions)

	byID := make(map[string]session.Session, len(sessions))
	for i, sess := range sessions {
		byID[sess.ID] = sess
		if i > 0 {
			require.GreaterOrEqual(t, sessions[i-1].UpdatedAt, sess.UpdatedAt,
				"sessions must be newest first")
		}
	}
	require.Len(t, sessions, 2)

	gotFirst, ok := byID[first.ID]
	require.True(t, ok)
	require.Equal(t, "first prompt", gotFirst.Title, "agent-assigned title must reach a known session")
	require.Equal(t, first.ID, sessions[0].ID, "the most recently updated session comes first")

	now := time.Now().Unix()
	require.Positive(t, gotFirst.UpdatedAt)
	require.LessOrEqual(t, gotFirst.UpdatedAt, now+60, "timestamps are Unix seconds, not milliseconds")
	require.Equal(t, gotFirst.UpdatedAt, sessions[0].UpdatedAt)

	gotSecond, ok := byID[second.ID]
	require.True(t, ok)
	require.Positive(t, gotSecond.UpdatedAt)
	require.LessOrEqual(t, gotSecond.UpdatedAt, now+60)
	require.Less(t, gotSecond.UpdatedAt, gotFirst.UpdatedAt)
}

// TestACPWorkspaceSessionInfoUpdate verifies that session_info_update moves
// the title and last-activity timestamp into the session and tells the UI.
func TestACPWorkspaceSessionInfoUpdate(t *testing.T) {
	w, ctx := startACPWorkspace(t)

	sess, err := w.CreateSession(ctx, "")
	require.NoError(t, err)

	updatedAt := time.Now().Add(-time.Hour).Unix()
	w.applyUpdate(sess.ID, acpsdk.SessionUpdate{
		SessionInfoUpdate: &acpsdk.SessionSessionInfoUpdate{
			Title:     acpsdk.PatchSet("agent title"),
			UpdatedAt: acpsdk.PatchSet(time.Unix(updatedAt, 0).UTC().Format(time.RFC3339)),
		},
	}, true)

	got, err := w.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	require.Equal(t, "agent title", got.Title)
	require.Equal(t, updatedAt, got.UpdatedAt)

	var event session.Session
	found := false
	for !found {
		select {
		case msg := <-w.events:
			if ev, ok := msg.(pubsub.Event[session.Session]); ok && ev.Payload.ID == sess.ID && ev.Type == pubsub.UpdatedEvent {
				event = ev.Payload
				found = true
			}
		case <-time.After(5 * time.Second):
			t.Fatal("session_info_update did not emit a session event")
		}
	}
	require.Equal(t, "agent title", event.Title)

	// A null title clears it.
	w.applyUpdate(sess.ID, acpsdk.SessionUpdate{
		SessionInfoUpdate: &acpsdk.SessionSessionInfoUpdate{
			Title: acpsdk.PatchNull[string](),
		},
	}, false)
	got, err = w.GetSession(ctx, sess.ID)
	require.NoError(t, err)
	require.Empty(t, got.Title)
	require.Equal(t, updatedAt, got.UpdatedAt, "an unset timestamp keeps the previous value")
}
