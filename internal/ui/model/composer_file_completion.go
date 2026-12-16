package model

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/util"
)

// fileCompletionResultMsg carries the result of reading an @ completion file
// off the Update goroutine. The handler either binds the file as an inline
// token attachment (replacing the @query) or inserts the plain path.
type fileCompletionResultMsg struct {
	path       string
	start, end int
	absPath    string
	attachment *message.Attachment
	notice     string
}

// insertFileCompletion replaces the @query with an inline attachment token
// once the selected file has been read in a command. When the file cannot be
// attached (unsupported media, read failure, or already read in this session)
// the plain path is inserted instead, preserving the previous mention
// behavior.
func (m *UI) insertFileCompletion(path string) tea.Cmd {
	value := m.textarea.Value()
	start := m.completionsStartIndex
	if start > len(value) {
		return nil
	}
	word := m.textareaWord()
	end := min(start+len(word), len(value))
	supportsImages := m.currentModelSupportsImages()
	supportsAudio := m.currentModelSupportsAudio()
	return func() tea.Msg {
		msg := fileCompletionResultMsg{path: path, start: start, end: end}
		if !supportsImages && common.IsImagePath(path) {
			msg.notice = "The current model does not support image attachments"
			return msg
		}
		if !supportsAudio && common.IsAudioPath(path) {
			msg.notice = "The current model does not support audio attachments"
			return msg
		}
		absPath, _ := filepath.Abs(path)
		msg.absPath = absPath
		content, err := os.ReadFile(path)
		if err != nil {
			return msg
		}
		mimeBufferSize := min(512, len(content))
		mimeType := http.DetectContentType(content[:mimeBufferSize])
		att := message.Attachment{
			FilePath: path,
			FileName: filepath.Base(path),
			MimeType: mimeType,
			Content:  content,
		}
		msg.attachment = &att
		return msg
	}
}

// handleFileCompletionResult applies a completed @ file selection: a readable
// file becomes an inline token attachment at the query position, and any
// fallback inserts the plain path with a trailing space like the old
// completion text.
func (m *UI) handleFileCompletionResult(msg fileCompletionResultMsg) tea.Cmd {
	value := m.textarea.Value()
	start := clampComposerInt(msg.start, 0, len(value))
	end := clampComposerInt(msg.end, start, len(value))
	var cmds []tea.Cmd

	if msg.absPath != "" {
		alreadyRead := slices.Contains(m.sessionFileReads, msg.absPath)
		if !alreadyRead {
			m.sessionFileReads = append(m.sessionFileReads, msg.absPath)
		}
		if alreadyRead {
			msg.attachment = nil
		}
	}
	if msg.attachment != nil && m.attachmentsLimitReached() {
		msg.notice = "Maximum attachment reached for this session"
		msg.attachment = nil
	}

	prevHeight := m.textarea.Height()
	runeStart := utf8.RuneCountInString(value[:start])
	if msg.attachment != nil && m.attachments != nil {
		newValue := value[:start] + value[end:]
		m.textarea.SetValue(newValue)
		m.setComposerCursorOffset(runeStart)
		changed := m.changeAttachments(func() bool {
			_, id := m.attachments.Add(*msg.attachment)
			m.insertComposerToken(id, *msg.attachment)
			return true
		})
		if changed {
			m.invalidateFrames()
			// A trailing space keeps typing after the atomically inserted
			// token flowing, matching the old path completion behavior.
			m.textarea.InsertRune(' ')
		}
		if cmd := m.handleTextareaHeightChange(prevHeight); cmd != nil {
			cmds = append(cmds, cmd)
		}
	} else {
		newValue := value[:start] + msg.path + value[end:]
		m.textarea.SetValue(newValue)
		m.setComposerCursorOffset(runeStart + len([]rune(msg.path)))
		m.textarea.InsertRune(' ')
		m.reconcileComposerTokensAfterTextEdit()
		if cmd := m.handleTextareaHeightChange(prevHeight); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	if msg.notice != "" {
		cmds = append(cmds, util.ReportWarn(msg.notice))
	}
	return tea.Batch(cmds...)
}
