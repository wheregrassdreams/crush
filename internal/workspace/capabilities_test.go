package workspace

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/agents"
	"github.com/charmbracelet/crush/internal/capability"
)

func fullAgentCapabilities() acpsdk.AgentCapabilities {
	return acpsdk.AgentCapabilities{
		LoadSession: true,
		SessionCapabilities: acpsdk.SessionCapabilities{
			Resume:       &acpsdk.SessionResumeCapabilities{},
			Fork:         &acpsdk.SessionForkCapabilities{},
			List:         &acpsdk.SessionListCapabilities{},
			Delete:       &acpsdk.SessionDeleteCapabilities{},
			SystemPrompt: &acpsdk.SessionSystemPromptCapabilities{},
		},
		PromptCapabilities: acpsdk.PromptCapabilities{
			Image:           true,
			Audio:           true,
			EmbeddedContext: true,
		},
	}
}

func TestCapabilitySetFromInitializeProvenance(t *testing.T) {
	t.Parallel()

	info := AgentInfo{Name: "dsh", Version: "0.1.0"}
	meta := json.RawMessage(`{"crush":{"extensions":["queue"]}}`)
	caps := acpsdk.AgentCapabilities{
		LoadSession: true,
		SessionCapabilities: acpsdk.SessionCapabilities{
			List:   &acpsdk.SessionListCapabilities{},
			Resume: &acpsdk.SessionResumeCapabilities{},
		},
		PromptCapabilities: acpsdk.PromptCapabilities{Image: true},
	}
	set := capabilitySetFromInitialize(info, caps, meta)
	scope := capability.NewScope("dsh", "0.1.0")

	// Advertised observations come from initialize with the full scope.
	load := set.Get(capability.LoadSession)
	require.Equal(t, capability.Advertised, load.State)
	require.Equal(t, capability.SourceInitialize, load.Source)
	require.Equal(t, scope, load.Scope)
	require.Equal(t, "dsh@0.1.0", load.Scope.String())

	list := set.Get(capability.ListSessions)
	require.Equal(t, capability.Advertised, list.State)
	require.Equal(t, capability.SourceInitialize, list.Source)

	// Missing capabilities are denied, with the identity that produced the
	// denial and a reason. They stay scoped to this version.
	fork := set.Get(capability.ForkSession)
	require.Equal(t, capability.Denied, fork.State)
	require.Equal(t, capability.SourceInitialize, fork.Source)
	require.Equal(t, scope, fork.Scope)
	require.Contains(t, fork.Reason, "sessionCapabilities.fork")

	deleteSession := set.Get(capability.DeleteSession)
	require.Equal(t, capability.Denied, deleteSession.State)
	require.Equal(t, capability.SourceInitialize, deleteSession.Source)

	sysPrompt := set.Get(capability.SystemPrompt)
	require.Equal(t, capability.Denied, sysPrompt.State)
	require.Contains(t, sysPrompt.Reason, "systemPrompt")

	images := set.Get(capability.PromptImages)
	require.Equal(t, capability.Advertised, images.State)
	require.Equal(t, capability.SourceInitialize, images.Source)

	audio := set.Get(capability.PromptAudio)
	require.Equal(t, capability.Denied, audio.State)
	require.Contains(t, audio.Reason, "audio")

	// Negotiation is its own source: queue was declared and echoed, steer
	// was declared but not echoed (denied), never inferred from the name.
	queue := set.Get(capability.Queue)
	require.Equal(t, capability.Advertised, queue.State)
	require.Equal(t, capability.SourceNegotiation, queue.Source)
	require.Equal(t, scope, queue.Scope)

	steer := set.Get(capability.Steer)
	require.Equal(t, capability.Denied, steer.State)
	require.Equal(t, capability.SourceNegotiation, steer.Source)
	require.Equal(t, scope, steer.Scope)
	require.Contains(t, steer.Reason, "steer")
	require.Contains(t, steer.Reason, "echo")

	// Existing workspace.Capabilities bool fields derive from the set.
	derived := capabilitiesFromSet(set)
	require.True(t, derived.LoadSession)
	require.True(t, derived.ListSessions)
	require.True(t, derived.ResumeSession)
	require.True(t, derived.PromptImages)
	require.False(t, derived.Fork)
	require.False(t, derived.DeleteSession)
	require.False(t, derived.SystemPrompt)
	require.False(t, derived.Steer)
	require.True(t, derived.Queue)
	require.True(t, derived.Subagents)
	require.Equal(t, set, derived.Set)

	w := &ACPWorkspace{agentInfo: info, capSet: set, caps: derived}
	w.caps = capabilitiesFromSet(w.capSet)
	require.Equal(t, derived, w.Capabilities())
	host, ok := any(w).(CapabilityHost)
	require.True(t, ok, "ACPWorkspace must expose the capability set")
	require.Equal(t, set, host.CapabilitySet())
	require.Equal(t, set, host.CapabilitySetForSession("missing"))
}

