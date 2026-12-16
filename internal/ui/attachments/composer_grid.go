package attachments

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"math"
	"sort"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/message"
	fimage "github.com/charmbracelet/crush/internal/ui/image"
	"github.com/charmbracelet/x/ansi"
)

// Compact composer image strip geometry, modelled after Codex CLI's composer
// image grid: fixed 6x3 tiles laid out in one row with a single column gap.
const (
	// ComposerImageTileCols is the fixed tile width in terminal cells.
	ComposerImageTileCols = 6
	// ComposerImageTileRows is the fixed tile height in terminal rows.
	ComposerImageTileRows = 3
	// ComposerImageTileGap is the horizontal gap between tiles and before the
	// overflow badge.
	ComposerImageTileGap = 1
)

// RenderComposer renders the compact image preview strip for ordered image
// attachments. Without terminal graphics support, or when no useful tile
// fits, it returns "" so the composer shows inline tokens only.
func (r *Renderer) RenderComposer(images []message.Attachment, width int) string {
	r.images = r.images[:0]
	r.bounds = r.bounds[:0]
	r.chips = r.chips[:0]
	r.pending = r.pending[:0]
	r.renderedSig = imageSig(images)
	if !r.graphics() || width <= 0 || len(images) == 0 {
		return ""
	}
	visible, hidden := r.composerStripLayout(images, width)
	if visible <= 0 {
		return ""
	}

	rowParts := make([][]string, ComposerImageTileRows)
	for i := 0; i < visible; i++ {
		tile := r.composerTile(images[i])
		x0 := i * (ComposerImageTileCols + ComposerImageTileGap)
		r.images = append(r.images, ImageBounds{
			Index: i,
			X0:    x0,
			X1:    x0 + ComposerImageTileCols,
			Y0:    0,
			Y1:    ComposerImageTileRows,
		})
		for y := 0; y < ComposerImageTileRows; y++ {
			if i > 0 {
				rowParts[y] = append(rowParts[y], strings.Repeat(" ", ComposerImageTileGap))
			}
			rowParts[y] = append(rowParts[y], tile[y])
		}
	}

	if hidden > 0 {
		badge := fmt.Sprintf("+%d", hidden)
		badgeStyled := r.styles.More.Render(badge)
		badgeW := ansi.StringWidth(badge)
		mid := ComposerImageTileRows / 2
		for y := 0; y < ComposerImageTileRows; y++ {
			rowParts[y] = append(rowParts[y], strings.Repeat(" ", ComposerImageTileGap))
			if y == mid {
				rowParts[y] = append(rowParts[y], badgeStyled)
			} else {
				rowParts[y] = append(rowParts[y], strings.Repeat(" ", badgeW))
			}
		}
	}

	lines := make([]string, ComposerImageTileRows)
	for y := range lines {
		lines[y] = ansi.Truncate(strings.Join(rowParts[y], ""), width, "")
	}
	return strings.Join(lines, "\n")
}

// ComposerHeight reports the number of rows the compact image strip occupies
// at width: 3 when at least one tile is visible, 0 when the strip is hidden.
func (r *Renderer) ComposerHeight(images []message.Attachment, width int) int {
	if !r.graphics() || width <= 0 || len(images) == 0 {
		return 0
	}
	visible, _ := r.composerStripLayout(images, width)
	if visible <= 0 {
		return 0
	}
	return ComposerImageTileRows
}

// ComposerImageAt resolves the ordered image index whose full tile contains
// (x, y) in the last rendered strip, or -1.
func (r *Renderer) ComposerImageAt(x, y int) int {
	for _, b := range r.images {
		if x >= b.X0 && x < b.X1 && y >= b.Y0 && y < b.Y1 {
			return b.Index
		}
	}
	return -1
}

