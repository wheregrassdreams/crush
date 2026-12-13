package agents

import (
	"encoding/json"
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"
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
			profile := Detect(&acpsdk.Implementation{Name: tt.agent}, nil)
			require.Equal(t, tt.wantID, profile.ID)
			require.Equal(t, tt.skill, profile.SkillPrefix)
			require.Equal(t, tt.metaKeys, profile.MetaKeys)
			require.False(t, profile.NativeQueue, "a name match must never enable a feature")
		})
	}
}

func TestDetectNilInfo(t *testing.T) {
	t.Parallel()

	profile := Detect(nil, json.RawMessage(`{"crush":{"extensions":["queue"]}}`))
	require.Equal(t, GenericID, profile.ID)
	require.False(t, profile.NativeQueue, "queue comes from negotiation, not from _meta in Detect")
}

func TestDetectReturnsIndependentProfiles(t *testing.T) {
	t.Parallel()

	first := Detect(&acpsdk.Implementation{Name: "dsh"}, nil)
	first.NativeQueue = true
	first.Match = append(first.Match, "mutated")
	first.MetaKeys[0] = "mutated"

	second := Detect(&acpsdk.Implementation{Name: "dsh"}, nil)
	require.False(t, second.NativeQueue)
	require.Equal(t, []string{"dsh", "deepseek"}, second.Match)
	require.Equal(t, []string{CrushMetaKey}, second.MetaKeys)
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
