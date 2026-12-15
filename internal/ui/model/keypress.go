package model

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

// keyPressMsgFromBinding synthesizes the key press advertised by the binding.
// It prefers the first configured key and skips keys that cannot be parsed
// into a press matching the binding. Callers route the result through the
// normal key handler so pointer clicks share focus and state logic with the
// keyboard.
func keyPressMsgFromBinding(b key.Binding) (tea.KeyPressMsg, bool) {
	if !b.Enabled() {
		return tea.KeyPressMsg{}, false
	}
	for _, k := range b.Keys() {
		msg, ok := keyPressMsgFromString(k)
		if ok && key.Matches(msg, b) {
			return msg, true
		}
	}
	return tea.KeyPressMsg{}, false
}

// keyPressMsgFromString parses a key string used by key bindings into the
// equivalent [tea.KeyPressMsg]. It supports modifier combinations and the
// special keys used by the key map; unknown strings report false.
func keyPressMsgFromString(s string) (tea.KeyPressMsg, bool) {
	if s == "" {
		return tea.KeyPressMsg{}, false
	}
	if s == "+" {
		return tea.KeyPressMsg{Code: '+', Text: "+"}, true
	}

	parts := strings.Split(s, "+")
	var mod tea.KeyMod
	for _, part := range parts[:len(parts)-1] {
		switch part {
		case "ctrl":
			mod |= tea.ModCtrl
		case "alt":
			mod |= tea.ModAlt
		case "shift":
			mod |= tea.ModShift
		case "meta":
			mod |= tea.ModMeta
		case "hyper":
			mod |= tea.ModHyper
		case "super":
			mod |= tea.ModSuper
		default:
			return tea.KeyPressMsg{}, false
		}
	}

	name := parts[len(parts)-1]
	if name == "" {
		return tea.KeyPressMsg{}, false
	}
	if code, ok := keyPressCodeForName(name); ok {
		return tea.KeyPressMsg{Code: code, Mod: mod}, true
	}
	if !utf8.ValidString(name) {
		return tea.KeyPressMsg{}, false
	}
	runes := []rune(name)
	if len(runes) == 1 {
		r := runes[0]
		if !unicode.IsPrint(r) {
			return tea.KeyPressMsg{}, false
		}
		msg := tea.KeyPressMsg{Code: r, Mod: mod}
		if mod == 0 {
			if r == ' ' {
				// Bubble Tea renders a plain space as "space", so carry a
				// literal " " key as text on KeyExtended to keep its string
				// matching a binding configured with " ".
				msg.Code = tea.KeyExtended
				msg.Text = " "
			} else {
				msg.Text = string(r)
			}
		}
		return msg, true
	}
	if mod != 0 {
		return tea.KeyPressMsg{}, false
	}
	return tea.KeyPressMsg{Code: tea.KeyExtended, Text: name}, true
}

// keyPressCodeForName maps special key names to their key codes.
func keyPressCodeForName(name string) (rune, bool) {
	switch name {
	case "tab":
		return tea.KeyTab, true
	case "enter", "return":
		return tea.KeyEnter, true
	case "esc", "escape":
		return tea.KeyEscape, true
	case "space":
		return tea.KeySpace, true
	case "backspace":
		return tea.KeyBackspace, true
	case "up":
		return tea.KeyUp, true
	case "down":
		return tea.KeyDown, true
	case "left":
		return tea.KeyLeft, true
	case "right":
		return tea.KeyRight, true
	case "pgup", "pageup":
		return tea.KeyPgUp, true
	case "pgdown", "pagedown":
		return tea.KeyPgDown, true
	case "home":
		return tea.KeyHome, true
	case "end":
		return tea.KeyEnd, true
	case "delete":
		return tea.KeyDelete, true
	case "insert":
		return tea.KeyInsert, true
	case "f1":
		return tea.KeyF1, true
	case "f2":
		return tea.KeyF2, true
	case "f3":
		return tea.KeyF3, true
	case "f4":
		return tea.KeyF4, true
	case "f5":
		return tea.KeyF5, true
	case "f6":
		return tea.KeyF6, true
	case "f7":
		return tea.KeyF7, true
	case "f8":
		return tea.KeyF8, true
	case "f9":
		return tea.KeyF9, true
	case "f10":
		return tea.KeyF10, true
	case "f11":
		return tea.KeyF11, true
	case "f12":
		return tea.KeyF12, true
	default:
		return 0, false
	}
}
