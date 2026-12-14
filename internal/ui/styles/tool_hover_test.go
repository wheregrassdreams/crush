package styles

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestToolHoverMatchesFocusAccent guards every built-in theme against
// reintroducing a second accent for tool hover. Keyboard focus leaves the
// top-level tool name in NameNormal and draws the card with
// ToolCallFocused, so hover must use those exact styles.
func TestToolHoverMatchesFocusAccent(t *testing.T) {
	t.Parallel()

	themes := map[string]Styles{
		"charmtone-pantera": CharmtonePantera(),
	}
	for name, opts := range builtinThemes {
		s := quickStyle(opts())
		if override, ok := builtinThemeOverrides[name]; ok {
			s = override(s)
		}
		themes[name] = s
	}

	for name, s := range themes {
		require.Equal(t, s.Messages.ToolCallFocused.Render(), s.Messages.ToolCallHovered.Render(),
			"%s: tool card hover must use the focused accent", name)
		require.Equal(t, s.Tool.NameNormal.Render("Bash"), s.Tool.NameHovered.Render("Bash"),
			"%s: tool name hover must use the focused accent", name)
	}
}
