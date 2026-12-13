package workspace

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/message"
)

// busyWorkspace is a workspace with a session already running a turn, which
// is all run needs to take the queue path.
func busyWorkspace() *ACPWorkspace {
	return &ACPWorkspace{
		messages: map[string][]message.Message{"sess": {}},
		busy:     map[string]bool{"sess": true},
		queued:   map[string][]queuedPrompt{},
	}
}

func TestACPWorkspaceQueuesPromptWhileBusy(t *testing.T) {
	t.Parallel()

	w := busyWorkspace()
	atts := []message.Attachment{{FileName: "note.txt"}}
	require.NoError(t, w.run(context.Background(), "sess", "second", atts))

	require.Equal(t, 1, w.AgentQueuedPrompts("sess"))
	require.Equal(t, []string{"second"}, w.AgentQueuedPromptsList("sess"))
	// The caller's slice must not be aliased: the queued copy is independent.
	atts[0].FileName = "changed"
	require.Equal(t, "note.txt", w.queued["sess"][0].attachments[0].FileName)
	require.Empty(t, w.messages["sess"], "a queued prompt must not echo a message yet")

	// Clearing drops the queue without touching the running turn.
	w.AgentClearQueue("sess")
	require.Zero(t, w.AgentQueuedPrompts("sess"))
	require.Empty(t, w.AgentQueuedPromptsList("sess"))
	require.True(t, w.busy["sess"], "clearing the queue must not stop the running turn")
}

func TestACPWorkspaceQueueOrder(t *testing.T) {
	t.Parallel()

	w := busyWorkspace()
	for _, prompt := range []string{"one", "two", "three"} {
		require.NoError(t, w.run(context.Background(), "sess", prompt, nil))
	}
	require.Equal(t, []string{"one", "two", "three"}, w.AgentQueuedPromptsList("sess"))

	w.mu.Lock()
	first, ok := w.nextQueuedPromptLocked("sess")
	w.mu.Unlock()
	require.True(t, ok)
	require.Equal(t, "one", first.text)
	require.Equal(t, []string{"two", "three"}, w.AgentQueuedPromptsList("sess"))

	w.AgentClearQueue("sess")
	w.mu.Lock()
	_, ok = w.nextQueuedPromptLocked("sess")
	w.mu.Unlock()
	require.False(t, ok)
}

// TestACPWorkspaceQueuedPromptRunsAfterTurn proves the drain half against the
// mock agent: a prompt submitted while the first turn streams waits in the
// queue, then gets its own user message and reply once that turn returns.
func TestACPWorkspaceQueuedPromptRunsAfterTurn(t *testing.T) {
	t.Setenv("ACP_MOCK_CHUNK_DELAY_MS", "100")
	w := newConfigTestWorkspace(t)
	ctx := context.Background()

	sess, err := w.CreateSession(ctx, "queue integration")
	require.NoError(t, err)
	require.NoError(t, w.SetCurrentSession(ctx, sess.ID))

	require.NoError(t, w.AgentRun(ctx, sess.ID, "first prompt"))
	require.True(t, w.AgentIsSessionBusy(sess.ID), "the first turn must be running")

	require.NoError(t, w.AgentRun(ctx, sess.ID, "second prompt"))
	require.Equal(t, 1, w.AgentQueuedPrompts(sess.ID))

	deadline := time.After(60 * time.Second)
	for {
		if !w.AgentIsSessionBusy(sess.ID) && w.AgentQueuedPrompts(sess.ID) == 0 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("queued prompt never finished (busy=%v queued=%d)",
				w.AgentIsSessionBusy(sess.ID), w.AgentQueuedPrompts(sess.ID))
		case <-time.After(20 * time.Millisecond):
		}
	}

	msgs, err := w.ListMessages(ctx, sess.ID)
	require.NoError(t, err)
	var users, assistants []message.Message
	for _, msg := range msgs {
		switch msg.Role {
		case message.User:
			users = append(users, msg)
		case message.Assistant:
			assistants = append(assistants, msg)
		}
	}
	require.Len(t, users, 2, "both prompts must echo a user message")
	require.Len(t, assistants, 2, "each queued prompt gets its own reply")
	require.Equal(t, "first prompt", users[0].Content().Text)
	require.Equal(t, "second prompt", users[1].Content().Text)
}
