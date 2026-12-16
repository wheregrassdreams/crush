package workspace

import (
	"regexp"
	"strings"

	"github.com/charmbracelet/crush/internal/message"
)

// promptPastedTextTokenPattern matches the composer's inline pasted-text
// reference tokens, e.g. "[Pasted text #1 +12 lines]". The workspace expands
// these tokens with the full pasted content before sending the prompt.
var promptPastedTextTokenPattern = regexp.MustCompile(`\[Pasted text #\d+ \+[0-9]+ lines\]`)

// splitPastedTextAttachments separates virtual pasted-text attachments from
// the attachments that still need path or image handling, preserving the
// relative order of each group.
func splitPastedTextAttachments(attachments []message.Attachment) (pasted, others []message.Attachment) {
	if len(attachments) == 0 {
		return nil, nil
	}
	others = make([]message.Attachment, 0, len(attachments))
	for _, att := range attachments {
		if att.IsPastedText() {
			pasted = append(pasted, att)
			continue
		}
		others = append(others, att)
	}
	return pasted, others
}

// expandPromptPastedTextTokens replaces pasted-text inline tokens with the
// full attachment content, in token appearance order, and appends any pasted
// attachment that had no matching token at the end so content is never lost.
// Pasted content is expanded after image-token rewriting so literal bracket
// text inside the pasted content is not mistaken for an image reference.
func expandPromptPastedTextTokens(prompt string, pasted []message.Attachment) string {
	if len(pasted) == 0 {
		return prompt
	}
	next := 0
	out := promptPastedTextTokenPattern.ReplaceAllStringFunc(prompt, func(token string) string {
		if next >= len(pasted) {
			return token
		}
		content := string(pasted[next].Content)
		next++
		return content
	})
	for ; next < len(pasted); next++ {
		content := string(pasted[next].Content)
		if content == "" {
			continue
		}
		if strings.TrimSpace(out) != "" {
			out += "\n\n"
		}
		out += content
	}
	return out
}
