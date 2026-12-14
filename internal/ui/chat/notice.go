package chat

import (
	"fmt"
	"strings"
	"sync/atomic"

	"charm.land/lipgloss/v2"

	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/ui/util"
)

// noticeSeq keeps local notice IDs unique within a process.
var noticeSeq atomic.Uint64

// NoticeItem renders a local, non-destructive note in the chat, such as the
// /agent identity report. It is created by the frontend, never by the agent
// or the session store, and it disappears with the chat like any other item.
type NoticeItem struct {
	*list.Versioned
	*cachedMessageItem

	id   string
	text string
	sty  *styles.Styles
}

var _ MessageItem = (*NoticeItem)(nil)

// NewNoticeItem creates a local notice item carrying text. The text may
// contain newlines; each line is wrapped to the available width.
func NewNoticeItem(sty *styles.Styles, text string) *NoticeItem {
	return &NoticeItem{
		Versioned:         list.NewVersioned(),
		cachedMessageItem: &cachedMessageItem{},
		id:                fmt.Sprintf("notice-%d", noticeSeq.Add(1)),
		text:              util.SanitizeText(text),
		sty:               sty,
	}
}

// ID implements [MessageItem].
func (n *NoticeItem) ID() string { return n.id }

// BlockText implements [BlockCopyable]. A notice is local prose, so copying
// it is useful.
func (n *NoticeItem) BlockText() string {
	return n.text
}

// SourceText implements [SelectionSource]. The notice is wrapped as plain
// text, so the source is exactly what the rows were wrapped from.
func (n *NoticeItem) SourceText() string {
	return n.text
}

// RawRender implements [list.RawRenderable].
func (n *NoticeItem) RawRender(width int) string {
	innerWidth := max(0, width-MessageLeftPaddingTotal)
	if content, _, ok := n.getCachedRender(innerWidth); ok {
		return content
	}
	text := util.SanitizeText(n.text)
	content := n.sty.Messages.NoContent.Width(max(0, innerWidth)).Render(text)
	n.setCachedRender(content, innerWidth, lipgloss.Height(content))
	return content
}

// Render implements [list.Item]. It indents every line the way the assistant
// info footer does, so the note sits in the transcript without a bubble.
func (n *NoticeItem) Render(width int) string {
	if cached, ok := n.getCachedPrefixedRender(width, 0); ok {
		return cached
	}
	prefix := n.sty.Messages.SectionHeader.Render()
	lines := strings.Split(n.RawRender(width), "\n")
	for i, line := range lines {
		lines[i] = prefix + line
	}
	out := strings.Join(lines, "\n")
	n.setCachedPrefixedRender(out, width, 0)
	return out
}
