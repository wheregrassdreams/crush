package model

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/message"
)

// Composer attachment tokens bind staged attachments to atomic inline
// labels: images use [Image #N], large pasted text uses
// [Pasted text #N +X lines], audio uses [Audio #N: name], and other files use
// [File #N: name]. Every token is bound to its attachment StagingID; submit
// order follows token position, pasted-text tokens expand inline, and
// image/file/audio tokens stay as prompt references (images also drive the
// workspace image strategy and @path fallback, while file/audio attachments
// append their @path lines).
const (
	// composerImageTokenPrefix is the literal prefix of [Image #N] tokens.
	composerImageTokenPrefix = "[Image #"
	// composerPastedTextTokenPrefix is the literal prefix of pasted-text
	// attachment tokens: [Pasted text #N +X lines].
	composerPastedTextTokenPrefix = "[Pasted text #"
)

var (
	composerImageTokenPattern  = regexp.MustCompile(`\[Image #(\d+)\]`)
	composerPastedTokenPattern = regexp.MustCompile(`\[Pasted text #(\d+) \+[0-9]+ lines\]`)
	composerFileTokenPattern   = regexp.MustCompile(`\[File #(\d+): [^\]]*\]`)
	composerAudioTokenPattern  = regexp.MustCompile(`\[Audio #(\d+): [^\]]*\]`)
)

// composerTokenSpan is one occurrence of a bound inline attachment token on a
// logical line, with rune columns relative to that line.
type composerTokenSpan struct {
	Label string
	Start int
	End   int
}

// boundComposerTokenLabels returns the set of token labels currently bound to
// staged attachments.
func (m *UI) boundComposerTokenLabels() map[string]bool {
	if len(m.composerTokens) == 0 {
		return nil
	}
	labels := make(map[string]bool, len(m.composerTokens))
	for _, label := range m.composerTokens {
		labels[label] = true
	}
	return labels
}

// clearComposerTokens drops all token bindings; callers clear the composer
// text and attachments at the same time.
func (m *UI) clearComposerTokens() {
	m.composerTokens = nil
}

// nextComposerTokenNumber picks the smallest positive token number of a kind
// not already present in the draft or bound labels, so literal tokens typed
// by the user are never silently rebound.
func (m *UI) nextComposerTokenNumber(value string, pattern *regexp.Regexp) int {
	used := make(map[int]bool)
	for _, match := range pattern.FindAllStringSubmatch(value, -1) {
		if len(match) < 2 {
			continue
		}
		if n, err := strconv.Atoi(match[1]); err == nil && n > 0 {
			used[n] = true
		}
	}
	for _, label := range m.composerTokens {
		for _, match := range pattern.FindAllStringSubmatch(label, -1) {
			if len(match) < 2 {
				continue
			}
			if n, err := strconv.Atoi(match[1]); err == nil && n > 0 {
				used[n] = true
			}
		}
	}
	for n := 1; ; n++ {
		if !used[n] {
			return n
		}
	}
}

// pastedTextLineCount returns the number of lines in pasted content for the
// token label. A single trailing newline does not add an extra empty line.
func pastedTextLineCount(content []byte) int {
	if len(content) == 0 {
		return 0
	}
	text := string(content)
	lines := strings.Count(text, "\n") + 1
	if strings.HasSuffix(text, "\n") && lines > 1 {
		lines--
	}
	return lines
}

// composerTokenDisplayName returns a compact, bracket-free basename for
// file/audio tokens.
func composerTokenDisplayName(att message.Attachment, fallback string) string {
	name := att.FileName
	if name == "" && att.FilePath != "" {
		name = filepath.Base(att.FilePath)
	}
	if name == "" || name == "." || name == "/" {
		name = fallback
	}
	name = strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', '\t', '[', ']':
			return ' '
		}
		return r
	}, name)
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		name = fallback
	}
	runes := []rune(name)
	if len(runes) > 24 {
		name = string(runes[:23]) + "…"
	}
	return name
}

// nextComposerTokenLabel builds a fresh inline token label for att based on
// its kind and the current draft text.
func (m *UI) nextComposerTokenLabel(att message.Attachment, value string) string {
	switch {
	case att.IsImage():
		n := m.nextComposerTokenNumber(value, composerImageTokenPattern)
		return composerImageTokenPrefix + strconv.Itoa(n) + "]"
	case att.IsPastedText():
		n := m.nextComposerTokenNumber(value, composerPastedTokenPattern)
		return fmt.Sprintf("%s%d +%d lines]", composerPastedTextTokenPrefix, n, pastedTextLineCount(att.Content))
	case att.IsAudio():
		n := m.nextComposerTokenNumber(value, composerAudioTokenPattern)
		return fmt.Sprintf("[Audio #%d: %s]", n, composerTokenDisplayName(att, "audio"))
	default:
		n := m.nextComposerTokenNumber(value, composerFileTokenPattern)
		return fmt.Sprintf("[File #%d: %s]", n, composerTokenDisplayName(att, "file"))
	}
}

