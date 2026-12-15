package model

import (
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

func newTokenTestUI(t *testing.T) *UI {
	t.Helper()
	u := newSelectionTestUI()
	km := DefaultKeyMap()
	u.keyMap = km
	u.attachments = attachments.New(
		attachments.NewRenderer(u.com.Styles.Attachments),
		attachments.Keymap{
			DeleteMode: km.Editor.AttachmentDeleteMode,
			DeleteAll:  km.Editor.DeleteAllAttachments,
			Prev:       km.Editor.AttachmentPrev,
			Next:       km.Editor.AttachmentNext,
			Preview:    km.Editor.AttachmentPreview,
			Remove:     km.Editor.AttachmentRemove,
			Escape:     km.Editor.Escape,
		},
	)
	u.updateLayoutAndSize()
	return u
}

func tokenImageAttachment(t *testing.T, name string) message.Attachment {
	t.Helper()
	return message.Attachment{
		FilePath: "/tmp/" + name,
		FileName: name,
		MimeType: "image/png",
		Content:  testPreviewPNGBytes(t),
	}
}

func TestComposerImageTokensInsertSkipAndDeleteAtomically(t *testing.T) {
	t.Parallel()

	u := newTokenTestUI(t)
	u.textarea.SetValue("see ")
	u.textarea.MoveToEnd()
	_ = u.stageComposerAttachment(tokenImageAttachment(t, "one.png"))
	require.Equal(t, "see [Image #1]", u.textarea.Value())
	require.Len(t, u.composerImageTokens, 1)

	// Left from after the token jumps over the whole token.
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	require.Equal(t, 4, u.textarea.Column(), "left arrow must land before the token")

	// Right from before the token skips the whole token.
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	require.Equal(t, len([]rune("see [Image #1]")), u.textarea.Column())

	// Backspace at the end removes the token and detaches its image.
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	require.Equal(t, "see ", u.textarea.Value())
	require.Empty(t, u.attachments.List())
	require.Empty(t, u.composerImageTokens)

	// Forward delete at the token start removes the token and image too.
	u.textarea.MoveToEnd()
	_ = u.stageComposerAttachment(tokenImageAttachment(t, "two.png"))
	require.Equal(t, "see [Image #1]", u.textarea.Value())
	u.setComposerCursor(0, 4)
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyDelete})
	require.Equal(t, "see ", u.textarea.Value())
	require.Empty(t, u.attachments.List())
	require.Empty(t, u.composerImageTokens)
}

func TestComposerImageTokensReconcileDetachmentAndOrder(t *testing.T) {
	t.Parallel()

	u := newTokenTestUI(t)
	u.textarea.SetValue("")
	u.textarea.MoveToEnd()
	_ = u.stageComposerAttachment(tokenImageAttachment(t, "first.png"))
	require.Equal(t, "[Image #1]", u.textarea.Value())

	// Inserting a second image while the caret is at the start places its
	// new token before the first, and normal token numbering skips existing
	// labels.
	u.textarea.MoveToBegin()
	_ = u.stageComposerAttachment(tokenImageAttachment(t, "second.png"))
	require.Equal(t, "[Image #2][Image #1]", u.textarea.Value())
	ordered := u.orderedComposerImageAttachments(u.textarea.Value())
	require.Len(t, ordered, 2)
	require.Equal(t, "second.png", ordered[0].FileName)
	require.Equal(t, "first.png", ordered[1].FileName)

	// Removing an attachment from the tray removes its bound token.
	firstID := u.attachments.List()[0].StagingID
	secondID := u.attachments.List()[1].StagingID
	u.textarea.SetValue("compare [Image #2] with [Image #1]")
	require.True(t, u.attachments.RemoveByID(secondID))
	if cmd := u.syncComposerImageTokensAfterAttachmentChange(); cmd != nil {
		_ = cmd
	}
	require.Equal(t, "compare  with [Image #1]", u.textarea.Value())
	require.Len(t, u.attachments.List(), 1)
	require.Equal(t, firstID, u.attachments.List()[0].StagingID)

	// Ordinary text replacement that drops a bound token detaches its
	// attachment. A literal token typed by the user is not bound.
	u.textarea.SetValue("now without tokens")
	require.True(t, u.reconcileComposerImageTokensAfterTextEdit())
	require.Empty(t, u.attachments.List())
	require.Empty(t, u.composerImageTokens)
	u.textarea.SetValue("literal [Image #1]")
	require.False(t, u.reconcileComposerImageTokensAfterTextEdit())
	require.Empty(t, u.attachments.List())
}

func TestComposerAttachmentTrayKeyboardPreviewAndRemove(t *testing.T) {
	t.Parallel()

	u := newTokenTestUI(t)
	u.textarea.SetValue("")
	u.textarea.MoveToEnd()
	_ = u.stageComposerAttachment(tokenImageAttachment(t, "one.png"))
	_ = u.stageComposerAttachment(tokenImageAttachment(t, "two.png"))

	// ctrl+r enters attachment navigation mode at the first attachment.
	_, _ = u.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	require.True(t, u.attachments.Deleting())
	require.Equal(t, 0, u.attachments.FocusedIndex())

	// Right selects the second attachment, left wraps back to the first.
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	require.Equal(t, 1, u.attachments.FocusedIndex())
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	require.Equal(t, 0, u.attachments.FocusedIndex())
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	require.Equal(t, 1, u.attachments.FocusedIndex())

	// Enter opens the shared preview at the focused image; the dialog opens
	// on top while the tray remains in navigation mode underneath.
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, u.dialog.ContainsDialog(dialog.ImagePreviewID))
	preview, ok := u.dialog.Dialog(dialog.ImagePreviewID).(*dialog.ImagePreview)
	require.True(t, ok)
	scr := uv.NewScreenBuffer(100, 30)
	preview.Draw(scr, image.Rect(0, 0, 100, 30))
	require.Contains(t, sessionsDialogScreenText(scr), "Image #2")
	require.Contains(t, sessionsDialogScreenText(scr), "two.png")
	u.dialog.CloseDialog(dialog.ImagePreviewID)

	// Backspace in navigation mode removes the selected attachment and its
	// token, keeping navigation active on the remaining entry.
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	require.Len(t, u.attachments.List(), 1)
	require.Equal(t, "one.png", u.attachments.List()[0].FileName)
	require.Equal(t, "[Image #1]", u.textarea.Value())
	require.True(t, u.attachments.Deleting())
	require.Equal(t, 0, u.attachments.FocusedIndex())

	// Escape leaves navigation mode without changing the draft.
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, u.attachments.Deleting())
	require.Len(t, u.attachments.List(), 1)
}

func TestComposerUpdateStagesImageTokenButNotOtherAttachments(t *testing.T) {
	t.Parallel()

	u := newTokenTestUI(t)
	u.textarea.SetValue("draft ")
	u.textarea.MoveToEnd()

	_, _ = u.Update(tokenImageAttachment(t, "shot.png"))
	require.Equal(t, "draft [Image #1]", u.textarea.Value())
	require.Len(t, u.attachments.List(), 1)
	require.NotZero(t, u.attachments.List()[0].StagingID)
	require.Len(t, u.composerImageTokens, 1)

	_, _ = u.Update(message.Attachment{FileName: "notes.txt", MimeType: "text/plain"})
	require.Equal(t, "draft [Image #1]", u.textarea.Value(), "non-image attachments stay out of the buffer")
	require.Len(t, u.attachments.List(), 2)
	require.Len(t, u.composerImageTokens, 1)
}
