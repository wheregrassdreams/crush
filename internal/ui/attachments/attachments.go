package attachments

import (
	"bytes"
	"fmt"
	"image"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/message"
	fimage "github.com/charmbracelet/crush/internal/ui/image"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
)

const maxFilename = 15

// minFilename is the narrowest a filename may be trimmed to in order to
// keep the "N more…" hint alongside it. Below this the name is mostly
// ellipsis and identifies nothing, so the hint gives way to the name.
const minFilename = 5

// attachmentGap is the horizontal space between two attachment blocks.
const attachmentGap = 1

// ImageTransmittedMsg reports that a composer or echoed-message thumbnail
// finished uploading to the terminal.
type ImageTransmittedMsg struct {
	ID string
}

type Keymap struct {
	DeleteMode,
	DeleteAll,
	Prev,
	Next,
	Preview,
	Remove,
	Escape key.Binding
}

func New(renderer *Renderer, keyMap Keymap) *Attachments {
	return &Attachments{
		keyMap:         keyMap,
		renderer:       renderer,
		focused:        -1,
		previewRequest: -1,
	}
}

type Attachments struct {
	renderer *Renderer
	keyMap   Keymap
	list     []message.Attachment
	nextID   uint64
	deleting bool
	// focused is the attachment index selected in attachment navigation
	// mode, or -1 when none is selected.
	focused int
	// previewRequest is an image index requested by the keyboard for the UI
	// to open in the shared preview overlay, or -1 when none is pending.
	previewRequest int
}

func (m *Attachments) List() []message.Attachment { return m.list }

// Add stages an attachment and returns its index and composer-local staging
// ID. Existing non-zero staging IDs are preserved (for example when a failed
// steer restores a draft); fresh attachments get the next unique ID.
func (m *Attachments) Add(att message.Attachment) (int, uint64) {
	if att.StagingID == 0 {
		m.nextID++
		att.StagingID = m.nextID
	} else if att.StagingID > m.nextID {
		m.nextID = att.StagingID
	}
	m.list = append(m.list, att)
	return len(m.list) - 1, att.StagingID
}

// RemoveByID removes the attachment with the given staging ID. It reports
// whether an attachment was removed.
func (m *Attachments) RemoveByID(id uint64) bool {
	if id == 0 {
		return false
	}
	for i, att := range m.list {
		if att.StagingID == id {
			m.list = slices.Delete(m.list, i, i+1)
			m.clampFocus()
			return true
		}
	}
	return false
}

// IndexOfID returns the list index for a staging ID, or -1 when absent.
func (m *Attachments) IndexOfID(id uint64) int {
	if id == 0 {
		return -1
	}
	for i, att := range m.list {
		if att.StagingID == id {
			return i
		}
	}
	return -1
}
func (m *Attachments) Reset() {
	m.list = nil
	m.deleting = false
	m.focused = -1
	m.previewRequest = -1
	m.ClearHover()
}

// Deleting reports whether attachment navigation/delete mode is active.
func (m *Attachments) Deleting() bool { return m.deleting }

// FocusedIndex returns the selected attachment index in navigation mode, or
// -1 when no attachment is focused.
func (m *Attachments) FocusedIndex() int {
	if !m.deleting || m.focused < 0 || m.focused >= len(m.list) {
		return -1
	}
	return m.focused
}

// FocusedAttachment returns the attachment selected in navigation mode.
func (m *Attachments) FocusedAttachment() (message.Attachment, bool) {
	idx := m.FocusedIndex()
	if idx < 0 {
		return message.Attachment{}, false
	}
	return m.list[idx], true
}

// ConsumePreviewRequest returns and clears the image index the keyboard
// asked to preview, or -1 when none was requested.
func (m *Attachments) ConsumePreviewRequest() int {
	idx := m.previewRequest
	m.previewRequest = -1
	return idx
}