func TestCapabilitySetAllAdvertised(t *testing.T) {
	t.Parallel()

	set := capabilitySetFromInitialize(
		AgentInfo{Name: "agent", Version: "2.0.0"},
		fullAgentCapabilities(),
		json.RawMessage(`{"crush":{"extensions":["queue","steer"]}}`),
	)
	for _, name := range []string{
		capability.LoadSession,
		capability.ResumeSession,
		capability.ForkSession,
		capability.ListSessions,
		capability.DeleteSession,
		capability.SystemPrompt,
		capability.PromptImages,
		capability.PromptAudio,
		capability.PromptEmbeddedContext,
		capability.Queue,
		capability.Steer,
	} {
		obs := set.Get(name)
		require.Equal(t, capability.Advertised, obs.State, name)
		require.True(t, obs.Bool(), name)
		require.Equal(t, "agent@2.0.0", obs.Scope.String(), name)
	}
	caps := capabilitiesFromSet(set)
	require.True(t, caps.LoadSession)
	require.True(t, caps.ResumeSession)
	require.True(t, caps.Fork)
	require.True(t, caps.ListSessions)
	require.True(t, caps.DeleteSession)
	require.True(t, caps.SystemPrompt)
	require.True(t, caps.PromptImages)
	require.True(t, caps.Queue)
	require.True(t, caps.Steer)
}

func TestCapabilitiesDeriveAndLegacyFallback(t *testing.T) {
	t.Parallel()

	// A set where only some capabilities are advertised projects Unknown
	// and Denied to false; Unknown never reads as true.
	set := capability.New().
		Set(capability.LoadSession, capability.Observation{State: capability.Advertised}).
		Set(capability.PromptImages, capability.Observation{State: capability.Unknown}).
		Set(capability.SystemPrompt, capability.Observation{State: capability.Denied}).
		Set(capability.Queue, capability.Observation{State: capability.Unknown})
	caps := capabilitiesFromSet(set)
	require.True(t, caps.LoadSession)
	require.False(t, caps.PromptImages, "Unknown must not derive true")
	require.False(t, caps.SystemPrompt)
	require.False(t, caps.Queue, "Unknown queue is not native queue")

	// Tests and legacy callers that build Capabilities directly still work:
	// the workspace falls back to a set built from the bool fields.
	w := &ACPWorkspace{caps: Capabilities{
		LoadSession:  true,
		SystemPrompt: true,
		PromptImages: true,
		Queue:        true,
	}}
	legacy := w.CapabilitySet()
	require.Equal(t, capability.Advertised, legacy.Get(capability.LoadSession).State)
	require.Equal(t, capability.SourceDefault, legacy.Get(capability.LoadSession).Source)
	require.Equal(t, capability.Denied, legacy.Get(capability.ForkSession).State)
	require.True(t, legacy.Bool(capability.Queue))
	require.True(t, w.Capabilities().Set.Bool(capability.PromptImages))
}

