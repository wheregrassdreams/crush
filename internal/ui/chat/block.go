package chat

import (
	"strings"
	"unicode/utf8"
)

// BlockCopyable is implemented by message items whose block has plain text
// worth copying. Items without it (info footers, spinners, image-only
// messages) expose no copy action instead of falling back to a title.
type BlockCopyable interface {
	// BlockText returns the item's copyable text. An empty string means
	// there is nothing to copy.
	BlockText() string
}

// BlockExpandState is implemented by expandable items that can report
// whether they currently have anything to expand and whether they are
// expanded. Items that implement [Expandable] but not this interface are
// treated as always expandable and collapsed by default.
type BlockExpandState interface {
	CanExpand() bool
	Expanded() bool
}

// Thresholds that make a block feel cramped in the transcript and worth
// offering the Maximize reading overlay for. Eleven lines is one more than
// the ten-line collapsed views used by tool cards and thinking blocks; a
// long single line is also awkward to read wrapped inside a card.
const (
	blockMaximizeMinLines = 10
	blockMaximizeMinRunes = 240
)

// BlockMaximizable reports whether text is long enough that opening it in
// the scrollable Maximize overlay helps. It is independent of [Expandable]:
// long plain messages can be maximized even though they have no inline
// collapse state.
func BlockMaximizable(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	if strings.Count(text, "\n")+1 > blockMaximizeMinLines {
		return true
	}
	return utf8.RuneCountInString(text) > blockMaximizeMinRunes
}

// BlockText returns the copyable text of item. It reports false when the
// item has no meaningful text, so callers can omit copy actions rather than
// copying a title or placeholder.
func BlockText(item MessageItem) (string, bool) {
	copyable, ok := item.(BlockCopyable)
	if !ok {
		return "", false
	}
	text := strings.TrimSpace(copyable.BlockText())
	return text, text != ""
}

// BlockExpandable reports whether item can be expanded or collapsed, and
// whether it is currently expanded. The second result is only meaningful
// when the first is true.
func BlockExpandable(item MessageItem) (expandable, expanded bool) {
	if _, ok := item.(Expandable); !ok {
		return false, false
	}
	state, ok := item.(BlockExpandState)
	if !ok {
		return true, false
	}
	return state.CanExpand(), state.Expanded()
}
