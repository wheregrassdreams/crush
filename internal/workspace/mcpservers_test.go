package workspace

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/stretchr/testify/require"
)

// mcpTestResolver substitutes exact values so the mapping tests do not
// depend on a real shell.
type mcpTestResolver map[string]string

func (r mcpTestResolver) ResolveValue(value string) (string, error) {
	if v, ok := r[value]; ok {
		return v, nil
	}
	if strings.HasPrefix(value, "$") {
		return "", errors.New("unset variable")
	}
	return value, nil
}

func TestBuildMCPServersStdio(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{MCP: config.MCPs{
		"fake": {
			Type:    config.MCPStdio,
			Command: "/bin/cat",
			Args:    []string{"-", "--flag"},
			Env:     map[string]string{"TOKEN": "x", "ALPHA": "1"},
		},
	}}

	servers, warnings, err := buildMcpServers(cfg, config.IdentityResolver(), MCPTransportSupport{Stdio: true})
	require.NoError(t, err)
	require.Empty(t, warnings)
	require.Len(t, servers, 1)

	stdio := servers[0].Stdio
	require.NotNil(t, stdio)
	require.Equal(t, "fake", stdio.Name)
	require.Equal(t, "/bin/cat", stdio.Command)
	require.Equal(t, []string{"-", "--flag"}, stdio.Args)
	// ResolvedEnv sorts by key, so ALPHA precedes TOKEN.
	require.Equal(t, []string{"ALPHA=1", "TOKEN=x"}, envStrings(stdio.Env))
	require.Nil(t, servers[0].Http)
	require.Nil(t, servers[0].Sse)
}

func TestBuildMCPServersHTTP(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{MCP: config.MCPs{
		"remote": {
			Type:    config.MCPHttp,
			URL:     "https://example.invalid/mcp",
			Headers: map[string]string{"Authorization": "Bearer x", "X-Test": "1"},
		},
	}}

	servers, warnings, err := buildMcpServers(cfg, config.IdentityResolver(), MCPTransportSupport{HTTP: true})
	require.NoError(t, err)
	require.Empty(t, warnings)
	require.Len(t, servers, 1)

	httpServer := servers[0].Http
	require.NotNil(t, httpServer)
	require.Nil(t, servers[0].Stdio)
	require.Equal(t, "remote", httpServer.Name)
	require.Equal(t, "http", httpServer.Type)
	require.Equal(t, "https://example.invalid/mcp", httpServer.Url)
	require.Equal(t, []string{"Authorization=Bearer x", "X-Test=1"}, headerStrings(httpServer.Headers))
}

func TestBuildMCPServersSSE(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{MCP: config.MCPs{
		"events": {
			Type:    config.MCPSSE,
			URL:     "https://example.invalid/sse",
			Headers: map[string]string{"Authorization": "Bearer y"},
		},
	}}

	servers, warnings, err := buildMcpServers(cfg, config.IdentityResolver(), MCPTransportSupport{SSE: true})
	require.NoError(t, err)
	require.Empty(t, warnings)
	require.Len(t, servers, 1)

	sse := servers[0].Sse
	require.NotNil(t, sse)
	require.Nil(t, servers[0].Http)
	require.Equal(t, "events", sse.Name)
	require.Equal(t, "sse", sse.Type)
	require.Equal(t, "https://example.invalid/sse", sse.Url)
	require.Equal(t, []string{"Authorization=Bearer y"}, headerStrings(sse.Headers))
}

// TestBuildMCPServersTransportGating pins the capability gate: a server
// whose transport the agent did not advertise is skipped with a warning,
// never sent as a malformed entry and never silently dropped.
func TestBuildMCPServersTransportGating(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{MCP: config.MCPs{
		"fake-http": {Type: config.MCPHttp, URL: "https://example.invalid/mcp"},
		"fake-sse":  {Type: config.MCPSSE, URL: "https://example.invalid/sse"},
		"local":     {Type: config.MCPStdio, Command: "/bin/cat"},
	}}

	servers, warnings, err := buildMcpServers(cfg, config.IdentityResolver(), MCPTransportSupport{Stdio: true})
	require.NoError(t, err)
	require.Len(t, servers, 1)
	require.Equal(t, "local", servers[0].Stdio.Name)
	require.Len(t, warnings, 2)
	require.Contains(t, strings.Join(warnings, "\n"), `mcp "fake-http": the agent does not support http transport`)
	require.Contains(t, strings.Join(warnings, "\n"), `mcp "fake-sse": the agent does not support sse transport`)

	// With both gates open, every entry is present.
	servers, warnings, err = buildMcpServers(cfg, config.IdentityResolver(), MCPTransportSupport{Stdio: true, HTTP: true, SSE: true})
	require.NoError(t, err)
	require.Empty(t, warnings)
	require.Len(t, servers, 3)
}

// TestBuildMCPServersSkipsEmptyEntry covers the SDK's all-nil trap: an
// acpsdk.McpServer with no arm set marshals to zero bytes and corrupts the
// enclosing array, so an entry with no command/url must be skipped rather
// than appended.
func TestBuildMCPServersSkipsEmptyEntry(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{MCP: config.MCPs{"empty": {}}}
	servers, warnings, err := buildMcpServers(cfg, config.IdentityResolver(), MCPTransportSupport{Stdio: true})
	require.NoError(t, err)
	require.Empty(t, servers)
	require.Len(t, warnings, 1)
	require.Contains(t, warnings[0], `mcp "empty": no command configured`)
}