// TestNameAndFlavorCannotChangeCapabilities is the hard rule for P0-6 and
// P1-9: an agent's name or presentation flavor can never change a capability
// value; only an observation can.
func TestNameAndFlavorCannotChangeCapabilities(t *testing.T) {
	t.Parallel()

	agentCaps := fullAgentCapabilities()
	meta := json.RawMessage(`{"crush":{"extensions":["queue"]}}`)
	first := capabilitySetFromInitialize(AgentInfo{Name: "dsh", Version: "0.1.0"}, agentCaps, meta)
	second := capabilitySetFromInitialize(AgentInfo{Name: "claude-code-acp", Version: "9.9.9"}, agentCaps, meta)

	names := []string{
		capability.LoadSession,
		capability.ResumeSession,
		capability.ForkSession,
		capability.ListSessions,
		capability.DeleteSession,
		capability.SystemPrompt,
		capability.PromptImages,
		capability.PromptAudio,
		capability.PromptEmbeddedContext,
		capability.Subagents,
		capability.Queue,
		capability.Steer,
	}
	for _, name := range names {
		a, b := first.Get(name), second.Get(name)
		require.Equal(t, a.State, b.State, "%s state must not depend on agent name", name)
		require.Equal(t, a.Source, b.Source, "%s source must not depend on agent name", name)
		require.Equal(t, a.Reason, b.Reason, "%s reason must not depend on agent name", name)
		require.Equal(t, "dsh@0.1.0", a.Scope.String(), name)
		require.Equal(t, "claude-code-acp@9.9.9", b.Scope.String(), name)
	}

	// A workspace whose queue observation was denied stays denied even if
	// its flavor is mutated to look like a queue-capable flavor.
	denied := capabilitySetFromInitialize(
		AgentInfo{Name: "claude-code-acp", Version: "0.1.0"},
		agentCaps,
		nil, // steer/queue not echoed
	)
	require.Equal(t, capability.Denied, denied.Get(capability.Queue).State)
	w := &ACPWorkspace{
		agentInfo:   AgentInfo{Name: "claude-code-acp", Version: "0.1.0"},
		capSet:      denied,
		caps:        capabilitiesFromSet(denied),
		agentFlavor: agents.Detect(&acpsdk.Implementation{Name: "claude-code-acp"}, nil),
	}
	before := w.CapabilitySet()
	w.agentFlavor.ID = agents.DSHID
	w.agentFlavor.Match = append(w.agentFlavor.Match, "queue")
	w.agentFlavor.MetaKeys = append(w.agentFlavor.MetaKeys, agents.CrushMetaKey)
	require.Equal(t, before, w.CapabilitySet(), "mutating the flavor must not change the capability set")
	require.False(t, w.CapabilitySet().Bool(capability.Queue))
	_, _, _, _, nativeQueue := w.AgentIdentity()
	require.False(t, nativeQueue, "identity must read the negotiated set, not the flavor")
	require.Equal(t, queueClient, w.queueStrategy())

	// Only an observation changes the value.
	observed := before.Set(capability.Queue, capability.Observation{
		State:  capability.Advertised,
		Source: capability.SourceNegotiation,
		Scope:  capability.NewScope("claude-code-acp", "0.1.0"),
	})
	w2 := &ACPWorkspace{
		agentInfo: w.agentInfo,
		capSet:    observed,
		caps:      capabilitiesFromSet(observed),
	}
	require.True(t, w2.CapabilitySet().Bool(capability.Queue))
	require.Equal(t, queueNative, w2.queueStrategy())
}

