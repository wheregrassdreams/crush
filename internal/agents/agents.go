// Package agents maps the identity an ACP agent reports in its initialize
// response to a presentation flavor.
//
// A flavor is a hint sheet for the frontend, never a behavior switch. The
// complete allowed surface is:
//
//   - display name/title fallback;
//   - skill command prefix (for example "skill:");
//   - _meta namespaces the frontend may inspect;
//   - presentation-only preferred renderers for known tool names;
//   - context-file conventions that only affect what the client appends
//     when the agent advertises systemPrompt;
//   - future launch and transport hints.
//
// Everything else is forbidden on a flavor: toggling or overriding a
// capability, choosing a protocol method, changing permission semantics,
// rewriting prompt text the agent did not ask for, or overriding a
// capability tri-state answer. Capabilities come only from what the agent
// advertises and negotiates; a name match never turns on queueing, steering
// or any other protocol feature.
package agents

import (
	"encoding/json"
	"slices"
	"strings"

	acpsdk "github.com/coder/acp-go-sdk"
)

// Built-in flavor IDs. Generic is the fallback for an agent this frontend
// has no presentation hints for.
const (
	GenericID    = "generic"
	ClaudeCodeID = "claude-code"
	CodexID      = "codex"
	GeminiID     = "gemini"
	DSHID        = "dsh"
	OpenCodeID   = "opencode"
	CrushID      = "crush"
)

// CrushMetaKey is the _meta namespace this client uses for its extensions.
// ACP reserves _meta for implementation-specific data and gives its keys no
// protocol meaning.
const CrushMetaKey = "crush"

// Extension names inside the "crush" _meta namespace.
const (
	// ExtensionQueue means the agent handles prompt queueing natively.
	ExtensionQueue = "queue"
	// ExtensionSteer means the agent accepts a steering message while a
	// turn is still in flight.
	ExtensionSteer = "steer"
)

// Flavor is the presentation flavor for one ACP agent family.
//
// Allowed surface (presentation only):
//   - ID and Match identify the flavor from the reported agent name;
//   - DisplayName is a display name/title fallback;
//   - SkillPrefix is the command prefix under which skills are advertised;
//   - MetaKeys lists the _meta namespaces the frontend may inspect;
//   - ToolRenderers maps known tool names to preferred presentation
//     renderers;
//   - ContextFiles holds context-file conventions that only affect what the
//     client appends when the agent advertises systemPrompt;
//   - LaunchHints holds future launch/transport hints.
//
// Forbidden surface (never on a Flavor):
//   - toggling, setting or overriding any capability;
//   - choosing a protocol method;
//   - changing permission semantics;
//   - rewriting prompt text the agent did not ask for;
//   - overriding a capability tri-state answer or its provenance.
//
// Capabilities live only in internal/capability and are produced solely by
// observations (initialize, session/new, probes and negotiation). In
// particular, a Flavor has no NativeQueue or any other capability field, and
// a guard test proves that populating every hint leaves a capability.Set
// identical.
type Flavor struct {
	// ID is the stable flavor identifier, e.g. "claude-code".
	ID string
	// Match holds case-insensitive name prefixes that select this flavor.
	Match []string
	// DisplayName is the fallback display name/title used when the agent
	// reports no usable name or title. Presentation only.
	DisplayName string
	// SkillPrefix is the command-name prefix under which the agent
	// advertises skills, e.g. "skill:". It is stripped for display only:
	// the composer always inserts the exact advertised name.
	SkillPrefix string
	// MetaKeys lists the _meta namespaces this flavor understands.
	// Informational for presentation; it does not gate capability checks.
	MetaKeys []string
	// ToolRenderers maps an advertised tool name to the presentation
	// renderer the frontend should prefer for it. It never changes how a
	// call is executed, what it is allowed to do, or whether it succeeds.
	ToolRenderers map[string]string
	// ContextFiles lists context-file conventions this flavor prefers.
	// They only affect what the client appends to session/new when the
	// agent advertises systemPrompt; they never rewrite agent prompt text.
	ContextFiles []string
	// LaunchHints holds future launch and transport preferences. Nothing
	// reads them yet; they may never choose a protocol method or a
	// capability.
	LaunchHints LaunchHints
}

