package model

import (
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/question"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	fimage "github.com/charmbracelet/crush/internal/ui/image"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

type attachmentClickWorkspace struct {
	historyWorkspace
}

func (attachmentClickWorkspace) AgentIsReady() bool { return false }

func newAttachmentClickTestUI(t *testing.T) (*UI, *attachments.Renderer) {
	t.Helper()

	u := newTestUI()
	u.com.Workspace = attachmentClickWorkspace{}
	u.dialog = dialog.NewOverlay()
	sty := u.com.Styles.Attachments
	renderer := attachments.NewRenderer(sty)
	u.attachments = attachments.New(renderer)
	u.attachments.SetImageSupport(&fimage.ImageSupport{
		Graphics: true,
		Encoding: fimage.EncodingBlocks,
		CellSize: fimage.CellSize{Width: 8, Height: 16},
	})
	u.updateLayoutAndSize()
	_, _ = u.attachments.Add(message.Attachment{FileName: "test.txt"})
	_ = u.attachments.RenderComposer(u.editorContentWidth(), nil)
	u.registerMouseRegions(image.Rect(0, 0, u.width, u.height))
	return u, renderer
}

func TestComposerTextAttachmentHasNoPersistentStrip(t *testing.T) {
	t.Parallel()

	u, _ := newAttachmentClickTestUI(t)
	require.Equal(t, 1, u.editorAttachmentsHeight(),
		"non-image attachments are inline tokens and add no strip row")
	require.True(t, u.composerAttachmentsRect().Empty())
	require.Len(t, u.attachments.List(), 1)
}

func TestAttachmentClickIgnoredWhileInlineEditorIsActive(t *testing.T) {
	t.Parallel()

	u, _ := newAttachmentClickTestUI(t)
	u.openBatchFormDialog(question.Request{
		Questions: []question.Question{{
			ID:   "question",
			Type: question.TypeFreeText,
			Text: "Question?",
		}},
	})

	_, _ = u.Update(tea.MouseClickMsg(tea.Mouse{
		X:      u.layout.editor.Min.X + 1,
		Y:      u.layout.editor.Min.Y,
		Button: uv.MouseLeft,
	}))

	require.Len(t, u.attachments.List(), 1)
}

func TestComposerTextAttachmentClickDoesNotRemove(t *testing.T) {
	t.Parallel()

	for _, button := range []tea.MouseButton{uv.MouseLeft, uv.MouseMiddle, uv.MouseRight} {
		t.Run(button.String(), func(t *testing.T) {
			t.Parallel()

			u, _ := newAttachmentClickTestUI(t)
			_, _ = u.Update(tea.MouseClickMsg(tea.Mouse{
				X:      u.layout.editor.Min.X + 1,
				Y:      u.layout.editor.Min.Y,
				Button: button,
			}))

			require.Len(t, u.attachments.List(), 1,
				"tokens are managed by editing text, not clicking the old band")
		})
	}
}
