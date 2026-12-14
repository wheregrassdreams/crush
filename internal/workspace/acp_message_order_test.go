package workspace

import (
	"context"
	"encoding/json"
	"testing"

	tea "charm.land/bubbletea/v2"
	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/pubsub"
)

// newMessageOrderWorkspace returns a bare workspace whose transcript already
// holds the empty assistant message beginTurn creates for a live turn. The
// event channel is large enough for a short streamed turn.
func newMessageOrderWorkspace() *ACPWorkspace {
	return &ACPWorkspace{
		messages: map[string][]message.Message{
			"sess": {{
				ID:        "assistant",
				Role:      message.Assistant,
				SessionID: "sess",
			}},
		},
		replay: map[string]bool{},
		events: make(chan tea.Msg, 64),
	}
}

// agentTextUpdate builds a streamed assistant text chunk.
func agentTextUpdate(text string) acpsdk.SessionUpdate {
	return acpsdk.SessionUpdate{
		AgentMessageChunk: &acpsdk.SessionUpdateAgentMessageChunk{
			Content: acpsdk.TextBlock(text),
		},
	}
}

// agentThoughtUpdate builds a streamed reasoning chunk.
func agentThoughtUpdate(text string) acpsdk.SessionUpdate {
	return acpsdk.SessionUpdate{
		AgentThoughtChunk: &acpsdk.SessionUpdateAgentThoughtChunk{
			Content: acpsdk.TextBlock(text),
		},
	}
}

// toolCallUpdate builds the start of tool call id.
func toolCallStart(id string) acpsdk.SessionUpdate {
	return acpsdk.SessionUpdate{
		ToolCall: &acpsdk.SessionUpdateToolCall{
			ToolCallId: acpsdk.ToolCallId(id),
			Title:      "Bash",
			RawInput:   json.RawMessage(`{"command":"ls"}`),
		},
	}
}

// toolCallFinish builds the result of tool call id.
func toolCallFinish(id string) acpsdk.SessionUpdate {
	return acpsdk.SessionUpdate{
		ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
			ToolCallId: acpsdk.ToolCallId(id),
			RawOutput:  acpsdk.PatchSet(json.RawMessage(`"file"`)),
		},
	}
}

// snapshotMessages copies the transcript so assertions run without the lock.
func snapshotMessages(w *ACPWorkspace, sessionID string) []message.Message {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]message.Message(nil), w.messages[sessionID]...)
}

// TestACPWorkspaceSplitsConclusionAfterToolActivity covers the transcript
// shape that fixes the ordering bug: the preamble stays with the tool call,
// and the model's post-tool conclusion is a new assistant message. Because
// the projection renders an assistant item before its own tool cards, keeping
// both texts in one message put the conclusion above the tools.
func TestACPWorkspaceSplitsConclusionAfterToolActivity(t *testing.T) {
	t.Parallel()

	w := newMessageOrderWorkspace()
	w.applyUpdate("sess", agentTextUpdate("I'll inspect"), true)
	w.applyUpdate("sess", toolCallStart("call-1"), true)
	w.applyUpdate("sess", toolCallFinish("call-1"), true)
	w.applyUpdate("sess", agentTextUpdate("Conclusion"), true)

	msgs := snapshotMessages(w, "sess")
	require.Len(t, msgs, 2, "the conclusion must be split off the tool-bearing message")

	first, second := msgs[0], msgs[1]
	require.Equal(t, "I'll inspect", first.Content().Text)
	require.Len(t, first.ToolCalls(), 1, "the tool call stays with the preamble")
	require.Equal(t, "call-1", first.ToolCalls()[0].ID)
	require.Len(t, first.ToolResults(), 1, "the result lands on the message with the call")
	require.Equal(t, "Conclusion", second.Content().Text)
	require.Empty(t, second.ToolCalls(), "the conclusion message carries no tools")
	require.Empty(t, second.ToolResults(), "a late result must not land on the conclusion")

	// The UI only appends an item for a message it has not seen: the new
	// assistant message must be announced, or its streamed text would be
	// dropped by updateSessionMessage.
	var created []message.Message
	for {
		select {
		case raw := <-w.events:
			event, ok := raw.(pubsub.Event[message.Message])
			if ok && event.Type == pubsub.CreatedEvent {
				created = append(created, event.Payload)
			}
		default:
			require.Len(t, created, 1, "exactly the split message is created mid-turn")
			require.Equal(t, second.ID, created[0].ID)
			require.Equal(t, "Conclusion", created[0].Content().Text)
			return
		}
	}
}

