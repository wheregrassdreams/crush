package model

import (
	"image"
	"time"
	"unicode"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/mouse"
)

// composerPointerState tracks multi-click detection for the composer
// textarea. It is deliberately separate from the chat's click state: the
// two surfaces can be clicked in the same second and must not share a click
// count.
type composerPointerState struct {
	last time.Time
	x, y int
	// count is the current run of clicks at the same cell.
	count int
	// dragging reports whether a single click owns the pointer and should
	// extend the selection as it moves. A double or triple click selects a
	// unit outright and leaves this false so a small wobble cannot turn the
	// word or line selection into an arbitrary drag.
	dragging bool
}

// composerAttachmentsRect is the compact image preview strip at the top of
// the editor. It is empty when the strip is hidden (no images, no terminal
// graphics support, or too narrow for a useful tile).
func (m *UI) composerAttachmentsRect() image.Rectangle {
	if m.attachments == nil || m.layout.editor.Empty() {
		return image.Rectangle{}
	}
	images := m.composerImagePreviewAttachments(m.textarea.Value())
	h := m.attachments.ComposerHeight(m.editorContentWidth(), images)
	if h <= 0 {
		return image.Rectangle{}
	}
	return image.Rectangle{
		Min: m.layout.editor.Min,
		Max: image.Pt(m.layout.editor.Max.X, min(m.layout.editor.Min.Y+h, m.layout.editor.Max.Y)),
	}
}

// composerTextareaRect is the textarea cell rectangle below the attachment
// band. Coordinates in its events are the textarea-local coordinates its
// selection API expects.
func (m *UI) composerTextareaRect() image.Rectangle {
	if m.layout.editor.Empty() || m.textarea.Height() <= 0 {
		return image.Rectangle{}
	}
	origin := image.Pt(m.layout.editor.Min.X,
		m.layout.editor.Min.Y+m.editorAttachmentsHeight()+m.bangWarningHeight())
	return image.Rectangle{
		Min: origin,
		Max: image.Pt(m.layout.editor.Max.X, min(origin.Y+m.textarea.Height(), m.layout.editor.Max.Y)),
	}
}

// registerComposerMouseRegions publishes the composer textarea and the
// compact image strip as router regions. Keeping both on the router means
// the press that selects text cannot also be seen by the chat, and a press on
// the image strip cannot start a text selection.
func (m *UI) registerComposerMouseRegions(r *mouse.Router) {
	// An inline editor replaces the composer and owns its own pointer
	// handling, so neither region may sit on top of it.
	if m.activeInline != nil {
		return
	}

	if rect := m.composerTextareaRect(); !rect.Empty() {
		r.Push(mouse.Region{
			ID:   "composer-textarea",
			Rect: rect,
			Press: func(e mouse.Event) tea.Cmd {
				return m.composerTextareaPress(e)
			},
			Drag: func(e mouse.Event) {
				m.composerTextareaDrag(e)
			},
			Release: func(mouse.Event) tea.Cmd {
				m.composerTextareaRelease()
				return nil
			},
		})
	}

	if rect := m.composerAttachmentsRect(); !rect.Empty() {
		r.Push(mouse.Region{
			ID:   "composer-attachments",
			Rect: rect,
			Press: func(e mouse.Event) tea.Cmd {
				return m.composerAttachmentsPress(e)
			},
		})
	}
}

// composerTextareaPress starts a selection, or resolves a double/triple
// click into a word or line selection. The click count is local to the
// textarea so it cannot collide with clicks in the transcript. Clicking a
// bound image token opens the shared image preview instead of selecting it.
func (m *UI) composerTextareaPress(e mouse.Event) tea.Cmd {
	m.clearChatHover()
	if m.chat != nil {
		m.chat.ClearMessageFocus()
	}
	cmd := m.handleClickFocus(tea.MouseClickMsg(e.Mouse))
	if previewCmd := m.composerTokenClickPreviewAt(e.Point.X, e.Point.Y); previewCmd != nil {
		return tea.Batch(cmd, previewCmd)
	}

	now := time.Now()
	if now.Sub(m.composerMouse.last) <= doubleClickThreshold &&
		abs(e.Point.X-m.composerMouse.x) <= clickTolerance &&
		abs(e.Point.Y-m.composerMouse.y) <= clickTolerance {
		m.composerMouse.count++
	} else {
		m.composerMouse.count = 1
	}
	m.composerMouse.last = now
	m.composerMouse.x = e.Point.X
	m.composerMouse.y = e.Point.Y

	switch m.composerMouse.count {
	case 1:
		// A plain click positions the caret and arms a drag selection.
		m.composerMouse.dragging = true
		m.textarea.BeginSelection(e.Point.X, e.Point.Y)
	case 2:
		// Double click selects the word under the pointer. Disarm the
		// drag so motion cannot replace that unit with a free selection.
		m.composerMouse.dragging = false
		m.selectComposerWord(e.Point.X, e.Point.Y)
	case 3:
		// Triple click selects the whole logical line. A logical line is
		// the editor-appropriate unit here: it survives soft wrapping and
		// matches what the caret's line motions move over. Reset the run
		// so a fourth click starts over as a single click.
		m.composerMouse.dragging = false
		m.selectComposerLine(e.Point.X, e.Point.Y)
		m.composerMouse.count = 0
	}
	return cmd
}