// composerStripLayout applies the Codex-style visible count formula:
// start from min((width+1)/(tileWidth+1), count), then shrink until the
// hidden count's "+N" badge (2+digits columns) fits after the visible tiles.
func (r *Renderer) composerStripLayout(images []message.Attachment, width int) (visible, hidden int) {
	total := len(images)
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
		badge := 2 + len(strconv.Itoa(hidden))
		if visible*step+badge <= width {
			break
		}
		visible--
	}
	if visible <= 0 {
		return 0, 0
	}
	hidden = max(0, total-visible)
	return visible, hidden
}

// composerTile renders one image into a fixed 6x3 tile. The image is scaled
// to fit within the tile preserving aspect ratio and centered with the tile
// background filling the letterbox.
func (r *Renderer) composerTile(att message.Attachment) []string {
	pw, ph, ok := fimage.PixelSize(att.Content)
	if !ok {
		return r.composerMarkerTile(att)
	}
	innerCols, innerRows := fitComposerTile(pw, ph, ComposerImageTileCols, ComposerImageTileRows, r.cellSize())
	var body string
	if r.support != nil && r.support.Encoding == fimage.EncodingKitty {
		// Kitty uses the shared upload path because its placeholders only
		// become an image after the terminal acknowledges the transmission.
		body = r.imageBody(att, innerCols, innerRows)
	} else {
		// Render the tiny tile directly for the blocks encoding: the shared
		// paintbrush path is expensive and racy at 6x3 cell dimensions.
		body = renderComposerBlocks(att.Content, innerCols, innerRows)
	}
	bodyLines := strings.Split(body, "\n")
	offsetX := (ComposerImageTileCols - innerCols) / 2
	offsetY := (ComposerImageTileRows - innerRows) / 2
	rows := make([]string, ComposerImageTileRows)
	for y := range rows {
		var sb strings.Builder
		sb.WriteString(r.composerTilePad(offsetX))
		if y >= offsetY && y < offsetY+innerRows {
			line := ""
			if idx := y - offsetY; idx < len(bodyLines) {
				line = bodyLines[idx]
			}
			line = ansi.Truncate(line, innerCols, "…")
			sb.WriteString(line)
			sb.WriteString(r.composerTilePad(innerCols - ansi.StringWidth(line)))
		} else {
			sb.WriteString(r.composerTilePad(innerCols))
		}
		sb.WriteString(r.composerTilePad(ComposerImageTileCols - offsetX - innerCols))
		rows[y] = sb.String()
	}
	return rows
}

// renderComposerBlocks renders an image as upper-half block cells with true
// color foreground/background, giving 2 vertical samples per row. It is a
// compact, allocation-light alternative to the shared paintbrush renderer
// for fixed 6x3 tiles.
func renderComposerBlocks(data []byte, cols, rows int) string {
	if cols <= 0 || rows <= 0 {
		return ""
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return ""
	}
	bounds := img.Bounds()
	bw, bh := bounds.Dx(), bounds.Dy()
	if bw <= 0 || bh <= 0 {
		return ""
	}
	lines := make([]string, rows)
	for y := 0; y < rows; y++ {
		var sb strings.Builder
		topBand0 := (2 * y * bh) / (2 * rows)
		topBand1 := (2*y + 1) * bh / (2 * rows)
		bottomBand0 := (2*y + 1) * bh / (2 * rows)
		bottomBand1 := (2*y + 2) * bh / (2 * rows)
		for x := 0; x < cols; x++ {
			x0 := x * bw / cols
			x1 := (x + 1) * bw / cols
			top := sampleComposerColor(img, bounds, x0, topBand0, x1, topBand1)
			bottom := sampleComposerColor(img, bounds, x0, bottomBand0, x1, bottomBand1)
			cellStyle := lipgloss.NewStyle().Foreground(top).Background(bottom).SetString("▀")
			sb.WriteString(cellStyle.String())
		}
		lines[y] = sb.String()
	}
	return strings.Join(lines, "\n")
}

