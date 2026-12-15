package workspace

import (
	"encoding/json"
	"slices"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/charmbracelet/crush/internal/agents"
	"github.com/charmbracelet/crush/internal/capability"
)

// CapabilityHost is the optional capability for workspaces that expose the
// provenance-carrying capability set. Existing code keeps reading the bool
// fields on [Capabilities]; new code (the action strategy table and UI
// details) reads the set so it can distinguish Unknown from Denied and show
// source, scope and reason.
type CapabilityHost interface {
	// CapabilitySet returns the workspace-level capability observations.
	CapabilitySet() capability.Set
	// CapabilitySetForSession returns the session's observations layered
	// over the workspace set.
	CapabilitySetForSession(sessionID string) capability.Set
}

// capabilitiesFromSet derives every bool field of [Capabilities] from the
// capability set. Unknown and Denied both project to false.
func capabilitiesFromSet(set capability.Set) Capabilities {
	return Capabilities{
		Set:               set,
		LoadSession:       set.Bool(capability.LoadSession),
		ResumeSession:     set.Bool(capability.ResumeSession),
		Fork:              set.Bool(capability.ForkSession),
		ListSessions:      set.Bool(capability.ListSessions),
		DeleteSession:     set.Bool(capability.DeleteSession),
		SystemPrompt:      set.Bool(capability.SystemPrompt),
		PromptImages:      set.Bool(capability.PromptImages),
		Subagents:         set.Bool(capability.Subagents),
		Queue:             set.Bool(capability.Queue),
		Steer:             set.Bool(capability.Steer),
		LiveStreaming:     set.Bool(capability.LiveStreaming),
		PermissionPresets: set.Bool(capability.PermissionPresets),
	}
}

// capabilitySetFromInitialize records every capability observed in the
// initialize response plus the extension negotiation. The agent identity is
// used only for the provenance scope; its name, version and presentation
// flavor can never change a value.
//
// Negative (Denied) observations are runtime-only: they live in this
// in-memory set and sessionCaps, are never written to config or disk, and
// disappear with the connection. If a persisted store is added later, it
// would prune Denied rows whose Scope version no longer matches the connected
// agent; no config store exists for capabilities now.
func capabilitySetFromInitialize(info AgentInfo, caps acpsdk.AgentCapabilities, meta json.RawMessage) capability.Set {
	scope := capability.NewScope(info.Name, info.Version)
	observe := func(name string, advertised bool, deniedReason string) capability.Entry {
		state := capability.Denied
		reason := deniedReason
		if advertised {
			state = capability.Advertised
			reason = ""
		}
		return capability.Entry{
			Name: name,
			Observation: capability.Observation{
				State:  state,
				Source: capability.SourceInitialize,
				Scope:  scope,
				Reason: reason,
			},
		}
	}
	entries := []capability.Entry{
		observe(capability.LoadSession, caps.LoadSession,
			"initialize did not advertise loadSession"),
		observe(capability.ResumeSession, caps.SessionCapabilities.Resume != nil,
			"initialize did not advertise sessionCapabilities.resume"),
		observe(capability.ForkSession, caps.SessionCapabilities.Fork != nil,
			"initialize did not advertise sessionCapabilities.fork"),
		observe(capability.ListSessions, caps.SessionCapabilities.List != nil,
			"initialize did not advertise sessionCapabilities.list"),
		observe(capability.DeleteSession, caps.SessionCapabilities.Delete != nil,
			"initialize did not advertise sessionCapabilities.delete"),
		// A non-nil pointer is the agent's "I accept systemPrompt" signal;
		// 'append' mode always comes with it.
		observe(capability.SystemPrompt, caps.SessionCapabilities.SystemPrompt != nil,
			"initialize did not advertise sessionCapabilities.systemPrompt"),
		// The agent advertises image support here, not the client: ACP has
		// no client-side promptCapabilities field.
		observe(capability.PromptImages, caps.PromptCapabilities.Image,
			"initialize did not advertise promptCapabilities.image"),
		observe(capability.PromptAudio, caps.PromptCapabilities.Audio,
			"initialize did not advertise promptCapabilities.audio"),
		observe(capability.PromptEmbeddedContext, caps.PromptCapabilities.EmbeddedContext,
			"initialize did not advertise promptCapabilities.embeddedContext"),
		// The client advertises subagent rendering in initialize; ACP has
		// no agent-side subagent capability flag.
		{
			Name: capability.Subagents,
			Observation: capability.Observation{
				State:  capability.Advertised,
				Source: capability.SourceInitialize,
				Scope:  scope,
				Reason: "client advertises subagent updates (no agent-side flag in ACP)",
			},
		},
	}

	// Extension negotiation is a separate observation source. A capability
	// is on only when the client declared the extension (Extensions already
	// intersects with the declared set) and the agent echoed its name.
	echoed := agents.Extensions(meta)
	negotiate := func(ext, name string) capability.Entry {
		if slices.Contains(echoed, ext) {
			return capability.Entry{
				Name: name,
				Observation: capability.Observation{
					State:  capability.Advertised,
					Source: capability.SourceNegotiation,
					Scope:  scope,
				},
			}
		}
		return capability.Entry{
			Name: name,
			Observation: capability.Observation{
				State:  capability.Denied,
				Source: capability.SourceNegotiation,
				Scope:  scope,
				Reason: "client declared extension " + ext + " but agent did not echo it",
			},
		}
	}
	entries = append(entries,
		negotiate(agents.ExtensionQueue, capability.Queue),
		negotiate(agents.ExtensionSteer, capability.Steer),
	)
	return capability.New().With(entries...)
}

