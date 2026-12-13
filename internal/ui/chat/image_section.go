package chat

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"image"
	_ "image/jpeg" // register JPEG format for image.DecodeConfig.
	_ "image/png"  // register PNG format for image.DecodeConfig.
	"io"
	"math"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/charmbracelet/crush/internal/message"
	fimage "github.com/charmbracelet/crush/internal/ui/image"
	_ "golang.org/x/image/webp" // register WebP format for image.DecodeConfig.
)

const (
	// maxImageCols caps how wide an inline image may grow, independent of
	// the message body width. Wider images are downscaled to keep the
	// transcript readable.
	maxImageCols = 80
	// maxImageRows caps how tall an inline image may grow so one tall
	// image cannot push the rest of the turn off screen.
	maxImageRows = 40

	// defaultCellWidthPx and defaultCellHeightPx approximate a terminal
	// cell when the terminal did not report its pixel size. They only
	// affect the placeholder geometry, not the image data.
	defaultCellWidthPx  = 8
	defaultCellHeightPx = 16
)

// ImageSupport is the terminal's live image capability set. The UI owns one
// instance and updates it as capability events arrive; chat items hold a
// pointer to it so a late Kitty graphics report still upgrades images that
// are already in the transcript.
type ImageSupport struct {
	// Graphics reports whether the terminal can show real images (Kitty or
	// Sixel). When false, items render a textual marker instead.
	Graphics bool
	// Encoding selects the on-screen encoding used for graphics.
	Encoding fimage.Encoding
	// CellSize is the terminal cell size in pixels, used to keep the
	// aspect ratio of the rendered image.
	CellSize fimage.CellSize
	// Tmux wraps Kitty payloads in tmux passthrough sequences.
	Tmux bool
}

// ItemOptions carries optional shared state into chat item constructors.
// The zero value renders images as textual markers.
type ItemOptions struct {
	// ImageSupport is the terminal's live image capabilities. Items keep
	// the pointer, so capability changes apply to existing items.
	ImageSupport *ImageSupport
}

// ImageTransmittedMsg reports that one item finished transmitting its images
// to the terminal. The UI forwards it to the item so the fallback or
// placeholder render is refreshed with the now-populated image cache.
type ImageTransmittedMsg struct {
	ItemID string
}

// ImageTransmitter is implemented by message items that render terminal
// images and therefore need the UI to run transmission commands.
type ImageTransmitter interface {
	// ImageCmds returns commands that upload not-yet-transmitted images.
	// width is the item width in terminal cells.
	ImageCmds(width int) []tea.Cmd
}

// imageLayout is the computed placement of one image part.
type imageLayout struct {
	part   message.BinaryContent
	id     string
	cols   int
	rows   int
	marker string
}

// imageContentID returns a content-addressed cache id for an image payload.
// The UI image cache is keyed by this id plus the cell geometry, so the same
// bytes at a different size are cached separately and distinct bytes never
// share a slot.
func imageContentID(bc message.BinaryContent) string {
	sum := sha256.New()
	_, _ = io.WriteString(sum, bc.MIMEType)
	_, _ = sum.Write([]byte{0})
	_, _ = sum.Write(bc.Data)
	return "acp-" + hex.EncodeToString(sum.Sum(nil)[:16])
}

// imagePixelSize decodes only the image header to recover its dimensions.
// It reports ok=false for undecodable data instead of panicking.
func imagePixelSize(data []byte) (width, height int, ok bool) {
	if len(data) == 0 {
		return 0, 0, false
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, false
	}
	return cfg.Width, cfg.Height, true
}

// imageMarker is the textual fallback shown when the terminal has no
// graphics support, and while a graphics transmission is still in flight.
func imageMarker(bc message.BinaryContent) string {
	mime := bc.MIMEType
	if mime == "" {
		mime = "unknown"
	}
	w, h, ok := imagePixelSize(bc.Data)
	if !ok {
		return fmt.Sprintf("[image: %s]", mime)
	}
	return fmt.Sprintf("[image: %s, %dx%d]", mime, w, h)
}

