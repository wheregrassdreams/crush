package model

import (
	"fmt"
	"strings"
	"testing"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	"github.com/stretchr/testify/require"
)

func newTokenTestUI(t *testing.T) *UI {
	t.Helper()
	u := newSelectionTestUI()
	u.keyMap = DefaultKeyMap()
	u.attachments = attachments.New(attachments.NewRenderer(u.com.Styles.Attachments))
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

func tokenFileAttachment(name, mime string, content []byte) message.Attachment {
	return message.Attachment{
		FilePath: "/tmp/" + name,
		FileName: name,
		MimeType: mime,
		Content:  content,
	}
}

func tokenPastedTextAttachment(name string, lines int) message.Attachment {
	parts := make([]string, lines)
	for i := range parts {
		parts[i] = fmt.Sprintf("line %d", i+1)
	}
	return message.Attachment{
		FilePath: name,
		FileName: name,
		MimeType: "text/plain",
		Content:  []byte(strings.Join(parts, "\n")),
	}
}

func TestComposerImageTokensInsertSkipAndDeleteAtomically(t *testing.T) {
	t.Parallel()

	u := newTokenTestUI(t)
	u.textarea.SetValue("see ")
	u.textarea.MoveToEnd()
	_ = u.stageComposerAttachment(tokenImageAttachment(t, "one.png"))
	require.Equal(t, "see [Image #1]", u.textarea.Value())
	require.Len(t, u.composerTokens, 1)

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
	require.Empty(t, u.composerTokens)

	// Forward delete at the token start removes the token and image too.
	u.textarea.MoveToEnd()
	_ = u.stageComposerAttachment(tokenImageAttachment(t, "two.png"))
	require.Equal(t, "see [Image #1]", u.textarea.Value())
	u.setComposerCursor(0, 4)
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyDelete})
	require.Equal(t, "see ", u.textarea.Value())
	require.Empty(t, u.attachments.List())
	require.Empty(t, u.composerTokens)
}

func TestComposerAllAttachmentTokensAndOrdering(t *testing.T) {
	t.Parallel()

	u := newTokenTestUI(t)
	u.textarea.SetValue("")
	u.textarea.MoveToEnd()

	_ = u.stageComposerAttachment(tokenImageAttachment(t, "one.png"))
	require.Equal(t, "[Image #1]", u.textarea.Value(), "images keep the [Image #N] token")

	_ = u.stageComposerAttachment(tokenFileAttachment("notes.txt", "text/plain", []byte("notes")))
	require.Equal(t, "[Image #1][File #1: notes.txt]", u.textarea.Value())

	_ = u.stageComposerAttachment(tokenFileAttachment("clip.mp3", "audio/mpeg", []byte("audio")))
	require.Equal(t, "[Image #1][File #1: notes.txt][Audio #1: clip.mp3]", u.textarea.Value())

	_ = u.stageComposerAttachment(tokenPastedTextAttachment("paste_1.txt", 12))
	require.Equal(t,
		"[Image #1][File #1: notes.txt][Audio #1: clip.mp3][Pasted text #1 +12 lines]",
		u.textarea.Value())

	require.Len(t, u.composerTokens, 4)
	for _, att := range u.attachments.List() {
		require.Contains(t, u.composerTokens, att.StagingID)
	}

	ordered := u.orderedComposerAttachments(u.textarea.Value())
	require.Len(t, ordered, 4)
	require.Equal(t, []string{"one.png", "notes.txt", "clip.mp3", "paste_1.txt"},
		[]string{ordered[0].FileName, ordered[1].FileName, ordered[2].FileName, ordered[3].FileName})

	// Inserting an image before the other tokens orders it first and skips
	// the existing [Image #1] label.
	u.textarea.MoveToBegin()
	_ = u.stageComposerAttachment(tokenImageAttachment(t, "zero.png"))
	require.True(t, strings.HasPrefix(u.textarea.Value(), "[Image #2]"))
	ordered = u.orderedComposerAttachments(u.textarea.Value())
	require.Equal(t, "zero.png", ordered[0].FileName)
	images := u.orderedComposerImageAttachments(u.textarea.Value())
	require.Len(t, images, 2)
	require.Equal(t, "zero.png", images[0].FileName)
	require.Equal(t, "one.png", images[1].FileName)
}

