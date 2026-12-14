package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// buildAnsweredThought returns an assistant message whose thought block is
// over: it carries answer text and the given reasoning timestamps.
func buildAnsweredThought(updatedAt, finishedAt int64) *message.Message {
	return &message.Message{
		ID:        "thought-timer",
		Role:      message.Assistant,
		UpdatedAt: updatedAt,
		Parts: []message.ContentPart{
			message.ReasoningContent{
				Thinking:   "Considering the request.",
				StartedAt:  testStartedAt,
				FinishedAt: finishedAt,
			},
			message.TextContent{Text: "Here is the answer."},
		},
	}
}

// TestFinishedThoughtDurationDoesNotChurn reproduces the hover/re-render
// regression: once the thought has ended, waiting on the wall clock and
// hovering the card must not change the thinking section's render or its
// cache key. The footer keeps saying "Thought for 5s".
func TestFinishedThoughtDurationDoesNotChurn(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	const width = 71

	cases := []struct {
		name string
		msg  *message.Message
	}{
		{
			name: "finished-at-stamped",
			msg:  buildAnsweredThought(testFinishedAt, testFinishedAt),
		},
		{
			// Persisted before FinishedAt existed: UpdatedAt is the
			// stable fallback, not time.Now().
			name: "legacy-without-finished-at",
			msg:  buildAnsweredThought(testFinishedAt, 0),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			item := NewAssistantMessageItem(&sty, tc.msg).(*AssistantMessageItem)

			_ = item.RawRender(width)
			first := snapshot(item)
			firstSrc, firstExtra := item.thinkingKey()
			require.Contains(t, ansi.Strip(first.thinking), "Thought for 5s")

			// Cross a wall-clock second: a time.Now() fallback would
			// turn 5s into 6s and re-render the whole block.
			time.Sleep(1050 * time.Millisecond)

			_ = item.RawRender(width)
			second := snapshot(item)
			secondSrc, secondExtra := item.thinkingKey()
			require.Equal(t, first.thinking, second.thinking,
				"the thinking section must not re-render as the clock advances")
			require.Equal(t, firstSrc, secondSrc)
			require.Equal(t, firstExtra, secondExtra,
				"the footer duration must stay in the cache key")
			require.Contains(t, ansi.Strip(second.thinking), "Thought for 5s")

			// Hovering only changes the accent prefix, never the
			// thinking section or its key.
			require.True(t, item.SetHovered(true))
			_ = item.RawRender(width)
			third := snapshot(item)
			thirdSrc, thirdExtra := item.thinkingKey()
			require.Equal(t, second.thinking, third.thinking,
				"hover must not repaint the thinking section")
			require.Equal(t, secondSrc, thirdSrc)
			require.Equal(t, secondExtra, thirdExtra)
			require.Contains(t, ansi.Strip(third.thinking), "Thought for 5s")
		})
	}
}

// TestStreamingThoughtStillUpdatesItsSection proves the fix did not
// freeze the block: a new thought chunk re-renders the thinking section only,
// and the stable-prefix cache keeps growing instead of being cleared.
func TestStreamingThoughtStillUpdatesItsSection(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	const width = 73

	build := func(thinking string) *message.Message {
		return &message.Message{
			ID:   "live-thought",
			Role: message.Assistant,
			Parts: []message.ContentPart{
				message.ReasoningContent{
					Thinking:   thinking,
					StartedAt:  testStartedAt,
					FinishedAt: testFinishedAt,
				},
				message.TextContent{Text: "Answer so far."},
			},
		}
	}

	item := NewAssistantMessageItem(&sty, build("Step 1\n\n")).(*AssistantMessageItem)
	_ = item.RawRender(width)
	contentAfterFirst := item.contentSec.out
	require.NotEmpty(t, contentAfterFirst)

	// Second chunk promotes a stable prefix.
	item.SetMessage(build("Step 1\n\nStep 2\n\n"))
	_ = item.RawRender(width)
	firstPrefix := item.streamingThinking.stablePrefixRender
	require.NotEmpty(t, firstPrefix, "a safe paragraph boundary should seed the prefix cache")
	require.Contains(t, ansi.Strip(item.thinkingSec.out), "Step 2")
	require.Equal(t, contentAfterFirst, item.contentSec.out,
		"growing the thought must not re-render the answer section")

	// Third chunk extends the prefix in place and repaints only the tail.
	item.SetMessage(build("Step 1\n\nStep 2\n\nStep 3"))
	_ = item.RawRender(width)
	secondPrefix := item.streamingThinking.stablePrefixRender
	require.True(t, strings.HasPrefix(secondPrefix, firstPrefix),
		"the stable prefix must be preserved, never cleared wholesale")
	require.NotEmpty(t, secondPrefix)
	require.Contains(t, ansi.Strip(item.thinkingSec.out), "Step 3",
		"the new tail must still be rendered")
	require.Equal(t, contentAfterFirst, item.contentSec.out)
}
