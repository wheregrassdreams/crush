package chat

import (
	"strings"
	"testing"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// imageClickItem builds an assistant item with one inline image and its
// optional thinking text.
func imageClickItem(t *testing.T, thinking string) *AssistantMessageItem {
	t.Helper()
	sty := styles.CharmtonePantera()
	parts := []message.ContentPart{}
	if thinking != "" {
		parts = append(parts, message.ReasoningContent{Thinking: thinking, StartedAt: 1, FinishedAt: 2})
	}
	parts = append(parts, message.BinaryContent{
		Path:     "red.png",
		MIMEType: "image/png",
		Data:     pngBytes(t),
	})
	item := NewAssistantMessageItem(&sty, &message.Message{
		ID:    "img-click",
		Role:  message.Assistant,
		Parts: parts,
	}).(*AssistantMessageItem)
	return item
}

// TestAssistantImageHitTest verifies the recorded region maps back to the
// image part and that cells outside it miss.
func TestAssistantImageHitTest(t *testing.T) {
	t.Parallel()

	item := imageClickItem(t, "")
	rendered := ansi.Strip(item.RawRender(80))
	require.Contains(t, rendered, "[image: image/png, 8x8]")
	require.Len(t, item.imageRegions, 1)

	region := item.imageRegions[0]
	require.Equal(t, 0, region.Line)
	require.GreaterOrEqual(t, region.Cols, 8)
	require.GreaterOrEqual(t, region.Rows, 1)

	index, ok := item.ImageAt(0, 0)
	require.True(t, ok)
	require.Equal(t, 0, index)

	_, ok = item.ImageAt(0, -1)
	require.False(t, ok, "above the image must not hit")
	_, ok = item.ImageAt(0, region.Rows)
	require.False(t, ok, "below the image must not hit")
	_, ok = item.ImageAt(region.Cols, 0)
	require.False(t, ok, "past the right edge must not hit")
}

// TestAssistantImageHitTestAfterThinking verifies the region line accounts
// for the sections rendered above the image.
func TestAssistantImageHitTestAfterThinking(t *testing.T) {
	t.Parallel()

	item := imageClickItem(t, "thinking about the image")
	lines := strings.Split(item.RawRender(80), "\n")
	require.Greater(t, len(lines), 1)
	require.Len(t, item.imageRegions, 1)

	region := item.imageRegions[0]
	require.Positive(t, region.Line, "the image is below the thinking block")
	require.Contains(t, ansi.Strip(lines[region.Line]), "[image:")
	_, ok := item.ImageAt(0, region.Line)
	require.True(t, ok)
	_, ok = item.ImageAt(0, region.Line-1)
	require.False(t, ok)
}

// TestAssistantPreviewImages verifies the overlay gets the payload and the
// known display name.
func TestAssistantPreviewImages(t *testing.T) {
	t.Parallel()

	item := imageClickItem(t, "")
	images := item.PreviewImages()
	require.Len(t, images, 1)
	require.Equal(t, "image/png", images[0].MIMEType)
	require.Equal(t, "red.png", images[0].Name)
	require.Equal(t, pngBytes(t), images[0].Data)

	// An agent image with no reported path has no display name.
	sty := styles.CharmtonePantera()
	anonymous := NewAssistantMessageItem(&sty, &message.Message{
		ID:    "anon",
		Role:  message.Assistant,
		Parts: []message.ContentPart{message.BinaryContent{MIMEType: "image/png", Data: pngBytes(t)}},
	}).(*AssistantMessageItem)
	require.Empty(t, anonymous.PreviewImages()[0].Name)
}

// TestAssistantImageHover verifies the hover target and tooltip content for
// one image.
func TestAssistantImageHover(t *testing.T) {
	t.Parallel()

	item := imageClickItem(t, "")
	require.True(t, item.SetImageHovered(0))
	require.False(t, item.SetImageHovered(0), "same index reports no change")
	require.True(t, item.SetImageHovered(-1))

	info := item.ImageHoverInfo(0)
	require.Equal(t, "Image #1", info.Title)
	require.Contains(t, info.Detail, "PNG")
	require.Contains(t, info.Detail, "8×8")
	require.Contains(t, info.Meta, "red.png")
	require.Empty(t, item.ImageHoverInfo(3).Title)
}

// TestUserMessageShowsImageThumbnail verifies the echoed user message draws
// the same attachment thumbnail as the composer, with a clickable region.
func TestUserMessageShowsImageThumbnail(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewUserMessageItem(&sty, &message.Message{
		ID:   "user-image",
		Role: message.User,
		Parts: []message.ContentPart{
			message.TextContent{Text: "what is this?"},
			message.BinaryContent{Path: "red.png", MIMEType: "image/png", Data: pngBytes(t)},
		},
	}, attachments.NewRenderer(sty.Attachments)).(*UserMessageItem)

	out := ansi.Strip(item.RawRender(80))
	require.Contains(t, out, "what is this?")
	require.Contains(t, out, "[image: image/png, 8x8]")
	require.Contains(t, out, "red.png")

	require.Len(t, item.imageRegions, 1)
	region := item.imageRegions[0]
	index, ok := item.ImageAt(region.Col, region.Line)
	require.True(t, ok)
	require.Equal(t, 0, index)

	images := item.PreviewImages()
	require.Len(t, images, 1)
	require.Equal(t, "red.png", images[0].Name)
	require.Equal(t, pngBytes(t), images[0].Data)
}
