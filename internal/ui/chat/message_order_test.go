package chat

import (
	"testing"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/stretchr/testify/require"
)

// TestExtractMessageItemsSplitAssistantKeepsOrder pins the projection rule the
// ACP workspace relies on: an assistant item renders before the tool cards of
// its own message, so a post-tool conclusion must live in a later assistant
// message to appear below them.
func TestExtractMessageItemsSplitAssistantKeepsOrder(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	first := &message.Message{
		ID:   "a1",
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.TextContent{Text: "I'll inspect"},
			message.ToolCall{
				ID:       "call-1",
				Name:     "bash",
				Input:    `{"command":"ls"}`,
				Finished: true,
			},
			message.ToolResult{
				ToolCallID: "call-1",
				Name:       "bash",
				Content:    "file",
			},
		},
	}
	second := &message.Message{
		ID:   "a2",
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.TextContent{Text: "Conclusion"},
		},
	}

	items := ExtractMessageItems(&sty, first, nil, "/")
	items = append(items, ExtractMessageItems(&sty, second, nil, "/")...)

	require.Len(t, items, 3)
	require.Equal(t, "a1", items[0].ID(), "the preamble renders first")
	require.Equal(t, "call-1", items[1].ID(), "then the tool card")
	require.Equal(t, "a2", items[2].ID(), "the conclusion renders last")
}

// TestShouldRenderToolOnlyAssistantMessage keeps the tool-only case intact:
// the split creates assistant messages that may carry only tools, and those
// must not paint an empty body.
func TestShouldRenderToolOnlyAssistantMessage(t *testing.T) {
	t.Parallel()

	msg := &message.Message{
		ID:   "a1",
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.ToolCall{ID: "call-1", Name: "bash", Input: `{"command":"ls"}`},
		},
	}
	require.False(t, ShouldRenderAssistantMessage(msg))
}
