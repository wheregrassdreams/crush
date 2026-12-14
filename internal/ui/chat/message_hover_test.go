package chat

import (
	"testing"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/stretchr/testify/require"
)

// TestMessageHoverHighlightsCards checks that user and assistant messages
// react to pointer hover with the same left accent the focused card uses,
// without reflowing the card or adding a tooltip.
func TestMessageHoverHighlightsCards(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	user := NewUserMessageItem(&sty, &message.Message{
		ID:    "user-1",
		Role:  message.User,
		Parts: []message.ContentPart{message.TextContent{Text: "hello there"}},
	}, nil)
	assistant := NewAssistantMessageItem(&sty, &message.Message{
		ID:    "assistant-1",
		Role:  message.Assistant,
		Parts: []message.ContentPart{message.TextContent{Text: "hello back"}},
	})

	for _, item := range []MessageItem{user, assistant} {
		hoverable, ok := item.(Hoverable)
		require.True(t, ok, "%T must be hoverable", item)

		before := item.Render(80)
		require.NotContains(t, before, "▌", "%T must not be accented before hover", item)

		require.True(t, hoverable.SetHovered(true))
		require.False(t, hoverable.SetHovered(true), "repeated hover must be a no-op")

		after := item.Render(80)
		require.Contains(t, after, "▌", "%T must draw the hover accent", item)
		require.Equal(t, lineCount(before), lineCount(after),
			"%T hover must not change the card height", item)
		require.Empty(t, hoverable.HoverInfo().Title,
			"%T uses the accent as its affordance, not a tooltip", item)

		require.True(t, hoverable.SetHovered(false))
		require.NotContains(t, item.Render(80), "▌", "%T must clear the accent", item)
	}
}

func lineCount(s string) int {
	n := 1
	for _, r := range s {
		if r == '\n' {
			n++
		}
	}
	return n
}

// TestMessageHoverAccentMatchesFocus asserts the hover and keyboard-focus
// accents are the same semantic style for every card type. A different
// hover color makes the pointer and keyboard paths look like different
// states.
func TestMessageHoverAccentMatchesFocus(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()

	require.Equal(t, sty.Messages.UserFocused.Render(), sty.Messages.UserHovered.Render(),
		"user card hover must match focus")
	require.Equal(t, sty.Messages.AssistantFocused.Render(), sty.Messages.AssistantHovered.Render(),
		"assistant card hover must match focus")
	require.Equal(t, sty.Messages.ToolCallFocused.Render(), sty.Messages.ToolCallHovered.Render(),
		"tool card hover must match focus")
	require.Equal(t, sty.Tool.NameNormal.Render("Bash"), sty.Tool.NameHovered.Render("Bash"),
		"tool name hover must not introduce a second accent")
}