func TestBuildMCPServersSkipsDisabled(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{MCP: config.MCPs{
		"on":  {Command: "/bin/cat"},
		"off": {Command: "/bin/cat", Disabled: true},
	}}
	servers, warnings, err := buildMcpServers(cfg, config.IdentityResolver(), MCPTransportSupport{Stdio: true})
	require.NoError(t, err)
	require.Empty(t, warnings)
	require.Len(t, servers, 1)
	require.Equal(t, "on", servers[0].Stdio.Name)
}

// TestBuildMCPServersUnknownTransport pins the "skip + warn" contract for a
// typo in the transport field.
func TestBuildMCPServersUnknownTransport(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{MCP: config.MCPs{
		"typo": {Type: "carrier-pigeon", Command: "/bin/cat"},
	}}
	servers, warnings, err := buildMcpServers(cfg, config.IdentityResolver(), MCPTransportSupport{Stdio: true})
	require.NoError(t, err)
	require.Empty(t, servers)
	require.Len(t, warnings, 1)
	require.Contains(t, warnings[0], `unknown transport "carrier-pigeon"`)
}

// TestBuildMCPServersEmptyIsNonNil pins the wire shape: NewSessionRequest
// has no omitempty, so a nil slice marshals to null and breaks the ACP e2e
// fixtures. The empty list must marshal to [].
func TestBuildMCPServersEmptyIsNonNil(t *testing.T) {
	t.Parallel()

	servers, warnings, err := buildMcpServers(&config.Config{}, config.IdentityResolver(), MCPTransportSupport{})
	require.NoError(t, err)
	require.Empty(t, warnings)
	require.NotNil(t, servers)
	require.Empty(t, servers)

	data, err := json.Marshal(servers)
	require.NoError(t, err)
	require.Equal(t, "[]", string(data))
}

func TestBuildMCPServersResolvesValues(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{MCP: config.MCPs{
		"fake": {
			Type:    config.MCPStdio,
			Command: "$COMMAND",
			Args:    []string{"$ARG"},
			Env:     map[string]string{"TOKEN": "$TOKEN"},
		},
		"remote": {Type: config.MCPHttp, URL: "$URL"},
	}}
	resolver := mcpTestResolver{
		"$COMMAND": "/bin/cat",
		"$ARG":     "--flag",
		"$TOKEN":   "secret",
		"$URL":     "https://example.invalid/mcp",
	}

	servers, warnings, err := buildMcpServers(cfg, resolver, MCPTransportSupport{HTTP: true})
	require.NoError(t, err)
	require.Empty(t, warnings)
	require.Len(t, servers, 2)

	require.Equal(t, "/bin/cat", servers[0].Stdio.Command)
	require.Equal(t, []string{"--flag"}, servers[0].Stdio.Args)
	require.Equal(t, []string{"TOKEN=secret"}, envStrings(servers[0].Stdio.Env))
	require.Equal(t, "https://example.invalid/mcp", servers[1].Http.Url)
}

// TestBuildMCPServersResolutionErrorFailsSession pins the deliberate
// asymmetry: a skipped entry is a warning, but an unresolved credential is
// an error, because spawning a server with an empty token is worse than not
// starting the session.
func TestBuildMCPServersResolutionErrorFailsSession(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{MCP: config.MCPs{
		"broken": {Type: config.MCPStdio, Command: "$MISSING"},
	}}
	servers, _, err := buildMcpServers(cfg, mcpTestResolver{}, MCPTransportSupport{Stdio: true})
	require.Error(t, err)
	require.Nil(t, servers)
	require.Contains(t, err.Error(), `mcp "broken": command`)
}

func envStrings(env []acpsdk.EnvVariable) []string {
	out := make([]string, 0, len(env))
	for _, e := range env {
		out = append(out, e.Name+"="+e.Value)
	}
	return out
}

func headerStrings(headers []acpsdk.HttpHeader) []string {
	out := make([]string, 0, len(headers))
	for _, h := range headers {
		out = append(out, h.Name+"="+h.Value)
	}
	return out
}

func TestBuildMCPServersResolvesRelativeCommand(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{MCP: config.MCPs{
		"rel": {Type: config.MCPStdio, Command: "sh", Args: []string{"-c", "true"}},
	}}
	servers, warnings, err := buildMcpServers(cfg, mcpTestResolver{}, MCPTransportSupport{Stdio: true})
	require.NoError(t, err)
	require.Empty(t, warnings)
	require.Len(t, servers, 1)
	require.NotNil(t, servers[0].Stdio)
	require.True(t, filepath.IsAbs(servers[0].Stdio.Command), "command must be absolute, got %q", servers[0].Stdio.Command)
}

func TestBuildMCPServersSkipsMissingCommand(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{MCP: config.MCPs{
		"gone": {Type: config.MCPStdio, Command: "definitely-not-a-real-command-xyz"},
	}}
	servers, warnings, err := buildMcpServers(cfg, mcpTestResolver{}, MCPTransportSupport{Stdio: true})
	require.NoError(t, err)
	require.Empty(t, servers)
	require.Len(t, warnings, 1)
	require.Contains(t, warnings[0], "not found on PATH")
}