// clampFocus keeps the selected attachment index inside the current list.
// Callers handle an empty list by leaving navigation mode.
func (m *Attachments) clampFocus() {
	if len(m.list) == 0 {
		m.deleting = false
		m.focused = -1
		return
	}
	if m.focused < 0 || m.focused >= len(m.list) {
		m.focused = max(0, min(m.focused, len(m.list)-1))
	}
}

func (m *Attachments) moveFocus(delta int) {
	if len(m.list) == 0 {
		return
	}
	if m.focused < 0 || m.focused >= len(m.list) {
		m.focused = 0
		return
	}
	m.focused = (m.focused + delta + len(m.list)) % len(m.list)
}

func (m *Attachments) removeFocused() {
	idx := m.focused
	if idx < 0 || idx >= len(m.list) {
		return
	}
	m.list = slices.Delete(m.list, idx, idx+1)
	m.focused = min(idx, len(m.list)-1)
	if len(m.list) == 0 {
		m.deleting = false
		m.focused = -1
	}
}

// HoveredAttachment returns the attachment whose chip or thumbnail is
// currently hovered, as last reported by HoverAt. It reports false when no
// chip is hovered or the hover index went stale after the list changed.
func (m *Attachments) HoveredAttachment() (message.Attachment, bool) {
	if m.renderer == nil {
		return message.Attachment{}, false
	}
	idx := m.renderer.Hovered()
	if idx < 0 || idx >= len(m.list) {
		return message.Attachment{}, false
	}
	return m.list[idx], true
}

// HoverAt marks the chip or thumbnail under (x, y) within the band as
// hovered. It reports whether the highlighted attachment changed.
func (m *Attachments) HoverAt(x, y int) bool {
	if m.renderer == nil {
		return false
	}
	return m.renderer.SetHover(m.renderer.AttachmentAt(x, y))
}

// ClearHover drops the chip highlight. It reports whether one was active.
func (m *Attachments) ClearHover() bool {
	if m.renderer == nil {
		return false
	}
	return m.renderer.SetHover(-1)
}

func (m *Attachments) Update(msg tea.Msg) bool {
	switch msg := msg.(type) {
	case message.Attachment:
		m.Add(msg)
		return true
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, m.keyMap.DeleteMode):
			if len(m.list) > 0 {
				m.deleting = true
				if m.focused < 0 || m.focused >= len(m.list) {
					m.focused = 0
				}
			}
			return true
		case m.deleting && key.Matches(msg, m.keyMap.Escape):
			m.deleting = false
			m.focused = -1
			return true
		case m.deleting && key.Matches(msg, m.keyMap.DeleteAll):
			m.deleting = false
			m.focused = -1
			m.list = nil
			return true
		case m.deleting && key.Matches(msg, m.keyMap.Prev):
			m.moveFocus(-1)
			return true
		case m.deleting && key.Matches(msg, m.keyMap.Next):
			m.moveFocus(1)
			return true
		case m.deleting && key.Matches(msg, m.keyMap.Preview):
			if att, ok := m.FocusedAttachment(); ok && att.IsImage() && len(att.Content) > 0 {
				m.previewRequest = m.focused
			}
			return true
		case m.deleting && key.Matches(msg, m.keyMap.Remove):
			m.removeFocused()
			return true
		case m.deleting:
			// Handle digit keys for individual attachment deletion.
			r := msg.Code
			if r >= '0' && r <= '9' {
				num := int(r - '0')
				if num < len(m.list) {
					m.list = slices.Delete(m.list, num, num+1)
				}
				m.deleting = false
				m.focused = -1
			}
			return true
		}
	}
	return false
}

// HandleClick processes a mouse click at the given x offset within the
// attachment band. If the click lands on a remove button, the corresponding
// attachment is removed. It returns true if the click was handled.
func (m *Attachments) HandleClick(x int) bool {
	removed, _ := m.HandleClickAt(x, 0)
	return removed
}

