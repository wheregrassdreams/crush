package workspace

import (
	"encoding/base64"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/pubsub"
)

// seedThinking puts one reasoning part with a fixed start time on the
// workspace's assistant message. The start time is in the past so a stamped
// FinishedAt yields a non-zero, deterministic duration.
func seedThinking(t *testing.T, w *ACPWorkspace, startedAt int64) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.messages["sess"][0].Parts = []message.ContentPart{
		message.ReasoningContent{Thinking: "weighing options", StartedAt: startedAt},
	}
}

// assistantImageUpdate builds a streamed assistant image block.
func assistantImageUpdate(data []byte) acpsdk.SessionUpdate {
	return acpsdk.SessionUpdate{
		AgentMessageChunk: &acpsdk.SessionUpdateAgentMessageChunk{
			Content: acpsdk.ImageBlock(
				base64.StdEncoding.EncodeToString(data), "image/png",
			),
		},
	}
}

// lastAssistantSnapshot returns the current assistant message.
func lastAssistantSnapshot(t *testing.T, w *ACPWorkspace) message.Message {
	t.Helper()
	msgs := snapshotMessages(w, "sess")
	require.NotEmpty(t, msgs)
	return msgs[len(msgs)-1]
}

// reasoningOf returns the current assistant message's reasoning part.
func reasoningOf(t *testing.T, w *ACPWorkspace) message.ReasoningContent {
	t.Helper()
	msg := lastAssistantSnapshot(t, w)
	return msg.ReasoningContent()
}

// drainUpdatedReasoning returns the FinishedAt values of every updated
// assistant event emitted so far.
func drainUpdatedReasoning(w *ACPWorkspace) []int64 {
	var finished []int64
	for {
		select {
		case raw := <-w.events:
			event, ok := raw.(pubsub.Event[message.Message])
			if !ok || event.Type != pubsub.UpdatedEvent {
				continue
			}
			if event.Payload.Role != message.Assistant {
				continue
			}
			finished = append(finished, event.Payload.ReasoningContent().FinishedAt)
		default:
			return finished
		}
	}
}

// TestACPWorkspaceFinishesThinkingOnAnswerText covers the main path: the
// first non-reasoning text chunk stamps FinishedAt, the duration becomes
// stable, and more text chunks neither clear the stamp nor change it.
func TestACPWorkspaceFinishesThinkingOnAnswerText(t *testing.T) {
	t.Parallel()

	w := newMessageOrderWorkspace()
	startedAt := time.Now().Add(-5 * time.Second).Unix()
	seedThinking(t, w, startedAt)

	w.applyUpdate("sess", agentThoughtUpdate(" more"), true)
	require.Zero(t, reasoningOf(t, w).FinishedAt,
		"a thought block is still open while reasoning streams")

	w.applyUpdate("sess", agentTextUpdate("the answer"), true)
	msg := lastAssistantSnapshot(t, w)
	finishedAt := msg.ReasoningContent().FinishedAt
	require.NotZero(t, finishedAt, "answer text must close the thought block")

	want := time.Duration(finishedAt-startedAt) * time.Second
	require.Equal(t, want, msg.ThinkingDuration())
	require.GreaterOrEqual(t, msg.ThinkingDuration(), 5*time.Second,
		"the seeded five-second thought keeps at least its elapsed time")

	// More answer text, the same wall-clock second or not, must not reset
	// the stamp.
	w.applyUpdate("sess", agentTextUpdate(" continues"), true)
	later := lastAssistantSnapshot(t, w)
	require.Equal(t, finishedAt, later.ReasoningContent().FinishedAt,
		"later text chunks must not reset FinishedAt")
	require.Equal(t, want, later.ThinkingDuration())

	// The UI must have seen the stamp on an emitted update: without an
	// event the cached thought block keeps rendering the ticking footer.
	require.Contains(t, drainUpdatedReasoning(w), finishedAt)
}

// TestACPWorkspaceFinishesThinkingOnToolCall covers the tool path.
func TestACPWorkspaceFinishesThinkingOnToolCall(t *testing.T) {
	t.Parallel()

	w := newMessageOrderWorkspace()
	startedAt := time.Now().Add(-3 * time.Second).Unix()
	seedThinking(t, w, startedAt)

	w.applyUpdate("sess", toolCallStart("call-1"), true)

	msg := lastAssistantSnapshot(t, w)
	require.NotZero(t, msg.ReasoningContent().FinishedAt,
		"a tool call must close the thought block")
	require.GreaterOrEqual(t, msg.ThinkingDuration(), 3*time.Second)
	require.Contains(t, drainUpdatedReasoning(w), msg.ReasoningContent().FinishedAt)
}

// TestACPWorkspaceFinishesThinkingOnImage covers the image path.
func TestACPWorkspaceFinishesThinkingOnImage(t *testing.T) {
	t.Parallel()

	w := newMessageOrderWorkspace()
	startedAt := time.Now().Add(-2 * time.Second).Unix()
	seedThinking(t, w, startedAt)

	w.applyUpdate("sess", assistantImageUpdate([]byte("png")), true)

	msg := lastAssistantSnapshot(t, w)
	require.NotZero(t, msg.ReasoningContent().FinishedAt,
		"an assistant image must close the thought block")
	require.Len(t, msg.BinaryContent(), 1, "the image still lands on the message")
	require.GreaterOrEqual(t, msg.ThinkingDuration(), 2*time.Second)
}

// TestACPWorkspaceFinishReasoningIsIdempotent covers turn finish: a thought
// that never received answer content is closed by finishReasoning, and a
// second pass does not move the timestamp.
func TestACPWorkspaceFinishReasoningIsIdempotent(t *testing.T) {
	t.Parallel()

	w := newMessageOrderWorkspace()
	startedAt := time.Now().Add(-4 * time.Second).Unix()
	seedThinking(t, w, startedAt)

	w.finishReasoning("sess")
	first := reasoningOf(t, w).FinishedAt
	require.NotZero(t, first)

	w.finishReasoning("sess")
	require.Equal(t, first, reasoningOf(t, w).FinishedAt,
		"turn finish must be idempotent")

	events := drainUpdatedReasoning(w)
	require.NotEmpty(t, events, "turn finish must emit the updated message")
	require.Equal(t, first, events[len(events)-1])
}

// TestACPWorkspaceFinishReasoningSkipsFinishedThought ensures turn finish
// does not rewrite a block already closed by answer content.
func TestACPWorkspaceFinishReasoningSkipsFinishedThought(t *testing.T) {
	t.Parallel()

	w := newMessageOrderWorkspace()
	seedThinking(t, w, time.Now().Add(-5*time.Second).Unix())
	w.applyUpdate("sess", agentTextUpdate("answer"), true)

	before := reasoningOf(t, w).FinishedAt
	drainUpdatedReasoning(w)

	w.finishReasoning("sess")

	require.Equal(t, before, reasoningOf(t, w).FinishedAt)
	require.Empty(t, drainUpdatedReasoning(w),
		"a finished thought must not be re-emitted at turn finish")
}
