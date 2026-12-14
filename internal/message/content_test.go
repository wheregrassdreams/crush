package message

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func makeTestAttachments(n int, contentSize int) []Attachment {
	attachments := make([]Attachment, n)
	content := []byte(strings.Repeat("x", contentSize))
	for i := range n {
		attachments[i] = Attachment{
			FilePath: fmt.Sprintf("/path/to/file%d.txt", i),
			MimeType: "text/plain",
			Content:  content,
		}
	}
	return attachments
}

func BenchmarkPromptWithTextAttachments(b *testing.B) {
	cases := []struct {
		name        string
		numFiles    int
		contentSize int
	}{
		{"1file_100bytes", 1, 100},
		{"5files_1KB", 5, 1024},
		{"10files_10KB", 10, 10 * 1024},
		{"20files_50KB", 20, 50 * 1024},
	}

	for _, tc := range cases {
		attachments := makeTestAttachments(tc.numFiles, tc.contentSize)
		prompt := "Process these files"

		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				_ = PromptWithTextAttachments(prompt, attachments)
			}
		})
	}
}

func TestResetStreamedContent(t *testing.T) {
	t.Parallel()

	msg := &Message{}
	msg.AddImageURL("https://example.com/img.png", "high")
	msg.AppendContent("partial answer")
	msg.AppendReasoningContent("thinking...")
	msg.AddToolCall(ToolCall{ID: "1", Name: "bash"})
	msg.AddToolResult(ToolResult{ToolCallID: "1", Content: "output"})
	msg.AddFinish(FinishReasonError, "boom", "stream died")

	msg.ResetStreamedContent()

	// Streamed parts are gone.
	require.Empty(t, msg.Content().Text, "text should be cleared")
	require.Empty(t, msg.ReasoningContent().Thinking, "reasoning should be cleared")
	require.Empty(t, msg.ToolCalls(), "tool calls should be cleared")
	require.Nil(t, msg.FinishPart(), "finish should be cleared")

	// Non-streamed parts survive.
	require.Len(t, msg.ImageURLContent(), 1, "image should survive")
	require.Len(t, msg.ToolResults(), 1, "tool results should survive")
}

func TestResetStreamedContentEmpty(t *testing.T) {
	t.Parallel()

	// Reset on an empty message is a no-op and must not panic.
	msg := &Message{}
	msg.ResetStreamedContent()
	require.Empty(t, msg.Parts)
}

func TestAppendContentKeepsContext(t *testing.T) {
	t.Parallel()

	msg := &Message{Parts: []ContentPart{TextContent{Text: "a", Hidden: true, Context: "ctx"}}}
	msg.AppendContent("b")
	require.Equal(t, TextContent{Text: "ab", Hidden: true, Context: "ctx"}, msg.Content())
}

func TestFinishThinkingIsIdempotentAndPreservesReasoning(t *testing.T) {
	t.Parallel()

	msg := &Message{Parts: []ContentPart{
		ReasoningContent{
			Thinking:         "considering",
			ThoughtSignature: "sig",
			ToolID:           "call-1",
			Signature:        "reasoning-sig",
			StartedAt:        100,
		},
	}}

	msg.FinishThinking()
	finished := msg.ReasoningContent()
	require.NotZero(t, finished.FinishedAt)
	require.Equal(t, "considering", finished.Thinking)
	require.Equal(t, "sig", finished.ThoughtSignature,
		"finishing must not drop the provider's thought signature")
	require.Equal(t, "call-1", finished.ToolID)
	require.Equal(t, "reasoning-sig", finished.Signature)

	msg.FinishThinking()
	require.Equal(t, finished.FinishedAt, msg.ReasoningContent().FinishedAt,
		"a second finish must not move the timestamp")
}

func TestThinkingDurationIsStableWithoutFinishedAt(t *testing.T) {
	t.Parallel()

	// Older persisted transcripts may have no FinishedAt. The duration
	// must still be a pure function of the message; a time.Now() fallback
	// would change every render and invalidate the thinking cache.
	msg := &Message{
		UpdatedAt: 110,
		Parts: []ContentPart{
			ReasoningContent{Thinking: "old thought", StartedAt: 100},
		},
	}

	first := msg.ThinkingDuration()
	require.Equal(t, 10*time.Second, first)
	require.Equal(t, first, msg.ThinkingDuration())
	require.Equal(t, time.Duration(0), (&Message{
		Parts: []ContentPart{ReasoningContent{Thinking: "live", StartedAt: 100}},
	}).ThinkingDuration(), "a live, unstamped thought has no fixed duration yet")
}