// HandleClickAt processes a click at (x, y) within the attachment band. It
// reports whether a remove button was hit, and, when the click landed on an
// image thumbnail, the attachment index to preview (-1 otherwise).
func (m *Attachments) HandleClickAt(x, y int) (removed bool, imageIndex int) {
	if m.renderer == nil {
		return false, -1
	}
	removeIdx, imageIdx := m.renderer.HitTestAt(x, y)
	if !m.deleting && removeIdx >= 0 && removeIdx < len(m.list) {
		m.list = slices.Delete(m.list, removeIdx, removeIdx+1)
		m.clampFocus()
		return true, -1
	}
	if imageIdx >= 0 && imageIdx < len(m.list) {
		return false, imageIdx
	}
	return false, -1
}

// Render renders the attachment band: a thumbnail for every image with a
// decodable payload, and the familiar chip for everything else.
func (m *Attachments) Render(width int) string {
	// The editor is interactive, so the remove button is shown.
	if m.renderer != nil {
		m.renderer.SetFocused(m.focused)
		return m.renderer.Render(m.list, m.deleting, true, width)
	}
	return ""
}

// Height reports how many rows the attachment band occupies at the given
// width. It is zero when there is nothing to show and at least one row
// otherwise.
func (m *Attachments) Height(width int) int {
	if m.renderer == nil || len(m.list) == 0 {
		return 0
	}
	return m.renderer.Height(m.list, m.deleting, true, width)
}

// ImageCmds returns the upload commands for thumbnails rendered since the
// last drain.
func (m *Attachments) ImageCmds() []tea.Cmd {
	if m.renderer == nil {
		return nil
	}
	return m.renderer.ImageCmds()
}

// HasPendingImages reports whether the current list has image thumbnails
// that have not been rendered yet, so the UI knows to schedule one more
// update after the next frame.
func (m *Attachments) HasPendingImages() bool {
	if m.renderer == nil {
		return false
	}
	return m.renderer.HasPendingImages(m.list)
}

// SetStyles updates the chip styles used when rendering.
func (m *Attachments) SetStyles(s styles.AttachmentStyles) { m.renderer.SetStyles(s) }

// SetImageSupport shares the terminal capability set with the renderer.
func (m *Attachments) SetImageSupport(support *fimage.ImageSupport) {
	if m.renderer != nil {
		m.renderer.SetImageSupport(support)
	}
}

func NewRenderer(s styles.AttachmentStyles) *Renderer {
	return &Renderer{styles: s, attempted: map[string]bool{}, hover: -1, focused: -1}
}

// SetStyles updates the renderer styles in place.
func (r *Renderer) SetStyles(s styles.AttachmentStyles) { r.styles = s }

// SetImageSupport shares the terminal capability set with the renderer.
func (r *Renderer) SetImageSupport(support *fimage.ImageSupport) { r.support = support }

// ImageBounds is the cell rectangle of one rendered thumbnail, relative to
// the top-left of the attachment band.
type ImageBounds struct {
	Index int
	X0    int
	X1    int
	Y0    int
	Y1    int
}

type chipBounds struct {
	index     int
	y         int
	startX    int
	removeEnd int // exclusive end X of the remove button (0 if none)
}

// hoverBounds is the full cell span of a chip, including its icon, for
// pointer hover. It is kept apart from the remove hit boxes so hiding the
// remove button never makes the chip un-hoverable.
type hoverBounds struct {
	index  int
	y      int
	startX int
	endX   int
}

type imageUpload struct {
	id   string
	data []byte
	cols int
	rows int
}

type block struct {
	text   string
	width  int
	height int
	// index is the attachment index this block renders.
	index int
	// imageIndex is the attachment index for a thumbnail block, -1 for a
	// plain chip.
	imageIndex int
	// caption width within the block.
	chipWidth int
	// thumb rectangle within the block.
	thumbX, thumbY, thumbCols, thumbRows int
	// remove button rectangle within the block (removeRow is relative).
	removeRow   int
	removeStart int
	removeEnd   int
}

