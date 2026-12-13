package dialog

import (
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

func newAuthTestDialog(t *testing.T, methods ...workspace.AuthMethod) *Auth {
	t.Helper()
	sty := styles.CharmtonePantera()
	return NewAuth(&common.Common{Styles: &sty}, methods)
}

func TestAuthListsAgentMethods(t *testing.T) {
	t.Parallel()

	d := newAuthTestDialog(t,
		workspace.AuthMethod{ID: "browser", Name: "Sign in with a browser", Description: "opens a browser"},
		workspace.AuthMethod{ID: "token", Name: "Paste a token"},
	)
	require.Len(t, d.list.FilteredItems(), 2)

	action := d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	authenticate, ok := action.(ActionAuthenticate)
	require.True(t, ok, "enter must choose a method, got %T", action)
	require.Equal(t, "browser", authenticate.MethodID)

	// Moving down chooses the second method.
	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	action = d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	authenticate, ok = action.(ActionAuthenticate)
	require.True(t, ok)
	require.Equal(t, "token", authenticate.MethodID)
}

func TestAuthTerminalMethodsAreInstructionsOnly(t *testing.T) {
	t.Parallel()

	d := newAuthTestDialog(t,
		workspace.AuthMethod{ID: "browser", Name: "Sign in with a browser"},
		workspace.AuthMethod{
			ID:          "terminal",
			Name:        "Sign in from a terminal",
			Description: "run mockagent --login",
			Terminal:    true,
		},
	)
	require.Len(t, d.list.FilteredItems(), 1, "terminal methods are not selectable")

	area := image.Rect(0, 0, 80, 30)
	scr := uv.NewScreenBuffer(80, 30)
	d.Draw(scr, area)
	rendered := screenText(scr)
	require.Contains(t, rendered, "Sign in with a browser")
	require.Contains(t, rendered, "run mockagent --login")

	action := d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	authenticate, ok := action.(ActionAuthenticate)
	require.True(t, ok)
	require.Equal(t, "browser", authenticate.MethodID,
		"enter can never select the terminal instruction")
}

func TestAuthOnlyTerminalMethodsShowGuidance(t *testing.T) {
	t.Parallel()

	d := newAuthTestDialog(t, workspace.AuthMethod{
		ID:       "terminal",
		Name:     "Sign in from a terminal",
		Terminal: true,
	})
	require.Empty(t, d.list.FilteredItems())
	require.Len(t, d.ShortHelp(), 1, "with nothing selectable only close remains")
	require.Equal(t, "exit", d.ShortHelp()[0].Help().Desc)

	area := image.Rect(0, 0, 80, 30)
	scr := uv.NewScreenBuffer(80, 30)
	d.Draw(scr, area)
	rendered := screenText(scr)
	require.Contains(t, rendered, "The agent needs you to sign in")
	require.Contains(t, rendered, "run the agent's login command")
}
