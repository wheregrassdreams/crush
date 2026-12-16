package model

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/stretchr/testify/require"
)

type captureSubmitWorkspace struct {
	*countingWorkspace
	prompts     []string
	attachments [][]message.Attachment
}

func (w *captureSubmitWorkspace) AgentRun(_ context.Context, _ string, prompt string, attachments ...message.Attachment) error {
	w.prompts = append(w.prompts, prompt)
	w.attachments = append(w.attachments, append([]message.Attachment(nil), attachments...))
	return nil
}

func newCaptureSubmitUI(t *testing.T) (*UI, *captureSubmitWorkspace) {
	t.Helper()
	u := newTokenTestUI(t)
	ws := &captureSubmitWorkspace{countingWorkspace: &countingWorkspace{ready: true}}
	u.com.Workspace = ws
	u.session = &session.Session{ID: "sess"}
	u.state = uiChat
	u.focus = uiFocusEditor
	u.updateLayoutAndSize()
	return u, ws
}

func TestComposerSubmitOrdersMixedAttachmentsByTokenAndExpandsPastedText(t *testing.T) {
	t.Parallel()

	u, ws := newCaptureSubmitUI(t)
	u.textarea.SetValue("")
	u.textarea.MoveToEnd()
	_ = u.stageComposerAttachment(tokenImageAttachment(t, "shot.png"))
	_ = u.stageComposerAttachment(tokenFileAttachment("notes.txt", "text/plain", []byte("file notes")))
	_ = u.stageComposerAttachment(tokenFileAttachment("clip.mp3", "audio/mpeg", []byte("audio bytes")))
	_ = u.stageComposerAttachment(tokenPastedTextAttachment("paste_1.txt", 12))

	labels := make(map[string]string)
	for _, att := range u.attachments.List() {
		labels[att.FileName] = u.composerTokens[att.StagingID]
	}
	authored := "order: " + labels["paste_1.txt"] + " | " + labels["shot.png"] +
		" | " + labels["clip.mp3"] + " | " + labels["notes.txt"]
	u.textarea.SetValue(authored)
	u.textarea.MoveToEnd()
	require.False(t, u.reconcileComposerTokensAfterTextEdit())

	_, cmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	// The optimistic pending echo must show the expanded pasted text rather
	// than a broken placeholder.
	if item := u.chat.MessageItem(chat.PendingUserID); item != nil {
		userItem, ok := item.(*chat.UserMessageItem)
		require.True(t, ok)
		echo := userItem.Message().Content().Text
		require.Contains(t, echo, "line 1")
		require.Contains(t, echo, "line 12")
		require.NotContains(t, echo, "[Pasted text #1")
		require.Contains(t, echo, "[Image #1]")
		require.Contains(t, echo, "[File #1: notes.txt]")
		require.Contains(t, echo, "[Audio #1: clip.mp3]")
	}

	_ = executeCmdMessages(cmd)
	require.Len(t, ws.prompts, 1)
	prompt := ws.prompts[0]
	require.Contains(t, prompt, "line 1")
	require.Contains(t, prompt, "line 12")
	require.NotContains(t, prompt, "[Pasted text #1")
	require.NotContains(t, prompt, "@paste_1.txt")
	require.Contains(t, prompt, "[Image #1]")
	require.Contains(t, prompt, "[File #1: notes.txt]")
	require.Contains(t, prompt, "[Audio #1: clip.mp3]")
	require.True(t, strings.HasPrefix(prompt, "order: line 1"))

	// Attachments follow token appearance order with the pasted text dropped
	// (its content is inline).
	require.Len(t, ws.attachments, 1)
	got := ws.attachments[0]
	require.Len(t, got, 3)
	require.Equal(t, []string{"shot.png", "clip.mp3", "notes.txt"},
		[]string{got[0].FileName, got[1].FileName, got[2].FileName})

	// The composer draft, token bindings and staged attachments reset.
	require.Empty(t, u.textarea.Value())
	require.Empty(t, u.composerTokens)
	require.Empty(t, u.attachments.List())
}

func TestComposerTokenRemovalReordersSubmission(t *testing.T) {
	t.Parallel()

	u, ws := newCaptureSubmitUI(t)
	u.textarea.SetValue("")
	u.textarea.MoveToEnd()
	_ = u.stageComposerAttachment(tokenImageAttachment(t, "one.png"))
	_ = u.stageComposerAttachment(tokenImageAttachment(t, "two.png"))
	// Place the second image's token before the first so submission order is
	// driven by token position rather than staging order.
	labels := make(map[string]string)
	for _, att := range u.attachments.List() {
		labels[att.FileName] = u.composerTokens[att.StagingID]
	}
	u.textarea.SetValue(labels["two.png"] + " " + labels["one.png"])
	u.textarea.MoveToEnd()
	ordered := u.orderedComposerAttachments(u.textarea.Value())
	require.Len(t, ordered, 2)
	require.Equal(t, "two.png", ordered[0].FileName)
	require.Equal(t, "one.png", ordered[1].FileName)

	// Backspace at the end removes the trailing [Image #1] token and detaches
	// its attachment atomically, leaving no dangling token to send.
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	require.True(t, strings.HasPrefix(u.textarea.Value(), labels["two.png"]))
	require.NotContains(t, u.textarea.Value(), labels["one.png"])
	require.Len(t, u.attachments.List(), 1)
	require.Equal(t, "two.png", u.attachments.List()[0].FileName)

	_, cmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	_ = executeCmdMessages(cmd)

	require.Len(t, ws.prompts, 1)
	require.Equal(t, labels["two.png"], ws.prompts[0])
	require.NotContains(t, ws.prompts[0], labels["one.png"])
	require.Len(t, ws.attachments, 1)
	require.Len(t, ws.attachments[0], 1)
	require.Equal(t, "two.png", ws.attachments[0][0].FileName)
	require.Equal(t, labels["two.png"], "[Image #2]")
}

