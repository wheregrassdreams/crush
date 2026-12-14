package chat

import "github.com/charmbracelet/crush/internal/ui/list"

// SelectionSource is implemented by message items whose rendered rows are a
// wrapped rendering of plain source text, such as a Markdown message body.
//
// The selection copy path uses the source to tell a renderer word wrap apart
// from a real newline. Renderers wrap to their own content width (which is
// often narrower than the viewport, and narrower still inside indented
// blocks), so guessing from row widths alone inserts false newlines. Items
// whose rendered output is not a plain rendering of source text — tool cards
// with diffs, image sections — do not implement this interface and keep the
// heuristic join of their rendered rows.
type SelectionSource interface {
	// SourceText returns the text the item's rows were rendered from. An
	// empty string means there is no source text to consult.
	SourceText() string
}

// SelectionSourceText returns the source text behind item's rendered rows, or
// "" when item does not expose one.
func SelectionSourceText(item list.Item) string {
	source, ok := item.(SelectionSource)
	if !ok {
		return ""
	}
	return source.SourceText()
}
