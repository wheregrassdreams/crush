package util

import (
	"encoding/json"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
)

// SanitizeText strips terminal escape sequences and control characters from
// untrusted text while preserving line breaks for detail views. Tabs become
// spaces; other C0/C1 controls are dropped.
func SanitizeText(s string) string {
	s = strings.ToValidUTF8(s, "�")
	s = ansi.Strip(s)
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n':
			b.WriteRune('\n')
		case r == '\t':
			b.WriteString("    ")
		case unicode.IsControl(r):
			// Drop control characters that could corrupt the layout.
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

// SanitizeLine is SanitizeText collapsed to a single line, suitable for
// status-bar notices.
func SanitizeLine(s string) string {
	return strings.Join(strings.Fields(SanitizeText(s)), " ")
}

// FormatErrorText sanitizes raw error text and, when it embeds a JSON-RPC
// error object, replaces it with its readable message/details instead of
// leaving truncated JSON in the status bar.
func FormatErrorText(raw string) string {
	clean := SanitizeText(raw)
	start := strings.Index(clean, "{")
	end := strings.LastIndex(clean, "}")
	if start < 0 || end <= start {
		return clean
	}
	candidate := clean[start : end+1]
	var obj map[string]any
	if json.Unmarshal([]byte(candidate), &obj) != nil {
		return clean
	}
	msg := jsonErrorMessage(obj)
	if msg == "" {
		return clean
	}
	return strings.TrimSpace(clean[:start] + msg + clean[end+1:])
}

// FormatError returns the user-readable, control-free form of err.
func FormatError(err error) string {
	if err == nil {
		return ""
	}
	return FormatErrorText(err.Error())
}

// jsonErrorMessage extracts readable text from a JSON error value, keeping
// nested detail text when it adds information.
func jsonErrorMessage(value any) string {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		var parts []string
		add := func(msg string) {
			msg = strings.TrimSpace(msg)
			if msg == "" {
				return
			}
			for _, part := range parts {
				if part == msg || strings.Contains(part, msg) {
					return
				}
			}
			parts = append(parts, msg)
		}
		for _, key := range []string{"message", "error", "detail", "details", "reason"} {
			raw, ok := v[key]
			if !ok {
				continue
			}
			if msg := jsonErrorMessage(raw); msg != "" {
				add(msg)
				break
			}
		}
		for _, key := range []string{"data", "details", "detail"} {
			raw, ok := v[key]
			if !ok {
				continue
			}
			if msg := jsonErrorMessage(raw); msg != "" {
				add(msg)
			}
		}
		return strings.Join(parts, ": ")
	}
	return ""
}
