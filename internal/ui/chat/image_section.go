package chat

import (
	"bytes"
	"fmt"
	"hash/fnv"
	"image"
	_ "image/jpeg" // register JPEG format for image.Decode.
	_ "image/png"  // register PNG format for image.Decode.
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/charmbracelet/crush/internal/message"
	fimage "github.com/charmbracelet/crush/internal/ui/image"
	"github.com/charmbracelet/x/ansi"
	_ "golang.org/x/image/webp" // register WebP format for image.DecodeConfig.
)

// ImageSupport is the terminal's live image capability set. The UI owns one
// instance and updates it as capability events arrive; chat items hold a
// pointer to it so a late Kitty graphics report still upgrades images that
// are already in the transcript.
type ImageSupport = fimage.ImageSupport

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

// ImageHoverable is implemented by message items whose image thumbnails are
// interactive. The same region table serves pointer hover, the hover
// tooltip and the click hit-test, so image and tool-card hover share the
// chat's pointer plumbing instead of running a second pass.
type ImageHoverable interface {
	MessageItem
	// ImageAt returns the image part index at the given item-local
	// coordinates, where the origin is the item's raw render.
	ImageAt(x, y int) (index int, ok bool)
	// PreviewImages returns the message's images for the overlay.
	PreviewImages() []fimage.Preview
	// ImageHoverInfo returns the tooltip content for one image.
	ImageHoverInfo(index int) HoverInfo
	// SetImageHovered marks one image as hovered, or clears the hover when
	// index is negative. It reports whether the hover index changed.
	SetImageHovered(index int) bool
}

// ImagePreviewMsg asks the UI to open the preview overlay for one image of
// a message. It is emitted from the chat mouse handler.
type ImagePreviewMsg struct {
	ItemID string
	Index  int
}

// ImageRegion is the on-screen rectangle of one image inside a message's
// rendered output, in raw-render coordinates.
type ImageRegion struct {
	Index int
	Line  int
	Col   int
	Cols  int
	Rows  int
}

// imageLayout is the computed placement of one image part.
type imageLayout struct {
	part   message.BinaryContent
	id     string
	cols   int
	rows   int
	marker string
}

// previewName returns the display name of an image part, or "" when the
// agent did not report one.
func previewName(bc message.BinaryContent) string {
	if bc.Path == "" {
		return ""
	}
	return filepath.Base(bc.Path)
}

// previewImagesOf converts message parts into preview payloads.
func previewImagesOf(parts []message.BinaryContent) []fimage.Preview {
	images := make([]fimage.Preview, 0, len(parts))
	for _, part := range parts {
		images = append(images, fimage.Preview{
			MIMEType: part.MIMEType,
			Data:     part.Data,
			Name:     previewName(part),
		})
	}
	return images
}

// imageHoverInfo builds the shared hover tooltip for one image.
func imageHoverInfo(index int, images []fimage.Preview) HoverInfo {
	if index < 0 || index >= len(images) {
		return HoverInfo{}
	}
	image := images[index]
	meta := "Click to preview"
	if image.Name != "" {
		meta = image.Name + " · " + meta
	}
	return HoverInfo{
		Title:  fmt.Sprintf("Image #%d", index+1),
		Detail: fimage.Describe(image),
		Meta:   meta,
	}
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
		ids[i] = fimage.ContentID(part.MIMEType, part.Data)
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
	available := max(width, 1)
	layouts := make([]imageLayout, 0, len(parts))
	for i, part := range parts {
		layout := imageLayout{
			part:   part,
			id:     ids[i],
			marker: fimage.Marker(part.MIMEType, part.Data),
		}
		if w, h, ok := fimage.PixelSize(part.Data); ok {
			layout.cols, layout.rows = fimage.FitCells(
				w, h, available, fimage.MaxThumbnailCols, fimage.MaxThumbnailRows, a.imageCells(),
			)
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
		// The section-relative regions were recorded with the cached
		// render under the same key, so they are still valid.
		return a.imageSec.out
	}
	out, regions := a.renderImages(layouts)
	a.imageSectionRegions = regions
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
// otherwise. Multiple images are separated by a blank line. It also records
// each block's rectangle relative to the start of the section, for preview
// hit-testing.
func (a *AssistantMessageItem) renderImages(layouts []imageLayout) (string, []ImageRegion) {
	blocks := make([]string, 0, len(layouts))
	regions := make([]ImageRegion, 0, len(layouts))
	line := 0
	for i, layout := range layouts {
		if i > 0 {
			line++
		}
		block, cols, rows := a.renderImageBlock(layout)
		regions = append(regions, ImageRegion{
			Index: i,
			Line:  line,
			Col:   0,
			Cols:  cols,
			Rows:  rows,
		})
		blocks = append(blocks, block)
		line += rows
	}
	return strings.Join(blocks, "\n\n"), regions
}

// renderImageBlock renders one image and reports the cell rectangle it
// occupies. A block that is not yet transmitted, or that has no graphics
// support, is the textual marker and occupies a single line.
func (a *AssistantMessageItem) renderImageBlock(layout imageLayout) (block string, cols, rows int) {
	block = layout.marker
	cols = max(1, ansi.StringWidth(layout.marker))
	rows = 1
	if a.imagesEnabled() && layout.cols > 0 &&
		fimage.HasTransmitted(layout.id, layout.cols, layout.rows) {
		if rendered := a.imageSupport.Encoding.Render(layout.id, layout.cols, layout.rows); rendered != "" {
			block = rendered
			cols = layout.cols
			rows = max(1, countLines(block))
		}
	}
	return block, cols, rows
}

// setImageRegionOffset records the absolute line of each image inside the
// assembled message content. offset is the line the image section starts on,
// or -1 when the message has no images.
func (a *AssistantMessageItem) setImageRegionOffset(offset int) {
	a.imageRegions = a.imageRegions[:0]
	if offset < 0 {
		return
	}
	for _, region := range a.imageSectionRegions {
		region.Line += offset
		a.imageRegions = append(a.imageRegions, region)
	}
}

// ImageAt returns the image part index at the given raw-render coordinates,
// if one is there.
func (a *AssistantMessageItem) ImageAt(x, y int) (int, bool) {
	for _, region := range a.imageRegions {
		if y >= region.Line && y < region.Line+max(1, region.Rows) &&
			x >= region.Col && x < region.Col+region.Cols {
			return region.Index, true
		}
	}
	return 0, false
}

// PreviewImages returns the message's images for the preview overlay.
func (a *AssistantMessageItem) PreviewImages() []fimage.Preview {
	return previewImagesOf(a.message.BinaryContent())
}

// ImageHoverInfo implements [ImageHoverable].
func (a *AssistantMessageItem) ImageHoverInfo(index int) HoverInfo {
	return imageHoverInfo(index, a.PreviewImages())
}

// SetImageHovered implements [ImageHoverable].
func (a *AssistantMessageItem) SetImageHovered(index int) bool {
	if a.imageHover == index {
		return false
	}
	a.imageHover = index
	return true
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

// HasPendingImages reports whether the message has images that have not
// been laid out yet, so the UI can schedule one follow-up frame after the
// next render. Once an item has rendered, the normal ImageCmds flow owns the
// uploads and this turns false.
func (a *AssistantMessageItem) HasPendingImages() bool {
	return a.imageWidth == 0 && len(a.message.BinaryContent()) > 0
}

// ImageTransmitted drops the cached image render after an upload completes,
// so the next frame shows the real image instead of the fallback marker.
func (a *AssistantMessageItem) ImageTransmitted() {
	a.imageSec.reset()
	a.cachedMessageItem.clearCache()
	a.Bump()
}
