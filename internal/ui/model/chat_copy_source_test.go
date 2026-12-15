package model

import (
	"encoding/json"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/sourcemap"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// newCopyChat builds a chat holding one message item at the given size.
func newCopyChat(t *testing.T, item chat.MessageItem, width, height int) *Chat {
	t.Helper()
	c := NewChat(newTestUI().com, config.ScrollbarNever)
	c.SetSize(width, height)
	c.SetMessages(item)
	return c
}

// selectContentRange marks item rows [startLine..endLine] as selected. Columns
// are in message content space: the space the item renders into, after its
// left inset. Pass -1 for a far end to leave it open, like a drag that runs
// past the item.
func selectContentRange(t *testing.T, c *Chat, item chat.MessageItem, startLine, startCol, endLine, endCol int) {
	t.Helper()
	hi, ok := item.(list.Highlightable)
	require.True(t, ok, "item must be highlightable")
	c.mouseDownItem, c.mouseDragItem = 0, 0
	c.mouseDownY, c.mouseDragY = startLine, endLine
	c.mouseDownX, c.mouseDragX = 0, max(endCol, 1)
	if startCol >= 0 {
		startCol += chat.MessageLeftPaddingTotal
	}
	if endCol >= 0 {
		endCol += chat.MessageLeftPaddingTotal
	}
	hi.SetHighlight(startLine, startCol, endLine, endCol)
}

// renderedRows returns item's rendered rows, ANSI stripped and right-trimmed.
func renderedRows(item chat.MessageItem, width int) []string {
	var rendered string
	if rr, ok := item.(list.RawRenderable); ok {
		rendered = rr.RawRender(width)
	} else {
		rendered = item.Render(width)
	}
	lines := strings.Split(rendered, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(ansi.Strip(line), " ")
	}
	return lines
}

// contentBounds returns the first and last rendered rows holding text.
func contentBounds(lines []string) (int, int) {
	first, last := -1, -1
	for i, line := range lines {
		if strings.TrimSpace(line) != "" {
			if first < 0 {
				first = i
			}
			last = i
		}
	}
	return first, last
}

// assistantItem builds a finished assistant message item carrying text.
func assistantItem(t *testing.T, text string) chat.MessageItem {
	t.Helper()
	return chat.NewAssistantMessageItem(newTestUI().com.Styles, &message.Message{
		ID:    "assistant-copy",
		Role:  message.Assistant,
		Parts: []message.ContentPart{message.TextContent{Text: text}},
	})
}

// userItem builds a user message item carrying text.
func userItem(t *testing.T, text string) chat.MessageItem {
	t.Helper()
	return chat.NewUserMessageItem(newTestUI().com.Styles, &message.Message{
		ID:    "user-copy",
		Role:  message.User,
		Parts: []message.ContentPart{message.TextContent{Text: text}},
	}, nil)
}

// bashItem builds a finished Bash tool item carrying command and description.
func bashItem(t *testing.T, command, description string) chat.MessageItem {
	t.Helper()
	input, err := json.Marshal(map[string]string{
		"command":     command,
		"description": description,
	})
	require.NoError(t, err)
	return chat.NewBashToolMessageItem(newTestUI().com.Styles, message.ToolCall{
		ID:       "bash-copy",
		Name:     "bash",
		Input:    string(input),
		Finished: true,
	}, &message.ToolResult{
		ToolCallID: "bash-copy",
		Name:       "bash",
		Content:    "out line",
	}, false, "")
}

// bashCommandRange returns the first and last mapped command rows of a Bash
// item. The item must have rendered at least once.
func bashCommandRange(t *testing.T, item chat.MessageItem) (int, int) {
	t.Helper()
	m := chat.SelectionSourceMapFor(item)
	require.NotNil(t, m, "bash item must expose a command source map")
	first, last := -1, -1
	for i, line := range m.Lines {
		if line.Kind != sourcemap.Content {
			continue
		}
		if first < 0 {
			first = i
		}
		last = i
	}
	require.GreaterOrEqual(t, first, 0, "bash map must cover the command")
	return first, last
}

// TestChatHighlightContentWholeAssistantItemCopiesSource pins that selecting a
// whole message copies its source text exactly, Markdown included, instead of
// the rendered rows.
func TestChatHighlightContentWholeAssistantItemCopiesSource(t *testing.T) {
	t.Parallel()

	source := "# Heading\n\nA paragraph with **bold** text.\n\n- one\n- two\n"
	item := assistantItem(t, source)
	c := newCopyChat(t, item, 60, 20)
	selectContentRange(t, c, item, 0, 0, -1, -1)

	require.Equal(t, strings.TrimSpace(source), c.HighlightContent())
}

// TestChatHighlightContentWholeUserItemCopiesSource covers the user side.
func TestChatHighlightContentWholeUserItemCopiesSource(t *testing.T) {
	t.Parallel()

	source := "first line\nsecond line\n\nan aside"
	item := userItem(t, source)
	c := newCopyChat(t, item, 60, 20)
	selectContentRange(t, c, item, 0, 0, -1, -1)

	require.Equal(t, source, c.HighlightContent())
}

// TestChatHighlightContentWrappedParagraph is the reported symptom: copying a
// wrapped paragraph must not insert newlines at the renderer's wrap points.
func TestChatHighlightContentWrappedParagraph(t *testing.T) {
	t.Parallel()

	// A wide viewport with a paragraph rendered at the message's capped width:
	// the renderer wraps well short of the list width, which is exactly when
	// the width heuristic used to insert false newlines.
	source := "This is a single paragraph of plain prose that the renderer has to wrap several times because the message content is capped at a readable width even when the terminal is much wider. Copying the selection must not turn the renderer's wraps into newlines, because those newlines were never in the text the user or the model wrote. Every one of these sentences keeps flowing on the same logical line no matter how many times the terminal renderer has to break it, which is the whole point of copying selection text."
	item := assistantItem(t, source)
	c := newCopyChat(t, item, 200, 40)
	rows := renderedRows(item, c.list.Width())
	first, last := contentBounds(rows)
	require.Greater(t, last-first, 2, "paragraph must wrap several times to prove the point")
	for _, row := range rows[first:last] {
		require.Less(t, ansi.StringWidth(row), c.list.Width()*3/5,
			"rows must fall below the heuristic threshold to prove the source join fixed this")
	}

	// Stop on the second-to-last content row so the selection is partial.
	selectContentRange(t, c, item, first, 0, last-1, c.list.Width()-1)
	copied := c.HighlightContent()

	require.NotContains(t, copied, "\n", "renderer wraps must not become newlines:\n%s", copied)
	require.Equal(t, strings.Join(rows[first:last], " "), copied)
}

// TestChatHighlightContentSourceParagraphBreak verifies the source's paragraph
// break survives, with renderer margins not multiplying blank lines.
func TestChatHighlightContentSourceParagraphBreak(t *testing.T) {
	t.Parallel()

	source := "First paragraph of some prose that is here.\n\nSecond paragraph that follows it and is long enough to wrap onto two rows."
	item := assistantItem(t, source)
	c := newCopyChat(t, item, 40, 40)
	rows := renderedRows(item, c.list.Width())
	first, last := contentBounds(rows)

	// Find the first row of the second paragraph.
	gap := -1
	for i := first; i <= last; i++ {
		if strings.TrimSpace(rows[i]) == "" {
			gap = i
			break
		}
	}
	require.Greater(t, gap, first, "renderer must leave a blank row between paragraphs")
	second := gap
	for second <= last && strings.TrimSpace(rows[second]) == "" {
		second++
	}
	require.Less(t, second, last, "second paragraph must wrap so the selection stays partial")

	selectContentRange(t, c, item, first, 0, second, c.list.Width()-1)
	copied := c.HighlightContent()

	require.Equal(t,
		strings.Join(rows[first:gap], " ")+"\n\n"+strings.TrimSpace(rows[second]),
		copied,
	)
}

// TestChatHighlightContentSourceCodeBlock verifies code rows are never joined
// with spaces and keep their own lines.
func TestChatHighlightContentSourceCodeBlock(t *testing.T) {
	t.Parallel()

	source := "```go\nfunc main() {\n    computeSomethingLonger(a, b)\n    anotherLongerCall(c, d, e)\n}\n```\n"
	item := assistantItem(t, source)
	c := newCopyChat(t, item, 40, 40)
	rows := renderedRows(item, c.list.Width())
	first, last := contentBounds(rows)
	require.Greater(t, last, first+2, "code block must have several rows")

	selectContentRange(t, c, item, first, 0, last-1, c.list.Width()-1)
	copied := c.HighlightContent()
	require.Equal(t, strings.TrimSpace(strings.Join(rows[first:last], "\n")), copied)
	require.NotContains(t, copied, "} ", "code rows must not be joined with spaces")
}

// TestChatHighlightContentWholeShellItemCopiesBlock pins that shell output is
// copied through the same exact text as the block copy action, not reshaped
// from its rendered rows.
func TestChatHighlightContentWholeShellItemCopiesBlock(t *testing.T) {
	t.Parallel()

	item := chat.NewShellItem(newTestUI().com.Styles, "printf 'line one\\nline two\\n'", "line one\nline two\n", 0)
	c := newCopyChat(t, item, 60, 30)
	selectContentRange(t, c, item, 0, 0, -1, -1)

	text, ok := chat.BlockText(item)
	require.True(t, ok)
	require.Equal(t, text, c.HighlightContent())
	require.Contains(t, text, "line one\nline two")
}

// TestChatHighlightContentPartialShellItemUnchanged pins that the rendered
// rows of tool/shell output are still copied verbatim: no source-aware join
// applies to an item without source text.
func TestChatHighlightContentPartialShellItemUnchanged(t *testing.T) {
	t.Parallel()

	item := chat.NewShellItem(newTestUI().com.Styles, "printf 'long line\\n'", "a line of output that is long enough to look wrapped to the heuristic\nanother line\n", 0)
	c := newCopyChat(t, item, 60, 30)
	rows := renderedRows(item, c.list.Width())
	_, last := contentBounds(rows)

	// Stop before the last content row so this is a partial selection.
	selectContentRange(t, c, item, 0, 0, last-1, c.list.Width()-1)

	rendered := item.RawRender(c.list.Width())
	want := strings.TrimSpace(list.HighlightContent(
		rendered,
		uv.Rect(0, 0, c.list.Width(), len(strings.Split(rendered, "\n"))),
		0, 0, last-1, c.list.Width()-1,
	))
	require.Equal(t, want, c.HighlightContent())
}

// TestChatHighlightContentPartialColumnAcrossWrappedRows verifies a selection
// that starts and ends mid-row maps both columns to the same source flow, so
// the renderer's wrap stays a space.
func TestChatHighlightContentPartialColumnAcrossWrappedRows(t *testing.T) {
	t.Parallel()

	source := strings.Repeat("alpha beta gamma delta ", 5)
	item := assistantItem(t, source)
	c := newCopyChat(t, item, 30, 40)
	rows := renderedRows(item, c.list.Width())
	first, last := contentBounds(rows)
	require.Greater(t, last, first, "paragraph must wrap")

	const startCol, endCol = 3, 6
	selectContentRange(t, c, item, first, startCol, first+1, endCol)
	copied := c.HighlightContent()

	want := strings.TrimSpace(rows[first][startCol:] + " " + rows[first+1][:endCol])
	require.Equal(t, want, copied)
	require.NotContains(t, copied, "\n", "a wrap inside one source line must not become a newline")
}

// TestChatHighlightContentUserHardNewline verifies a user message's real
// newline survives a partial selection.
func TestChatHighlightContentUserHardNewline(t *testing.T) {
	t.Parallel()

	source := "first line of the prompt\nsecond line of the prompt\nthird line of the prompt"
	item := userItem(t, source)
	c := newCopyChat(t, item, 40, 20)
	rows := renderedRows(item, c.list.Width())
	first, _ := contentBounds(rows)

	// Stop before the last line so this is a partial selection, not the
	// whole-item source copy path.
	selectContentRange(t, c, item, first, 0, first+1, c.list.Width()-1)
	require.Equal(t,
		"first line of the prompt\nsecond line of the prompt",
		c.HighlightContent(),
	)
}

// TestChatHighlightContentListMappingExact verifies list items stay on their
// own lines while an item's renderer wraps are joined.
func TestChatHighlightContentListMappingExact(t *testing.T) {
	t.Parallel()

	source := "- first item that is long enough to wrap at this width\n- second item\n- third item"
	item := assistantItem(t, source)
	c := newCopyChat(t, item, 30, 30)
	rows := renderedRows(item, c.list.Width())
	first, last := contentBounds(rows)

	// Select up to the row before the last item so the selection is partial.
	selectContentRange(t, c, item, first, 0, last-1, c.list.Width()-1)
	copied := c.HighlightContent()

	require.Equal(t,
		"• first item that is long enough to wrap at this width\n• second item",
		copied,
	)
}

// TestChatHighlightContentTableFallsBack verifies a renderer-rewritten table
// keeps the rendered-row heuristic instead of fabricating source spans.
func TestChatHighlightContentTableFallsBack(t *testing.T) {
	t.Parallel()

	item := assistantItem(t, "| a | b |\n|---|---|\n| 1 | 2 |")
	c := newCopyChat(t, item, 40, 20)
	rows := renderedRows(item, c.list.Width())
	first, last := contentBounds(rows)
	require.Greater(t, last, first, "table must have several rows")

	selectContentRange(t, c, item, first, 0, last-1, c.list.Width()-1)
	copied := c.HighlightContent()
	require.Contains(t, copied, "│", "table rows keep their rendered shape")

	rendered := item.RawRender(c.list.Width())
	hi := item.(list.Highlightable)
	startLine, startCol, endLine, endCol := hi.Highlight()
	want := strings.TrimSpace(list.HighlightContent(
		rendered,
		uv.Rect(0, 0, c.list.Width(), lipgloss.Height(rendered)),
		startLine, startCol, endLine, endCol,
	))
	require.Equal(t, want, copied)
}

// TestChatHighlightContentNoANSIOrCorruption verifies a mapped partial copy
// never leaks escape sequences, codespan sentinels, or renderer padding.
func TestChatHighlightContentNoANSIOrCorruption(t *testing.T) {
	t.Parallel()

	source := "# Heading\n\nA paragraph with **bold** and `code` that wraps over a few rows.\n\n```go\nfunc main() {}\n```"
	item := assistantItem(t, source)
	c := newCopyChat(t, item, 30, 40)
	rows := renderedRows(item, c.list.Width())
	first, last := contentBounds(rows)

	selectContentRange(t, c, item, first, 0, last-1, c.list.Width()-1)
	copied := c.HighlightContent()
	require.NotContains(t, copied, "\x1b")
	require.NotContains(t, copied, "︎")
	require.NotContains(t, copied, "\u00a0")
}

// TestChatHighlightContentBashWrappedCommand is the reported symptom:
// selecting the wrapped rows of a long Bash command must copy the unwrapped
// command, with no newline inserted at the layout boundary.
func TestChatHighlightContentBashWrappedCommand(t *testing.T) {
	t.Parallel()

	source := `curl -sL --max-time 30 "https://docs.blinko.space/en/plugins/api-reference.md" | grep -i something with words`
	for _, description := range []string{"", "fetch docs"} {
		t.Run("desc="+description, func(t *testing.T) {
			item := bashItem(t, source, description)
			c := newCopyChat(t, item, 60, 30)
			renderedRows(item, c.list.Width())
			first, last := bashCommandRange(t, item)
			require.Greater(t, last, first, "command must wrap at this width")

			selectContentRange(t, c, item, first, 0, last, c.list.Width()-1)
			copied := c.HighlightContent()
			require.Equal(t, source, copied)
			require.NotContains(t, copied, "\n")
		})
	}
}

// TestChatHighlightContentBashMultiline verifies real newlines, blank lines,
// repeated spaces, and quotes survive a partial Bash command copy.
func TestChatHighlightContentBashMultiline(t *testing.T) {
	t.Parallel()

	source := "if true; then\n  echo    \"a  b\"\n\n  echo done\nfi"
	item := bashItem(t, source, "")
	c := newCopyChat(t, item, 40, 30)
	renderedRows(item, c.list.Width())
	first, last := bashCommandRange(t, item)
	require.Greater(t, last, first)

	selectContentRange(t, c, item, first, 0, last, c.list.Width()-1)
	copied := c.HighlightContent()
	require.Equal(t, source, copied)
	require.Contains(t, copied, "\n\n", "blank command line must survive")
	require.Contains(t, copied, "echo    \"a  b\"")
}

// TestChatHighlightContentBashPartialColumns verifies a selection starting
// and ending mid-row maps the selected columns to the wrapped command source.
func TestChatHighlightContentBashPartialColumns(t *testing.T) {
	t.Parallel()

	source := `curl -sL --max-time 30 "https://docs.blinko.space/en/plugins/api-reference.md" | grep -i something with words`
	item := bashItem(t, source, "")
	c := newCopyChat(t, item, 60, 30)
	rows := renderedRows(item, c.list.Width())
	first, last := bashCommandRange(t, item)
	require.GreaterOrEqual(t, last, first+2, "command must wrap onto at least three rows")

	startRow := first + 1
	startCol := strings.Index(rows[startRow], `"https`)
	require.GreaterOrEqual(t, startCol, 0)
	endCol := strings.Index(rows[last], " |")
	require.Greater(t, endCol, 0)

	selectContentRange(t, c, item, startRow, startCol, last, endCol)
	copied := c.HighlightContent()
	require.Equal(t, `"https://docs.blinko.space/en/plugins/api-reference.md"`, copied)
	require.NotContains(t, copied, "\n")
}

// TestChatHighlightContentBashUnmappedFallback verifies a selection touching
// header or body rows keeps the rendered-row heuristic instead of mis-mapping.
func TestChatHighlightContentBashUnmappedFallback(t *testing.T) {
	t.Parallel()

	source := `curl -sL --max-time 30 "https://docs.blinko.space/en/plugins/api-reference.md" | grep -i something`
	item := bashItem(t, source, "fetch docs")
	c := newCopyChat(t, item, 60, 30)
	rows := renderedRows(item, c.list.Width())
	first, last := bashCommandRange(t, item)
	_, bodyLast := contentBounds(rows)
	require.Greater(t, last, first)
	require.Greater(t, bodyLast, last, "card must have an output body below the command")

	fallback := func() string {
		rendered := item.RawRender(c.list.Width())
		hi := item.(list.Highlightable)
		startLine, startCol, endLine, endCol := hi.Highlight()
		return strings.TrimSpace(list.HighlightContent(
			rendered,
			uv.Rect(0, 0, c.list.Width(), lipgloss.Height(rendered)),
			startLine, startCol, endLine, endCol,
		))
	}

	selectContentRange(t, c, item, 0, 0, last, c.list.Width()-1)
	copied := c.HighlightContent()
	require.Equal(t, fallback(), copied)
	require.Contains(t, copied, "Bash")

	selectContentRange(t, c, item, first, 0, bodyLast, c.list.Width()-1)
	copied = c.HighlightContent()
	require.Equal(t, fallback(), copied)
	require.Contains(t, copied, "out line")
}

// TestChatHighlightContentWholeBashItemCopiesBlock verifies whole-card copy
// still uses the item's BlockText source.
func TestChatHighlightContentWholeBashItemCopiesBlock(t *testing.T) {
	t.Parallel()

	source := `curl -sL --max-time 30 "https://docs.blinko.space/en/plugins/api-reference.md" | grep -i something`
	item := bashItem(t, source, "fetch docs")
	c := newCopyChat(t, item, 60, 30)
	selectContentRange(t, c, item, 0, 0, -1, -1)

	text, ok := chat.BlockText(item)
	require.True(t, ok)
	require.Equal(t, text, c.HighlightContent())
	require.Contains(t, text, "## Bash Tool Call")
}

// TestChatHighlightContentBashNoANSIOrCorruption verifies a mapped partial
// copy of a wrapped Bash command never leaks escape sequences or padding.
func TestChatHighlightContentBashNoANSIOrCorruption(t *testing.T) {
	t.Parallel()

	source := `printf 'a  b   "c"' && echo "done"`
	item := bashItem(t, source, "")
	c := newCopyChat(t, item, 30, 30)
	renderedRows(item, c.list.Width())
	first, last := bashCommandRange(t, item)
	selectContentRange(t, c, item, first, 0, last, c.list.Width()-1)
	copied := c.HighlightContent()
	require.Equal(t, source, copied)
	require.NotContains(t, copied, "\x1b")
	require.NotContains(t, copied, "\u00a0")
}
