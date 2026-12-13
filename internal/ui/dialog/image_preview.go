package dialog

import (
	"bytes"
	"fmt"
	"image"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/charmbracelet/crush/internal/ui/common"
	fimage "github.com/charmbracelet/crush/internal/ui/image"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// ImagePreviewID is the identifier of the image preview overlay.
const ImagePreviewID = "image-preview"

// Preview limits keep a hostile or accidentally huge payload from blocking
// the UI while it decodes: the thumbnail path only ever decodes downscaled
// pixels, but the full preview decodes the original.
const (
	// previewMaxBytes is the largest encoded payload the overlay decodes.
	previewMaxBytes = 8 << 20
	// previewMaxPixels bounds the decoded pixel count.
	previewMaxPixels = 32_000_000
	// minPreviewCardCols keeps the title readable on a narrow terminal.
	minPreviewCardCols = 24
)

// ImagePreviewReadyMsg reports that the overlay finished uploading an image
// to the terminal, so the frame showing the fallback can be redrawn with the
// real image. The UI invalidates its frame cache on receipt.
type ImagePreviewReadyMsg struct {
	ID string
}

// ImagePreviewOptions configures the preview overlay.
type ImagePreviewOptions struct {
	// Support is the terminal's image capability set. Nil renders the text
	// fallback only.
	Support *fimage.ImageSupport
	// Width and Height describe the screen region the card is centered in.
	// The dialog is drawn over the full screen, so these are terminal cells.
	Width, Height int
}

// ImagePreview is the shared modal image preview: a centered card over the
// screen showing one image from a message, with left/right navigation
// between that message's images. Esc and a click outside close it.
type ImagePreview struct {
	com    *common.Common
	images []fimage.Preview
	index  int

	graphics bool
	enc      fimage.Encoding
	cell     fimage.CellSize
	tmux     bool

	regionW, regionH int

	// imageID/imageCols/imageRows describe the current image's fitted
	// display box. imageOK is false when the payload is undecodable or too
	// large to preview.
	imageID    string
	imageCols  int
	imageRows  int
	imageOK    bool
	tooLarge   bool
	imageLabel string

	// card is the rectangle drawn last frame, for click-outside handling.
	card image.Rectangle

	help help.Model
	km   struct {
		Prev, Next, Close key.Binding
	}
}

var _ Dialog = (*ImagePreview)(nil)
var _ help.KeyMap = (*ImagePreview)(nil)

// NewImagePreview creates the preview overlay and the command that uploads
// its first image. The command is nil when graphics are unavailable or the
// image needs no upload.
func NewImagePreview(com *common.Common, images []fimage.Preview, index int, opts ImagePreviewOptions) (*ImagePreview, tea.Cmd) {
	p := &ImagePreview{
		com:     com,
		images:  images,
		index:   index,
		regionW: opts.Width,
		regionH: opts.Height,
	}
	if len(images) > 0 {
		p.index = max(0, min(index, len(images)-1))
	}
	if opts.Support != nil {
		p.graphics = opts.Support.Graphics
		p.enc = opts.Support.Encoding
		p.cell = opts.Support.CellSize
		p.tmux = opts.Support.Tmux
	}
	if p.regionW <= 0 {
		p.regionW = 80
	}
	if p.regionH <= 0 {
		p.regionH = 24
	}

	p.km.Prev = key.NewBinding(key.WithKeys("left", "h"), key.WithHelp("←/h", "previous"))
	p.km.Next = key.NewBinding(key.WithKeys("right", "l"), key.WithHelp("→/l", "next"))
	p.km.Close = CloseKey

	p.help = help.New()
	p.help.Styles = com.Styles.DialogHelpStyles()

	p.measure()
	return p, p.transmitCmd()
}

// ID implements [Dialog].
func (*ImagePreview) ID() string { return ImagePreviewID }

// HandlesHover implements [HoverDialog]. The overlay reacts to clicks only.
func (*ImagePreview) HandlesHover() bool { return false }

// ShortHelp implements [help.KeyMap].
func (p *ImagePreview) ShortHelp() []key.Binding {
	return []key.Binding{p.km.Prev, p.km.Next, p.km.Close}
}

// FullHelp implements [help.KeyMap].
func (p *ImagePreview) FullHelp() [][]key.Binding {
	return [][]key.Binding{{p.km.Prev, p.km.Next, p.km.Close}}
}

// HandleMsg implements [Dialog].
func (p *ImagePreview) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		p.regionW, p.regionH = msg.Width, msg.Height
		p.measure()
		return ActionCmd{Cmd: p.transmitCmd()}
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, p.km.Close):
			return ActionClose{}
		case key.Matches(msg, p.km.Prev):
			return p.navigate(-1)
		case key.Matches(msg, p.km.Next):
			return p.navigate(1)
		}
	case tea.MouseClickMsg:
		if msg.Button != tea.MouseLeft {
			return nil
		}
		// Clicking the card itself does nothing; anywhere else closes.
		if !p.card.Empty() && image.Pt(msg.X, msg.Y).In(p.card) {
			return nil
		}
		return ActionClose{}
	}
	return nil
}

