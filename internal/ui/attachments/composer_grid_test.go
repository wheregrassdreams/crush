package attachments

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/crush/internal/message"
	fimage "github.com/charmbracelet/crush/internal/ui/image"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func testGridImage(t *testing.T, name string, width, height int) message.Attachment {
	t.Helper()
	// Reuse the valid 8x8 PNG fixture; pixel dimensions are only used for
	// aspect fitting, so tests that need another ratio rely on Fixture below
	// or just verify geometry.
	data, err := base64.StdEncoding.DecodeString(testThumbPNG)
	require.NoError(t, err)
	return message.Attachment{
		FilePath: "/tmp/" + name,
		FileName: name,
		MimeType: "image/png",
		Content:  data,
	}
}

func testGridImages(t *testing.T, count int) []message.Attachment {
	t.Helper()
	out := make([]message.Attachment, count)
	for i := range out {
		out[i] = testGridImage(t, fmt.Sprintf("img-%d.png", i), 8, 8)
	}
	return out
}

func newGraphicsRenderer() *Renderer {
	r := NewRenderer(newTestRenderer().styles)
	r.SetImageSupport(&fimage.ImageSupport{
		Graphics: true,
		Encoding: fimage.EncodingBlocks,
		CellSize: fimage.CellSize{Width: 8, Height: 16},
	})
	return r
}

func TestComposerImageGridHiddenWithoutGraphicsOrImages(t *testing.T) {
	t.Parallel()

	noGraphics := newTestRenderer()
	images := testGridImages(t, 2)
	require.Empty(t, noGraphics.RenderComposer(images, 80))
	require.Zero(t, noGraphics.ComposerHeight(images, 80))
	require.Empty(t, noGraphics.ImageBounds())

	r := newGraphicsRenderer()
	require.Empty(t, r.RenderComposer(nil, 80))
	require.Zero(t, r.ComposerHeight(nil, 80))
	require.Empty(t, r.RenderComposer(images, 0))
	require.Zero(t, r.ComposerHeight(images, 0))
	// Below one tile's width there is no useful grid.
	require.Empty(t, r.RenderComposer(images, ComposerImageTileCols-1))
	require.Zero(t, r.ComposerHeight(images, ComposerImageTileCols-1))
}

func TestComposerImageGridFixedTileGeometryAndGap(t *testing.T) {
	t.Parallel()

	r := newGraphicsRenderer()
	images := testGridImages(t, 3)
	out := r.RenderComposer(images, 80)
	require.NotEmpty(t, out)
	require.Equal(t, ComposerImageTileRows, r.ComposerHeight(images, 80))
	require.Equal(t, ComposerImageTileRows, strings.Count(ansi.Strip(out), "\n")+1)
	require.LessOrEqual(t, maxLineWidth(out), 80)

	bounds := r.ImageBounds()
	require.Len(t, bounds, 3)
	for i, b := range bounds {
		require.Equal(t, i, b.Index)
		require.Equal(t, i*(ComposerImageTileCols+ComposerImageTileGap), b.X0)
		require.Equal(t, b.X0+ComposerImageTileCols, b.X1)
		require.Equal(t, 0, b.Y0)
		require.Equal(t, ComposerImageTileRows, b.Y1)
	}
	// Exactly one blank column between adjacent tiles: no tile covers it.
	between := bounds[0].X1
	require.Equal(t, bounds[1].X0-1, between)
	require.Equal(t, -1, r.ComposerImageAt(between, 0))
	require.Equal(t, 0, r.ComposerImageAt(bounds[0].X0, 0))
	require.Equal(t, 0, r.ComposerImageAt(bounds[0].X1-1, ComposerImageTileRows-1))
	require.Equal(t, 1, r.ComposerImageAt(bounds[1].X0, 1))
	require.Equal(t, -1, r.ComposerImageAt(bounds[0].X0, ComposerImageTileRows))
}