// capabilitySetFromLegacyCaps builds a set for tests and callers that
// construct [Capabilities] structs directly, without a handshake. It records
// only the bool fields they supplied; a missing field is Denied rather than
// Unknown, matching the bool's historical false meaning in those fixtures.
func capabilitySetFromLegacyCaps(caps Capabilities, scope capability.Scope) capability.Set {
	if caps.Set.Len() > 0 {
		return caps.Set
	}
	observe := func(name string, on bool) capability.Entry {
		state := capability.Denied
		if on {
			state = capability.Advertised
		}
		return capability.Entry{
			Name: name,
			Observation: capability.Observation{
				State:  state,
				Source: capability.SourceDefault,
				Scope:  scope,
				Reason: "legacy Capabilities bool field",
			},
		}
	}
	return capability.New().With(
		observe(capability.LoadSession, caps.LoadSession),
		observe(capability.ResumeSession, caps.ResumeSession),
		observe(capability.ForkSession, caps.Fork),
		observe(capability.ListSessions, caps.ListSessions),
		observe(capability.DeleteSession, caps.DeleteSession),
		observe(capability.SystemPrompt, caps.SystemPrompt),
		observe(capability.PromptImages, caps.PromptImages),
		observe(capability.Subagents, caps.Subagents),
		observe(capability.Queue, caps.Queue),
		observe(capability.Steer, caps.Steer),
		observe(capability.LiveStreaming, caps.LiveStreaming),
		observe(capability.PermissionPresets, caps.PermissionPresets),
	)
}

// capabilityScope returns the identity scope for this connection.
func (w *ACPWorkspace) capabilityScope() capability.Scope {
	return capability.NewScope(w.agentInfo.Name, w.agentInfo.Version)
}

// capabilitySet returns the workspace-level capability set, falling back to
// the legacy bool projection when a test constructed the workspace without a
// handshake.
func (w *ACPWorkspace) capabilitySet() capability.Set {
	var base capability.Set
	switch {
	case w.capSet.Len() > 0:
		base = w.capSet
	case w.caps.Set.Len() > 0:
		base = w.caps.Set
	default:
		base = capabilitySetFromLegacyCaps(w.caps, w.capabilityScope())
	}
	w.capRuntimeMu.RLock()
	extra := w.runtimeCaps
	w.capRuntimeMu.RUnlock()
	if extra.Len() == 0 {
		return base
	}
	return base.Merge(extra)
}

// setRuntimeCapability overlays one post-initialize observation (for example
// a sideband handshake) on the workspace capability set.
func (w *ACPWorkspace) setRuntimeCapability(name string, obs capability.Observation) {
	w.capRuntimeMu.Lock()
	w.runtimeCaps = w.runtimeCaps.Set(name, obs)
	w.capRuntimeMu.Unlock()
}

// CapabilitySet implements [CapabilityHost].
func (w *ACPWorkspace) CapabilitySet() capability.Set {
	return w.capabilitySet()
}

// CapabilitySetForSession implements [CapabilityHost]. It returns the
// session-scoped observations when session/new recorded any, otherwise the
// workspace-level set.
func (w *ACPWorkspace) CapabilitySetForSession(sessionID string) capability.Set {
	w.mu.Lock()
	set, ok := w.sessionCaps[sessionID]
	w.mu.Unlock()
	if !ok || set.Len() == 0 {
		return w.capabilitySet()
	}
	w.capRuntimeMu.RLock()
	extra := w.runtimeCaps
	w.capRuntimeMu.RUnlock()
	if extra.Len() == 0 {
		return set
	}
	return set.Merge(extra)
}

// recordSessionCapabilities layers observations made by session/new over the
// workspace set. It is called after a successful session/new: a system prompt
// that the agent accepted with the request is a session-source confirmation.
// Only runtime state is recorded; nothing is persisted.
func (w *ACPWorkspace) recordSessionCapabilities(sessionID string, systemPromptSent bool) capability.Set {
	base := w.capabilitySet()
	if !systemPromptSent {
		return base
	}
	return base.Set(capability.SystemPrompt, capability.Observation{
		State:  capability.Advertised,
		Source: capability.SourceSession,
		Scope:  w.capabilityScope(),
		Reason: "accepted on session/new",
	})
}
