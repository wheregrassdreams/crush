package agents

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/capability"
)

func TestDetectBuiltins(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		agent    string
		wantID   string
		skill    string
		metaKeys []string
	}{
		{name: "claude code", agent: "claude-code-acp", wantID: ClaudeCodeID, skill: "skill:"},
		{name: "claude case insensitive", agent: "ClAuDe", wantID: ClaudeCodeID, skill: "skill:"},
		{name: "codex", agent: "codex-acp", wantID: CodexID},
		{name: "gemini", agent: "gemini-cli", wantID: GeminiID},
		{name: "dsh", agent: "dsh-agent", wantID: DSHID, skill: "skill:", metaKeys: []string{CrushMetaKey}},
		{name: "deepseek alias", agent: "deepseek", wantID: DSHID, skill: "skill:", metaKeys: []string{CrushMetaKey}},
		{name: "opencode", agent: "opencode", wantID: OpenCodeID},
		{name: "crush", agent: "crush-acp", wantID: CrushID, metaKeys: []string{CrushMetaKey}},
		{name: "unknown", agent: "some-new-agent", wantID: GenericID},
		{name: "empty", agent: "", wantID: GenericID},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			flavor := Detect(&acpsdk.Implementation{Name: tt.agent}, nil)
			require.Equal(t, tt.wantID, flavor.ID)
			require.Equal(t, tt.skill, flavor.SkillPrefix)
			require.Equal(t, tt.metaKeys, flavor.MetaKeys)
		})
	}
}

func TestDetectNilInfo(t *testing.T) {
	t.Parallel()

	meta := json.RawMessage(`{"crush":{"extensions":["queue"]}}`)
	flavor := Detect(nil, meta)
	require.Equal(t, GenericID, flavor.ID)
	require.Empty(t, flavor.SkillPrefix)
	require.Empty(t, flavor.MetaKeys)
	require.Nil(t, flavor.ToolRenderers)
	// Queue is negotiated from _meta by the capability layer, never carried
	// on a flavor.
	require.True(t, NativeQueue(meta))
}

func TestDetectReturnsIndependentFlavors(t *testing.T) {
	t.Parallel()

	first := Detect(&acpsdk.Implementation{Name: "dsh"}, nil)
	first.Match = append(first.Match, "mutated")
	first.MetaKeys[0] = "mutated"

	second := Detect(&acpsdk.Implementation{Name: "dsh"}, nil)
	require.Equal(t, []string{"dsh", "deepseek"}, second.Match)
	require.Equal(t, []string{CrushMetaKey}, second.MetaKeys)
}

func TestCloneDeepCopiesFlavorHints(t *testing.T) {
	t.Parallel()

	original := Flavor{
		ID:            DSHID,
		Match:         []string{"dsh"},
		DisplayName:   "DeepSeek Harness",
		SkillPrefix:   "skill:",
		MetaKeys:      []string{CrushMetaKey},
		ToolRenderers: map[string]string{"edit": "edit"},
		ContextFiles:  []string{"AGENTS.md"},
		LaunchHints:   LaunchHints{Transport: "stdio"},
	}
	got := clone(original)
	require.Equal(t, original, *got)

	got.Match[0] = "changed"
	got.MetaKeys[0] = "changed"
	got.ToolRenderers["edit"] = "changed"
	got.ContextFiles[0] = "changed"
	require.Equal(t, []string{"dsh"}, original.Match)
	require.Equal(t, []string{CrushMetaKey}, original.MetaKeys)
	require.Equal(t, map[string]string{"edit": "edit"}, original.ToolRenderers)
	require.Equal(t, []string{"AGENTS.md"}, original.ContextFiles)
}

