package model

import (
	"testing"
	"time"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// TestToolCardRendersDSHContentResult covers the rendering half of the DSH
// tool_call_update fold: the text collected from content blocks must appear
// in the tool card instead of an empty successful card.
func TestToolCardRendersDSHContentResult(t *testing.T) {
	t.Parallel()

	u := newToolResultTestUI()
	msg := message.Message{
		ID:        "a1",
		SessionID: "s1",
		Role:      message.Assistant,
		Parts: []message.ContentPart{
			message.ToolCall{
				ID:          "tc1",
				Name:        "read_file",
				Input:       `{"path":"main.go"}`,
				Finished:    true,
				StartedAtMs: time.Now().Add(-time.Second).UnixMilli(),
			},
			message.ToolResult{
				ToolCallID:   "tc1",
				Name:         "read_file",
				Content:      "first line\n[Image: image/png]\nsecond line",
				FinishedAtMs: time.Now().UnixMilli(),
			},
		},
	}

	u.appendSessionMessage(message.Message{ID: "a1", SessionID: "s1", Role: message.Assistant})
	u.updateSessionMessage(msg)

	item := u.chat.MessageItem("tc1")
	require.NotNil(t, item)
	tool, ok := item.(chat.ToolMessageItem)
	require.True(t, ok)
	require.Equal(t, chat.ToolStatusSuccess, tool.Status())
	require.False(t, item.(chat.Animatable).Spinning())

	rendered := ansi.Strip(item.Render(120))
	require.Contains(t, rendered, "first line")
	require.Contains(t, rendered, "[Image: image/png]")
	require.Contains(t, rendered, "second line")
	require.NotContains(t, rendered, "Waiting for tool response")
}