// insertComposerToken binds a staged attachment to a fresh inline token and
// inserts that token at the composer caret. It reports whether a token was
// inserted.
func (m *UI) insertComposerToken(attachmentID uint64, att message.Attachment) bool {
	if m.attachments == nil || attachmentID == 0 {
		return false
	}
	if m.composerTokens == nil {
		m.composerTokens = make(map[uint64]string)
	}
	label := m.nextComposerTokenLabel(att, m.textarea.Value())
	m.composerTokens[attachmentID] = label
	m.textarea.InsertString(label)
	return true
}

// lineTokenSpans returns the bound token spans on one logical line.
func lineTokenSpans(line []rune, bound map[string]bool) []composerTokenSpan {
	if len(bound) == 0 || len(line) == 0 {
		return nil
	}
	var spans []composerTokenSpan
	for i := 0; i < len(line); i++ {
		if line[i] != '[' {
			continue
		}
		span, ok := tokenAtRunes(line, i, bound)
		if !ok {
			continue
		}
		spans = append(spans, span)
		i = span.End - 1
	}
	return spans
}

// tokenAtRunes matches any bound token starting at runes[i].
func tokenAtRunes(runes []rune, i int, labels map[string]bool) (composerTokenSpan, bool) {
	if len(labels) == 0 || i < 0 || i >= len(runes) || runes[i] != '[' {
		return composerTokenSpan{}, false
	}
	j := i + 1
	for j < len(runes) && runes[j] != ']' {
		j++
	}
	if j >= len(runes) {
		return composerTokenSpan{}, false
	}
	label := string(runes[i : j+1])
	if !labels[label] {
		return composerTokenSpan{}, false
	}
	return composerTokenSpan{Label: label, Start: i, End: j + 1}, true
}

// composerCursorOffset returns the cursor as a rune offset into Value().
func (m *UI) composerCursorOffset() int {
	if m.textarea.Line() < 0 {
		return 0
	}
	return m.composerPositionOffset(m.textarea.Line(), m.textarea.Column())
}

// composerPositionOffset converts a logical (row, col) position into a rune
// offset into Value().
func (m *UI) composerPositionOffset(row, col int) int {
	lines := m.composerLines()
	if len(lines) == 0 {
		return 0
	}
	row = clampComposerInt(row, 0, len(lines)-1)
	offset := 0
	for i := 0; i < row; i++ {
		offset += len(lines[i]) + 1
	}
	return offset + clampComposerInt(col, 0, len(lines[row]))
}

// setComposerCursor moves the caret to a logical (row, col) position. The
// stock textarea exposes no row/col setter, so it moves by line relative
// motions and then sets the column on the target row.
func (m *UI) setComposerCursor(row, col int) {
	lines := m.composerLines()
	if len(lines) == 0 {
		return
	}
	row = clampComposerInt(row, 0, len(lines)-1)
	col = clampComposerInt(col, 0, len(lines[row]))
	current := m.textarea.Line()
	for current > row {
		m.textarea.CursorUp()
		current--
	}
	for current < row {
		m.textarea.CursorDown()
		current++
	}
	m.textarea.SetCursorColumn(col)
}

// setComposerCursorOffset moves the caret to a rune offset into Value().
func (m *UI) setComposerCursorOffset(offset int) {
	runes := []rune(m.textarea.Value())
	offset = clampComposerInt(offset, 0, len(runes))
	row, col := 0, 0
	for i := 0; i < offset; i++ {
		if runes[i] == '\n' {
			row++
			col = 0
		} else {
			col++
		}
	}
	m.setComposerCursor(row, col)
}

// replaceComposerValuePreservingCursor replaces the composer text and puts
// the caret back at the given rune offset, returning the layout command when
// the textarea height changed.
func (m *UI) replaceComposerValuePreservingCursor(value string, cursorOffset int) tea.Cmd {
	prevHeight := m.textarea.Height()
	m.textarea.SetValue(value)
	m.setComposerCursorOffset(cursorOffset)
	return m.handleTextareaHeightChange(prevHeight)
}

