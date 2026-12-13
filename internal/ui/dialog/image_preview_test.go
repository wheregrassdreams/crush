package dialog

import (
	"encoding/base64"
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/charmbracelet/crush/internal/ui/common"
	fimage "github.com/charmbracelet/crush/internal/ui/image"
	"github.com/charmbracelet/crush/internal/ui/styles"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

// testPreviewPNG is the 8x8 red PNG fixture (74 bytes).
const testPreviewPNG = "iVBORw0KGgoAAAANSUhEUgAAAAgAAAAICAIAAABLbSncAAAAEUlEQVR42mP4z8CAFTEMLQkAKP8/wc53yE8AAAAASUVORK5CYII="

func testPreviewImages(t *testing.T, count int) []fimage.Preview {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(testPreviewPNG)
	require.NoError(t, err)
	images := make([]fimage.Preview, count)
	for i := range images {
		images[i] = fimage.Preview{MIMEType: "image/png", Data: data, Name: "red.png"}
	}
	return images
}

func newTestPreview(t *testing.T, count int, graphics bool) *ImagePreview {
	t.Helper()
	sty := styles.CharmtonePantera()
	com := &common.Common{Styles: &sty}
	support := &fimage.ImageSupport{Graphics: graphics}
	if graphics {
		support.Encoding = fimage.EncodingKitty
		support.CellSize = fimage.CellSize{Width: 8, Height: 16}
	}
	p, _ := NewImagePreview(com, testPreviewImages(t, count), 0, ImagePreviewOptions{
		Support: support,
		Width:   120,
		Height:  40,
	})
	return p
}

func TestPreviewTitle(t *testing.T) {
	t.Parallel()

	img := testPreviewImages(t, 1)[0]
	require.Equal(t, "Image #1 — PNG · 8×8 · 74 B · red.png", previewTitle(0, img))

	// Unknown name and undecodable payload degrade gracefully.
	noName := fimage.Preview{MIMEType: "image/webp", Data: []byte("junk")}
	require.Equal(t, "Image #2 — WEBP · 4 B", previewTitle(1, noName))
}

func TestPreviewNavigation(t *testing.T) {
	t.Parallel()

	p := newTestPreview(t, 3, false)
	require.Equal(t, 0, p.index)

	action := p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyRight})
	require.IsType(t, ActionCmd{}, action)
	require.Equal(t, 1, p.index)

	p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyRight})
	require.Equal(t, 2, p.index)

	// The end of the gallery is a no-op.
	action = p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyRight})
	require.Nil(t, action)
	require.Equal(t, 2, p.index)

	action = p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyLeft})
	require.IsType(t, ActionCmd{}, action)
	require.Equal(t, 1, p.index)
}

func TestPreviewEscCloses(t *testing.T) {
	t.Parallel()

	p := newTestPreview(t, 1, false)
	action := p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.IsType(t, ActionClose{}, action)
}

func TestPreviewClickOutsideCloses(t *testing.T) {
	t.Parallel()

	p := newTestPreview(t, 1, false)
	scr := uv.NewScreenBuffer(120, 40)
	p.Draw(scr, image.Rect(0, 0, 120, 40))
	require.False(t, p.card.Empty(), "the card rectangle is recorded for hit-testing")

	// A click inside the card is swallowed by the overlay.
	center := p.card.Min.Add(image.Pt(p.card.Dx()/2, p.card.Dy()/2))
	require.Nil(t, p.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: center.X, Y: center.Y, Button: tea.MouseLeft})))

	// A click on the backdrop closes it.
	require.IsType(t, ActionClose{}, p.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: 0, Y: 0, Button: tea.MouseLeft})))
}

func TestPreviewFallbackWithoutGraphics(t *testing.T) {
	t.Parallel()

	p := newTestPreview(t, 1, false)
	require.False(t, p.graphics)
	require.Nil(t, p.transmitCmd(), "no graphics means no upload")
	require.Equal(t, "[image: image/png, 8x8]", p.imageLabel)

	scr := uv.NewScreenBuffer(80, 24)
	require.NotPanics(t, func() { p.Draw(scr, image.Rect(0, 0, 80, 24)) })
}

func TestPreviewResizeRefits(t *testing.T) {
	t.Parallel()

	p := newTestPreview(t, 1, false)
	smallCols, smallRows := p.imageCols, p.imageRows

	action := p.HandleMsg(tea.WindowSizeMsg{Width: 200, Height: 80})
	require.IsType(t, ActionCmd{}, action)
	require.Greater(t, p.imageCols, smallCols)
	require.Greater(t, p.imageRows, smallRows)
}

func TestPreviewSizeFitsRegion(t *testing.T) {
	t.Parallel()

	p := newTestPreview(t, 1, false)
	require.LessOrEqual(t, p.imageCols, 120)
	require.Greater(t, p.imageRows, 0)
	require.LessOrEqual(t, p.imageRows, 40)
}