type Renderer struct {
	styles styles.AttachmentStyles
	// support is the terminal image capability set. Nil renders markers.
	support *fimage.ImageSupport
	// bounds stores each chip's remove-button X range for hit-testing.
	bounds []chipBounds
	// chips stores each chip's full X range for hover hit-testing.
	chips []hoverBounds
	// images stores each thumbnail rectangle for hit-testing.
	images []ImageBounds
	// pending holds uploads needed by the most recent render.
	pending []imageUpload
	// attempted dedupes uploads that already ran (including failures).
	attempted map[string]bool
	// renderedSig is the image signature of the list rendered last, so the
	// UI can schedule exactly one follow-up update after that frame.
	renderedSig string
	// hover is the attachment index whose chip is under the pointer, or -1.
	// It lives here, next to the layout that resolves it, so hover has a
	// single source of truth and never changes a chip's click target.
	hover int
	// focused is the attachment index selected by keyboard navigation, or
	// -1 when navigation mode is not active.
	focused int
}

// SetHover marks the attachment index as hovered and reports whether that
// changed the rendered state. The highlight is styling only, so widths and
// heights are unaffected.
func (r *Renderer) SetHover(index int) bool {
	if index < 0 {
		index = -1
	}
	if r.hover == index {
		return false
	}
	r.hover = index
	return true
}

// Hovered returns the attachment index under the pointer, or -1.
func (r *Renderer) Hovered() int { return r.hover }

// SetFocused marks the attachment index selected by keyboard navigation, or
// -1 when none is selected. It only affects styling, never geometry.
func (r *Renderer) SetFocused(index int) {
	if index < 0 {
		index = -1
	}
	r.focused = index
}

// AttachmentAt resolves the attachment whose chip or thumbnail contains
// (x, y) within the band, or -1 when the cell is empty or the "more" hint.
func (r *Renderer) AttachmentAt(x, y int) int {
	for _, b := range r.images {
		if x >= b.X0 && x < b.X1 && y >= b.Y0 && y < b.Y1 {
			return b.Index
		}
	}
	for _, b := range r.chips {
		if b.y == y && x >= b.startX && x < b.endX {
			return b.index
		}
	}
	return -1
}

// Render renders the attachment band. Each chip shows an icon and a
// filename; when showRemove is true a remove button (✕) follows on the
// right, and in deleting mode that slot shows the numeral to press instead.
// Images render as thumbnails above the same chip caption. showRemove
// should be false for attachments on already-posted messages, where
// removal is not possible.
func (r *Renderer) Render(attachments []message.Attachment, deleting, showRemove bool, width int) string {
	r.bounds = r.bounds[:0]
	r.chips = r.chips[:0]
	r.images = r.images[:0]
	r.pending = r.pending[:0]
	r.renderedSig = imageSig(attachments)
	if width <= 0 {
		return ""
	}

	blocks := r.layout(attachments, deleting, showRemove, width, true)
	if len(blocks) == 0 {
		return ""
	}
	parts := make([]string, len(blocks))
	for i, b := range blocks {
		parts[i] = b.text
	}
	out := lipgloss.JoinHorizontal(lipgloss.Bottom, parts...)
	r.recordBounds(blocks)
	// Truncate per line: a thumbnail block is several rows tall, and a
	// width truncation across the whole string would drop the lower rows.
	lines := strings.Split(out, "\n")
	for i := range lines {
		lines[i] = ansi.Truncate(lines[i], max(width, 0), "")
	}
	return strings.Join(lines, "\n")
}

// Height reports how many rows the band occupies without rendering the
// images themselves.
func (r *Renderer) Height(attachments []message.Attachment, deleting, showRemove bool, width int) int {
	if width <= 0 {
		return 0
	}
	blocks := r.layout(attachments, deleting, showRemove, width, false)
	h := 0
	for _, b := range blocks {
		h = max(h, b.height)
	}
	return h
}

// HasPendingImages reports whether attachments contains images that the last
// Render did not see, so a follow-up frame is needed to schedule uploads.
func (r *Renderer) HasPendingImages(attachments []message.Attachment) bool {
	if r.support == nil || !r.support.Graphics {
		return false
	}
	sig := imageSig(attachments)
	return sig != "" && sig != r.renderedSig
}