// removeComposerTokenLabels removes every occurrence of the given labels
// from value and shifts cursor left for removals before it.
func removeComposerTokenLabels(value string, labels map[string]bool, cursor int) (string, int, bool) {
	if len(labels) == 0 {
		return value, cursor, false
	}
	runes := []rune(value)
	out := make([]rune, 0, len(runes))
	changed := false
	for i := 0; i < len(runes); {
		span, ok := tokenAtRunes(runes, i, labels)
		if ok {
			length := span.End - span.Start
			if i < cursor {
				cursor = max(0, cursor-length)
			}
			i = span.End
			changed = true
			continue
		}
		out = append(out, runes[i])
		i++
	}
	if !changed {
		return value, cursor, false
	}
	return string(out), clampComposerInt(cursor, 0, len(out)), true
}

// syncComposerTokensAfterAttachmentChange removes inline tokens whose bound
// attachment is no longer staged (removed by click, token edit, or reset). It
// returns a layout command when textarea height changed.
func (m *UI) syncComposerTokensAfterAttachmentChange() tea.Cmd {
	if m.attachments == nil || len(m.composerTokens) == 0 {
		return nil
	}
	present := make(map[uint64]bool)
	for _, att := range m.attachments.List() {
		if att.StagingID != 0 {
			present[att.StagingID] = true
		}
	}
	removedLabels := make(map[string]bool)
	for id, label := range m.composerTokens {
		if present[id] {
			continue
		}
		delete(m.composerTokens, id)
		removedLabels[label] = true
	}
	if len(removedLabels) == 0 {
		return nil
	}
	cursor := m.composerCursorOffset()
	newValue, newCursor, changed := removeComposerTokenLabels(m.textarea.Value(), removedLabels, cursor)
	if !changed {
		return nil
	}
	return m.replaceComposerValuePreservingCursor(newValue, newCursor)
}

// reconcileComposerTokensAfterTextEdit detaches attachments whose bound
// inline token disappeared through ordinary editing, paste replacement,
// history recall, or the external editor. Unbound literal tokens are left
// alone as plain text.
func (m *UI) reconcileComposerTokensAfterTextEdit() bool {
	if m.attachments == nil || len(m.composerTokens) == 0 {
		return false
	}
	value := m.textarea.Value()
	removed := false
	for id, label := range m.composerTokens {
		if strings.Contains(value, label) {
			continue
		}
		delete(m.composerTokens, id)
		if m.attachments.RemoveByID(id) {
			removed = true
		}
	}
	if removed {
		m.invalidateFrames()
		m.updateLayoutAndSize()
	}
	return removed
}

// composerSelectionTokenRange returns the selection range expanded to include
// every bound token it touches, plus whether any token intersected it. The
// returned offsets index runes in Value().
func (m *UI) composerSelectionTokenRange() (start, end int, intersects bool) {
	selStart, selEnd, ok := m.textarea.Selection()
	if !ok {
		return 0, 0, false
	}
	origStart := m.composerPositionOffset(selStart.Row, selStart.Col)
	origEnd := m.composerPositionOffset(selEnd.Row, selEnd.Col)
	start, end = origStart, origEnd
	bound := m.boundComposerTokenLabels()
	if len(bound) == 0 {
		return start, end, false
	}
	lines := m.composerLines()
	lineStart := 0
	for _, line := range lines {
		for _, span := range lineTokenSpans(line, bound) {
			tokStart := lineStart + span.Start
			tokEnd := lineStart + span.End
			if tokStart < origEnd && tokEnd > origStart {
				intersects = true
				start = min(start, tokStart)
				end = max(end, tokEnd)
			}
		}
		lineStart += len(line) + 1
	}
	return start, end, intersects
}

// deleteComposerSelection removes the active selection, expanding it to whole
// bound tokens when the selection only partially covers a token.
func (m *UI) deleteComposerSelection() (handled bool, cmd tea.Cmd) {
	start, end, intersects := m.composerSelectionTokenRange()
	if !intersects {
		return false, nil
	}
	runes := []rune(m.textarea.Value())
	start = clampComposerInt(start, 0, len(runes))
	end = clampComposerInt(end, start, len(runes))
	newValue := string(append(append([]rune{}, runes[:start]...), runes[end:]...))
	cmd = m.replaceComposerValuePreservingCursor(newValue, start)
	m.reconcileComposerTokensAfterTextEdit()
	return true, cmd
}

