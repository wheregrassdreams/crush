package workspace

import (
	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/charmbracelet/crush/internal/agents"
	"github.com/charmbracelet/crush/internal/capability"
)

// AgentInfo is the identity and raw _meta an ACP agent reported in its
// initialize response. It is captured for presentation only: behavior comes
// from the advertised capabilities and the negotiated extensions.
type AgentInfo struct {
	Name    string
	Title   string
	Version string
	// Meta is the initialize response's _meta exactly as the agent sent it.
	Meta acpsdk.Meta
	// CapabilitiesMeta is agentCapabilities._meta from the same response.
	CapabilitiesMeta acpsdk.Meta
}

// AgentProfileHost is the optional capability for workspaces whose agent
// reported an identity during the handshake. A frontend type-asserts for it
// and hides the identity affordance when the workspace does not implement it.
type AgentProfileHost interface {
	// AgentIdentity returns the agent's advertised name, title and
	// version, the detected presentation profile ID, and whether native
	// prompt queueing was negotiated.
	AgentIdentity() (name, title, version, profileID string, nativeQueue bool)
	// AgentExtensions returns the extensions the agent echoed under
	// _meta.crush.extensions, intersected with the ones the client
	// declared.
	AgentExtensions() []string
	// AgentSkillPrefix returns the command prefix the detected profile
	// uses for skills, or an empty string when it has none.
	AgentSkillPrefix() string
}

// AgentIdentity implements [AgentProfileHost]. The fields are written once
// during initialize and read-only afterwards, so no lock is needed. The
// native-queue flag comes from the negotiated capability set, never from the
// profile's name match.
func (w *ACPWorkspace) AgentIdentity() (name, title, version, profileID string, nativeQueue bool) {
	profileID = agents.GenericID
	if w.agentProfile != nil {
		profileID = w.agentProfile.ID
	}
	nativeQueue = w.capabilitySet().Bool(capability.Queue)
	return w.agentInfo.Name, w.agentInfo.Title, w.agentInfo.Version, profileID, nativeQueue
}

// AgentExtensions implements [AgentProfileHost].
func (w *ACPWorkspace) AgentExtensions() []string {
	return append([]string(nil), w.agentExtensions...)
}

// AgentSkillPrefix implements [AgentProfileHost].
func (w *ACPWorkspace) AgentSkillPrefix() string {
	if w.agentProfile == nil {
		return ""
	}
	return w.agentProfile.SkillPrefix
}

// AgentReportedInfo returns the full identity captured during initialize,
// including both raw _meta maps. It is exposed for diagnostics and tests; the
// frontend reads the narrower [AgentProfileHost] surface.
func (w *ACPWorkspace) AgentReportedInfo() AgentInfo {
	info := w.agentInfo
	info.Meta = cloneMeta(info.Meta)
	info.CapabilitiesMeta = cloneMeta(info.CapabilitiesMeta)
	return info
}

// cloneMeta copies an SDK _meta map so a caller cannot mutate the workspace's
// captured handshake.
func cloneMeta(meta acpsdk.Meta) acpsdk.Meta {
	if len(meta) == 0 {
		return nil
	}
	out := make(acpsdk.Meta, len(meta))
	for key, raw := range meta {
		out[key] = append([]byte(nil), raw...)
	}
	return out
}