// navigate moves the selection and uploads the newly shown image.
func (p *ImagePreview) navigate(delta int) Action {
	next := max(0, min(p.index+delta, len(p.images)-1))
	if next == p.index {
		return nil
	}
	p.index = next
	p.measure()
	return ActionCmd{Cmd: p.transmitCmd()}
}

// measure fits the current image into the region, leaving room for the card
// chrome (title, navigation row, help footer and borders).
func (p *ImagePreview) measure() {
	p.imageOK = false
	p.tooLarge = false
	p.imageID = ""
	p.imageCols, p.imageRows = 0, 0
	p.imageLabel = ""
	if len(p.images) == 0 || p.index < 0 || p.index >= len(p.images) {
		return
	}
	img := p.images[p.index]
	p.imageLabel = fimage.Marker(img.MIMEType, img.Data)
	w, h, ok := fimage.PixelSize(img.Data)
	if !ok {
		return
	}
	if len(img.Data) > previewMaxBytes || int64(w)*int64(h) > previewMaxPixels {
		p.tooLarge = true
		return
	}

	t := p.com.Styles
	frameH := t.Dialog.View.GetHorizontalFrameSize()
	frameV := t.Dialog.View.GetVerticalFrameSize()
	navRows := 0
	if len(p.images) > 1 {
		navRows = 1
	}
	// Title + navigation + help + one breathing row.
	chromeRows := frameV + 1 + navRows + 1 + 1
	maxCols := max(1, p.regionW-frameH-2)
	maxRows := max(1, p.regionH-chromeRows)
	p.imageCols, p.imageRows = fimage.FitCells(w, h, maxCols, maxCols, maxRows, p.cell)
	p.imageID = fimage.ContentID(img.MIMEType, img.Data)
	p.imageOK = true
}

// transmitCmd uploads the current image at its fitted size if the terminal
// supports graphics and the image is not cached yet.
func (p *ImagePreview) transmitCmd() tea.Cmd {
	if !p.graphics || !p.imageOK || p.imageCols <= 0 {
		return nil
	}
	if fimage.HasTransmitted(p.imageID, p.imageCols, p.imageRows) {
		return nil
	}
	data := p.images[p.index].Data
	id, cols, rows := p.imageID, p.imageCols, p.imageRows
	enc, cell, tmux := p.enc, p.cell, p.tmux
	return func() tea.Msg {
		img, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			return nil
		}
		transmit := enc.Transmit(id, img, cell, cols, rows, tmux)
		done := func() tea.Msg { return ImagePreviewReadyMsg{ID: id} }
		if transmit == nil {
			return done()
		}
		// Sequence guarantees the upload is written before the card
		// re-renders its placeholders.
		return tea.Sequence(transmit, done)()
	}
}

// Draw implements [Dialog].
func (p *ImagePreview) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := p.com.Styles
	if area.Dx() != p.regionW || area.Dy() != p.regionH {
		p.regionW, p.regionH = area.Dx(), area.Dy()
		p.measure()
	}

	title := ""
	if len(p.images) > 0 && p.index >= 0 && p.index < len(p.images) {
		title = previewTitle(p.index, p.images[p.index])
	}

	body := p.imageLabel
	switch {
	case len(p.images) == 0:
		body = "[no image]"
	case p.tooLarge:
		body = "[image too large to preview]"
	case p.graphics && p.imageOK &&
		fimage.HasTransmitted(p.imageID, p.imageCols, p.imageRows):
		if rendered := p.enc.Render(p.imageID, p.imageCols, p.imageRows); rendered != "" {
			body = rendered
		}
	}

	frameH := t.Dialog.View.GetHorizontalFrameSize()
	innerWidth := max(lipgloss.Width(title), p.imageCols, ansi.StringWidth(body))
	cardWidth := min(area.Dx(), max(minPreviewCardCols, innerWidth+frameH))
	contentWidth := max(1, cardWidth-frameH)
	body = lipgloss.PlaceHorizontal(contentWidth, lipgloss.Center, body)

	var parts []string
	parts = append(parts, body)
	if len(p.images) > 1 {
		nav := fmt.Sprintf("‹ %d/%d ›", p.index+1, len(p.images))
		parts = append(parts, lipgloss.PlaceHorizontal(contentWidth, lipgloss.Center,
			t.Dialog.HelpView.Render(nav)))
	}

	rc := NewRenderContext(t, cardWidth)
	rc.Title = title
	rc.Parts = parts
	rc.Help = renderDialogHelp(t, &p.help, p, contentWidth)
	view := rc.Render()

	width, height := lipgloss.Size(view)
	p.card = common.CenterRect(area, min(width, area.Dx()), min(height, area.Dy()))
	DrawCenter(scr, area, view)
	return nil
}

// previewTitle formats the card title: `Image #N — PNG · 361×379 · 19.0 KB ·
// name.png`. The format, dimensions and size are omitted when unknown and
// the name is included only when the agent or attachment reported one.
func previewTitle(index int, img fimage.Preview) string {
	title := fmt.Sprintf("Image #%d", index+1)
	if details := fimage.Describe(img); details != "" {
		title += " — " + details
	}
	if img.Name != "" {
		title += " · " + img.Name
	}
	return title
}
