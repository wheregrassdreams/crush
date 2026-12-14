package model

import (
	"encoding/base64"
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/ui/dialog"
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
	u.attachments = attachments.New(nil, attachments.Keymap{})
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

// TestComposerImageClickOpensPreview verifies a click on an attachment
// thumbnail in the composer opens the same preview overlay, and that the
// thumbnail band grows the editor layout.
func TestComposerImageClickOpensPreview(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.com.Workspace = &testWorkspace{}
	u.dialog = dialog.NewOverlay()
	u.attachments = attachments.New(attachments.NewRenderer(u.com.Styles.Attachments), attachments.Keymap{})
	u.updateLayoutAndSize()

	att := message.Attachment{
		FilePath: "/tmp/red.png",
		FileName: "red.png",
		MimeType: "image/png",
		Content:  testPreviewPNGBytes(t),
	}
	require.True(t, u.attachments.Update(att))
	u.updateLayoutAndSize()

	// The marker fallback occupies two rows (marker + caption), so the
	// textarea moves down with it.
	require.Equal(t, 2, u.editorAttachmentsHeight())
	require.Equal(t, u.textarea.Height()+3, u.layout.editor.Dy())

	// Render the band as a frame would, then find the thumbnail cell.
	_ = u.attachments.Render(u.width)
	var relX, relY int
	found := false
	for y := 0; y < u.editorAttachmentsHeight() && !found; y++ {
		for x := 0; x < u.width; x++ {
			_, imageIndex := u.attachments.HandleClickAt(x, y)
			if imageIndex == 0 {
				relX, relY, found = x, y, true
				break
			}
		}
	}
	require.True(t, found, "the composer thumbnail must have a clickable rect")
	u.mouseHover = true
	u.registerMouseRegions(image.Rect(0, 0, u.width, u.height))

	// Hovering the thumbnail highlights it and must not change the click.
	_, _ = u.Update(tea.MouseMotionMsg(tea.Mouse{
		X: u.layout.editor.Min.X + relX,
		Y: u.layout.editor.Min.Y + relY,
	}))

	_, _ = u.Update(tea.MouseClickMsg(tea.Mouse{
		X:      u.layout.editor.Min.X + relX,
		Y:      u.layout.editor.Min.Y + relY,
		Button: tea.MouseLeft,
	}))
	require.True(t, u.dialog.ContainsDialog(dialog.ImagePreviewID),
		"a composer thumbnail click must open the preview overlay")
}
