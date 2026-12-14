package model

import (
	"testing"
	"time"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// splitConclusionTurn models a streamed ACP turn after the projection split:
// assistant a1 carries the preamble and the tool activity, assistant a2
// carries the post-tool conclusion.
func splitConclusionTurn() (message.Message, message.Message) {
	first := message.Message{ID: "a1", SessionID: "s1", Role: message.Assistant}
	second := message.Message{
		ID:        "a2",
		SessionID: "s1",
		Role:      message.Assistant,
		Parts:     []message.ContentPart{message.TextContent{Text: "Conclusion"}},
	}
	return first, second
}

// streamAssistantTurn replays the chunk sequence the ACP workspace emits once
// the projection split exists: preamble, tool call, tool result, conclusion.
func streamAssistantTurn(u *UI) {
	first, second := splitConclusionTurn()

	// beginTurn creates the assistant message empty.
	u.appendSessionMessage(first)
	first.Parts = append(first.Parts, message.TextContent{Text: "I'll inspect"})
	u.updateSessionMessage(first)
	first.Parts = append(first.Parts, message.ToolCall{
		ID:          "tc1",
		Name:        "bash",
		Input:       `{"command":"ls"}`,
		Finished:    true,
		StartedAtMs: time.Now().Add(-time.Second).UnixMilli(),
	})
	u.updateSessionMessage(first)
	first.Parts = append(first.Parts, message.ToolResult{
		ToolCallID:   "tc1",
		Name:         "bash",
		Content:      "file",
		FinishedAtMs: time.Now().UnixMilli(),
	})
	u.updateSessionMessage(first)

	// The post-tool text arrives as a new assistant message.
	u.appendSessionMessage(second)
	u.updateSessionMessage(second)
}

// TestStreamedSplitConclusionRendersAfterToolCard is the UI half of the
// ordering fix: the model's conclusion item must come after the tool card,
// not above it.
func TestStreamedSplitConclusionRendersAfterToolCard(t *testing.T) {
	t.Parallel()

	u := newToolResultTestUI()
	streamAssistantTurn(u)

	require.Equal(t, 3, u.chat.Len(), "assistant, tool, assistant")
	require.Equal(t, "a1", u.chat.MessageItemAt(0).ID())
	require.Equal(t, "tc1", u.chat.MessageItemAt(1).ID(), "the tool card sits between the messages")
	require.Equal(t, "a2", u.chat.MessageItemAt(2).ID())

	// The first message keeps its preamble, the second its conclusion.
	require.Contains(t, ansi.Strip(u.chat.MessageItemAt(0).Render(100)), "I'll inspect")
	require.Contains(t, ansi.Strip(u.chat.MessageItemAt(2).Render(100)), "Conclusion")
}

// TestRebuiltSplitTranscriptKeepsOrderedConclusion covers session rebuilds:
// loading the same transcript from storage must produce the same item order,
// so reopening a session never moves the conclusion back above the tools.
func TestRebuiltSplitTranscriptKeepsOrderedConclusion(t *testing.T) {
	t.Parallel()

	u := newToolResultTestUI()
	first, second := splitConclusionTurn()
	first.Parts = []message.ContentPart{
		message.TextContent{Text: "I'll inspect"},
		message.ToolCall{
			ID:          "tc1",
			Name:        "bash",
			Input:       `{"command":"ls"}`,
			Finished:    true,
			StartedAtMs: time.Now().Add(-time.Second).UnixMilli(),
		},
		message.ToolResult{
			ToolCallID:   "tc1",
			Name:         "bash",
			Content:      "file",
			FinishedAtMs: time.Now().UnixMilli(),
		},
	}

	u.setSessionMessages([]message.Message{first, second})

	require.Equal(t, 3, u.chat.Len())
	require.Equal(t, "a1", u.chat.MessageItemAt(0).ID())
	require.Equal(t, "tc1", u.chat.MessageItemAt(1).ID())
	require.Equal(t, "a2", u.chat.MessageItemAt(2).ID())
}
