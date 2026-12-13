package attachments

import (
	"encoding/base64"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/message"
	fimage "github.com/charmbracelet/crush/internal/ui/image"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// testThumbPNG is the 8x8 red PNG fixture.
const testThumbPNG = "iVBORw0KGgoAAAANSUhEUgAAAAgAAAAICAIAAABLbSncAAAAEUlEQVR42mP4z8CAFTEMLQkAKP8/wc53yE8AAAAASUVORK5CYII="

func testThumbImage(t *testing.T) message.Attachment {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(testThumbPNG)
	require.NoError(t, err)
	return message.Attachment{
		FilePath: "/tmp/red.png",
		FileName: "red.png",
		MimeType: "image/png",
		Content:  data,
	}
}

// TestImageAttachmentFallbackMarker verifies an image attachment without
// graphics renders the textual marker above its caption, and that the
// thumbnail rectangle is still clickable.
func TestImageAttachmentFallbackMarker(t *testing.T) {
	t.Parallel()

	r := newTestRenderer()
	att := testThumbImage(t)
	out := ansi.Strip(r.Render([]message.Attachment{att}, false, false, 80))

	require.Contains(t, out, "[image: image/png, 8x8]")
	require.Contains(t, out, "red.png")
	require.Equal(t, 2, r.Height([]message.Attachment{att}, false, false, 80),
		"marker row plus caption")

	bounds := r.ImageBounds()
	require.Len(t, bounds, 1)
	removeIdx, imageIdx := r.HitTestAt(bounds[0].X0+1, bounds[0].Y0)
	require.Equal(t, -1, removeIdx)
	require.Equal(t, 0, imageIdx)
}

// TestImageAttachmentThumbnailSizing verifies graphics-enabled thumbnails
// use the shared sizing floor and are uploaded on the next frame.
func TestImageAttachmentThumbnailSizing(t *testing.T) {
	t.Parallel()

	r := newTestRenderer()
	r.SetImageSupport(&fimage.ImageSupport{
		Graphics: true,
		Encoding: fimage.EncodingBlocks,
		CellSize: fimage.CellSize{Width: 8, Height: 16},
	})
	att := testThumbImage(t)
	_ = r.Render([]message.Attachment{att}, false, false, 80)

	bounds := r.ImageBounds()
	require.Len(t, bounds, 1)
	cols := bounds[0].X1 - bounds[0].X0
	rows := bounds[0].Y1 - bounds[0].Y0
	require.GreaterOrEqual(t, cols, fimage.MinThumbnailCols)
	require.GreaterOrEqual(t, rows, fimage.MinThumbnailRows)
	require.LessOrEqual(t, cols, fimage.MaxThumbnailCols)
	require.LessOrEqual(t, rows, fimage.MaxThumbnailRows)

	// The first frame is the fallback; the upload is recorded for the UI.
	cmds := r.ImageCmds()
	require.Len(t, cmds, 1)

	// Transmit, then re-render: the marker is replaced by the raster.
	runCmd(t, cmds[0])
	require.True(t, fimage.HasTransmitted(fimage.ContentID(att.MimeType, att.Content), cols, rows))
	out := ansi.Strip(r.Render([]message.Attachment{att}, false, false, 80))
	require.NotContains(t, out, "[image: image/png, 8x8]")
}

// runCmd executes a command and any batch it expands into, so a test can
// drive the upload the runtime would run.
func runCmd(t *testing.T, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case nil:
	case tea.BatchMsg:
		for _, nested := range msg {
			runCmd(t, nested)
		}
	}
}

// TestImageAttachmentRemoveButton verifies the remove affordance survives on
// the caption row beneath a thumbnail.
func TestImageAttachmentRemoveButton(t *testing.T) {
	t.Parallel()

	r := newTestRenderer()
	att := testThumbImage(t)
	out := r.Render([]message.Attachment{att}, false, true, 80)
	require.NotEmpty(t, out)
	require.Len(t, r.bounds, 1)

	height := r.Height([]message.Attachment{att}, false, true, 80)
	require.Equal(t, height-1, r.bounds[0].y, "remove sits on the caption row")
	removeIdx, imageIdx := r.HitTestAt(r.bounds[0].startX, height-1)
	require.Equal(t, 0, removeIdx)
	require.Equal(t, -1, imageIdx)
}

// TestImageAttachmentWithoutContentStaysChip verifies an image attachment
// with no payload still renders its caption chip.
func TestImageAttachmentWithoutContentStaysChip(t *testing.T) {
	t.Parallel()

	r := newTestRenderer()
	att := message.Attachment{FileName: "red.png", MimeType: "image/png"}
	out := ansi.Strip(r.Render([]message.Attachment{att}, false, false, 80))
	require.Contains(t, out, "red.png")
	require.Empty(t, r.ImageBounds())
}
