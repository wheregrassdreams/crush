// Package capability records what an ACP agent can do as a tri-state value
// with provenance, instead of treating every answer as a boolean.
//
// Each capability is one of three states: Advertised, Denied or Unknown.
// Unknown is not false: it selects a conservative strategy and is never read
// as true. Every observation also carries the Source that produced it, the
// Scope (the agent's name@version), and an optional Reason. A denial from one
// agent version must not silence an affordance on another, so negative
// observations are scoped to the identity that produced them.
//
// Negative observations are runtime-only for now. They live in an in-memory
// Set for the lifetime of one workspace connection and are never written to
// the config or to a data file. A future persisted store would own pruning:
// it would drop Denied rows whose Scope (name@version) is no longer the
// connected agent, since a "no" from 0.4.x must not apply to 0.5.0. No config
// store exists for capabilities today.
//
// A Set is immutable and cheap to copy: the zero value is a usable empty set,
// and Set/With return a new Set that shares untouched entries. There is no
// package-level mutable state and no capability is ever populated from an
// agent name or presentation profile; only observations (initialize,
// session/new, probes and negotiation) may change a value.
package capability

import (
	"fmt"
	"strings"
)

// State is a capability's tri-state answer. The zero value is Unknown, so a
// missing observation can never silently look like an advertised feature.
type State uint8

const (
	// Unknown means no observation has answered this capability yet. It is
	// deliberately distinct from Denied.
	Unknown State = iota
	// Advertised means an observation confirmed the capability is available.
	Advertised
	// Denied means an observation confirmed the capability is not available
	// for the observed scope.
	Denied
)

// Bool reports availability for bool-shaped call sites. Only Advertised is
// true; both Unknown and Denied are false. Unknown must not read as true.
func (s State) Bool() bool { return s == Advertised }

// String returns the lowercase state name used in provenance reports.
func (s State) String() string {
	switch s {
	case Advertised:
		return "advertised"
	case Denied:
		return "denied"
	default:
		return "unknown"
	}
}

// Source identifies what observation produced a capability value.
type Source string

const (
	// SourceInitialize is the agentCapabilities block of initialize.
	SourceInitialize Source = "initialize"
	// SourceSession is an observation made while creating or attaching to
	// a session (session/new, session/resume, session/load).
	SourceSession Source = "session"
	// SourceProbe is a read-only check that answered a previously Unknown
	// capability.
	SourceProbe Source = "probe"
	// SourceDefault is the pessimistic fallback used when nothing observed
	// the capability.
	SourceDefault Source = "default"
	// SourceNegotiation is an extension echoed under _meta after the client
	// declared it.
	SourceNegotiation Source = "negotiation"
	// SourceSideband is a live sideband handshake: the local sideband server
	// advertised a ready streaming feature for this workspace.
	SourceSideband Source = "sideband"
)

// Valid reports whether s is one of the known sources.
func (s Source) Valid() bool {
	switch s {
	case SourceInitialize, SourceSession, SourceProbe, SourceDefault, SourceNegotiation, SourceSideband:
		return true
	}
	return false
}

// Scope identifies the agent identity an observation applies to, written as
// name@version. A denial is tied to this scope: a "no" from 0.4.x must not
// silence the affordance on 0.5.0.
type Scope struct {
	// Name is the agent implementation name reported by initialize.
	Name string
	// Version is the agent implementation version reported by initialize.
	Version string
}

// NewScope builds a scope from a reported agent name and version.
func NewScope(name, version string) Scope {
	return Scope{
		Name:    strings.TrimSpace(name),
		Version: strings.TrimSpace(version),
	}
}

// String renders the scope as name@version. When one half is missing it
// renders what is known; an empty scope renders as the empty string.
func (s Scope) String() string {
	name := strings.TrimSpace(s.Name)
	version := strings.TrimSpace(s.Version)
	switch {
	case name == "" && version == "":
		return ""
	case version == "":
		return name
	case name == "":
		return "@" + version
	default:
		return name + "@" + version
	}
}

// IsZero reports whether neither the name nor the version is known.
func (s Scope) IsZero() bool {
	return strings.TrimSpace(s.Name) == "" && strings.TrimSpace(s.Version) == ""
}

// ParseScope splits a name@version string back into a Scope. The version is
// everything after the first "@" so names containing "@" are not split; a
// string without "@" is treated as a name with no version.
func ParseScope(raw string) Scope {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Scope{}
	}
	if name, version, ok := strings.Cut(raw, "@"); ok {
		return Scope{Name: name, Version: version}
	}
	return Scope{Name: raw}
}

// Observation is one row of the capability table:
// capability | value | scope (name@version) | source | note.
type Observation struct {
	State  State
	Source Source
	Scope  Scope
	// Reason explains a Denied or Unknown observation, and optionally why
	// an Advertised value was observed. It is free-form and may be empty.
	Reason string
}

// Bool reports availability for bool-shaped call sites. Only Advertised is
// true; Unknown and Denied are both false.
func (o Observation) Bool() bool { return o.State.Bool() }

// Known reports whether an observation has answered the capability.
func (o Observation) Known() bool { return o.State != Unknown }