// imageCells fits an image into maxCols terminal cells, preserving its
// aspect ratio against the terminal's cell geometry. It always returns at
// least one cell in each direction.
func imageCells(imgW, imgH, maxCols int, cell fimage.CellSize) (cols, rows int) {
	if imgW <= 0 || imgH <= 0 {
		return 0, 0
	}
	cellW, cellH := cell.Width, cell.Height
	if cellW <= 0 || cellH <= 0 {
		cellW, cellH = defaultCellWidthPx, defaultCellHeightPx
	}
	cols = max(1, min(maxCols, imgW/cellW+1))
	// Scale the full pixel width to the chosen column count, then convert
	// the resulting pixel height back to rows.
	pixelWidth := cols * cellW
	pixelHeight := int(math.Round(float64(imgH) * float64(pixelWidth) / float64(imgW)))
	rows = max(1, min(maxImageRows, int(math.Round(float64(pixelHeight)/float64(cellH)))))
	return cols, rows
}

// imageIDs returns the content ids of the message's image parts, recomputing
// the (SHA-256) hash only when the set of parts changes. Streaming text does
// not touch images, so a steady state hashes nothing.
func (a *AssistantMessageItem) imageIDs(parts []message.BinaryContent) []string {
	if len(parts) == len(a.imageIDsCache) {
		same := true
		for i := range parts {
			if len(parts[i].Data) != a.imageLensCache[i] || parts[i].MIMEType != a.imageMimesCache[i] {
				same = false
				break
			}
		}
		if same {
			return a.imageIDsCache
		}
	}
	ids := make([]string, len(parts))
	lens := make([]int, len(parts))
	mimes := make([]string, len(parts))
	for i, part := range parts {
		ids[i] = imageContentID(part)
		lens[i] = len(part.Data)
		mimes[i] = part.MIMEType
	}
	a.imageIDsCache = ids
	a.imageLensCache = lens
	a.imageMimesCache = mimes
	return ids
}

// imageLayouts computes the placement and fallback text of every image part
// in the message.
func (a *AssistantMessageItem) imageLayouts(width int) []imageLayout {
	parts := a.message.BinaryContent()
	if len(parts) == 0 {
		return nil
	}
	ids := a.imageIDs(parts)
	maxCols := min(max(width, 1), maxImageCols)
	layouts := make([]imageLayout, 0, len(parts))
	for i, part := range parts {
		layout := imageLayout{
			part:   part,
			id:     ids[i],
			marker: imageMarker(part),
		}
		if w, h, ok := imagePixelSize(part.Data); ok {
			layout.cols, layout.rows = imageCells(w, h, maxCols, a.imageCells())
		}
		layouts = append(layouts, layout)
	}
	return layouts
}

// imageCells returns the terminal cell geometry in use for images.
func (a *AssistantMessageItem) imageCells() fimage.CellSize {
	if a.imageSupport == nil {
		return fimage.CellSize{}
	}
	return a.imageSupport.CellSize
}

// imagesEnabled reports whether the terminal can render real images.
func (a *AssistantMessageItem) imagesEnabled() bool {
	return a.imageSupport != nil && a.imageSupport.Graphics
}

// cachedImages returns the rendered image section for the message, using the
// per-section cache. The cache key folds the content ids, the placement and
// the transmission state, so a resize, a capability change or a completed
// upload re-renders the section while steady state is a cache hit.
func (a *AssistantMessageItem) cachedImages(width int) string {
	layouts := a.imageLayouts(width)
	if len(layouts) == 0 {
		return ""
	}
	// Record that the item has been laid out at least once; ImageCmds uses
	// this to avoid uploading images for items that were never rendered.
	a.imageWidth = width

	srcHash, extra := a.imageKeyForLayouts(layouts)
	if a.imageSec.hit(width, srcHash, extra) {
		return a.imageSec.out
	}
	out := a.renderImages(layouts)
	a.imageSec.store(width, srcHash, extra, out, 0)
	return out
}

