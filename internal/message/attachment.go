package message

import (
	"slices"
	"strings"
)

type Attachment struct {
	FilePath string
	FileName string
	MimeType string
	Content  []byte
	// StagingID is a composer-local identity assigned when the attachment is
	// staged. It binds inline [Image #N] tokens to this attachment across
	// edits and removals; it is zero outside the composer and never sent to
	// the agent.
	StagingID uint64
}

func (a Attachment) IsText() bool     { return strings.HasPrefix(a.MimeType, "text/") }
func (a Attachment) IsImage() bool    { return strings.HasPrefix(a.MimeType, "image/") }
func (a Attachment) IsAudio() bool    { return strings.HasPrefix(a.MimeType, "audio/") }
func (a Attachment) IsMarkdown() bool { return a.MimeType == "text/markdown" }

// IsPastedText reports whether the attachment is a composer-created virtual
// file for large pasted text (for example paste_1.txt). These attachments
// have no real path on disk; their content is expanded inline when the prompt
// is sent instead of being referenced as an @path.
func (a Attachment) IsPastedText() bool {
	name := a.FileName
	if name == "" {
		name = a.FilePath
	}
	if name == "" || strings.ContainsAny(name, "/\\") {
		return false
	}
	if !strings.HasPrefix(name, "paste_") || !strings.HasSuffix(name, ".txt") {
		return false
	}
	digits := strings.TrimSuffix(strings.TrimPrefix(name, "paste_"), ".txt")
	if digits == "" {
		return false
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return false
		}
	}
	// Virtual pasted files carry no directory path: FilePath is either empty
	// or the same basename as FileName.
	return a.FilePath == "" || a.FilePath == name || a.FilePath == a.FileName
}

// ContainsTextAttachment returns true if any of the attachments is a text attachment.
func ContainsTextAttachment(attachments []Attachment) bool {
	return slices.ContainsFunc(attachments, func(a Attachment) bool {
		return a.IsText()
	})
}