// Capability names. They are stable keys in the set and do not change with
// the agent identity.
const (
	LoadSession           = "session.load"
	ResumeSession         = "session.resume"
	ForkSession           = "session.fork"
	ListSessions          = "session.list"
	DeleteSession         = "session.delete"
	SystemPrompt          = "system.prompt"
	PromptImages          = "prompt.images"
	PromptAudio           = "prompt.audio"
	PromptEmbeddedContext = "prompt.embedded_context"
	Queue                 = "queue"
	Steer                 = "steer"
	Subagents             = "subagents"
	// LiveStreaming reports that the sideband handshake negotiated the
	// ready streaming feature. It is observed only from the sideband
	// connection, never inferred from the agent name.
	LiveStreaming = "streaming.live"
	// PermissionPresets reports that the sideband handshake negotiated the
	// ready permissions feature and subscribed to its channel, so permission
	// presets and approval metadata are available.
	PermissionPresets = "permissions.presets"
	// Permissions is an alias for PermissionPresets.
	Permissions = PermissionPresets
)

// Entry pairs a capability name with one observation for [Set.With].
type Entry struct {
	Name        string
	Observation Observation
}

// Set is an immutable, cheap-to-copy table of capability observations.
// A zero-value Set is a valid empty set. Methods never mutate the receiver or
// the returned map; callers that hold a Set can safely share it across
// goroutines as long as no new Set is written to the same variable.
type Set struct {
	entries map[string]Observation
}

// New returns an empty Set.
func New() Set { return Set{} }

// Get returns the observation for name. A capability that was never observed
// is Unknown with no source or scope; it is never inferred as true.
func (s Set) Get(name string) Observation {
	if obs, ok := s.entries[name]; ok {
		return obs
	}
	return Observation{State: Unknown}
}

// Bool is the bool-shaped helper for existing call sites. It returns true
// only when the capability is Advertised; Unknown and Denied both return
// false, so an unobserved capability can never silently read as true.
func (s Set) Bool(name string) bool { return s.Get(name).State.Bool() }

// Has reports whether name has an observation in the set.
func (s Set) Has(name string) bool {
	_, ok := s.entries[name]
	return ok
}

// Len returns the number of recorded observations.
func (s Set) Len() int { return len(s.entries) }

// Set returns a new Set with name recorded as obs. The receiver is unchanged
// and untouched entries are shared.
func (s Set) Set(name string, obs Observation) Set {
	return s.With(Entry{Name: name, Observation: obs})
}

// With returns a new Set with all entries applied in order. Later entries for
// the same name win. The receiver is unchanged.
func (s Set) With(entries ...Entry) Set {
	if len(entries) == 0 {
		return s
	}
	next := make(map[string]Observation, len(s.entries)+len(entries))
	for name, obs := range s.entries {
		next[name] = obs
	}
	for _, entry := range entries {
		next[entry.Name] = entry.Observation
	}
	return Set{entries: next}
}

// Without returns a new Set with name removed. The receiver is unchanged.
func (s Set) Without(name string) Set {
	if !s.Has(name) {
		return s
	}
	next := make(map[string]Observation, len(s.entries)-1)
	for key, obs := range s.entries {
		if key != name {
			next[key] = obs
		}
	}
	return Set{entries: next}
}

// Merge returns a new Set with other's observations applied over s. Later
// (other) values win. Both inputs are unchanged.
func (s Set) Merge(other Set) Set {
	if len(other.entries) == 0 {
		return s
	}
	next := make(map[string]Observation, len(s.entries)+len(other.entries))
	for name, obs := range s.entries {
		next[name] = obs
	}
	for name, obs := range other.entries {
		next[name] = obs
	}
	return Set{entries: next}
}

// Entries returns a copy of the observation table so callers can iterate or
// display provenance without aliasing the set.
func (s Set) Entries() map[string]Observation {
	if len(s.entries) == 0 {
		return nil
	}
	out := make(map[string]Observation, len(s.entries))
	for name, obs := range s.entries {
		out[name] = obs
	}
	return out
}

// UnavailableError reports why a capability-gated action cannot run. It is
// returned instead of emulating an unavailable method, so callers can show
// the state, source, scope and reason.
type UnavailableError struct {
	Capability  string
	Observation Observation
}

// Error implements error.
func (e *UnavailableError) Error() string {
	state := e.Observation.State.String()
	prefix := "capability"
	if e.Capability != "" {
		prefix = fmt.Sprintf("capability %q", e.Capability)
	}
	parts := []string{"state=" + state}
	if e.Observation.Source != "" {
		parts = append(parts, "source="+string(e.Observation.Source))
	}
	if scope := e.Observation.Scope.String(); scope != "" {
		parts = append(parts, "scope="+scope)
	}
	if e.Observation.Reason != "" {
		parts = append(parts, "reason="+e.Observation.Reason)
	}
	return fmt.Sprintf("%s is unavailable (%s)", prefix, strings.Join(parts, ", "))
}

// Unavailable returns an UnavailableError when name is not Advertised. It
// returns nil only when the capability is Advertised. It is the shared
// honest-failure helper for capability-gated actions.
func (s Set) Unavailable(name string) error {
	obs := s.Get(name)
	if obs.State == Advertised {
		return nil
	}
	return &UnavailableError{Capability: name, Observation: obs}
}