// imageKey returns the image section's cache key for a message width. It is
// folded into the item's prefix-cache fingerprint so that an image arriving
// without any accompanying text still invalidates the rendered frame.
func (a *AssistantMessageItem) imageKey(width int) (uint64, uint64) {
	return a.imageKeyForLayouts(a.imageLayouts(width))
}

// imageKeyForLayouts folds the content ids, the cell placement and the
// upload state into a (source hash, extras) pair.
func (a *AssistantMessageItem) imageKeyForLayouts(layouts []imageLayout) (uint64, uint64) {
	if len(layouts) == 0 {
		return 0, 0
	}
	src := fnv.New64a()
	extra := uint64(0)
	if a.imagesEnabled() {
		extra |= 1
	}
	if a.imageSupport != nil && a.imageSupport.Encoding == fimage.EncodingKitty {
		extra |= 2
	}
	if a.imageSupport != nil && a.imageSupport.Tmux {
		extra |= 4
	}
	for _, layout := range layouts {
		fmt.Fprintf(src, "%s:%d:%d;", layout.id, layout.cols, layout.rows)
		transmitted := layout.cols > 0 && fimage.HasTransmitted(layout.id, layout.cols, layout.rows)
		extra *= 2
		if transmitted {
			extra++
		}
	}
	return src.Sum64(), extra
}

// renderImages draws the image section. Each image renders as terminal
// graphics when supported and already uploaded, and as a textual marker
// otherwise. Multiple images are separated by a blank line.
func (a *AssistantMessageItem) renderImages(layouts []imageLayout) string {
	blocks := make([]string, 0, len(layouts))
	for _, layout := range layouts {
		block := layout.marker
		if a.imagesEnabled() && layout.cols > 0 &&
			fimage.HasTransmitted(layout.id, layout.cols, layout.rows) {
			if rendered := a.imageSupport.Encoding.Render(layout.id, layout.cols, layout.rows); rendered != "" {
				block = rendered
			}
		}
		blocks = append(blocks, block)
	}
	return strings.Join(blocks, "\n\n")
}

// ImageCmds implements [ImageTransmitter]. It returns one command per image
// that has been laid out but not yet uploaded. Decoding and transmission run
// inside the command, never on the update loop.
func (a *AssistantMessageItem) ImageCmds(width int) []tea.Cmd {
	if !a.imagesEnabled() || a.imageWidth == 0 {
		return nil
	}
	layouts := a.imageLayouts(cappedMessageWidth(width))
	if len(layouts) == 0 {
		return nil
	}
	if a.imageTried == nil {
		a.imageTried = map[string]bool{}
	}
	var cmds []tea.Cmd
	for _, layout := range layouts {
		if layout.cols <= 0 || fimage.HasTransmitted(layout.id, layout.cols, layout.rows) {
			continue
		}
		key := fmt.Sprintf("%s-%dx%d", layout.id, layout.cols, layout.rows)
		if a.imageTried[key] {
			continue
		}
		a.imageTried[key] = true

		id, cols, rows := layout.id, layout.cols, layout.rows
		data := layout.part.Data
		itemID := a.message.ID
		encoding := a.imageSupport.Encoding
		cellSize := a.imageSupport.CellSize
		tmux := a.imageSupport.Tmux
		cmds = append(cmds, func() tea.Msg {
			img, _, err := image.Decode(bytes.NewReader(data))
			if err != nil {
				return nil
			}
			transmit := encoding.Transmit(id, img, cellSize, cols, rows, tmux)
			done := func() tea.Msg { return ImageTransmittedMsg{ItemID: itemID} }
			if transmit == nil {
				return done()
			}
			// Sequence guarantees the upload is encoded and written before
			// the item re-renders its placeholders.
			return tea.Sequence(transmit, done)()
		})
	}
	return cmds
}

// ImageTransmitted drops the cached image render after an upload completes,
// so the next frame shows the real image instead of the fallback marker.
func (a *AssistantMessageItem) ImageTransmitted() {
	a.imageSec.reset()
	a.cachedMessageItem.clearCache()
	a.Bump()
}