// ImageCmds returns the upload commands accumulated by the last Render.
func (r *Renderer) ImageCmds() []tea.Cmd {
	if len(r.pending) == 0 {
		return nil
	}
	pending := r.pending
	r.pending = nil
	cmds := make([]tea.Cmd, 0, len(pending))
	for _, upload := range pending {
		upload := upload
		encoding := r.support.Encoding
		cell := r.support.CellSize
		tmux := r.support.Tmux
		cmds = append(cmds, func() tea.Msg {
			img, _, err := image.Decode(bytes.NewReader(upload.data))
			if err != nil {
				return nil
			}
			done := func() tea.Msg { return ImageTransmittedMsg{ID: upload.id} }
			transmit := encoding.Transmit(upload.id, img, cell, upload.cols, upload.rows, tmux)
			if transmit == nil {
				return done()
			}
			// Hand the upload to the runtime and follow it with the
			// redraw signal. A batch keeps the raw Kitty payload and the
			// completion message in one command result.
			return tea.BatchMsg{func() tea.Msg { return transmit() }, done}
		})
	}
	return cmds
}

// ImageBounds returns the thumbnail rectangles recorded by the last Render.
func (r *Renderer) ImageBounds() []ImageBounds {
	return r.images
}

// HitTestAt resolves a cell within the band. It reports the attachment index
// whose remove button was hit, and the attachment index whose thumbnail was
// hit, both -1 when nothing matched.
func (r *Renderer) HitTestAt(x, y int) (removeIdx, imageIdx int) {
	removeIdx, imageIdx = -1, -1
	for _, b := range r.images {
		if x >= b.X0 && x < b.X1 && y >= b.Y0 && y < b.Y1 {
			imageIdx = b.Index
			break
		}
	}
	for _, b := range r.bounds {
		if b.y != y {
			continue
		}
		if x >= b.startX && x < b.removeEnd {
			removeIdx = b.index
			break
		}
	}
	return removeIdx, imageIdx
}

// HitTestRemove returns the index of the attachment whose remove button
// contains the given x coordinate on the first band row, or -1 if none.
func (r *Renderer) HitTestRemove(_ []message.Attachment, x int) int {
	for _, b := range r.bounds {
		if x >= b.startX && x < b.removeEnd {
			return b.index
		}
	}
	return -1
}

func (r *Renderer) more(n int) string {
	return r.styles.More.Render(fmt.Sprintf("%d more…", n))
}

func (r *Renderer) icon(a message.Attachment) lipgloss.Style {
	if a.IsImage() {
		return r.styles.Image
	}
	if a.IsMarkdown() {
		return r.styles.Skill
	}
	return r.styles.Text
}

// graphics reports whether thumbnails may use terminal graphics.
func (r *Renderer) graphics() bool {
	return r.support != nil && r.support.Graphics
}