// TestFlavorHintsCannotChangeCapabilities is the P1-9 guard: a flavor with
// every allowed hint populated (name match, display fallback, skill prefix,
// _meta namespaces, tool renderers, context files and launch hints) leaves
// the negotiated capability.Set identical, and exercising or mutating any
// flavor path cannot write a capability.
func TestFlavorHintsCannotChangeCapabilities(t *testing.T) {
	t.Parallel()

	info := AgentInfo{Name: "claude-code-acp", Version: "0.1.0"}
	base := capabilitySetFromInitialize(info, fullAgentCapabilities(), nil)
	require.Equal(t, capability.Denied, base.Get(capability.Queue).State)
	require.Equal(t, capability.Denied, base.Get(capability.Steer).State)

	flavor := &agents.Flavor{
		ID:            agents.DSHID,
		Match:         []string{"claude", "deepseek"},
		DisplayName:   "Claude Code",
		SkillPrefix:   "skill:",
		MetaKeys:      []string{agents.CrushMetaKey, "vendor"},
		ToolRenderers: map[string]string{"edit": "edit", "bash": "bash"},
		ContextFiles:  []string{"AGENTS.md", "CLAUDE.md"},
		LaunchHints:   agents.LaunchHints{Transport: "stdio"},
	}
	w := &ACPWorkspace{
		agentInfo:       info,
		capSet:          base,
		caps:            capabilitiesFromSet(base),
		agentFlavor:     flavor,
		agentExtensions: nil,
	}
	before := w.CapabilitySet()
	require.Equal(t, base, before)

	// Reading every presentation hint leaves the capability table identical.
	name, title, version, flavorID, nativeQueue := w.AgentIdentity()
	require.Equal(t, info.Name, name)
	require.Empty(t, title)
	require.Equal(t, info.Version, version)
	require.Equal(t, agents.DSHID, flavorID)
	require.False(t, nativeQueue)
	require.Equal(t, "skill:", w.AgentSkillPrefix())
	require.Equal(t, before, w.CapabilitySet())
	require.Equal(t, before, w.CapabilitySetForSession("sess-1"))

	// No flavor path may write capabilities, even when every hint is
	// mutated and the presentation surface is read again.
	flavor.ID = agents.CrushID
	flavor.Match = append(flavor.Match, "queue")
	flavor.DisplayName = "Mutated"
	flavor.SkillPrefix = ""
	flavor.MetaKeys = append(flavor.MetaKeys, "other")
	flavor.ToolRenderers["bash"] = "mutated"
	delete(flavor.ToolRenderers, "edit")
	flavor.ContextFiles[0] = "OTHER.md"
	flavor.LaunchHints.Transport = "http"
	require.Equal(t, before, w.CapabilitySet())
	require.Equal(t, capability.Denied, w.CapabilitySet().Get(capability.Queue).State)
	require.False(t, w.CapabilitySet().Bool(capability.Queue))
	require.False(t, w.CapabilitySet().Bool(capability.Steer))
	_, _, _, flavorID, nativeQueue = w.AgentIdentity()
	require.Equal(t, agents.CrushID, flavorID)
	require.False(t, nativeQueue)
	require.Empty(t, w.AgentSkillPrefix())
	require.Equal(t, queueClient, w.queueStrategy())
}

func TestCreateSessionRecordsSessionProvenance(t *testing.T) {
	t.Parallel()

	io := &fakeSessionIO{}
	w, _ := newHistoryTestWorkspace(t, Capabilities{}, io)
	require.NoError(t, os.WriteFile(
		filepath.Join(w.cwd, "AGENTS.md"),
		[]byte("session prompt rules"),
		0o644,
	))
	agentCaps := acpsdk.AgentCapabilities{
		SessionCapabilities: acpsdk.SessionCapabilities{
			SystemPrompt: &acpsdk.SessionSystemPromptCapabilities{},
		},
	}
	w.agentInfo = AgentInfo{Name: "mockagent", Version: "0.3.0"}
	w.capSet = capabilitySetFromInitialize(w.agentInfo, agentCaps, nil)
	w.caps = capabilitiesFromSet(w.capSet)
	configIO := &fakeConfigIO{
		base:    modelConfigOptions("model-a", "model-a"),
		session: make(map[acpsdk.SessionId][]acpsdk.SessionConfigOption),
	}
	w.configIO = configIO

	sess, err := w.CreateSession(context.Background(), "provenance")
	require.NoError(t, err)

	// The workspace-level value keeps its initialize provenance.
	workspaceObs := w.CapabilitySet().Get(capability.SystemPrompt)
	require.Equal(t, capability.Advertised, workspaceObs.State)
	require.Equal(t, capability.SourceInitialize, workspaceObs.Source)

	// session/new layered a session-source confirmation for this session.
	sessionSet := w.CapabilitySetForSession(sess.ID)
	sessionObs := sessionSet.Get(capability.SystemPrompt)
	require.Equal(t, capability.Advertised, sessionObs.State)
	require.Equal(t, capability.SourceSession, sessionObs.Source)
	require.Equal(t, capability.NewScope("mockagent", "0.3.0"), sessionObs.Scope)
	require.Contains(t, sessionObs.Reason, "session/new")
	require.Equal(t, capability.Denied, sessionSet.Get(capability.LoadSession).State)
	// Other sessions do not inherit this session's observation.
	require.Equal(t, capability.SourceInitialize,
		w.CapabilitySetForSession("other").Get(capability.SystemPrompt).Source)
}