// composerTextareaDrag extends an armed single-click selection. The router
// keeps delivering motion to the captured region even outside it. A drag
// past the top or bottom edge scrolls the draft one visible line and keeps
// the selection head pinned to the edge cell, so the selection grows with
// the scrolled content.
//
// The textarea exposes no scroll setter, so the scroll step reuses the
// cursor motions it does expose: extend to the visible edge line, move the
// cursor one line beyond it (which makes the textarea reposition its own
// viewport), then extend to the new edge cell. ExtendSelection rewrites the
// cursor and selection head from that cell, leaving the anchor intact.
func (m *UI) composerTextareaDrag(e mouse.Event) {
	if !m.composerMouse.dragging {
		return
	}
	height := m.textarea.Height()
	if height <= 0 {
		m.textarea.ExtendSelection(e.Point.X, e.Point.Y)
		return
	}
	if e.Point.Y < 0 || e.Point.Y >= height {
		// The textarea only populates its internal viewport from View;
		// sync it before asking a cursor motion to scroll, so a drag
		// before the first paint still scrolls.
		_ = m.textarea.View()
	}
	switch {
	case e.Point.Y < 0:
		m.textarea.ExtendSelection(e.Point.X, 0)
		m.textarea.CursorUp()
		m.textarea.ExtendSelection(e.Point.X, 0)
	case e.Point.Y >= height:
		bottom := height - 1
		m.textarea.ExtendSelection(e.Point.X, bottom)
		m.textarea.CursorDown()
		m.textarea.ExtendSelection(e.Point.X, bottom)
	default:
		m.textarea.ExtendSelection(e.Point.X, e.Point.Y)
	}
}

// composerTextareaRelease finishes the gesture. Word and line selections
// were already finalized by their click handler; a plain click's zero-width
// selection is dropped here.
func (m *UI) composerTextareaRelease() {
	if !m.composerMouse.dragging {
		return
	}
	m.composerMouse.dragging = false
	m.textarea.EndSelection()
}

// composerAttachmentsPress opens the preview overlay when a compact image
// tile is clicked. Tiles carry no captions or remove buttons.
func (m *UI) composerAttachmentsPress(e mouse.Event) tea.Cmd {
	m.clearChatHover()
	if m.chat != nil {
		m.chat.ClearMessageFocus()
	}
	cmd := m.handleClickFocus(tea.MouseClickMsg(e.Mouse))
	if imageIndex := m.attachments.ComposerImageAt(e.Point.X, e.Point.Y); imageIndex >= 0 {
		cmd = tea.Batch(cmd, m.openComposerImagePreview(imageIndex))
	}
	return cmd
}

// composerTokenClickPreviewAt opens the preview overlay when a click lands on
// a bound inline image token in the textarea.
func (m *UI) composerTokenClickPreviewAt(x, y int) tea.Cmd {
	if m.attachments == nil || len(m.composerTokens) == 0 {
		return nil
	}
	pos := m.textarea.PositionAt(x, y)
	lines := m.composerLines()
	if pos.Row < 0 || pos.Row >= len(lines) {
		return nil
	}
	for _, span := range lineTokenSpans(lines[pos.Row], m.boundComposerTokenLabels()) {
		if pos.Col < span.Start || pos.Col >= span.End {
			continue
		}
		labelToID := make(map[string]uint64, len(m.composerTokens))
		for id, label := range m.composerTokens {
			labelToID[label] = id
		}
		id, ok := labelToID[span.Label]
		if !ok {
			return nil
		}
		for i, att := range m.composerImagePreviewAttachments(m.textarea.Value()) {
			if att.StagingID == id {
				return m.openComposerImagePreview(i)
			}
		}
		return nil
	}
	return nil
}