// layout places attachment blocks left to right. withText controls whether
// the blocks carry their rendered string; Height skips it to avoid painting
// images twice.
//
// Each candidate block reserves room for the "N more…" hint before it is
// accepted, so a row that overflows still ends with the hint instead of
// spilling past the editor.
func (r *Renderer) layout(attachments []message.Attachment, deleting, showRemove bool, width int, withText bool) []block {
	var (
		blocks  []block
		used    int
		hasMore bool
	)
	for i, att := range attachments {
		gap := 0
		if len(blocks) > 0 {
			gap = attachmentGap
		}
		remaining := width - used - gap
		if remaining <= 0 {
			hasMore = true
			break
		}

		hiddenAfter := len(attachments) - i - 1
		hintW := 0
		if hiddenAfter > 0 {
			hintW = lipgloss.Width(r.more(hiddenAfter))
		}
		// The hint itself needs a separating gap when it follows a block.
		reserve := hintW
		if hintW > 0 {
			reserve += attachmentGap
		}

		if r.imageThumbnail(att) {
			availableForThumb := remaining
			if reserve > 0 {
				availableForThumb = max(1, remaining-reserve)
			}
			cols, rows := r.thumbCells(att, availableForThumb)
			caption, captionW, removeStart, removeEnd := r.chip(att, i, deleting, showRemove, availableForThumb)
			blockW := min(remaining, max(cols, captionW))
			if len(blocks) > 0 && blockW+reserve > remaining {
				hasMore = true
				break
			}
			body := ""
			if withText {
				body = r.imageBody(att, cols, rows)
				body = lipgloss.PlaceHorizontal(blockW, lipgloss.Center, body)
			}
			blocks = append(blocks, block{
				text:        body + "\n" + caption,
				index:       i,
				width:       blockW,
				height:      rows + 1,
				chipWidth:   captionW,
				imageIndex:  i,
				thumbX:      (blockW - cols) / 2,
				thumbY:      0,
				thumbCols:   cols,
				thumbRows:   rows,
				removeRow:   rows,
				removeStart: removeStart,
				removeEnd:   removeEnd,
			})
		} else {
			// Chips keep their natural width so overflow drops whole
			// attachments and the trailing hint can name the exact count.
			caption, captionW, removeStart, removeEnd := r.chip(att, i, deleting, showRemove, width)
			if captionW+reserve > remaining {
				if len(blocks) > 0 {
					hasMore = true
					break
				}
				// A lone chip still has to fit: truncate its name, and
				// leave room for the hint when there is one.
				budget := remaining
				if reserve > 0 {
					budget = max(1, remaining-reserve)
				}
				caption, captionW, removeStart, removeEnd = r.chip(att, i, deleting, showRemove, budget)
			}
			blocks = append(blocks, block{
				text:        caption,
				index:       i,
				width:       captionW,
				height:      1,
				chipWidth:   captionW,
				imageIndex:  -1,
				removeRow:   0,
				removeStart: removeStart,
				removeEnd:   removeEnd,
			})
		}
		used += gap + blocks[len(blocks)-1].width
	}

	if hasMore && len(blocks) > 0 {
		hint := r.more(len(attachments) - len(blocks))
		blocks = append(blocks, block{text: hint, index: -1, width: lipgloss.Width(hint), height: 1, imageIndex: -1, removeRow: -1})
	}
	return blocks
}

// imageThumbnail reports whether an attachment renders as a thumbnail
// rather than a plain chip.
func (r *Renderer) imageThumbnail(att message.Attachment) bool {
	if !att.IsImage() || len(att.Content) == 0 {
		return false
	}
	_, _, ok := fimage.PixelSize(att.Content)
	return ok
}

// thumbCells computes the thumbnail box for an attachment within the
// available width.
func (r *Renderer) thumbCells(att message.Attachment, available int) (cols, rows int) {
	w, h, ok := fimage.PixelSize(att.Content)
	if !ok {
		return 0, 0
	}
	if !r.graphics() {
		// Without graphics the thumbnail is a one-line marker; keep the
		// caption below it so the block still has the same shape.
		return min(available, max(ansi.StringWidth(fimage.Marker(att.MimeType, att.Content)), 1)), 1
	}
	return fimage.FitCells(w, h, available, fimage.MaxThumbnailCols, fimage.MaxThumbnailRows, r.cellSize())
}