func TestComposerTokenLabelsSkipExistingAndSanitizeNames(t *testing.T) {
	t.Parallel()

	u := newTokenTestUI(t)
	u.textarea.SetValue("[Image #1] [File #1: literal.txt] [Pasted text #1 +2 lines] [Audio #1: x]")
	u.textarea.MoveToEnd()

	_ = u.stageComposerAttachment(tokenImageAttachment(t, "a.png"))
	_ = u.stageComposerAttachment(tokenFileAttachment("b.txt", "text/plain", []byte("b")))
	_ = u.stageComposerAttachment(tokenPastedTextAttachment("paste_1.txt", 2))
	_ = u.stageComposerAttachment(tokenFileAttachment("c.wav", "audio/wav", []byte("c")))

	value := u.textarea.Value()
	require.Contains(t, value, "[Image #2]")
	require.Contains(t, value, "[File #2: b.txt]")
	require.Contains(t, value, "[Pasted text #2 +2 lines]")
	require.Contains(t, value, "[Audio #2: c.wav]")

	// A filename containing token delimiters is sanitized so the label stays
	// parseable.
	u2 := newTokenTestUI(t)
	_ = u2.stageComposerAttachment(tokenFileAttachment("weird]name.txt", "text/plain", []byte("x")))
	require.Equal(t, "[File #1: weird name.txt]", u2.textarea.Value())
}

func TestComposerTokenAtomicDeleteAcrossTypes(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name  string
		att   message.Attachment
		label string
	}{
		{"file", tokenFileAttachment("a.txt", "text/plain", []byte("a")), "[File #1: a.txt]"},
		{"audio", tokenFileAttachment("a.mp3", "audio/mpeg", []byte("a")), "[Audio #1: a.mp3]"},
		{"pasted", tokenPastedTextAttachment("paste_1.txt", 12), "[Pasted text #1 +12 lines]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			u := newTokenTestUI(t)
			u.textarea.SetValue("hi ")
			u.textarea.MoveToEnd()
			_ = u.stageComposerAttachment(tt.att)
			require.Equal(t, "hi "+tt.label, u.textarea.Value())

			// Left then right snap around the whole token.
			_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
			require.Equal(t, 3, u.textarea.Column())
			_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyRight})
			require.Equal(t, len([]rune("hi "+tt.label)), u.textarea.Column())

			// Backspace removes the token and detaches the attachment.
			_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
			require.Equal(t, "hi ", u.textarea.Value())
			require.Empty(t, u.attachments.List())
			require.Empty(t, u.composerTokens)
		})
	}
}

func TestComposerTokenSelectionDeleteRemovesWholeToken(t *testing.T) {
	t.Parallel()

	u := newTokenTestUI(t)
	u.textarea.SetValue("see ")
	u.textarea.MoveToEnd()
	_ = u.stageComposerAttachment(tokenImageAttachment(t, "one.png"))
	u.updateLayoutAndSize()
	require.Equal(t, "see [Image #1]", u.textarea.Value())

	// Select only part of the bound token: deleting the selection must take
	// the whole token and detach its attachment.
	p1, ok := u.textareaPointAt(textarea.Position{Row: 0, Col: 5})
	require.True(t, ok)
	p2, ok := u.textareaPointAt(textarea.Position{Row: 0, Col: 8})
	require.True(t, ok)
	u.textarea.BeginSelection(p1.X, p1.Y)
	u.textarea.ExtendSelection(p2.X, p2.Y)
	u.textarea.EndSelection()
	require.True(t, u.textarea.HasSelection())

	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	require.Equal(t, "see ", u.textarea.Value())
	require.Empty(t, u.attachments.List())
	require.Empty(t, u.composerTokens)
}

