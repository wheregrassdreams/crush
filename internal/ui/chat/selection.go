package chat

import (
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/sourcemap"
)

// SelectionSourceMapper is implemented by message items whose rendered rows
// carry a row-to-source mapping, such as a Markdown message body.
//
// The selection copy path uses the mapping to tell a renderer word wrap apart
// from a real newline. Renderers wrap to their own content width, often
// narrower than the viewport and narrower still inside indented blocks, so
// guessing from row widths alone inserts false newlines. Items whose rendered
// output is not a plain rendering of source text — tool cards with diffs,
// image sections, tables — either omit a mapping for those rows or do not
// implement this interface at all; they keep the rendered-row heuristic.
type SelectionSourceMapper interface {
	// SelectionSourceMap returns the mapping for the item's current render,
	// or nil when it has none. The returned map's row indices are relative
	// to the item's RawRender output.
	SelectionSourceMap() *sourcemap.Map
}

// sourceMapKey identifies the render a cached map was built from.
type sourceMapKey struct {
	out   string
	src   string
	width int
}

// SelectionSourceMapFor returns the source map for item's rendered rows, or
// nil when item does not expose one.
func SelectionSourceMapFor(item list.Item) *sourcemap.Map {
	mapper, ok := item.(SelectionSourceMapper)
	if !ok {
		return nil
	}
	return mapper.SelectionSourceMap()
}