// TestACPWorkspaceConclusionKeepsLateToolResultOnOwningMessage covers agents
// that report a tool result after starting the next text block: the result
// must attach to the message that made the call, never to the conclusion.
func TestACPWorkspaceConclusionKeepsLateToolResultOnOwningMessage(t *testing.T) {
	t.Parallel()

	w := newMessageOrderWorkspace()
	w.applyUpdate("sess", agentTextUpdate("I'll inspect"), true)
	w.applyUpdate("sess", toolCallStart("call-1"), true)
	// The conclusion starts before the tool result is reported.
	w.applyUpdate("sess", agentTextUpdate("Conclusion"), true)
	w.applyUpdate("sess", toolCallFinish("call-1"), true)

	msgs := snapshotMessages(w, "sess")
	require.Len(t, msgs, 2)

	require.Len(t, msgs[0].ToolResults(), 1, "the late result belongs to the message with the call")
	require.Equal(t, "call-1", msgs[0].ToolResults()[0].ToolCallID)
	require.Empty(t, msgs[1].ToolResults())
	require.Equal(t, "Conclusion", msgs[1].Content().Text)
}

// TestACPWorkspaceReasoningAfterToolsStartsNewMessage keeps reasoning placed
// chronologically: thinking streamed after a tool finishes belongs below the
// tool cards, together with the follow-up text.
func TestACPWorkspaceReasoningAfterToolsStartsNewMessage(t *testing.T) {
	t.Parallel()

	w := newMessageOrderWorkspace()
	w.applyUpdate("sess", agentTextUpdate("I'll inspect"), true)
	w.applyUpdate("sess", toolCallStart("call-1"), true)
	w.applyUpdate("sess", toolCallFinish("call-1"), true)
	w.applyUpdate("sess", agentThoughtUpdate("Now I know"), true)
	w.applyUpdate("sess", agentTextUpdate("Conclusion"), true)

	msgs := snapshotMessages(w, "sess")
	require.Len(t, msgs, 2)
	require.Equal(t, "I'll inspect", msgs[0].Content().Text)
	require.Equal(t, "Now I know", msgs[1].ReasoningContent().Thinking)
	require.Equal(t, "Conclusion", msgs[1].Content().Text,
		"the follow-up text joins the reasoning message")
}

// TestACPWorkspaceLoadReplaySplitsConclusion proves a replayed transcript is
// rebuilt with the same message order as the live stream, so reopening a
// session does not move the conclusion back above the tool cards.
func TestACPWorkspaceLoadReplaySplitsConclusion(t *testing.T) {
	t.Parallel()

	io := &fakeSessionIO{loadUpdates: []acpsdk.SessionUpdate{
		{UserMessageChunk: &acpsdk.SessionUpdateUserMessageChunk{
			Content: acpsdk.TextBlock("inspect the repo"),
		}},
		agentTextUpdate("I'll inspect"),
		toolCallStart("call-1"),
		toolCallFinish("call-1"),
		agentTextUpdate("Conclusion"),
	}}
	w, _ := newHistoryTestWorkspace(t, Capabilities{LoadSession: true}, io)

	msgs, err := w.ListMessages(context.Background(), "sess")
	require.NoError(t, err)
	require.Len(t, msgs, 3, "user, preamble+tool, conclusion")

	require.Equal(t, message.User, msgs[0].Role)
	require.Equal(t, "inspect the repo", msgs[0].Content().Text)
	require.Equal(t, "I'll inspect", msgs[1].Content().Text)
	require.Len(t, msgs[1].ToolCalls(), 1)
	require.Len(t, msgs[1].ToolResults(), 1)
	require.Equal(t, "Conclusion", msgs[2].Content().Text)
	require.Empty(t, msgs[2].ToolCalls())
	require.Empty(t, msgs[2].ToolResults())
}
