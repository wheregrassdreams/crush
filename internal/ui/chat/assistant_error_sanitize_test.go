package chat

import (
	"strings"
	"testing"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func TestAssistantErrorBannerSanitizesAndClamps(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	msg := &message.Message{
		ID:   "error-sanitize",
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.Finish{
				Reason:  message.FinishReasonError,
				Message: "failed\x1b[31m badly\x00 " + strings.Repeat("x", 200),
				Details: "line one\x1b[2J\nline two " + strings.Repeat("y", 200),
				Time:    testFinishTime,
			},
		},
	}
	item := NewAssistantMessageItem(&sty, msg).(*AssistantMessageItem)
	for _, width := range []int{60, 20, 5} {
		require.NotPanics(t, func() { _ = item.Render(width) })
	}
	out := ansi.Strip(item.Render(60))
	require.Contains(t, out, "ERROR")
	require.Contains(t, out, "failed badly")
	require.Contains(t, out, "line one")
	require.Contains(t, out, "line two")
	require.NotContains(t, out, "\x1b")
	require.NotContains(t, out, "\x00")
	for _, line := range strings.Split(out, "\n") {
		require.LessOrEqual(t, ansi.StringWidth(line), 60)
	}
}