// LaunchHints is the reserved surface for future launch and transport
// presentation hints. It is separate from capabilities and from protocol
// method selection.
type LaunchHints struct {
	// Transport is a future transport hint (for example "stdio"). It is
	// not read by any code path today.
	Transport string
}

// builtins is the flavor table, in match order. Generic is not listed: it
// is the fallback.
var builtins = []Flavor{
	{ID: ClaudeCodeID, Match: []string{"claude"}, SkillPrefix: "skill:"},
	{ID: CodexID, Match: []string{"codex"}},
	{ID: GeminiID, Match: []string{"gemini"}},
	{ID: DSHID, Match: []string{"dsh", "deepseek"}, SkillPrefix: "skill:", MetaKeys: []string{CrushMetaKey}},
	{ID: OpenCodeID, Match: []string{"opencode"}},
	{ID: CrushID, Match: []string{"crush"}, MetaKeys: []string{CrushMetaKey}},
}

// Detect returns the presentation flavor for an agent identity. info may be
// nil, and meta is the raw initialize response _meta; unrecognized agents get
// the generic flavor. The flavor carries only presentation hints; negotiated
// behavior is recorded separately in the capability set.
func Detect(info *acpsdk.Implementation, meta json.RawMessage) *Flavor {
	_ = meta // Identity comes from the name; negotiation lives in capabilities.
	name := ""
	if info != nil {
		name = strings.ToLower(strings.TrimSpace(info.Name))
	}
	if name != "" {
		for _, flavor := range builtins {
			for _, prefix := range flavor.Match {
				if strings.HasPrefix(name, prefix) {
					return clone(flavor)
				}
			}
		}
	}
	return clone(Flavor{ID: GenericID})
}

// clone copies a flavor so callers cannot mutate the built-in table or share
// its slices and map.
func clone(flavor Flavor) *Flavor {
	out := &Flavor{
		ID:           flavor.ID,
		Match:        append([]string(nil), flavor.Match...),
		DisplayName:  flavor.DisplayName,
		SkillPrefix:  flavor.SkillPrefix,
		MetaKeys:     append([]string(nil), flavor.MetaKeys...),
		ContextFiles: append([]string(nil), flavor.ContextFiles...),
		LaunchHints:  flavor.LaunchHints,
	}
	if flavor.ToolRenderers != nil {
		out.ToolRenderers = make(map[string]string, len(flavor.ToolRenderers))
		for name, renderer := range flavor.ToolRenderers {
			out.ToolRenderers[name] = renderer
		}
	}
	return out
}

// ClientMeta returns the client capabilities _meta this frontend declares in
// initialize. It offers the queue and steer extensions in the "crush"
// namespace; a capability is on only when the agent echoes it back.
func ClientMeta() acpsdk.Meta {
	payload, err := json.Marshal(map[string]any{
		"extensions": declaredExtensions(),
	})
	if err != nil {
		return nil
	}
	return acpsdk.Meta{CrushMetaKey: payload}
}

// declaredExtensions lists the extension names this client offers.
func declaredExtensions() []string {
	return []string{ExtensionQueue, ExtensionSteer}
}

// Extensions parses the extension names an agent echoed under
// _meta.crush.extensions. Only names this client declared are returned, in
// echo order and without duplicates, so an echo cannot invent an extension.
// A missing, null or malformed _meta yields nil.
func Extensions(meta json.RawMessage) []string {
	if len(meta) == 0 {
		return nil
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(meta, &envelope); err != nil {
		return nil
	}
	raw, ok := envelope[CrushMetaKey]
	if !ok {
		return nil
	}
	var payload struct {
		Extensions []string `json:"extensions"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	declared := declaredExtensions()
	var out []string
	for _, ext := range payload.Extensions {
		if !slices.Contains(declared, ext) || slices.Contains(out, ext) {
			continue
		}
		out = append(out, ext)
	}
	return out
}

// NativeQueue reports whether the agent echoed the queue extension. This is
// the only source of native-queue support; an agent name or flavor never
// implies it.
func NativeQueue(meta json.RawMessage) bool {
	return slices.Contains(Extensions(meta), ExtensionQueue)
}

// MetaJSON encodes an SDK _meta map as raw JSON for [Detect] and
// [Extensions]. It returns nil for an empty map.
func MetaJSON(meta acpsdk.Meta) json.RawMessage {
	if len(meta) == 0 {
		return nil
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return nil
	}
	return raw
}