// imageBody renders the thumbnail raster, or the fallback marker padded to
// the reserved box. It records an upload when the image is not cached yet.
func (r *Renderer) imageBody(att message.Attachment, cols, rows int) string {
	id := fimage.ContentID(att.MimeType, att.Content)
	if r.graphics() {
		if fimage.HasTransmitted(id, cols, rows) {
			if rendered := r.support.Encoding.Render(id, cols, rows); rendered != "" {
				return rendered
			}
		}
		key := fmt.Sprintf("%s-%dx%d", id, cols, rows)
		if !r.attempted[key] {
			r.attempted[key] = true
			r.pending = append(r.pending, imageUpload{id: id, data: att.Content, cols: cols, rows: rows})
		}
	}

	lines := []string{ansi.Truncate(fimage.Marker(att.MimeType, att.Content), max(cols, 1), "…")}
	for len(lines) < rows {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

// cellSize returns the terminal cell geometry, or the conventional default.
func (r *Renderer) cellSize() fimage.CellSize {
	if r.support != nil && r.support.CellSize.Width > 0 && r.support.CellSize.Height > 0 {
		return r.support.CellSize
	}
	return fimage.DefaultCellSize
}

// chip renders one caption chip and reports its width plus the remove
// button's X range within the chip. It truncates the filename to maxWidth.
func (r *Renderer) chip(att message.Attachment, index int, deleting, showRemove bool, maxWidth int) (text string, width, removeStart, removeEnd int) {
	filename := filepath.Base(att.FileName)
	iconStr := r.icon(att).String()
	iconW := lipgloss.Width(iconStr)

	nameStyle := r.styles.Normal
	if !showRemove {
		nameStyle = nameStyle.MarginRight(1)
	}
	switch {
	case r.focused == index:
		// Focused uses a stronger chip style but keeps the same frame so
		// keyboard navigation never shifts the band.
		nameStyle = r.styles.Focused
		if !showRemove {
			nameStyle = nameStyle.MarginRight(1)
		}
	case r.hover == index:
		// Underline reuses the chip's own style: it marks the target
		// without changing its geometry, so hover never shifts the band.
		nameStyle = nameStyle.Underline(true)
	}

	trailingStr := ""
	if deleting {
		trailingStr = r.styles.Deleting.Render(strconv.Itoa(index))
	} else if showRemove {
		trailingStr = r.styles.Remove.String()
	}
	trailingW := lipgloss.Width(trailingStr)

	frameW := nameStyle.GetHorizontalFrameSize()
	room := maxWidth - iconW - trailingW - frameW
	if ansi.StringWidth(filename) > room {
		if room <= 0 {
			room = 1
		}
		filename = ansi.Truncate(filename, room, "…")
	}
	nameStr := nameStyle.Render(filename)
	width = iconW + lipgloss.Width(nameStr) + trailingW

	removeStart = width - lipgloss.Width(trailingStr)
	removeEnd = width - r.styles.Remove.GetHorizontalMargins()
	if deleting {
		// A digit is a delete target too, but the remove hit-test only
		// covers the interactive mode.
		removeStart, removeEnd = -1, -1
	}
	return iconStr + nameStr + trailingStr, width, removeStart, removeEnd
}

// recordBounds converts block-relative rectangles into band coordinates.
// Blocks are bottom-aligned by Render's JoinHorizontal.
func (r *Renderer) recordBounds(blocks []block) {
	bandHeight := 0
	for _, b := range blocks {
		bandHeight = max(bandHeight, b.height)
	}
	x := 0
	for _, b := range blocks {
		yOffset := bandHeight - b.height
		if b.imageIndex >= 0 {
			r.images = append(r.images, ImageBounds{
				Index: b.imageIndex,
				X0:    x + b.thumbX,
				X1:    x + b.thumbX + b.thumbCols,
				Y0:    yOffset + b.thumbY,
				Y1:    yOffset + b.thumbY + b.thumbRows,
			})
		}
		if b.index >= 0 {
			r.chips = append(r.chips, hoverBounds{
				index:  b.index,
				y:      yOffset + b.removeRow,
				startX: x,
				endX:   x + b.chipWidth,
			})
		}
		if b.removeStart >= 0 && b.removeEnd > b.removeStart {
			r.bounds = append(r.bounds, chipBounds{
				index:     b.index,
				y:         yOffset + b.removeRow,
				startX:    x + b.removeStart,
				removeEnd: x + b.removeEnd,
			})
		}
		x += b.width + attachmentGap
	}
}

// imageSig is a cheap change detector for the image subset of a list. It
// only hashes lengths and media types; the renderer just needs to know when
// a new frame must run, not identify the bytes.
func imageSig(attachments []message.Attachment) string {
	var sb strings.Builder
	for _, att := range attachments {
		if !att.IsImage() || att.Content == nil {
			continue
		}
		fmt.Fprintf(&sb, "%s:%d;", att.MimeType, len(att.Content))
	}
	return sb.String()
}
