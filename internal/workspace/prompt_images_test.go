package workspace

import (
	"testing"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/stretchr/testify/require"
)

func TestBuildPromptPayloadReplacesInlineImageTokensWithPaths(t *testing.T) {
	t.Parallel()

	att1 := message.Attachment{FilePath: "/tmp/a.png", FileName: "a.png", MimeType: "image/png", Content: []byte("a")}
	att2 := message.Attachment{FilePath: "/tmp/b.png", FileName: "b.png", MimeType: "image/png", Content: []byte("b")}
	payload := buildPromptPayload("first [Image #1] then [Image #2]", []message.Attachment{att1, att2}, Strategy{Kind: StrategyPromptImagePaths})
	require.Equal(t, "first @/tmp/a.png then @/tmp/b.png", payload.Text)
	require.Equal(t, 2, payload.ImageFallbacks)
	require.Zero(t, payload.ImageUnsent)
	require.Len(t, payload.Blocks, 1)
	require.Len(t, payload.Parts, 1, "path fallback sends no image part")
}

func TestBuildPromptPayloadAppendsRemainingImagePathsWhenFewerTokens(t *testing.T) {
	t.Parallel()

	att1 := message.Attachment{FilePath: "/tmp/a.png", FileName: "a.png", MimeType: "image/png", Content: []byte("a")}
	att2 := message.Attachment{FilePath: "/tmp/b.png", FileName: "b.png", MimeType: "image/png", Content: []byte("b")}
	payload := buildPromptPayload("only [Image #1]", []message.Attachment{att1, att2}, Strategy{Kind: StrategyPromptImagePaths})
	require.Equal(t, "only @/tmp/a.png\n\n@/tmp/b.png", payload.Text)
	require.Equal(t, 2, payload.ImageFallbacks)
}

func TestBuildPromptPayloadReportsUnsentImageWithoutPath(t *testing.T) {
	t.Parallel()

	att := message.Attachment{FileName: "paste.png", MimeType: "image/png", Content: []byte("image")}
	payload := buildPromptPayload("see [Image #1]", []message.Attachment{att}, Strategy{Kind: StrategyPromptImagePaths})
	require.Equal(t, "see [image not sent]", payload.Text)
	require.Zero(t, payload.ImageFallbacks)
	require.Equal(t, 1, payload.ImageUnsent)
}

func TestBuildPromptPayloadLeavesTokensForImageCapableAgent(t *testing.T) {
	t.Parallel()

	att := message.Attachment{FilePath: "/tmp/a.png", FileName: "a.png", MimeType: "image/png", Content: []byte("a")}
	payload := buildPromptPayload("compare [Image #1]", []message.Attachment{att}, Strategy{Kind: StrategyPromptImages})
	require.Equal(t, "compare [Image #1]", payload.Text)
	require.Len(t, payload.Blocks, 2)
	require.NotNil(t, payload.Blocks[1].Image)
	require.Len(t, payload.Parts, 2)
}

func TestQueueContentFromPromptReplacesImageTokensOnPathFallback(t *testing.T) {
	t.Parallel()

	att1 := message.Attachment{FilePath: "/tmp/a.png", FileName: "a.png", MimeType: "image/png", Content: []byte("a")}
	att2 := message.Attachment{FilePath: "/tmp/b.png", FileName: "b.png", MimeType: "image/png", Content: []byte("b")}
	parts := queueContentFromPrompt("first [Image #2] then [Image #1]", []message.Attachment{att1, att2}, false)
	require.Len(t, parts, 1)
	require.Equal(t, "text", parts[0].Type)
	require.Equal(t, "first @/tmp/a.png then @/tmp/b.png", parts[0].Text)
}
