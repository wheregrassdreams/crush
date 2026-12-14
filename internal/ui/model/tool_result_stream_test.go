package model

import (
	"testing"
	"time"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// newToolResultTestUI builds a chat UI with the workspace stub the
// streaming update path needs for config and working-directory lookups.
func newToolResultTestUI() *UI {
	u := newTestUI()
	u.com.Workspace = &prismWorkspace{}
	return u
}

// streamingToolCallTurn builds the assistant message as it arrives while
// streaming: the tool call is present from the first update, and the
// matching result is appended to the same message once it finishes.
func streamingToolCallTurn(result *message.ToolResult) message.Message {
	parts := []message.ContentPart{
		message.ToolCall{
			ID:          "tc1",
			Name:        "bash",
			Input:       `{"command":"echo hi"}`,
			Finished:    true,
			StartedAtMs: time.Now().Add(-5 * time.Second).UnixMilli(),
		},
	}
	if result != nil {
		parts = append(parts, *result)
	}
	return message.Message{
		ID:        "a1",
		SessionID: "s1",
		Role:      message.Assistant,
		Parts:     parts,
	}
}

// A tool card created by the streaming update path must stop waiting once
// the updated assistant message carries the matching tool result. Before
// the fix the incremental path only applied ToolCalls, so the card kept
// spinning forever and every finished tool left a ghost "Waiting for tool
// response" line.
func TestUpdateSessionMessage_AppliesStreamingToolResults(t *testing.T) {
	t.Parallel()

	u := newToolResultTestUI()
	u.appendSessionMessage(streamingToolCallTurn(nil))

	item := u.chat.MessageItem("tc1")
	require.NotNil(t, item, "the streamed tool call creates its card")
	require.Equal(t, 1, u.chat.Len(), "a tool-only turn renders just its card")

	tool, ok := item.(chat.ToolMessageItem)
	require.True(t, ok)
	require.Equal(t, chat.ToolStatusRunning, tool.Status())
	require.True(t, item.(chat.Animatable).Spinning(), "a call without a result keeps spinning")
	require.Contains(t, ansi.Strip(item.Render(100)), "Waiting for tool response")

	// The call finishes: the assistant message is updated with its result.
	u.updateSessionMessage(streamingToolCallTurn(&message.ToolResult{
		ToolCallID:   "tc1",
		Name:         "bash",
		Content:      "hi",
		FinishedAtMs: time.Now().UnixMilli(),
	}))

	updated := u.chat.MessageItem("tc1")
	require.NotNil(t, updated)
	require.True(t, item == updated, "the update must reuse the existing card")
	require.Equal(t, 1, u.chat.Len(), "the update must not create a second card")

	updatedTool, ok := updated.(chat.ToolMessageItem)
	require.True(t, ok)
	require.Equal(t, chat.ToolStatusSuccess, updatedTool.Status())
	require.False(t, updated.(chat.Animatable).Spinning(), "a finished tool stops spinning")

	rendered := ansi.Strip(updated.Render(100))
	require.NotContains(t, rendered, "Waiting for tool response", "the waiting line must be gone")
	require.Contains(t, rendered, "took=", "the recorded duration stays visible")
}

// A result that arrives before its call card exists must not panic. The
// next update that carries the call reconciles the two and creates the
// card already finished.
func TestUpdateSessionMessage_ToolResultBeforeCall(t *testing.T) {
	t.Parallel()

	u := newToolResultTestUI()
	result := message.ToolResult{
		ToolCallID:   "tc1",
		Name:         "bash",
		Content:      "hi",
		FinishedAtMs: time.Now().UnixMilli(),
	}

	require.NotPanics(t, func() {
		u.updateSessionMessage(message.Message{
			ID:        "a1",
			SessionID: "s1",
			Role:      message.Assistant,
			Parts:     []message.ContentPart{result},
		})
	})
	require.Nil(t, u.chat.MessageItem("tc1"), "a result alone must not create a card")
	require.Equal(t, 0, u.chat.Len())

	u.updateSessionMessage(streamingToolCallTurn(&result))

	item := u.chat.MessageItem("tc1")
	require.NotNil(t, item, "the next update reconciles the result with its call")
	require.Equal(t, chat.ToolStatusSuccess, item.(chat.ToolMessageItem).Status())
	require.False(t, item.(chat.Animatable).Spinning())
	require.NotContains(t, ansi.Strip(item.Render(100)), "Waiting for tool response")
}

// A rebuilt transcript must link a result carried on the assistant message
// itself, not only results stored as separate tool-role messages.
func TestSetSessionMessages_LinksInlineToolResults(t *testing.T) {
	t.Parallel()

	u := newToolResultTestUI()
	u.setSessionMessages([]message.Message{streamingToolCallTurn(&message.ToolResult{
		ToolCallID:   "tc1",
		Name:         "bash",
		Content:      "hi",
		FinishedAtMs: time.Now().UnixMilli(),
	})})

	item := u.chat.MessageItem("tc1")
	require.NotNil(t, item)
	require.Equal(t, chat.ToolStatusSuccess, item.(chat.ToolMessageItem).Status())
	require.False(t, item.(chat.Animatable).Spinning(), "a rebuilt finished tool must not spin")
	require.NotContains(t, ansi.Strip(item.Render(100)), "Waiting for tool response")
}
