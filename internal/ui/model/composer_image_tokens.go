package model

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/message"
)

// composerImageTokenPrefix is the literal prefix of the composer's inline
// image reference tokens, e.g. "[Image #1]".
const composerImageTokenPrefix = "[Image #"

var composerImageTokenPattern = regexp.MustCompile(`\[Image #(\d+)\]`)

// composerImageTokenSpan is one occurrence of a bound [Image #N] token on a
// logical line, with rune columns relative to that line.
type composerImageTokenSpan struct {
	Label string
	Start int
	End   int
}

// boundComposerImageTokenLabels returns the set of token labels currently
// bound to staged image attachments.
func (m *UI) boundComposerImageTokenLabels() map[string]bool {
	if len(m.composerImageTokens) == 0 {
		return nil
	}
	labels := make(map[string]bool, len(m.composerImageTokens))
	for _, label := range m.composerImageTokens {
		labels[label] = true
	}
	return labels
}

// clearComposerImageTokens drops all token bindings; callers clear the
// composer text and attachments at the same time.
func (m *UI) clearComposerImageTokens() {
	m.composerImageTokens = nil
}

// nextComposerImageTokenLabel picks the smallest positive token number not
// already present in the draft, matching DSH's skip-existing-token rule so a
// literal token typed by the user is never silently rebound.
func nextComposerImageTokenLabel(value string) string {
	used := make(map[int]bool)
	for _, match := range composerImageTokenPattern.FindAllStringSubmatch(value, -1) {
		if len(match) < 2 {
			continue
		}
		if n, err := strconv.Atoi(match[1]); err == nil && n > 0 {
			used[n] = true
		}
	}
	for n := 1; ; n++ {
		if !used[n] {
			return composerImageTokenPrefix + strconv.Itoa(n) + "]"
		}
	}
}

// insertComposerImageToken binds a staged image attachment to a fresh inline
// token and inserts that token at the composer caret. It reports whether a
// token was inserted.
func (m *UI) insertComposerImageToken(attachmentID uint64) bool {
	if m.attachments == nil || attachmentID == 0 {
		return false
	}
	if m.composerImageTokens == nil {
		m.composerImageTokens = make(map[uint64]string)
	}
	label := nextComposerImageTokenLabel(m.textarea.Value())
	m.composerImageTokens[attachmentID] = label
	m.textarea.InsertString(label)
	return true
}