func TestComposerTokensReconcileDetachmentAndHistory(t *testing.T) {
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

	// Removing an attachment removes its bound token.
	firstID := u.attachments.List()[0].StagingID
	secondID := u.attachments.List()[1].StagingID
	u.textarea.SetValue("compare [Image #2] with [Image #1]")
	require.True(t, u.attachments.RemoveByID(secondID))
	if cmd := u.syncComposerTokensAfterAttachmentChange(); cmd != nil {
		_ = cmd
	}
	require.Equal(t, "compare  with [Image #1]", u.textarea.Value())
	require.Len(t, u.attachments.List(), 1)
	require.Equal(t, firstID, u.attachments.List()[0].StagingID)

	// Ordinary text replacement that drops a bound token detaches its
	// attachment. A literal token typed by the user is not bound.
	u.textarea.SetValue("now without tokens")
	require.True(t, u.reconcileComposerTokensAfterTextEdit())
	require.Empty(t, u.attachments.List())
	require.Empty(t, u.composerTokens)
	u.textarea.SetValue("literal [Image #1]")
	require.False(t, u.reconcileComposerTokensAfterTextEdit())
	require.Empty(t, u.attachments.List())

	// History recall detaches attachments whose bound tokens disappeared.
	u2 := newTokenTestUI(t)
	u2.textarea.SetValue("")
	u2.textarea.MoveToEnd()
	_ = u2.stageComposerAttachment(tokenFileAttachment("notes.txt", "text/plain", []byte("notes")))
	require.Equal(t, "[File #1: notes.txt]", u2.textarea.Value())
	u2.promptHistory.messages = []string{"recalled without attachment"}
	u2.promptHistory.index = -1
	u2.textarea.MoveToBegin()
	_ = u2.handleHistoryUp(tea.KeyPressMsg{Code: tea.KeyUp})
	require.Equal(t, "recalled without attachment", u2.textarea.Value())
	require.Empty(t, u2.attachments.List())
	require.Empty(t, u2.composerTokens)
}

func TestComposerUpdateStagesTokensForAllAttachments(t *testing.T) {
	t.Parallel()

	u := newTokenTestUI(t)
	u.textarea.SetValue("draft ")
	u.textarea.MoveToEnd()

	_, _ = u.Update(tokenImageAttachment(t, "shot.png"))
	require.Equal(t, "draft [Image #1]", u.textarea.Value())
	require.Len(t, u.attachments.List(), 1)
	require.NotZero(t, u.attachments.List()[0].StagingID)
	require.Len(t, u.composerTokens, 1)

	_, _ = u.Update(message.Attachment{FileName: "notes.txt", FilePath: "/tmp/notes.txt", MimeType: "text/plain", Content: []byte("notes")})
	require.Equal(t, "draft [Image #1][File #1: notes.txt]", u.textarea.Value(),
		"non-image attachments are represented by inline tokens too")
	require.Len(t, u.attachments.List(), 2)
	require.Len(t, u.composerTokens, 2)
}

func TestComposerLargePasteStagesPastedTextToken(t *testing.T) {
	t.Parallel()

	u := newTokenTestUI(t)
	u.textarea.SetValue("summarize ")
	u.textarea.MoveToEnd()
	content := strings.Repeat("line\n", 12)
	cmd := u.handlePasteMsg(tea.PasteMsg{Content: content})
	require.NotNil(t, cmd)
	msg := cmd()
	att, ok := msg.(message.Attachment)
	require.True(t, ok, "large paste is staged as a virtual text attachment")
	require.Equal(t, "paste_1.txt", att.FileName)
	_, _ = u.Update(att)
	require.Equal(t, "summarize [Pasted text #1 +12 lines]", u.textarea.Value())
	require.Len(t, u.attachments.List(), 1)
	require.Len(t, u.composerTokens, 1)
}