// cutComposerSelection removes the active selection and returns the text that
// was cut. A selection overlapping a bound token is expanded to the whole
// token so tokens can never be sliced in half.
func (m *UI) cutComposerSelection() (cut string, changed bool, cmd tea.Cmd) {
	start, end, intersects := m.composerSelectionTokenRange()
	if !intersects {
		start, end, _ = m.composerSelectionRange()
	}
	runes := []rune(m.textarea.Value())
	start = clampComposerInt(start, 0, len(runes))
	end = clampComposerInt(end, start, len(runes))
	if start == end {
		return "", false, nil
	}
	cut = string(runes[start:end])
	newValue := string(append(append([]rune{}, runes[:start]...), runes[end:]...))
	cmd = m.replaceComposerValuePreservingCursor(newValue, start)
	m.reconcileComposerTokensAfterTextEdit()
	return cut, true, cmd
}

// composerSelectionRange returns the active selection's rune offsets even
// when it does not intersect a token.
func (m *UI) composerSelectionRange() (start, end int, ok bool) {
	selStart, selEnd, ok := m.textarea.Selection()
	if !ok {
		return 0, 0, false
	}
	return m.composerPositionOffset(selStart.Row, selStart.Col),
		m.composerPositionOffset(selEnd.Row, selEnd.Col), true
}

// handleComposerTokenEditKey intercepts deletes that touch a bound token so
// the token and its attachment are removed as one unit. It returns
// handled=true when it consumed the key.
func (m *UI) handleComposerTokenEditKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	if len(m.composerTokens) == 0 || m.attachments == nil {
		return false, nil
	}
	key := msg.String()
	backward := key == "backspace" || key == "ctrl+h"
	forward := key == "delete" || key == "ctrl+d"
	if !backward && !forward {
		return false, nil
	}
	if m.textarea.HasSelection() {
		return m.deleteComposerSelection()
	}
	row := m.textarea.Line()
	lines := m.composerLines()
	if row < 0 || row >= len(lines) {
		return false, nil
	}
	col := m.textarea.Column()
	spans := lineTokenSpans(lines[row], m.boundComposerTokenLabels())
	for _, span := range spans {
		var hit bool
		if backward {
			hit = col > span.Start && col <= span.End
		} else {
			hit = col >= span.Start && col < span.End
		}
		if !hit {
			continue
		}
		lineStart := 0
		for i := 0; i < row; i++ {
			lineStart += len(lines[i]) + 1
		}
		cursor := m.composerCursorOffset()
		start := lineStart + span.Start
		length := span.End - span.Start
		runes := []rune(m.textarea.Value())
		newValue := string(append(append([]rune{}, runes[:start]...), runes[start+length:]...))
		newCursor := cursor
		switch {
		case cursor > start+length:
			newCursor = cursor - length
		default:
			newCursor = start
		}
		cmd := m.replaceComposerValuePreservingCursor(newValue, newCursor)
		m.reconcileComposerTokensAfterTextEdit()
		return true, cmd
	}
	return false, nil
}

// snapComposerCursorOutsideTokens keeps the caret out of the interior of a
// bound token, snapping to the edge nearest the direction of travel for
// atomic token caret behavior.
func (m *UI) snapComposerCursorOutsideTokens(prevLine, prevCol int) {
	if m.textarea.HasSelection() || len(m.composerTokens) == 0 {
		return
	}
	row := m.textarea.Line()
	lines := m.composerLines()
	if row < 0 || row >= len(lines) {
		return
	}
	col := m.textarea.Column()
	for _, span := range lineTokenSpans(lines[row], m.boundComposerTokenLabels()) {
		if col <= span.Start || col >= span.End {
			continue
		}
		target := span.Start
		switch {
		case row != prevLine:
			switch {
			case prevCol >= span.End:
				target = span.End
			case prevCol <= span.Start:
				target = span.Start
			case prevCol-span.Start < span.End-prevCol:
				target = span.Start
			default:
				target = span.End
			}
		case col > prevCol:
			target = span.End
		case col < prevCol:
			target = span.Start
		}
		m.textarea.SetCursorColumn(target)
		return
	}
}