// lineImageTokenSpans returns the bound token spans on one logical line.
func lineImageTokenSpans(line []rune, bound map[string]bool) []composerImageTokenSpan {
	if len(bound) == 0 || len(line) == 0 {
		return nil
	}
	var spans []composerImageTokenSpan
	prefix := []rune(composerImageTokenPrefix)
	for i := 0; i < len(line); i++ {
		if line[i] != '[' || len(line)-i < len(prefix)+2 {
			continue
		}
		match := true
		for j, r := range prefix {
			if line[i+j] != r {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		j := i + len(prefix)
		digits := j
		for j < len(line) && line[j] >= '0' && line[j] <= '9' {
			j++
		}
		if j == digits || j >= len(line) || line[j] != ']' {
			continue
		}
		label := string(line[i : j+1])
		if bound[label] {
			spans = append(spans, composerImageTokenSpan{Label: label, Start: i, End: j + 1})
		}
		i = j
	}
	return spans
}

// composerCursorOffset returns the cursor as a rune offset into Value().
func (m *UI) composerCursorOffset() int {
	lines := m.composerLines()
	if len(lines) == 0 {
		return 0
	}
	row := clampComposerInt(m.textarea.Line(), 0, len(lines)-1)
	offset := 0
	for i := 0; i < row; i++ {
		offset += len(lines[i]) + 1
	}
	return offset + clampComposerInt(m.textarea.Column(), 0, len(lines[row]))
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
		span, ok := imageTokenAtRunes(runes, i)
		if ok && labels[span.Label] {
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

// imageTokenAtRunes matches a [Image #N] token starting at runes[i].
func imageTokenAtRunes(runes []rune, i int) (composerImageTokenSpan, bool) {
	prefix := []rune(composerImageTokenPrefix)
	if i < 0 || len(runes)-i < len(prefix)+2 || runes[i] != '[' {
		return composerImageTokenSpan{}, false
	}
	for j, r := range prefix {
		if runes[i+j] != r {
			return composerImageTokenSpan{}, false
		}
	}
	j := i + len(prefix)
	digits := j
	for j < len(runes) && runes[j] >= '0' && runes[j] <= '9' {
		j++
	}
	if j == digits || j >= len(runes) || runes[j] != ']' {
		return composerImageTokenSpan{}, false
	}
	return composerImageTokenSpan{
		Label: string(runes[i : j+1]),
		Start: i,
		End:   j + 1,
	}, true
}

// syncComposerImageTokensAfterAttachmentChange removes inline tokens whose
// bound attachment is no longer staged (removed by tray, click, or reset).
// It returns a layout command when textarea height changed.
func (m *UI) syncComposerImageTokensAfterAttachmentChange() tea.Cmd {
	if m.attachments == nil || len(m.composerImageTokens) == 0 {
		return nil
	}
	present := make(map[uint64]bool)
	for _, att := range m.attachments.List() {
		if att.StagingID != 0 {
			present[att.StagingID] = true
		}
	}
	removedLabels := make(map[string]bool)
	for id, label := range m.composerImageTokens {
		if present[id] {
			continue
		}
		delete(m.composerImageTokens, id)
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

// reconcileComposerImageTokensAfterTextEdit detaches attachments whose bound
// inline token disappeared through ordinary editing, paste replacement,
// history recall, or the external editor. Unbound literal tokens are left
// alone as plain text.
func (m *UI) reconcileComposerImageTokensAfterTextEdit() bool {
	if m.attachments == nil || len(m.composerImageTokens) == 0 {
		return false
	}
	value := m.textarea.Value()
	removed := false
	for id, label := range m.composerImageTokens {
		if strings.Contains(value, label) {
			continue
		}
		delete(m.composerImageTokens, id)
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

// handleComposerImageTokenEditKey intercepts single-character deletes that
// touch a bound token so the token and its attachment are removed as one
// unit. It returns handled=true when it consumed the key.
func (m *UI) handleComposerImageTokenEditKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	if m.textarea.HasSelection() || len(m.composerImageTokens) == 0 || m.attachments == nil {
		return false, nil
	}
	backward := msg.String() == "backspace" || msg.String() == "ctrl+h"
	forward := msg.String() == "delete" || msg.String() == "ctrl+d"
	if !backward && !forward {
		return false, nil
	}
	row := m.textarea.Line()
	lines := m.composerLines()
	if row < 0 || row >= len(lines) {
		return false, nil
	}
	col := m.textarea.Column()
	spans := lineImageTokenSpans(lines[row], m.boundComposerImageTokenLabels())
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
		m.reconcileComposerImageTokensAfterTextEdit()
		return true, cmd
	}
	return false, nil
}

// snapComposerCursorOutsideImageTokens keeps the caret out of the interior of
// into the edge nearest the direction of travel, matching DSH's atomic token
// caret behavior.
func (m *UI) snapComposerCursorOutsideImageTokens(prevLine, prevCol int) {
	if m.textarea.HasSelection() || len(m.composerImageTokens) == 0 {
		return
	}
	row := m.textarea.Line()
	lines := m.composerLines()
	if row < 0 || row >= len(lines) {
		return
	}
	col := m.textarea.Column()
	for _, span := range lineImageTokenSpans(lines[row], m.boundComposerImageTokenLabels()) {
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

// orderedComposerImageAttachments returns the staged attachments ordered so
// images follow the appearance order of their bound [Image #N] tokens. Images
// without a token (or with no token bindings at all) keep their staged order.
func (m *UI) orderedComposerImageAttachments(value string) []message.Attachment {
	if m.attachments == nil {
		return nil
	}
	list := append([]message.Attachment(nil), m.attachments.List()...)
	if len(m.composerImageTokens) == 0 || len(list) == 0 {
		return list
	}
	positions := make(map[uint64]int, len(m.composerImageTokens))
	for id, label := range m.composerImageTokens {
		if idx := strings.Index(value, label); idx >= 0 {
			positions[id] = idx
		}
	}
	if len(positions) == 0 {
		return list
	}
	const unbound = int(^uint(0) >> 1)
	posOf := func(att message.Attachment) int {
		if att.IsImage() {
			if pos, ok := positions[att.StagingID]; ok {
				return pos
			}
		}
		return unbound
	}
	sort.SliceStable(list, func(i, j int) bool {
		return posOf(list[i]) < posOf(list[j])
	})
	return list
}

// restoreComposerImageTokens restores the token bindings captured when a
// failed steer restored its draft.
func (m *UI) restoreComposerImageTokens(tokens map[uint64]string) {
	if len(tokens) == 0 {
		m.composerImageTokens = nil
		return
	}
	m.composerImageTokens = make(map[uint64]string, len(tokens))
	for id, label := range tokens {
		m.composerImageTokens[id] = label
	}
}

// composerImageTokenSnapshot returns a copy of the current token bindings.
func (m *UI) composerImageTokenSnapshot() map[uint64]string {
	if len(m.composerImageTokens) == 0 {
		return nil
	}
	snapshot := make(map[uint64]string, len(m.composerImageTokens))
	for id, label := range m.composerImageTokens {
		snapshot[id] = label
	}
	return snapshot
}

// clampComposerInt bounds n to [lo, hi].
func clampComposerInt(n, lo, hi int) int {
	return max(lo, min(n, hi))
}

// stageComposerAttachment adds an attachment to the composer and, for an
// image, inserts its bound [Image #N] token at the caret. It returns the
// layout command when inserting the token changed the textarea height.
func (m *UI) stageComposerAttachment(att message.Attachment) tea.Cmd {
	if m.attachments == nil {
		return nil
	}
	prevHeight := m.textarea.Height()
	changed := m.changeAttachments(func() bool {
		_, id := m.attachments.Add(att)
		if att.IsImage() {
			m.insertComposerImageToken(id)
		}
		return true
	})
	if !changed {
		return nil
	}
	m.invalidateFrames()
	if att.IsImage() {
		return m.handleTextareaHeightChange(prevHeight)
	}
	return nil
}
