package model

import (
	"testing"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/stretchr/testify/require"
)

// mcpConfigTestWorkspace is the smallest workspace that can back the editor:
// it answers Config and the transport capabilities and panics on anything
// else.
type mcpConfigTestWorkspace struct {
	workspace.Workspace
	cfg     *config.Config
	support workspace.MCPTransportSupport
}

func (w mcpConfigTestWorkspace) Config() *config.Config { return w.cfg }

func (w mcpConfigTestWorkspace) MCPTransportSupport() workspace.MCPTransportSupport {
	return w.support
}

func TestMCPConfigItemsAnnotatesUnsupportedTransports(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{MCP: config.MCPs{
		"alpha":  {Type: config.MCPStdio, Command: "/bin/cat"},
		"broken": {Type: config.MCPStdio},
		"remote": {Type: config.MCPHttp, URL: "https://example.invalid/mcp"},
		"events": {Type: config.MCPSSE, URL: "https://example.invalid/sse"},
		"off":    {Type: config.MCPHttp, URL: "https://example.invalid/mcp", Disabled: true},
	}}
	ws := mcpConfigTestWorkspace{cfg: cfg, support: workspace.MCPTransportSupport{Stdio: true}}
	m := &UI{com: common.DefaultCommon(ws)}

	items := m.mcpConfigItems()
	require.Len(t, items, 5)
	byName := make(map[string]dialog.MCPConfigItem, len(items))
	for _, item := range items {
		byName[item.Name] = item
	}

	require.Empty(t, byName["alpha"].Warning)
	require.Contains(t, byName["broken"].Warning, "No command configured")
	require.Contains(t, byName["remote"].Warning, "does not support http")
	require.Contains(t, byName["events"].Warning, "does not support sse")
	require.Empty(t, byName["off"].Warning, "a disabled entry is already excluded by config")

	// Unsupported transports explain themselves, but their fields still
	// round-trip into the editor rather than being dropped.
	require.Equal(t, "https://example.invalid/mcp", byName["remote"].URL)
}

func TestMCPConfigFieldsStdio(t *testing.T) {
	t.Parallel()

	fields := mcpConfigFields(dialog.MCPConfigDraft{
		Name:      "fake",
		Transport: "stdio",
		Command:   "/bin/cat",
		Args:      []string{"-", "--flag"},
		Env:       map[string]string{"TOKEN": "x"},
		Disabled:  true,
	})

	require.Equal(t, "stdio", fields["mcp.fake.type"])
	require.Equal(t, "/bin/cat", fields["mcp.fake.command"])
	require.Equal(t, []string{"-", "--flag"}, fields["mcp.fake.args"])
	require.Equal(t, map[string]string{"TOKEN": "x"}, fields["mcp.fake.env"])
	require.Equal(t, true, fields["mcp.fake.disabled"])
	require.Equal(t, "", fields["mcp.fake.url"])
	require.Equal(t, map[string]string{}, fields["mcp.fake.headers"])
}

func TestMCPConfigFieldsHTTPSwitchClearsStdioFields(t *testing.T) {
	t.Parallel()

	fields := mcpConfigFields(dialog.MCPConfigDraft{
		OriginalName: "fake",
		Name:         "fake",
		Transport:    "http",
		URL:          "https://example.invalid/mcp",
		Headers:      map[string]string{"Authorization": "Bearer x"},
		Command:      "stale",
		Args:         []string{"stale"},
		Env:          map[string]string{"STALE": "1"},
	})

	require.Equal(t, "http", fields["mcp.fake.type"])
	require.Equal(t, "https://example.invalid/mcp", fields["mcp.fake.url"])
	require.Equal(t, map[string]string{"Authorization": "Bearer x"}, fields["mcp.fake.headers"])
	// The old transport's fields are cleared instead of silently lingering.
	require.Equal(t, "", fields["mcp.fake.command"])
	require.Equal(t, []string{}, fields["mcp.fake.args"])
	require.Equal(t, map[string]string{}, fields["mcp.fake.env"])
}