// orderedComposerAttachments returns the staged attachments ordered so every
// attachment follows the appearance order of its bound inline token.
// Attachments without a token (or with no token bindings at all) keep their
// staged order after bound attachments.
func (m *UI) orderedComposerAttachments(value string) []message.Attachment {
	if m.attachments == nil {
		return nil
	}
	list := append([]message.Attachment(nil), m.attachments.List()...)
	if len(m.composerTokens) == 0 || len(list) == 0 {
		return list
	}
	positions := make(map[uint64]int, len(m.composerTokens))
	for id, label := range m.composerTokens {
		if idx := strings.Index(value, label); idx >= 0 {
			positions[id] = idx
		}
	}
	if len(positions) == 0 {
		return list
	}
	const unbound = int(^uint(0) >> 1)
	posOf := func(att message.Attachment) int {
		if pos, ok := positions[att.StagingID]; ok {
			return pos
		}
		return unbound
	}
	sort.SliceStable(list, func(i, j int) bool {
		return posOf(list[i]) < posOf(list[j])
	})
	return list
}

// orderedComposerImageAttachments returns the staged image attachments in
// inline-token appearance order.
func (m *UI) orderedComposerImageAttachments(value string) []message.Attachment {
	all := m.orderedComposerAttachments(value)
	images := make([]message.Attachment, 0, len(all))
	for _, att := range all {
		if att.IsImage() {
			images = append(images, att)
		}
	}
	return images
}

// composerImagePreviewAttachments returns the ordered image attachments that
// can be rendered in the compact strip and the preview overlay.
func (m *UI) composerImagePreviewAttachments(value string) []message.Attachment {
	images := m.orderedComposerImageAttachments(value)
	out := make([]message.Attachment, 0, len(images))
	for _, att := range images {
		if len(att.Content) == 0 {
			continue
		}
		out = append(out, att)
	}
	return out
}

// expandComposerPastedText replaces bound pasted-text tokens with their full
// content and drops the virtual pasted-text attachments from the outbound
// attachment list, so agents receive the text inline and never a dangling
// @paste_N.txt reference. Other attachments pass through in token order.
func (m *UI) expandComposerPastedText(value string, ordered []message.Attachment) (string, []message.Attachment) {
	if len(ordered) == 0 {
		return value, ordered
	}
	type promptReplacement struct {
		start, end int
		content    string
	}
	var replacements []promptReplacement
	var trailing []string
	remaining := make([]message.Attachment, 0, len(ordered))
	for _, att := range ordered {
		if !att.IsPastedText() {
			remaining = append(remaining, att)
			continue
		}
		label, bound := m.composerTokens[att.StagingID]
		if bound {
			if idx := strings.Index(value, label); idx >= 0 {
				replacements = append(replacements, promptReplacement{
					start:   idx,
					end:     idx + len(label),
					content: string(att.Content),
				})
				continue
			}
		}
		if len(att.Content) > 0 {
			trailing = append(trailing, string(att.Content))
		}
	}
	var sb strings.Builder
	last := 0
	for _, repl := range replacements {
		if repl.start < last {
			continue
		}
		sb.WriteString(value[last:repl.start])
		sb.WriteString(repl.content)
		last = repl.end
	}
	sb.WriteString(value[last:])
	prompt := sb.String()
	for _, content := range trailing {
		if strings.TrimSpace(prompt) != "" {
			prompt += "\n\n"
		}
		prompt += content
	}
	return prompt, remaining
}

// restoreComposerTokens restores the token bindings captured when a failed
// steer restored its draft.
func (m *UI) restoreComposerTokens(tokens map[uint64]string) {
	if len(tokens) == 0 {
		m.composerTokens = nil
		return
	}
	m.composerTokens = make(map[uint64]string, len(tokens))
	for id, label := range tokens {
		m.composerTokens[id] = label
	}
}

// composerTokenSnapshot returns a copy of the current token bindings.
func (m *UI) composerTokenSnapshot() map[uint64]string {
	if len(m.composerTokens) == 0 {
		return nil
	}
	snapshot := make(map[uint64]string, len(m.composerTokens))
	for id, label := range m.composerTokens {
		snapshot[id] = label
	}
	return snapshot
}

// clampComposerInt bounds n to [lo, hi].
func clampComposerInt(n, lo, hi int) int {
	return max(lo, min(n, hi))
}

// stageComposerAttachment adds an attachment to the composer and inserts its
// bound inline token at the caret. It returns the layout command when
// inserting the token changed the textarea height.
func (m *UI) stageComposerAttachment(att message.Attachment) tea.Cmd {
	if m.attachments == nil {
		return nil
	}
	prevHeight := m.textarea.Height()
	changed := m.changeAttachments(func() bool {
		_, id := m.attachments.Add(att)
		m.insertComposerToken(id, att)
		return true
	})
	if !changed {
		return nil
	}
	m.invalidateFrames()
	return m.handleTextareaHeightChange(prevHeight)
}
