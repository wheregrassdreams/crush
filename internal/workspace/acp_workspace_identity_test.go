package workspace

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/agents"
)

// TestACPWorkspaceAgentNegotiation drives a real mock agent that declares the
// queue extension. It is skipped unless ACP_ECHO_AGENT points at an ACP agent
// binary, and it owns the process environment it needs.
func TestACPWorkspaceAgentNegotiation(t *testing.T) {
	agent := os.Getenv("ACP_ECHO_AGENT")
	if agent == "" {
		t.Skip("set ACP_ECHO_AGENT to an ACP agent binary to run this test")
	}
	t.Setenv("ACP_MOCK_META", "1")
	t.Setenv("ACP_MOCK_NATIVE_QUEUE", "1")
	t.Setenv("ACP_MOCK_AGENT_NAME", "dsh")

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	w, err := NewACPWorkspace(ctx, agent, nil, nil)
	require.NoError(t, err)
	t.Cleanup(w.Shutdown)

	host, ok := any(w).(AgentProfileHost)
	require.True(t, ok, "ACPWorkspace must advertise the agent profile capability")

	name, _, version, profileID, nativeQueue := host.AgentIdentity()
	require.Equal(t, "dsh", name)
	require.Equal(t, "0.1.0", version)
	require.Equal(t, agents.DSHID, profileID)
	require.Equal(t, "skill:", host.AgentSkillPrefix())
	require.Equal(t, []string{agents.ExtensionQueue}, host.AgentExtensions())
	require.True(t, nativeQueue, "the queue extension was echoed")

	// The raw handshake _meta is preserved as sent.
	info := w.AgentReportedInfo()
	require.JSONEq(t, `{"crush":{"extensions":["queue"]}}`, string(agents.MetaJSON(info.Meta)))
}
