package workspace

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/stretchr/testify/require"
)

// TestACPWorkspaceMCPServersPayload proves the configured server list
// reaches session/new. The mock agent echoes how many servers it received,
// so the assertion is on the real wire payload: two enabled entries are
// sent, the disabled one is not, and the count survives the round trip.
func TestACPWorkspaceMCPServersPayload(t *testing.T) {
	agent := os.Getenv("ACP_ECHO_AGENT")
	if agent == "" {
		t.Skip("set ACP_ECHO_AGENT to an ACP agent binary to run this test")
	}

	globalDir := t.TempDir()
	t.Setenv("CRUSH_GLOBAL_CONFIG", globalDir)
	t.Setenv("CRUSH_GLOBAL_DATA", globalDir)
	require.NoError(t, os.WriteFile(filepath.Join(globalDir, "crush.json"), []byte(`{
		"mcp": {
			"alpha": {"type": "stdio", "command": "/bin/cat", "args": ["-"], "env": {"TOKEN": "x"}},
			"beta":  {"type": "stdio", "command": "/bin/cat", "args": ["--beta"]},
			"off":   {"type": "stdio", "command": "/bin/cat", "disabled": true}
		}
	}`), 0o600))

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	workDir := t.TempDir()
	store, err := config.Init(ctx, workDir, "", false)
	require.NoError(t, err)
	require.Len(t, store.Config().MCP, 3, "the test config must load all three entries")

	w, err := NewACPWorkspace(ctx, agent, nil, store)
	require.NoError(t, err)
	t.Cleanup(w.Shutdown)

	// The mock agent advertises no mcpCapabilities, so http/sse are gated
	// off while stdio stays mandatory.
	require.True(t, w.MCPTransportSupport().Stdio)
	require.False(t, w.MCPTransportSupport().HTTP)

	sess, err := w.CreateSession(ctx, "mcp payload")
	require.NoError(t, err)
	require.NoError(t, w.SetCurrentSession(ctx, sess.ID))

	log := collectTexts(ctx, w)
	require.NoError(t, w.AgentRun(ctx, sess.ID, "say hi"))
	// The echo arrives on the prompt reply; seeing it proves the agent
	// recorded two McpServers in the session/new request.
	log.waitFor(t, "[mcp=2]", 90*time.Second)
	require.NotContains(t, log.latest(), "[mcp=3]", "the disabled server must not be sent")
}
