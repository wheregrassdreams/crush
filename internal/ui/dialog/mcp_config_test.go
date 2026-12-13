package dialog

import (
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

func newMCPConfigForTest(items []MCPConfigItem) *MCPConfig {
	s := styles.CharmtonePantera()
	return NewMCPConfig(&common.Common{Styles: &s}, items, MCPConfigSupport{HTTP: true, SSE: true})
}

func typeKey(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r, Text: string(r)} }

func TestMCPConfigAddStdio(t *testing.T) {
	t.Parallel()

	m := newMCPConfigForTest(nil)
	require.Nil(t, m.HandleMsg(typeKey('a')))
	require.Equal(t, mcpConfigInput, m.mode, "add must start in the name field")

	for _, r := range "demo" {
		m.HandleMsg(typeKey(r))
	}
	require.Nil(t, m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}))
	require.Equal(t, mcpConfigForm, m.mode)

	// Name, transport, disabled, command, args, env for stdio.
	// Fields for stdio are name, transport, disabled, command, args, env;
	// three downs from name land on command.
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, mcpConfigInput, m.mode)
	for _, r := range "/bin/cat" {
		m.HandleMsg(typeKey(r))
	}
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})

	action := m.HandleMsg(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	saved, ok := action.(ActionMCPConfigSave)
	require.True(t, ok)
	require.Equal(t, "demo", saved.Draft.Name)
	require.Empty(t, saved.Draft.OriginalName)
	require.Equal(t, "stdio", saved.Draft.Transport)
	require.Equal(t, "/bin/cat", saved.Draft.Command)
}

func TestMCPConfigTransportCycle(t *testing.T) {
	t.Parallel()

	m := newMCPConfigForTest(nil)
	m.HandleMsg(typeKey('a'))
	for _, r := range "remote" {
		m.HandleMsg(typeKey(r))
	}
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown}) // transport

	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyRight})
	require.Equal(t, "http", m.draft.Transport)
	// The form now exposes URL/Headers instead of Command/Args/Env.
	fields := m.fields()
	require.Contains(t, fields, mcpFieldURL)
	require.NotContains(t, fields, mcpFieldCommand)

	action := m.HandleMsg(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	saved, ok := action.(ActionMCPConfigSave)
	require.True(t, ok)
	require.Equal(t, "http", saved.Draft.Transport)
}

func TestMCPConfigToggleAndDelete(t *testing.T) {
	t.Parallel()

	m := newMCPConfigForTest([]MCPConfigItem{
		{Name: "alpha", Transport: "stdio", Command: "/bin/cat"},
		{Name: "beta", Transport: "http", URL: "https://example.invalid/mcp"},
	})

	action := m.HandleMsg(typeKey(' '))
	toggled, ok := action.(ActionMCPConfigToggle)
	require.True(t, ok)
	require.Equal(t, "alpha", toggled.Name)
	require.True(t, toggled.Disabled)
	require.True(t, m.items[0].Disabled, "the list must reflect the toggle optimistically")

	// Delete is two-step: the first d arms, the second deletes.
	require.Nil(t, m.HandleMsg(typeKey('d')))
	action = m.HandleMsg(typeKey('d'))
	deleted, ok := action.(ActionMCPConfigDelete)
	require.True(t, ok)
	require.Equal(t, "alpha", deleted.Name)
}

func TestMCPConfigValidation(t *testing.T) {
	t.Parallel()

	m := newMCPConfigForTest(nil)
	m.HandleMsg(typeKey('a'))
	// Back to the form without a name, then save: rejected in place.
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEsc})
	require.Equal(t, mcpConfigForm, m.mode)
	require.Nil(t, m.HandleMsg(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl}))
	require.Equal(t, mcpConfigForm, m.mode)
	require.NotEmpty(t, m.err)

	// Fix the name: enter reopens the input, typing clears the error.
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, mcpConfigInput, m.mode)
	m.HandleMsg(typeKey('x'))
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, mcpConfigForm, m.mode)
	require.Empty(t, m.err)
}

func TestMCPConfigArgAndPairRoundTrip(t *testing.T) {
	t.Parallel()

	args := []string{"-y", "@modelcontextprotocol/server", "--flag", "two words", `has"quote`, "back\\slash"}
	require.Equal(t, args, mustSplitArgs(t, formatMCPArgs(args)))

	pairs := map[string]string{"TOKEN": "a=b", "DEBUG": "1"}
	require.Equal(t, pairs, mustParsePairs(t, formatMCPPairs(pairs)))

	_, err := splitMCPArgs(`"unclosed`)
	require.Error(t, err)
	_, err = parseMCPPairs("not-a-pair")
	require.Error(t, err)
}

func mustSplitArgs(t *testing.T, value string) []string {
	t.Helper()
	args, err := splitMCPArgs(value)
	require.NoError(t, err)
	return args
}

func mustParsePairs(t *testing.T, value string) map[string]string {
	t.Helper()
	pairs, err := parseMCPPairs(value)
	require.NoError(t, err)
	return pairs
}

func TestMCPConfigDrawsNoteAndWarnings(t *testing.T) {
	t.Parallel()

	m := newMCPConfigForTest([]MCPConfigItem{
		{Name: "alpha", Transport: "stdio", Command: "/bin/cat", Args: []string{"-"}},
		{Name: "remote", Transport: "http", URL: "https://example.invalid/mcp", Warning: "The agent does not support http transport."},
	})
	m.SetSupport(MCPConfigSupport{HTTP: false})

	area := image.Rect(0, 0, 90, 30)
	scr := uv.NewScreenBuffer(90, 30)
	require.Nil(t, m.Draw(scr, area), "the list has no text cursor")
	rendered := screenText(scr)
	require.Contains(t, rendered, "MCP Servers")
	require.Contains(t, rendered, "Changes apply to new sessions.")
	require.Contains(t, rendered, "alpha")
	require.Contains(t, rendered, "remote")
	require.Contains(t, rendered, "not sent")

	// The explanation follows the selection: move to the gated entry.
	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	scr = uv.NewScreenBuffer(90, 30)
	m.Draw(scr, area)
	require.Contains(t, screenText(scr), "The agent does not support http transport.")

	// The add form and its text field must also draw without panic and
	// return a cursor while typing.
	m.HandleMsg(typeKey('a'))
	scr = uv.NewScreenBuffer(90, 30)
	cur := m.Draw(scr, area)
	require.NotNil(t, cur, "the name input needs a visible cursor")
	require.Contains(t, screenText(scr), "Name")
}
