package model

import (
	"strings"
	"unicode/utf8"
)

// styleComposerTokens applies the attachment token style to bound inline
// tokens in the rendered textarea output. It works on the rendered string so
// token geometry and cursor positions stay exactly those of the textarea.
// Tokens split by a style change (for example a selection boundary) are left
// unstyled rather than disturbing the existing ANSI sequence.
func (m *UI) styleComposerTokens(view string) string {
	if m.com == nil || m.com.Styles == nil || len(m.composerTokens) == 0 {
		return view
	}
	bound := m.boundComposerTokenLabels()
	if len(bound) == 0 {
		return view
	}
	tokenStyle := m.com.Styles.Attachments.Token
	lines := strings.Split(view, "\n")
	for idx, line := range lines {
		lines[idx] = styleComposerTokenLine(line, bound, func(label string) string {
			return tokenStyle.Render(label)
		})
	}
	return strings.Join(lines, "\n")
}

type composerStyledRune struct {
	rawStart int
	rawEnd   int
	sgr      string
}

// styleComposerTokenLine walks one rendered line, preserving every escape
// sequence, and swaps contiguous bound-token substrings for their styled
// form while restoring the active SGR state afterwards.
func styleComposerTokenLine(line string, bound map[string]bool, render func(string) string) string {
	var (
		plain  []rune
		meta   []composerStyledRune
		active string
	)
	for i := 0; i < len(line); {
		if line[i] == 0x1b {
			end := ansiEscapeEnd(line, i)
			seq := line[i:end]
			if isSGR(seq) {
				params := sgrParams(seq)
				if params == "" || params == "0" || strings.HasPrefix(params, "0;") {
					active = ""
				} else if active == "" {
					active = seq
				} else {
					active += seq
				}
			}
			i = end
			continue
		}
		r, size := utf8.DecodeRuneInString(line[i:])
		plain = append(plain, r)
		meta = append(meta, composerStyledRune{rawStart: i, rawEnd: i + size, sgr: active})
		i += size
	}
	if len(plain) == 0 {
		return line
	}
	var sb strings.Builder
	lastRaw := 0
	changed := false
	for i := 0; i < len(plain); {
		span, ok := tokenAtRunes(plain, i, bound)
		if !ok {
			i++
			continue
		}
		contiguous := true
		for k := span.Start; k < span.End-1; k++ {
			if meta[k].rawEnd != meta[k+1].rawStart {
				contiguous = false
				break
			}
		}
		if !contiguous {
			i = span.End
			continue
		}
		rawStart := meta[span.Start].rawStart
		rawEnd := meta[span.End-1].rawEnd
		styled := render(span.Label)
		if !strings.Contains(styled, "\x1b[") {
			// A zero-value token style adds no escapes; leave the line
			// untouched for geometry and selection fidelity.
			i = span.End
			continue
		}
		sb.WriteString(line[lastRaw:rawStart])
		sb.WriteString(styled)
		sb.WriteString(meta[span.Start].sgr)
		lastRaw = rawEnd
		changed = true
		i = span.End
	}
	if !changed {
		return line
	}
	sb.WriteString(line[lastRaw:])
	return sb.String()
}

// ansiEscapeEnd returns the byte index just past the escape sequence starting
// at i.
func ansiEscapeEnd(s string, i int) int {
	if i+1 >= len(s) {
		return len(s)
	}
	switch s[i+1] {
	case '[':
		j := i + 2
		for j < len(s) {
			if s[j] >= 0x40 && s[j] <= 0x7e {
				return j + 1
			}
			j++
		}
		return len(s)
	case ']':
		j := i + 2
		for j < len(s) {
			if s[j] == 0x07 {
				return j + 1
			}
			if s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\' {
				return j + 2
			}
			j++
		}
		return len(s)
	default:
		return min(len(s), i+2)
	}
}

// isSGR reports whether seq is an SGR CSI sequence.
func isSGR(seq string) bool {
	return len(seq) >= 3 && seq[0] == 0x1b && seq[1] == '[' && seq[len(seq)-1] == 'm'
}

// sgrParams returns the parameter bytes of an SGR sequence.
func sgrParams(seq string) string {
	if !isSGR(seq) {
		return ""
	}
	return seq[2 : len(seq)-1]
}
