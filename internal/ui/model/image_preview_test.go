package model

import (
	"encoding/base64"
	"image"
	"strings"
	"testing"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	fimage "github.com/charmbracelet/crush/internal/ui/image"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// testPreviewPNG is the 8x8 red PNG fixture.
const testPreviewPNG = "iVBORw0KGgoAAAANSUhEUgAAAAgAAAAICAIAAABLbSncAAAAEUlEQVR42mP4z8CAFTEMLQkAKP8/wc53yE8AAAAASUVORK5CYII="

func testPreviewPNGBytes(t *testing.T) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(testPreviewPNG)
	require.NoError(t, err)
	return data
}

// newImagePreviewUI builds a uiChat model containing one assistant message
// with an inline image, sized like a real frame.
func newImagePreviewUI(t *testing.T) (*UI, *chat.AssistantMessageItem) {
	t.Helper()
	u := newTestUI()
	u.com.Workspace = &testWorkspace{}
	u.dialog = dialog.NewOverlay()
	u.attachments = attachments.New(nil)
	u.updateLayoutAndSize()

	item := chat.NewAssistantMessageItem(u.com.Styles, &message.Message{
		ID:   "img-message",
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.BinaryContent{
				Path:     "red.png",
				MIMEType: "image/png",
				Data:     testPreviewPNGBytes(t),
			},
		},
	}, chat.ItemOptions{ImageSupport: &u.imageSupport}).(*chat.AssistantMessageItem)

	u.chat.SetMessages(item)
	u.updateLayoutAndSize()
	// Render once to populate the image regions the hit-test reads.
	_ = item.RawRender(u.chat.list.Width())
	return u, item
}

// findImageCell returns the first viewport cell whose image region hits,
// translated back into the coordinates the chat mouse handler expects.
func findImageCell(t *testing.T, u *UI, item *chat.AssistantMessageItem) (int, int) {
	t.Helper()
	width := u.chat.list.Width()
	for y := 0; y < u.chat.list.Height(); y++ {
		for x := 0; x < width; x++ {
			if _, ok := item.ImageAt(x-chat.MessageLeftPaddingTotal, y); ok {
				return x, y
			}
		}
	}
	t.Fatal("no image region was rendered")
	return 0, 0
}

// TestImageClickOpensPreview verifies a click on a thumbnail opens the
// shared preview dialog and Escape closes it.
func TestImageClickOpensPreview(t *testing.T) {
	t.Parallel()

	u, item := newImagePreviewUI(t)
	x, y := findImageCell(t, u, item)

	handled, cmd := u.chat.HandleMouseDown(x, y)
	require.True(t, handled)
	require.NotNil(t, cmd)

	msg, ok := cmd().(chat.ImagePreviewMsg)
	require.True(t, ok)
	require.Equal(t, "img-message", msg.ItemID)
	require.Equal(t, 0, msg.Index)

	_, _ = u.Update(msg)
	require.True(t, u.dialog.ContainsDialog(dialog.ImagePreviewID),
		"the click must open the image preview overlay")

	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, u.dialog.ContainsDialog(dialog.ImagePreviewID),
		"Escape must close the image preview overlay")
}

// hoverTestItem is a hoverable non-image item used to prove the tool-card
// hover path and the image click path coexist.
type hoverTestItem struct {
	id string
}

func (h hoverTestItem) ID() string           { return h.id }
func (h hoverTestItem) Render(int) string    { return "tool card" }
func (h hoverTestItem) RawRender(int) string { return "tool card" }
func (h hoverTestItem) Version() uint64      { return 0 }
func (h hoverTestItem) SetHovered(bool) bool { return true }
func (h hoverTestItem) HoverInfo() chat.HoverInfo {
	return chat.HoverInfo{Title: "Tool", Detail: "demo"}
}

var _ chat.Hoverable = hoverTestItem{}

// TestImageClickNotSwallowedByHover verifies a hovered tool card above the
// image does not consume the image's click.
func TestImageClickNotSwallowedByHover(t *testing.T) {
	t.Parallel()

	u, item := newImagePreviewUI(t)
	u.mouseHover = true
	u.chat.SetMessages(hoverTestItem{id: "tool"}, item)
	u.updateLayoutAndSize()
	_ = item.RawRender(u.chat.list.Width())

	// Hover the first row (the tool card).
	require.True(t, u.chat.SetHover(0, 0))
	require.Equal(t, "tool", u.chat.HoverTargetID())

	// Find the image cell now that it sits below the tool item.
	var hitX, hitY int
	found := false
	for y := 0; y < u.chat.list.Height() && !found; y++ {
		for x := 0; x < u.chat.list.Width(); x++ {
			idx, itemY := u.chat.list.ItemIndexAtPosition(x, y)
			if idx < 0 || u.chat.list.ItemAt(idx) != item {
				continue
			}
			if _, ok := item.ImageAt(x-chat.MessageLeftPaddingTotal, itemY); ok {
				hitX, hitY, found = x, y, true
				break
			}
		}
	}
	require.True(t, found, "image region should be visible below the tool card")

	handled, cmd := u.chat.HandleMouseDown(hitX, hitY)
	require.True(t, handled)
	require.NotNil(t, cmd)
	_, ok := cmd().(chat.ImagePreviewMsg)
	require.True(t, ok, "an image click must not be taken over by the hovered tool card")
}

