package workspace

import (
	"regexp"
	"strings"
)

// promptImageTokenPattern matches the composer's inline image reference
// tokens. These are client-side references; the workspace only uses their
// positions when an agent cannot accept image blocks and the prompt falls
// back to @path text.
var promptImageTokenPattern = regexp.MustCompile(`\[Image #\d+\]`)

// replacePromptImageTokens replaces inline [Image #N] tokens, in appearance
// order, with the fallback text for the corresponding image attachments.
// imageFallbacks is indexed by image attachment order; an empty entry means
// the image has no usable local path and is surfaced as unsent text. It
// returns the rewritten prompt and the number of image fallbacks consumed by
// tokens so remaining images can be appended at the end.
func replacePromptImageTokens(prompt string, imageFallbacks []string) (string, int) {
	if len(imageFallbacks) == 0 {
		return prompt, 0
	}
	next := 0
	out := promptImageTokenPattern.ReplaceAllStringFunc(prompt, func(token string) string {
		if next >= len(imageFallbacks) {
			return token
		}
		replacement := imageFallbacks[next]
		next++
		if strings.TrimSpace(replacement) == "" {
			return "[image not sent]"
		}
		return "@" + replacement
	})
	return out, next
}