// selectComposerWord selects the space-delimited word at a textarea-local
// point. Whitespace has no word, so a double click there just places the
// caret.
func (m *UI) selectComposerWord(x, y int) {
	pos := m.textarea.PositionAt(x, y)
	lines := m.composerLines()
	if pos.Row < 0 || pos.Row >= len(lines) {
		m.textarea.BeginSelection(x, y)
		m.textarea.EndSelection()
		return
	}
	start, end, ok := wordRangeAt(lines[pos.Row], pos.Col)
	if !ok {
		m.textarea.BeginSelection(x, y)
		m.textarea.EndSelection()
		return
	}
	m.selectComposerRange(pos.Row, start, pos.Row, end, x, y)
}

// selectComposerLine selects the entire logical line at a textarea-local
// point, including any soft-wrapped continuation rows.
func (m *UI) selectComposerLine(x, y int) {
	pos := m.textarea.PositionAt(x, y)
	lines := m.composerLines()
	if pos.Row < 0 || pos.Row >= len(lines) {
		return
	}
	m.selectComposerRange(pos.Row, 0, pos.Row, len(lines[pos.Row]), x, y)
}

// selectComposerRange turns buffer positions into the textarea-local points
// its mouse selection API accepts. fallback is the clicked point, used when
// a boundary is not on a visible row (the textarea exposes no inverse
// coordinate mapping).
func (m *UI) selectComposerRange(startRow, startCol, endRow, endCol, fallbackX, fallbackY int) {
	m.textarea.ClearSelection()

	start, ok := m.textareaPointAt(textarea.Position{Row: startRow, Col: startCol})
	if !ok {
		m.textarea.BeginSelection(fallbackX, fallbackY)
		m.textarea.EndSelection()
		return
	}
	end, ok := m.textareaPointAt(textarea.Position{Row: endRow, Col: endCol})
	if !ok {
		m.textarea.BeginSelection(start.X, start.Y)
		m.textarea.EndSelection()
		return
	}
	m.textarea.BeginSelection(start.X, start.Y)
	m.textarea.ExtendSelection(end.X, end.Y)
	m.textarea.EndSelection()
}

// textareaPointAt finds a textarea-local cell that PositionAt maps to the
// given buffer position. The textarea can map cells to positions but not
// positions back to cells, so this scans the visible rows. Boundaries
// scrolled out of view are reported as not found.
func (m *UI) textareaPointAt(pos textarea.Position) (image.Point, bool) {
	width := max(m.layout.editor.Dx(), m.textarea.Width())
	height := m.textarea.Height()
	for y := range height {
		for x := range width {
			if m.textarea.PositionAt(x, y) == pos {
				return image.Pt(x, y), true
			}
		}
	}
	return image.Point{}, false
}

// composerLines returns the textarea buffer split into logical lines.
func (m *UI) composerLines() [][]rune {
	value := m.textarea.Value()
	lines := make([][]rune, 0, 1)
	start := 0
	for i, r := range value {
		if r == '\n' {
			lines = append(lines, []rune(value[start:i]))
			start = i + 1
		}
	}
	return append(lines, []rune(value[start:]))
}

// wordRangeAt returns the half-open rune range of the space-delimited word
// containing col. It returns ok false on whitespace or an empty line.
func wordRangeAt(line []rune, col int) (start, end int, ok bool) {
	if len(line) == 0 {
		return 0, 0, false
	}
	idx := col
	if idx >= len(line) {
		idx = len(line) - 1
	}
	if idx < 0 {
		idx = 0
	}
	if unicode.IsSpace(line[idx]) {
		// A click on the boundary after a word belongs to the word when the
		// caret was placed at its end by PositionAt.
		if idx == 0 || unicode.IsSpace(line[idx-1]) {
			return 0, 0, false
		}
		idx--
	}
	start, end = idx, idx+1
	for start > 0 && !unicode.IsSpace(line[start-1]) {
		start--
	}
	for end < len(line) && !unicode.IsSpace(line[end]) {
		end++
	}
	return start, end, true
}