// TestImageHoverTarget verifies hovering a thumbnail resolves an
// image-specific target and tooltip through the shared hover plumbing.
func TestImageHoverTarget(t *testing.T) {
	t.Parallel()

	u, item := newImagePreviewUI(t)
	u.mouseHover = true
	x, y := findImageCell(t, u, item)

	require.True(t, u.chat.SetHover(x, y))
	require.Contains(t, u.chat.HoverTargetID(), "#image-0")

	tip, ok := u.chat.HoverTooltip(80)
	require.True(t, ok)
	require.Contains(t, tip, "Image #1")
	require.Contains(t, tip, "red.png")

	// Moving off the image (below the one-line message) clears the target.
	u.chat.SetHover(0, u.chat.list.Height()-1)
	require.Empty(t, u.chat.HoverTargetID())
}

// TestComposerImageClickOpensPreview verifies a click on a compact tile in
// the composer image strip opens the shared preview overlay and the strip
// reserves only 3 rows plus the separator row.
func TestComposerImageClickOpensPreview(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.com.Workspace = &testWorkspace{}
	u.dialog = dialog.NewOverlay()
	renderer := attachments.NewRenderer(u.com.Styles.Attachments)
	u.attachments = attachments.New(renderer)
	u.attachments.SetImageSupport(&fimage.ImageSupport{
		Graphics: true,
		Encoding: fimage.EncodingBlocks,
		CellSize: fimage.CellSize{Width: 8, Height: 16},
	})
	u.updateLayoutAndSize()

	att := message.Attachment{
		FilePath: "/tmp/red.png",
		FileName: "red.png",
		MimeType: "image/png",
		Content:  testPreviewPNGBytes(t),
	}
	_, _ = u.attachments.Add(att)
	u.updateLayoutAndSize()

	// Compact strip: 3 tile rows + 1 separator row above the textarea.
	require.Equal(t, attachments.ComposerImageTileRows+1, u.editorAttachmentsHeight())
	require.Equal(t, u.textarea.Height()+attachments.ComposerImageTileRows+2, u.layout.editor.Dy())

	// Render the editor as a frame would, then find the tile cell.
	_ = u.renderEditorView(u.editorContentWidth())
	require.False(t, u.composerAttachmentsRect().Empty())
	imageIndex := u.attachments.ComposerImageAt(0, 0)
	require.Equal(t, 0, imageIndex, "the composer tile must have a clickable rect")
	u.registerMouseRegions(image.Rect(0, 0, u.width, u.height))

	_, _ = u.Update(tea.MouseClickMsg(tea.Mouse{
		X:      u.layout.editor.Min.X,
		Y:      u.layout.editor.Min.Y,
		Button: tea.MouseLeft,
	}))
	require.True(t, u.dialog.ContainsDialog(dialog.ImagePreviewID),
		"a composer tile click must open the preview overlay")
}

// TestComposerImageStripHiddenWithoutGraphics verifies the strip is hidden
// on terminals without an image graphics protocol, while the inline
// [Image #N] token remains and still opens the preview overlay on click.
func TestComposerImageStripHiddenWithoutGraphics(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.com.Workspace = &testWorkspace{}
	u.dialog = dialog.NewOverlay()
	u.attachments = attachments.New(attachments.NewRenderer(u.com.Styles.Attachments))
	u.updateLayoutAndSize()

	att := message.Attachment{
		FilePath: "/tmp/red.png",
		FileName: "red.png",
		MimeType: "image/png",
		Content:  testPreviewPNGBytes(t),
	}
	_ = u.stageComposerAttachment(att)
	u.updateLayoutAndSize()

	require.Equal(t, "[Image #1]", u.textarea.Value())
	require.Equal(t, 1, u.editorAttachmentsHeight(), "no graphics means no strip rows")
	require.True(t, u.composerAttachmentsRect().Empty())
	require.False(t, strings.Contains(u.renderEditorView(u.editorContentWidth()), "\n\n\n"),
		"the hidden strip must not reserve blank strip rows")

	// Clicking the inline token opens the preview overlay.
	u.registerMouseRegions(image.Rect(0, 0, u.width, u.height))
	cell := composerCellAt(t, u, textarea.Position{Row: 0, Col: 1})
	composerClick(u, cell)
	require.True(t, u.dialog.ContainsDialog(dialog.ImagePreviewID),
		"the inline image token click must open the preview overlay")
}

// TestComposerImageTokenClickOpensPreviewWithGraphics verifies token click
// preview independently of the compact strip and confirms the token text is
// styled distinctly without changing its geometry.
func TestComposerImageTokenClickOpensPreviewWithGraphics(t *testing.T) {
	t.Parallel()

	u := newTokenTestUI(t)
	u.textarea.SetValue("see ")
	u.textarea.MoveToEnd()
	_ = u.stageComposerAttachment(tokenImageAttachment(t, "red.png"))
	u.updateLayoutAndSize()
	u.com.Workspace = &testWorkspace{}
	u.dialog = dialog.NewOverlay()
	u.registerMouseRegions(image.Rect(0, 0, u.width, u.height))

	before := ansi.Strip(u.textarea.View())
	styled := u.styleComposerTokens(u.textarea.View())
	require.Equal(t, before, ansi.Strip(styled), "token styling must not change geometry")
	require.NotEqual(t, u.textarea.View(), styled, "bound tokens must be visually distinct")
	require.LessOrEqual(t, lipgloss.Width(styled), lipgloss.Width(u.textarea.View()))

	cell := composerCellAt(t, u, textarea.Position{Row: 0, Col: 6})
	composerClick(u, cell)
	require.True(t, u.dialog.ContainsDialog(dialog.ImagePreviewID),
		"clicking a bound [Image #N] token must open preview")
}
