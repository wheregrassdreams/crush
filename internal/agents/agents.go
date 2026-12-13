// Package agents maps the identity an ACP agent reports in its initialize
// response to a presentation profile.
//
// Identity is presentation only. Nothing here selects protocol behavior:
// capabilities come from what the agent advertises, and extensions come from
// what both sides negotiate under _meta. In particular, a name match never
// turns on queueing, steering or any other protocol feature.
package agents

import (
	"encoding/json"
	"slices"
	"strings"

	acpsdk "github.com/coder/acp-go-sdk"
)

// Built-in profile IDs. Generic is the fallback for an agent this frontend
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

// Profile is a presentation profile for one ACP agent family.
//
// Match only fills ID, SkillPrefix and MetaKeys. NativeQueue is set by the
// handshake when the agent echoes the queue extension, never from a name.
type Profile struct {
	// ID is the stable profile identifier, e.g. "claude-code".
	ID string
	// Match holds case-insensitive name prefixes that select this
	// profile.
	Match []string
	// SkillPrefix is the command-name prefix under which the agent
	// advertises skills, e.g. "skill:". It is stripped for display only:
	// the composer always inserts the exact advertised name.
	SkillPrefix string
	// MetaKeys lists the _meta namespaces this profile understands.
	// Informational: it does not gate capability checks.
	MetaKeys []string
	// NativeQueue reports whether the agent negotiated native prompt
	// queueing. It is only ever set from the initialize handshake.
	NativeQueue bool
}

// builtins is the profile table, in match order. Generic is not listed: it
// is the fallback.
var builtins = []Profile{
	{ID: ClaudeCodeID, Match: []string{"claude"}, SkillPrefix: "skill:"},
	{ID: CodexID, Match: []string{"codex"}},
	{ID: GeminiID, Match: []string{"gemini"}},
	{ID: DSHID, Match: []string{"dsh", "deepseek"}, SkillPrefix: "skill:", MetaKeys: []string{CrushMetaKey}},
	{ID: OpenCodeID, Match: []string{"opencode"}},
	{ID: CrushID, Match: []string{"crush"}, MetaKeys: []string{CrushMetaKey}},
}

// Detect returns the presentation profile for an agent identity. info may be
// nil, and meta is the raw initialize response _meta; unrecognized agents get
// the generic profile. NativeQueue is always false on the returned profile
// until the caller sets it from the negotiated extensions.
func Detect(info *acpsdk.Implementation, meta json.RawMessage) *Profile {
	_ = meta // Identity comes from the name; extensions are negotiated separately.
	name := ""
	if info != nil {
		name = strings.ToLower(strings.TrimSpace(info.Name))
	}
	if name != "" {
		for _, profile := range builtins {
			for _, prefix := range profile.Match {
				if strings.HasPrefix(name, prefix) {
					return clone(profile.ID, profile.Match, profile.SkillPrefix, profile.MetaKeys)
				}
			}
		}
	}
	return clone(GenericID, nil, "", nil)
}

// clone copies a profile so callers can set negotiated fields without
// mutating the built-in table or sharing its slices.
func clone(id string, match []string, skillPrefix string, metaKeys []string) *Profile {
	return &Profile{
		ID:          id,
		Match:       append([]string(nil), match...),
		SkillPrefix: skillPrefix,
		MetaKeys:    append([]string(nil), metaKeys...),
	}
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
// the only source of native-queue support; an agent name never implies it.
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
