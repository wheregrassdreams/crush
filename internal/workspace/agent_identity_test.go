package workspace

import (
	"encoding/json"
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/agents"
)

// TestACPWorkspaceAgentIdentity checks the narrow presentation surface built
// from a captured handshake. The workspace is constructed directly so the
// test needs no subprocess; the fields are written once during initialize.
func TestACPWorkspaceAgentIdentity(t *testing.T) {
	t.Parallel()

	meta := acpsdk.Meta{
		agents.CrushMetaKey: json.RawMessage(`{"extensions":["queue"]}`),
	}
	rawMeta := agents.MetaJSON(meta)
	w := &ACPWorkspace{
		agentInfo: AgentInfo{
			Name:    "dsh",
			Title:   "DeepSeek Harness",
			Version: "1.2.3",
			Meta:    meta,
		},
		agentProfile:    agents.Detect(&acpsdk.Implementation{Name: "dsh"}, rawMeta),
		agentExtensions: agents.Extensions(rawMeta),
	}
	w.capSet = capabilitySetFromInitialize(w.agentInfo, acpsdk.AgentCapabilities{}, rawMeta)
	w.caps = capabilitiesFromSet(w.capSet)

	host, ok := any(w).(AgentProfileHost)
	require.True(t, ok, "ACPWorkspace must advertise the agent profile capability")

	name, title, version, profileID, nativeQueue := host.AgentIdentity()
	require.Equal(t, "dsh", name)
	require.Equal(t, "DeepSeek Harness", title)
	require.Equal(t, "1.2.3", version)
	require.Equal(t, agents.DSHID, profileID)
	require.Equal(t, "skill:", host.AgentSkillPrefix())
	require.True(t, nativeQueue)
	require.Equal(t, []string{agents.ExtensionQueue}, host.AgentExtensions())

	// The returned copy must not let a caller mutate the captured _meta.
	reported := w.AgentReportedInfo()
	reported.Meta[agents.CrushMetaKey] = json.RawMessage(`{"extensions":[]}`)
	require.JSONEq(t, `{"extensions":["queue"]}`, string(w.AgentReportedInfo().Meta[agents.CrushMetaKey]))
}

// TestACPWorkspaceAgentIdentityNoEcho proves that an agent that declares
// nothing still gets an identity but no negotiated extensions or queue.
func TestACPWorkspaceAgentIdentityNoEcho(t *testing.T) {
	t.Parallel()

	w := &ACPWorkspace{
		agentInfo:    AgentInfo{Name: "claude"},
		agentProfile: agents.Detect(&acpsdk.Implementation{Name: "claude"}, nil),
	}

	name, title, version, profileID, nativeQueue := w.AgentIdentity()
	require.Equal(t, "claude", name)
	require.Empty(t, title)
	require.Empty(t, version)
	require.Equal(t, agents.ClaudeCodeID, profileID)
	require.False(t, nativeQueue)
	require.Empty(t, w.AgentExtensions())
}

// TestAgentInfoNilSafe keeps a missing agentInfo from panicking the
// presentation surface.
func TestAgentInfoNilSafe(t *testing.T) {
	t.Parallel()

	w := &ACPWorkspace{}
	_, _, _, profileID, nativeQueue := w.AgentIdentity()
	require.Equal(t, agents.GenericID, profileID)
	require.False(t, nativeQueue)
	require.Empty(t, w.AgentSkillPrefix())
	require.Nil(t, w.AgentReportedInfo().Meta)
}