func TestComposerFileCompletionInsertsTokenInsteadOfDuplicatePath(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "notes.md")
	require.NoError(t, os.WriteFile(path, []byte("# Notes\n"), 0o644))

	u, ws := newCaptureSubmitUI(t)
	u.textarea.SetValue("see @not")
	u.textarea.MoveToEnd()
	u.completionsStartIndex = 4

	cmd := u.insertFileCompletion(path)
	require.NotNil(t, cmd)
	result := cmd()
	require.IsType(t, fileCompletionResultMsg{}, result)
	_, follow := u.Update(result)
	_ = executeCmdMessages(follow)

	require.Equal(t, "see [File #1: notes.md] ", u.textarea.Value(),
		"@ completion replaces the query with an inline token, not a path")
	require.Len(t, u.attachments.List(), 1)
	require.Equal(t, path, u.attachments.List()[0].FilePath)
	require.Contains(t, u.composerTokens, u.attachments.List()[0].StagingID)

	_, sendCmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	_ = executeCmdMessages(sendCmd)
	require.Len(t, ws.prompts, 1)
	require.Equal(t, "see [File #1: notes.md]", ws.prompts[0])
	require.NotContains(t, ws.prompts[0], path,
		"the prompt must not carry the path text as well as the token")
	require.Len(t, ws.attachments, 1)
	require.Len(t, ws.attachments[0], 1)
	require.Equal(t, path, ws.attachments[0][0].FilePath)
}

func TestSteerFailureRestoresTokensAndPastedAttachment(t *testing.T) {
	t.Parallel()

	u, ws := newNativeQueueUI(t)
	u.probedSession = "sess"
	u.probedSessionBusy = true
	u.attachments = attachments.New(attachments.NewRenderer(u.com.Styles.Attachments))
	u.textarea.SetValue("steer ")
	u.textarea.MoveToEnd()
	_ = u.stageComposerAttachment(tokenImageAttachment(t, "one.png"))
	_ = u.stageComposerAttachment(tokenPastedTextAttachment("paste_1.txt", 12))
	raw := u.textarea.Value()
	require.Contains(t, raw, "[Image #1]")
	require.Contains(t, raw, "[Pasted text #1 +12 lines]")
	require.Len(t, u.attachments.List(), 2)
	require.Len(t, u.composerTokens, 2)

	ws.submitErr = errors.New("steer rejected")
	msgs := executeCmdMessages(u.steerComposerPrompt())
	var result *steerPromptResultMsg
	for _, rawMsg := range msgs {
		if msg, ok := rawMsg.(steerPromptResultMsg); ok {
			result = &msg
		}
	}
	require.NotNil(t, result)
	require.Error(t, result.err)
	// The outbound attempt expands the pasted text and drops its attachment.
	require.Contains(t, result.content, "line 12")
	require.NotContains(t, result.content, "[Pasted text #1")
	require.Len(t, result.attachments, 1)
	require.Equal(t, "one.png", result.attachments[0].FileName)

	_, restoreCmd := u.Update(*result)
	_ = executeCmdMessages(restoreCmd)
	require.Equal(t, raw, u.textarea.Value(), "failed steer restores the raw token draft")
	require.Len(t, u.attachments.List(), 2, "failed steer restores every staged attachment")
	require.Len(t, u.composerTokens, 2, "failed steer restores token bindings")
}

func TestComposerSubmitBeforeSessionExpandsPastedTextAndClearsDraft(t *testing.T) {
	t.Parallel()

	ws := &lifecycleWorkspace{countingWorkspace: &countingWorkspace{ready: true}}
	u := newTokenTestUI(t)
	u.com.Workspace = ws
	u.session = nil
	u.state = uiLanding
	u.focus = uiFocusEditor
	u.textarea.Focus()
	u.textarea.SetValue("start ")
	u.textarea.MoveToEnd()
	_ = u.stageComposerAttachment(tokenPastedTextAttachment("paste_1.txt", 12))

	_, cmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, u.creatingSession)
	require.Contains(t, u.textarea.Value(), "[Pasted text #1 +12 lines]",
		"draft keeps the token while the session is being created")

	var created *sessionCreatedMsg
	for _, leaf := range batchLeaves(cmd) {
		if msg, ok := leaf().(sessionCreatedMsg); ok {
			created = &msg
		}
	}
	require.NotNil(t, created)
	require.NoError(t, created.err)

	_, follow := u.Update(*created)
	for _, leaf := range batchLeaves(follow) {
		_ = leaf()
	}
	require.Empty(t, u.textarea.Value(), "draft clears once the deferred send is accepted")
	require.Empty(t, u.attachments.List())
	require.Empty(t, u.composerTokens)
	require.Len(t, ws.runPrompts, 1)
	require.Contains(t, ws.runPrompts[0], "line 12")
	require.NotContains(t, ws.runPrompts[0], "[Pasted text #1")
}