func TestComposerImageGridOverflowFormula(t *testing.T) {
	t.Parallel()

	for _, width := range []int{6, 7, 9, 10, 12, 13, 14, 20, 40, 80} {
		for total := 1; total <= 25; total++ {
			r := newGraphicsRenderer()
			images := testGridImages(t, total)
			visible, hidden := r.composerStripLayout(images, width)
			wantVisible, wantHidden := expectedStripLayout(total, width)
			require.Equal(t, wantVisible, visible, "width=%d total=%d", width, total)
			require.Equal(t, wantHidden, hidden, "width=%d total=%d", width, total)

			out := r.RenderComposer(images, width)
			if visible == 0 {
				require.Empty(t, out)
				continue
			}
			require.Equal(t, visible, len(r.ImageBounds()))
			require.LessOrEqual(t, maxLineWidth(out), width)
			if hidden > 0 {
				require.Contains(t, ansi.Strip(out), fmt.Sprintf("+%d", hidden))
			}
		}
	}
}

func expectedStripLayout(total, width int) (visible, hidden int) {
	if total == 0 || width <= 0 {
		return 0, 0
	}
	step := ComposerImageTileCols + ComposerImageTileGap
	maxVisible := (width + ComposerImageTileGap) / step
	if maxVisible <= 0 {
		return 0, 0
	}
	visible = min(total, maxVisible)
	for visible > 0 {
		hidden = total - visible
		if hidden <= 0 {
			hidden = 0
			break
		}
		badge := 2 + len(fmt.Sprint(hidden))
		if visible*step+badge <= width {
			break
		}
		visible--
	}
	if visible <= 0 {
		return 0, 0
	}
	return visible, max(0, total-visible)
}

func maxLineWidth(s string) int {
	width := 0
	for _, line := range strings.Split(s, "\n") {
		width = max(width, ansi.StringWidth(line))
	}
	return width
}

func TestComposerImageGridUploadsFixedTile(t *testing.T) {
	t.Parallel()

	r := NewRenderer(newTestRenderer().styles)
	r.SetImageSupport(&fimage.ImageSupport{
		Graphics: true,
		Encoding: fimage.EncodingKitty,
		CellSize: fimage.CellSize{Width: 8, Height: 16},
	})
	images := testGridImages(t, 2)
	_ = r.RenderComposer(images, 80)

	cmds := r.ImageCmds()
	require.Len(t, cmds, 1, "identical image payloads share one content-addressed upload")
	for _, cmd := range cmds {
		runCmd(t, cmd)
	}
	out := ansi.Strip(r.RenderComposer(images, 80))
	require.NotContains(t, out, "[imag")
	require.Equal(t, 2, len(r.ImageBounds()))
	// The tile upload used the fixed tile's fitted inner geometry rather than
	// the old 40x12 transcript thumbnail.
	id := fimage.ContentID(images[0].MimeType, images[0].Content)
	cols, rows := fitComposerTile(8, 8, ComposerImageTileCols, ComposerImageTileRows, fimage.CellSize{Width: 8, Height: 16})
	require.True(t, fimage.HasTransmitted(id, cols, rows))
}

func TestComposerImageGridPreservesOrderAndClickIndex(t *testing.T) {
	t.Parallel()

	r := newGraphicsRenderer()
	images := testGridImages(t, 2)
	out := r.RenderComposer(images, 80)
	require.NotEmpty(t, out)
	require.Equal(t, 0, r.ComposerImageAt(0, 1))
	require.Equal(t, 1, r.ComposerImageAt(ComposerImageTileCols+ComposerImageTileGap, 1))
}

// fitComposerTile keeps the image's aspect ratio inside the fixed tile.
func TestFitComposerTile(t *testing.T) {
	t.Parallel()

	cell := fimage.CellSize{Width: 8, Height: 16}
	cols, rows := fitComposerTile(8, 8, ComposerImageTileCols, ComposerImageTileRows, cell)
	require.Equal(t, ComposerImageTileCols, cols)
	require.Equal(t, ComposerImageTileRows, rows, "square image fills the 6x3 square tile")

	cols, rows = fitComposerTile(1600, 400, ComposerImageTileCols, ComposerImageTileRows, cell)
	require.Equal(t, ComposerImageTileCols, cols)
	require.Equal(t, 1, rows)

	cols, rows = fitComposerTile(400, 1600, ComposerImageTileCols, ComposerImageTileRows, cell)
	require.Equal(t, 2, cols, "1:4 image at 3 rows is 1.5 cells wide, rounded to 2")
	require.Equal(t, ComposerImageTileRows, rows)
}