// sampleComposerColor averages a small sample of pixels in the pixel box
// clamped to bounds.
func sampleComposerColor(img image.Image, bounds image.Rectangle, x0, y0, x1, y1 int) color.Color {
	x0 = max(bounds.Min.X, min(x0, bounds.Max.X-1))
	x1 = max(x0+1, min(x1, bounds.Max.X))
	y0 = max(bounds.Min.Y, min(y0, bounds.Max.Y-1))
	y1 = max(y0+1, min(y1, bounds.Max.Y))
	var r, g, b, a, n uint64
	for sy := 0; sy < 2; sy++ {
		for sx := 0; sx < 2; sx++ {
			px := x0 + (x1-x0)*(2*sx+1)/4
			py := y0 + (y1-y0)*(2*sy+1)/4
			c := color.NRGBAModel.Convert(img.At(px, py)).(color.NRGBA)
			r += uint64(c.R)
			g += uint64(c.G)
			b += uint64(c.B)
			a += uint64(c.A)
			n++
		}
	}
	if n == 0 {
		return color.RGBA{}
	}
	return color.RGBA{R: uint8(r / n), G: uint8(g / n), B: uint8(b / n), A: uint8(a / n)}
}

// composerMarkerTile renders a textual placeholder in the fixed tile when the
// payload cannot be decoded. It records no upload.
func (r *Renderer) composerMarkerTile(att message.Attachment) []string {
	rows := make([]string, ComposerImageTileRows)
	marker := ansi.Truncate(fimage.Marker(att.MimeType, att.Content), ComposerImageTileCols, "…")
	mid := ComposerImageTileRows / 2
	for y := range rows {
		if y == mid {
			markerW := ansi.StringWidth(marker)
			rows[y] = r.composerTilePad((ComposerImageTileCols-markerW)/2) + marker +
				r.composerTilePad(ComposerImageTileCols-(ComposerImageTileCols-markerW)/2-markerW)
			continue
		}
		rows[y] = r.composerTilePad(ComposerImageTileCols)
	}
	return rows
}

// composerTilePad returns n cells of the tile background.
func (r *Renderer) composerTilePad(n int) string {
	if n <= 0 {
		return ""
	}
	return r.styles.Tile.Render(strings.Repeat(" ", n))
}

// fitComposerTile fits an image's aspect ratio inside a fixed maxCols x
// maxRows tile without the shared transcript thumbnail minimums, keeping the
// result at least 1x1.
func fitComposerTile(pixelWidth, pixelHeight, maxCols, maxRows int, cell fimage.CellSize) (cols, rows int) {
	if pixelWidth <= 0 || pixelHeight <= 0 || maxCols <= 0 || maxRows <= 0 {
		return 0, 0
	}
	if cell.Width <= 0 || cell.Height <= 0 {
		cell = fimage.DefaultCellSize
	}
	cols = maxCols
	rows = int(math.Round(float64(cols*cell.Width) * float64(pixelHeight) /
		(float64(pixelWidth) * float64(cell.Height))))
	if rows < 1 {
		rows = 1
	}
	if rows > maxRows {
		rows = maxRows
		cols = int(math.Round(float64(pixelWidth) * float64(rows) * float64(cell.Height) /
			(float64(pixelHeight) * float64(cell.Width))))
		cols = max(1, min(cols, maxCols))
	}
	return cols, rows
}

// imageSig is a cheap change detector for the image subset of a list. It
// only hashes lengths and media types; the renderer just needs to know when
// a new frame must run, not identify the bytes.
func imageSig(attachments []message.Attachment) string {
	var keys []string
	for _, att := range attachments {
		if !att.IsImage() || len(att.Content) == 0 {
			continue
		}
		keys = append(keys, fmt.Sprintf("%s:%d", att.MimeType, len(att.Content)))
	}
	// Order-independent: composer tiles render in token order while the
	// staged list keeps insertion order, and both describe the same images.
	sort.Strings(keys)
	return strings.Join(keys, ";")
}
