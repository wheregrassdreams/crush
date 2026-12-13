package image

import (
	"bytes"
	"image"
	_ "image/jpeg" // register JPEG format for DecodeConfig.
	_ "image/png"  // register PNG format for DecodeConfig.
	"math"

	_ "golang.org/x/image/webp" // register WebP format for DecodeConfig.
)

// Sizing bounds shared by transcript thumbnails, composer attachments and
// the preview overlay. The minimum keeps a tiny image from collapsing to a
// single cell; the maximum keeps one image from crowding out the text
// around it.
const (
	// MinThumbnailCols is the narrowest box an image may be displayed in.
	MinThumbnailCols = 8
	// MinThumbnailRows is the shortest box an image may be displayed in.
	MinThumbnailRows = 3
	// MaxThumbnailCols is the widest default thumbnail box.
	MaxThumbnailCols = 40
	// MaxThumbnailRows is the tallest default thumbnail box.
	MaxThumbnailRows = 12
)

// DefaultCellSize approximates a terminal cell when the terminal did not
// report its pixel size. It only affects placeholder geometry, not the
// image data.
var DefaultCellSize = CellSize{Width: 8, Height: 16}

// ImageSupport is the terminal's live image capability set. The UI owns one
// instance and updates it as capability events arrive; renderers hold a
// pointer to it so a late Kitty graphics report still upgrades images that
// are already on screen.
type ImageSupport struct {
	// Graphics reports whether the terminal can show real images (Kitty or
	// Sixel). When false, images render as textual markers.
	Graphics bool
	// Encoding selects the on-screen encoding used for graphics.
	Encoding Encoding
	// CellSize is the terminal cell size in pixels, used to keep the
	// aspect ratio of the rendered image.
	CellSize CellSize
	// Tmux wraps Kitty payloads in tmux passthrough sequences.
	Tmux bool
}

// PixelSize decodes only the image header to recover its dimensions. It
// reports ok=false for undecodable data instead of panicking.
func PixelSize(data []byte) (width, height int, ok bool) {
	if len(data) == 0 {
		return 0, 0, false
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, false
	}
	return cfg.Width, cfg.Height, true
}

// FitCells computes a display box in terminal cells for an image of the
// given pixel size.
//
// The box is fitted to availableCols, its height follows from the image's
// aspect ratio and the terminal's cell geometry, and the result is clamped
// to at most (maxCols, maxRows). It is then raised to the shared thumbnail
// minimum so a tiny image never renders as a single cell; when the
// available width is below the minimum, availableCols wins.
//
// maxCols and maxRows are caller-supplied so the transcript, the composer
// and the full-screen preview can share the formula with different bounds.
func FitCells(pixelWidth, pixelHeight, availableCols, maxCols, maxRows int, cell CellSize) (cols, rows int) {
	if pixelWidth <= 0 || pixelHeight <= 0 || availableCols <= 0 {
		return 0, 0
	}
	if cell.Width <= 0 || cell.Height <= 0 {
		cell = DefaultCellSize
	}
	maxCols = max(1, min(maxCols, availableCols))
	maxRows = max(1, maxRows)

	// Start from the widest allowed box and derive the aspect-correct
	// height from the cell pixel geometry: cols*cellW is the rendered pixel
	// width, and scaling the image to it gives the rendered pixel height.
	cols = maxCols
	rows = int(math.Round(float64(cols*cell.Width) * float64(pixelHeight) /
		(float64(pixelWidth) * float64(cell.Height))))
	if rows > maxRows {
		// Tall image: cap the height and recover the width from the same
		// aspect ratio.
		rows = maxRows
		cols = int(math.Round(float64(pixelWidth) * float64(rows) * float64(cell.Height) /
			(float64(pixelHeight) * float64(cell.Width))))
	}

	minCols := min(MinThumbnailCols, maxCols)
	cols = max(minCols, min(cols, maxCols))
	rows = max(min(MinThumbnailRows, maxRows), min(rows, maxRows))
	return cols, rows
}