// TestFlavorHasNoCapabilitySurface enforces the P1-9 contract structurally:
// every Flavor field is a presentation hint, no field carries a capability
// value, and no method on Flavor accepts or returns one.
func TestFlavorHasNoCapabilitySurface(t *testing.T) {
	t.Parallel()

	allowed := map[string]bool{
		"ID":            true,
		"Match":         true,
		"DisplayName":   true,
		"SkillPrefix":   true,
		"MetaKeys":      true,
		"ToolRenderers": true,
		"ContextFiles":  true,
		"LaunchHints":   true,
	}
	flavorType := reflect.TypeOf(Flavor{})
	require.Equal(t, len(allowed), flavorType.NumField(),
		"a new Flavor field must be justified as presentation-only and added to this guard")
	capabilityType := reflect.TypeOf(capability.Set{})
	for i := 0; i < flavorType.NumField(); i++ {
		field := flavorType.Field(i)
		require.True(t, allowed[field.Name], "unexpected Flavor field %q", field.Name)
		require.NotContains(t, strings.ToLower(field.Name), "capab",
			"Flavor field %q must not be capability-shaped", field.Name)
		require.NotEqual(t, capabilityType, field.Type,
			"Flavor field %q must not hold a capability.Set", field.Name)
	}
	// A flavor is a pure data hint sheet: no method may write capabilities.
	for _, typ := range []reflect.Type{flavorType, reflect.PointerTo(flavorType)} {
		for i := 0; i < typ.NumMethod(); i++ {
			method := typ.Method(i)
			for arg := 0; arg < method.Type.NumIn(); arg++ {
				require.NotEqual(t, capabilityType, method.Type.In(arg),
					"Flavor method %s must not touch capabilities", method.Name)
			}
			for out := 0; out < method.Type.NumOut(); out++ {
				require.NotEqual(t, capabilityType, method.Type.Out(out),
					"Flavor method %s must not touch capabilities", method.Name)
			}
		}
	}
}

func TestExtensions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		meta string
		want []string
	}{
		{name: "no meta", meta: "", want: nil},
		{name: "null meta", meta: "null", want: nil},
		{name: "no crush namespace", meta: `{"other":{"extensions":["queue"]}}`, want: nil},
		{name: "queue echo", meta: `{"crush":{"extensions":["queue"]}}`, want: []string{"queue"}},
		{name: "queue and steer", meta: `{"crush":{"extensions":["steer","queue"]}}`, want: []string{"steer", "queue"}},
		{name: "undeclared ignored", meta: `{"crush":{"extensions":["queue","teleport"]}}`, want: []string{"queue"}},
		{name: "duplicates collapse", meta: `{"crush":{"extensions":["queue","queue"]}}`, want: []string{"queue"}},
		{name: "wrong shape", meta: `{"crush":{"extensions":"queue"}}`, want: nil},
		{name: "malformed", meta: `{`, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, Extensions(json.RawMessage(tt.meta)))
		})
	}
}

func TestNativeQueueNeedsEcho(t *testing.T) {
	t.Parallel()

	require.False(t, NativeQueue(nil))
	require.False(t, NativeQueue(json.RawMessage(`{"crush":{"extensions":["steer"]}}`)))
	require.True(t, NativeQueue(json.RawMessage(`{"crush":{"extensions":["queue"]}}`)))
}

func TestClientMetaDeclaresExtensions(t *testing.T) {
	t.Parallel()

	meta := ClientMeta()
	require.NotNil(t, meta)

	var payload struct {
		Extensions []string `json:"extensions"`
	}
	require.NoError(t, json.Unmarshal(meta[CrushMetaKey], &payload))
	require.Equal(t, []string{ExtensionQueue, ExtensionSteer}, payload.Extensions)
}

func TestMetaJSON(t *testing.T) {
	t.Parallel()

	require.Nil(t, MetaJSON(nil))
	require.JSONEq(t, `{"crush":{"extensions":["queue"]}}`, string(MetaJSON(acpsdk.Meta{
		CrushMetaKey: json.RawMessage(`{"extensions":["queue"]}`),
	})))
}
