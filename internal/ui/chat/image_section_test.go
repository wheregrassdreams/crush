package chat

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	fimage "github.com/charmbracelet/crush/internal/ui/image"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// redSquarePNGBase64 is the 8x8 red PNG the mock agent emits.
const redSquarePNGBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAgAAAAICAIAAABLbSncAAAAEUlEQVR42mP4z8CAFTEMLQkAKP8/wc53yE8AAAAASUVORK5CYII="

// pngBytes decodes the embedded fixture.
func pngBytes(t *testing.T) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(redSquarePNGBase64)
	require.NoError(t, err)
	return data
}

// TestAssistantMessageImageFallbackMarker verifies an assistant message with
// an image renders the textual marker when the terminal has no graphics
// support, next to its text.
func TestAssistantMessageImageFallbackMarker(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	msg := &message.Message{
		ID:   "img-fallback",
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.TextContent{Text: "Here is the image."},
			message.BinaryContent{MIMEType: "image/png", Data: pngBytes(t)},
		},
	}
	item := NewAssistantMessageItem(&sty, msg).(*AssistantMessageItem)
	out := ansi.Strip(item.RawRender(80))

	require.Contains(t, out, "[image: image/png, 8x8]")
	require.Contains(t, out, "Here is the image.")
}

// TestAssistantMessageImagesMultiple verifies each image part gets its own
// marker block.
func TestAssistantMessageImagesMultiple(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	msg := &message.Message{
		ID:   "img-multi",
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.BinaryContent{MIMEType: "image/png", Data: pngBytes(t)},
			message.BinaryContent{MIMEType: "image/jpeg", Data: pngBytes(t)},
		},
	}
	item := NewAssistantMessageItem(&sty, msg).(*AssistantMessageItem)
	out := ansi.Strip(item.RawRender(80))

	require.Equal(t, 1, strings.Count(out, "[image: image/png, 8x8]"))
	require.Equal(t, 1, strings.Count(out, "[image: image/jpeg, 8x8]"))
}

// TestAssistantMessageImageUndecodable verifies garbage image data renders a
// marker without dimensions and never panics.
func TestAssistantMessageImageUndecodable(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	msg := &message.Message{
		ID:   "img-bad",
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.BinaryContent{MIMEType: "image/png", Data: []byte("not really a png")},
		},
	}
	item := NewAssistantMessageItem(&sty, msg).(*AssistantMessageItem)
	out := ansi.Strip(item.RawRender(80))

	require.Contains(t, out, "[image: image/png]")
	require.NotContains(t, out, "x0]")
}

// TestAssistantMessageImageFitsWidth verifies a wide image is fitted to the
// available width rather than overflowing the message.
func TestAssistantMessageImageFitsWidth(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 400, 40))
	for y := range 40 {
		for x := range 400 {
			img.Set(x, y, color.RGBA{R: 0xff, A: 0xff})
		}
	}
	require.NoError(t, png.Encode(&buf, img))

	support := &ImageSupport{Graphics: true}
	msg := &message.Message{
		ID:   "img-wide",
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.BinaryContent{MIMEType: "image/png", Data: buf.Bytes()},
		},
	}
	item := NewAssistantMessageItem(&sty, msg, ItemOptions{ImageSupport: support}).(*AssistantMessageItem)
	out := ansi.Strip(item.RawRender(50))

	// Nothing is transmitted yet, so the fallback marker is the safe
	// render; it must not exceed the message width.
	for _, line := range strings.Split(out, "\n") {
		require.LessOrEqual(t, ansi.StringWidth(line), cappedMessageWidth(50))
	}

	layouts := item.imageLayouts(cappedMessageWidth(50))
	require.Len(t, layouts, 1)
	require.LessOrEqual(t, layouts[0].cols, fimage.MaxThumbnailCols)
	require.GreaterOrEqual(t, layouts[0].rows, fimage.MinThumbnailRows)
}

// TestAssistantMessageImagesNoGraphicsNoCmds verifies a text-only terminal
// never schedules image uploads.
func TestAssistantMessageImagesNoGraphicsNoCmds(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	msg := &message.Message{
		ID:   "img-nocmds",
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.BinaryContent{MIMEType: "image/png", Data: pngBytes(t)},
		},
	}
	item := NewAssistantMessageItem(&sty, msg).(*AssistantMessageItem)
	_ = item.RawRender(80)
	require.Empty(t, item.ImageCmds(80))
}

// TestUserMessageRendersImageAttachmentChip verifies the composer echo shows
// an image attachment sent to the agent: the locally rendered user message
// carries a BinaryContent part whose filename is drawn as a chip.
func TestUserMessageRendersImageAttachmentChip(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	msg := &message.Message{
		ID:   "user-image",
		Role: message.User,
		Parts: []message.ContentPart{
			message.TextContent{Text: "what is this?"},
			message.BinaryContent{Path: "red.png", MIMEType: "image/png", Data: pngBytes(t)},
		},
	}
	item := NewUserMessageItem(&sty, msg, attachments.NewRenderer(sty.Attachments))
	out := ansi.Strip(item.RawRender(80))
	require.Contains(t, out, "red.png")
	require.Contains(t, out, "what is this?")
}

// TestAssistantMessageTinyImageLayout verifies an 8x8 image gets a usable
// thumbnail box instead of the single cell it used to occupy.
func TestAssistantMessageTinyImageLayout(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	msg := &message.Message{
		ID:   "img-tiny",
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.BinaryContent{MIMEType: "image/png", Data: pngBytes(t)},
		},
	}
	item := NewAssistantMessageItem(&sty, msg).(*AssistantMessageItem)
	layouts := item.imageLayouts(cappedMessageWidth(80))
	require.Len(t, layouts, 1)
	require.GreaterOrEqual(t, layouts[0].cols, fimage.MinThumbnailCols)
	require.GreaterOrEqual(t, layouts[0].rows, fimage.MinThumbnailRows)
	require.LessOrEqual(t, layouts[0].cols, fimage.MaxThumbnailCols)
	require.LessOrEqual(t, layouts[0].rows, fimage.MaxThumbnailRows)
}
